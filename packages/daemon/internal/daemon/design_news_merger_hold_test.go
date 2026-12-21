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
)

func TestTheMergerStartsWhileApprovedNewsIsUnrecorded(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Merging)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.holder(reconcileRoot, claim.RoleMerger, supervise.StateQueued, "", 0)
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: reconcileRoot, Step: record.DesignStepSpec,
			ArtifactID: reconcileDoc, LatestVersion: 5, ApprovedVersion: new(5), EverOpened: true})
	})
	r.queueReconcile(0)
	const own = "Merge it."
	row := mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleMerger,
		Generation: 1, Phase: phase.Merging, Entry: 1, Task: own}, time.Now())

	if _, recorded := r.recorded(reconcilePair); recorded || r.reconcilesQueued() != 1 {
		t.Fatal("expected an approved version with its change-set read still pending")
	}
	if err := r.runner.execute(r.ctx, row); err != nil {
		t.Fatalf("merger start before the change set was read: %v", err)
	}
	merger, conn := connectWorker(t, r.ctx, r.sup, reconcileRoot, claim.RoleMerger)
	sent := deliveredTask(t, merger)
	if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != sent.ID || !strings.Contains(prompts[0].Message, own) || len(sent.News) != 0 {
		t.Fatalf("merger did not receive its own start without unread news: prompts=%+v, news=%s", prompts, sent.News)
	}
	if spawns := len(r.rt.CallsOf("Spawn")); spawns != 1 {
		t.Fatalf("runtime spawns = %d, want one merger", spawns)
	}
	if got := r.reconcilesQueued(); got != 1 {
		t.Fatalf("design news rows after launch = %d, want the read still queued", got)
	}
}

func TestUnreadApprovalHistoryReachesTheOwnerOnlyAfterThePendingReadFinishes(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Reviewing)
	r.told(reconcileRoot, record.AudienceHolder, -1)
	r.told(reconcileRoot, record.AudienceArchitect, -1)
	r.holder(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, "", 1)
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, "", 0)
	question := record.DesignHistoryQuestion{ArtifactID: reconcileDoc, To: 5}
	r.client.before = func(string, int) (int, error) { return 0, errors.New("dispatch: 502 BAD_GATEWAY") }
	for attempts := range designChangesAttempts - 1 {
		if err := r.reconcile(attempts); err == nil || !strings.Contains(err.Error(), "502 BAD_GATEWAY") {
			t.Fatalf("attempt %d did not retry the failed history read: %v", attempts+1, err)
		}
		if _, held := r.historyUnread(question); held {
			t.Fatalf("attempt %d marked the history unread before the last attempt", attempts+1)
		}
	}
	r.queueReconcile(designChangesAttempts - 1)
	if err := r.reconcile(designChangesAttempts - 1); err != nil {
		t.Fatal(err)
	}
	if unread, held := r.historyUnread(question); !held || !strings.Contains(unread.Reason, "502 BAD_GATEWAY") {
		t.Fatalf("unread history = %+v (present %t), want the last failed read", unread, held)
	}
	if _, held := r.recorded(record.VersionPair{ArtifactID: reconcileDoc, From: 0, To: 5}); held {
		t.Fatal("unread history was recorded as version zero")
	}
	if got := r.newsStarts(); len(got) != 0 {
		t.Fatalf("news starts while another read is pending = %v, want none", startsTo(got))
	}
	if err := r.runner.RunOnce(r.ctx); err != nil {
		t.Fatal(err)
	}
	if got := startsTo(r.newsStarts()); !reflect.DeepEqual(got, []string{reconcileRoot + "/architect@"}) {
		t.Fatalf("news starts on an unread history = %v, want only the owner", got)
	}

	r.client.before = func(string, int) (int, error) { return 3, nil }
	if err := r.reconcile(0); err != nil {
		t.Fatal(err)
	}
	if got, known := r.toldOf(reconcileRoot, record.AudienceArchitect).Took(record.DesignStepSpec); !known || got != 3 {
		t.Fatalf("owner's baseline after Dispatch recovered = %d (known %t), want 3", got, known)
	}
	if _, held := r.historyUnread(question); held {
		t.Fatal("successful history read did not replace the recorded error")
	}
}

func (r *newsReconcileRig) queueReconcile(attempts int) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		at := time.Now().Add(-time.Second)
		if err := record.QueueDesignNews(r.ctx, r.records, tx, reconcileRoot, at); err != nil {
			return err
		}
		_, err := tx.Exec(r.ctx, `update outbox set attempts = $1 where kind = 'design_changes' and issue = $2`, attempts, reconcileRoot)
		return err
	})
}

func (r *newsReconcileRig) reconcilesQueued() int {
	r.t.Helper()
	var queued int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where kind = 'design_changes' and issue = $1`, reconcileRoot).Scan(&queued); err != nil {
		r.t.Fatal(err)
	}
	return queued
}
