package daemon

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestAKeptPodsNoticeNeverReachesTheController(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		state         supervise.ClaimState
		source        supervise.SuspendSource
		lingers       bool
		absent        bool
		failedForward bool
		wantKept      bool
	}{
		{"its_architect_failed", supervise.StateFailed, "", false, true, false, true},
		{"its_tree_lingers_and_its_architect_stopped_with_it", supervise.StateSuspended, "", true, true, false, true},
		{"its_tree_lingers_after_project_release", supervise.StateSuspended, supervise.SuspendedByProjectRelease, true, true, false, true},
		{"failed_forward_after_project_release", supervise.StateSuspended, supervise.SuspendedByProjectRelease, true, true, true, true},
		{"control:_its_architect_holds_its_role", supervise.StateWorking, "", false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, tc.lingers)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			const oldSession = "ses_arch"
			token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
			if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
				Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
				Role: claim.RoleArchitect, State: tc.state, SuspendedBy: tc.source, Session: oldSession,
			}, ""); err != nil {
				t.Fatalf("create the architect claim: %v", err)
			}
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			topic := architectTopic(t, "LEGION-1")
			publisher := &holderPublisher{keeps: true}
			publisher.holds(legionController, "ses_controller")
			publisher.holds(string(token), oldSession)
			now := time.Now().UTC().Truncate(time.Microsecond)
			runner := &outbox{log: slog.New(slog.NewTextHandler(&syncBuffer{}, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
				supervisor: sup, project: "legion", now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			kept := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect,
				Reason: "The daemon did not delete the pod of LEGION-1 (pod pod-a)."}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", kept, now))
			var id int64
			var createdAt time.Time
			if err := pool.QueryRow(ctx, `select id, created_at from outbox where kind = 'notice'`).Scan(&id, &createdAt); err != nil {
				t.Fatalf("read the original workspace notice: %v", err)
			}
			wantKey := record.OutboxPublishKey(id, createdAt)
			if tc.failedForward {
				live, _ := newOutboxSupervisor(t, "legion", t.TempDir())
				architectClaimOn(t, live, "LEGION-1", supervise.StateWorking, oldSession)
				runner.supervisor = live
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run the original workspace notice: %v", err)
				}
				_, received := publisher.snapshot()
				if len(received) != 1 {
					t.Fatalf("original publications = %+v, want the architect's notice", received)
				}
				requireRetainedNoticePayload(t, received[0], topic, wantKey, kept)
				runner.supervisor = sup
				publisher.setAbsent(topic)
				report := laneReport{"evt-released", "delivery_failed", topic, "workspace-kept on LEGION-1", kept, wantKey, oldSession}
				for _, event := range []string{"evt-released", "evt-repeated"} {
					report.eventID = event
					if err := runner.rehold(ctx, report.envelope(t)); err != nil {
						t.Fatalf("handle the old session's failed forward: %v", err)
					}
				}
				var copies int
				var due time.Time
				if err := pool.QueryRow(ctx, `select count(*), coalesce(min(next_at), $2) from outbox
					where kind = 'notice' and (payload->>'resend_of')::bigint = $1`, id, now).Scan(&copies, &due); err != nil {
					t.Fatalf("read resends after duplicate reports: %v", err)
				}
				if copies != 1 || !due.Equal(now.Add(noticeReholdDelays[0])) {
					t.Errorf("duplicate reports left %d resend rows, first due at %v; want one due at %v", copies, due, now.Add(noticeReholdDelays[0]))
				}
				if rows := outboxRows(t, pool); rows != copies {
					t.Errorf("duplicate reports left %d rows including %d architect resends, want no other rows", rows, copies)
				}
				now = now.Add(noticeReholdDelays[0])
				kept.Resends = 1
			} else if tc.absent {
				publisher.setAbsent(topic)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the workspace-kept notice: %v", err)
			}
			if rows := outboxRows(t, pool); rows != 0 {
				t.Errorf("outbox has %d rows after delivery, want none", rows)
			}
			_, delivered := publisher.snapshot()
			retained := publisher.keptCopies()
			switch {
			case tc.wantKept:
				wantLive := 0
				if tc.failedForward {
					wantLive = 1
				}
				if len(delivered) != wantLive {
					t.Errorf("live publications = %+v, want no additional send to the controller or the stopped architect", delivered)
				}
				if len(retained) != 1 {
					t.Fatalf("retained publications = %+v, want one for the architect", retained)
				}
				stored, err := store.PublishedNoticeKeyKept(ctx, pool, wantKey)
				if err != nil || !stored {
					t.Errorf("published key %q kept for failed-forward reports = %t, %v; want true", wantKey, stored, err)
				}
				requireRetainedNoticePayload(t, retained[0], topic, wantKey, kept)
			default:
				if len(delivered) != 1 || len(retained) != 0 {
					t.Fatalf("live publications = %+v, retained = %+v; want only the live architect's notice", delivered, retained)
				}
				requireRetainedNoticePayload(t, delivered[0], topic, wantKey, kept)
			}
		})
	}
	t.Run("control:_the_boot_will_start_its_architect_for_an_open_retro", func(t *testing.T) {
		root := checkRoot()
		r := newRetroOutboxRig(t, []record.Issue{root})
		_, token := r.claimOf(root, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByProjectRelease)
		r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
		publisher := &holderPublisher{}
		publisher.holds(string(token), "ses_old")
		r.runner.notices = publisher
		kept := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect, Reason: "The pod was kept."}
		row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, root.Key, kept, time.Now()))
		if err := r.runner.notice(r.ctx, row, kept); !errors.Is(err, errNoticeWaits) || !errors.Is(err, wait.ErrWaiting) || wait.OnlyRoutine(err) {
			t.Fatalf("notice for the architect the boot will start = %v, want the ordinary notice backoff", err)
		}
		rows := outboxRows(t, r.pool)
		if attempts, _ := publisher.snapshot(); attempts != 0 || rows != 1 {
			t.Fatalf("notice published %d times with %d rows left, want just the waiting row and no publish", attempts, rows)
		}
	})
}

func TestOwnedFaultsAreRetainedForTheResolvedArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		notice record.Notice
		issue  string
	}{
		{record.Notice{Kind: record.WorkspaceTakenNotice, Role: claim.RoleArchitect, Reason: "The replacement kept the volume."}, "LEGION-1"},
		{record.Notice{Kind: record.CoreObligationConfigNotice, Reason: "The model is no longer configured.",
			Obligation: &record.ObligationRef{Kind: "step", Subject: "build", Episode: 7}}, "LEGION-1"},
		{record.Notice{Kind: "session-store-fault", Role: claim.RoleImplementer, Reason: "The session store did not answer."}, "LEGION-1"},
		{record.Notice{Kind: record.ClaimWriteRefusedNotice, Role: claim.RoleArchitect, Reason: "The child architect's claim write was refused."}, "LEGION-2"},
		{record.Notice{Kind: "worker-stalled", Role: claim.RoleArchitect, Reason: "The child architect's worker could not stop."}, "LEGION-2"},
	} {
		t.Run(string(tc.notice.Kind), func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateFailed, "ses_failed")
			architectClaimOn(t, sup, "LEGION-2", supervise.StateWorking, "ses_child")
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &holderPublisher{keeps: true}
			publisher.holds(legionController, "ses_controller")
			rootTopic := architectTopic(t, "LEGION-1")
			publisher.setAbsent(rootTopic)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
				supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, tc.issue, tc.notice, time.Now()))
			var id int64
			var createdAt time.Time
			if err := pool.QueryRow(ctx, `select id, created_at from outbox where issue = $1 and kind = 'notice'`, tc.issue).Scan(&id, &createdAt); err != nil {
				t.Fatalf("read the original fault notice: %v", err)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("deliver the fault: %v", err)
			}
			_, delivered := publisher.snapshot()
			retained := publisher.keptCopies()
			if rows := outboxRows(t, pool); len(delivered) != 0 || rows != 0 {
				t.Errorf("fault reached live roles %+v and left %d pending rows; want neither", delivered, rows)
			}
			if len(retained) != 1 {
				t.Fatalf("retained publications = %+v, want one to the resolved architect", retained)
			}
			requireRetainedNoticePayload(t, retained[0], rootTopic, record.OutboxPublishKey(id, createdAt), tc.notice)
		})
	}
}

func requireRetainedNoticePayload(t *testing.T, published outboxPublish, topic, key string, want record.Notice) {
	t.Helper()
	if published.topic != topic || published.key != key || !reflect.DeepEqual(published.payload, want) {
		t.Fatalf("publication = %+v, want topic %s, key %s, payload %+v", published, topic, key, want)
	}
}
