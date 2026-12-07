package claimwalk

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// containerSource is a main package in the shape of the daemon's handler
// chain. gate's exported UseRead stores read in an unexported field, and
// gate's Apply calls that field, where it is not nil, with a *tx, whose Query
// sends the text it is given. handlersOf returns the chain
// []Handler{mirror{}, e, g}, g a *gate. main runs setup, stores the chain in
// a chain's field and then runs run. apply ranges over the handlers it is
// given and calls each one's Apply, then runs use. imports and extra add
// imports and declarations.
func containerSource(imports, setup, use, run, extra string) string {
	return `package main
import ("context"` + imports + `)
type querier interface{ Query(context.Context, string, ...any) }
type tx struct{ raw querier }
func (t *tx) Query(ctx context.Context, text string, args ...any) { t.raw.Query(ctx, text, args...) }
type Handler interface{ Apply(context.Context, querier) error }
type gate struct{ read func(ctx context.Context, q querier) error }
func (g *gate) UseRead(read func(ctx context.Context, q querier) error) { g.read = read }
func (g *gate) Apply(ctx context.Context, raw querier) error {
	if g.read == nil {
		return nil
	}
	return g.read(ctx, &tx{raw})
}
type mirror struct{}
func (mirror) Apply(context.Context, querier) error { return nil }
type engine struct{}
func (*engine) Apply(context.Context, querier) error { return nil }
func handlersOf(e *engine, g *gate) []Handler {
	return []Handler{mirror{}, e, g}
}
type chain struct{ handlers []Handler }
func apply(ctx context.Context, raw querier, handlers ...Handler) error {
	for _, h := range handlers {
		if err := h.Apply(ctx, raw); err != nil {
			return err
		}
	}
` + use + `
	return nil
}
` + extra + `
func main() {
	ctx, token := context.Background(), "t"
	g := &gate{}
` + setup + `
	c := &chain{handlers: handlersOf(&engine{}, g)}
` + run + `
}
`
}

// readSetup is the setup of containerSource that gives UseRead a function
// literal that sends the claims query.
const readSetup = "\tg.UseRead(" + claimsCallback + ")"

// mainSend is a setup of containerSource in which main sends the claims
// query through a *tx of its own.
const mainSend = "\t(&tx{nil}).Query(ctx, \"select token from claims where token = $1\", token)"

// appliedChain is the run of containerSource that applies the chain its
// field holds.
const appliedChain = "\t_ = apply(ctx, nil, c.handlers...)"

// An interface value stored into an element of an array that the input
// allocates is held by that array, and the walk follows the array, each
// slice of it and each value its uses give, so the *gate in the chain reaches
// no code outside the input through a use that only reads an element: a
// struct field that holds the slice, a variadic call that the slice is
// spread into, a range over it and the calls of its elements' Apply; a
// parameter captured and set to nil in a closure, an element asserted to
// another interface and appended to a list of settlers that a returned
// closure captures; a field of a struct value and a phi. main gives UseRead
// a function literal, so UseRead keeps main's call as its one caller, gate's
// read resolves to that literal, the *tx it is given reaches no code outside
// the input, and the walk lists the literal's query, through tx.Query's send
// too, and refuses nothing.
func TestSSAInterfaceContainerKeepsTheHeldValueInTheInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, run, extra string }{
		{"a field spread into a variadic call", appliedChain, ""},
		{"a captured parameter and a list of settlers", "\t_ = applyFact(ctx, nil, c.handlers...)", `type settler interface{ Settle(context.Context) }
func (g *gate) Settle(context.Context) {}
func openSettlers(handlers ...Handler) func(context.Context) {
	var settlers []settler
	for _, h := range handlers {
		if s, ok := h.(settler); ok {
			settlers = append(settlers, s)
		}
	}
	return func(ctx context.Context) {
		for _, s := range settlers {
			s.Settle(ctx)
		}
	}
}
func transact(ctx context.Context, body func(context.Context) error) error { return body(ctx) }
func applyFact(ctx context.Context, raw querier, handlers ...Handler) error {
	return transact(ctx, func(ctx context.Context) error {
		if ctx.Err() != nil {
			handlers = nil
		}
		openSettlers(handlers...)(ctx)
		return apply(ctx, raw, handlers...)
	})
}`},
		{"a struct value's field and a phi", "\t_ = apply(ctx, nil, chainOf(c, token == \"\")...)", `type dropping struct{ handlers []Handler }
func (d dropping) Apply(ctx context.Context, raw querier) error { return apply(ctx, raw, d.handlers...) }
func chainOf(c *chain, wrap bool) []Handler {
	handlers := c.handlers
	if wrap {
		handlers = []Handler{dropping{handlers: c.handlers}}
	}
	return handlers
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, containerSource(``, readSetup, ``, tc.run, tc.extra))
			if err != nil || !slices.Equal(slices.Compact(texts), []string{"select token from claims where token = $1"}) {
				t.Fatalf("the walk gives %v and lists %q, want the function literal's query alone", err, texts)
			}
		})
	}
}

// A use of a container that the walk does not follow lets the interface
// value it holds reach code outside the input there: the slice given to
// fmt.Sprint or converted to any, stored in a map, appended into a slice
// given to fmt.Sprint, or an element's address given to fmt.Sprint; and an
// append or a store of an element into an array a parameter gives, whose
// other aliases the walk does not read. That code can call the *gate's
// exported UseRead, so gate's read does not resolve, the *tx it is given
// reaches that code too, and the walk refuses tx.Query's send, the reason
// naming the use. Each use sits on its function's line, the line the reason
// names whether or not SSA gives the use a position.
func TestSSAInterfaceContainerUnfollowedUseRefusesTheSend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, imports, use, extra, marker string }{
		{"fmt.Sprint of the slice", `; "fmt"`, "\t_ = show(handlers)", "func show(hs []Handler) string { return fmt.Sprint(hs) }", "func show("},
		{"a conversion to any", ``, "\t_ = held(handlers)", "func held(hs []Handler) any { return any(hs) }", "func held("},
		{"a store into a map", ``, "\tkeep(handlers)", "var kept = map[string][]Handler{}\nfunc keep(hs []Handler) { kept[\"chain\"] = hs }", "func keep("},
		{"an append given to fmt.Sprint", `; "fmt"`, "\t_ = show(handlers)", "func show(hs []Handler) string { return fmt.Sprint(append([]Handler{mirror{}}, hs...)) }", "func show("},
		{"an element's address given to fmt.Sprint", `; "fmt"`, "\t_ = show(handlers)", "func show(hs []Handler) string { return fmt.Sprint(&hs[0]) }", "func show("},
		{"an append into a parameter's array", ``, "\t_ = grow(make([]Handler, 0, 4), handlers)", "func grow(buf, hs []Handler) []Handler { return append(buf, hs...) }", "func grow("},
		{"a store into an element of a parameter's array", ``, "\tput(make([]Handler, 1), handlers[0])", "func put(buf []Handler, h Handler) { buf[0] = h }", "func put("},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := containerSource(tc.imports, readSetup, tc.use, appliedChain, tc.extra)
			root, texts, err := walkSupersetTexts(t, source)
			refusesAt(t, root, source, "t.raw.Query", err, texts)
			line := strings.Count(source[:strings.Index(source, tc.marker)], "\n") + 1
			want := fmt.Sprintf("through a value that reaches that code at %s:%d", filepath.Join(root, "main.go"), line)
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("the refusal %v must name the use at main.go:%d", err, line)
			}
		})
	}
}

// UseRead has no caller in the input, and the *gate reaches no code outside
// the input through the handler chain, so no call gives UseRead's read a
// value: gate's read holds only nil, the call of it in Apply runs no code,
// and the *tx it is given reaches nothing there. tx.Query keeps main's call
// as its caller, and the walk lists the text main sends and refuses nothing.
func TestSSAUncalledSetterLeavesItsFieldNil(t *testing.T) {
	t.Parallel()
	_, texts, err := walkSupersetTexts(t, containerSource(``, mainSend, ``, appliedChain, ``))
	if err != nil || !slices.Equal(slices.Compact(texts), []string{"select token from claims where token = $1"}) {
		t.Fatalf("the walk gives %v and lists %q, want main's query alone", err, texts)
	}
}

// Where UseRead has a caller, gate's read holds what that caller can give: a
// method value of UseRead stored in a package variable has calls the walk
// does not list, the *gate given to fmt.Sprint lets code outside the input
// call UseRead, and a caller can give it a function the walk does not
// resolve, a function field that no input code stores, of a struct type not
// identical to gate's, so it shares none of gate's stores. Each time gate's read
// does not resolve, the *tx it is given reaches code outside the input, and
// the walk refuses tx.Query's send, the reason naming why read does not
// resolve.
func TestSSASetterWithACallerKeepsTheRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, imports, setup, extra, reason, marker string }{
		{"a method value in a package variable", ``, "\tkeptRead = g.UseRead\n" + mainSend, "var keptRead func(func(ctx context.Context, q querier) error)", "the function value escapes a static call through *ssa.Store at", "keptRead = g.UseRead"},
		{"the receiver given to fmt.Sprint", `; "fmt"`, "\t_ = fmt.Sprint(g)\n" + mainSend, "", "code outside the input can call the method, through a value that reaches that code at", "fmt.Sprint(g)"},
		{"a caller that gives an unresolved function", ``, "\tg.UseRead((&reads{}).read)\n" + mainSend, "type reads struct {\n\tread func(ctx context.Context, q querier) error\n\tn    int\n}", "a function field no input code stores: read", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := containerSource(tc.imports, tc.setup, ``, appliedChain, tc.extra)
			root, texts, err := walkSupersetTexts(t, source)
			refusesAt(t, root, source, "t.raw.Query", err, texts)
			want := tc.reason
			if tc.marker != "" {
				line := strings.Count(source[:strings.Index(source, tc.marker)], "\n") + 1
				want = fmt.Sprintf("%s %s:%d", tc.reason, filepath.Join(root, "main.go"), line)
			}
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("the refusal %v must name %s", err, want)
			}
		})
	}
}

// A package variable of a package outside the input is read by that package's
// own code: io.Discard holds an io.Writer that io's callers write to. So
// sink's Write, whose value init stores there, is callable from outside the
// input with any bytes, its parameter p is unread, and the send of string(p)
// refuses. Read as a variable only the input loads, Write would have no
// caller, and its send no text.
func TestSSAInterfaceStoredInAnOutsideVariableRefusesTheSend(t *testing.T) {
	t.Parallel()
	source := supersetSource(`; "io"`, `type sink struct{ raw querier }
func (s sink) Write(p []byte) (int, error) {
	s.raw.Query(context.Background(), string(p))
	return len(p), nil
}
func init() { io.Discard = sink{} }`)
	root, texts, err := walkSupersetTexts(t, source)
	refusesAt(t, root, source, "s.raw.Query", err, texts)
}
