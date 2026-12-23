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

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A conflict notice to the tester, and a merge-forward ask to the merger, whose role's one
// registered session has stopped, wait in the outbox for a live holder. The real HTTPPublisher
// publishes each to a stand-in listener that does what the listener does for a stopped Legion
// agent (handOffToLegion): a body without "handoff": false is handed to the session's daemon and
// answered 200 naming the session as its recipient and no holder, and a body that opts out is
// answered 404 unclaimed, as for a role nobody holds, which its role route answers too. No daemon
// reads a hand-off (listenerwire.LegionHandoff), so such a 200 would end the row delivered while
// no turn of the session heard it. The same row stays queued through two drains, its attempts
// counted, and credits no launch; the live holder that comes back takes it once, under that row's
// dedupe key with the count of the listener's two refusals after it (record.AfterRefusals), and
// the same launch's ready then sends nothing again.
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
			var asked *record.MergeForward
			if role == claim.RoleMerger {
				at, status = phase.Merging, "retro"
				asked = &record.MergeForward{Head: "sha-1", Base: "main", Role: role, Phase: at,
					Why: record.ConflictMergeNext, AskedAt: time.Now()}
			}
			runner, sup, pool, _ := mergeForwardRunnerAt(t, notify.New(server.URL, ""), at, status, record.PullRequestOpen, asked)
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
			kind := (record.RoleMessage{}).OutboxKind()
			if asked != nil {
				kind = (record.MergeForwardMessage{}).OutboxKind()
				ask := record.MergeForwardMessage{Role: role, Step: record.MergeForwardAsk, Head: "sha-1", Base: "main",
					Phase: at, PullRequest: 86, Why: record.ConflictMergeNext}
				enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, key, ask, time.Now().Add(-time.Minute)))
			} else {
				read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
					Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
					Rules: &record.BaseRules{}, ReadAt: time.Now().Add(-2 * time.Minute)}
				applyFact(t, pool, "github", "conflict-first", read, engine)
				read.ReadAt = read.ReadAt.Add(time.Minute)
				applyFact(t, pool, "github", "conflict-second", read, engine)
			}
			credited := func(want uint64) {
				t.Helper()
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					pr, err := runner.records.PullRequestRowOnBranch(ctx, tx, key, claim.IssueBranch(key))
					if err != nil {
						return err
					}
					var got uint64
					if role == claim.RoleMerger && pr != nil && pr.MergeForward != nil {
						got = pr.MergeForward.SentLaunch
					} else if pr != nil && pr.ConflictNotice != nil && pr.ConflictNotice.Delivered {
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
			// queued reads the issue's notice rows, and fails unless there is exactly one: its id and
			// its attempts so far. A refusal that ended the row and queued a new one would show a new
			// id with no attempts, which a count of rows cannot tell from the row waiting.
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
