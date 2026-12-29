package api

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type branchReadHook struct {
	sha   string
	armed atomic.Bool
	fired atomic.Bool
	then  func()
}

type branchReadHookKey struct{}

func (h *branchReadHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if len(data.Args) == 3 && data.Args[2] == h.sha && strings.Contains(data.SQL, "select on_branch, checked_at from branch_commits") &&
		h.armed.CompareAndSwap(true, false) {
		return context.WithValue(ctx, branchReadHookKey{}, true)
	}
	return ctx
}

func (h *branchReadHook) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(branchReadHookKey{}) != nil {
		h.then()
		h.fired.Store(true)
	}
}

// A close's live read refuses an after-merge check whose only pass is at a commit main does not
// hold, and right after the live read looks that branch row up, another reader stores that main
// holds the commit. The close's own stored decisions, from the pre-run on, all see the pass at the
// merge's basis; the refusal is confirmed against what the live read observed, so the close reads
// the issue again and closes it, on the PATCH and on the status change alike.
func TestARefusalWhoseBranchRowTurnsAfterTheLiveReadIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			const (
				head   = "7f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
				merge  = "7f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f"
				passed = "7f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f"
			)
			hook := &branchReadHook{sha: passed}
			options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind())
			options.store, options.tracer = storetest.Open(t), hook
			handler, _, _, _ := newRegisteredTestServer(t, options)
			database := options.store
			hook.then = func() { writeBranchAnswer(t, database, closeCheckRepo, "main", passed, true) }
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A refused close whose branch row turns after its live read").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="after_merge"`))
			writeKnownMergeOnBase(t, database, closeCheckRepo, 12, head, issue, "main", merge)
			closeHolds(t, database, closeCheckRepo, passed, merge, true)
			writeBranchAnswer(t, database, closeCheckRepo, "main", passed, false)
			closeCheckResult(t, handler, issue, "k9", "pass", passed)
			if stands := checkOf(t, readResults(t, handler, issue), "k9").PassStands; stands.Answer != model.PassStandsNo {
				t.Fatalf("before the close k9 stands %+v, want no", stands)
			}

			hook.armed.Store(true)
			requireTaken(t, "the close", closeRequestClose(t, handler, issue, path.statusChange), http.StatusOK)
			if !hook.fired.Load() {
				t.Error("the close's live read never looked up whether main holds the pass")
			}
			closeCheckStatus(t, database, issue, "done", true)
		})
	}
}

// A close's live read finds an after-merge check not known because GitHub fails to say whether
// the only pass it can place holds the merge (unknown, read_failed), a refusal Dispatch answers as
// unreadable. Before the confirmation another reader stores that main holds a commit where the
// check has a pass and a failure (unknown, pass_and_fail). The answer stays not known but its
// reason changes, so the close reads the issue again and answers the refusal its new read gives:
// 409 ISSUE_CHECKS_NOT_PASSING, not 503 ISSUE_CHECKS_UNREADABLE.
func TestARefusalWhoseReasonChangesBeforeItsConfirmationIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			const (
				merge      = "7e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
				descendant = "7e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e"
				both       = "7e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e"
			)
			handler, database, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main",
				func(base, head string) (int, string) {
					switch {
					case base == descendant && head == merge:
						return http.StatusBadGateway, "Bad Gateway"
					case base == "main" && (head == merge || head == descendant):
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				})
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A refusal whose reason changes before its confirmation").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k9", `when="after_merge"`))
			writeKnownMergeOnBase(t, database, closeCheckRepo, 12, merge, issue, "main", merge)
			unplaced := recordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)
			writeBranchAnswer(t, database, closeCheckRepo, "main", both, false)
			closeHolds(t, database, closeCheckRepo, both, merge, true)
			closeCheckResult(t, handler, issue, "k9", "pass", both)
			closeCheckResult(t, handler, issue, "k9", "fail", both)
			check := checkOf(t, readResults(t, handler, issue), "k9")
			if reason := closeCheckReason(check); check.PassStands.Answer != model.PassStandsUnknown || reason != model.PassStandsReasonReadFailed ||
				len(check.PassStands.Results) != 1 || check.PassStands.Results[0] != unplaced {
				t.Fatalf("before the close k9 stands %+v (close reason %q), want unknown for read_failed on %s", check.PassStands, reason, unplaced)
			}

			var turned atomic.Bool
			served.closeConfirming = func(context.Context, string) func() {
				if turned.CompareAndSwap(false, true) {
					writeBranchAnswer(t, database, closeCheckRepo, "main", both, true)
				}
				return nil
			}
			answer := closeRequestClose(t, handler, issue, path.statusChange)
			closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k9 (unknown, pass_and_fail)")
			if !turned.Load() {
				t.Error("the close confirmed no read: the branch row never turned")
			}
			closeCheckStatus(t, database, issue, "triage", false)
		})
	}
}
