package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestQuietTreeNoticeAndGoalCheckReachTheirOwnRoles(t *testing.T) {
	t.Parallel()
	rig := newGoalTimerRig(t, "", false)
	registerProjectControllerAs(t, rig.pool.Config().ConnString(), "legion", "ses_controller")
	rig.seedStarted(goalRootA)
	due := rig.clock.Now().Add(goalHour)
	rig.mustOpen(goalRootA, due)
	rig.tx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "update issues set moved_at = $2 where key = $1", goalRootA, rig.clock.Now().Add(-7*time.Hour))
		return err
	})
	rig.apply(intake.ControllerTick{})
	rig.advance(goalHour)
	rig.drain()
	rig.wantPublications("the original goal timer", goalRootA, due)

	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	rig.runner.notices = notify.New(server.URL, "")
	if drained, _ := rig.runner.drain(rig.ctx, "", []record.OutboxKind{record.OutboxKindControllerNotice}); !drained {
		t.Fatal("the controller notice queue did not drain")
	}
	var stalled []controllerRolePublish
	for _, published := range listener.publishes() {
		if published.Payload == nil {
			continue
		}
		var notice record.Notice
		if err := json.Unmarshal([]byte(*published.Payload), &notice); err != nil {
			t.Fatalf("decode a controller publication: %v", err)
		}
		if notice.Kind == "tree-stalled" {
			stalled = append(stalled, published)
		}
	}
	if len(stalled) != 1 || stalled[0].Topic != controllerRoleTopic || stalled[0].DedupeKey == "" ||
		!strings.Contains(*stalled[0].Payload, goalRootA) {
		t.Fatalf("quiet-tree notice receipts=%v, want one on %s naming %s after the architect received the goal check", stalled, controllerRoleTopic, goalRootA)
	}
	t.Logf("goal timer sent one notice to %s and the listener accepted %q on %s for ses_controller", architectTopic(t, goalRootA), stalled[0].Message, stalled[0].Topic)
}

func TestQuietTreeNoticeWithManyPullRequestsReachesTheController(t *testing.T) {
	t.Parallel()
	const publishBudget = 18 << 10
	rig := newGoalTimerRig(t, "", false)
	registerProjectControllerAs(t, rig.pool.Config().ConnString(), "legion", "ses_controller")
	rig.seedStarted(goalRootA)
	repo := "acme/" + strings.Repeat("w", 95)
	rig.tx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `with seeded as (
			insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
				failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state)
			select $1, $2, n, 'review/' || n, 'head', now(), '[]', 0, 0, '[]', 1, '', '', 'closed'
			from generate_series(1000, 1143) as pr(n)
			returning issue, repo, number
		)
		insert into pull_request_links (issue, repo, number) select issue, repo, number from seeded`, goalRootA, repo)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "update issues set moved_at = $2 where key = $1", goalRootA, rig.clock.Now().Add(-7*time.Hour))
		return err
	})
	rig.apply(intake.ControllerTick{})
	rig.advance(goalHour)

	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	var publishBytes, refusedBytes atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if len(body) > publishBudget {
				refusedBytes.Store(int64(len(body)))
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				_, _ = w.Write([]byte(`{"error":"bus: the message is too large: publish exceeds the payload budget"}`))
				return
			}
			var publish controllerRolePublish
			var notice record.Notice
			if json.Unmarshal(body, &publish) == nil && publish.Payload != nil &&
				json.Unmarshal([]byte(*publish.Payload), &notice) == nil && notice.Kind == record.TreeStalledNotice {
				publishBytes.Store(int64(len(body)))
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		listener.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	rig.runner.notices = notify.New(server.URL, "")
	if drained, _ := rig.runner.drain(rig.ctx, "", []record.OutboxKind{record.OutboxKindControllerNotice}); !drained {
		t.Fatal("the controller notice queue did not drain")
	}

	var count int
	var receipt controllerRolePublish
	var reason string
	for _, published := range listener.publishes() {
		if published.Payload == nil {
			continue
		}
		var notice record.Notice
		if err := json.Unmarshal([]byte(*published.Payload), &notice); err != nil {
			t.Fatalf("decode a controller publication: %v", err)
		}
		if notice.Kind == record.TreeStalledNotice {
			count++
			receipt, reason = published, notice.Reason
		}
	}
	if count != 1 || refusedBytes.Load() != 0 {
		t.Fatalf("controller accepted %d quiet-tree notices for %s, want one. Last refused publish: %d bytes (budget %d)",
			count, goalRootA, refusedBytes.Load(), publishBudget)
	}
	if receipt.Topic != controllerRoleTopic || receipt.DedupeKey == "" {
		t.Fatalf("quiet-tree notice topic=%q dedupe key=%q, want %q and a key", receipt.Topic, receipt.DedupeKey, controllerRoleTopic)
	}
	if !strings.HasPrefix(reason, goalRootA+" has stopped.") ||
		!strings.HasSuffix(reason, "Read the tree and decide what it needs. You can ask a role what it waits on. You can park the tree.") {
		t.Fatal("delivered quiet-tree notice lost the root or the instructions for the controller")
	}
	if !regexp.MustCompile(`\b[1-9][0-9]* details? omitted\b`).MatchString(reason) {
		t.Fatal("delivered quiet-tree notice has no positive count of omitted details")
	}
	if size := publishBytes.Load(); size < int64(len(reason)) || size > publishBudget {
		t.Fatalf("listener read %d quiet-tree publish bytes, want at least %d and at most %d", size, len(reason), publishBudget)
	}
	t.Logf("the controller accepted the %d-byte publish request with %d bytes of reason", publishBytes.Load(), len(reason))
}
