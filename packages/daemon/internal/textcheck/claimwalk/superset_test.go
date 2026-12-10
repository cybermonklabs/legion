package claimwalk

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// supersetSource is a main package that imports context and imports, declares
// the querier whose Query is the send, the defined string type sqlText and its
// variable table, which holds "claims", and then body.
func supersetSource(imports, body string) string {
	return `package main
import ("context"` + imports + `)
type querier interface{ Query(context.Context, string, ...any) }
type sqlText string
var table sqlText = "claims"
` + body + `
func main() {}
`
}

// walkSupersetTexts walks a planted main package and gives its root, the text
// of each statement the walk lists, sorted, and the walk's error.
func walkSupersetTexts(t *testing.T, source string) (string, []string, error) {
	t.Helper()
	root := plantSSA(t, map[string]string{"main.go": source})
	result, err := Walk(root, "claims")
	var texts []string
	for _, statement := range result.Statements {
		texts = append(texts, statement.Text)
	}
	slices.Sort(texts)
	return root, texts, err
}

// holdsEveryText fails the test unless texts holds each of want.
func holdsEveryText(t *testing.T, texts []string, want ...string) {
	t.Helper()
	for _, text := range want {
		if !slices.Contains(texts, text) {
			t.Errorf("the walk lists %q, which does not hold %q", texts, text)
		}
	}
}

// refusesTheSend fails the test unless err, which is no unread-use error,
// refuses the send on the line of source's tx.Query.
func refusesTheSend(t *testing.T, root, source string, err error, texts []string) {
	t.Helper()
	refusesAt(t, root, source, "tx.Query", err, texts)
}

// refusesAt fails the test unless err, which is no unread-use error, refuses
// the source of main.go on the line of marker's first use.
func refusesAt(t *testing.T, root, source, marker string, err error, texts []string) {
	t.Helper()
	line := strings.Count(source[:strings.Index(source, marker)], "\n") + 1
	var unread *UnreadUses
	if err == nil || errors.As(err, &unread) || !strings.Contains(err.Error(), fmt.Sprintf("sends at %s:%d ", filepath.Join(root, "main.go"), line)) {
		t.Fatalf("the walk must refuse main.go:%d: %v, %q", line, err, texts)
	}
}

// A phi takes each of its edges, whatever branch leads to it: the then-block
// of c1 || c2 runs where c1 is false and c2 true, so both suffixes are sent
// beside the claims prefix.
func TestSSAPhiTakesEveryEdge(t *testing.T) {
	t.Parallel()
	_, texts, err := walkSupersetTexts(t, supersetSource("", `func Send(ctx context.Context, tx querier, c1, c2 bool) {
	t := "select token from claims"
	if c1 {
		t = "select token from issues"
	}
	w := " where b"
	if c1 || c2 {
		w = " where a"
	}
	tx.Query(ctx, t+w)
}`))
	if err != nil {
		t.Fatal(err)
	}
	holdsEveryText(t, texts, "select token from claims where a", "select token from claims where b")
}

// A load reads each value stored to its memory and, where no store precedes
// it on every path, the zero value: the text below reads s before the store.
func TestSSALoadBeforeEveryStoreReadsTheZeroValue(t *testing.T) {
	t.Parallel()
	_, texts, err := walkSupersetTexts(t, supersetSource("", `func Send(ctx context.Context, tx querier) {
	var s string
	show := func() string { return s }
	t := "select token from claims" + s
	s = " where x"
	_ = show()
	tx.Query(ctx, t)
}`))
	if err != nil {
		t.Fatal(err)
	}
	holdsEveryText(t, texts, "select token from claims")
}

// A captured cell is shared with its closure, not copied at creation. Each
// call can send the zero value or either later stored text.
func TestSSACapturedCellReadsEveryStoreAndTheZeroValue(t *testing.T) {
	t.Parallel()
	_, texts, err := walkSupersetTexts(t, supersetSource("", `func Send(ctx context.Context, tx querier) {
	var suffix string
	send := func() { tx.Query(ctx, "select token from claims"+suffix) }
	send()
	suffix = " where a"
	send()
	suffix = " where b"
	send()
}`))
	if err != nil {
		t.Fatal(err)
	}
	holdsEveryText(t, texts,
		"select token from claims",
		"select token from claims where a",
		"select token from claims where b")
}

// Finite execution does not run a call outside the input, an interface call
// or a call of an unread function value, so memory such a call can reach
// through its arguments is unread after it, and a text that reads it refuses
// at its send.
func TestSSAExecutionLeavesMemoryAnUnrunCallReachesUnread(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, imports, declarations, parameters, call string }{
		{"outside call", `; "encoding/json"`, "", "input []byte", "json.Unmarshal(input, &s)"},
		{"interface call", "", "type decoder interface{ Decode(*string) }\n", "d decoder", "d.Decode(&s)"},
		{"unresolved call", "", "", "decode func(*string)", "decode(&s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := supersetSource(tc.imports, tc.declarations+`func Send(ctx context.Context, tx querier, `+tc.parameters+`) {
	s := "select token from claims where a"
	`+tc.call+`
	suffix := ""
	for i := 0; i < 2; i++ {
		suffix += " "
	}
	tx.Query(ctx, s+suffix)
}`)
			root, texts, err := walkSupersetTexts(t, source)
			refusesTheSend(t, root, source, err, texts)
		})
	}
}

// strconv.FormatInt is read under each base its call can take: bases 2
// through 10 keep its placeholder, and a base outside them refuses the send.
func TestSSAFormatIntReadsEachBase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ other, want string }{
		{"8", "select token from claims limit {strconv.FormatInt()}"},
		{"16", ""},
	} {
		t.Run("base 10 or "+tc.other, func(t *testing.T) {
			t.Parallel()
			source := supersetSource(`; "strconv"`, `func read(ctx context.Context, tx querier, n int64, b bool) {
	base := 10
	if b {
		base = `+tc.other+`
	}
	tx.Query(ctx, "select token from "+string(table)+" limit "+strconv.FormatInt(n, base))
}
func init() { read(context.Background(), nil, 1, true); read(context.Background(), nil, 2, false) }`)
			root, texts, err := walkSupersetTexts(t, source)
			if tc.want == "" {
				refusesTheSend(t, root, source, err, texts)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			holdsEveryText(t, texts, tc.want)
		})
	}
}

// A helper's text that joins a value its caller's caller gives with one its
// caller gives is sent, and the walk lists it.
func TestSSAHelperTextJoinsValuesOfNestedCallers(t *testing.T) {
	t.Parallel()
	_, texts, err := walkSupersetTexts(t, supersetSource("", `func helper(ctx context.Context, tx querier, x, y string) { tx.Query(ctx, x+y) }
func middle(ctx context.Context, tx querier, x string) { helper(ctx, tx, x, " where a") }
func Send(ctx context.Context, tx querier) { middle(ctx, tx, "select token from "+string(table)) }`))
	if err != nil {
		t.Fatal(err)
	}
	holdsEveryText(t, texts, "select token from claims where a")
}
