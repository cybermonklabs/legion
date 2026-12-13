package textcheck

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// Go leaves unspecified whether an operand reads a variable before or after a call in the same
// expression or statement (claimwalk's package doc). Where such a call can write the variable,
// the walk takes neither order: it refuses the send whose text reads the variable, naming the
// send and the read, whichever side of the call the source writes the read on, through a
// statement's other operands, an assignment and a helper's return. Where no call of the
// statement can write the variable, it lists the text: a call in an earlier statement, which runs
// first; a closure that only reads its capture; a call whose argument holds the read, which runs
// after it; and a defined-string package variable that only its initializer stores.
func TestTheClaimsWalkTakesNoOrderBetweenAReadAndACallThatCanWriteIt(t *testing.T) {
	t.Parallel()
	const head = "package store\n\ntype querier interface{ Query(any, string, ...any) (any, error) }\n\n"
	for _, tc := range []struct {
		name, body string
		// text is the one text many sends; where it is empty, the walk refuses the send
		// on the line that holds "tx.Query(", naming the read on the line that holds read.
		text, read string
	}{
		{
			name: "a read before the call",
			body: `func many(ctx any, tx querier) {
	w := " where token = $1"
	reset := func() string { w = ""; return "" }
	tx.Query(ctx, "select token from claims"+w+reset())
}
`,
			read: "tx.Query(",
		},
		{
			name: "a read after the call",
			body: `func many(ctx any, tx querier) {
	w := " where token = $1"
	reset := func() string { w = ""; return "" }
	tx.Query(ctx, "select token from claims"+reset()+w)
}
`,
			read: "tx.Query(",
		},
		{
			name: "another operand of the statement",
			body: `func many(ctx any, tx querier) {
	w := " where token = $1"
	reset := func() string { w = ""; return "" }
	tx.Query(ctx, "select token from claims"+w, reset())
}
`,
			read: "tx.Query(",
		},
		{
			name: "an assignment",
			body: `func many(ctx any, tx querier) {
	w := " where token = $1"
	reset := func() string { w = ""; return "" }
	q := "select token from claims" + w + reset()
	tx.Query(ctx, q)
}
`,
			read: "q := ",
		},
		{
			name: "a helper's return",
			body: `func many(ctx any, tx querier) {
	w := " where token = $1"
	text := func() string {
		reset := func() string { w = ""; return "" }
		return "select token from claims" + w + reset()
	}
	tx.Query(ctx, text())
}
`,
			read: "return \"select",
		},
		{
			name: "a call in an earlier statement",
			body: `func many(ctx any, tx querier) {
	w := " where token = $1"
	reset := func() { w = "" }
	reset()
	tx.Query(ctx, "select token from claims"+w)
}
`,
			text: "select token from claims",
		},
		{
			name: "a closure that only reads its capture",
			body: `func many(ctx any, tx querier) {
	w := " and token = $1"
	get := func() string { return w }
	tx.Query(ctx, "select token from claims where true"+w+get())
}
`,
			text: "select token from claims where true and token = $1 and token = $1",
		},
		{
			name: "a call that holds the read of a variable nothing writes",
			body: `func wrap(s string) string { return s }

func many(ctx any, tx querier) {
	w := " where token = $1"
	get := func() string { return w }
	_ = get
	tx.Query(ctx, wrap("select token from claims"+w))
}
`,
			text: "select token from claims where token = $1",
		},
		{
			name: "a call that holds the read of a variable an earlier statement writes",
			body: `func wrap(s string) string { return s }

func many(ctx any, tx querier) {
	w := " where token = $1"
	reset := func() { w = "" }
	reset()
	tx.Query(ctx, wrap("select token from claims"+w))
}
`,
			text: "select token from claims",
		},
		{
			name: "a defined-string package variable",
			body: `type builtSQL string

var table builtSQL = "claims"

func where() string { return " where token = $1" }

func many(ctx any, tx querier) {
	tx.Query(ctx, "select token from "+string(table)+where())
}
`,
			text: "select token from claims where token = $1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := head + tc.body
			root, path := plantStore(t, source)
			result, err := claimwalk.Walk(root, "claims")
			if tc.text == "" {
				if err == nil {
					t.Fatalf("the walk returned no error for a read a call in its statement can write; it listed %v", result.Statements)
				}
				for _, part := range []string{
					"many sends at " + plantedAt(t, source, path, "tx.Query(") + " ",
					"a read at " + plantedAt(t, source, path, tc.read) + " ",
					"Go leaves unspecified which of the two runs first",
				} {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("the refusal holds no %q: %v", part, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("the walk refused a read no call of its statement can write: %v", err)
			}
			var texts []string
			for _, statement := range result.Statements {
				if statement.Function == "many" {
					texts = append(texts, statement.Text)
				}
			}
			if !slices.Equal(texts, []string{tc.text}) {
				t.Errorf("many's texts are %q, want exactly %q", texts, tc.text)
			}
		})
	}
}
