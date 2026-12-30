package main

import (
	"bytes"
	"errors"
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

var ownWords = []string{`""`, `"an unknown one"`, "name", "digest", "class.migration", "obsoleteHolds", "migrationName(c.pending[applied])", "condition", "kind", "at[0]", "outcomesTable",
	"held.name", "role", "c.database(role)", "c.worker.User", "dump.sha256", "setting.name", "err.Error()", "d.Column", "cmp.Or(d.Expr, d.Column)", "entry.Cause"}
