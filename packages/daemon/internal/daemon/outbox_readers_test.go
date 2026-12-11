package daemon

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestEveryReaderOfAnOutboxRowLeavesAnUnreadableRowAlone(t *testing.T) {
	t.Parallel()
	t.Run("earlierNoticeFor", func(t *testing.T) {
		tree := treeSnapshot{earlier: []record.OutboxRow{{
			ID: 1, Issue: "LEGION-208", Kind: record.OutboxKindNotice,
			Payload: []byte(`{"kind":"phase-finished","crit":["probeKey"],"probeKey":1}`),
		}}}
		id, due, held := earlierNoticeFor(tree, claim.Token("legion-LEGION-208-architect"), func(claim.Token) bool { return false })
		if id != 0 || !due.IsZero() || held {
			t.Fatalf("unreadable earlier notice held a later notice: id=%d due=%v held=%v", id, due, held)
		}
	})
	t.Run("finishesItsOwnRow", func(t *testing.T) {
		row := record.OutboxRow{Kind: record.OutboxKindIssueBundle, Issue: "LEGION-208", Payload: []byte(`{"tree":"LEGION-208","crit":["probeKey"],"probeKey":1}`)}
		if finishesItsOwnRow(row) {
			t.Fatal("unreadable row counted as one that finishes itself")
		}
	})
	t.Run("ownerStepOfRow", func(t *testing.T) {
		row := record.OutboxRow{Kind: record.OutboxKindNotice, Payload: []byte(`{"ownerStep":5}`)}
		if ownerStepOfRow(row) != nil {
			t.Fatal("malformed owner step was read")
		}
	})
	t.Run("claimed-row-refusals", func(t *testing.T) {
		row := record.OutboxRow{Kind: "probe_unknown_kind", Issue: "LEGION-208", Payload: []byte(`{}`)}
		r := &outbox{}
		if err := r.run(context.Background(), row); err == nil {
			t.Fatal("run accepted an unreadable claimed row")
		}
		if err := r.finishRefused(context.Background(), row, errors.New("refused")); err == nil {
			t.Fatal("finishRefused accepted an unreadable claimed row")
		}
	})
	// An added reader needs an explicit choice rather than inheriting another reader's behavior.
	choices := map[string]string{
		"daemon/daemon.go:pacedCatchUps":               "skip",
		"daemon/notice_exceptions.go:releaseWaiting":   "skip",
		"daemon/notice_exceptions.go:exceptionNotice":  "not-a-stored-row",
		"daemon/notice_routing.go:earlierNoticeFor":    "skip",
		"daemon/outbox.go:finishRefused":               "never",
		"daemon/outbox.go:run":                         "never",
		"daemon/outbox.go:stateEvents":                 "end-batch",
		"daemon/outbox_lanes.go:finishesItsOwnRow":     "never",
		"daemon/owner_step_notice.go:ownerStepOfRow":   "never",
		"record/intake_failures.go:countIntakeGiveUp":  "skip",
		"record/outbox.go:decodeOutboxJSON":            "decoder",
		"record/project.go:eachSetBack":                "skip",
		"record/store.go:queuedChanges":                "skip",
		"record/store.go:pauseHeldClaim":               "opaque",
		"record/store.go:NameUndeliveredHookPrompt":    "skip",
		"record/store.go:RoleRuns":                     "opaque",
		"record/store.go:QueuedLookStarts":             "opaque",
		"store/workspace_release.go:noReaderNoticeRow": "not-a-stored-row",
	}
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate daemon sources")
	}
	root := filepath.Dir(filepath.Dir(testcheckout.Runfile(file)))
	found := map[string]bool{}
	for _, dir := range []string{"daemon", "record", "store"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if path != filepath.Join(root, dir) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			for _, declaration := range file.Decls {
				fn, ok := declaration.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				key := dir + "/" + filepath.Base(path) + ":" + fn.Name.Name
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					name := ""
					switch fun := call.Fun.(type) {
					case *ast.Ident:
						name = fun.Name
					case *ast.SelectorExpr:
						if pkg, ok := fun.X.(*ast.Ident); ok && (pkg.Name == "record" || pkg.Name == "json") {
							name = pkg.Name + "." + fun.Sel.Name
						}
					}
					match := name == "DecodeOutboxPayload" || name == "record.DecodeOutboxPayload"
					if name == "json.Unmarshal" || name == "json.NewDecoder" {
						for _, arg := range call.Args {
							ast.Inspect(arg, func(n ast.Node) bool {
								selector, ok := n.(*ast.SelectorExpr)
								if !ok || selector.Sel.Name != "Payload" {
									return true
								}
								if base, ok := selector.X.(*ast.Ident); ok && (base.Name == "row" || base.Name == "exception") {
									match = true
								}
								return true
							})
						}
					}
					if match {
						found[key] = true
						if _, ok := choices[key]; !ok {
							t.Errorf("unclassified reader %s at %s", key, fset.Position(call.Pos()))
						}
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for key := range choices {
		if !found[key] {
			t.Errorf("reader table has no site: %s", key)
		}
	}
}
