package gin

import (
	"context"
	nethttp "net/http"
	"net/http/httptest"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	contractshttp "github.com/goravel/framework/contracts/http"
)

const (
	contextKey        = "goravel_contextKey"
	responseOriginKey = "goravel_responseOrigin"
	sessionKey        = "goravel_session"
)

var (
	internalContextKeys = []any{
		contextKey,
		responseOriginKey,
		sessionKey,
	}
)

func Background() contractshttp.Context {
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(nethttp.MethodGet, "/", nil)
	return NewContext(ctx)
}

// holderMu makes the holder lookup and publish in NewContext atomic, so two
// wrappers of one gin.Context cannot install separate holders.
var holderMu sync.Mutex

// requestValues holds the request context and the values shared by every
// *Context wrapping one gin.Context. The lock lives here because middleware and
// handler each get their own *Context over the same gin.Context.
type requestValues struct {
	mu sync.RWMutex
	// ctx is the request context, kept here because database/sql and other
	// libraries read Done and Err from their own goroutines after the handler
	// returns, when gin has already reused the gin.Context for the next request.
	ctx    context.Context
	values map[any]any
}

type requestValue struct {
	key   any
	value any
}

func (rv *requestValues) context() context.Context {
	rv.mu.RLock()
	defer rv.mu.RUnlock()

	return rv.ctx
}

func (rv *requestValues) setContext(ctx context.Context) {
	rv.mu.Lock()
	defer rv.mu.Unlock()

	rv.ctx = ctx
}

func (rv *requestValues) load(key any) (any, bool) {
	rv.mu.RLock()
	defer rv.mu.RUnlock()

	value, ok := rv.values[key]
	return value, ok
}

func (rv *requestValues) store(key any, value any) {
	rv.mu.Lock()
	defer rv.mu.Unlock()

	if rv.values == nil {
		rv.values = make(map[any]any)
	}
	rv.values[key] = value
}

// snapshot copies the entries under the read lock so the context chain can be
// built without holding it.
func (rv *requestValues) snapshot() []requestValue {
	rv.mu.RLock()
	defer rv.mu.RUnlock()

	entries := make([]requestValue, 0, len(rv.values))
	for key, value := range rv.values {
		entries = append(entries, requestValue{key: key, value: value})
	}
	return entries
}

type Context struct {
	instance *gin.Context
	request  contractshttp.ContextRequest
	response contractshttp.ContextResponse
	// values is the holder shared by every wrapper of instance. NewContext always
	// sets it.
	values *requestValues
}

func NewContext(c *gin.Context) *Context {
	// Not pooled: a caller may keep the Context as a context.Context after the
	// request ends, so its fields must never be reused for another request.
	ctx := &Context{}
	// Some test-created gin contexts do not carry a request, but Goravel's
	// context accessors always read through Request.Context().
	if c.Request == nil {
		c.Request = httptest.NewRequest(nethttp.MethodGet, "/", nil)
	}
	ctx.instance = c
	// Every wrapper of one gin.Context must share a single holder.
	holderMu.Lock()
	defer holderMu.Unlock()
	existing, _ := c.Get(contextKey)
	ctx.values, _ = existing.(*requestValues)
	if ctx.values == nil {
		ctx.values = &requestValues{}
		c.Set(contextKey, ctx.values)
	}
	// A gin middleware may have replaced the request since the last wrapper.
	ctx.values.setContext(c.Request.Context())
	return ctx
}

func (c *Context) Request() contractshttp.ContextRequest {
	if c.request == nil {
		request := NewContextRequest(c, resolveLogFacade(), resolveValidationFacade())
		c.request = request
	}

	return c.request
}

func (c *Context) Response() contractshttp.ContextResponse {
	if c.response == nil {
		response := NewContextResponse(c.instance, &BodyWriter{ResponseWriter: c.instance.Writer})
		c.response = response
	}

	responseOrigin := c.Value(responseOriginKey)
	if responseOrigin != nil {
		c.response.(*ContextResponse).origin = responseOrigin.(contractshttp.ResponseOrigin)
	}

	return c.response
}

func (c *Context) WithValue(key any, value any) {
	// NewContext always sets values; a nil holder here is a programming error.
	c.values.store(key, value)
}

func (c *Context) WithContext(ctx context.Context) {
	// Changing the request context to a new context
	c.instance.Request = c.instance.Request.WithContext(ctx)
	c.values.setContext(ctx)
}

func (c *Context) Context() context.Context {
	ctx := c.values.context()
	for _, entry := range c.values.snapshot() {
		skip := false
		for _, internalContextKey := range internalContextKeys {
			if entry.key == internalContextKey {
				skip = true
			}
		}

		if !skip {
			ctx = context.WithValue(ctx, entry.key, entry.value)
		}
	}

	return ctx
}

func (c *Context) Deadline() (deadline time.Time, ok bool) {
	return c.values.context().Deadline()
}

func (c *Context) Done() <-chan struct{} {
	return c.values.context().Done()
}

func (c *Context) Err() error {
	return c.values.context().Err()
}

func (c *Context) Value(key any) any {
	if value, ok := c.values.load(key); ok {
		return value
	}

	return c.values.context().Value(key)
}

// requestValueOf reads a request value from the holder shared through c.
func requestValueOf(c *gin.Context, key any) (any, bool) {
	if c == nil {
		return nil, false
	}

	v, ok := c.Get(contextKey)
	if !ok {
		return nil, false
	}
	values, ok := v.(*requestValues)
	if !ok {
		return nil, false
	}

	return values.load(key)
}

func (c *Context) Instance() *gin.Context {
	return c.instance
}
