package daemon

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestNoticeRuntimeRoutesOnlyToItsRecipientOrItsIssue(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	const reason = "The daemon kept pod pod-a and the work on its disk."
	for _, tc := range []struct {
		name       string
		architect  supervise.ClaimState
		controller bool
		fallback   bool
	}{
		{name: "unavailable_architect", architect: supervise.StateFailed, fallback: true},
		{name: "live_architect", architect: supervise.StateWorking},
		{name: "explicit_controller_report", controller: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &holderPublisher{}
			publisher.holds(legionController, "ses_controller")
			roleTopic := architectTopic(t, issue)
			if tc.architect != "" {
				architect := architectClaim(t, sup, issue, tc.architect)
				publisher.holds(string(architect), "ses_architect")
				publisher.holdBy(func() string { return "ses_architect" })
			}
			if tc.fallback {
				publisher.setAbsent(roleTopic)
			}
			board := &postingDispatch{t: t}
			alerts := &pubsubStandin{}
			var logged bytes.Buffer
			clock := time.Now()
			now := func() time.Time { return clock }
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
				notices: publisher, supervisor: sup, project: "legion", dispatch: board, now: now,
				alerts: alertRouteTo(t, &logged, alerts), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
			var payload record.OutboxPayload = record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect, Reason: reason}
			wantTopics := []string{roleTopic}
			if tc.controller {
				payload = record.ControllerNotice{Kind: record.ArchitectEscalationNotice, Role: claim.RoleArchitect, Reason: reason}
				wantTopics = []string{controllerRoleTopic}
			} else if tc.fallback {
				wantTopics = nil
			}
			row := mustOutboxRow(t, issue, payload, clock)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				row.ID, err = records.EnqueueID(ctx, tx, row)
				return err
			}); err != nil {
				t.Fatalf("enqueue the original notice row: %v", err)
			}
			for range 3 {
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run the notice outbox: %v", err)
				}
			}
			attempts, published := publisher.snapshot()
			var topics []string
			for _, publication := range published {
				topics = append(topics, publication.topic)
			}
			board.mu.Lock()
			posts := board.posted
			board.mu.Unlock()
			if attempts != len(wantTopics) || !slices.Equal(topics, wantTopics) {
				t.Errorf("Envoy got %d attempts, accepted topics %v; want only publishes to %v", attempts, topics, wantTopics)
			}
			if tc.fallback {
				if bodies := posts[issue]; len(posts) != 1 || len(bodies) != 1 || !strings.Contains(bodies[0], reason) ||
					!strings.HasSuffix(bodies[0], record.MessageMarker(row.ID)) {
					t.Errorf("Dispatch accepted posts %v, want one message with the original notice from row %d on %s", posts, row.ID, issue)
				}
			} else if len(posts) != 0 {
				t.Errorf("a reachable recipient also got issue posts %v", posts)
			}
			requireNoFallbackAlerts(t, alerts)
		})
	}
}
