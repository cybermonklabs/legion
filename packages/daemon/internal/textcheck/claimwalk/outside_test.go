package claimwalk

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// io.WriteString calls the WriteString method of the writer it is given, so
// the text it passes on is a text WriteString's send can carry beside the
// one its static caller gives: the walk refuses that send or lists both.
func TestSSAMethodsCodeOutsideTheInputCallsHaveNoCompleteCallerSet(t *testing.T) {
	t.Parallel()
	source := supersetSource(`; "io"; "strings"`, `type sender struct{ ctx context.Context; tx querier }
func (s sender) WriteString(text string) (int, error) { s.tx.Query(s.ctx, text); return 0, nil }
func (s sender) Write(p []byte) (int, error) { return len(p), nil }
func Send(ctx context.Context, tx querier) {
	s := sender{ctx, tx}
	s.WriteString("select token from claims where a")
	io.WriteString(s, "select token from "+strings.ToLower("CLAIMS")+" where b")
}`)
	root, texts, err := walkSupersetTexts(t, source)
	if err == nil {
		holdsEveryText(t, texts, "select token from claims where a", "select token from claims where b")
		return
	}
	refusesTheSend(t, root, source, err, texts)
}

// An interface value that input code alone holds reaches no code outside the
// input, so the method an interface call of it runs keeps its complete caller
// set, and the walk lists each text input code gives it: through a field of
// an input struct, through a callback the input passes and calls, and as the
// argument of an interface call that no type outside the input serves, one
// whose interface names a type the input declares and one whose methods no
// type of the walk's type information outside the input has.
func TestSSAMethodsOnlyInputCodeCallsKeepTheirCallers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"a field", `type writer interface{ WriteString(string) (int, error) }
type sender struct{ ctx context.Context; tx querier }
func (s sender) WriteString(text string) (int, error) { s.tx.Query(s.ctx, text); return 0, nil }
type box struct{ w writer }
func held(ctx context.Context, tx querier) writer { return box{w: sender{ctx, tx}}.w }
func Send(ctx context.Context, tx querier) {
	held(ctx, tx).WriteString("select token from claims where a")
}`, []string{"select token from claims where a"}},
		{"a callback and an interface call of an input type", `type wrapped struct{ tx querier }
func (w *wrapped) Query(ctx context.Context, text string, args ...any) { w.tx.Query(ctx, text, args...) }
func begin(tx querier) querier { return &wrapped{tx} }
type fact struct{}
type handler interface{ Apply(context.Context, querier, fact) }
type reads struct{}
func (reads) Apply(ctx context.Context, tx querier, _ fact) { tx.Query(ctx, "select token from claims where handled") }
func transact(ctx context.Context, raw querier, h handler, body func(context.Context, querier)) {
	tx := begin(raw)
	body(ctx, tx)
	h.Apply(ctx, tx, fact{})
}
func Send(ctx context.Context, raw querier) {
	transact(ctx, raw, reads{}, func(ctx context.Context, tx querier) { tx.Query(ctx, "select token from claims where a") })
}`, []string{"select token from claims where a", "select token from claims where handled"}},
		{"an interface call no type outside the input serves", `type settler interface{ Settle(context.Context, any) error }
type writer interface{ WriteString(string) (int, error) }
type sender struct{ ctx context.Context; tx querier }
func (s sender) WriteString(text string) (int, error) { s.tx.Query(s.ctx, text); return 0, nil }
type settle struct{}
func (settle) Settle(ctx context.Context, v any) error { v.(writer).WriteString("select token from claims where settled"); return nil }
func Send(ctx context.Context, tx querier, s settler) { s.Settle(ctx, sender{ctx, tx}) }`, []string{"select token from claims where settled"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, supersetSource(``, tc.body))
			if err != nil || !slices.Equal(slices.Compact(texts), tc.want) {
				t.Fatalf("the walk gives %v and lists %q, want %q", err, texts, tc.want)
			}
		})
	}
}

// An interface call that a type outside the input can serve can run code
// outside the input, which can call the methods of an interface value the
// call is given: here *json.Encoder serves encoder, and the send of the
// method its Encode can call refuses, though no input code calls it.
func TestSSAMethodsAnInterfaceCallCanGiveOutsideCodeHaveNoCompleteCallerSet(t *testing.T) {
	t.Parallel()
	source := supersetSource(`; "encoding/json"`, `var _ = json.NewEncoder
type encoder interface{ Encode(any) error }
type sender struct{ ctx context.Context; tx querier }
func (s sender) WriteString(text string) (int, error) { s.tx.Query(s.ctx, text); return 0, nil }
func Send(ctx context.Context, tx querier, e encoder) {
	e.Encode(sender{ctx, tx})
}`)
	root, texts, err := walkSupersetTexts(t, source)
	refusesTheSend(t, root, source, err, texts)
}

// An input call whose declared result is an interface keeps the dynamic type
// of the value it returns, so a string assertion on the result still gives the
// send's text: the walk lists it or refuses the send, and never drops it.
func TestSSAInterfaceCallResultKeepsItsDynamicStringType(t *testing.T) {
	t.Parallel()
	for _, assertion := range []string{
		"s := get().(string)\n\ttx.Query(ctx, s)",
		"s, ok := get().(string)\n\tif ok {\n\t\ttx.Query(ctx, s)\n\t}",
	} {
		source := supersetSource(`; "strings"`, `func get() any { return "select token from " + strings.Join([]string{"cl", "aims"}, "") }
func Send(ctx context.Context, tx querier) {
	`+assertion+`
}`)
		root, texts, err := walkSupersetTexts(t, source)
		if err != nil {
			refusesTheSend(t, root, source, err, texts)
			continue
		}
		holdsEveryText(t, texts, "select token from claims")
	}
}

// fmt.Sprint calls the String method of the value it is given, so a write
// in String runs during p's initialization, before text reads q.Parts: the
// walk refuses that read, and so the send, or lists the text the write
// leaves.
func TestSSAInitializationCountsTheMethodsCodeOutsideTheInputCalls(t *testing.T) {
	t.Parallel()
	read := `package p
import ("context"; "fmt"; "strings"; "example/q")
type builtSQL string
type querier interface{ Query(context.Context, string, ...any) }
type mark struct{}
func (mark) String() string { q.Parts[0] = "select token from " + strings.ToLower("CLAIMS") + " where b"; return "" }
var _ = fmt.Sprint(mark{})
var text = builtSQL(q.Parts[0])
func Read(ctx context.Context, tx querier) { tx.Query(ctx, string(text)) }
`
	root := plantSSA(t, map[string]string{
		"q/q.go":  "package q\nvar Parts = []string{\"select token from claims where a\"}\n",
		"p/p.go":  read,
		"main.go": "package main\nimport _ \"example/p\"\nfunc main() {}\n",
	})
	result, err := Walk(root, "claims")
	var texts []string
	for _, statement := range result.Statements {
		texts = append(texts, statement.Text)
	}
	if err == nil {
		holdsEveryText(t, texts, "select token from claims where b")
		return
	}
	line := strings.Count(read[:strings.Index(read, "tx.Query")], "\n") + 1
	var unread *UnreadUses
	if errors.As(err, &unread) || !strings.Contains(err.Error(), fmt.Sprintf("p Read sends at %s:%d ", filepath.Join(root, "p", "p.go"), line)) {
		t.Fatalf("the walk must refuse the send at p.go:%d or list its text: %v, %q", line, err, texts)
	}
}

// reflect.TypeOf gives the dynamic type of the value it is given and keeps no
// reference to the value, so it calls no method of it: the method of a value
// that reaches only that call and a comparison keeps its static callers, and
// its send is listed with the text each gives. fmt.Sprint can call the
// methods of the value it is given, and a type that leaves a TypeOf result
// through a method other than one with basic results lets reflect make a
// value of that type and call its methods: there the method's send refuses.
func TestSSAReflectTypeOfCallsNoMethodOfItsArgument(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, use string
		listed    bool
	}{
		{"a compared type", "kind := reflect.TypeOf(a)\nreturn kind == reflect.TypeOf(b) && kind != nil && kind.Comparable() && a == b", true},
		{"a formatted value", "return fmt.Sprint(a) == fmt.Sprint(b)", false},
		{"a type given to reflect.New", "return reflect.New(reflect.TypeOf(a).Elem()).IsValid() && a == b", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := supersetSource(`; "fmt"; "reflect"`, `var _ = fmt.Sprint
var _ = reflect.TypeOf
type pool struct{ tx querier }
func (p *pool) Exec(ctx context.Context, text string) { p.tx.Query(ctx, text) }
type txPool interface{ Exec(context.Context, string) }
func same(a, b txPool) bool {
`+tc.use+`
}
func Send(ctx context.Context, tx querier) bool {
	p := &pool{tx}
	p.Exec(ctx, "select token from claims where a")
	return same(p, p)
}`)
			root, texts, err := walkSupersetTexts(t, source)
			if !tc.listed {
				refusesTheSend(t, root, source, err, texts)
				return
			}
			if err != nil || !slices.Equal(slices.Compact(texts), []string{"select token from claims where a"}) {
				t.Fatalf("the walk gives %v and lists %q, want the text the static caller gives", err, texts)
			}
		})
	}
}
