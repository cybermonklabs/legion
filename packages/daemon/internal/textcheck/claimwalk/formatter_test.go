package claimwalk

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const formatterHead = `package main

import (
	"fmt"
	"strings"
)

var _ = strings.Join

type querier interface{ Query(any, string, ...any) (any, error) }

func main() {}
`

// walkFormatter walks formatterHead and body through the public Walk. It
// returns the listed texts, the location of the body's one send and the error.
func walkFormatter(t *testing.T, body string) ([]string, string, error) {
	t.Helper()
	source := formatterHead + body
	root := plantSSA(t, map[string]string{"main.go": source})
	result, err := Walk(root, "claims")
	var texts []string
	for _, statement := range result.Statements {
		texts = append(texts, statement.Text)
	}
	line := strings.Count(source[:strings.Index(source, "tx.Query(")], "\n") + 1
	return texts, filepath.Join(root, "main.go") + ":" + strconv.Itoa(line), err
}

// refusedAtSend says whether err refuses the send at the location, rather than
// an unread use of table text somewhere else.
func refusedAtSend(err error, at string) bool {
	var unread *UnreadUses
	return err != nil && !errors.As(err, &unread) && strings.Contains(err.Error(), "sends at "+at+" ")
}

// fmt calls String on each number, so each send below sends "select token from
// claims", which the walk can list only by running analyzed code.
func TestSSAFormatterRejectsCustomMethods(t *testing.T) {
	t.Parallel()
	const number = `
type number int

func (number) String() string {
	return strings.Join([]string{"select token from", "claims"}, " ")
}
`
	for _, tc := range []struct{ name, body string }{
		{name: "constant", body: number + `
func many(ctx any, tx querier) {
	tx.Query(ctx, fmt.Sprintf("%v", number(7)))
}
`},
		// The conversion of a read int still gives a number to fmt.
		{name: "converted", body: number + `
func many(ctx any, tx querier, more bool) {
	n := 7
	if more {
		n = 8
	}
	tx.Query(ctx, fmt.Sprintf("%v", number(n)))
}
`},
		// Finite execution formats zero elements of a slice of numbers.
		{name: "executed", body: number + `
func build(names []string) string {
	values := make([]number, len(names))
	parts := make([]string, len(names))
	for i := range names {
		parts[i] = fmt.Sprintf("%v", values[i])
	}
	return strings.Join(parts, "")
}

func many(ctx any, tx querier) {
	tx.Query(ctx, build([]string{"x"}))
}
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			texts, at, err := walkFormatter(t, tc.body)
			if !refusedAtSend(err, at) {
				t.Fatalf("a value whose String method supplies the SQL must refuse the send at %s; the walk listed %q: %v", at, texts, err)
			}
		})
	}
}

// Each listed text is the text the program sends. Where the walk cannot give
// that text, refusable allows a refusal at the send instead.
func TestSSAFormatterNeverChangesBasicTypes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, want string
		refusable        bool
	}{
		{
			name: "basic verbs",
			body: `
func many(ctx any, tx querier) {
	tx.Query(ctx, fmt.Sprintf("select token from claims where token = %q and position = %d and held = %t", "x", 7, true))
}
`,
			want: fmt.Sprintf("select token from claims where token = %q and position = %d and held = %t", "x", 7, true),
		},
		{
			name: "type of an int",
			body: `
func many(ctx any, tx querier) {
	tx.Query(ctx, fmt.Sprintf("select token from claims where token = '%T'", 7))
}
`,
			want:      fmt.Sprintf("select token from claims where token = '%T'", 7),
			refusable: true,
		},
		{
			name: "defined type without methods",
			body: `
type clause string

func many(ctx any, tx querier) {
	tx.Query(ctx, fmt.Sprintf("select token from claims%s", clause(" where token = $1")))
}
`,
			want: "select token from claims where token = $1",
		},
		{
			name: "type of a defined type",
			body: `
type code int

func many(ctx any, tx querier) {
	tx.Query(ctx, fmt.Sprintf("select token from claims where kind = '%T'", code(7)))
}
`,
			// fmt names a type of package main by that package name.
			want:      "select token from claims where kind = 'main.code'",
			refusable: true,
		},
		{
			name: "unread integer beside a literal percent",
			body: `
func many(ctx any, tx querier, limit int) {
	tx.Query(ctx, fmt.Sprintf("select token from claims where note like '%%d' limit %d", limit))
}
`,
			want: "select token from claims where note like '%d' limit {limit}",
		},
		{
			name: "unread integer in hexadecimal",
			body: `
func many(ctx any, tx querier, limit int) {
	tx.Query(ctx, fmt.Sprintf("select token from claims limit %x", limit))
}
`,
			want:      "select token from claims limit {limit}",
			refusable: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			texts, at, err := walkFormatter(t, tc.body)
			if err != nil {
				if !tc.refusable || !refusedAtSend(err, at) {
					t.Fatalf("the walk failed: %v; want the text %q", err, tc.want)
				}
				return
			}
			if len(texts) != 1 || texts[0] != flatten(tc.want) {
				t.Fatalf("the walk listed %q; the program sends %q", texts, tc.want)
			}
		})
	}
}
