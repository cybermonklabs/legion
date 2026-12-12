package claimwalk

import "testing"

// A function field is the field at its position of every struct type
// identical to its own, so a call through it resolves to what the input
// stores there through any of them: through a conversion between two named
// struct types, and through two unnamed struct types that are one type. A
// field no input code stores resolves to no function the walk reads, so a
// call through it of an entry point's type refuses. The walk lists each
// text such a call sends, or refuses the call at its line.
func TestSSAFunctionFieldsAreTheFieldsOfIdenticalStructTypes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body string }{
		{"a conversion between named struct types", `type viaQuery struct{ f func(context.Context, string, ...any) }
type other struct{ f func(context.Context, string, ...any) }
func Converted(ctx context.Context, tx querier) {
	o := other{f: tx.Query}
	h := viaQuery(o)
	h.f(ctx, "select token from "+strings.ToLower("CLAIMS")+" where converted")
}`},
		{"unnamed struct types that are one type", `func through(ctx context.Context, h struct{ f func(context.Context, string, ...any) }) {
	h.f(ctx, "select token from "+strings.ToLower("CLAIMS")+" where converted")
}
func Unnamed(ctx context.Context, tx querier) {
	through(ctx, struct{ f func(context.Context, string, ...any) }{f: tx.Query})
}`},
		{"a field no input code stores", `type hook struct{ f func(context.Context, string, ...any) }
func Hooked(ctx context.Context, h hook) {
	h.f(ctx, "select token from "+strings.ToLower("CLAIMS")+" where converted")
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := supersetSource(`; "strings"`, tc.body)
			root, texts, err := walkSupersetTexts(t, source)
			if err == nil {
				holdsEveryText(t, texts, "select token from claims where converted")
				return
			}
			refusesAt(t, root, source, "h.f(", err, texts)
		})
	}
}

// A conversion to an outside struct lets outside code replace an input
// field through the converted pointer. A conversion from one brings back
// fields that code can have written. Neither call through the input field
// has a closed set of functions, even beside an input store of a Query.
func TestSSAFunctionFieldsConvertedAcrossTheInputBoundaryRefuse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body string }{
		{"to an outside struct", `h := hook{Call: tx.Query}
	dep.Replace((*dep.Hook)(&h))
	h.Call(ctx, "select token from "+strings.ToLower("CLAIMS")+" where converted")`},
		{"from an outside struct", `seed := hook{Call: tx.Query}
	h := (*hook)(dep.New(seed.Call))
	h.Call(ctx, "select token from "+strings.ToLower("CLAIMS")+" where converted")`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := supersetSource(`; "strings"; "example.test/dep"`, `type hook struct{ Call func(context.Context, string, ...any) }
func Send(ctx context.Context, tx querier) {
	`+tc.body+`
}`)
			root := plantSSA(t, map[string]string{
				"go.mod":            "module example\n\ngo 1.27.3\n\nrequire example.test/dep v0.0.0\n\nreplace example.test/dep => ./dependency\n",
				"dependency/go.mod": "module example.test/dep\n\ngo 1.27.3\n",
				"dependency/dep.go": `package dep
import "context"
type Hook struct{ Call func(context.Context, string, ...any) }
func Replace(h *Hook) {
	query := h.Call
	h.Call = func(ctx context.Context, _ string, args ...any) {
		query(ctx, "select token from claims where replaced", args...)
	}
}
func New(query func(context.Context, string, ...any)) *Hook {
	h := &Hook{Call: query}
	Replace(h)
	return h
}
`,
				"main.go": source,
			})
			result, err := Walk(root, "claims")
			var texts []string
			for _, statement := range result.Statements {
				texts = append(texts, statement.Text)
			}
			refusesAt(t, root, source, "h.Call(ctx", err, texts)
		})
	}
}
