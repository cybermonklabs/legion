package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestQuietTreeReachesItsRegisteredController(t *testing.T) {
	const root, first, second = "LEGION-941", "ses_quiet_first", "ses_quiet_second"
	for _, arm := range []string{"trigger-and-suppression", "prior-queued-and-published", "restart", "controller-change", "deduplication"} {
		t.Run(arm, func(t *testing.T) {
			r := newGoalTimerRig(t, "", false)
			listener := newControllerRoleListener()
			var received sync.Map
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodPost {
					listener.ServeHTTP(w, req)
					return
				}
				before := len(listener.publishes())
				reply := httptest.NewRecorder()
				listener.ServeHTTP(reply, req)
				if got := listener.publishes(); len(got) > before && reply.Code == http.StatusOK {
					listener.mu.Lock()
					holder := listener.holder
					listener.mu.Unlock()
					received.Store(got[before].DedupeKey, holder)
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]string{"holder": holder})
					return
				}
				w.WriteHeader(reply.Code)
				_, _ = w.Write(reply.Body.Bytes())
			}))
			t.Cleanup(server.Close)
			attach := func() { r.runner.notices = notify.New(server.URL, "") }
			attach()
			registerProjectControllerAs(t, r.pool.Config().ConnString(), "legion", first)
			listener.answer(first, notify.StateLive)
			session := first
			r.seed(root, phase.Implementing, "in_progress")
			mark := func(age time.Duration) {
				t.Helper()
				if _, err := r.pool.Exec(r.ctx, `update issues set moved_at = $2 where key = $1`, root, r.clock.Now().Add(-age)); err != nil {
					t.Fatal(err)
				}
			}
			var ticks int
			pass := func() {
				t.Helper()
				ticks++
				w := &workflowRuntime{pool: r.pool, records: r.runner.records, recordStore: r.records,
					handlers: r.runner.handlers, dispatch: r.runner.dispatch, dispatchProject: "LEGION",
					now: r.clock.Now, gatedSteps: r.cfg.Gates.Steps(), log: quietLogger(), bootID: fmt.Sprint(ticks)}
				switch entry := any(w).(type) {
				case interface {
					applyReconcileTick(context.Context, time.Time)
				}:
					entry.applyReconcileTick(r.ctx, r.clock.Now())
				case interface {
					applyControllerTick(context.Context, time.Time)
				}:
					entry.applyControllerTick(r.ctx, r.clock.Now())
				default:
					t.Fatal("no periodic admission entry point")
				}
			}
			receipts := func(want int) []controllerRolePublish {
				t.Helper()
				var got []controllerRolePublish
				for _, sent := range listener.publishes() {
					var payload markedNotice
					decoded := sent.Payload != nil && json.Unmarshal([]byte(*sent.Payload), &payload) == nil
					if sent.Message != "tree-stalled on "+root && payload.Kind != record.TreeStalledNotice {
						continue
					}
					holder, _ := received.Load(sent.DedupeKey)
					if !decoded || sent.Message != "tree-stalled on "+root || sent.Topic != controllerRoleTopic ||
						sent.Keep == nil || *sent.Keep || sent.DedupeKey == "" || holder != session || payload.Kind != record.TreeStalledNotice ||
						payload.Key != sent.DedupeKey || payload.Class != record.ClassWake || payload.Origin != noticeOrigin || !strings.Contains(payload.Reason, root) {
						t.Fatalf("controller received the wrong notice: %+v, payload %+v", sent, payload)
					}
					got = append(got, sent)
				}
				if len(got) != want {
					t.Fatalf("controller received %d tree-stalled notices, want %d", len(got), want)
				}
				return got
			}
			readReceipt := func(sent controllerRolePublish) {
				t.Helper()
				grants := credential.New(nil)
				grant, err := grants.MintController(session, 1)
				if err != nil {
					t.Fatal(err)
				}
				server := api.NewServer("127.0.0.1", 0, api.Options{
					Pool: r.pool, Project: "legion", DispatchProject: "LEGION", Grants: grants, Now: r.clock.Now,
				}).Handler
				request, err := json.Marshal(api.ControllerNoticeRequest{GrantID: grant.ID, Key: sent.DedupeKey})
				if err != nil {
					t.Fatal(err)
				}
				reply := httptest.NewRecorder()
				server.ServeHTTP(reply, httptest.NewRequestWithContext(r.ctx, http.MethodPost, "/legion/v1/controller/notice", bytes.NewReader(request)))
				var answer api.ControllerNoticeResponse
				var notice markedNotice
				if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &answer) != nil ||
					json.Unmarshal(answer.Notice, &notice) != nil || answer.Issue != root || notice.Kind != record.TreeStalledNotice ||
					notice.Key != sent.DedupeKey {
					t.Fatalf("controller %s read %d %q, want notice for %s under %s", session, reply.Code, reply.Body.String(), root, sent.DedupeKey)
				}
				t.Logf("controller %s received %s via %s and read it back under %s", session, sent.Message, sent.Topic, sent.DedupeKey)
			}
			drain := func() {
				t.Helper()
				if drained, _ := r.runner.drain(r.ctx, "", []record.OutboxKind{record.OutboxKindControllerNotice}); !drained {
					t.Fatal("the controller outbox did not drain")
				}
			}
			row := func() int64 {
				t.Helper()
				var key int64
				var count int
				if err := r.pool.QueryRow(r.ctx, `select coalesce(min(id),0),count(*) from outbox where issue=$1 and kind='controller_notice' and payload->>'kind'='tree-stalled'`, root).Scan(&key, &count); err != nil {
					t.Fatal(err)
				}
				if count > 1 {
					t.Fatalf("found %d queued tree-stalled notices for %s, want at most one", count, root)
				}
				return key
			}
			boot := func() {
				t.Helper()
				var err error
				s := any(r.trees)
				switch x := s.(type) {
				case interface {
					RetireObsoleteWorkAtBoot(context.Context, string) error
				}:
					err = x.RetireObsoleteWorkAtBoot(r.ctx, "LEGION")
				case interface {
					RetireMergeForwardAtBoot(context.Context, string) error
				}:
					err = x.RetireMergeForwardAtBoot(r.ctx, "LEGION")
				default:
					err = fmt.Errorf("no boot retirement entry point")
				}
				if err != nil {
					t.Fatal(err)
				}
				r.configure(0)
				attach()
			}
			mark(6 * time.Hour)
			pass()
			drain()
			receipts(0)
			if got := row(); got != 0 {
				t.Fatalf("an issue at the quiet bound queued notice %d", got)
			}
			mark(7 * time.Hour)
			pass()
			queued := row()
			if queued == 0 {
				t.Fatal("quiet tree did not enqueue its notice")
			}
			key := rowKey(t, r.pool, queued)
			pass()
			if got := row(); got != queued {
				t.Fatalf("a second pass changed prior queued notice %d to %d", queued, got)
			}
			if arm == "prior-queued-and-published" {
				boot()
				if got := row(); got != queued {
					t.Fatalf("boot changed queued notice %d to %d", queued, got)
				}
			}
			if arm == "controller-change" {
				registerProjectControllerAs(t, r.pool.Config().ConnString(), "legion", second)
				drain()
				receipts(0)
				if got := row(); got != queued {
					t.Fatalf("nonmatching holder changed queued notice %d to %d", queued, got)
				}
				listener.answer(second, notify.StateLive)
				session = second
				r.advance(time.Hour)
			}
			drain()
			got := receipts(1)[0]
			if got.DedupeKey != key || row() != 0 {
				t.Fatalf("receipt key = %q, remaining row = %d; want key %q and no queued row", got.DedupeKey, row(), key)
			}
			readReceipt(got)
			if arm == "prior-queued-and-published" {
				before, found, err := store.PublishedControllerNotice(r.ctx, r.pool, "LEGION", queued, r.clock.Now())
				if err != nil || !found || before.Issue != root || before.Key != got.DedupeKey {
					t.Fatalf("published notice %d not retained for %s under %s: found=%t under %q, %v", queued, root, got.DedupeKey, found, before.Key, err)
				}
				boot()
				after, found, err := store.PublishedControllerNotice(r.ctx, r.pool, "LEGION", queued, r.clock.Now())
				if err != nil || !found || after.Issue != before.Issue || string(after.Payload) != string(before.Payload) || after.Key != got.DedupeKey {
					t.Fatalf("boot changed published notice %d: found=%t under %q, %v", queued, found, after.Key, err)
				}
				readReceipt(got)
			}
			if arm == "restart" {
				boot()
			}
			pass()
			drain()
			receipts(1)
			if arm == "deduplication" || arm == "restart" {
				mark(0)
				pass()
				drain()
				receipts(1)
				r.advance(7 * time.Hour)
				pass()
				drain()
				after := receipts(2)
				readReceipt(after[1])
				if after[0].DedupeKey == after[1].DedupeKey {
					t.Fatalf("a second stall reused the first stall's outbox key %q", after[0].DedupeKey)
				}
			}
		})
	}
}
