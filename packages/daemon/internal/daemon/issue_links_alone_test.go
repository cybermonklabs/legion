package daemon

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
			return
		}
		rig.w.reconcileOwed(t.Context())
		rig.settleTaskAdmission(t)
	}
}

func requireAloneLinks(t *testing.T, rig *issueReconcileRig, key string, want int, when string) {
	t.Helper()
	if got := linksOf(t, rig, key); len(got) != want {
		t.Fatalf("%s: %s holds the links %v, want %d link(s), as Dispatch shows", when, key, got, want)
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
	event  intake.DispatchIssue
	at     int32
	calls  atomic.Int32
	read   chan dispatch.Issue
	resume chan struct{}
}

func (d *pausedLinkRead) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	row, err := d.droppingTaskDispatch.IssueRow(ctx, key)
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
	t.Run("the confirming read", func(t *testing.T) { checkDelayedLinkRead(t, 2) })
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
	done := make(chan error, 1)
	hint := intake.IssueHint{Issue: a, Revision: old.Seq, Event: 1000 + old.Seq, Kind: "issue.updated", Links: true}
	if !rig.w.taskIssues.offer(t.Context(), hint, func(err error) { done <- err }) {
		t.Fatal("the issue worker refused the first owner's event")
	}
	row := testwait.Receive(t, "the first owner's Dispatch read", wrapped.read)
	if len(row.Links) != 1 || row.Links[0].URL != aloneLinkURL {
		t.Fatalf("the first owner's read shows %v, want the link before it moves", row.Links)
	}
	hideAloneLinks(rig, a)
	rig.client.move(t, a, "external_links", func(*dispatch.IssueSummary) {})
	rig.receiveWithTaskWorker(t, rig.client.linkPullRequest(t, b, aloneLinkURL))
	want := linkedPull{Repo: "acme/widgets", Number: 8}
	linked(t, rig, b, "the new owner's event while the old read is paused", want)
	close(wrapped.resume)
	var changed *record.PullRequestLinkOwnershipChanged
	if err := testwait.Receive(t, "the first owner's event to finish", done); !errors.As(err, &changed) || changed.Issue != a {
		t.Errorf("the first owner's event returned %v, want a retry after ownership changed", err)
	}
	linked(t, rig, b, "the first owner's delayed read", want)
	linkedAll(t, rig, a, "the first owner's delayed read")
	if got := readIssue(t, rig.w.pool, a); got == nil || got.LinksSeq != 0 {
		t.Fatalf("the rejected link read left %s at %+v, want its link sequence to remain zero", a, got)
	}

	hideAloneLinks(rig, b)
	rig.client.move(t, b, "external_links", func(*dispatch.IssueSummary) {})
	rig.receiveWithTaskWorker(t, rig.client.linkPullRequest(t, a, aloneLinkURL))
	linked(t, rig, a, "a current event that moves the link back", want)
	linkedAll(t, rig, b, "a current event that moves the link back")
}

func TestADelayedLinkReadDoesNotRestoreARemovedLink(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	for range 4 {
		rig.client.move(t, b, "title", func(*dispatch.IssueSummary) {})
	}
	original := rig.client.linkPullRequest(t, a, aloneLinkURL)
	wrapped := &pausedLinkRead{
		droppingTaskDispatch: rig.w.dispatch.(*droppingTaskDispatch),
		event:                original, at: 2, read: make(chan dispatch.Issue, 1), resume: make(chan struct{}),
	}
	rig.w.dispatch = wrapped
	rig.w.taskIssues.client = wrapped
	done := make(chan error, 1)
	hint := intake.IssueHint{Issue: a, Revision: original.Seq, Event: 1000 + original.Seq, Kind: "issue.updated", Links: true}
	if !rig.w.taskIssues.offer(t.Context(), hint, func(err error) { done <- err }) {
		t.Fatal("the issue worker refused the former owner's link event")
	}
	row := testwait.Receive(t, "the former owner's confirming read", wrapped.read)
	if len(row.Links) != 1 || row.Links[0].URL != aloneLinkURL {
		t.Fatalf("the former owner's confirmation shows %v, want the link before transfer", row.Links)
	}
	hideAloneLinks(rig, a)
	rig.client.move(t, a, "external_links", func(*dispatch.IssueSummary) {})
	want := linkedPull{Repo: "acme/widgets", Number: 8}
	rig.receiveWithTaskWorker(t, rig.client.linkPullRequest(t, b, aloneLinkURL))
	linked(t, rig, b, "after the new owner takes the link", want)

	hideAloneLinks(rig, b)
	rig.receiveWithTaskWorker(t, rig.client.move(t, b, "external_links", func(*dispatch.IssueSummary) {}))
	linkedAll(t, rig, b, "after the new owner removes the link")
	linkedAll(t, rig, a, "after the new owner removes the link and before the former read resumes")

	close(wrapped.resume)
	var changed *record.PullRequestLinkOwnershipChanged
	if err := testwait.Receive(t, "the former owner's confirming read to finish", done); !errors.As(err, &changed) || changed.Issue != a {
		t.Errorf("the former owner's confirming read returned %v, want a retry after ownership changed", err)
	}
	if got := linksOf(t, rig, a); len(got) != 0 {
		t.Errorf("the former owner's delayed confirmation restored links %+v after the new owner removed them", got)
	}
	linkedAll(t, rig, b, "after the former owner's delayed confirmation resumes")
	if got := readIssue(t, rig.w.pool, a); got == nil || got.LinksSeq != 0 {
		t.Errorf("the rejected link read left %s at %+v, want its link sequence to remain zero", a, got)
	}

	current := rig.client.linkPullRequest(t, a, aloneLinkURL)
	rig.receiveWithTaskWorker(t, current)
	linked(t, rig, a, "after a current Dispatch event attaches the link again", want)
	if got := readIssue(t, rig.w.pool, a); got == nil || got.LinksSeq != current.Seq {
		t.Errorf("the current link event left %s at %+v, want link sequence %d", a, got, current.Seq)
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
		return dispatch.Issue{}, errors.New("Dispatch did not confirm the link read")
	case <-ctx.Done():
		return dispatch.Issue{}, ctx.Err()
	}
}

func TestAFailedLinkReadDoesNotHoldOrUndoUnrelatedAdmission(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	rig.client.linkPullRequest(t, a, aloneLinkURL)
	rig.client.linkPullRequest(t, b, "https://github.com/acme/widgets/pull/9")
	client := &failedAdmissionLinkRead{
		droppingTaskDispatch: rig.w.dispatch.(*droppingTaskDispatch),
		issue:                a, read: make(chan struct{}), release: make(chan struct{}),
	}
	rig.w.dispatch, rig.w.taskIssues.client = client, client
	done := make(chan issueReconcileOwed, 1)
	go func() {
		done <- rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{a, b})
	}()
	testwait.Receive(t, "the first issue's link confirmation to start", client.read)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	err := store.TransactAdmission(ctx, rig.w.pool, func(context.Context, pgx.Tx) error { return nil })
	cancel()
	close(client.release)
	left := testwait.Receive(t, "the reconcile with one refused link read", done)
	if err != nil {
		t.Errorf("unrelated admission could not take its lock during a Dispatch read: %v", err)
	}
	if left.all || len(left.issues) != 1 || !left.issues[a] {
		t.Errorf("after refusing %s's link read, the owed work is %+v, want only %s", a, left, a)
	}
	linked(t, rig, b, "the other issue's failed link read", linkedPull{Repo: "acme/widgets", Number: 9})
	linkedAll(t, rig, a, "its failed confirmation")
}

func TestAFailedLinkReadLeavesTheNativeNotificationForRetry(t *testing.T) {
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
	if err := testwait.Receive(t, "the failed issue read to return to intake", done); !errors.Is(err, unavailable) {
		t.Errorf("the native worker completed a link notification with %v after its source read failed, want the read error so intake retries it", err)
	}
	linkedAll(t, rig, key, "Dispatch's failed read")

	rig.client.mu.Lock()
	delete(rig.client.rowErrs, key)
	rig.client.mu.Unlock()
	rig.receiveWithTaskWorker(t, event)
	linked(t, rig, key, "retrying the same notification", linkedPull{Repo: "acme/widgets", Number: 8})
}

type delayedIssueDetail struct {
	*droppingTaskDispatch
	older dispatch.Issue
	ready atomic.Bool
}

func (d *delayedIssueDetail) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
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

func TestALinkNoticeWaitsForItsIssueDetail(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	key := reconcileRunning
	client := delayIssueDetail(t, rig, key)
	rig.client.move(t, key, "title", func(*dispatch.IssueSummary) {})
	event := rig.client.linkPullRequest(t, key, aloneLinkURL)
	done := make(chan error, 1)
	hint := intake.IssueHint{Issue: key, Revision: event.Seq, Event: 1000 + event.Seq, Kind: "issue.updated", Links: true}
	if !rig.w.taskIssues.offer(t.Context(), hint, func(err error) { done <- err }) {
		t.Fatal("the native issue worker refused to queue the link event")
	}
	if err := testwait.Receive(t, "intake's result after a successful but behind detail read", done); err == nil {
		t.Errorf("intake can acknowledge the notice at sequence %d after reading detail at %d", event.Seq, client.older.LastSeq)
	}
	if !rig.w.owesIssueReconcile() {
		t.Error("the native worker left no issue read owed")
	}
	linkedAll(t, rig, key, "the older detail with no link")

	client.ready.Store(true)
	rig.receiveWithTaskWorker(t, event)
	linked(t, rig, key, "retrying the same notification with current detail", linkedPull{Repo: "acme/widgets", Number: 8})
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
			for _, when := range []string{"after the listing", "after a second read of the still-behind detail"} {
				got := readIssue(t, rig.w.pool, key)
				if !rig.w.owesIssueReconcile() || got == nil || got.LastDispatchSeq != 1 || got.LinksSeq != 0 {
					t.Errorf("%s: issue is %+v with a read owed = %v; want the record at sequence 1, links sequence 0 and a read still owed",
						when, got, rig.w.owesIssueReconcile())
				}
				rig.w.reconcileOwed(t.Context())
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
	key := reconcileRunning
	event := rig.client.move(t, key, "status", func(issue *dispatch.IssueSummary) { issue.Status = "todo" })
	rig.client.mu.Lock()
	rig.client.rowErrs = map[string]error{key: errors.New("Dispatch could not return the listed issue")}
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
	if got := readIssue(t, rig.w.pool, key); got == nil || got.LastDispatchSeq != event.Seq-1 {
		t.Fatalf("the unread issue advanced through admission: %+v", got)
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
	linked(t, rig, key, "the gap whose initial record snapshot missed the issue", linkedPull{Repo: "acme/widgets", Number: 8})
}

func TestANewerConfirmationProtectsAnUnchangedLinkOwner(t *testing.T) {
	t.Run("the same owner", func(t *testing.T) { checkNewerLinkConfirmation(t, false) })
	t.Run("the same owner beside a transfer", func(t *testing.T) { checkNewerLinkConfirmation(t, true) })
}

func checkNewerLinkConfirmation(t *testing.T, moveAnother bool) {
	t.Helper()
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	a, b := reconcileRunning, reconcileWaiting
	want := []linkedPull{{Repo: "acme/widgets", Number: 8}}
	rig.receiveWithTaskWorker(t, rig.client.linkPullRequest(t, a, aloneLinkURL))
	linkedAll(t, rig, a, "the initial native notification", want...)
	if moveAnother {
		seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			return records.ReplacePullRequestLinks(ctx, tx, b, []record.PullRequestLink{{Repo: "acme/widgets", Number: 9}})
		})
		linked(t, rig, b, "recording the second link before it moves", linkedPull{Repo: "acme/widgets", Number: 9})
	}

	hideAloneLinks(rig, a)
	rig.client.move(t, a, "external_links", func(*dispatch.IssueSummary) {})
	transfer := rig.client.linkPullRequest(t, b, aloneLinkURL)
	wrapped := &pausedLinkRead{
		droppingTaskDispatch: rig.w.dispatch.(*droppingTaskDispatch),
		event:                transfer, at: 2, read: make(chan dispatch.Issue, 1), resume: make(chan struct{}),
	}
	rig.w.dispatch = wrapped
	rig.w.taskIssues.client = wrapped
	done := make(chan error, 1)
	hint := intake.IssueHint{Issue: b, Revision: transfer.Seq, Event: 1000 + transfer.Seq, Kind: "issue.updated", Links: true}
	if !rig.w.taskIssues.offer(t.Context(), hint, func(err error) { done <- err }) {
		t.Fatal("the issue worker refused the link transfer")
	}
	row := testwait.Receive(t, "the transfer's confirming Dispatch read", wrapped.read)
	if len(row.Links) != 1 || row.Links[0].URL != aloneLinkURL {
		t.Fatalf("the confirming read shows %v, want B's link before it moves back", row.Links)
	}

	hideAloneLinks(rig, b)
	rig.client.move(t, b, "external_links", func(*dispatch.IssueSummary) {})
	returned := rig.client.linkPullRequest(t, a, aloneLinkURL)
	if moveAnother {
		returned = rig.client.linkPullRequest(t, a, "https://github.com/acme/widgets/pull/9")
		want = append(want, linkedPull{Repo: "acme/widgets", Number: 9})
	}
	rig.receiveWithTaskWorker(t, returned)
	linkedAll(t, rig, a, "the newer confirmation of the recorded owner", want...)
	if got := readIssue(t, rig.w.pool, a); got == nil || got.LinksSeq != returned.Seq {
		t.Fatalf("the newer confirmation left %s at %+v, want link sequence %d", a, got, returned.Seq)
	}

	close(wrapped.resume)
	var changed *record.PullRequestLinkOwnershipChanged
	if err := testwait.Receive(t, "the delayed transfer to finish", done); !errors.As(err, &changed) || changed.Issue != b {
		t.Errorf("the delayed transfer returned %v, want a retry after the newer confirmation", err)
	}
	if got := linksOf(t, rig, a); !slices.Equal(got, want) {
		t.Errorf("after the delayed transfer, the confirmed owner %s holds links %v, want %v", a, got, want)
	}
	if got := linksOf(t, rig, b); len(got) != 0 {
		t.Errorf("after the delayed transfer, the former owner %s holds links %v, want none", b, got)
	}
	if got := readIssue(t, rig.w.pool, b); got == nil || got.LinksSeq != 0 {
		t.Errorf("the rejected transfer left %s at %+v, want its link sequence to remain zero", b, got)
	}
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
