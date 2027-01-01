package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestAStepThatCannotFinishIsUnknownAlsoAfterALoss(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		fault error
		lost  bool
		code  int
	}{
		"a full disk":                     {&pgconn.PgError{Code: "53100"}, false, exitUnknown},
		"a full disk after a loss":        {&pgconn.PgError{Code: "53100"}, true, exitUnknown},
		"a lock not given in time":        {&pgconn.PgError{Code: "55P03"}, false, exitUnknown},
		"a statement that the store ends": {&pgconn.PgError{Code: "42703"}, false, exitUnknown},
		"the same after a loss":           {&pgconn.PgError{Code: "42703"}, true, exitUnknown},
		"an error of no server":           {errors.New("a value"), false, exitUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			r := &report{out: &out}
			check := &check{report: r}
			if err := r.run("migrate", func() (word, error) {
				if c.lost {
					r.find(nil, "a row is lost")
				}
				return "", c.fault
			}); err != nil {
				t.Fatal(err)
			}
			if err := r.run("diff", check.notRun); err != nil {
				t.Fatal(err)
			}
			if code := r.end("", nil); code != c.code {
				t.Errorf("exit %d, want %d:\n%s", code, c.code, out.String())
			}
			if says := strings.Contains(out.String(), "UNKNOWN: a step could not finish; 1 finding(s) stand in the report, which is incomplete"); says != c.lost {
				t.Errorf("the last line does not tell a complete report from an incomplete one:\n%s", out.String())
			}
		})
	}
}

func TestTwentyDefinitionsArePrintedAndTheOthersAreCounted(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	r := &report{out: &out}
	var lines, want []word
	for i := range 23 {
		lines = append(lines, definition("table", onlyInStore, "public", fmt.Sprintf("t%02d", 22-i)))
		if i < 20 {
			want = append(want, say("definition table t%02d: only in the store", i))
		}
	}
	r.findDefinitions(lines)
	if want := string(joined(want, "\n")) + "\ndefinition more: 3\n"; out.String() != want || len(r.Findings) != 23 {
		t.Errorf("%d findings, and the output is\n%s\nwant 23 and\n%s", len(r.Findings), out.String(), want)
	}
}

func TestARefusedEntryOfTheListIsNamedWithoutItsOwner(t *testing.T) {
	t.Parallel()
	for entry, want := range map[string]string{
		"EXTENSION - dblink ":                             "definition extension dblink: only in the store",
		"MATERIALIZED VIEW DATA public totals someone":    "definition materialized view data totals: only in the store",
		"POLICY other issues readers someone":             "definition policy other.issues.readers: only in the store",
		"PROCEDURE public tidy(integer) someone":          "definition procedure (no plain name): only in the store",
		"PUBLICATION - feed some one":                     "definition publication (no plain name): only in the store",
		"OPERATOR public = someone":                       "definition operator (no plain name): only in the store",
		"A KIND THAT NOBODY KNOWS public secrets someone": "definition object (no plain name): only in the store",
	} {
		if is := dumpedDefinition(kindOfEntry(entry), entry); string(is) != want {
			t.Errorf("%q is printed as %q, want %q", entry, is, want)
		}
	}
}

func TestTheReportPrintsNoTextThatWasNotCleared(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	r := &report{out: &out}
	r.find(nil, "one %s, two %v, three %d", planted, errors.New(planted), 3)
	r.note("%s", []string{planted})
	r.end(t.TempDir(), nil)
	if strings.Contains(out.String(), planted) || !strings.Contains(out.String(), "one (text that was not cleared), two (text that was not cleared), three 3") {
		t.Errorf("the output is %q", out.String())
	}
}

func TestOnlyTheFileOfNamesTurnsStoredTextIntoAWord(t *testing.T) {
	t.Parallel()
	allowed := map[string]int{"names.go": -1, "report.go": -1, "manifest.go": -1}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if _, free := allowed[name]; free || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, is := node.(*ast.CallExpr)
			if !is || len(call.Args) != 1 {
				return true
			}
			if to, is := call.Fun.(*ast.Ident); is && to.Name == "word" && !slices.Contains(ownWords, types.ExprString(call.Args[0])) {
				t.Errorf("%s: word(%s) is on no list of this program's own words", name, types.ExprString(call.Args[0]))
			}
			return true
		})
	}
}

var ownWords = []string{`""`, `"an unknown one"`, "name", "digest", "class.migration", "obsoleteHolds", "migrationName(left[0])", "migrationName(migration)", "one.Table", "cmp.Or(text, string(noWord))", "condition", "kind", "outcomesTable",
	"held.name", "role", "c.database(role)", "c.worker.User", "dump.sha256", "setting.name", "err.Error()", "d.Column", "cmp.Or(d.Expr, d.Column)", "strings.Join(entry.Cause, \", \")", "refusals[at]"}
