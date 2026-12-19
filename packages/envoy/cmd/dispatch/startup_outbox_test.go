package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The events outbox starts after the API server is registered, so its first judgment of a
// writer's reach meets the registered server's rule rather than the error roleHolderDeps answers
// before registration, which would back off every routed or followed event with an ERROR line at
// each boot. runDispatch, which main runs, calls startOutbox after prepareServer, which stores
// the judgment (api.Background.WriterReaches).
func TestTheOutboxStartsAfterTheAPIServerIsRegistered(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}
	at := map[string]int{}
	var calls int
	ast.Inspect(file, func(node ast.Node) bool {
		if function, ok := node.(*ast.FuncDecl); ok && function.Name.Name != "runDispatch" {
			return false
		}
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
			calls++
			if _, seen := at[selector.Sel.Name]; !seen {
				at[selector.Sel.Name] = calls
			}
		}
		return true
	})
	registered, registeredFound := at["prepareServer"]
	started, startedFound := at["startOutbox"]
	if !registeredFound || !startedFound {
		t.Fatalf("runDispatch calls prepareServer: %t, startOutbox: %t; want both", registeredFound, startedFound)
	}
	if started < registered {
		t.Fatalf("runDispatch starts the outbox (call %d) before it registers the API server (call %d)", started, registered)
	}
}

// The outbox and the write answers judge an event's copies through a stored route by the API
// server's own rule: the deps roleHolderDeps builds for both carry a judgment (a nil one judges
// nothing, and every copy would go), and it calls whatever prepareServer stored from the
// registered server (api.Background.WriterReaches), refusing with an error until then.
func TestTheOutboxDepsJudgeCopiesThroughTheRegisteredServersRule(t *testing.T) {
	t.Parallel()
	var startup startupState
	deps := startup.roleHolderDeps(&store.Store{})
	if deps.WriterReaches == nil {
		t.Fatal("roleHolderDeps carries no WriterReaches: every copy through a stored route would go unjudged")
	}
	writer := model.Actor{Kind: "user", ID: "carol@example.com"}
	route := model.Route{Kind: "role", ID: "legion-priv-priv-1-reviewer"}
	if _, err := deps.WriterReaches(context.Background(), writer, nil, nil, route); err == nil {
		t.Fatal("a judgment before the API server is registered answered no error, want one, so the event backs off")
	}
	var asked []model.Route
	reaches := func(_ context.Context, _ model.Actor, _, _ *string, route model.Route) (bool, error) {
		asked = append(asked, route)
		return false, nil
	}
	startup.writerReaches.Store(&reaches)
	if reached, err := deps.WriterReaches(context.Background(), writer, nil, nil, route); err != nil || reached || len(asked) != 1 || asked[0] != route {
		t.Fatalf("the judgment answered %t, %v and asked the stored rule %v, want false, nil from one ask of %v", reached, err, asked, route)
	}
}
