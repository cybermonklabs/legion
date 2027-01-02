package daemon

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestTheMergersStartWaitsWhileItsMembersChangeSetIsUnrecorded(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Merging)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.holder(reconcileRoot, claim.RoleMerger, supervise.StateQueued, 0)
	const own = "Merge it."
	row := mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleMerger,
		Generation: 1, Phase: phase.Merging, Entry: 1, Task: own}, time.Now())

	if err := r.runner.execute(r.ctx, row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the merger's start with its news unrecorded = %v, want it held (wait.ErrWaiting)", err)
	}
	if spawns := len(r.rt.CallsOf("Spawn")); spawns != 0 {
		t.Fatalf("the runtime spawned %d sessions while the merger's news was unrecorded, want none", spawns)
	}

	r.record(reconcilePair, "")
	task, news := r.says(row)
	if !strings.HasPrefix(task, own+"\n\n") || !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{heldItem(reconcileRoot, 4)}) {
		t.Fatalf("the merger is told %q with the news %+v, want its own text and the spec from 4 to 5", task, news)
	}
}

func TestThreeFailedHistoryReadsRecordTheHistoryUnreadWithNoVersionAndReleaseTheMerger(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Merging)
	r.told(reconcileRoot, record.AudienceHolder, -1)
	r.holder(reconcileRoot, claim.RoleMerger, supervise.StateQueued, 0)
	answers := false
	r.client.before = func(string, int) (int, error) {
		if !answers {
			return 0, errors.New("dispatch: 502 BAD_GATEWAY")
		}
		return 3, nil
	}
	const own = "Merge it."
	row := mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleMerger,
		Generation: 1, Phase: phase.Merging, Entry: 1, Task: own}, time.Now())
	question := record.DesignHistoryQuestion{ArtifactID: reconcileDoc, To: 5}

	for attempts := range designChangesAttempts - 1 {
		if err := r.reconcile(attempts); err == nil || !strings.Contains(err.Error(), "502 BAD_GATEWAY") {
			t.Fatalf("attempt %d under a failing review history = %v, want the failure returned for the outbox to retry", attempts+1, err)
		}
		if _, held := r.historyUnread(question); held {
			t.Fatalf("attempt %d recorded the history unread, want nothing recorded before the last attempt", attempts+1)
		}
		if err := r.runner.execute(r.ctx, row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the merger's start after attempt %d = %v, want it held (wait.ErrWaiting)", attempts+1, err)
		}
	}
	if err := r.reconcile(designChangesAttempts - 1); err != nil {
		t.Fatalf("the last attempt under a failing review history = %v, want the history recorded unread and the row finished", err)
	}
	if took, known := r.toldOf(reconcileRoot, record.AudienceHolder).Took(record.DesignStepSpec); known {
		t.Fatalf("the merger's told version = %d after the last attempt, want none written: a read that failed is no version", took)
	}
	unread, held := r.historyUnread(question)
	if !held || !strings.Contains(unread.Reason, "review history") || !strings.Contains(unread.Reason, "502 BAD_GATEWAY") {
		t.Fatalf("the unread history of %+v = %+v (held %t), want it recorded, naming the failed read and its error", question, unread, held)
	}
	if changes, held := r.recorded(record.VersionPair{ArtifactID: reconcileDoc, From: 0, To: 5}); held {
		t.Fatalf("the change set from version 0 = %+v, want none recorded: nobody read that no version came before", changes)
	}
	if len(r.client.history) != designChangesAttempts || len(r.client.changes) != 0 {
		t.Fatalf("Dispatch was asked the history %d times and a change set %d times, want %d and none", len(r.client.history),
			len(r.client.changes), designChangesAttempts)
	}

	task, news := r.says(row)
	for _, want := range []string{"version 5, since a version the daemon could not read",
		`The version your phase last took could not be read: "Dispatch failed 3 reads of the document's review history, the last with: dispatch: 502 BAD_GATEWAY".`} {
		if !strings.Contains(task, want) {
			t.Fatalf("the merger is told %q once the history is recorded unread, want it to say %q", task, want)
		}
	}
	if strings.Contains(task, "first version a person approved") || len(news.Items) != 1 || news.Items[0].HistoryUnread == nil ||
		!news.Items[0].HistoryUnread.ReadAt.Equal(unread.ReadAt) {
		t.Fatalf("the merger is told %q with the news %+v, want no first approval and the item with no earlier version, with the unread history", task, news)
	}
	news.Items[0].HistoryUnread.ReadAt = unread.ReadAt
	unknown := heldItem(reconcileRoot, 0)
	unknown.From = nil
	unknown.HistoryUnread = &record.DeliveryHistoryUnread{Reason: unread.Reason, ReadAt: unread.ReadAt}
	if !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{unknown}) {
		t.Fatalf("the merger is told the news %+v, want the item with no earlier version and the unread history", news.Items)
	}

	answers = true
	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile once Dispatch answers: %v", err)
	}
	if took, known := r.toldOf(reconcileRoot, record.AudienceHolder).Took(record.DesignStepSpec); !known || took != 3 {
		t.Fatalf("the merger's told version once Dispatch answers = %d (known %t), want 3 written from the review history", took, known)
	}
	if unread, held := r.historyUnread(question); held {
		t.Fatalf("the unread history once Dispatch answers = %+v, want it cleared", unread)
	}
}

func (r *newsReconcileRig) queueReconcile(attempts int) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		if err := record.QueueDesignNews(r.ctx, r.records, tx, reconcileRoot, time.Now()); err != nil {
			return err
		}
		_, err := tx.Exec(r.ctx, `update outbox set attempts = $2 where kind = 'design_changes' and issue = $1`, reconcileRoot, attempts)
		return err
	})
}

func (r *newsReconcileRig) reconcilesQueued() int {
	r.t.Helper()
	var queued int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where kind = 'design_changes' and issue = $1`, reconcileRoot).Scan(&queued); err != nil {
		r.t.Fatalf("count the design_changes rows: %v", err)
	}
	return queued
}

func TestAPendingReconcileHoldsTheMergerOffAnUnreadHistoryUntilItReadsItAgain(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	root := r.member(reconcileRoot, "", phase.Merging)
	r.told(reconcileRoot, record.AudienceHolder, -1)
	r.holder(reconcileRoot, claim.RoleMerger, supervise.StateQueued, 0)
	answers := false
	r.client.before = func(string, int) (int, error) {
		if !answers {
			return 0, errors.New("dispatch: 502 BAD_GATEWAY")
		}
		return 3, nil
	}
	question := record.DesignHistoryQuestion{ArtifactID: reconcileDoc, To: 5}
	const own = "Merge it."
	start := record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleMerger, Generation: 1, Phase: phase.Merging, Entry: 1, Task: own}
	row := mustOutboxRow(t, reconcileRoot, start, time.Now())

	r.queueReconcile(designChangesAttempts - 1)
	if err := r.runner.RunOnce(r.ctx); err != nil {
		t.Fatalf("run the tree's reconcile: %v", err)
	}
	if _, held := r.historyUnread(question); !held || r.reconcilesQueued() != 0 {
		t.Fatalf("after the reconcile's last attempt the history is recorded unread %t with %d reconciles queued, want it recorded and the row finished",
			held, r.reconcilesQueued())
	}
	if err := r.runner.mergerWaitsForTheDesignGate(r.ctx, root, claim.RoleMerger); err != nil {
		t.Fatalf("the merger's hold with the history unread and no reconcile pending = %v, want it released", err)
	}

	answers = true
	r.queueReconcile(0)
	if err := r.runner.mergerWaitsForTheDesignGate(r.ctx, root, claim.RoleMerger); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the merger's hold with a reconcile pending = %v, want it held (wait.ErrWaiting): that reconcile reads the history again", err)
	}
	if err := r.runner.execute(r.ctx, row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the merger's start with a reconcile pending = %v, want it held (wait.ErrWaiting)", err)
	}
	if spawns := len(r.rt.CallsOf("Spawn")); spawns != 0 {
		t.Fatalf("the runtime spawned %d sessions while the reconcile was pending, want none", spawns)
	}
	held, err := r.runner.newsForStart(r.ctx, root, start, mustClaimToken(t, reconcileRoot, claim.RoleMerger))
	if err != nil {
		t.Fatalf("read the news the merger's start would carry: %v", err)
	}
	if held.task != own || held.news != nil || strings.Contains(held.task, "could not be read") || strings.Contains(held.task, "502 BAD_GATEWAY") {
		t.Fatalf("the news the merger's start would carry with a reconcile pending = %q carrying %s, want its own text alone and no word of the old failure",
			held.task, held.news)
	}

	if err := r.runner.RunOnce(r.ctx); err != nil {
		t.Fatalf("run the pending reconcile: %v", err)
	}
	if took, known := r.toldOf(reconcileRoot, record.AudienceHolder).Took(record.DesignStepSpec); !known || took != 3 {
		t.Fatalf("the merger's told version after the reconcile = %d (known %t), want 3 written from the review history", took, known)
	}
	if unread, held := r.historyUnread(question); held || r.reconcilesQueued() != 0 {
		t.Fatalf("after the reconcile the unread history = %+v (held %t) with %d reconciles queued, want it cleared and the row finished",
			unread, held, r.reconcilesQueued())
	}
	task, news := r.says(row)
	if !strings.Contains(task, "version 5, since version 3, which your phase last took") || strings.Contains(task, "could not be read") ||
		strings.Contains(task, "502 BAD_GATEWAY") || !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{heldItem(reconcileRoot, 3)}) {
		t.Fatalf("once the reconcile read the history the merger is told %q with the news %+v, want the spec from version 3, which the history gave, and no word of the old failure", task, news)
	}
}

func TestAMergerReleasedOnAnUnreadHistoryIsToldWhatTheRecordSaysWhenItCanListen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		then   func(t *testing.T, r *newsReconcileRig, answers *bool)
		says   []string
		never  []string
		from   *int
		unread bool
	}{
		{name: "nothing read the history since",
			says: []string{"version 5, since a version the daemon could not read",
				`The version your phase last took could not be read: "Dispatch failed 3 reads of the document's review history, the last with: dispatch: 502 BAD_GATEWAY".`},
			never: []string{"first version a person approved"}, unread: true},
		{name: "Dispatch answered and the pair is recorded",
			then: func(t *testing.T, r *newsReconcileRig, answers *bool) {
				*answers = true
				if err := r.reconcile(0); err != nil {
					t.Fatalf("reconcile once Dispatch answers: %v", err)
				}
				if took, _ := r.toldOf(reconcileRoot, record.AudienceHolder).Took(record.DesignStepSpec); took != 3 {
					t.Fatalf("the merger's told version once Dispatch answered = %d, want 3: the case's own premise", took)
				}
			},
			says:  []string{"version 5, since version 3, which your phase last took", `"Design" changed`},
			never: []string{"could not be read", "502 BAD_GATEWAY"}, from: new(3)},
		{name: "a reconcile is pending, which reads the history again",
			then: func(_ *testing.T, r *newsReconcileRig, _ *bool) { r.queueReconcile(0) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			r.member(reconcileRoot, "", phase.Merging)
			r.told(reconcileRoot, record.AudienceHolder, -1)
			r.holder(reconcileRoot, claim.RoleMerger, supervise.StateQueued, 0)
			answers := false
			r.client.before = func(string, int) (int, error) {
				if !answers {
					return 0, errors.New("dispatch: 502 BAD_GATEWAY")
				}
				return 3, nil
			}
			for attempts := range designChangesAttempts {
				_ = r.reconcile(attempts)
			}
			start := enqueueID(t, r.pool, r.records, mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{Op: "start", Tree: reconcileRoot,
				Role: claim.RoleMerger, Generation: 1, Phase: phase.Merging, Entry: 1, Task: "Merge it."}, time.Now()))
			runLeased(t, r.runner, start)
			if spawns := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")); spawns != 1 {
				t.Fatalf("the merger's start on the unread history launched %d sessions, want it released", spawns)
			}

			if tc.then != nil {
				tc.then(t, r, &answers)
			}

			message, told := wordsOfStart(t, r.runner, start)
			for _, want := range tc.says {
				if !strings.Contains(message, want) {
					t.Fatalf("the merger is told %q, want it to say %q", message, want)
				}
			}
			for _, never := range tc.never {
				if strings.Contains(message, never) {
					t.Fatalf("the merger is told %q, want no %q", message, never)
				}
			}
			if tc.says == nil {
				if took, known := r.toldOf(reconcileRoot, record.AudienceHolder).Took(record.DesignStepSpec); message != "" || known {
					t.Fatalf("the merger is told %q and its record says that it took version %d (known %t), want the news owed until the history is read",
						message, took, known)
				}
				return
			}
			if len(told.Items) != 1 {
				t.Fatalf("the merger is told the news %+v, want the one item", told.Items)
			}
			item := told.Items[0]
			if !reflect.DeepEqual(item.From, tc.from) || (item.HistoryUnread != nil) != tc.unread ||
				tc.unread && !strings.Contains(item.HistoryUnread.Reason, "502 BAD_GATEWAY") {
				t.Fatalf("the merger is told %+v, want it since %v, with its unread history %t", item, tc.from, tc.unread)
			}
		})
	}
}

func TestTheReconcileThatRecordsAnUnreadHistorySettlesOnItUnlessAnotherIsPending(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Reviewing)
	r.told(reconcileRoot, record.AudienceHolder, -1)
	r.holder(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, 1)
	r.client.before = func(string, int) (int, error) { return 0, errors.New("dispatch: 502 BAD_GATEWAY") }
	question := record.DesignHistoryQuestion{ArtifactID: reconcileDoc, To: 5}

	r.queueReconcile(designChangesAttempts - 1)
	if err := r.reconcile(designChangesAttempts - 1); err != nil {
		t.Fatalf("the last attempt beside a queued reconcile = %v, want the row finished", err)
	}
	if _, held := r.historyUnread(question); !held {
		t.Fatal("the last attempt recorded no unread history, want it recorded")
	}
	if starts := r.newsStarts(); len(starts) != 0 {
		t.Fatalf("the news-only starts beside a queued reconcile = %v, want none: that reconcile reads the history again", startsTo(starts))
	}

	if err := r.runner.RunOnce(r.ctx); err != nil {
		t.Fatalf("run the queued reconcile: %v", err)
	}
	if r.reconcilesQueued() != 0 {
		t.Fatalf("design_changes rows after the queued reconcile ran = %d, want it finished", r.reconcilesQueued())
	}
	if got := startsTo(r.newsStarts()); !reflect.DeepEqual(got, []string{reconcileRoot + "/reviewer@reviewing"}) {
		t.Fatalf("the news-only starts after the reconcile that ran under its lease = %v, want the reviewer's: its own row is no pending reconcile", got)
	}
}
