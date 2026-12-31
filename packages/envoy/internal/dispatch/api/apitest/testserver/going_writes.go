//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// GoingWrites is the handler that the approved writes of a test server's agents reach. It starts
// as the server's own write routes. A test reads it and puts another in its place only here, never
// in the server's field: the server reads its field before any agent serves, and every request
// then takes the handler through an atomic load, so the race detector sees each swap ordered
// against the requests that follow it.
type GoingWrites struct {
	handler atomic.Pointer[goingWritesHandler]
}

type goingWritesHandler struct{ http.Handler }

var goingWritesOf sync.Map

func installGoingWrites(served *api.ServerForTest, atEnd func(func())) {
	field := api.ServerGoingWritesForTest(served)
	writes := new(GoingWrites)
	writes.Put(*field)
	front := http.NewServeMux()
	front.Handle("/", writes)
	*field = front
	goingWritesOf.Store(served, writes)
	atEnd(func() { goingWritesOf.Delete(served) })
}

// GoingWritesOf is the write handler of a server that buildTestServer built.
func GoingWritesOf(served *api.ServerForTest) *GoingWrites {
	writes, built := goingWritesOf.Load(served)
	if !built {
		panic(fmt.Sprintf("testserver: server %p was not built by buildTestServer, so no test may swap its write handler", served))
	}
	return writes.(*GoingWrites)
}

func (w *GoingWrites) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	w.handler.Load().ServeHTTP(out, r)
}

// Handler is the handler that the writes reach now.
func (w *GoingWrites) Handler() http.Handler { return w.handler.Load().Handler }

// Put makes handler the one that every later write reaches.
func (w *GoingWrites) Put(handler http.Handler) { w.handler.Store(&goingWritesHandler{handler}) }
