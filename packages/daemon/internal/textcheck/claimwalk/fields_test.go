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
