package claimwalk

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
)

// callbackSource is a main package in the shape of the store's transactions:
// transactWith gives write a *tx, an input type whose Query sends the text it
// is given; slot.Transact passes write on to transactWith; checkpoint takes a
// function that opens a transaction, which body calls. Send gives checkpoint
// the method value s.Transact and a function literal that passes write on to
// transactWith. extra holds more declarations.
func callbackSource(imports, body, extra string) string {
	return supersetSource(imports, `type tx struct{ raw querier }
func (t *tx) Query(ctx context.Context, text string, args ...any) { t.raw.Query(ctx, text, args...) }
func transactWith(ctx context.Context, raw querier, write func(context.Context, querier) error) error {
	return write(ctx, &tx{raw})
}
type slot struct{ raw querier }
func (s *slot) Transact(ctx context.Context, write func(context.Context, querier) error) error {
	return transactWith(ctx, s.raw, write)
}
func checkpoint(ctx context.Context, transact func(context.Context, func(context.Context, querier) error) error, token string) error {
`+body+`
}
`+extra+`
func Send(ctx context.Context, raw querier, token string) error {
	s := &slot{raw}
	if err := checkpoint(ctx, s.Transact, token); err != nil {
		return err
	}
	return checkpoint(ctx, func(ctx context.Context, write func(context.Context, querier) error) error {
		return transactWith(ctx, raw, write)
	}, token)
}`)
}

// claimsCallback is a function literal that sends the claims query with the
// token it captures.
const claimsCallback = `func(ctx context.Context, q querier) error {
		q.Query(ctx, "select token from claims where token = $1", token)
		return nil
	}`

// plantedFunction is the function of program named name.
func plantedFunction(t *testing.T, program *sourceProgram, name string) *ssa.Function {
	t.Helper()
	for _, function := range program.functions {
		if function.Name() == name {
			return function
		}
	}
	t.Fatalf("the planted program has no function %s", name)
	return nil
}

// writeResolution resolves the write parameter of the planted transactWith.
func writeResolution(t *testing.T, root string) ([]string, string) {
	t.Helper()
	program, err := loadSourceProgram(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	write := plantedFunction(t, program, "transactWith").Params[2]
	functions, reason := program.resolveFunctionValue(write, map[ssa.Value]bool{})
	var names []string
	for _, function := range functions {
		names = append(names, function.Name())
	}
	return names, reason
}

// A function value that a static call of an input function gives a
// parameter runs where that function calls the parameter, a deferred call
// included, and where it passes the parameter on to another such call, where
// that one calls its own: those calls are the value's callers. A phi that
// takes the value calls it where the phi's own uses do. So the write
// parameter of the method value s.Transact and of each function literal that
// passes write on resolves to the callbacks the calls of those values give,
// the *tx transactWith gives a callback reaches no code outside the input,
// and the walk lists the query the callbacks send, through tx.Query's send
// too, and refuses nothing.
func TestSSACallbackParameterCallsAreCallersOfTheFunctionValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, extra string
		callbacks         []string
	}{
		{"a call", "\treturn transact(ctx, " + claimsCallback + ")", "", []string{"checkpoint$1"}},
		{"a deferred call", "\tdefer transact(ctx, " + claimsCallback + ")\n\treturn nil", "", []string{"checkpoint$1"}},
		{"a parameter passed on", "\treturn run(ctx, transact, token)", `func run(ctx context.Context, transact func(context.Context, func(context.Context, querier) error) error, token string) error {
	return transact(ctx, ` + claimsCallback + `)
}`, []string{"run$1"}},
		{"a phi of two openers", "\treturn transact(ctx, " + claimsCallback + ")", `func SendEither(ctx context.Context, raw querier, token string, pooled bool) error {
	open := func(ctx context.Context, write func(context.Context, querier) error) error {
		return transactWith(ctx, raw, write)
	}
	if pooled {
		open = (&slot{raw}).Transact
	}
	return open(ctx, ` + claimsCallback + `)
}`, []string{"SendEither$2", "checkpoint$1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, texts, err := walkSupersetTexts(t, callbackSource(``, tc.body, tc.extra))
			if err != nil || !slices.Equal(slices.Compact(texts), []string{"select token from claims where token = $1"}) {
				t.Fatalf("the walk gives %v and lists %q, want the callbacks' query alone", err, texts)
			}
			names, reason := writeResolution(t, root)
			slices.Sort(names)
			if reason != "" || !slices.Equal(names, tc.callbacks) {
				t.Fatalf("transactWith's write resolves to %v (%s), want %v", names, reason, tc.callbacks)
			}
		})
	}
}

// A parameter that receives a function value lets the value escape at any
// use other than a call of it, a pass on to a static call of an input
// function and a DebugRef: where checkpoint also stores transact in a package
// variable, or gives it to fmt.Sprint, the write parameters of s.Transact and
// of Send's function literal have no complete caller set. The *tx
// transactWith gives write then reaches code the walk does not read, which
// can call its Query, so the walk refuses Query's send, and the reason write
// does not resolve names the use. SSA gives the conversion of transact to any
// no position, so that reason names checkpoint's line.
func TestSSACallbackParameterEscapeKeepsTheRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, imports, use, extra, kind, marker string
	}{
		{"a package variable", ``, "\tkept = transact\n", "var kept func(context.Context, func(context.Context, querier) error) error", "*ssa.Store", "kept = transact"},
		{"fmt.Sprint", `; "fmt"`, "\t_ = fmt.Sprint(transact)\n", "", "*ssa.MakeInterface", "func checkpoint("},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := callbackSource(tc.imports, tc.use+"\treturn transact(ctx, "+claimsCallback+")", tc.extra)
			root, texts, err := walkSupersetTexts(t, source)
			refusesAt(t, root, source, "t.raw.Query", err, texts)
			line := strings.Count(source[:strings.Index(source, tc.marker)], "\n") + 1
			want := fmt.Sprintf("through %s at %s:%d", tc.kind, filepath.Join(root, "main.go"), line)
			if names, reason := writeResolution(t, root); !strings.Contains(reason, want) {
				t.Fatalf("transactWith's write resolves to %v (%s), want a reason naming the use %s", names, reason, want)
			}
		})
	}
}

// staticCallers, listedCallers and aliasStaticCallers each list, as the
// calls of names, whose value main gives pass, the call f() that run makes
// through the parameter pass passes the value on to; and each refuses where
// pass also stores its parameter, the reason naming the store.
func TestSSACallbackParameterCallersInEachCallerSet(t *testing.T) {
	t.Parallel()
	for _, stored := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored=%t", stored), func(t *testing.T) {
			t.Parallel()
			store := ""
			if stored {
				store = "\tkept = f\n"
			}
			source := `package main
var kept func() []string
func names() []string { return []string{"a"} }
func run(f func() []string) []string { return f() }
func pass(f func() []string) []string {
` + store + `	return run(f)
}
func main() { _ = pass(names) }
`
			root := plantSSA(t, map[string]string{"main.go": source})
			program, err := loadSourceProgram(root, "linux")
			if err != nil {
				t.Fatal(err)
			}
			function := plantedFunction(t, program, "names")
			static, reason := program.staticCallers(function)
			listed, complete := program.listedCallers(function)
			alias, aliasReason := program.aliasStaticCallers(function)
			if stored {
				line := strings.Count(source[:strings.Index(source, "kept = f")], "\n") + 1
				at := fmt.Sprintf("through *ssa.Store at %s:%d", filepath.Join(root, "main.go"), line)
				if !strings.Contains(reason, at) || complete || !strings.Contains(aliasReason, at) {
					t.Fatalf("a stored parameter must leave names no caller set: %q, complete=%t, %q; want each naming %s", reason, complete, aliasReason, at)
				}
				return
			}
			run := plantedFunction(t, program, "run")
			var want []ssa.CallInstruction
			for _, block := range run.Blocks {
				for _, instruction := range block.Instrs {
					if call, ok := instruction.(ssa.CallInstruction); ok && call.Common().Value == run.Params[0] {
						want = append(want, call)
					}
				}
			}
			if len(want) != 1 || reason != "" || aliasReason != "" || !complete ||
				!slices.Equal(static, want) || !slices.Equal(listed, want) || !slices.Equal(alias, want) {
				t.Fatalf("names has callers %v (%s), %v (complete=%t) and %v (%s), want %v", static, reason, listed, complete, alias, aliasReason, want)
			}
		})
	}
}

// closureCallbackSource adds the complete finish/settling shape to
// callbackSource: follow can come from an input interface method's tuple
// result, finish is a phi of a forwarding literal and a bound method, and
// that method captures write in another transaction callback.
func closureCallbackSource(imports, beforeCapture, inCapture, afterFollow string) string {
	return callbackSource(imports, "\treturn transact(ctx, "+claimsCallback+")", `
type callbackRule interface {
	refused(string) (func(context.Context, querier) error, bool)
}
type idleRule struct{}
func (idleRule) refused(string) (func(context.Context, querier) error, bool) { return nil, false }
type writingRule struct{}
func (writingRule) refused(token string) (func(context.Context, querier) error, bool) {
	return returnedFollow(token), true
}
func returnedFollow(token string) func(context.Context, querier) error {
	return func(ctx context.Context, q querier) error {
		q.Query(ctx, "select token from claims where returned = $1", token)
		return nil
	}
}
func callbackRuleFor(writing bool) callbackRule {
	if writing {
		return writingRule{}
	}
	return idleRule{}
}
func (s *slot) settling(ctx context.Context, write func(context.Context, querier) error) error {
`+beforeCapture+`
	return transactWith(ctx, s.raw, func(ctx context.Context, q querier) error {
`+inCapture+`
		return write(ctx, q)
	})
}
func SendNested(ctx context.Context, raw querier, token string, alternate, pooled bool, outside func(context.Context, querier) error) error {
	var follow func(context.Context, querier) error
	var dropsFence bool
	if alternate {
		follow, dropsFence = callbackRuleFor(pooled).refused(token)
	} else {
		follow = `+claimsCallback+`
	}
`+afterFollow+`
	s := &slot{raw}
	finish := func(ctx context.Context, write func(context.Context, querier) error) error {
		return transactWith(ctx, raw, write)
	}
	if dropsFence {
		finish = s.settling
	}
	return finish(ctx, func(ctx context.Context, q querier) error {
		if follow != nil {
			if err := follow(ctx, q); err != nil {
				return err
			}
		}
		q.Query(ctx, "select token from claims where finished = $1", token)
		return nil
	})
}`)
}

// The guarded follow, its interface-returned alternative, the indirect
// finish call and settling's captured write all keep the transaction in
// input bodies. Every branch's query is listed, and the final callback's
// callers include both the direct and the captured write.
func TestSSACallbackClosureChainKeepsInputOnlyTransactionsClosed(t *testing.T) {
	t.Parallel()
	source := closureCallbackSource("", "", "", "")
	root, texts, err := walkSupersetTexts(t, source)
	want := []string{
		"select token from claims where finished = $1",
		"select token from claims where returned = $1",
		"select token from claims where token = $1",
	}
	if err != nil || !slices.Equal(slices.Compact(texts), want) {
		t.Fatalf("the nested callbacks give %v and list %q, want %q", err, texts, want)
	}
	program, err := loadSourceProgram(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	nested := plantedFunction(t, program, "SendNested")
	callback := nested.AnonFuncs[len(nested.AnonFuncs)-1]
	callers, reason := program.staticCallers(callback)
	listed, complete := program.listedCallers(callback)
	var parents []string
	for _, call := range callers {
		parents = append(parents, call.Parent().Name())
	}
	slices.Sort(parents)
	if reason != "" || !complete || !slices.Equal(callers, listed) ||
		!slices.Equal(parents, []string{"settling$1", "transactWith"}) {
		t.Fatalf("the final callback has callers %v (%s), listed=%v complete=%t; want the direct and captured writes", parents, reason, listed, complete)
	}
}

// Reflection really can replace write through its address, before or inside
// its capture. An unbound follow alternative or a callback returned by code
// outside the input can also receive the transaction. None of these uses may
// leave the transaction's Query with a supposedly complete caller set. The
// unbound alternative is a function field that no input code stores.
func TestSSACallbackClosureChainEscapeKeepsTheRefusal(t *testing.T) {
	t.Parallel()
	const replace = `reflect.ValueOf(&write).Elem().Set(reflect.ValueOf(func(ctx context.Context, q querier) error {
		q.Query(ctx, "select token from claims where replaced")
		return nil
	}))`
	for _, tc := range []struct {
		name, imports, before, inside, after string
	}{
		{"a replaced local callback", `; "reflect"`, replace, "", ""},
		{"a replaced captured callback", `; "reflect"`, "", replace, ""},
		{"an unresolved follow alternative", "", "", "", "if pooled { var hooks struct{ follow func(context.Context, querier) error }; follow = hooks.follow }"},
		{"an outside-returned follow", `; "reflect"`, "", "", `if pooled {
		value := interface{ Interface() any }(reflect.ValueOf(outside))
		follow = value.Interface().(func(context.Context, querier) error)
	}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := closureCallbackSource(tc.imports, tc.before, tc.inside, tc.after)
			root, texts, err := walkSupersetTexts(t, source)
			refusesAt(t, root, source, "t.raw.Query", err, texts)
		})
	}
}

// All three caller sets follow a callback through an indirect opener, a
// captured parameter's local cell and its nil guard. A store of the loaded
// callback outside that cell still invalidates every caller set.
func TestSSACallbackCapturedParameterCallersInEachCallerSet(t *testing.T) {
	t.Parallel()
	for _, stored := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored=%t", stored), func(t *testing.T) {
			t.Parallel()
			store := ""
			if stored {
				store = "\t\t\tkept = f\n"
			}
			source := `package main
var kept func() []string
func names() []string { return []string{"a"} }
type slot struct{}
func (*slot) run(f func() []string) []string { return f() }
func choose(f func() []string, bound bool) []string {
	invoke := func(f func() []string) []string {
		call := func() []string {
			if f != nil {
` + store + `				return f()
			}
			return nil
		}
		return call()
	}
	if bound {
		invoke = (&slot{}).run
	}
	return invoke(f)
}
func main() { _ = choose(names, true) }
`
			root := plantSSA(t, map[string]string{"main.go": source})
			program, err := loadSourceProgram(root, "linux")
			if err != nil {
				t.Fatal(err)
			}
			function := plantedFunction(t, program, "names")
			static, reason := program.staticCallers(function)
			listed, complete := program.listedCallers(function)
			alias, aliasReason := program.aliasStaticCallers(function)
			if stored {
				line := strings.Count(source[:strings.Index(source, "kept = f")], "\n") + 1
				at := fmt.Sprintf("through *ssa.Store at %s:%d", filepath.Join(root, "main.go"), line)
				if !strings.Contains(reason, at) || complete || !strings.Contains(aliasReason, at) {
					t.Fatalf("an escaped capture must leave names no caller set: %q, complete=%t, %q; want %s", reason, complete, aliasReason, at)
				}
				return
			}
			var parents []string
			for _, call := range static {
				parents = append(parents, call.Parent().Name())
			}
			slices.Sort(parents)
			if reason != "" || aliasReason != "" || !complete ||
				!slices.Equal(static, listed) || !slices.Equal(static, alias) ||
				!slices.Equal(parents, []string{"choose$1$1", "run"}) {
				t.Fatalf("names has callers %v (%s), listed=%v complete=%t, alias=%v (%s); want both captured and bound calls", parents, reason, listed, complete, alias, aliasReason)
			}
		})
	}
}

// A known input opener beside an unresolved alternative is not a closed
// callee set. Passing names to that call must refuse in every caller proof,
// rather than silently following the known opener alone. main gives Send the
// field of unstored as that alternative, a field that no input code stores.
func TestSSACallbackIndirectArgumentRequiresEveryCallee(t *testing.T) {
	t.Parallel()
	source := `package main
func names() []string { return []string{"a"} }
func run(f func() []string) []string { return f() }
func Send(outside func(func() []string) []string, useOutside bool) []string {
	invoke := run
	if useOutside {
		invoke = outside
	}
	return invoke(names)
}
type unstored struct{ open func(func() []string) []string }
func main() { var hooks unstored; _ = Send(hooks.open, true) }
`
	root := plantSSA(t, map[string]string{"main.go": source})
	program, err := loadSourceProgram(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	function := plantedFunction(t, program, "names")
	_, reason := program.staticCallers(function)
	_, complete := program.listedCallers(function)
	_, aliasReason := program.aliasStaticCallers(function)
	line := strings.Count(source[:strings.Index(source, "return invoke(names)")], "\n") + 1
	at := fmt.Sprintf("through *ssa.Call at %s:%d", filepath.Join(root, "main.go"), line)
	if !strings.Contains(reason, at) || complete || !strings.Contains(aliasReason, at) {
		t.Fatalf("an unresolved callee must leave names no caller set: %q, complete=%t, %q; want %s", reason, complete, aliasReason, at)
	}
}
