package claimwalk

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// pgLikePackage models platform/pg's typed transaction across a package boundary, as the daemon's
// own does: a constructor closes a sender over the text, the Tx interface sends a statement, and the
// concrete transaction calls the sender. A caller in another package sends a claims read through the
// Tx interface, the shape a typed claims read takes once a daemon caller opens one (no production
// caller opens a typed pg.Tx at this head), so this test
// catches a walk change that hides a typed send.
const pgLikePackage = `package pg

type querier interface {
	Exec(any, string, ...any) (any, error)
	Query(any, string, ...any) (any, error)
}

type Statement struct{ send func(ctx any, q querier) }

func Write(sql string, args ...any) Statement {
	return Statement{send: func(ctx any, q querier) { q.Exec(ctx, sql, args...) }}
}

type Tx interface{ Exec(ctx any, s Statement) }

type tx struct{ raw querier }

func (t *tx) Exec(ctx any, s Statement) { s.send(ctx, t.raw) }

func Open(raw querier) Tx { return &tx{raw: raw} }
`

// walkCrossPackage walks a main package that imports pgLikePackage as example/pg, with body in
// main. marker names the line the test expects a refusal at. pg is a package of the same module,
// as platform/pg is of the daemon module, so the walk reads into it.
func walkCrossPackage(t *testing.T, body, marker string) ([]string, string, error) {
	t.Helper()
	source := "package main\n\nimport \"example/pg\"\n\nfunc main() {}\n" + body
	files := map[string]string{
		"go.mod":   "module example\n\ngo 1.27.3\n",
		"main.go":  source,
		"pg/pg.go": pgLikePackage,
	}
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

func TestATypedClaimsReadAcrossPackagesIsListed(t *testing.T) {
	t.Parallel()
	t.Run("a constant typed claims read is listed", func(t *testing.T) {
		listed, _, err := walkCrossPackage(t, `
func held(ctx any, t pg.Tx) {
	t.Exec(ctx, pg.Write("select token from claims where issue = $1"))
}
`, "pg.Write")
		want := []string{". held 1\tselect token from claims where issue = $1"}
		if err != nil || !slices.Equal(listed, want) {
			t.Fatalf("the walk listed %q: %v; want %q", listed, err, want)
		}
	})
	t.Run("a typed send of non-constant text is refused", func(t *testing.T) {
		listed, at, err := walkCrossPackage(t, `
func held(ctx any, t pg.Tx, input []byte) {
	t.Exec(ctx, pg.Write(string(input)))
}
`, "pg.Write(string(input))")
		if !refusedAtSend(err, at) {
			t.Fatalf("the walk must refuse the non-constant text at %s; it listed %q: %v", at, listed, err)
		}
	})
}
