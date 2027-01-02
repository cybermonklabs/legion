package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestLinkReadUsesTheDebtFloorIndependentlyOfTheLifecycleCursor(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	key := reconcileRunning
	event := rig.client.linkPullRequest(t, key, aloneLinkURL)
	if _, err := rig.w.pool.Exec(t.Context(), `update issues set last_dispatch_seq = 3, links_seq = 1, links_owed_seq = 2 where key = $1`, key); err != nil {
		t.Fatal(err)
	}
	rig.w.payLinkDebt(t.Context(), true)
	linked(t, rig, key, "the link read at revision 2 below the lifecycle cursor at 3", linkedPull{Repo: "acme/widgets", Number: 8})
	assertLinkDebt(t, rig, key, event.Seq, event.Seq)
	if got := readIssue(t, rig.w.pool, key); got.LastDispatchSeq != 3 {
		t.Fatalf("paying link debt changed the independent lifecycle cursor: %+v", got)
	}
}

func TestAnOwnRowReadRepairsTheSameLinkRevision(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	key := reconcileRunning
	event := rig.client.linkPullRequest(t, key, aloneLinkURL)
	takeFixtureLinkRead(t, rig, key)
	assertLinkDebt(t, rig, key, event.Seq, event.Seq)
	if _, err := rig.w.pool.Exec(t.Context(), `delete from pull_request_links where issue = $1 and number = 8`, key); err != nil {
		t.Fatal(err)
	}
	linkedAll(t, rig, key, "the seeded lost same-revision link")
	takeFixtureLinkRead(t, rig, key)
	linked(t, rig, key, "repair at the same local link revision", linkedPull{Repo: "acme/widgets", Number: 8})
	assertLinkDebt(t, rig, key, event.Seq, event.Seq)
	takeFixtureLinkRead(t, rig, key)
	linked(t, rig, key, "repeat the same-revision repair", linkedPull{Repo: "acme/widgets", Number: 8})
}

func TestAPreviouslyAcknowledgedCloseLeavesLinkDebtForTheNextRuntime(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	old := rig.w
	oldLife, stopOld := context.WithCancel(t.Context())
	t.Cleanup(stopOld)
	old.life, old.taskIssues.life = oldLife, oldLife
	const key = reconcileRunning
	if _, err := old.pool.Exec(t.Context(), `update issues set links_seq = 1 where key = $1`, key); err != nil {
		t.Fatal(err)
	}
	showAloneLink(rig, key)
	event := issueEvent(key, 2, "issue.closed", aPerson, map[string]any{"key": key, "title": key, "status": record.DoneStatus,
		"rank": "A", "resolved_repo": "acme/widgets", "labels": []string{dispatch.LegionLabel}, "closed_at": catchUpClock(),
		"external_links": []dispatch.IssueLink{{URL: aloneLinkURL}}, "changed": []string{"status", "closed_at"}})
	rig.client.logs = map[string][]json.RawMessage{key: {event}}
	rig.client.listed[0].Status, rig.client.listed[0].LastSeq = record.DoneStatus, 2
	deliverEntryHint(t, old, intake.IssueHint{Issue: key, Kind: "issue.closed", Revision: 2, Event: 1002})
	id := intake.DispatchEventID(1002)
	seen, err := intake.Applied(t.Context(), old.pool, "dispatch", []string{id})
	if err != nil || !seen[id] {
		t.Fatalf("the acknowledged close has no committed receipt: %v", err)
	}
	assertLinkDebt(t, rig, key, 1, 2)
	linkedAll(t, rig, key, "after the close acknowledgment and before the next runtime starts")
	if got := readIssue(t, old.pool, key); got.LastDispatchSeq != 2 || got.Status != record.DoneStatus {
		t.Fatalf("the old runtime did not take the close before its acknowledgment: %+v", got)
	}
	stopOld()

	var firstPassLog syncBuffer
	fresh := &workflowRuntime{pool: old.pool, records: old.records, dispatch: old.dispatch,
		log: slog.New(slog.NewJSONHandler(&firstPassLog, nil)), dispatchProject: old.dispatchProject,
		issueReconcileWake: make(chan struct{}, 1), linkDebtWake: make(chan struct{}, 1)}
	fresh.engine = workflow.New(fresh.records, workflow.Config{Project: fresh.dispatchProject, Repositories: testRepositories}, fresh.log, workflowtest.Core)
	fresh.taskIssues = &taskIssueQueue{work: fresh}
	fresh.engine.UseNativeLinks(workflow.NativeLinks{Owns: fresh.nativeLinkIssue, Owed: fresh.wakeLinkDebt})
	loop, cancel := context.WithCancel(t.Context())
	done, armed := make(chan struct{}), make(chan struct{}, 1)
	fresh.recheckAfter = func(time.Duration) <-chan time.Time {
		select {
		case armed <- struct{}{}:
		default:
		}
		return make(chan time.Time)
	}
	go func() {
		defer close(done)
		fresh.runIssueReconciliation(loop, nil, time.Now)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the replacement issue read loop to end", done)
	}()
	testwait.Receive(t, "the replacement runtime to finish boot and arm the link timer", armed)
	linked(t, rig, key, "boot selection of a committed close's debt without another notification", linkedPull{Repo: "acme/widgets", Number: 8})
	assertLinkDebt(t, rig, key, 2, 2)
	t.Log(firstPassLog.String())
}

func TestGapListingNotesDebtForAnOtherwiseLevelRecordedIssue(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	key := reconcileRunning
	rig.client.move(t, key, "title", func(*dispatch.IssueSummary) {})
	event := rig.client.linkPullRequest(t, key, aloneLinkURL)
	if _, err := rig.w.pool.Exec(t.Context(), `update issues set last_dispatch_seq = $2, links_seq = 1, links_owed_seq = 0 where key = $1`, key, event.Seq); err != nil {
		t.Fatal(err)
	}
	rig.w.wakeIssueRelist()
	rig.w.reconcileOwed(t.Context())
	assertLinkDebt(t, rig, key, 1, event.Seq)
	linkedAll(t, rig, key, "the gap listing before the own-row read")
	rig.w.payLinkDebt(t.Context(), true)
	linked(t, rig, key, "the gap's first owed pass without notification", linkedPull{Repo: "acme/widgets", Number: 8})
}

func TestAnEqualLinkFactInvalidatesAnOlderReadInFlight(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	key := reconcileRunning
	retro := seedLinkReadRetro(t, rig)
	rig.client.move(t, key, "status", func(s *dispatch.IssueSummary) { s.Status = "retro" })
	rig.client.linkPullRequest(t, key, "https://github.com/acme/widgets/pull/42")
	takeFixtureLinkRead(t, rig, key)
	assertLinkDebt(t, rig, key, 3, 3)
	older := rig.client.linkPullRequest(t, key, aloneLinkURL)
	applyStoredLinkFact(t, rig, older)
	assertLinkDebt(t, rig, key, 3, 4)
	wrapped := &pausedLinkRead{droppingTaskDispatch: rig.w.dispatch.(*droppingTaskDispatch),
		event: older, at: 1, read: make(chan dispatch.Issue, 1), resume: make(chan struct{})}
	rig.w.dispatch = wrapped
	done := make(chan linkDebtPass, 1)
	go func() { done <- rig.w.payLinkDebt(t.Context(), true) }()
	row := testwait.Receive(t, "the older row containing the second link", wrapped.read)
	if len(row.Links) != 2 || row.Links[1].URL != aloneLinkURL {
		t.Fatalf("the in-flight row does not contain the stale pull request: %+v", row.Links)
	}
	rig.client.mu.Lock()
	rig.client.links[key] = rig.client.links[key][:1]
	rig.client.mu.Unlock()
	newer := rig.client.move(t, key, "external_links", func(*dispatch.IssueSummary) {})
	applyStoredLinkFact(t, rig, newer)
	assertLinkDebt(t, rig, key, 3, 5)
	close(wrapped.resume)
	pass := testwait.Receive(t, "the old link writer to reject its stale claim", done)
	if pass.stale != 1 {
		t.Errorf("the older in-flight read was not rejected by the writer: %+v", pass)
	}
	if got := linksOf(t, rig, key); !slices.Equal(got, []linkedPull{{Repo: "acme/widgets", Number: 42}}) {
		t.Errorf("the superseded detail changed the own link set before the retrospective: %v", got)
	}
	finishLinkReadRetro(t, rig, retro, false)
	assertLinkDebt(t, rig, key, 3, 5)
	rig.w.payLinkDebt(t.Context(), true)
	linked(t, rig, key, "the newer same-set row", linkedPull{Repo: "acme/widgets", Number: 42})
	assertLinkDebt(t, rig, key, 5, 5)
}

func applyStoredLinkFact(t *testing.T, rig *issueReconcileRig, event intake.DispatchIssue) {
	t.Helper()
	id := intake.DispatchEventID(1000 + event.Seq)
	rig.client.mu.Lock()
	raw, found, err := storedEvent(rig.client.logs[event.Key], event.Key, 1000+event.Seq)
	rig.client.mu.Unlock()
	if err != nil || !found {
		t.Fatalf("the link fixture did not store %s: %v", id, err)
	}
	fact, _, err := intake.DecodeDispatchEvent(rig.w.dispatchProject, event.Key, raw)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := fact.(intake.DispatchIssue)
	if !ok || !f.LinksKnown || f.Seq != event.Seq {
		t.Fatalf("stored event %s did not decode the intended link-bearing fact: %+v", id, fact)
	}
	if _, err := intake.ApplyFact(t.Context(), rig.w.pool, "dispatch", id, fact, rig.w.handlers...); err != nil {
		t.Fatalf("take stored fact %s: %v", id, err)
	}
	marked, err := intake.Applied(t.Context(), rig.w.pool, "dispatch", []string{id})
	if err != nil || !marked[id] {
		t.Fatalf("stored fact %s did not commit a receipt: %v", id, err)
	}
}

type missingLinkSnapshot struct {
	dispatch.TaskIssueClient
	calls atomic.Int32
}

func (d *missingLinkSnapshot) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	d.calls.Add(1)
	return dispatch.WorkflowSnapshot{}, missingLinkDetail()
}

func missingLinkDetail() error {
	return &dispatch.Error{Status: 404, Code: "NOT_FOUND", Message: "the issue is temporarily missing"}
}

func TestLinkNoticeOwesDebtBeforeAWorkflowSnapshot404(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	key := reconcileRunning
	event := rig.client.linkPullRequest(t, key, aloneLinkURL)
	board := &missingLinkSnapshot{TaskIssueClient: rig.w.taskIssues.client}
	rig.w.taskIssues.client = board
	deliverEntryHint(t, rig.w, intake.IssueHint{Issue: key, Kind: "issue.updated", Revision: event.Seq, Event: 1000 + event.Seq, Links: true})
	if got := board.calls.Load(); got != 1 {
		t.Fatalf("the notification read the workflow snapshot %d times, want one 404", got)
	}
	assertLinkDebt(t, rig, key, 0, event.Seq)
	linkedAll(t, rig, key, "after acknowledgment of the missing workflow snapshot")
}

func TestMissingLinkDetailIsRetriedByTheNextTimer(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	key := reconcileRunning
	event := rig.client.linkPullRequest(t, key, aloneLinkURL)
	rig.client.rowErrs = map[string]error{key: missingLinkDetail()}
	deliverEntryHint(t, rig.w, intake.IssueHint{Issue: key, Kind: "issue.updated", Revision: event.Seq, Event: 1000 + event.Seq, Links: true})
	for range 2 {
		pass := rig.w.payLinkDebt(t.Context(), true)
		if pass.missing != 1 || pass.paid != 0 {
			t.Fatalf("timer pass did not retry the missing detail: %+v", pass)
		}
		assertLinkDebt(t, rig, key, 0, event.Seq)
		linkedAll(t, rig, key, "the missing detail leaves the exact old link set")
	}
	delete(rig.client.rowErrs, key)
	if pass := rig.w.payLinkDebt(t.Context(), true); pass.paid != 1 {
		t.Fatalf("the detail returned but the same runtime did not pay the debt: %+v", pass)
	}
	linked(t, rig, key, "the next timer after the detail comes back", linkedPull{Repo: "acme/widgets", Number: 8})
}

func TestOtherFactsDoNotAccelerateRetriesOfMissingLinkDetail(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	rig.client.mu.Lock()
	rig.client.listed[1].LastSeq = 100
	rig.client.mu.Unlock()
	if _, err := rig.w.pool.Exec(t.Context(), `update issues set last_dispatch_seq = 100 where key = $1`, b); err != nil {
		t.Fatal(err)
	}
	event := rig.client.linkPullRequest(t, a, aloneLinkURL)
	rig.client.rowErrs = map[string]error{a: missingLinkDetail()}
	applyStoredLinkFact(t, rig, event)
	if pass := rig.w.payLinkDebt(t.Context(), true); pass.missing != 1 {
		t.Fatalf("the first timer did not attempt the missing link detail: %+v", pass)
	}
	select {
	case <-rig.w.linkDebtWake:
	default:
		t.Fatal("the first missing issue fact did not wake the lane")
	}
	for i := range 20 {
		fact := rig.client.move(t, b, "title", func(s *dispatch.IssueSummary) { s.Title = fmt.Sprintf("other issue edit %d", i) })
		applyStoredLinkFact(t, rig, fact)
		select {
		case <-rig.w.linkDebtWake:
		default:
			t.Fatalf("the other issue fact at revision %d did not wake the lane", fact.Seq)
		}
		if pass := rig.w.payLinkDebt(t.Context(), false); pass.missing != 0 {
			t.Fatalf("unrelated issue fact at revision %d reran the unchanged missing detail: %+v", fact.Seq, pass)
		}
	}
	_, reads, _ := rig.client.reads()
	if reads[a] != 1 {
		t.Fatalf("the missing detail was read %d times across 20 unrelated fact wakes, want once", reads[a])
	}
	newer := rig.client.move(t, a, "title", func(s *dispatch.IssueSummary) { s.Title = "an actual new revision" })
	applyStoredLinkFact(t, rig, newer)
	if pass := rig.w.payLinkDebt(t.Context(), false); pass.missing != 1 {
		t.Fatalf("a newer revision of the missing issue could not retry it: %+v", pass)
	}
}

func TestLinkDebtProgressesWhileOrdinaryWorkWaitsOnBackoff(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	rig.client.rowErrs = map[string]error{a: errors.New("ordinary issue detail unavailable")}
	rig.w.wakeIssueReconcile(a)
	<-rig.w.issueReconcileWake
	rig.w.reconcileOwed(t.Context())
	if !rig.w.owesIssueReconcile() || len(rig.w.issueReconcileWake) != 0 {
		t.Fatal("the ordinary issue must remain owed on backoff without a pending wake")
	}
	event := rig.client.linkPullRequest(t, b, aloneLinkURL)
	deliverEntryHint(t, rig.w, intake.IssueHint{Issue: b, Kind: "issue.updated", Revision: event.Seq, Event: 1000 + event.Seq, Links: true})
	for range 3 {
		rig.w.payLinkDebt(t.Context(), true)
	}
	linked(t, rig, b, "the link lane must progress beside the ordinary issue's backoff", linkedPull{Repo: "acme/widgets", Number: 8})
}

type linkDebtOrderClient struct {
	dispatch.Client
	read func(string)
}

func (d linkDebtOrderClient) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	d.read(key)
	return d.Client.IssueRow(ctx, key)
}

func TestLinkDebtYieldsAndResumesWhenOrdinaryWorkWakes(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	for _, key := range []string{a, b} {
		url := aloneLinkURL
		if key == b {
			url = "https://github.com/acme/widgets/pull/9"
		}
		event := rig.client.linkPullRequest(t, key, url)
		if err := rig.w.noteLinkDebt(t.Context(), key, event.Seq); err != nil {
			t.Fatal(err)
		}
	}
	var read []string
	if rig.w.owesIssueReconcile() || len(rig.w.issueReconcileWake) != 0 {
		t.Fatal("only link debt should be owed before the first detail read")
	}
	rig.w.dispatch = linkDebtOrderClient{Client: rig.w.dispatch, read: func(key string) {
		read = append(read, key)
		if len(read) == 1 {
			rig.w.wakeIssueReconcile(a)
		}
	}}
	if pass := rig.w.payLinkDebt(t.Context(), true); !pass.yielded || pass.paid != 1 {
		t.Fatalf("a fresh ordinary wake did not yield after the first link key: %+v, reads %v", pass, read)
	}
	linkedAll(t, rig, b, "the remaining key before ordinary reconciliation")
	<-rig.w.issueReconcileWake
	rig.w.reconcileOwed(t.Context())
	rig.w.payLinkDebt(t.Context(), false)
	if !slices.Equal(read, []string{a, a, b}) {
		t.Fatalf("read order = %v, want first link, ordinary reconcile, resumed link", read)
	}
	linked(t, rig, b, "the resumed link pass", linkedPull{Repo: "acme/widgets", Number: 9})
}

func TestHeldLinkIsRecoveredFromItsOwnRowInOnePass(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legacy bool
	}{
		{name: "native-holder"},
		{name: "same-project-legacy-holder", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIssueReconcileRig(t)
			rig.useTaskIssueWorker(t)
			a, b := reconcileRunning, reconcileWaiting
			kept := "https://github.com/acme/widgets/pull/9"
			rig.client.linkPullRequest(t, b, kept)
			held := rig.client.linkPullRequest(t, b, aloneLinkURL)
			takeFixtureLinkRead(t, rig, b)
			if tc.legacy {
				if _, err := rig.w.pool.Exec(t.Context(), `update issues set links_seq = 0, links_owed_seq = 0 where key = $1`, b); err != nil {
					t.Fatal(err)
				}
			}
			rig.client.mu.Lock()
			rig.client.links[b] = rig.client.links[b][:1]
			rig.client.mu.Unlock()
			released := rig.client.move(t, b, "external_links", func(*dispatch.IssueSummary) {})
			wanted := rig.client.linkPullRequest(t, a, aloneLinkURL)
			var reads []string
			rig.w.dispatch = linkDebtOrderClient{Client: rig.w.dispatch, read: func(key string) { reads = append(reads, key) }}
			delivery := intake.IssueHint{Issue: a, Kind: "issue.updated", Revision: wanted.Seq, Event: 1000 + wanted.Seq, Links: true}
			deliverEntryHint(t, rig.w, delivery)
			pass := rig.w.payLinkDebt(t.Context(), true)
			if !slices.Equal(reads, []string{a, b, a}) || released.Seq <= held.Seq {
				t.Fatalf("held link recovery read %v, want requester, current holder, fresh requester: %+v", reads, pass)
			}
			linked(t, rig, a, "one pass with a holder that released the link", linkedPull{Repo: "acme/widgets", Number: 8})
			linked(t, rig, b, "the holder keeps its other link", linkedPull{Repo: "acme/widgets", Number: 9})
			assertLinkDebt(t, rig, a, wanted.Seq, wanted.Seq)
			assertLinkDebt(t, rig, b, released.Seq, released.Seq)
		})
	}
}

type foreignLinkBoard struct {
	dispatch.Client
	row dispatch.Issue
}

func (b foreignLinkBoard) IssueRow(ctx context.Context, issue string) (dispatch.Issue, error) {
	if issue == b.row.Key {
		return b.row, nil
	}
	return b.Client.IssueRow(ctx, issue)
}

func TestOneProjectDoesNotReadOrReleaseAnotherProjectsLink(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a := reconcileRunning
	const foreign = "OTHER-7"
	putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: foreign, Tree: foreign, Project: "OTHER", Title: foreign,
		Phase: phase.Admitted, Generation: 1, LastDispatchSeq: 1, Status: "todo", DispatchStatus: "todo",
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Rank: "A", HandedOver: true})
	seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		if err := recordtest.SeedPullRequestLinks(ctx, tx, foreign, record.PullRequestLink{Repo: "acme/widgets", Number: 8}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set links_seq = 1, links_owed_seq = 2 where key = $1`, foreign)
		return err
	})
	rig.w.records = &projectRecords{Store: rig.w.records, project: rig.w.dispatchProject}
	event := rig.client.linkPullRequest(t, a, aloneLinkURL)
	var reads []string
	rig.w.dispatch = linkDebtOrderClient{Client: rig.w.dispatch, read: func(key string) { reads = append(reads, key) }}
	deliverEntryHint(t, rig.w, intake.IssueHint{Issue: a, Kind: "issue.updated", Revision: event.Seq, Event: 1000 + event.Seq, Links: true})
	rig.w.payLinkDebt(t.Context(), true)
	if slices.Contains(reads, foreign) || len(reads) == 0 {
		t.Fatalf("requester read %v, want it to read its own detail and leave foreign owner %s unread", reads, foreign)
	}
	linkedAll(t, rig, a, "the requester must not take the foreign owner's key")
	linked(t, rig, foreign, "the foreign owner's ignored debt", linkedPull{Repo: "acme/widgets", Number: 8})
	assertLinkDebt(t, rig, a, 0, event.Seq)
	assertLinkDebt(t, rig, foreign, 1, 2)

	records := &projectRecords{Store: record.NewStore(), project: "OTHER"}
	owner := &workflowRuntime{pool: rig.w.pool, records: records, dispatchProject: "OTHER", log: rig.w.log,
		issueReconcileWake: make(chan struct{}, 1), linkDebtWake: make(chan struct{}, 1)}
	owner.dispatch = foreignLinkBoard{Client: rig.client, row: dispatch.Issue{Key: foreign, Project: "OTHER", Title: foreign, Status: "todo",
		ResolvedRepo: "acme/widgets", LastSeq: 2, HandedOver: true, LinksKnown: true}}
	owner.engine = workflow.New(records, workflow.Config{Project: "OTHER", Repositories: testRepositories}, owner.log, workflowtest.Core)
	owner.taskIssues = &taskIssueQueue{work: owner}
	owner.engine.UseNativeLinks(workflow.NativeLinks{Owns: owner.nativeLinkIssue, Owed: owner.wakeLinkDebt})
	owner.payLinkDebt(t.Context(), true)
	linkedAll(t, rig, foreign, "the issue's own project released its link")
	assertLinkDebt(t, rig, foreign, 2, 2)
	rig.w.payLinkDebt(t.Context(), true)
	linked(t, rig, a, "the requester takes the freed key in a fresh pass", linkedPull{Repo: "acme/widgets", Number: 8})
}

func TestNativeLinkTimerFindsDebtCommittedByAnotherRuntime(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	reader := rig.w
	writer := workflow.New(reader.records, workflow.Config{Project: reader.dispatchProject, Repositories: testRepositories}, reader.log, workflowtest.Core)
	writer.UseNativeLinks(workflow.NativeLinks{Owns: reader.nativeLinkIssue, Owed: func() {}})
	type timerArm struct {
		wait time.Duration
		fire chan time.Time
	}
	arms := make(chan timerArm, 1)
	reader.recheckAfter = func(delay time.Duration) <-chan time.Time {
		arm := timerArm{wait: delay, fire: make(chan time.Time, 1)}
		arms <- arm
		return arm.fire
	}
	origin := time.Now()
	var offset atomic.Int64
	now := func() time.Time { return origin.Add(time.Duration(offset.Load())) }
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		reader.runIssueReconciliation(ctx, nil, now)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the timer-only link reader to end", ended)
	}()
	arm := testwait.Receive(t, "the idle link reader to arm its timer", arms)
	if arm.wait <= 0 {
		t.Fatalf("the idle reader armed a busy timer: %v", arm.wait)
	}
	key := reconcileRunning
	event := rig.client.linkPullRequest(t, key, aloneLinkURL)
	id := intake.DispatchEventID(1000 + event.Seq)
	if _, err := intake.ApplyFact(t.Context(), reader.pool, "dispatch", id, event, writer); err != nil {
		t.Fatal(err)
	}
	assertLinkDebt(t, rig, key, 0, event.Seq)
	linkedAll(t, rig, key, "another writer's debt without a local wake")
	if len(reader.linkDebtWake) != 0 {
		t.Fatal("the reader already received a wake, so the timer would prove nothing")
	}
	offset.Add(int64(arm.wait))
	arm.fire <- now()
	testwait.Receive(t, "the timer pass to finish and rearm", arms)
	linked(t, rig, key, "the autonomous timer selects another writer's debt", linkedPull{Repo: "acme/widgets", Number: 8})
	assertLinkDebt(t, rig, key, event.Seq, event.Seq)
}

func TestDelayedLinkReadCannotUndoReturnToTheOriginalOwner(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	rig.client.linkPullRequest(t, a, "https://github.com/acme/widgets/pull/43")
	old := rig.client.linkPullRequest(t, a, aloneLinkURL)
	wrapped := &pausedLinkRead{droppingTaskDispatch: rig.w.dispatch.(*droppingTaskDispatch),
		event: old, at: 1, read: make(chan dispatch.Issue, 1), resume: make(chan struct{})}
	rig.w.dispatch = wrapped
	deliverEntryHint(t, rig.w, intake.IssueHint{Issue: a, Kind: "issue.updated", Revision: old.Seq, Event: 1000 + old.Seq, Links: true})
	done := make(chan linkDebtPass, 1)
	go func() { done <- rig.w.payLinkDebt(t.Context(), true) }()
	row := testwait.Receive(t, "the original owner's old detail", wrapped.read)
	if len(row.Links) != 2 || row.Links[1].URL != aloneLinkURL {
		t.Fatalf("the stale detail did not contain both old links: %v", row.Links)
	}
	hideAloneLinks(rig, a)
	rig.client.move(t, a, "external_links", func(*dispatch.IssueSummary) {})
	rig.client.linkPullRequest(t, b, aloneLinkURL)
	takeFixtureLinkRead(t, rig, b)
	linked(t, rig, b, "the temporary owner scored its own authoritative link read", linkedPull{Repo: "acme/widgets", Number: 8})
	hideAloneLinks(rig, b)
	rig.client.move(t, b, "external_links", func(*dispatch.IssueSummary) {})
	takeFixtureLinkRead(t, rig, b)
	current := rig.client.linkPullRequest(t, a, aloneLinkURL)
	takeFixtureLinkRead(t, rig, a)
	close(wrapped.resume)
	pass := testwait.Receive(t, "the original owner's older write attempt", done)
	if pass.stale != 1 {
		t.Errorf("the revision gate did not reject the original owner's older write: %+v", pass)
	}
	linked(t, rig, a, "the delayed read must not restore the other old link", linkedPull{Repo: "acme/widgets", Number: 8})
	linkedAll(t, rig, b, "the temporary owner stays unlinked")
	assertLinkDebt(t, rig, a, current.Seq, current.Seq)
}
