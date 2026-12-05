package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// architectOf is the architect claim token of key in the LEGION project.
func architectOf(t *testing.T, key string) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// landClose applies Dispatch's event of key closed at done, written by a person, which lands a
// close the daemon queued as that close's echo does (closeLanded), and mirrors it, keeping the
// parent the copy holds for key; the record then holds the status, as admission's observation of
// the event writes it after the engine's handler (admit's recordObservation), which these tests'
// admission stub does not. The boot's open of each run no start counted comes before it, as before
// every fact applyFacts applies.
func landClose(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	landCloseBy(t, pool, engine, key, false)
}

// landCloseBy is landClose with the event's author: the daemon (daemon true), whose own close
// Dispatch echoes as an event of the daemon's session (intake.DispatchIssue.DaemonActor), or a
// person.
func landCloseBy(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, daemon bool) {
	t.Helper()
	issue := storedIssue(t, pool, key)
	var parent string
	if err := pool.QueryRow(t.Context(), `select coalesce(parent, '') from dispatch_issues where key = $1`, key).Scan(&parent); err != nil {
		t.Fatalf("read the copy's parent of %s: %v", key, err)
	}
	bootBefore(t, pool, engine)
	applyMirrored(t, pool, engine, key+"-done", intake.DispatchIssue{Key: key, ResolvedRepo: issue.Repo, Seq: issue.LastDispatchSeq + 1,
		Type: "issue.closed", Status: "done", Title: issue.Title, Parent: parent, Rank: issue.Rank, DaemonActor: daemon})
	if _, err := pool.Exec(t.Context(), "update issues set status = 'done', dispatch_status = 'done' where key = $1", key); err != nil {
		t.Fatalf("record the observation of %s at done: %v", key, err)
	}
	factLeft(t, pool)
}

// closePass is the decision pass's reading of the closes the project owes (admit's promoteHolds):
// each issue that carries a close the daemon queued or awaits its merge is handed to
// Engine.WriteDueCloses with the pass's chains, in one transaction (store.Transact).
func closePass(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		records := record.NewStore()
		issues, err := records.Issues(ctx, tx)
		if err != nil {
			return fmt.Errorf("list issues: %w", err)
		}
		chains, err := record.ReadChains(ctx, tx, records, "LEGION", nil)
		if err != nil {
			return fmt.Errorf("read the chains: %w", err)
		}
		if _, err := engine.WriteDueCloses(ctx, tx, issues, chains); err != nil {
			return fmt.Errorf("WriteDueCloses: %w", err)
		}
		if err := engine.SettleFact(ctx, tx); err != nil {
			return fmt.Errorf("settle: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// supervisedOps is the op of every supervise row queued for issue, in order.
func supervisedOps(t *testing.T, pool *pgxpool.Pool, issue string) []string {
	t.Helper()
	return outboxStrings(t, pool, `select payload->>'op' from outbox where kind = 'supervise' and issue = $1 order by id`, issue)
}

// close_root writes the close only when Dispatch's copy shows each child of the root done (R24 of
// dispatch://INFRA-3320): a child in icebox, the backlog or triage refuses the call with
// CHILDREN_NOT_DONE naming each child with its status, after R8's codes, and nothing is queued.
// Once each child is done the close is one status write, done with the reason, and the root keeps
// its phase, its claims and its slot until Dispatch shows it done: then it moves to phase done and
// leaves.
func TestCloseRootWaitsForEveryChildDone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1",
		Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	mirrorChild(t, pool, "LEGION-2", "LEGION-1", "icebox", 1)
	mirrorChild(t, pool, "LEGION-3", "LEGION-1", "done", 1)
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	closeRoot := intake.CloseRoot{Issue: "LEGION-1", Reason: "moot", By: architectOf(t, "LEGION-1")}

	message := refusedWith(t, apply("close-held", closeRoot), "CHILDREN_NOT_DONE", "LEGION-2 (icebox)")
	if strings.Contains(message, "LEGION-3") {
		t.Fatalf("the refusal %q names LEGION-3, which is done", message)
	}
	assertOutboxCount(t, pool, "dispatch_status", 0)

	mirrorChild(t, pool, "LEGION-2", "LEGION-1", "done", 2)
	if result := apply("close", closeRoot); result.Refusal != nil {
		t.Fatalf("close refused once each child is done: %+v", result.Refusal)
	}
	apply("close-again", closeRoot)
	want := []record.StatusWrite{record.CloseStatusWrite("done", "in_progress", "Closed by its architect before its first phase: moot", 2)}
	if got := statusWrites(t, pool, "LEGION-1"); !reflect.DeepEqual(got, want) {
		t.Fatalf("status writes = %#v, want the one close, %#v", got, want)
	}
	root := storedIssue(t, pool, "LEGION-1")
	pending := record.PendingClose{Generation: 2, Entry: 1, Kind: "close_root", Reason: "Closed by its architect before its first phase: moot"}
	if root.Phase != phase.Admitted || root.Status != "in_progress" || root.PendingClose == nil || *root.PendingClose != pending {
		t.Fatalf("the root before Dispatch shows done = phase %s, status %s, pending %+v; want it admitted and in_progress with %+v",
			root.Phase, root.Status, root.PendingClose, pending)
	}
	assertOutboxCount(t, pool, "issue_suspend", 0)

	landClose(t, pool, engine, "LEGION-1")
	root = storedIssue(t, pool, "LEGION-1")
	if root.Phase != phase.Done || root.PendingClose != nil {
		t.Fatalf("the root once Dispatch shows done = phase %s, pending %+v; want done with no close pending", root.Phase, root.PendingClose)
	}
	assertOutboxCount(t, pool, "issue_suspend", 1)
}

// The echo of the daemon's own close lands it while the close's own row is still in the outbox:
// Dispatch publishes the event of the write before the outbox has finished the row that made it,
// and the consumer can apply that event first. A close is counted on no record before Dispatch
// shows it (writeClose), so its echo is no earlier step the record has passed, as the echo of a
// write the record counted is while a later write is queued (dispatchIssue): the root moves to
// phase done and leaves, as it does on a person's done, since the daemon acts on a close once
// Dispatch shows the issue done (R20 and R24 of dispatch://INFRA-3320).
func TestTheEchoOfTheDaemonsCloseLandsItWhileItsRowIsStillQueued(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1",
		Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	if result := apply("close", intake.CloseRoot{Issue: "LEGION-1", Reason: "moot", By: architectOf(t, "LEGION-1")}); result.Refusal != nil {
		t.Fatalf("close_root refused: %+v", result.Refusal)
	}
	if got := statusWritesOf(t, pool, "LEGION-1"); !slices.Equal(got, []string{"done"}) {
		t.Fatalf("status writes of LEGION-1 = %v, want the close's row still queued as its echo arrives", got)
	}

	landCloseBy(t, pool, engine, "LEGION-1", true)
	root := storedIssue(t, pool, "LEGION-1")
	if root.Phase != phase.Done || root.PendingClose != nil {
		t.Fatalf("the root once Dispatch echoes the daemon's close = phase %s, pending %+v; want done with no close pending", root.Phase, root.PendingClose)
	}
	assertOutboxCount(t, pool, "issue_suspend", 1)
}

// A merged issue's close waits for each Dispatch child of it that is not done, one in the backlog or
// in icebox included (R24 of dispatch://INFRA-3320; the architect's ruling on the merge of #5975,
// dispatch://INFRA-4730/comment/4bbf10ce-838c-4e72-b3af-418cbffa51da). The merge moves it into
// verifying and queues no close. A read with a child in backlog, and then a read with only a child
// in icebox not done, queue no close, and the wait names the child at its status. The read once each
// child is done queues the close on the issue's checks, once, and the issue leaves verifying only
// when Dispatch shows it done. The project checks nothing in production, whose wait is not this
// test's.
func TestAMergedIssueWaitsInVerifyingForEachChildNotDone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1",
		Project: "LEGION", Title: "Root", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	seedPR(t, pool, record.PullRequest{Repo: "acme/widgets", Number: 42, Issue: "LEGION-1",
		Branch: claim.IssueBranch("LEGION-1"), HeadSHA: "c0de", State: record.PullRequestOpen})
	mirrorChild(t, pool, "LEGION-2", "LEGION-1", "backlog", 1)
	mirrorChild(t, pool, "LEGION-3", "LEGION-1", "icebox", 1)
	now := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3,
		ReviewAppLogin: testReviewApp, Repositories: testRepositories, Clock: func() time.Time { return now }}, nil)
	apply := applyFacts(t, pool, engine)
	dones := func() int {
		t.Helper()
		count := 0
		for _, status := range statusWritesOf(t, pool, "LEGION-1") {
			if status == "done" {
				count++
			}
		}
		return count
	}
	read := func(id string, after time.Duration, children ...dispatch.IssueChild) {
		t.Helper()
		apply(id, intake.CloseChecksRead{Issue: "LEGION-1", Generation: 1, ReadAt: now.Add(after),
			Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: "LEGION-1"}, Children: children}})
	}
	waitsFor := func(when, child, status string) {
		t.Helper()
		got := storedIssue(t, pool, "LEGION-1")
		if got.Phase != phase.Verifying || got.PendingClose != nil || dones() != 0 {
			t.Fatalf("%s: the issue = phase %s, pending %+v, %d done writes; want it waiting in verifying with no close queued",
				when, got.Phase, got.PendingClose, dones())
		}
		stored, err := storedWaitOf(got)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(stored.OpenChildren, func(open record.WaitIssue) bool { return open.Key == child && open.Status == status }) {
			t.Fatalf("%s: the stored wait's open children = %+v, want %s at %s", when, stored.OpenChildren, child, status)
		}
	}

	apply("merged", intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, HeadSHA: "c0de", MergeSHA: "m3r9e"})
	if got := storedIssue(t, pool, "LEGION-1"); got.Phase != phase.Verifying || got.PendingClose != nil || dones() != 0 {
		t.Fatalf("the merged issue = phase %s, pending %+v, %d done writes; want it in verifying with no close queued", got.Phase, got.PendingClose, dones())
	}
	read("read-backlog", time.Second, dispatch.IssueChild{Key: "LEGION-2", Status: "backlog"}, dispatch.IssueChild{Key: "LEGION-3", Status: "icebox"})
	waitsFor("a child in backlog", "LEGION-2", "backlog")

	mirrorChild(t, pool, "LEGION-2", "LEGION-1", "done", 2)
	read("read-icebox", 2*time.Second, dispatch.IssueChild{Key: "LEGION-2", Status: "done"}, dispatch.IssueChild{Key: "LEGION-3", Status: "icebox"})
	waitsFor("only a child in icebox not done", "LEGION-3", "icebox")
	assertCloseWaitsNames(t, pool, "LEGION-1", "LEGION-2 (backlog)", "LEGION-3 (icebox)")
	closePass(t, pool, engine)
	waitsFor("a pass while a child is in icebox", "LEGION-3", "icebox")

	mirrorChild(t, pool, "LEGION-3", "LEGION-1", "done", 2)
	read("read-done", 3*time.Second, dispatch.IssueChild{Key: "LEGION-2", Status: "done"}, dispatch.IssueChild{Key: "LEGION-3", Status: "done"})
	closePass(t, pool, engine)
	if got := dones(); got != 1 {
		t.Fatalf("done writes once each child is done = %d, want the one close on the checks", got)
	}
	if got := storedIssue(t, pool, "LEGION-1"); got.Phase != phase.Verifying || got.PendingClose == nil || got.PendingClose.Kind != closeKindChecks {
		t.Fatalf("the issue before Dispatch shows done = phase %s, pending %+v; want it in verifying with the close on its checks pending", got.Phase, got.PendingClose)
	}

	landClose(t, pool, engine, "LEGION-1")
	if got := storedIssue(t, pool, "LEGION-1"); got.Phase != phase.Done || got.PendingClose != nil {
		t.Fatalf("the issue once Dispatch shows done = phase %s, pending %+v; want done", got.Phase, got.PendingClose)
	}
}

// assertCloseWaitsNames fails the test unless one close-waits notice of issue names each of named
// on a line of its own: a key beneath it, or a child that is not done as "KEY (status)"
// (closeWaitsReason).
func assertCloseWaitsNames(t *testing.T, pool *pgxpool.Pool, issue string, named ...string) {
	t.Helper()
	notices := noticesOfKind(t, pool, issue, "close-waits")
	for _, notice := range notices {
		if !slices.ContainsFunc(named, func(name string) bool { return !strings.Contains(notice.Reason, "\n- "+name+"\n") }) {
			return
		}
	}
	t.Fatalf("close-waits notices of %s = %+v, want one naming each of %s", issue, notices, strings.Join(named, ", "))
}

// A close Dispatch refuses for a child it was not done changes nothing (R24 of
// dispatch://INFRA-3320; intake.CloseRefused): the issue stays in its phase, the mark stays,
// refused, and the architect is told the children Dispatch named. The first pass whose copy shows
// each child the issue then has done queues the close again, once; a child a person unlinked
// since holds it no more. A refusal of a close of an earlier phase entry changes nothing.
func TestARefusedCloseKeepsItsMarkAndIsQueuedAgainOnceEachChildIsDone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1",
		Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	if result := apply("close", intake.CloseRoot{Issue: "LEGION-1", Reason: "moot", By: architectOf(t, "LEGION-1")}); result.Refusal != nil {
		t.Fatalf("close refused: %+v", result.Refusal)
	}
	// A child filed after the close was decided, which Dispatch's refusal names.
	mirrorChild(t, pool, "LEGION-2", "LEGION-1", "triage", 1)

	apply("refused-earlier", intake.CloseRefused{Issue: "LEGION-1", Generation: 1, Entry: 7, Children: []string{"LEGION-2 (triage)"}})
	if got := storedIssue(t, pool, "LEGION-1"); got.PendingClose == nil || got.PendingClose.Refused {
		t.Fatalf("the close after a refusal of another entry = %+v, want it pending and not refused", got.PendingClose)
	}
	apply("refused", intake.CloseRefused{Issue: "LEGION-1", Generation: 1, Entry: 1, Children: []string{"LEGION-2 (triage)"}})
	root := storedIssue(t, pool, "LEGION-1")
	if root.Phase != phase.Admitted || root.Status != "in_progress" || root.PendingClose == nil || !root.PendingClose.Refused {
		t.Fatalf("the root after the refusal = phase %s, status %s, pending %+v; want it unchanged with its close refused", root.Phase, root.Status, root.PendingClose)
	}
	told := noticesOfKind(t, pool, "LEGION-1", "message-refused")
	if len(told) != 1 || !strings.Contains(told[0].Reason, "LEGION-2 (triage)") || !strings.Contains(told[0].Reason, "stays in admitted with its claims and its slot") {
		t.Fatalf("message-refused notices = %+v, want one naming the child and saying the issue stays", told)
	}

	closePass(t, pool, engine)
	if got := len(statusWrites(t, pool, "LEGION-1")); got != 1 {
		t.Fatalf("status writes after a pass with the child open = %d, want only the first close", got)
	}
	// A person unlinks the child, which stays open under no parent.
	mirrorChild(t, pool, "LEGION-2", "", "triage", 2)
	closePass(t, pool, engine)
	closePass(t, pool, engine)
	writes := statusWrites(t, pool, "LEGION-1")
	want := record.CloseStatusWrite("done", "in_progress", "Closed by its architect before its first phase: moot", 1)
	if len(writes) != 2 || writes[1] != want {
		t.Fatalf("status writes = %#v, want the close written again once, %#v", writes, want)
	}
	if got := storedIssue(t, pool, "LEGION-1"); got.PendingClose == nil || got.PendingClose.Refused {
		t.Fatalf("the close written again = %+v, want it pending and no longer refused", got.PendingClose)
	}
	if ops := supervisedOps(t, pool, "LEGION-1"); slices.Contains(ops, "issue_close") {
		t.Fatalf("supervise rows %v, want no claim closed before Dispatch shows done", ops)
	}
}
