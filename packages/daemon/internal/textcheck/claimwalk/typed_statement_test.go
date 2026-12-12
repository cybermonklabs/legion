package claimwalk

import (
	"slices"
	"testing"
)

// typedStatement is platform/pg's typed statement in small: a constructor closes a sender over its
// text, and a transaction sends a statement only through that sender, so the text reaches the send
// through the closure's binding, never as a field of the statement.
const typedStatement = `
type sender func(ctx any, q querier)

type statement struct{ send sender }

func textSender(sql string, args []any) sender {
	return func(ctx any, q querier) { q.Exec(ctx, sql, args...) }
}

func write(sql string, args ...any) statement { return statement{send: textSender(sql, args)} }

type typed struct{ raw querier }

func (t *typed) exec(ctx any, s statement) { s.send(ctx, t.raw) }

// tx is the typed transaction's interface, as platform/pg's Tx is: a caller sends a statement
// through it, and the walk still reads the text at the constructor call that built it.
type tx interface{ exec(ctx any, s statement) }
`

func TestATypedStatementIsReadWhereItsTextIsGiven(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		// want lists each statement as its key and text; a nil want is a refusal at the line
		// that marker locates.
		want   []string
		marker string
	}{
		{
			// No code builds a statement, so the sender's text is no text.
			name: "a typed statement no code builds",
			body: typedStatement,
			want: []string{},
		},
		{
			name: "a statement a caller builds and gives",
			body: typedStatement + `
func held(ctx any, tx querier) {
	(&typed{raw: tx}).exec(ctx, write("select token from claims where issue = $1"))
}
`,
			want: []string{". held 1\tselect token from claims where issue = $1"},
		},
		{
			// The control: a caller that gives a text the walk cannot read is refused, so the
			// walk does read the text through the sender.
			name:   "a statement a caller builds from a text the walk cannot read",
			marker: "write(string(input))",
			body: typedStatement + `
func held(ctx any, tx querier, input []byte) {
	(&typed{raw: tx}).exec(ctx, write(string(input)))
}
`,
		},
		{
			// The real tree sends through the Tx interface, not a concrete method. The text is
			// still read at the constructor call, so interface dispatch on the send changes
			// nothing.
			name: "a statement sent through the typed transaction's interface",
			body: typedStatement + `
func held(ctx any, t tx) {
	t.exec(ctx, write("select token from claims where issue = $1"))
}
`,
			want: []string{". held 1\tselect token from claims where issue = $1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marker := tc.marker
			if marker == "" {
				marker = "q.Exec"
			}
			listed, at, err := walkCollection(t, tc.body, marker)
			if tc.want == nil {
				if !refusedAtSend(err, at) {
					t.Fatalf("the walk must refuse the send at %s; it listed %q: %v", at, listed, err)
				}
				return
			}
			if err != nil || !slices.Equal(listed, tc.want) {
				t.Fatalf("the walk listed %q: %v; the program sends %q", listed, err, tc.want)
			}
		})
	}
}
