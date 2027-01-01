package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestStaticCallersOnConnectionEnds(t *testing.T) {
	w := fixture(t, `require github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f`, `
import "github.com/nats-io/nats.go"
type helper struct{}
type publisher interface { publish(*nats.Conn) }
func (helper) publish(nc *nats.Conn) { nc.Publish("calls.fixture", nil) }
func first(h helper, nc *nats.Conn) { h.publish(nc) }
func second(h helper, nc *nats.Conn) { h.publish(nc) }
func viaInterface(h publisher, nc *nats.Conn) { h.publish(nc) }
func viaMethodValue(h helper, nc *nats.Conn) { f := h.publish; f(nc) }
func recv(*nats.Msg) {}
func directReceive(m *nats.Msg) { recv(m) }
func register(nc *nats.Conn) { nc.Subscribe("calls.fixture", recv) }
`)
	rows := w.nats()
	addCallers(rows, w)
	for _, r := range rows {
		if !strings.Contains(r.From[0].Expr, "nc.Publish(") {
			continue
		}
		from := r.From[0]
		want := []caller{
			{File: "fixture.go", Line: 7, Col: 39, Symbol: "example.org/fixture.first"},
			{File: "fixture.go", Line: 8, Col: 40, Symbol: "example.org/fixture.second"},
		}
		if !reflect.DeepEqual(from.Callers, want) || from.CallersMore != 0 {
			t.Fatalf("publish callers = %+v, want %+v", from.Callers, want)
		}
		to := r.To.([]end)[0]
		if len(to.Callers) != 1 || to.Callers[0].Symbol != "example.org/fixture.directReceive" || to.Callers[0].Line != 12 {
			t.Fatalf("wrong receive callers: %+v", to.Callers)
		}
		return
	}
	t.Fatal("fixture publish row missing")
}

func TestStaticClosureCallersCapAndEmptyArray(t *testing.T) {
	w := fixture(t, "", `
import "database/sql"
func invoke(f func()) { f() }
func many(db *sql.DB) {
 run := func() { db.Exec("select 1") }
 `+strings.Repeat("run(); ", 21)+`
 invoke(run)
}
func neverCalled(db *sql.DB) { db.Exec("select 2") }
`)
	rows := w.sql()
	addCallers(rows, w)
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want two", len(rows))
	}
	for _, r := range rows {
		site := r.From[0]
		switch r.Name {
		case "select 1":
			if len(site.Callers) != 20 || site.CallersMore != 1 {
				t.Fatalf("unexpected closure cap: %+v", site)
			}
			for i, c := range site.Callers {
				if c.Symbol != "example.org/fixture.many" || c.Line != 7 || c.Col != 2+7*i {
					t.Fatalf("unexpected caller %d: %+v", i, c)
				}
			}
		case "select 2":
			encoded, err := json.Marshal(site)
			if err != nil || !strings.Contains(string(encoded), `"callers":[]`) || strings.Contains(string(encoded), `"callersMore"`) {
				t.Fatalf("no caller should encode as an empty array: %s (%v)", encoded, err)
			}
		default:
			t.Fatalf("unexpected SQL row %+v", r)
		}
	}
}
