package claimwalk

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// argsSendOf is a main package that imports fmt, os, strconv and strings,
// whose Send takes the parameters params beside the context and the querier
// and runs body, and whose main calls Send with args, values the walk does
// not read, such as len(os.Args).
func argsSendOf(params, body, args string) string {
	source := supersetSource(`; "fmt"; "os"; "strconv"; "strings"`, "var _, _, _ = fmt.Sprintf, strconv.Itoa, strings.ToLower\n"+
		"func Send(ctx context.Context, tx querier, "+params+") {\n"+body+"\n}")
	return strings.Replace(source, "func main() {}", "func main() { Send(context.Background(), nil, "+args+") }", 1)
}

// spanRow is a send of body in argsSendOf, whose walk lists want, or refuses
// the send where refused. params and args are n int and len(os.Args) where
// the row names none.
type spanRow struct {
	name, params, body, args string
	want                     []string
	refused                  bool
}

// walkSpanRows walks each row of rows as a subtest.
func walkSpanRows(t *testing.T, rows []spanRow) {
	t.Helper()
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, args := tc.params, tc.args
			if params == "" {
				params, args = "n int", "len(os.Args)"
			}
			source := argsSendOf(params, tc.body, args)
			root, texts, err := walkSupersetTexts(t, source)
			if tc.refused {
				refusesTheSend(t, root, source, err, texts)
			} else if err != nil || !slices.Equal(texts, tc.want) {
				t.Fatalf("the walk gives %v and lists %q, want %q", err, texts, tc.want)
			}
		})
	}
}

// The reading replaces only the spans the walk wrote, never braces of SQL's
// own. An inner string whose braces, in comments, span a statement that
// PostgreSQL 18 reads as reading claims is read as written, so the quote rule
// lists it, as it lists the same string with no braces. A span the walk
// wrote beside such braces in the outer text is replaced alone, and the
// statement between the braces, which the bundled parser refuses, refuses
// the send.
func TestSSAReadsSQLBracesBesideASpanAsWritten(t *testing.T) {
	t.Parallel()
	const inner = "select query_to_xml('select 1 /* { */; select table_to_xml(''cla'' -- n\n''ims''::regclass, true, false, ''''); /* } */', true, false, '')"
	const unbraced = "select query_to_xml('select 1; select table_to_xml(''cla'' -- n\n''ims''::regclass, true, false, '''')', true, false, '')"
	for _, tc := range []struct {
		name, source string
		want         []string
	}{
		{"an inner string", sendOf(inner), []string{flatten(inner)}},
		{"an inner string with no braces", sendOf(unbraced), []string{flatten(unbraced)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, tc.source)
			if err != nil || !slices.Equal(texts, tc.want) {
				t.Fatalf("the walk gives %v and lists %q, want %q", err, texts, tc.want)
			}
		})
	}
	walkSpanRows(t, []spanRow{
		{name: "a span before the braces", params: "n int", args: "len(os.Args)", refused: true,
			body: `	tx.Query(ctx, fmt.Sprintf("select %d /* { */; select table_to_xml('cla' -- n\n'ims'::regclass, true, false, ''); /* } */", n))`},
		{name: "a span after the braces", params: "n int", args: "len(os.Args)", refused: true,
			body: `	tx.Query(ctx, fmt.Sprintf("select 1 /* { */; select table_to_xml('cla' -- n\n'ims'::regclass, true, false, ''); /* } */ limit %d", n))`},
	})
}

// The server reads '-' and a negative value right after it as "--", a line
// comment, where the reading holds a number with no sign. So a span whose
// value can start with '-', a signed integer's from %d or strconv.Itoa,
// right after '-' refuses the send. A span of an unsigned integer or of a
// boolean there reads as before.
func TestSSARefusesASignedSpanRightAfterAMinus(t *testing.T) {
	t.Parallel()
	walkSpanRows(t, []spanRow{
		{name: "a signed integer under %d", params: "n int", args: "len(os.Args)", refused: true,
			body: `	tx.Query(ctx, fmt.Sprintf("select 1-%d /*\n; delete from claims --*/", n))`},
		{name: "strconv.Itoa", params: "n int", args: "len(os.Args)", refused: true,
			body: `	tx.Query(ctx, "select 1-"+strconv.Itoa(n)+" /*\n; delete from claims --*/")`},
		{name: "an unsigned integer", params: "u uint", args: "uint(len(os.Args))", want: []string{"select token from claims limit 1-{uint()}"},
			body: `	tx.Query(ctx, fmt.Sprintf("select token from claims limit 1-%d", u))`},
		{name: "a boolean", params: "b bool", args: "len(os.Args) > 1", want: []string{"select token from claims where 1-{len()}"},
			body: `	tx.Query(ctx, fmt.Sprintf("select token from claims where 1-%t", b))`},
	})
}

// Only the walk writes a mark, so the source cannot write a span that the
// reading would replace while the server reads the text between its marks.
// A constant that holds the marks, constants that are not UTF-8 and join
// into them, a label that holds one, and integers that %c writes as them
// each refuse the send; the unread-use audit reports a constant that holds
// them and reaches no send.
func TestSSARefusesASourceThatWritesAMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, source string }{
		{"a constant", sendOf("select 1 limit \ue000; delete from claims \ue001")},
		{"constants that join into marks", supersetSource("", `var open sqlText = "\xee\x80"
func Send(ctx context.Context, tx querier) {
	tx.Query(ctx, "select 1 limit "+string(open)+"\x80; delete from claims "+string(open)+"\x81")
}`)},
		{"a label", supersetSource(`; "fmt"`, "func Send(ctx context.Context, tx querier, m map[string]int) {\n"+
			"\ttx.Query(ctx, fmt.Sprintf(\"select 1 limit %d; delete from claims -- */\", m[\"\ue001/*\"]))\n}")},
		{"integers under %c", supersetSource(`; "fmt"`, `func Send(ctx context.Context, tx querier) {
	tx.Query(ctx, fmt.Sprintf("select 1 limit %c; delete from claims %c", 0xe000, 0xe001))
}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, texts, err := walkSupersetTexts(t, tc.source)
			refusesTheSend(t, root, tc.source, err, texts)
		})
	}
	t.Run("a constant that reaches no send", func(t *testing.T) {
		t.Parallel()
		_, texts, err := walkSupersetTexts(t, supersetSource("", `var _ = "select token from \ue000x\ue001claims"`))
		var unread *UnreadUses
		if len(texts) != 0 || !errors.As(err, &unread) {
			t.Fatalf("the walk gives %v and lists %q, want an unread use", err, texts)
		}
	})
}

// A text that holds a span holds the span's label where the server holds
// the value's digits, so the walk reads it only through operations that copy
// it whole: concatenation, a conversion between string types, %s and %v,
// strings.Join, strings.ToLower, strings.ToUpper and strings.TrimSpace, a
// store, a pass and the send. Any other operation on it gives an unread
// value, which a send that reads it lists on every path or refuses:
// strings.ReplaceAll, which could put SQL where the server has the digits; a
// comparison, whose branches finite execution then both takes; len, which as
// an index selects every element; a map lookup, an index, a slice, another
// verb and a format. A byte of any string is unread too, and a map literal's
// key must be a constant, which holds no span.
func TestSSAReadsATextThatHoldsASpanOnlyByCopyingIt(t *testing.T) {
	t.Parallel()
	const limit = "select token from claims limit {strconv.Itoa()}"
	walkSpanRows(t, []spanRow{
		{name: "strings.ReplaceAll into a name", refused: true,
			body: `	tx.Query(ctx, "select token from cl"+strings.ReplaceAll(strconv.Itoa(n), "0", "aims"))`},
		{name: "strings.ReplaceAll into a comment", refused: true,
			body: `	tx.Query(ctx, "select 1 -- "+strings.ReplaceAll(strconv.Itoa(n), "0", "\n; delete from claims"))`},
		{name: "a comparison that selects an empty name", refused: true,
			body: `	const table = "claims"
	name := ""
	if strconv.Itoa(n) == "0" {
		name = table
	}
	tx.Query(ctx, "select token from "+name)`},
		{name: "a comparison under finite execution", want: []string{"select token from claims"},
			body: `	const table = "claims"
	name := "issues"
	for i := 0; i < 1; i++ {
		if strconv.Itoa(n) == "0" {
			name = table
		}
	}
	tx.Query(ctx, "select token from "+name)`},
		{name: "len under finite execution", want: []string{"select token from claims"},
			body: `	const table = "claims"
	name := "issues"
	for i := 0; i < 1; i++ {
		if len(strconv.Itoa(n)) == 1 {
			name = table
		}
	}
	tx.Query(ctx, "select token from "+name)`},
		{name: "len as an index", want: []string{"select token from claims"},
			body: `	tables := []string{"issues", "claims"}
	i := len(strconv.Itoa(n))
	tx.Query(ctx, "select token from "+tables[i])`},
		{name: "a map lookup", refused: true,
			body: `	joins := map[string]string{"0": " join claims using (token)"}
	tx.Query(ctx, "select token from issues"+joins[strconv.Itoa(n)])`},
		{name: "a map key", refused: true,
			body: `	joins := map[string]string{strconv.Itoa(n): " join claims using (token)"}
	tx.Query(ctx, "select token from issues"+joins["0"])`},
		{name: "an index", refused: true,
			body: `	tx.Query(ctx, fmt.Sprintf("select token from claims limit %d", strconv.Itoa(n)[0]))`},
		{name: "a slice", refused: true,
			body: `	tx.Query(ctx, "select token from claims limit "+strconv.Itoa(n)[:0])`},
		{name: "%q", refused: true,
			body: `	tx.Query(ctx, fmt.Sprintf("select token from claims limit %q", strconv.Itoa(n)))`},
		{name: "a width", refused: true,
			body: `	tx.Query(ctx, fmt.Sprintf("select token from claims limit %.1s", strconv.Itoa(n)))`},
		{name: "a format", refused: true,
			body: `	tx.Query(ctx, fmt.Sprintf("select token from claims limit "+strconv.Itoa(n)+" offset %d", 1))`},
		{name: "a byte of a known string", refused: true,
			body: `	_ = n
	tx.Query(ctx, fmt.Sprintf("select token from cl%cims", "xa"[1]))`},
		{name: "concatenation", want: []string{limit},
			body: `	tx.Query(ctx, "select token from claims limit "+strconv.Itoa(n))`},
		{name: "a conversion between string types", want: []string{limit},
			body: `	tx.Query(ctx, string(sqlText("select token from claims limit "+strconv.Itoa(n))))`},
		{name: "a conversion through bytes", refused: true,
			body: `	tx.Query(ctx, string([]byte("select token from claims limit "+strconv.Itoa(n))))`},
		{name: "strings.TrimSpace", want: []string{limit},
			body: `	tx.Query(ctx, "select token from claims limit "+strings.TrimSpace(strconv.Itoa(n)))`},
		{name: "strings.Join", want: []string{limit + " offset {strconv.Itoa()}"},
			body: `	tx.Query(ctx, strings.Join([]string{"select token from claims limit", strconv.Itoa(n), "offset", strconv.Itoa(n)}, " "))`},
		{name: "%s", want: []string{limit},
			body: `	tx.Query(ctx, fmt.Sprintf("select token from claims limit %s", strconv.Itoa(n)))`},
		{name: "%v", want: []string{limit},
			body: `	tx.Query(ctx, fmt.Sprintf("select token from claims limit %v", strconv.Itoa(n)))`},
		{name: "strings.ToUpper", want: []string{"SELECT TOKEN FROM CLAIMS LIMIT {STRCONV.ITOA()}"},
			body: `	tx.Query(ctx, strings.ToUpper("select token from claims limit "+strconv.Itoa(n)))`},
		{name: "strings.ToLower", want: []string{"select token from claims limit {strconv.itoa()}"},
			body: `	tx.Query(ctx, strings.ToLower("SELECT token FROM claims LIMIT "+strconv.Itoa(n)))`},
	})
}
