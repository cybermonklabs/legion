package daemon

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const aloneLinkURL = "https://github.com/acme/widgets/pull/8"

func showAloneLink(rig *issueReconcileRig, key string) {
	rig.client.mu.Lock()
	defer rig.client.mu.Unlock()
	if rig.client.links == nil {
		rig.client.links = map[string][]dispatch.IssueLink{}
	}
	rig.client.links[key] = append(rig.client.links[key], dispatch.IssueLink{URL: aloneLinkURL})
}

func hideAloneLinks(rig *issueReconcileRig, key string) {
	rig.client.mu.Lock()
	defer rig.client.mu.Unlock()
	delete(rig.client.links, key)
}

func payOwedIssueReads(t *testing.T, rig *issueReconcileRig) {
	t.Helper()
	rig.settleTaskAdmission(t)
	for range 3 {
		if !rig.w.owesIssueReconcile() {
			break
		}
		rig.w.reconcileOwed(t.Context())
		rig.settleTaskAdmission(t)
	}
	rig.w.payLinkDebt(t.Context(), true)
}

func requireAloneLinks(t *testing.T, rig *issueReconcileRig, key string, want int, when string) {
	t.Helper()
	if got := linksOf(t, rig, key); len(got) != want {
		t.Fatalf("%s: %s holds the links %v, want %d link(s), as Dispatch shows", when, key, got, want)
	}
}

func assertLinkDebt(t *testing.T, rig *issueReconcileRig, issue string, seq, owed int64) {
	t.Helper()
	got := readIssue(t, rig.w.pool, issue)
	if got == nil || got.LinksSeq != seq || got.LinksOwedSeq != owed {
		t.Fatalf("%s link state = %+v, want links_seq=%d and links_owed_seq=%d", issue, got, seq, owed)
	}
}

func TestAnEventThatChangesTheLinksWithAnotherFieldGivesTheRecordTheLinks(t *testing.T) {
	session := dispatch.Actor{Kind: "session", ID: "a-session"}
	for _, c := range []struct {
		name    string
		by      dispatch.Actor
		changed []string
		change  func(*dispatch.IssueSummary)
	}{
		{"links alone", aPerson, []string{"external_links"}, func(*dispatch.IssueSummary) {}},
		{"links and a new parent", aPerson, []string{"external_links", "parent"}, func(s *dispatch.IssueSummary) { p := reconcileWaiting; s.Parent = &p }},
		{"links and a session's todo", session, []string{"external_links", "status"}, func(s *dispatch.IssueSummary) { s.Status = "todo" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newIssueReconcileRig(t)
			rig.useTaskIssueWorker(t)
			showAloneLink(rig, reconcileRunning)
			event := rig.client.moveWith(t, reconcileRunning, c.changed[len(c.changed)-1], c.by, map[string]any{"changed": c.changed}, c.change)
			rig.receiveWithTaskWorker(t, event)
			rig.w.payLinkDebt(t.Context(), true)
			rig.settleTaskAdmission(t)
			if c.by.Kind == "session" {
				got := readIssue(t, rig.w.pool, reconcileRunning)
				if got == nil || got.DispatchStatus != "in_progress" {
					t.Fatalf("after declining the session's todo, the root is %+v, want its recorded status to remain in_progress", got)
				}
			}
			requireAloneLinks(t, rig, reconcileRunning, 1, "after the delivered event, with no listing")
		})
	}
}

func TestTheBootsListingGivesARunningTodoRootTheLinkItMovesPast(t *testing.T) {
	for _, deliver := range []bool{false, true} {
		name := "the link's event is lost"
		if deliver {
			name = "the link's event comes after the boot"
		}
		t.Run(name, func(t *testing.T) {
			rig := newIssueReconcileRig(t)
			rig.useTaskIssueWorker(t)
			rig.receiveWithTaskWorker(t, rig.client.move(t, reconcileRunning, "status", func(s *dispatch.IssueSummary) { s.Status = "todo" }))
			payOwedIssueReads(t, rig)
			event := rig.client.linkPullRequest(t, reconcileRunning, aloneLinkURL)
			if err := rig.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
				t.Fatalf("the boot's listing: %v", err)
			}
			rig.w.payLinkDebt(t.Context(), true)
			rig.settleTaskAdmission(t)
			requireAloneLinks(t, rig, reconcileRunning, 1, "after the boot's listing")
			if deliver {
				rig.receiveWithTaskWorker(t, event)
				payOwedIssueReads(t, rig)
				requireAloneLinks(t, rig, reconcileRunning, 1, "after the link's own event")
			}
		})
	}
}

func TestAGapOwedWithTheReadOfAGivenUpLinkEventKeepsThatRead(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	rig.giveUp(t, rig.client.linkPullRequest(t, reconcileRunning, aloneLinkURL), 11)
	rig.w.wakeIssueReconcile(reconcileRunning)
	rig.w.wakeIssueRelist()
	rig.w.reconcileOwed(t.Context())
	rig.settleTaskAdmission(t)
	rig.w.payLinkDebt(t.Context(), true)
	requireAloneLinks(t, rig, reconcileRunning, 1, "after one pass of the owed gap and the owed read")
}

func TestALateLinkEventLeavesTheNewerPriority(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	event := func(seq int64) intake.DispatchIssue { return intake.DispatchIssue{Key: reconcileRunning, Seq: seq} }
	rig.receiveWithTaskWorker(t, event(rig.client.showPriority(reconcileRunning, 1)))
	rig.settleTaskAdmission(t)
	showAloneLink(rig, reconcileRunning)
	link := rig.client.moveWith(t, reconcileRunning, "external_links", aPerson,
		map[string]any{"priority": 1, "resolved_priority": 1, "priority_from": nil}, func(*dispatch.IssueSummary) {})
	rig.receiveWithTaskWorker(t, event(rig.client.showPriority(reconcileRunning, 0)))
	rig.settleTaskAdmission(t)
	rig.receiveWithTaskWorker(t, link)
	payOwedIssueReads(t, rig)
	if got := readIssue(t, rig.w.pool, reconcileRunning); got.Priority != record.P0 {
		t.Fatalf("after the older link event, the record's priority is %s, want P0, the priority Dispatch shows", got.Priority)
	}
	requireAloneLinks(t, rig, reconcileRunning, 1, "after the older link event")
}

func TestAnOlderEventOfAnotherIssueLeavesTheLinkWithTheIssueDispatchShowsItOn(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	for range 4 {
		rig.client.move(t, b, "title", func(*dispatch.IssueSummary) {})
	}
	linked := rig.client.linkPullRequest(t, a, aloneLinkURL)
	hideAloneLinks(rig, a)
	unlinked := rig.client.move(t, a, "external_links", func(*dispatch.IssueSummary) {})
	taken := rig.client.linkPullRequest(t, b, aloneLinkURL)
	rig.receiveWithTaskWorker(t, taken)
	payOwedIssueReads(t, rig)
	requireAloneLinks(t, rig, b, 1, "after B's link event")
	rig.receiveWithTaskWorker(t, linked)
	requireAloneLinks(t, rig, b, 1, "immediately after A's older link event")
	requireAloneLinks(t, rig, a, 0, "immediately after A's older link event")
	payOwedIssueReads(t, rig)
	rig.receiveWithTaskWorker(t, unlinked)
	payOwedIssueReads(t, rig)
	requireAloneLinks(t, rig, b, 1, "after B's link event and then A's two older events")
	requireAloneLinks(t, rig, a, 0, "after B's link event and then A's two older events")
}

type pausedLinkRead struct {
	*droppingTaskDispatch
	event      intake.DispatchIssue
	at         int32
	calls      atomic.Int32
	read       chan dispatch.Issue
	resume     chan struct{}
	blockRetry atomic.Bool
}

func (d *pausedLinkRead) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	row, err := d.droppingTaskDispatch.IssueRow(ctx, key)
	if err == nil && key == d.event.Key && d.blockRetry.Load() && d.calls.Load() >= d.at {
		return dispatch.Issue{}, errors.New("the fixture is holding the fresh retry")
	}
	if err != nil || key != d.event.Key || row.LastSeq != d.event.Seq || d.calls.Add(1) != d.at {
		return row, err
	}
	select {
	case d.read <- row:
	case <-ctx.Done():
		return dispatch.Issue{}, ctx.Err()
	}
	select {
	case <-d.resume:
		return row, nil
	case <-ctx.Done():
		return dispatch.Issue{}, ctx.Err()
	}
}

func TestAReadInFlightLeavesALinkWithItsNewOwner(t *testing.T) {
	t.Run("the original read", func(t *testing.T) { checkDelayedLinkRead(t, 1) })
}

func checkDelayedLinkRead(t *testing.T, pauseAt int32) {
	t.Helper()
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	for range 4 {
		rig.client.move(t, b, "title", func(*dispatch.IssueSummary) {})
	}
	old := rig.client.linkPullRequest(t, a, aloneLinkURL)
	wrapped := &pausedLinkRead{
		droppingTaskDispatch: rig.w.dispatch.(*droppingTaskDispatch),
		event:                old, at: pauseAt, read: make(chan dispatch.Issue, 1), resume: make(chan struct{}),
	}
	rig.w.dispatch = wrapped
	rig.w.taskIssues.client = wrapped
	acked := make(chan error, 1)
	hint := intake.IssueHint{Issue: a, Revision: old.Seq, Event: 1000 + old.Seq, Kind: "issue.updated", Links: true}
	if !rig.w.taskIssues.offer(t.Context(), hint, func(err error) { acked <- err }) {
		t.Fatal("the issue worker refused the first owner's event")
	}
	if err := testwait.Receive(t, "the first owner's notification acknowledgment", acked); err != nil {
		t.Fatal(err)
	}
	assertLinkDebt(t, rig, a, 0, old.Seq)
	done := make(chan linkDebtPass, 1)
	wrapped.blockRetry.Store(true)
	go func() { done <- rig.w.payLinkDebt(t.Context(), true) }()
	row := testwait.Receive(t, "the first owner's Dispatch read", wrapped.read)
	if len(row.Links) != 1 || row.Links[0].URL != aloneLinkURL {
		t.Fatalf("the first owner's read shows %v, want the link before it moves", row.Links)
	}
	hideAloneLinks(rig, a)
	rig.client.move(t, a, "external_links", func(*dispatch.IssueSummary) {})
	rig.client.linkPullRequest(t, b, aloneLinkURL)
	takeFixtureLinkRead(t, rig, b)
	want := linkedPull{Repo: "acme/widgets", Number: 8}
	linked(t, rig, b, "the new owner's event while the old read is paused", want)
	close(wrapped.resume)
	testwait.Receive(t, "the first owner's link read to finish", done)
	linked(t, rig, b, "the first owner's delayed read", want)
	linkedAll(t, rig, a, "the first owner's delayed read")
	if got := readIssue(t, rig.w.pool, a); got == nil || got.LinksSeq != 0 {
		t.Fatalf("the rejected link read left %s at %+v, want its link sequence to remain zero", a, got)
	}

	hideAloneLinks(rig, b)
	rig.client.move(t, b, "external_links", func(*dispatch.IssueSummary) {})
	wrapped.blockRetry.Store(false)
	rig.receiveWithTaskWorker(t, rig.client.linkPullRequest(t, a, aloneLinkURL))
	rig.w.payLinkDebt(t.Context(), true)
	linked(t, rig, a, "a current event that moves the link back", want)
	linkedAll(t, rig, b, "a current event that moves the link back")
}

func takeFixtureLinkRead(t *testing.T, rig *issueReconcileRig, key string) {
	t.Helper()
	var ticket int64
	if err := rig.w.pool.QueryRow(t.Context(), `select nextval(pg_get_serial_sequence('outbox', 'id'))`).Scan(&ticket); err != nil {
		t.Fatalf("issue %s read ticket: %v", key, err)
	}
	row, err := rig.client.IssueRow(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		result, err := rig.w.engine.TakeReadLinks(ctx, tx, intake.ObservedIssue(row), ticket)
		if err == nil && (result.Stale || len(result.Held) > 0 || len(result.Freed) > 0) {
			t.Errorf("issue %s's current row was rejected: %+v", key, result)
		}
		return err
	}); err != nil {
		t.Fatalf("commit %s's current links: %v", key, err)
	}
}

func TestADelayedLinkReadDoesNotRestoreARemovedLink(t *testing.T) {
	t.Run("untracked-key-cannot-hold-close", func(t *testing.T) { checkFreedLinkRead(t, false) })
	t.Run("tracked-key-cannot-queue-refusal", func(t *testing.T) { checkFreedLinkRead(t, true) })
	t.Run("current-untracked-link-holds-close", func(t *testing.T) {
		rig := newIssueReconcileRig(t)
		rig.useTaskIssueWorker(t)
		retro := seedLinkReadRetro(t, rig)
		event := rig.client.linkPullRequest(t, reconcileRunning, aloneLinkURL)
		rig.receiveWithTaskWorker(t, event)
		rig.w.payLinkDebt(t.Context(), true)
		linked(t, rig, reconcileRunning, "the current link", linkedPull{Repo: "acme/widgets", Number: 8})
		finishLinkReadRetro(t, rig, retro, true)
	})
}

func checkFreedLinkRead(t *testing.T, tracked bool) {
	t.Helper()
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	var retro intake.HandoffComplete
	if tracked {
		seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: b, Repo: "acme/widgets",
				Number: 8, Branch: claim.IssueBranch(b), Base: "main", HeadSHA: "held-by-b",
				State: record.PullRequestOpen, Failing: []string{}, CheckRuns: []record.AttemptRun{}})
		})
	} else {
		retro = seedLinkReadRetro(t, rig)
	}
	for range 4 {
		rig.client.move(t, b, "title", func(*dispatch.IssueSummary) {})
	}
	original := rig.client.linkPullRequest(t, a, aloneLinkURL)
	wrapped := &pausedLinkRead{
		droppingTaskDispatch: rig.w.dispatch.(*droppingTaskDispatch),
		event:                original, at: 1, read: make(chan dispatch.Issue, 1), resume: make(chan struct{}),
	}
	rig.w.dispatch = wrapped
	rig.w.taskIssues.client = wrapped
	acked := make(chan error, 1)
	hint := intake.IssueHint{Issue: a, Revision: original.Seq, Event: 1000 + original.Seq, Kind: "issue.updated", Links: true}
	if !rig.w.taskIssues.offer(t.Context(), hint, func(err error) { acked <- err }) {
		t.Fatal("the issue worker refused the former owner's link event")
	}
	if err := testwait.Receive(t, "the former owner's notification acknowledgment", acked); err != nil {
		t.Fatal(err)
	}
	assertLinkDebt(t, rig, a, 0, original.Seq)
	done := make(chan linkDebtPass, 1)
	wrapped.blockRetry.Store(true)
	go func() { done <- rig.w.payLinkDebt(t.Context(), true) }()
	row := testwait.Receive(t, "the former owner's Dispatch read", wrapped.read)
	if len(row.Links) != 1 || row.Links[0].URL != aloneLinkURL {
		t.Fatalf("the former owner's read shows %v, want the link before transfer", row.Links)
	}
	var lastTicket int64
	if err := rig.w.pool.QueryRow(t.Context(), `select last_value from outbox_id_seq`).Scan(&lastTicket); err != nil {
		t.Fatal(err)
	}
	hideAloneLinks(rig, a)
	current := rig.client.move(t, a, "external_links", func(*dispatch.IssueSummary) {})
	want := linkedPull{Repo: "acme/widgets", Number: 8}
	rig.client.linkPullRequest(t, b, aloneLinkURL)
	takeFixtureLinkRead(t, rig, b)
	linked(t, rig, b, "after the new owner takes the link", want)

	hideAloneLinks(rig, b)
	rig.client.move(t, b, "external_links", func(*dispatch.IssueSummary) {})
	takeFixtureLinkRead(t, rig, b)
	var mark int64
	if err := rig.w.pool.QueryRow(t.Context(), `select coalesce(max(link_freed_seq), 0) from processed_events
		where source = 'pull-request-link-freed'`).Scan(&mark); err != nil || mark <= lastTicket {
		t.Fatalf("the competing release did not commit a mark newer than the paused ticket: mark %d, sequence after ticket %d, error %v", mark, lastTicket, err)
	}
	linkedAll(t, rig, b, "after the new owner removes the link")
	linkedAll(t, rig, a, "after the new owner removes the link and before the former read resumes")
	if tracked {
		var owner string
		err := rig.w.pool.QueryRow(t.Context(), `select issue from pull_requests where lower(repo) = 'acme/widgets' and number = 8`).Scan(&owner)
		if err != nil || owner != b {
			t.Fatalf("the removed link's tracked pull request has owner %q, error %v, want %s on its own branch", owner, err, b)
		}
	}

	close(wrapped.resume)
	testwait.Receive(t, "the former owner's Dispatch read to finish", done)
	if got := linksOf(t, rig, a); len(got) != 0 {
		t.Errorf("the former owner's delayed read restored links %+v after the new owner removed them", got)
	}
	linkedAll(t, rig, b, "after the former owner's delayed read resumes")
	if got := noticesOfKind(t, rig.w.pool, a, record.NoticeKind("pr-link-refused")); len(got) != 0 {
		t.Errorf("the rejected read queued a pr-link-refused notice for the freed key: %+v", got)
	}
	if !tracked {
		finishLinkReadRetro(t, rig, retro, false)
	}
	if got := readIssue(t, rig.w.pool, a); got == nil || got.LinksSeq != 0 {
		t.Errorf("the rejected link read left %s at %+v, want its link sequence to remain zero", a, got)
	}

	wrapped.blockRetry.Store(false)
	rig.w.payLinkDebt(t.Context(), true)
	linkedAll(t, rig, a, "after a fresh read pays the rejected read's debt")
	assertLinkDebt(t, rig, a, current.Seq, current.Seq)
}

func seedLinkReadRetro(t *testing.T, rig *issueReconcileRig) intake.HandoffComplete {
	t.Helper()
	key := reconcileRunning
	issue := *readIssue(t, rig.w.pool, key)
	issue.Status, issue.DispatchStatus, issue.Phase = "retro", "retro", phase.Retro
	token, err := claim.NewToken("capture", key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if _, err := seedIssueAt(ctx, tx, records, issue, phase.Retro); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: key, ArtifactID: "approved-widget", LatestVersion: 4, ApprovedVersion: new(4)}); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: token}); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 42,
			Branch: claim.IssueBranch(key), Base: "main", HeadSHA: "retro-head", MergeSHA: "retro-merge",
			State: record.PullRequestMerged, Failing: []string{}, CheckRuns: []record.AttemptRun{}})
	})
	return intake.HandoffComplete{Issue: key, Role: claim.RoleImplementer, Claim: token,
		Generation: issue.Generation, Summary: "Retrospective complete", Commit: "retro-head"}
}

func finishLinkReadRetro(t *testing.T, rig *issueReconcileRig, retro intake.HandoffComplete, wantHold bool) {
	t.Helper()
	result, err := complete(t, t.Context(), rig.w.pool, "freed-link-retrospective", retro, rig.w.handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("the retrospective did not complete: result %+v, error %v", result, err)
	}
	key := retro.Issue
	issue := readIssue(t, rig.w.pool, key)
	wantPhase, wantStarts := phase.Verifying, 0
	if wantHold {
		wantPhase, wantStarts = phase.Merging, 1
	}
	var starts int
	if err := rig.w.pool.QueryRow(t.Context(), `select count(*) from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'merger'`, key).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if issue == nil || issue.Phase != wantPhase || starts != wantStarts {
		t.Errorf("retrospective merger obligation = %d starts, issue %+v, want %d starts in %s", starts, issue, wantStarts, wantPhase)
	}
	notices := noticesOfKind(t, rig.w.pool, key, record.NoticeKind("pr-holds-close"))
	if wantHold {
		if len(notices) != 1 || !strings.Contains(notices[0].Reason, "acme/widgets#8") {
			t.Errorf("the current untracked link must hold the close and queue one notice naming pull request 8: %+v", notices)
		}
		return
	}
	if len(notices) != 0 {
		t.Errorf("the rejected read held the retrospective close and queued a pr-holds-close notice: %+v", notices)
	}
}

func TestAHistoricalNativeFactDoesNotRetakeAPullRequestLink(t *testing.T) {
	for _, tc := range []struct {
		name  string
		apply func(*testing.T, *issueReconcileRig, intake.DispatchIssue) error
	}{
		{"close", func(t *testing.T, rig *issueReconcileRig, fact intake.DispatchIssue) error {
			return rig.w.taskIssues.applyTaskCloseFactFrom(t.Context(), "dispatch", 1000+fact.Seq, fact)
		}},
		{"own write catch-up", func(t *testing.T, rig *issueReconcileRig, fact intake.DispatchIssue) error {
			pending := &intake.OwnWritePending{Applied: fact.Seq - 1, Through: fact.Seq}
			return rig.w.applyOwnWriteLog(t.Context(), fact.Key, pending, []intake.DispatchIssue{fact}, fact.Seq,
				func(context.Context, pgx.Tx) (*intake.OwnWritePending, error) { return nil, nil })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIssueReconcileRig(t)
			rig.useTaskIssueWorker(t)
			a, b := reconcileRunning, reconcileWaiting
			for range 4 {
				rig.client.move(t, b, "title", func(*dispatch.IssueSummary) {})
			}
			showAloneLink(rig, a)
			closed := rig.client.move(t, a, "status", func(issue *dispatch.IssueSummary) { issue.Status = record.DoneStatus })
			closed.Type = "issue.closed"
			if !closed.LinksKnown || len(closed.Links) != 1 {
				t.Fatalf("the historical close does not carry its former link: %+v", closed)
			}
			hideAloneLinks(rig, a)
			unlinked := rig.client.move(t, a, "external_links", func(*dispatch.IssueSummary) {})
			rig.receiveWithTaskWorker(t, rig.client.linkPullRequest(t, b, aloneLinkURL))
			rig.w.payLinkDebt(t.Context(), true)
			want := linkedPull{Repo: "acme/widgets", Number: 8}
			linked(t, rig, b, "the new owner's notification", want)

			if err := tc.apply(t, rig, closed); err != nil {
				t.Fatalf("apply the former owner's historical fact: %v", err)
			}
			if got := readIssue(t, rig.w.pool, a); got == nil || got.Status != record.DoneStatus || got.LastDispatchSeq != closed.Seq {
				t.Fatalf("the former owner's applied close is %+v, want done at sequence %d", got, closed.Seq)
			}
			if got := linksOf(t, rig, a); len(got) != 0 {
				t.Errorf("the historical close retook the next owner's pull request link: %+v", got)
			}
			rig.receiveWithTaskWorker(t, unlinked)
			linked(t, rig, b, "the former owner's historical fact and unlink notification", want)
		})
	}
}

type failedAdmissionLinkRead struct {
	*droppingTaskDispatch
	issue   string
	calls   atomic.Int32
	read    chan struct{}
	release chan struct{}
}

func (d *failedAdmissionLinkRead) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if key != d.issue || d.calls.Add(1) != 2 {
		return d.droppingTaskDispatch.IssueRow(ctx, key)
	}
	close(d.read)
	select {
	case <-d.release:
		return dispatch.Issue{}, errors.New("Dispatch did not return the owed issue detail")
	case <-ctx.Done():
		return dispatch.Issue{}, ctx.Err()
	}
}

func TestAFailedLinkReadDoesNotHoldOrUndoUnrelatedAdmission(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	link := rig.client.linkPullRequest(t, a, aloneLinkURL)
	rig.client.linkPullRequest(t, b, "https://github.com/acme/widgets/pull/9")
	client := &failedAdmissionLinkRead{
		droppingTaskDispatch: rig.w.dispatch.(*droppingTaskDispatch),
		issue:                a, read: make(chan struct{}), release: make(chan struct{}),
	}
	rig.w.dispatch, rig.w.taskIssues.client = client, client
	left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{a, b})
	if left.all || len(left.issues) != 0 {
		t.Fatalf("the successful admission read left ordinary work owed: %+v", left)
	}
	assertLinkDebt(t, rig, a, 0, link.Seq)
	done := make(chan linkDebtPass, 1)
	go func() { done <- rig.w.payLinkDebt(t.Context(), true) }()
	testwait.Receive(t, "the first issue's owed detail read to start", client.read)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	err := store.TransactAdmission(ctx, rig.w.pool, func(context.Context, pgx.Tx) error { return nil })
	cancel()
	close(client.release)
	pass := testwait.Receive(t, "the link debt pass with one refused detail read", done)
	if pass.left == 0 {
		t.Errorf("the failed detail did not leave the rest of the pass owed: %+v", pass)
	}
	if err != nil {
		t.Errorf("unrelated admission could not take its lock during a Dispatch read: %v", err)
	}
	linkedAll(t, rig, a, "its failed owed detail read")
	rig.w.payLinkDebt(t.Context(), false)
	linked(t, rig, b, "the resumed pass after the other issue's failed link read", linkedPull{Repo: "acme/widgets", Number: 9})
}

func TestAFailedLinkReadLeavesDurableDebtAfterAcknowledgment(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	key := reconcileRunning
	event := rig.client.linkPullRequest(t, key, aloneLinkURL)
	unavailable := errors.New("Dispatch could not read the issue")
	rig.client.mu.Lock()
	rig.client.rowErrs = map[string]error{key: unavailable}
	rig.client.mu.Unlock()

	done := make(chan error, 1)
	hint := intake.IssueHint{Issue: key, Revision: event.Seq, Event: 1000 + event.Seq, Kind: "issue.updated", Links: true}
	if !rig.w.taskIssues.offer(t.Context(), hint, func(err error) { done <- err }) {
		t.Fatal("the native issue worker refused to queue the link event")
	}
	if err := testwait.Receive(t, "the link notification acknowledgment", done); err != nil {
		t.Fatalf("acknowledge the link notification: %v", err)
	}
	assertLinkDebt(t, rig, key, 0, event.Seq)
	rig.w.payLinkDebt(t.Context(), true)
	assertLinkDebt(t, rig, key, 0, event.Seq)
	linkedAll(t, rig, key, "Dispatch's failed read")

	rig.client.mu.Lock()
	delete(rig.client.rowErrs, key)
	rig.client.mu.Unlock()
	rig.w.payLinkDebt(t.Context(), true)
	linked(t, rig, key, "retrying durable debt without another notification", linkedPull{Repo: "acme/widgets", Number: 8})
	assertLinkDebt(t, rig, key, event.Seq, event.Seq)
}

type delayedIssueDetail struct {
	*droppingTaskDispatch
	older dispatch.Issue
	ready atomic.Bool
	calls atomic.Int32
}

func (d *delayedIssueDetail) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if key == d.older.Key {
		d.calls.Add(1)
	}
	if key == d.older.Key && !d.ready.Load() {
		return d.older, nil
	}
	return d.droppingTaskDispatch.IssueRow(ctx, key)
}

func delayIssueDetail(t *testing.T, rig *issueReconcileRig, key string) *delayedIssueDetail {
	t.Helper()
	older, err := rig.client.IssueRow(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	client := &delayedIssueDetail{droppingTaskDispatch: rig.w.dispatch.(*droppingTaskDispatch), older: older}
	rig.w.dispatch, rig.w.taskIssues.client = client, client
	return client
}

func TestALinkNoticeAcknowledgesBeforeItsDetailCatchesUp(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	key := reconcileRunning
	rig.client.links = map[string][]dispatch.IssueLink{key: {{URL: "https://github.com/acme/widgets/pull/7"}}}
	takeFixtureLinkRead(t, rig, key)
	linked(t, rig, key, "the initial detail at revision 1", linkedPull{Repo: "acme/widgets", Number: 7})
	hideAloneLinks(rig, key)
	rig.client.linkPullRequest(t, key, "https://github.com/acme/widgets/pull/43")
	client := delayIssueDetail(t, rig, key)
	hideAloneLinks(rig, key)
	event := rig.client.linkPullRequest(t, key, aloneLinkURL)
	done := make(chan error, 1)
	hint := intake.IssueHint{Issue: key, Revision: event.Seq, Event: 1000 + event.Seq, Kind: "issue.updated", Links: true}
	if !rig.w.taskIssues.offer(t.Context(), hint, func(err error) { done <- err }) {
		t.Fatal("the native issue worker refused to queue the link event")
	}
	if err := testwait.Receive(t, "the link notification acknowledgment before detail", done); err != nil {
		t.Fatalf("acknowledge the link notification: %v", err)
	}
	assertLinkDebt(t, rig, key, 1, event.Seq)
	if got := client.calls.Load(); got != 0 {
		t.Fatalf("acknowledgment performed %d issue detail reads, want none", got)
	}
	pass := rig.w.payLinkDebt(t.Context(), true)
	if pass.behind != 1 || pass.stale != 0 {
		t.Errorf("the debt floor failed to reject the older detail before the write: %+v", pass)
	}
	if got := client.calls.Load(); got != 1 {
		t.Fatalf("the first owed pass attempted %d issue detail reads, want one stale response", got)
	}
	linked(t, rig, key, "the older detail must leave the original link and must not write pull request 43", linkedPull{Repo: "acme/widgets", Number: 7})
	assertLinkDebt(t, rig, key, 1, event.Seq)

	client.ready.Store(true)
	rig.w.payLinkDebt(t.Context(), true)
	linked(t, rig, key, "the next owed pass takes the current detail", linkedPull{Repo: "acme/widgets", Number: 8})
	assertLinkDebt(t, rig, key, event.Seq, event.Seq)
}

func TestAIssueListingWaitsForItsIssueDetail(t *testing.T) {
	for _, boot := range []bool{true, false} {
		name := "gap"
		if boot {
			name = "boot"
		}
		t.Run(name, func(t *testing.T) {
			rig := newIssueReconcileRig(t)
			rig.useTaskIssueWorker(t)
			key := reconcileWaiting
			client := delayIssueDetail(t, rig, key)
			event := rig.client.linkPullRequest(t, key, aloneLinkURL)
			if boot {
				if err := rig.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				rig.w.wakeIssueRelist()
				rig.w.reconcileOwed(t.Context())
			}
			for range 2 {
				rig.w.payLinkDebt(t.Context(), true)
				assertLinkDebt(t, rig, key, 0, event.Seq)
				linkedAll(t, rig, key, "the listing with a still-behind detail")
			}
			client.ready.Store(true)
			payOwedIssueReads(t, rig)
			linked(t, rig, key, "the owed read once the detail catches up", linkedPull{Repo: "acme/widgets", Number: 8})
			if got := readIssue(t, rig.w.pool, key); got == nil || got.LinksSeq != event.Seq {
				t.Errorf("the owed read recorded %+v, want the link at sequence %d", got, event.Seq)
			}
		})
	}
}

func TestABootRefillKeepsAnIssueWhoseLinkReadFails(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	unrecordedRoot(t, rig)
	const key = reconcileUnrecorded
	rig.client.move(t, key, "status", func(issue *dispatch.IssueSummary) { issue.Status = "todo" })
	event := rig.client.linkPullRequest(t, key, aloneLinkURL)
	rig.client.mu.Lock()
	rig.client.rowErrs = map[string]error{key: &dispatch.Error{Status: 404, Code: "NOT_FOUND", Message: "no issue " + key}}
	rig.client.mu.Unlock()
	seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: rig.w.dispatchProject, Seq: event.Seq - 1, Status: record.Carry("in_progress")}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into dispatch_issue_refills (project) values ($1)
			on conflict (project) do update set refilled_at = null`, rig.w.dispatchProject)
		return err
	})
	if err := rig.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
		t.Fatalf("the boot's listing: %v", err)
	}
	if got := readIssue(t, rig.w.pool, key); got == nil || got.LastDispatchSeq != event.Seq || got.Status != "todo" {
		t.Fatalf("boot did not admit the root at the listed todo revision %d: %+v", event.Seq, got)
	}
	if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var refilled bool
		if err := tx.QueryRow(ctx, `select refilled_at is not null from dispatch_issue_refills where project = $1`, rig.w.dispatchProject).Scan(&refilled); err != nil {
			return err
		}
		if !refilled {
			t.Error("boot did not take the pending refill")
		}
		rows, err := rig.w.records.DispatchIssues(ctx, tx, rig.w.dispatchProject)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Key == key && row.Seq == event.Seq && row.Status == "todo" {
				return nil
			}
		}
		t.Errorf("the refilled Dispatch mirror lost listed issue %s at sequence %d: %+v", key, event.Seq, rows)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertLinkDebt(t, rig, key, 0, event.Seq)
	if pass := rig.w.payLinkDebt(t.Context(), true); pass.missing != 1 {
		t.Fatalf("the link reader did not encounter the missing detail: %+v", pass)
	}
	assertLinkDebt(t, rig, key, 0, event.Seq)
	linkedAll(t, rig, key, "the failed detail read after boot admission")
	rig.client.mu.Lock()
	delete(rig.client.rowErrs, key)
	rig.client.mu.Unlock()
	rig.w.payLinkDebt(t.Context(), true)
	assertLinkDebt(t, rig, key, event.Seq, event.Seq)
	linked(t, rig, key, "the link read's retry after boot admission", linkedPull{Repo: "acme/widgets", Number: 8})
}

func (w *workflowRuntime) reconcileTaskAdmissionAtBoot(ctx context.Context) error {
	listed, err := w.admitBootListing(ctx)
	if err != nil {
		return err
	}
	return w.noteListedLinksOwed(ctx, listed)
}

type bootLinkDebtDispatch struct {
	dispatch.Client
	readOrder orderReader
}

func (d bootLinkDebtDispatch) RankOrder(ctx context.Context, project string) (dispatch.RankOrder, error) {
	return d.readOrder(ctx, project)
}

func TestBootRetriesTheCommittedListingsLinkDebt(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	w, ctx := rig.w, t.Context()
	unrecordedRoot(t, rig)
	const key = reconcileUnrecorded
	rig.client.move(t, key, "status", func(issue *dispatch.IssueSummary) { issue.Status = "todo" })
	event := rig.client.linkPullRequest(t, key, aloneLinkURL)
	if _, err := w.pool.Exec(ctx, `
		create sequence link_debt_tries;
		create function fail_the_first_boot_link_note() returns trigger language plpgsql as $$
		begin
			if nextval('link_debt_tries') = 1 then
				raise exception using errcode = '55P03', message = 'the planted failure of the first boot link note';
			end if;
			return new;
		end;
		$$;
		create trigger fail_the_first_boot_link_note before update of links_owed_seq on issues
		for each row when (old.links_owed_seq < new.links_owed_seq)
		execute function fail_the_first_boot_link_note()
	`); err != nil {
		t.Fatal(err)
	}
	orderReads := 0
	w.dispatch = bootLinkDebtDispatch{Client: w.dispatch, readOrder: func(ctx context.Context, project string) (dispatch.RankOrder, error) {
		orderReads++
		var attempted bool
		if err := w.pool.QueryRow(ctx, `select is_called from link_debt_tries`).Scan(&attempted); err != nil {
			t.Fatal(err)
		}
		if attempted {
			t.Error("boot attempted to record link debt before reading the committed rank order")
		}
		if got := readIssue(t, w.pool, key); got == nil || got.LastDispatchSeq != event.Seq || got.Status != "todo" {
			t.Fatalf("boot read the order before admitting %s at the listed todo revision %d: %+v", key, event.Seq, got)
		}
		return dispatch.RankOrder{Project: project, Revision: 1, Keys: []string{key}}, nil
	}}
	if err := w.admitAtBoot(ctx, w.log, admissionReconcileBound); err != nil {
		t.Fatalf("boot returned the transient link note failure instead of retrying it: %v", err)
	}
	if listings, _, _ := rig.client.reads(); listings != 1 || orderReads != 1 {
		t.Fatalf("boot read %d listings and %d rank orders, want one of each before retrying the note", listings, orderReads)
	}
	var tries int
	if err := w.pool.QueryRow(ctx, `select last_value from link_debt_tries`).Scan(&tries); err != nil || tries != 4 {
		t.Fatalf("the note trigger ran %d times (%v), want one failed write and three committed writes", tries, err)
	}
	assertLinkDebt(t, rig, reconcileRunning, 0, 1)
	assertLinkDebt(t, rig, reconcileWaiting, 0, 1)
	assertLinkDebt(t, rig, key, 0, event.Seq)
	w.payLinkDebt(ctx, true)
	linked(t, rig, key, "the retried boot census", linkedPull{Repo: "acme/widgets", Number: 8})
}

type afterIssueRecords struct {
	record.Store
	after func([]record.Issue)
}

func (h *afterIssueRecords) Issues(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
	rows, err := h.Store.Issues(ctx, tx)
	if err == nil && h.after != nil {
		after := h.after
		h.after = nil
		after(rows)
	}
	return rows, err
}

func TestAGapListingTakesLinksWhenTheRecordAppearsDuringItsRead(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	unrecordedRoot(t, rig)
	const key = reconcileUnrecorded
	earlier := rig.client.move(t, key, "status", func(issue *dispatch.IssueSummary) { issue.Status = "todo" })
	latest := rig.client.linkPullRequest(t, key, aloneLinkURL)
	original := rig.w.records
	hook := &afterIssueRecords{Store: original, after: func(rows []record.Issue) {
		for _, row := range rows {
			if row.Key == key {
				t.Fatal("the first record read already saw the issue, so this case decides nothing")
			}
		}
		putOutboxIssue(t, rig.w.pool, original, record.Issue{
			Key: key, Tree: key, Project: "CAPTURE", Title: key, Rank: "D", HandedOver: true,
			Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", LastDispatchSeq: earlier.Seq,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		})
	}}
	rig.w.records = hook
	left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	if hook.after != nil {
		t.Fatal("the writer did not run between the record snapshots, so this case decides nothing")
	}
	if got := readIssue(t, rig.w.pool, key); got == nil || got.LastDispatchSeq != latest.Seq {
		t.Errorf("the gap left %s at %+v, want Dispatch revision %d (owed %+v)", key, got, latest.Seq, left)
	}
	rig.w.payLinkDebt(t.Context(), true)
	linked(t, rig, key, "the gap whose initial record snapshot missed the issue", linkedPull{Repo: "acme/widgets", Number: 8})
}

func TestAHistoricalParentChangeLeavesTheLinkWithItsCurrentOwner(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	want := linkedPull{Repo: "acme/widgets", Number: 8}

	showAloneLink(rig, a)
	parent := rig.client.move(t, a, "parent", func(issue *dispatch.IssueSummary) { issue.Parent = &b })
	if !parent.LinksKnown || len(parent.Links) != 1 || parent.Links[0].Number != want.Number {
		t.Fatalf("the parent change holds links %+v, want the historical link to pull request 8", parent.Links)
	}
	hideAloneLinks(rig, a)
	rig.client.move(t, a, "external_links", func(*dispatch.IssueSummary) {})
	for range 4 {
		rig.client.move(t, b, "title", func(*dispatch.IssueSummary) {})
	}
	transfer := rig.client.linkPullRequest(t, b, aloneLinkURL)
	rig.receiveWithTaskWorker(t, transfer)
	rig.w.payLinkDebt(t.Context(), true)
	linked(t, rig, b, "the current owner's notification", want)
	if got := readIssue(t, rig.w.pool, b); got == nil || got.LinksSeq != transfer.Seq {
		t.Fatalf("the current owner's notification left %s at %+v, want link sequence %d", b, got, transfer.Seq)
	}

	rig.receiveWithTaskWorker(t, parent)
	var processed bool
	if err := rig.w.pool.QueryRow(t.Context(), `select exists (select 1 from processed_events where source = 'dispatch' and event_id = $1)`,
		intake.DispatchEventID(1000+parent.Seq)).Scan(&processed); err != nil || !processed {
		t.Fatalf("the delayed parent fact was not applied: processed = %t, error = %v", processed, err)
	}
	if got := linksOf(t, rig, a); len(got) != 0 {
		t.Errorf("the delayed parent change gave %s links %v, want none", a, got)
	}
	if got := linksOf(t, rig, b); len(got) != 1 || got[0] != want {
		t.Errorf("immediately after the delayed parent change, the current owner %s holds links %v, want %v", b, got, want)
	}
}
