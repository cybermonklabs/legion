package claimwalk

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const collectionHead = `
type querier interface {
	Exec(any, string, ...any) (any, error)
	Query(any, string, ...any) (any, error)
}

func main() {}
`

// clauses returns new memory on every call; run sends each element.
const collectionHelpers = `
func clauses(where string) []string {
	return []string{
		"update claims set state = 'x' where " + where,
		"delete from claims where " + where,
	}
}

func run(ctx any, tx querier, statements []string) {
	for _, statement := range statements {
		tx.Exec(ctx, statement)
	}
}
`

// walkCollection walks collectionHead and body as one main package through
// the public Walk. A body that calls dep.Rewrite imports a dependency, whose
// Rewrite is a call outside the input that writes its argument's first
// element. at gives the location of the line that holds marker.
func walkCollection(t *testing.T, body, marker string) ([]string, string, error) {
	t.Helper()
	files := map[string]string{}
	source := "package main\n"
	if strings.Contains(body, "dep.Rewrite") {
		source += "\nimport \"example.test/dep\"\n"
		files["go.mod"] = "module example\n\ngo 1.27.3\n\nrequire example.test/dep v0.0.0\n\nreplace example.test/dep => ./dependency\n"
		files["dependency/go.mod"] = "module example.test/dep\n\ngo 1.27.3\n"
		files["dependency/dep.go"] = "package dep\n\nfunc Rewrite(statements []string) { statements[0] = \"update claims set state = 'y' where issue = $1\" }\n"
	}
	source += collectionHead + body
	files["main.go"] = source
	root := plantSSA(t, files)
	result, err := Walk(root, "claims")
	var listed []string
	for _, statement := range result.Statements {
		listed = append(listed, statement.Key()+"\t"+statement.Text)
	}
	slices.Sort(listed)
	line := strings.Count(source[:strings.Index(source, marker)], "\n") + 1
	return listed, filepath.Join(root, "main.go") + ":" + strconv.Itoa(line), err
}

func TestSSACollectionAliasProof(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		// want lists each statement as its key and text; a nil want is a
		// refusal at the send that marker locates.
		want   []string
		marker string
	}{
		{
			// The appended text is a local: a literal variadic argument has no
			// SSA source position to associate it with its source use.
			name: "a returned literal appended to and passed on",
			body: collectionHelpers + `
func forward(statements []string) []string { return statements }

func held(ctx any, tx querier) {
	token := "delete from claims where token = $2"
	run(ctx, tx, forward(append(clauses("issue = $1"), token)))
}
`,
			want: []string{
				". held 1\tdelete from claims where issue = $1",
				". held 1\tdelete from claims where token = $2",
				". held 1\tupdate claims set state = 'x' where issue = $1",
			},
		},
		{
			// Each call of clauses makes new memory, so the append on the first
			// result leaves the second one alone.
			name: "two factory calls with one result appended to",
			body: collectionHelpers + `
func separate(ctx any, tx querier) {
	first := clauses("issue = $1")
	second := clauses("tree = $1")
	token := "delete from claims where token = $2"
	first = append(first, token)
	run(ctx, tx, first)
	run(ctx, tx, second)
}
`,
			want: []string{
				". separate 1\tdelete from claims where issue = $1",
				". separate 1\tdelete from claims where token = $2",
				". separate 1\tupdate claims set state = 'x' where issue = $1",
				". separate 2\tdelete from claims where tree = $1",
				". separate 2\tupdate claims set state = 'x' where tree = $1",
			},
		},
		{
			// The program sends the dependency's rewritten first element.
			name: "a call outside the input",
			body: collectionHelpers + `
func rewritten(ctx any, tx querier) {
	statements := clauses("issue = $1")
	dep.Rewrite(statements)
	run(ctx, tx, statements)
}
`,
			marker: "tx.Exec(ctx, statement)",
		},
		{
			name: "an element write after construction",
			body: collectionHelpers + `
func rewritten(ctx any, tx querier) {
	statements := clauses("issue = $1")
	statements[0] = "update claims set state = 'y' where issue = $1"
	run(ctx, tx, statements)
}
`,
			marker: "tx.Exec(ctx, statement)",
		},
		{
			name: "an element write through the second of two parameters",
			body: collectionHelpers + `
func touch(first, second []string) {
	second[0] = "update claims set state = 'y' where issue = $1"
}

func touched(ctx any, tx querier) {
	statements := clauses("issue = $1")
	touch(statements, statements)
	run(ctx, tx, statements)
}
`,
			marker: "tx.Exec(ctx, statement)",
		},
		{
			// The base has room for one element, so the second append
			// overwrites the element the first one appended.
			name: "two appends on one base",
			body: collectionHelpers + `
func twice(ctx any, tx querier) {
	base := clauses("issue = $1")[:1]
	first := append(base, "delete from claims where token = $2")
	second := append(base, "delete from claims where tree = $2")
	run(ctx, tx, first)
	run(ctx, tx, second)
}
`,
			marker: "tx.Exec(ctx, statement)",
		},
		{
			// head shares full's array, so the append writes full[2].
			name: "an append on a head overwrites the full slice",
			body: `
func overwritten(ctx any, tx querier) {
	full := []string{"a", "b", "select token from issues"}
	head := full[:2]
	head = append(head, "select token from claims")
	tx.Query(ctx, full[2])
}
`,
			marker: "tx.Query(ctx, full[2])",
		},
		{
			// An append on nil makes an array with exactly three elements' room.
			name: "an append-created array overwritten through its head",
			body: `
func grown(ctx any, tx querier) {
	var full []string
	full = append(full, "a", "b", "select token from issues")
	head := full[:2]
	head = append(head, "select token from claims")
	tx.Query(ctx, full[2])
}
`,
			marker: "tx.Query(ctx, full[2])",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marker := tc.marker
			if marker == "" {
				marker = "tx.Exec"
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

const builderHead = `package main

import (
	"fmt"
	"strings"
)

var _, _ = fmt.Sprintf, strings.Join

type querier interface{ Query(any, string, ...any) (any, error) }

func main() {}
`

// make with a constant length gives an array allocation and its slice, and
// each element is written through the slice after construction.
func TestSSAConstantLengthBuilderKeepsStoredText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		// want is the text the send carries; "" is a refusal at the send.
		want string
	}{
		{
			name: "returned join",
			body: `
func build() string {
	parts := make([]string, 1)
	parts[0] = "select token from claims where b = 'x'"
	return strings.Join(parts, "")
}

func many(ctx any, tx querier) {
	tx.Query(ctx, build())
}
`,
			want: "select token from claims where b = 'x'",
		},
		{
			name: "formatted zero element",
			body: `
func build() string {
	values := make([]int, 1)
	parts := make([]string, 1)
	parts[0] = "select token from claims where a = '" + fmt.Sprintf("%v", values[0]) + "'"
	return strings.Join(parts, "")
}

func many(ctx any, tx querier) {
	tx.Query(ctx, build())
}
`,
			want: "select token from claims where a = '0'",
		},
		{
			name: "join in the sending function",
			body: `
func many(ctx any, tx querier) {
	parts := make([]string, 1)
	parts[0] = "select token from claims where c = 'x'"
	tx.Query(ctx, strings.Join(parts, ""))
}
`,
			want: "select token from claims where c = 'x'",
		},
		{
			// fmt calls String on number(0), so the program sends
			// "select token from claims".
			name: "custom String method",
			body: `
type number int

func (number) String() string {
	return strings.Join([]string{"select token from", "claims"}, " ")
}

func build() string {
	values := make([]number, 1)
	parts := make([]string, 1)
	parts[0] = fmt.Sprintf("%v", values[0])
	return strings.Join(parts, "")
}

func many(ctx any, tx querier) {
	tx.Query(ctx, build())
}
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := builderHead + tc.body
			root := plantSSA(t, map[string]string{"main.go": source})
			result, err := Walk(root, "claims")
			var texts []string
			for _, statement := range result.Statements {
				texts = append(texts, statement.Text)
			}
			line := strings.Count(source[:strings.Index(source, "tx.Query(")], "\n") + 1
			at := filepath.Join(root, "main.go") + ":" + strconv.Itoa(line)
			if tc.want == "" {
				if !refusedAtSend(err, at) {
					t.Fatalf("the walk must refuse the send at %s; it listed %q: %v", at, texts, err)
				}
				return
			}
			if err != nil || len(texts) != 1 || texts[0] != tc.want {
				t.Fatalf("the walk listed %q: %v; the program sends %q", texts, err, tc.want)
			}
		})
	}
}
