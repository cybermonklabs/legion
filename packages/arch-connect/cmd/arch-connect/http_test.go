package main

import (
	"strings"
	"testing"
)

func TestHTTPUsesMuxAndSharedPath(t *testing.T) {
	w := fixture(t, "", `
import "net/http"
const sharedPath = "/shared"
func handler(http.ResponseWriter, *http.Request) {}
func install(m *http.ServeMux) {
 m.HandleFunc("PUT " + sharedPath, handler)
}
func send(c *http.Client) {
 r, _ := http.NewRequest("PUT", sharedPath, nil)
 c.Do(r)
 r2, _ := http.NewRequest("PUT", "/shared", nil)
 c.Do(r2)
}
`)
	rows := w.http(w.routes())
	got := map[string]row{}
	for _, r := range rows {
		got[r.From[0].Expr] = r
	}
	reg := got[`m.HandleFunc("PUT " + sharedPath, handler)`]
	if reg.Name != "PUT /shared" || reg.Join.By != "router-table" {
		t.Fatalf("wrong registration: %+v", reg)
	}
	r := got[`c.Do(r)`]
	h, ok := r.To.([]end)
	if r.Name != "PUT /shared" || !ok || len(h) != 1 || !strings.Contains(h[0].Symbol, "handler") {
		t.Fatalf("wrong shared path join: %+v", r)
	}
	if h, ok := got[`c.Do(r2)`].To.([]end); !ok || len(h) != 1 || !strings.Contains(h[0].Symbol, "handler") {
		t.Fatalf("literal path that matches one route did not join: %+v", got[`c.Do(r2)`])
	}
}

func TestHTTPResolvesEntriesThatReachTheMux(t *testing.T) {
	w := fixture(t, "", `
import "net/http"
type entry struct { path string; handler func() http.Handler }
func serve(http.ResponseWriter, *http.Request) {}
func unused(http.ResponseWriter, *http.Request) {}
func table(enabled bool) []entry {
	_ = entry{"/dead",func() http.Handler { return http.HandlerFunc(unused) }}
	var routes []entry
	if enabled { routes = append(routes,entry{"/live",func() http.Handler { return http.HandlerFunc(serve) }}) }
	return routes
}
func install(m *http.ServeMux, routes []entry) { for _, r := range routes { m.Handle(r.path,r.handler()) } }
func boot(m *http.ServeMux, enabled bool) { install(m,table(enabled)) }
`)
	routes := w.routes()
	if len(routes) != 1 || routes[0].name() != "* /live" || routes[0].handler == nil || !strings.Contains(routes[0].handler.Symbol, "serve") {
		t.Fatalf("mux should receive only the live table entry: %+v", routes)
	}
}
