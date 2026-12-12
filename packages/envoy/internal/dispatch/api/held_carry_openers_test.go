package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows below hold, in another session, the lock of the list of terms of the root ACME-1
// (specTermsKey) while a write restores an issue's withdrawn approval request and, in the same
// transaction, carries the person's approval to the version a settlement wrote while the issue was
// closed (recordRestoredAsksTx, docs.Service.FollowClosedIssueVersions, carryBreaksForm): the
// reopen through PATCH /api/v1/issues/{key} (writeIssueAgainOnStale) and the ask repair's restore
// of an issue a build older than the restore reopened (repairIssueAsksOf). The reopen holds that
// lock before its transaction begins, after its documents' rooms (docs.LiveWriteReservation.Steps);
// the repair's attempt only tries it inside its transaction (withPreparedWrite), rolls back where
// another holds it and waits for it with no transaction open. A build before this one waited for
// it inside the transaction of each.

// carriedRestoreTable is the first table the carry writes once it holds the lock: the review it
// carries in the person's name.
const carriedRestoreTable = "artifact_reviews"

// carryOpener is a write that restores an issue's withdrawn approval request and carries an
// approval in the same transaction, and how to ready one call of it.
type carryOpener struct {
	name  string
	ready func(t *testing.T) carryOpenerCall
}

// carryOpenerCall is one readied call of an opener: the fixture's database, the store of the one
// connection the call runs on and that connection's backend, the call under a context, which
// answers nil where it succeeded, what it must have written once it did, and what a call that did
// not must have left as it was.
type carryOpenerCall struct {
	database  *store.Store
	callStore *store.Store
	pid       uint32
	run       func(context.Context) error
	wrote     func(t *testing.T)
	untouched func(t *testing.T)
}

func carryOpeners() []carryOpener {
	return []carryOpener{
		{name: "reopen/writeIssueAgainOnStale", ready: readyCarriedReopen},
		{name: "ask-repair/repairIssueAsksOf", ready: readyCarriedRepair},
	}
}

// carriedRestoreRoot is the root the fixture's issue is under, whose list of terms the rows hold.
const carriedRestoreRoot = "ACME-1"

// The approved text of the fixture's spec, and the text the asking agent changed it to.
const (
	carriedRestoreApproved = "# The Spec\n\nThe covered design.\n"
	carriedRestoreChanged  = "# The Spec\n\nA different design.\n"
)

// carriedRestore is an issue under ACME-1 whose spec alice approved at version 1 and the asking
// agent changed at a later version, whose approval request of that version the close withdrew,
// and whose approved text alice's browser wrote back while the issue was closed, which the
// settlement on the closed issue saved as version closed, carrying nothing
// (versionWrite.closedIssue). A restore of the request then moves it to version closed and carries
// alice's approval of version 1 to it, which answers the request Approve in her name.
type carriedRestore struct {
	tree    specFormTree
	issue   string
	spec    string
	request string
	closed  int
	reviews int
}

// newCarriedRestore readies a carriedRestore. The settle delay is past the run, so only the test
// settles the spec, and no settlement takes the held lock beside the call.
func newCarriedRestore(t *testing.T) carriedRestore {
	t.Helper()
	ctx := context.Background()
	tree := newSpecFormTree(t, testServerOptions{specRoots: carriedRestoreRoot, documentSocket: true, settle: time.Hour})
	documents := tree.deps.Docs.(*docs.Service)
	issue := createFormIssue(t, tree.handler, tree.root, "A covered spec carried at its restore", carriedRestoreApproved)
	spec := issue.PrimaryArtifactID
	approveFormDocument(t, tree.handler, spec)
	uploadFormDocument(t, tree.handler, issue.Key, "spec.md", carriedRestoreChanged)
	request := requireFormRequestOpened(t, requestFormApproval(t, tree.handler, spec, nil)).Ask
	peer := connectBrowserPeer(t, documents, spec)
	closeIssueThroughPatch(t, tree.handler, tree.database, issue.Key)
	if err := documents.SettleIssueDocuments(ctx, issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	awaitSettled(t, tree.database, spec)
	stored := storedUpdateCount(t, tree.database, spec)
	peer.edit(t, replaceParagraphText("A different design.", "The covered design."))
	peer.barrier(t)
	awaitStoredUpdates(t, tree.database, spec, stored+1)
	if err := documents.SettleIssueDocuments(ctx, issue.Key); err != nil {
		t.Fatalf("settle the closed issue's edit: %v", err)
	}
	awaitSettled(t, tree.database, spec)

	f := carriedRestore{tree: tree, issue: issue.Key, spec: spec, request: request.ID}
	read := readApproval(t, tree.handler, spec)
	if read.Approval == nil || read.Approval.State != "stale" || read.Approval.LatestVersion <= request.Approval.Version {
		t.Fatalf("the spec after the closed issue's settlement = %s, want stale at a version above the %d the request names", describeApproval(read), request.Approval.Version)
	}
	f.closed = read.Approval.LatestVersion
	if written, approved := versionMarkdown(t, tree.handler, spec, f.closed), versionMarkdown(t, tree.handler, spec, 1); written != approved {
		t.Fatalf("the closed issue's settlement wrote version %d reading %q, want version 1's approved text %q", f.closed, written, approved)
	}
	if withdrawn := readBlockAsk(t, tree.handler, f.request); withdrawn.State != "resolved" || withdrawn.Resolution == nil || withdrawn.Resolution.Kind != model.AskResolutionWithdrawn {
		t.Fatalf("the approval request after the close = %s %#v, want withdrawn", withdrawn.State, withdrawn.Resolution)
	}
	f.reviews = artifactReviewCount(t, tree.database, spec)
	return f
}

// requireCarried fails t unless the restore after the issue's event seq reopened the request with
// one ask.opened, carried alice's approval of version 1 to version closed with the restore's reason,
// recorded against the request, and answered the request Approve in her name, naming version
// closed: what the same restore writes with no other session holding the lock.
func (f carriedRestore) requireCarried(t *testing.T, seq int) {
	t.Helper()
	if opened := askEventsAfter(t, f.tree.database, f.issue, seq, f.request, "ask.opened"); opened != 1 {
		t.Fatalf("the restore appended %d ask.opened events of the request, want 1", opened)
	}
	requireReviewCarriedWith(t, f.tree.handler, f.spec, f.closed, 1, restoreSentence(1), &f.request)
	answered := readBlockAsk(t, f.tree.handler, f.request)
	if answered.State != "answered" || answered.Answer == nil || answered.Answer.User != "alice" ||
		!reflect.DeepEqual(answered.Answer.Selected, []string{docs.ApprovalOptionApprove}) ||
		answered.Answer.Text == nil || *answered.Answer.Text != restoreSentence(1) {
		t.Fatalf("the request after the restore = %s answer %#v, want answered %s by alice with the restore's reason", answered.State, answered.Answer, docs.ApprovalOptionApprove)
	}
	if answered.Approval == nil || answered.Approval.Version != f.closed {
		t.Fatalf("the request after the restore names %#v, want version %d", answered.Approval, f.closed)
	}
}

// requireUntouched fails t unless nothing after the issue's event seq restored the request or
// carried the approval: the request is still withdrawn, no ask.opened names it, the spec has the
// reviews it had and still reads stale at version closed.
func (f carriedRestore) requireUntouched(t *testing.T, seq int) {
	t.Helper()
	if withdrawn := readBlockAsk(t, f.tree.handler, f.request); withdrawn.State != "resolved" || withdrawn.Resolution == nil || withdrawn.Resolution.Kind != model.AskResolutionWithdrawn {
		t.Fatalf("the request after the cancelled restore = %s %#v, want still withdrawn", withdrawn.State, withdrawn.Resolution)
	}
	if opened := askEventsAfter(t, f.tree.database, f.issue, seq, f.request, "ask.opened"); opened != 0 {
		t.Fatalf("the cancelled restore appended %d ask.opened events of the request, want none", opened)
	}
	if reviews := artifactReviewCount(t, f.tree.database, f.spec); reviews != f.reviews {
		t.Fatalf("the spec has %d reviews after the cancelled restore, want the %d it had", reviews, f.reviews)
	}
	if read := readApproval(t, f.tree.handler, f.spec); read.Approval == nil || read.Approval.State != "stale" || read.Approval.LatestVersion != f.closed {
		t.Fatalf("the spec after the cancelled restore = %s, want still stale at version %d", describeApproval(read), f.closed)
	}
}

// readyCarriedReopen readies alice's reopen of the issue through PATCH /api/v1/issues/{key} on a
// server of one connection of its own (heldWaitHandler).
func readyCarriedReopen(t *testing.T) carryOpenerCall {
	t.Helper()
	f := newCarriedRestore(t)
	handler, callStore, pid := heldWaitHandler(t, f.tree.deps)
	seq := lastIssueSeq(t, f.tree.database, f.issue)
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]string{"status": "todo"}, "alice")
	return carryOpenerCall{
		database: f.tree.database, callStore: callStore, pid: pid,
		run: func(ctx context.Context) error {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request.WithContext(ctx))
			if response.Code != http.StatusOK {
				return fmt.Errorf("the reopen answered %d: %s", response.Code, response.Body.String())
			}
			return nil
		},
		wrote: func(t *testing.T) { t.Helper(); f.requireCarried(t, seq) },
		untouched: func(t *testing.T) {
			t.Helper()
			f.requireUntouched(t, seq)
			var closed bool
			if err := f.tree.database.Pool.QueryRow(context.Background(), `select closed_at is not null from issues where key = $1`, f.issue).Scan(&closed); err != nil || !closed {
				t.Fatalf("the issue after the cancelled reopen reads closed %t (%v), want still closed", closed, err)
			}
		},
	}
}

// readyCarriedRepair readies the ask repair's pass (RepairIssueAsks) over the issue, which a build
// older than the restore reopened, leaving its asks withdrawn, as
// TestAReopenJudgesTheVersionsThatTheRequestNamesOnceItMoves reopens it, on a store of one
// connection of its own (oneConnectionStore).
func readyCarriedRepair(t *testing.T) carryOpenerCall {
	t.Helper()
	f := newCarriedRestore(t)
	if _, err := f.tree.database.Pool.Exec(context.Background(), `update issues set status = 'todo', closed_at = null, updated_at = now() where key = $1`, f.issue); err != nil {
		t.Fatalf("reopen %s as an older build does: %v", f.issue, err)
	}
	appendIssueEvent(t, repairFixture{database: f.tree.database, deps: f.tree.deps}, f.issue, "issue.updated", "todo", repairActor("session-reopener"))
	seq := lastIssueSeq(t, f.tree.database, f.issue)
	callStore, pid := oneConnectionStore(t, f.tree.deps)
	deps := f.tree.deps
	deps.Store = callStore
	return carryOpenerCall{
		database: f.tree.database, callStore: callStore, pid: pid,
		run: func(ctx context.Context) error {
			repaired, err := RepairIssueAsks(ctx, deps, nil)
			if err != nil {
				return err
			}
			if repaired.Restored != 1 || repaired.LeftResolved != 0 {
				return fmt.Errorf("the repair pass restored %d asks and left %d resolved, want the one request restored", repaired.Restored, repaired.LeftResolved)
			}
			return nil
		},
		wrote:     func(t *testing.T) { t.Helper(); f.requireCarried(t, seq) },
		untouched: func(t *testing.T) { t.Helper(); f.requireUntouched(t, seq) },
	}
}

// replaceParagraphText is a browser edit that sets the text of the first paragraph that is the one
// text run from to to.
func replaceParagraphText(from, to string) func(*pmdoc.Node) error {
	return func(tree *pmdoc.Node) error {
		var text *pmdoc.Node
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "paragraph" && len(node.Children) == 1 && node.Children[0].Text == from {
				text = node.Children[0]
			}
			return text == nil
		})
		if text == nil {
			return fmt.Errorf("no paragraph is the one text run %q", from)
		}
		text.Text = to
		return nil
	}
}

// TestTheCarryOpenersWaitForTheListOfTermsOutsideTheirTransactions holds the list of terms of
// ACME-1 for storetest.HeldWaitSpan once each opener's backend queues behind it, requires every
// sample of that backend to show no transaction older than storetest.HeldWaitTransactionBound and
// its wait to be on the lock's hold statement, and the waiting request and the carried review, the
// write the lock protects, to run in different virtualtransactions; once the lock is let go the
// opener restores the request and carries the approval as it does with no holder.
func TestTheCarryOpenersWaitForTheListOfTermsOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over
	// a hold of 5.5 s.
	key := specTermsKey(carriedRestoreRoot)
	for _, opener := range carryOpeners() {
		t.Run(opener.name, func(t *testing.T) {
			call := opener.ready(t)
			got, samples := storetest.HoldPastTries(t, call.database, call.pid, storetest.HeldKey(key).Writing(carriedRestoreTable), func() error {
				return call.run(context.Background())
			})
			samples.RequireOutside(t, key.Session)
			if got != nil {
				t.Fatalf("the opener after the hold: %v", got)
			}
			call.wrote(t)
		})
	}
}

// TestTheCarryOpenersUnderContentionWaitOutsideTheirWritingTransaction drives each opener once
// under contention (storetest.ContendedWrite): the list of terms is held until a sample of pg_locks
// sees the opener's backend wait for it, and a SHARE lock on artifact_reviews holds the carried
// review back until a sample sees it. The waiting request and the review run in different
// virtualtransactions, and the opener restores and carries as it does with no holder.
func TestTheCarryOpenersUnderContentionWaitOutsideTheirWritingTransaction(t *testing.T) {
	t.Parallel()
	key := specTermsKey(carriedRestoreRoot)
	for _, opener := range carryOpeners() {
		t.Run(opener.name, func(t *testing.T) {
			t.Parallel()
			call := opener.ready(t)
			got, seen := storetest.ContendedWrite(t, call.database, storetest.HeldKey(key).Writing(carriedRestoreTable), func() error {
				return call.run(context.Background())
			})
			seen.RequireSeparate(t)
			if got != nil {
				t.Fatalf("the opener under contention: %v", got)
			}
			call.wrote(t)
		})
	}
}

// TestACarryOpenerCancelledWhileItWaitsForTheListOfTermsHoldsNothing cancels each opener while its
// backend waits for the held list of terms, outside its transaction: the opener fails, its backend
// holds no advisory lock and no transaction once it has answered, its connection is back in its
// pool, once the holder lets go no session holds the lock, and the request is still withdrawn with
// nothing carried.
func TestACarryOpenerCancelledWhileItWaitsForTheListOfTermsHoldsNothing(t *testing.T) {
	t.Parallel()
	key := specTermsKey(carriedRestoreRoot)
	for _, opener := range carryOpeners() {
		t.Run(opener.name, func(t *testing.T) {
			t.Parallel()
			call := opener.ready(t)
			holder := heldWaitHolder(t, call.database, key)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			answered := make(chan error, 1)
			go func() { answered <- call.run(ctx) }()
			if err, early := storetest.WaitForQueuedBehind(t, holder, call.pid, answered); early {
				t.Fatalf("the opener answered (%v) before it queued behind the held lock", err)
			}
			cancel()
			if err := testwait.Receive(t, "the cancelled opener to answer", answered); err == nil {
				t.Fatal("the cancelled opener succeeded, want a failure")
			}
			requireHoldsNothing(t, call.database, call.callStore, call.pid)
			var open bool
			if err := call.database.Pool.QueryRow(context.Background(), `
				select exists (select from pg_stat_activity where pid = $1 and xact_start is not null)
			`, call.pid).Scan(&open); err != nil || open {
				t.Fatalf("backend %d has a transaction open after the cancelled opener answered (%t, %v)", call.pid, open, err)
			}
			if err := holder.Rollback(context.Background()); err != nil {
				t.Fatalf("release the held lock: %v", err)
			}
			requireKeyFree(t, call.database, key)
			call.untouched(t)
		})
	}
}
