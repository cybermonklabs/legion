package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestConflictMessageToAStoppedSessionWaitsForALiveHolder(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleMerger} {
		t.Run(string(role), func(t *testing.T) {
			ctx := testwait.Context(t)
			const key = "LEGION-208"
			var mu sync.Mutex
			var publishes []listenerwire.PublishRequest
			var session string
			live, handedOff, receipts := false, 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if role, ok := strings.CutPrefix(r.URL.Path, "/v1/roles/"); ok && r.Method == http.MethodGet {
					mu.Lock()
					defer mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					if live {
						_ = json.NewEncoder(w).Encode(map[string]any{"role": role, "holder": session, "holder_state": notify.StateLive, "capabilities": []string{}})
						return
					}
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"no holder for the role","reason":"unclaimed"}`))
					return
				}
				var request listenerwire.PublishRequest
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" || json.NewDecoder(r.Body).Decode(&request) != nil {
					http.Error(w, "invalid publish", http.StatusBadRequest)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				publishes = append(publishes, request)
				w.Header().Set("Content-Type", "application/json")
				switch {
				case live:
					receipts++
					_ = json.NewEncoder(w).Encode(listenerwire.PublishResponse{Holder: session, HolderState: listenerwire.SessionState("live")})
				case request.Handoff == nil || *request.Handoff:
					handedOff++
					_ = json.NewEncoder(w).Encode(listenerwire.PublishResponse{Recipient: session})
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"no holder for the role","reason":"unclaimed"}`))
				}
			}))
			defer server.Close()

			at, status := phase.Testing, "testing"
			kind := record.OutboxKindRoleMessage
			if role == claim.RoleMerger {
				at, status = phase.Merging, "retro"
				kind = record.OutboxKindMergeQueueRemoval
			}
			runner, sup, pool, _ := pullRequestDeliveryRunnerAt(t, notify.New(server.URL, ""), at, status)
			engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			token := launchedClaim(t, sup, key, key, role)
			machine, ok := sup.Machine(token)
			if !ok {
				t.Fatal("the stopped registered session has no daemon claim")
			}
			mu.Lock()
			session = machine.Claim().Session
			mu.Unlock()
			launch := machine.Claim().Generation
			if role == claim.RoleMerger {
				removal := record.MergeQueueRemoval{Number: 86, Head: "sha-1"}
				enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, key, removal, time.Now().Add(-time.Minute)))
			} else {
				read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
					Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
					ReadAt: time.Now().Add(-2 * time.Minute)}
				applyFact(t, pool, "github", "conflict-first", read, engine)
				read.ReadAt = read.ReadAt.Add(time.Minute)
				applyFact(t, pool, "github", "conflict-second", read, engine)
			}
			credited := func(want uint64) {
				t.Helper()
				if role != claim.RoleTester {
					return
				}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					pr, err := runner.records.PullRequestRowOnBranch(ctx, tx, key, claim.IssueBranch(key))
					if err != nil {
						return err
					}
					var got uint64
					if pr != nil && pr.ConflictNotice != nil && pr.ConflictNotice.Delivered {
						got = pr.ConflictNotice.SentLaunch
					}
					if got != want {
						t.Errorf("credited launch %d, want %d", got, want)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			queued := func(when string) (int64, int) {
				t.Helper()
				rows, err := pool.Query(ctx, "select id, attempts from outbox where issue = $1 and kind = $2", key, kind)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var ids []int64
				var attempts int
				for rows.Next() {
					var id int64
					if err := rows.Scan(&id, &attempts); err != nil {
						t.Fatal(err)
					}
					ids = append(ids, id)
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				if len(ids) != 1 {
					t.Fatalf("%s: notice rows %v, want one", when, ids)
				}
				return ids[0], attempts
			}
			waiting, attempts := queued("before the first drain")
			if attempts != 0 {
				t.Fatalf("before the first drain: notice row %d has %d attempts, want 0", waiting, attempts)
			}
			waitingKey := rowKey(t, pool, waiting)
			for i, ahead := range []time.Duration{0, 4 * time.Minute} {
				drainAt(t, runner, ahead, "the registered session is stopped, so the notice waits")
				if id, attempts := queued("stopped session"); id != waiting || attempts != i+1 {
					t.Fatalf("stopped session: notice row %d with %d attempts remains, want row %d waiting for a live holder with %d",
						id, attempts, waiting, i+1)
				}
				credited(0)
			}
			mu.Lock()
			live = true
			mu.Unlock()
			drainAt(t, runner, 8*time.Minute, "the live holder takes the waiting notice")
			credited(launch)
			applyFact(t, pool, "supervise", "same-launch-ready", intake.ClaimReady{Issue: key, Role: role, Launch: launch}, engine)
			drainAt(t, runner, 12*time.Minute, "the same launch has already received the notice")
			mu.Lock()
			defer mu.Unlock()
			if handedOff != 0 || receipts != 1 || len(publishes) != 3 {
				t.Fatalf("publishes=%d hand-offs=%d live receipts=%d, want 3 attempts, no hand-off and one receipt", len(publishes), handedOff, receipts)
			}
			for i, sent := range publishes {
				if sent.Topic != notify.RoleTopicPrefix+string(token) || sent.Handoff == nil || *sent.Handoff {
					t.Errorf("publish %+v, want this role's topic with handoff: false", sent)
				}
				if want := record.AfterRefusals(waitingKey, i); sent.DedupeKey != want {
					t.Errorf("publish %d carried dedupe key %q, want %q, the waiting row's after the %d refusals before it", i, sent.DedupeKey, want, i)
				}
			}
		})
	}
}
