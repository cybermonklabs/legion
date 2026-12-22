// Package testoutbox holds the source inventory the outbox rewrite tests hold their cases to.
package testoutbox

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

var (
	updatePayload = regexp.MustCompile(`(?is)\bupdate\s+(?:public\.)?outbox(?:\s+(?:as\s+)?\w+)?\s+set\b[^;]*\bpayload\s*=`)
	upsertPayload = regexp.MustCompile(`(?is)\binsert\s+into\s+(?:public\.)?outbox\b[^;]*\bdo\s+update\s+set\b[^;]*\bpayload\s*=`)
)

// statementOwners names the functions that run SQL stored in package declarations.
// A source inventory uses the same owner whether the query is inlined or built once.
var statementOwners = map[string]string{
	"internal/record/store.go:claimRowSQL":                               "internal/record/store_outbox_leases.go:ClaimRow",
	"internal/record/store.go:markPauseHeldRowsSQL":                      "internal/record/store_outbox_readers.go:MarkPauseHeldRows",
	"internal/record/store_outbox_leases.go:expediteOutboxSQL":           "internal/record/store_outbox_leases.go:ExpediteOutbox",
	"internal/record/store_outbox_leases.go:finishOutboxDeleteSQL":       "internal/record/store_outbox_leases.go:finishLease",
	"internal/record/store_outbox_leases.go:finishOutboxFreeSQL":         "internal/record/store_outbox_leases.go:finishLease",
	"internal/record/store_outbox_leases.go:finishStateRowsSQL":          "internal/record/store_outbox_leases.go:FinishStateRows",
	"internal/record/store_outbox_leases.go:holdOutboxSQL":               "internal/record/store_outbox_leases.go:HoldOutbox",
	"internal/record/store_outbox_leases.go:renewOutboxLeaseSQL":         "internal/record/store_outbox_leases.go:RenewOutboxLease",
	"internal/record/store_outbox_leases.go:retryOutboxSQL":              "internal/record/store_outbox_leases.go:RetryOutbox",
	"internal/record/store_outbox_queue.go:enqueueGatewayClassSQL":       "internal/record/store_outbox_queue.go:enqueueGatewayClass",
	"internal/record/store_outbox_queue.go:enqueueOutboxSQL":             "internal/record/store_outbox_queue.go:EnqueueID",
	"internal/record/store_outbox_queue.go:enqueueGatedStepsSQL":         "internal/record/store_outbox_queue.go:EnqueueGatedSteps",
	"internal/record/store_outbox_queue.go:enqueueProjectControllerSQL":  "internal/record/store_outbox_queue.go:EnqueueProjectController",
	"internal/record/store_outbox_queue.go:enqueueDesignGatesSQL":        "internal/record/store_outbox_queue.go:EnqueueDesignGates",
	"internal/record/store_outbox_queue.go:supersedeTaskBranchHeadsSQL":  "internal/record/store_outbox_queue.go:supersedeTaskBranchHeads",
	"internal/record/store_outbox_queue.go:enqueueStartSQL":              "internal/record/store_outbox_queue.go:EnqueueStart",
	"internal/record/store_outbox_queue.go:dropTreeRecoveryRestartsSQL":  "internal/record/store_outbox_queue.go:DropTreeRecoveryRestarts",
	"internal/record/store_outbox_queue.go:dropStatusWritesSQL":          "internal/record/store_outbox_queue.go:DropStatusWrites",
	"internal/record/store_outbox_queue.go:dropSetBacksOverSQL":          "internal/record/store_outbox_queue.go:DropSetBacksOver",
	"internal/record/store_outbox_queue.go:dropEndedCorePointsSQL":       "internal/record/store_outbox_queue.go:DropEndedCorePoints",
	"internal/record/store_outbox_queue.go:dropOutboxRowSQL":             "internal/record/store_outbox_queue.go:DropOutboxRow",
	"internal/record/store_outbox_queue.go:dropOutboxRowsSQL":            "internal/record/store_outbox_queue.go:DropOutboxRows",
	"internal/record/store_outbox_queue.go:dropUnfencedCheckWakesSQL":    "internal/record/store_outbox_queue.go:DropUnfencedCheckWakes",
	"internal/record/store_outbox_queue.go:nameUndeliveredHookPromptSQL": "internal/record/store_outbox_queue.go:NameUndeliveredHookPrompt",
	"internal/record/merge_reads.go:takeOverMergeReadSQL":                "internal/record/merge_reads.go:TakeOverMergeRead",
	"internal/record/merge_reads.go:refreshMergeReadSQL":                 "internal/record/merge_reads.go:RefreshMergeRead",
	"internal/record/merge_reads.go:cancelMergeReadSQL":                  "internal/record/merge_reads.go:CancelMergeRead",
	"internal/record/merge_reads.go:markMergeUnreadToldSQL":              "internal/record/merge_reads.go:MarkMergeUnreadTold",
	"internal/record/store_outbox_catchups.go:dropCatchUpsSQL":           "internal/record/store_outbox_catchups.go:DropCatchUps",
	"internal/record/store_outbox_catchups.go:releaseHeldCatchUpSQL":     "internal/record/store_outbox_catchups.go:ReleaseHeldCatchUp",
	"internal/record/intake_failures.go:countIntakeGiveUpSQL":            "internal/record/intake_failures.go:countIntakeGiveUp",
	"internal/record/rename.go:renameIssueRepositoryOutboxSQL":           "internal/record/rename.go:RenameIssueRepository",
	"internal/record/run_retro.go:dropRetroQueuedSQL":                    "internal/record/run_retro.go:DropRetroQueued",
	"internal/store/project_release.go:dropTakenReleaseRowsSQL":          "internal/store/project_release.go:dropTakenReleaseRows",
	"internal/store/project_release.go:dropProjectCloseChecksSQL":        "internal/store/project_release.go:dropProjectCloseChecks",
	"internal/store/role_holders.go:enqueueRoleHoldersSQL":               "internal/store/role_holders.go:EnqueueRoleHolders",
}

// StatementOwner answers "<file under packages/daemon>:<function>" for SQL at node.
// An unknown package declaration has no owner; an inventory must not count it as covered.
func StatementOwner(file string, declaration ast.Decl, node ast.Node) string {
	switch decl := declaration.(type) {
	case *ast.FuncDecl:
		return file + ":" + decl.Name.Name
	case *ast.GenDecl:
		for _, spec := range decl.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if ok && len(value.Names) == 1 && node.Pos() >= value.Pos() && node.End() <= value.End() {
				return statementOwners[file+":"+value.Names[0].Name]
			}
		}
	}
	return ""
}

// RunRewrite runs a rewrite case and records its source site only if it ran and did not fail.
// Rewrite cases must not call t.Parallel: RequireRewriteCases reads ran after this returns.
func RunRewrite(t *testing.T, ran *[]string, site, name string, test func(*testing.T)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		defer func() {
			if !t.Skipped() && !t.Failed() {
				*ran = append(*ran, site)
			}
		}()
		test(t)
	})
}

// rewriteOwners are the packages whose rewrite tests hold cases for the payload-writing statements
// in them. A statement in any other package has no test that can hold a case for it.
var rewriteOwners = []string{"internal/record/", "internal/store/"}

// RequireRewriteCases fails t unless the payload-writing statements of the daemon's source in pkg
// (one of rewriteOwners) are, one statement each, the sites of ran, the rewrite cases of pkg that
// passed, and of replacing, its upserts that replace the whole payload. It also fails t for a
// statement outside every owner. A site is "<file under packages/daemon>:<function>".
func RequireRewriteCases(t *testing.T, pkg string, ran, replacing []string) {
	t.Helper()
	if !slices.Contains(rewriteOwners, pkg) {
		t.Fatalf("%s holds no rewrite cases; the owners are %v", pkg, rewriteOwners)
	}
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the daemon source")
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(testcheckout.Runfile(source))))
	found := map[string]int{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".") {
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
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, declaration := range file.Decls {
			ast.Inspect(declaration, func(node ast.Node) bool {
				literal, ok := node.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Errorf("%s: %v", fset.Position(literal.Pos()), err)
					return true
				}
				if !updatePayload.MatchString(text) && !upsertPayload.MatchString(text) {
					return true
				}
				site := StatementOwner(filepath.ToSlash(rel), declaration, literal)
				if site == "" {
					t.Errorf("payload rewrite in %s at %s has no owning function", rel, fset.Position(literal.Pos()))
					return true
				}
				found[site]++
				if !slices.ContainsFunc(rewriteOwners, func(owner string) bool { return strings.HasPrefix(site, owner) }) {
					t.Errorf("payload rewrite %s at %s is in no package whose tests hold rewrite cases", site, fset.Position(literal.Pos()))
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 {
		t.Fatal("no payload-writing statements found")
	}
	covered := map[string]string{}
	for _, site := range ran {
		covered[site] = "a passing rewrite case"
	}
	for _, site := range replacing {
		covered[site] = "a replacing upsert"
	}
	mine := 0
	for site, count := range found {
		if !strings.HasPrefix(site, pkg) {
			continue
		}
		mine++
		how, ok := covered[site]
		switch {
		case !ok:
			t.Errorf("payload rewrite %s has no passing rewrite case and is no replacing upsert", site)
		case count != 1:
			t.Errorf("%s has %d payload-writing statements, want one per case", site, count)
		default:
			t.Logf("payload-writing statement %s: %s", site, how)
		}
	}
	for site, how := range covered {
		if found[site] == 0 {
			t.Errorf("%s names %s, but the source has no payload-writing statement there", how, site)
		}
	}
	if mine == 0 {
		t.Fatalf("found no payload-writing statement in %s: the walk saw none of its files", pkg)
	}
	t.Logf("payload-writing statements in %s: %d", pkg, mine)
}
