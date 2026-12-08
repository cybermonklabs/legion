package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/requestwake"
	"github.com/sjawhar/envoy/internal/cipher/reread"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

const notificationBarrierChannel = "broker_test_request_barrier"

// notificationCommitTracer pauses the real writer immediately before COMMIT, after
// its notify SQL. It also checks that the notify ran on the connection and transaction
// that updated requests, rather than on a pool connection beside the transaction.
type notificationCommitTracer struct {
	armed   atomic.Bool
	pause   atomic.Bool
	mu      sync.Mutex
	txs     map[uint32]*notificationTransaction
	invalid bool
	commit  chan []string
	release chan struct{}
	unblock func()
}

type notificationTransaction struct {
	updated bool
	ids     []string
}

func (tr *notificationCommitTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !tr.armed.Load() {
		return ctx
	}
	pid := conn.PgConn().PID()
	sql := strings.ToLower(strings.TrimSpace(data.SQL))
	tr.mu.Lock()
	var committing []string
	switch {
	case sql == "begin" || strings.HasPrefix(sql, "begin "):
		tr.txs[pid] = &notificationTransaction{}
	case strings.Contains(sql, "update requests"):
		if tx := tr.txs[pid]; tx != nil {
			tx.updated = true
		}
	case strings.Contains(sql, "pg_notify") && len(data.Args) == 2 && data.Args[0] == requestwake.Channel:
		ids, ok := data.Args[1].([]string)
		tx := tr.txs[pid]
		if !ok || tx == nil || !tx.updated {
			tr.invalid = true
		} else {
			tx.ids = append(tx.ids, ids...)
		}
	case sql == "commit" || sql == "rollback":
		if tx := tr.txs[pid]; tx != nil && sql == "commit" {
			committing = tx.ids
		}
		delete(tr.txs, pid)
	}
	tr.mu.Unlock()
	if len(committing) != 0 && tr.pause.Load() {
		tr.commit <- committing
		select {
		case <-tr.release:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*notificationCommitTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// notificationCapture has a real LISTEN and a registry. A marker on the same Hub
// drains every earlier committed notification without a sleep or an absence timeout.
type notificationCapture struct {
	st        *store.Store
	registry  *requestwake.Registry
	notes     chan string
	drop      atomic.Bool
	connected chan struct{}
	pids      chan uint32
	dials     atomic.Int32
}

func captureRequestNotifications(t *testing.T, st *store.Store, registry *requestwake.Registry, refresh ...func(context.Context, string) error) *notificationCapture {
	t.Helper()
	capture := &notificationCapture{st: st, registry: registry, notes: make(chan string, 2002),
		connected: make(chan struct{}, 4), pids: make(chan uint32, 4)}
	hub := &pglisten.Hub{Owner: "broker", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		conn, err := st.Listener(ctx)
		if err == nil {
			capture.dials.Add(1)
			capture.pids <- conn.PgConn().PID()
		}
		return conn, err
	}}
	hub.Handle(requestwake.Channel, func(id string) {
		if !capture.drop.Load() {
			registry.Notify(id)
		}
		capture.notes <- id
	})
	hub.Handle(notificationBarrierChannel, func(marker string) { capture.notes <- marker })
	hub.OnConnected(func() { capture.connected <- struct{}{} })
	run := hub.Run
	if len(refresh) != 0 {
		run = reread.Register(hub, "self", refresh[0]).Run
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); run(ctx) }()
	t.Cleanup(func() { cancel(); testwait.Receive(t, "the notification Hub to close", done) })
	testwait.Receive(t, "the request LISTEN to succeed", capture.connected)
	return capture
}

func (c *notificationCapture) drain(t *testing.T) []string {
	t.Helper()
	marker := "barrier-" + uuid.NewString()
	if _, err := c.st.Pool.Exec(t.Context(), `select pg_notify($1,$2)`, notificationBarrierChannel, marker); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for {
		id := testwait.Receive(t, "the notification barrier", c.notes)
		if id == marker {
			return ids
		}
		ids = append(ids, id)
	}
}

type notificationFixture struct {
	ts      *testServer
	deps    api.Deps
	tracer  *notificationCommitTracer
	capture *notificationCapture
	fake    *clocktest.Fake
	reads   *heldRowTracer
	held    []notificationHeldRoute
	reader  *requests.Machine
}

func newNotificationFixture(t *testing.T, judged bool, refresh ...func(context.Context, string) error) notificationFixture {
	t.Helper()
	tr := &notificationCommitTracer{txs: make(map[uint32]*notificationTransaction), commit: make(chan []string, 1), release: make(chan struct{})}
	tr.unblock = sync.OnceFunc(func() { close(tr.release) })
	r := notificationFixture{tracer: tr, fake: clocktest.New(time.Now()), reads: newHeldRowTracer()}
	registry := &requestwake.Registry{}
	r.ts = newTestServerOf(t, "", r.fake, func(d *api.Deps) {
		if judged {
			withJudge(t)(d)
		}
		traced, err := store.Open(t.Context(), d.Machine.Store.Pool.Config().ConnString(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = tr })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(traced.Close)
		reader, err := store.Open(t.Context(), d.Machine.Store.Pool.Config().ConnString(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = r.reads })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(reader.Close)
		d.Machine.Store = reader
		d.Enroll.Store = traced
		d.RequestWakes = registry
		r.reader = d.Machine
		d.Machine.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
		r.deps = *d
		m := d.Machine
		r.deps.Machine = &requests.Machine{
			Store: traced, Policy: m.Policy, Secrets: m.Secrets, PendingTTL: m.PendingTTL,
			Audience: m.Audience, Skew: m.Skew, Replay: m.Replay, Subjects: m.Subjects,
			Chain: m.Chain, Judge: m.Judge, Clock: m.Clock, Log: m.Log,
		}
	})
	// The route retains its own Machine and pool; every fixture writer uses this
	// second broker's Machine, so only PostgreSQL connects the commit to the answer.
	r.ts.machine = r.deps.Machine
	t.Cleanup(tr.unblock)
	r.capture = captureRequestNotifications(t, r.ts.Store, registry, refresh...)
	return r
}

func (r notificationFixture) check(t *testing.T, want []string, act func() error) {
	t.Helper()
	// Setup decisions may have notified before this operation; discard only those hints.
	r.capture.drain(t)
	wakes := make([]<-chan struct{}, len(want))
	for i, id := range want {
		wake, unregister := r.capture.registry.Register(id)
		t.Cleanup(unregister)
		wakes[i] = wake
	}
	r.tracer.pause.Store(len(want) != 0)
	defer r.tracer.unblock()
	r.tracer.armed.Store(true)
	defer r.tracer.armed.Store(false)
	committingAt := time.Now()
	if len(want) == 0 {
		if err := act(); err != nil {
			t.Fatal(err)
		}
	} else {
		finished := make(chan error, 1)
		go func() { finished <- act() }()
		select {
		case committing := <-r.tracer.commit:
			got := slices.Clone(committing)
			slices.Sort(got)
			expected := slices.Clone(want)
			slices.Sort(expected)
			if !slices.Equal(got, expected) {
				t.Fatalf("transaction's notify payloads = %v, want %v", got, expected)
			}
		case err := <-finished:
			t.Fatalf("writer returned before the transaction's notification: %v", err)
		case <-testwait.Context(t).Done():
			t.Fatal("writer did not reach its notified commit")
		}
		if before := r.capture.drain(t); len(before) != 0 {
			t.Fatalf("notifications escaped before COMMIT: %v", before)
		}
		for i, wake := range wakes {
			if len(wake) != 0 {
				t.Fatalf("id %s woke before COMMIT", want[i])
			}
		}
		r.requireHeldUnchanged(t)
		committingAt = time.Now()
		r.tracer.unblock()
		if err := testwait.Receive(t, "the notified writer to commit", finished); err != nil {
			t.Fatal(err)
		}
	}
	got := r.capture.drain(t)
	slices.Sort(got)
	expected := slices.Clone(want)
	slices.Sort(expected)
	if !slices.Equal(got, expected) {
		t.Fatalf("committed notification payloads = %v, want %v", got, expected)
	}
	for i, wake := range wakes {
		if len(wake) != 1 {
			t.Fatalf("id %s lost its registry wake", want[i])
		}
	}
	r.tracer.mu.Lock()
	invalid := r.tracer.invalid
	r.tracer.mu.Unlock()
	if invalid {
		t.Fatal("notify did not share the request update's transaction and connection")
	}
	r.finishRoutes(t, committingAt)
}

// Every case retains its transaction/payload proof and exercises the held HTTP route.
func TestEveryHeldReadEndingWriterNotifies(t *testing.T) {
	// Not parallel: finishRoutes holds every ending HTTP answer to answerBy's one-second commit bound.
	for _, name := range []string{"approve", "deny", "judge_approve", "judge_deny"} {
		t.Run(name, func(t *testing.T) {
			judged := strings.HasPrefix(name, "judge_")
			r := newNotificationFixture(t, judged)
			enrollment, key := r.ts.newSessionEnrollment(t, "decision", testApprover)
			_, asked, _ := r.ts.createFor(t, key, enrollment, "export payroll", 600, "DEEL_API_KEY")
			if asked.RecordID == nil || asked.State != "pending" {
				t.Fatalf("create = %+v, want pending", asked)
			}
			state := "denied"
			if name == "approve" || name == "judge_approve" {
				state = "granted"
			}
			r.watch(t, enrolled{id: enrollment, key: key}, []string{asked.RequestID}, state)
			r.check(t, []string{asked.RequestID}, func() error {
				switch name {
				case "judge_approve":
					_, err := r.ts.machine.ApplyJudgeDecision(t.Context(), *asked.RecordID, "notification-model", map[string]any{"verdict": "grant"})
					return err
				case "judge_deny":
					_, err := r.ts.machine.DenyJudged(t.Context(), *asked.RecordID, "notification-model", map[string]any{"verdict": "deny"}, "not this request")
					return err
				default:
					return r.ts.decideOnThePage(t, r.ts.machine, *asked.RecordID, name == "approve")
				}
			})
		})
	}
	for _, name := range []string{"cancel", "expiry", "signin_off", "zero_rows", "rollback", "already_terminal", "batch_1000"} {
		t.Run(name, func(t *testing.T) {
			r := newNotificationFixture(t, false)
			enrollment, key, asked := r.ts.pendingRequest(t)
			ids := []string{asked.RequestID}
			if name == "batch_1000" {
				storetest.ClonePendingRecords(t, r.ts.Store, *asked.RecordID, 1000)
				rows, err := r.ts.Store.Pool.Query(t.Context(), `select id::text from requests where state='pending'`)
				if err != nil {
					t.Fatal(err)
				}
				ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil || len(ids) != 1000 {
					t.Fatalf("batch ids: %d, %v", len(ids), err)
				}
			}
			if name == "expiry" || name == "batch_1000" {
				execNotificationSQL(t, r.ts.Store, `update requests set pending_expires_at=now()-interval '1 minute' where state='pending'`)
			}
			if name == "already_terminal" {
				if err := r.ts.decideOnThePage(t, r.ts.machine, *asked.RecordID, false); err != nil {
					t.Fatal(err)
				}
			}
			want := ids
			if name == "zero_rows" || name == "rollback" || name == "already_terminal" {
				want = nil
			}
			state := map[string]string{"cancel": "cancelled", "expiry": "expired", "signin_off": "denied", "batch_1000": "expired",
				"zero_rows": "continues", "rollback": "continues", "already_terminal": "immediate:denied"}[name]
			r.watch(t, enrolled{id: enrollment, key: key}, ids, state)
			r.check(t, want, func() error {
				switch name {
				case "cancel":
					return r.ts.machine.Cancel(t.Context(), asked.RequestID, enrollment)
				case "expiry", "batch_1000":
					n, err := r.ts.machine.ExpirePending(t.Context(), time.Now())
					if err == nil && n != len(ids) {
						return fmt.Errorf("expired %d rows, want %d", n, len(ids))
					}
					return err
				case "signin_off":
					r.ts.machine.SignInOff = true
					(&requests.Sweeper{Machine: r.ts.machine, Enrollments: r.deps.Enroll, MachineLogins: r.deps.MachineLogin, OAuth: oauthstore.New(r.ts.Store.Pool)}).Tick(t.Context())
					return nil
				case "already_terminal":
					_, err := r.ts.machine.ApplyPageDecision(t.Context(), *asked.RecordID, false, store.BrowserSessionRef{
						Hash: sha256.Sum256([]byte("decides " + t.Name())), Login: testApprover,
					})
					if !errors.Is(err, requests.ErrTerminal) {
						return fmt.Errorf("second denial: %v", err)
					}
					return nil
				default:
					tx, err := r.deps.Machine.Store.Pool.Begin(t.Context())
					if err != nil {
						return err
					}
					defer tx.Rollback(t.Context())
					id := uuid.NewString()
					if name == "rollback" {
						id = asked.RequestID
					}
					ended, err := store.EndPendingRequests(t.Context(), tx, store.RequestByID, id, store.RequestEnd{State: "cancelled", Actor: "broker", Detail: "cancelled in a transaction"})
					if err != nil {
						return err
					}
					if name == "rollback" {
						if len(ended) != 1 {
							return fmt.Errorf("rollback updated %d rows", len(ended))
						}
						if notes := r.capture.drain(t); len(notes) != 0 {
							return fmt.Errorf("uncommitted hints: %v", notes)
						}
						return tx.Rollback(t.Context())
					}
					if len(ended) != 0 {
						return fmt.Errorf("zero-row update ended %d requests", len(ended))
					}
					return tx.Commit(t.Context())
				}
			})
			if name == "rollback" {
				status, err := r.ts.machine.Status(t.Context(), asked.RequestID)
				if err != nil || status.State != "pending" {
					t.Fatalf("after rollback: %s, %v", status.State, err)
				}
				testNotificationWriterRollbacks(t)
			}
		})
	}
	for _, name := range []string{"broker_moved", "broker_moved_reused_grant"} {
		t.Run(name, func(t *testing.T) {
			r := newNotificationFixture(t, false)
			enrollment, key := r.ts.newSessionEnrollment(t, "moved", testApprover)
			var grant string
			if name == "broker_moved_reused_grant" {
				asked := r.ts.ask(t, key, enrollment, "DEEL_API_KEY")
				if err := r.ts.decideOnThePage(t, r.ts.machine, *asked.RecordID, true); err != nil {
					t.Fatal(err)
				}
				current, err := r.ts.machine.Get(t.Context(), asked.RequestID)
				if err != nil || current.GrantID == nil {
					t.Fatalf("grant = %+v, %v", current, err)
				}
				grant = *current.GrantID
				r.ts.Secrets.Put(policytest.Secret("SHARED_KEY", testApprover, policy.TierHuman, "shared-v1"))
				if err := r.deps.Policy.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			names := []string{"DEEL_API_KEY"}
			if grant != "" {
				names = append(names, "SHARED_KEY")
			}
			old := "https://previous-broker.example"
			r.ts.machine.Audience = old
			stale, err := r.ts.machine.Create(t.Context(), enrollment, signAgentSecretRequest(t, key, old, "before the move", names...), "")
			r.ts.machine.Audience = r.ts.URL
			if err != nil || stale.State != "pending" {
				t.Fatalf("stale = %+v, %v", stale, err)
			}
			signed := signAgentSecretRequest(t, key, r.ts.URL, "after the move", "DEEL_API_KEY")
			r.watch(t, enrolled{id: enrollment, key: key}, []string{stale.ID}, "cancelled")
			r.check(t, []string{stale.ID}, func() error {
				got, err := r.ts.machine.Create(t.Context(), enrollment, signed, "")
				if err == nil && grant != "" && (got.GrantID == nil || *got.GrantID != grant) {
					return fmt.Errorf("live grant not reused: %+v", got)
				}
				return err
			})
		})
	}
	for _, name := range []string{"judge_handover", "judge_unknown", "judge_no_hold", "judge_lapsed_hold", "judge_terminal"} {
		t.Run(name, func(t *testing.T) {
			r := newNotificationFixture(t, name != "judge_no_hold")
			enrollment, key := r.ts.newSessionEnrollment(t, "handover", testApprover)
			_, asked, _ := r.ts.createFor(t, key, enrollment, "export payroll", 600, "DEEL_API_KEY")
			if asked.RecordID == nil {
				t.Fatalf("no pending record: %+v", asked)
			}
			judged := map[string]any{"verdict": "hand-over"}
			want := []string{asked.RequestID}
			var held pgx.Tx
			if name == "judge_unknown" {
				// A real in-flight decision holds the row. The bounded landing read fails,
				// so LogJudged records uncertainty and must not touch or wake the hold.
				var err error
				held, err = r.ts.Store.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer held.Rollback(t.Context())
				if _, err := held.Exec(t.Context(), `select 1 from requests where id=$1 for update`, asked.RequestID); err != nil {
					t.Fatal(err)
				}
				judged["applied"] = requests.AppliedUnknown
				want = nil
			}
			switch name {
			case "judge_no_hold":
				want = nil
			case "judge_lapsed_hold":
				// A hold that has run out by the database's own clock is no hold Status
				// reports; LogJudged still clears the column and writes its row, but wakes nobody.
				execNotificationSQL(t, r.ts.Store, `update requests set judge_until = now() - interval '1 minute' where id=$1`, asked.RequestID)
				want = nil
			case "judge_terminal":
				if _, err := r.ts.machine.DenyJudged(t.Context(), *asked.RecordID, "notification-model", map[string]any{"verdict": "deny"}, "not this request"); err != nil {
					t.Fatal(err)
				}
				// A live judge_until left on a decided row is cleared, but ends nothing.
				execNotificationSQL(t, r.ts.Store, `update requests set judge_until = now() + interval '10 minutes' where id=$1`, asked.RequestID)
				want = nil
			}
			answerState := "continues"
			if name == "judge_handover" {
				answerState = "pending"
			} else if name == "judge_terminal" {
				answerState = "immediate:denied"
			}
			r.watch(t, enrolled{id: enrollment, key: key}, []string{asked.RequestID}, answerState)
			r.check(t, want, func() error {
				ctx := t.Context()
				var cancel context.CancelFunc
				if name == "judge_unknown" {
					ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
					defer cancel()
				}
				got, err := r.ts.machine.LogJudged(ctx, *asked.RecordID, "notification-model", judged)
				if err == nil && name == "judge_unknown" && got.Write != requests.JudgedAppliedUnknown {
					return fmt.Errorf("uncertain judge write = %+v", got)
				}
				return err
			})
			var cleared bool
			var state string
			var judgedRows int
			if err := r.ts.Store.Pool.QueryRow(t.Context(), `select judge_until is null, state,
					(select count(*) from audit where request_id=$1 and kind='request.judged' and actor='judge:notification-model' and detail ? 'verdict' and detail->>'verdict' <> 'refused')
				from requests where id=$1`, asked.RequestID).Scan(&cleared, &state, &judgedRows); err != nil {
				t.Fatal(err)
			}
			if cleared != (name != "judge_unknown") || judgedRows != 1 {
				t.Fatalf("after LogJudged: judge_until cleared %t, state %s, request.judged rows %d", cleared, state, judgedRows)
			}
			if wantState := map[bool]string{true: "denied", false: "pending"}[name == "judge_terminal"]; state != wantState {
				t.Fatalf("LogJudged left the request %s, want %s", state, wantState)
			}
		})
	}
	for _, name := range []string{"enrollment_end", "enrollment_lease", "enrollment_carry", "enrollment_conflict", "credential_revoke", "enrollment_dormant"} {
		t.Run(name, func(t *testing.T) {
			r := newNotificationFixture(t, false)
			launcherID, launcherKey := r.ts.mintLauncherCredential(t, testApprover, "notification-host")
			launcher := launcherLogin{id: launcherID, key: launcherKey}
			e := r.ts.enrolSession(t, launcher, "notify-session")
			asked := r.ts.askPending(t, e, "DEEL_API_KEY")
			state := "cancelled"
			if name == "enrollment_dormant" {
				state = "continues"
			}
			r.watch(t, e, []string{asked.RequestID}, state)
			if name != "enrollment_carry" && name != "enrollment_dormant" {
				execNotificationSQL(t, r.ts.Store, `update enrollments set session_id=null, carry_principal=null where id=$1`, e.id)
			}
			if name == "enrollment_lease" || name == "enrollment_conflict" {
				execNotificationSQL(t, r.ts.Store, `update enrollments set lease_expires_at=now()-interval '1 hour' where id=$1`, e.id)
			}
			cred, err := r.deps.Enroll.CredentialForKey(t.Context(), launcher.id, thumbprintOf(t, launcher.key))
			if err != nil {
				t.Fatal(err)
			}
			if name == "enrollment_carry" {
				if err := r.deps.Enroll.Revoke(t.Context(), cred, e.id, "launcher"); err != nil {
					t.Fatal(err)
				}
				r.deps.Enroll.Carry = 0
			}
			want := []string{asked.RequestID}
			if name == "enrollment_dormant" {
				want = nil
			}
			r.check(t, want, func() error {
				switch name {
				case "enrollment_lease":
					_, err := r.deps.Enroll.EndLapsed(t.Context())
					return err
				case "enrollment_carry":
					_, err := r.deps.Enroll.EndCarried(t.Context())
					return err
				case "enrollment_conflict":
					var runtime string
					if err := r.ts.Store.Pool.QueryRow(t.Context(), `select runtime_id from enrollments where id=$1`, e.id).Scan(&runtime); err != nil {
						return err
					}
					_, err := r.deps.Enroll.Create(t.Context(), cred, enroll.Enrollment{Kind: "session", RuntimeID: runtime, Thumbprint: thumbprintOf(t, newSigningKey(t))})
					return err
				case "credential_revoke":
					return r.deps.Enroll.RevokeOwnCredential(t.Context(), launcher.id, testApprover, record.HumanActor(testApprover))
				default:
					return r.deps.Enroll.Revoke(t.Context(), cred, e.id, "launcher")
				}
			})
			if name == "enrollment_dormant" {
				status, err := r.ts.machine.Status(t.Context(), asked.RequestID)
				if err != nil || status.State != "pending" {
					t.Fatalf("dormant carry: %s, %v", status.State, err)
				}
			}
		})
	}
	for _, name := range []string{"adoption_changed_owner", "adoption_same_owner", "handover_same_owner", "adoption_terminal"} {
		t.Run(name, func(t *testing.T) {
			r := newNotificationFixture(t, false)
			launcher := r.ts.serviceLogin(t)
			claim := ""
			if name == "adoption_same_owner" || name == "handover_same_owner" {
				claim = "notification-claim"
			}
			old := r.ts.enrolPod(t, launcher, claim, "old-session")
			asked := r.ts.askPending(t, old, "DEEL_API_KEY")
			if name == "adoption_terminal" {
				if err := r.ts.decideOnThePage(t, r.ts.machine, *asked.RecordID, true); err != nil {
					t.Fatal(err)
				}
			}
			before, err := r.ts.machine.Status(t.Context(), asked.RequestID)
			if err != nil {
				t.Fatal(err)
			}
			state := "continues"
			if name == "adoption_changed_owner" {
				state = "NOT_YOURS"
			} else if name == "adoption_terminal" {
				state = "immediate:granted"
			}
			r.watch(t, old, []string{asked.RequestID}, state)
			cred, err := r.deps.Enroll.CredentialForKey(t.Context(), launcher.id, thumbprintOf(t, launcher.key))
			if err != nil {
				t.Fatal(err)
			}
			if name != "handover_same_owner" {
				if err := r.deps.Enroll.Revoke(t.Context(), cred, old.id, "launcher"); err != nil {
					t.Fatal(err)
				}
			}
			var successor enrolled
			if name == "handover_same_owner" {
				successor = r.ts.enrolPod(t, launcher, claim, "next-session")
			}
			want := []string(nil)
			if name == "adoption_changed_owner" {
				want = []string{asked.RequestID}
			}
			r.check(t, want, func() error {
				if name == "handover_same_owner" {
					return r.deps.Enroll.Revoke(t.Context(), cred, old.id, "launcher")
				}
				session := "old-session"
				if claim != "" {
					session = "next-session"
				}
				status, body, next := r.ts.postPodEnrolment(t, launcher, podEnrolment{account: workerAccount, podUID: uuid.NewString(), claim: claim, session: session})
				successor = next
				if status != http.StatusCreated {
					return fmt.Errorf("adopt = %d %s", status, body)
				}
				return nil
			})
			after, err := r.ts.machine.Status(t.Context(), asked.RequestID)
			if err != nil {
				t.Fatal(err)
			}
			if (before.Owner != after.Owner) != (name == "adoption_changed_owner" || name == "adoption_terminal") {
				t.Fatalf("owners before/after = %q/%q", before.Owner, after.Owner)
			}
			var holder string
			if err := r.ts.Store.Pool.QueryRow(t.Context(), `select enrollment_id::text from requests where id=$1`, asked.RequestID).Scan(&holder); err != nil || holder != successor.id {
				t.Fatalf("moved request holder = %s, %v; want %s", holder, err, successor.id)
			}
		})
	}
	t.Run("resolved_person_pod_owner", func(t *testing.T) {
		for _, mapping := range []string{"mapped", "unmapped", "remapped"} {
			t.Run(mapping, func(t *testing.T) {
				r := newNotificationFixture(t, false)
				id, key := r.ts.mintLauncherCredential(t, testApprover, "owner-host")
				launcher := launcherLogin{id: id, key: key}
				old := r.ts.enrolSession(t, launcher, "owner-session")
				asked := r.ts.askPending(t, old, "DEEL_API_KEY")
				cred, err := r.deps.Enroll.CredentialForKey(t.Context(), id, thumbprintOf(t, key))
				if err != nil {
					t.Fatal(err)
				}
				state := "continues"
				if mapping != "mapped" {
					state = "NOT_YOURS"
				}
				r.watch(t, old, []string{asked.RequestID}, state)
				if err := r.deps.Enroll.Revoke(t.Context(), cred, old.id, "launcher"); err != nil {
					t.Fatal(err)
				}
				// The carried predecessor has a person's pod shape. Its successor is
				// a session of that same person; only the pod's current mapping varies.
				execNotificationSQL(t, r.ts.Store, `update enrollments set kind='pod', subject=$2 where id=$1`, old.id, workerAccount)
				mappings := map[string]string{}
				switch mapping {
				case "mapped":
					mappings[workerAccount] = strings.ToUpper(testApprover)
				case "remapped":
					mappings[workerAccount] = "another@example.com"
				}
				r.deps.Enroll.PodOperators, r.ts.machine.PodOperators = mappings, mappings
				r.reader.PodOperators = mappings
				before, err := r.ts.machine.Status(t.Context(), asked.RequestID)
				if err != nil {
					t.Fatal(err)
				}
				var want []string
				if mapping != "mapped" {
					want = []string{asked.RequestID}
				}
				r.check(t, want, func() error {
					r.ts.enrolSession(t, launcher, "owner-session")
					return nil
				})
				after, err := r.ts.machine.Status(t.Context(), asked.RequestID)
				if err != nil || (before.Owner != after.Owner) != (mapping != "mapped") {
					t.Fatalf("resolved owners %q -> %q (%v), mapping %s", before.Owner, after.Owner, err, mapping)
				}
			})
		}
	})
}

func testNotificationWriterRollbacks(t *testing.T) {
	t.Helper()
	for _, writer := range []string{"decision", "judge_handover", "adoption", "enrollment_end"} {
		t.Run(writer, func(t *testing.T) {
			r := newNotificationFixture(t, writer == "judge_handover")
			enrollment, key := r.ts.newSessionEnrollment(t, "rollback-writer", testApprover)
			_, asked, _ := r.ts.createFor(t, key, enrollment, "export payroll", 600, "DEEL_API_KEY")
			if asked.RecordID == nil {
				t.Fatalf("no pending record: %+v", asked)
			}
			observer := enrolled{id: enrollment, key: key}
			act := func() error { return r.ts.decideOnThePage(t, r.ts.machine, *asked.RecordID, true) }
			switch writer {
			case "judge_handover":
				act = func() error {
					_, err := r.ts.machine.LogJudged(t.Context(), *asked.RecordID, "notification-model", map[string]any{"verdict": "hand-over"})
					return err
				}
			case "adoption":
				launcher := r.ts.serviceLogin(t)
				old := r.ts.enrolPod(t, launcher, "", "rollback-session")
				asked = r.ts.askPending(t, old, "DEEL_API_KEY")
				observer = old
				r.watch(t, observer, []string{asked.RequestID}, "continues")
				cred, err := r.deps.Enroll.CredentialForKey(t.Context(), launcher.id, thumbprintOf(t, launcher.key))
				if err != nil {
					t.Fatal(err)
				}
				if err := r.deps.Enroll.Revoke(t.Context(), cred, old.id, "launcher"); err != nil {
					t.Fatal(err)
				}
				podUID, session := uuid.NewString(), "rollback-session"
				in := enroll.Enrollment{Kind: "pod", RuntimeID: podUID, SessionID: &session,
					Thumbprint: thumbprintOf(t, newSigningKey(t)), PodToken: r.ts.podToken(t, workerAccount, podUID)}
				act = func() error { _, err := r.deps.Enroll.Create(t.Context(), cred, in); return err }
			case "enrollment_end":
				var credential string
				if err := r.ts.Store.Pool.QueryRow(t.Context(), `select launcher_credential_id::text from enrollments where id=$1`, enrollment).Scan(&credential); err != nil {
					t.Fatal(err)
				}
				cred, err := r.deps.Enroll.CredentialForKey(t.Context(), credential, thumbprintOf(t, key))
				if err != nil {
					t.Fatal(err)
				}
				act = func() error { return r.deps.Enroll.Revoke(t.Context(), cred, enrollment, "launcher") }
			}
			before, err := r.ts.machine.Status(t.Context(), asked.RequestID)
			if err != nil {
				t.Fatal(err)
			}
			if writer != "adoption" {
				r.watch(t, observer, []string{asked.RequestID}, "continues")
			}
			execNotificationSQL(t, r.ts.Store, `create function refuse_notification_commit() returns trigger language plpgsql as $$
				begin raise exception 'refuse notification writer commit'; end $$;
				create constraint trigger refuse_notification_commit after insert on audit
				deferrable initially deferred for each row execute function refuse_notification_commit()`)
			r.check(t, nil, func() error {
				err := act()
				if err == nil || !strings.Contains(err.Error(), "refuse notification writer commit") {
					return fmt.Errorf("writer's deferred commit refusal = %v", err)
				}
				return nil
			})
			after, err := r.ts.machine.Status(t.Context(), asked.RequestID)
			if err != nil || after.Owner != before.Owner || after.State != before.State || after.JudgeDeciding != before.JudgeDeciding {
				t.Fatalf("rollback changed owner/state/judge hold: %+v -> %+v (%v)", before, after, err)
			}
		})
	}
}

func execNotificationSQL(t *testing.T, st *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := st.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestRequestNotificationsNeverEnterTheSecretRereadParser(t *testing.T) {
	// Not parallel: logtest.SetDefault captures the parser's warnings.
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	st := storetest.Open(t)
	var registry requestwake.Registry
	var dials atomic.Int32
	connections := make(chan uint32, 3)
	connected := make(chan struct{}, 3)
	hub := &pglisten.Hub{Owner: "broker", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		conn, err := st.Listener(ctx)
		if err == nil {
			dials.Add(1)
			connections <- conn.PgConn().PID()
		}
		return conn, err
	}}
	hub.Handle(requestwake.Channel, registry.Notify)
	hub.OnConnected(func() { connected <- struct{}{} })
	refreshed := make(chan string, 4)
	worker := reread.Register(hub, "self", func(_ context.Context, name string) error { refreshed <- name; return nil })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); worker.Run(ctx) }()
	t.Cleanup(func() { cancel(); testwait.Receive(t, "the shared listener and secret worker to stop", done) })
	testwait.Receive(t, "both channels to LISTEN", connected)
	pid := testwait.Receive(t, "the shared LISTEN connection", connections)
	id := uuid.NewString()
	wake, unregister := registry.Register(id)
	defer unregister()
	// JSON that would parse as a secret, as well as a UUID that would fail parsing,
	// must both stay on the request channel.
	for _, payload := range []string{id, `{"name":"NOT_A_SECRET_REREAD","sender":"peer"}`} {
		execNotificationSQL(t, st, `select pg_notify($1,$2)`, requestwake.Channel, payload)
	}
	if err := reread.Notifier(st.Pool, "peer")(t.Context(), "ACTUAL_SECRET"); err != nil {
		t.Fatal(err)
	}
	if name := testwait.Receive(t, "the real secret's reread", refreshed); name != "ACTUAL_SECRET" {
		t.Fatalf("request payload entered the secret worker: %s", name)
	}
	testwait.Receive(t, "the request id's own wake", wake)
	if strings.Contains(logs.String(), "unreadable secret-reread notification") {
		t.Fatalf("request payload entered the secret parser: %s", logs.String())
	}
	if dials.Load() != 1 {
		t.Fatalf("both channels used %d connections, want one", dials.Load())
	}
	execNotificationSQL(t, st, `select pg_terminate_backend($1)`, pid)
	testwait.Receive(t, "the Hub to LISTEN after reconnect", connected)
	if len(wake) != 0 {
		t.Fatal("reconnect woke a request waiter")
	}
}

func TestARequestRegistryWakeArrivesWhileASecretRereadIsBlocked(t *testing.T) {
	// Not parallel: this row measures the registry delivery's one-second bound.
	st := storetest.Open(t)
	var registry requestwake.Registry
	hub := &pglisten.Hub{Owner: "broker", Dial: st.Listener}
	hub.Handle(requestwake.Channel, registry.Notify)
	connected, disconnected := make(chan struct{}), make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	hub.OnDisconnected(sync.OnceFunc(func() { close(disconnected) }))
	blocked, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	worker := reread.Register(hub, "self", func(context.Context, string) error {
		close(blocked)
		<-release // Run must join a refresh that ignores cancellation.
		return nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); worker.Run(ctx) }()
	t.Cleanup(func() { cancel(); unblock(); testwait.Receive(t, "the Hub and blocked worker to exit", done) })
	testwait.Receive(t, "the shared LISTEN", connected)
	if err := reread.Notifier(st.Pool, "peer")(t.Context(), "BLOCKED_SECRET"); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the secret worker to block", blocked)
	id := uuid.NewString()
	wake, unregister := registry.Register(id)
	defer unregister()
	started := time.Now()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	execNotificationSQL(t, st, `select pg_notify($1,$2)`, requestwake.Channel, id)
	select {
	case <-wake:
	case <-deadline.C:
		t.Fatal("the shared Hub did not deliver the request registry wake within one second while secret work was blocked")
	}
	if took := time.Since(started); took >= time.Second {
		t.Fatalf("request registry wake took %s, want less than one second", took)
	}
	cancel()
	testwait.Receive(t, "the Hub to close its connection", disconnected)
	select {
	case <-done:
		t.Fatal("Run returned while its current secret refresh was still blocked")
	default:
	}
	unblock()
	testwait.Receive(t, "Run to join the secret worker", done)
}

// Count request-row reads by relation, not by one historical query's spelling.
// This pool serves the held route, never the fixture's second-broker writers.
var heldRequestRelation = regexp.MustCompile(`(?i)\b(?:from|join)\s+(?:"?[a-z_][a-z_0-9]*"?\s*\.\s*)?"?requests"?\b`)
var heldSecretRelation = regexp.MustCompile(`(?i)\bfrom\s+"?request_secrets"?\b`)

type heldRowRead struct {
	id string
	n  int
}

type heldRowReadKey struct{}

type heldRowTracer struct {
	enabled atomic.Bool
	mu      sync.Mutex
	counts  map[string]int
	secrets int
	before  func(context.Context, heldRowRead)
	after   func(context.Context, heldRowRead)
}

func newHeldRowTracer() *heldRowTracer {
	return &heldRowTracer{counts: make(map[string]int)}
}

func (tr *heldRowTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !tr.enabled.Load() {
		return ctx
	}
	if !heldRequestRelation.MatchString(data.SQL) {
		if heldSecretRelation.MatchString(data.SQL) {
			tr.mu.Lock()
			tr.secrets++
			tr.mu.Unlock()
		}
		return ctx
	}
	id := "<unkeyed>"
	if len(data.Args) != 0 {
		if arg, ok := data.Args[0].(string); ok {
			if parsed, err := uuid.Parse(arg); err == nil {
				id = parsed.String()
			}
		}
	}
	tr.mu.Lock()
	tr.counts[id]++
	read := heldRowRead{id: id, n: tr.counts[id]}
	tr.mu.Unlock()
	if tr.before != nil {
		tr.before(ctx, read)
	}
	return context.WithValue(ctx, heldRowReadKey{}, read)
}

func (tr *heldRowTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if read, ok := ctx.Value(heldRowReadKey{}).(heldRowRead); ok && tr.after != nil {
		tr.after(ctx, read)
	}
}

func (tr *heldRowTracer) count(id string) int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.counts[id]
}

func (tr *heldRowTracer) require(t *testing.T, id string, want int) {
	t.Helper()
	if n := tr.count(id); n != want {
		t.Fatalf("held HTTP request %s read its request row %d times, want %d (visibility and final reads included)", id, n, want)
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.secrets != 0 || tr.counts["<unkeyed>"] != 0 {
		t.Fatalf("status route made %d separate secret reads and %d unkeyed request reads", tr.secrets, tr.counts["<unkeyed>"])
	}
}

type notificationHeldRoute struct {
	id   string
	read heldRead
	want string
}

func (r *notificationFixture) watch(t *testing.T, caller enrolled, ids []string, want string) {
	t.Helper()
	r.capture.drain(t)
	r.reads.enabled.Store(true)
	for _, id := range ids {
		read := r.ts.startRead(t, caller.key, caller.id, "/v1/requests/"+id, "wait=10")
		if state, immediate := strings.CutPrefix(want, "immediate:"); immediate {
			got := answerAtStep(t, r.fake, read, "an already-terminal request")
			r.requireStatus(t, id, got, state)
			r.reads.require(t, id, 1)
			continue
		}
		r.held = append(r.held, notificationHeldRoute{id: id, read: read, want: want})
	}
	if len(r.held) != 0 {
		r.fake.AwaitArmed(t, "every held HTTP read's initial timer", len(r.held))
		r.requireHeldUnchanged(t)
	}
}

func (r notificationFixture) requireHeldUnchanged(t *testing.T) {
	t.Helper()
	for _, route := range r.held {
		r.reads.require(t, route.id, 1)
		select {
		case got := <-route.read.answered:
			t.Fatalf("held route %s answered before its ending commit: %d %s (%v)", route.id, got.status, got.body, got.err)
		default:
		}
	}
}

func answerBy(t *testing.T, read heldRead, by time.Time) heldAnswer {
	t.Helper()
	timer := time.NewTimer(max(0, time.Until(by)))
	defer timer.Stop()
	var got heldAnswer
	select {
	case got = <-read.answered:
	default:
		select {
		case got = <-read.answered:
		case <-timer.C:
			t.Fatal("held HTTP answer did not expose the committed transition within one second")
		}
	}
	if got.at.After(by) {
		t.Fatalf("held HTTP answer arrived %s after its one-second bound", got.at.Sub(by))
	}
	return got
}

func (r notificationFixture) finishRoutes(t *testing.T, committingAt time.Time) {
	t.Helper()
	var continuing []notificationHeldRoute
	var answers []heldAnswer
	var ending []notificationHeldRoute
	for _, route := range r.held {
		if route.want == "continues" {
			r.reads.require(t, route.id, 1)
			continuing = append(continuing, route)
			continue
		}
		answers = append(answers, answerBy(t, route.read, committingAt.Add(time.Second)))
		ending = append(ending, route)
	}
	for i, route := range ending {
		r.requireStatus(t, route.id, answers[i], route.want)
		r.reads.require(t, route.id, 2)
	}
	if len(continuing) == 0 {
		return
	}
	// The commit/receive barrier proves no hint was published. Pin the count and
	// keep the original timer; do not use a sleep as evidence of a non-ending write.
	for _, route := range continuing {
		select {
		case got := <-route.read.answered:
			t.Fatalf("non-ending writer answered held HTTP request %s: %d %s", route.id, got.status, got.body)
		default:
		}
	}
	start := r.fake.Now()
	for _, seconds := range []int{5, 10} {
		r.fake.Set(start.Add(time.Duration(seconds) * time.Second))
		if seconds == 5 {
			r.fake.AwaitArmed(t, "unchanged holds to arm their arrival deadline", len(continuing))
			for _, route := range continuing {
				r.reads.require(t, route.id, 2)
			}
		}
	}
	for _, route := range continuing {
		got := testwait.Receive(t, "the unchanged hold's deadline answer", route.read.answered)
		r.requireStatus(t, route.id, got, "pending")
		r.reads.require(t, route.id, 3)
	}
}

func (r notificationFixture) requireStatus(t *testing.T, id string, got heldAnswer, state string) {
	t.Helper()
	if state == "NOT_YOURS" {
		if got.err != nil || got.status != http.StatusForbidden || decode[wireError](t, got.body).Code != state {
			t.Fatalf("moved-owner held answer = %d %s (%v), want 403 NOT_YOURS", got.status, got.body, got.err)
		}
		return
	}
	current, err := r.ts.machine.Status(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.err != nil || got.status != http.StatusOK || current.State != state {
		t.Fatalf("held HTTP answer = %d %s (%v), stored state %s, want %s", got.status, got.body, got.err, current.State, state)
	}
	req := current.Request
	want := map[string]any{"state": state, "grant_id": req.GrantID, "record_id": req.RecordID, "approver": req.Approver,
		"lifetime_seconds": req.LifetimeSeconds, "decided_at": req.DecidedAt, "decision": nil, "detail": req.Detail}
	if req.DecidedBy != nil && req.DecidedAt != nil {
		want["decision"] = map[string]any{"by": *req.DecidedBy, "at": *req.DecidedAt}
	}
	if req.JudgeDeciding {
		want["judge_deciding"] = true
	} else if state == "pending" && req.RecordID != nil {
		want["approve_url"] = r.ts.URL + "/approve/" + *req.RecordID
	}
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if expected, actual := decode[map[string]any](t, encoded), decode[map[string]any](t, got.body); !reflect.DeepEqual(expected, actual) {
		t.Fatalf("held HTTP response fields = %s, want coherent stored status %s", got.body, encoded)
	}
}

func (c *notificationCapture) reconnect(t *testing.T) {
	t.Helper()
	pid := testwait.Receive(t, "the LISTEN backend to disconnect", c.pids)
	execNotificationSQL(t, c.st, `select pg_terminate_backend($1)`, pid)
	testwait.Receive(t, "the same Hub to LISTEN again", c.connected)
	c.drain(t)
}

func TestAHeldReadWakesOnTheDecisionNotification(t *testing.T) {
	// Not parallel: r.check enforces answerBy's one-second commit-to-HTTP bound.
	for _, spelling := range []string{"canonical", "uppercase", "compact", "urn"} {
		t.Run(spelling, func(t *testing.T) {
			r := newNotificationFixture(t, false)
			enrollment, key, asked := r.ts.pendingRequest(t)
			id := asked.RequestID
			switch spelling {
			case "uppercase":
				id = strings.ToUpper(id)
			case "compact":
				id = strings.ReplaceAll(id, "-", "")
			case "urn":
				id = "urn:uuid:" + id
			}
			r.reads.enabled.Store(true)
			read := r.ts.startRead(t, key, enrollment, "/v1/requests/"+id, "wait=10")
			step := heldStep(t, r.fake, read)
			if want := r.fake.Now().Add(5 * time.Second); !step.Equal(want) {
				t.Fatalf("fallback timer = %s, want %s", step, want)
			}
			r.held = []notificationHeldRoute{{id: asked.RequestID, read: read, want: "granted"}}
			r.check(t, []string{asked.RequestID}, func() error {
				return r.ts.decideOnThePage(t, r.ts.machine, *asked.RecordID, true)
			})
		})
	}
}

func TestAHeldReadWhoseNotificationIsLostGetsItsDecisionWithinFiveSeconds(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"lost", "reconnected"} {
		t.Run(event, func(t *testing.T) {
			r := newNotificationFixture(t, false)
			enrollment, key, asked := r.ts.pendingRequest(t)
			r.watch(t, enrolled{id: enrollment, key: key}, []string{asked.RequestID}, "denied")
			start := r.fake.Now()
			r.fake.Advance(time.Nanosecond)
			r.capture.drop.Store(true)
			if err := r.ts.decideOnThePage(t, r.ts.machine, *asked.RecordID, false); err != nil {
				t.Fatal(err)
			}
			if notes := r.capture.drain(t); !slices.Equal(notes, []string{asked.RequestID}) {
				t.Fatalf("actual committed hint = %v", notes)
			}
			if event == "reconnected" {
				r.capture.reconnect(t)
			}
			r.requireHeldUnchanged(t)
			step := heldStep(t, r.fake, r.held[0].read)
			if !step.Equal(start.Add(5 * time.Second)) {
				t.Fatalf("notification loss timer = %s, want arrival+5s", step)
			}
			r.fake.Set(step)
			got := answerAtStep(t, r.fake, r.held[0].read, "the five-second lost-hint fallback")
			r.requireStatus(t, asked.RequestID, got, "denied")
			r.reads.require(t, asked.RequestID, 2)
			if lag := r.fake.Now().Sub(start.Add(time.Nanosecond)); lag > 5*time.Second {
				t.Fatalf("lost-hint decision lag = %s", lag)
			}
		})
	}
	t.Run("nil_registry", func(t *testing.T) {
		fake := clocktest.New(time.Now())
		tr := newHeldRowTracer()
		ts := newTestServerOf(t, "", fake, func(d *api.Deps) {
			reader, err := store.Open(t.Context(), d.Machine.Store.Pool.Config().ConnString(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = tr })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(reader.Close)
			d.Machine.Store = reader
		})
		enrollment, key, asked := ts.pendingRequest(t)
		writer := ts.otherBroker(t)
		tr.enabled.Store(true)
		read := ts.startRead(t, key, enrollment, "/v1/requests/"+asked.RequestID, "wait=10")
		step := heldStep(t, fake, read)
		if !step.Equal(fake.Now().Add(5 * time.Second)) {
			t.Fatal("nil registry did not keep the five-second fallback")
		}
		if err := ts.decideOnThePage(t, writer, *asked.RecordID, false); err != nil {
			t.Fatal(err)
		}
		fake.Set(step)
		got := answerAtStep(t, fake, read, "a nil registry's fallback answer")
		if got.status != http.StatusOK || decode[wireRequestStatus](t, got.body).State != "denied" {
			t.Fatalf("nil-registry answer = %d %s", got.status, got.body)
		}
		tr.require(t, asked.RequestID, 2)
	})
}

func TestAHeldReadSendsAtMostOneReadEveryFiveSeconds(t *testing.T) {
	// Not parallel: later_genuine_ending measures answerBy's one-second commit-to-HTTP bound.
	for _, event := range []string{"idle", "unrelated_ids", "reconnect", "short_wait"} {
		t.Run(event, func(t *testing.T) {
			r := newNotificationFixture(t, false)
			enrollment, key, asked := r.ts.pendingRequest(t)
			wait := record.MaxRequestWaitSeconds
			if event == "short_wait" {
				wait = 1
			}
			start := r.fake.Now()
			r.reads.enabled.Store(true)
			read := r.ts.startRead(t, key, enrollment, "/v1/requests/"+asked.RequestID, fmt.Sprintf("wait=%d", wait))
			heldStep(t, r.fake, read)
			switch event {
			case "unrelated_ids":
				execNotificationSQL(t, r.ts.Store, `select pg_notify($1,$2)`, requestwake.Channel, uuid.NewString())
				r.capture.drain(t)
			case "reconnect":
				r.capture.reconnect(t)
			}
			n := 1
			for elapsed := 0; elapsed < wait; {
				r.reads.require(t, asked.RequestID, n)
				next := min(elapsed+5, wait)
				step := heldStep(t, r.fake, read)
				if want := start.Add(time.Duration(next) * time.Second); !step.Equal(want) {
					t.Fatalf("periodic timer after %ds = %s, want %s", elapsed, step, want)
				}
				r.fake.Set(step)
				elapsed, n = next, n+1
				if elapsed < wait {
					heldStep(t, r.fake, read)
				}
			}
			got := answerAtStep(t, r.fake, read, "the exact held deadline")
			r.requireStatus(t, asked.RequestID, got, "pending")
			r.reads.require(t, asked.RequestID, n)
			if n > wait/5+2 {
				t.Fatalf("%ds hold used %d request-row statements, budget %d", wait, n, wait/5+2)
			}
			t.Logf("wait=%ds: %d actual request-row statements; budget=%d; no standalone secret read", wait, n, wait/5+2)
		})
	}
	for _, snapshot := range []string{"before_initial_snapshot", "after_initial_snapshot"} {
		for _, finish := range []string{"deadline", "later_genuine_ending"} {
			t.Run("duplicate_pending_queued/"+snapshot+"/"+finish, func(t *testing.T) {
				r := newNotificationFixture(t, false)
				enrollment, key, asked := r.ts.pendingRequest(t)
				blocked, release := make(chan struct{}), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				t.Cleanup(unblock)
				pause := func(ctx context.Context, row heldRowRead) {
					if row.n == 1 {
						close(blocked)
						select {
						case <-release:
						case <-ctx.Done():
						}
					}
				}
				if snapshot == "before_initial_snapshot" {
					r.reads.before = pause
				} else {
					r.reads.after = pause
				}
				r.reads.enabled.Store(true)
				read := r.ts.startRead(t, key, enrollment, "/v1/requests/"+asked.RequestID, "wait=20")
				testwait.Receive(t, "the initial snapshot to pause after subscription", blocked)
				// Distinct commits avoid PostgreSQL's own NOTIFY deduplication.
				// The receive barrier queues the entire burst before this route
				// can consume a wake; it is not a fresh stream between rereads.
				for range 20 {
					execNotificationSQL(t, r.ts.Store, `select pg_notify($1,$2)`, requestwake.Channel, asked.RequestID)
				}
				notes := r.capture.drain(t)
				if len(notes) != 20 || slices.ContainsFunc(notes, func(id string) bool { return id != asked.RequestID }) {
					t.Fatalf("queued pending burst = %v, want twenty deliveries of the same id", notes)
				}
				unblock()
				testwait.Until(t, "one pending reread to consume the queued burst and arm its timer", func() (int, bool) {
					n := r.reads.count(asked.RequestID)
					return n, n >= 2 && r.fake.Arms() >= 2 && len(r.fake.Armed()) == 1
				})
				r.reads.require(t, asked.RequestID, 2)
				var state string
				if err := r.ts.Store.Pool.QueryRow(t.Context(), `select state from requests where id=$1`, asked.RequestID).Scan(&state); err != nil || state != "pending" {
					t.Fatalf("queued hints changed the pending request to %s (%v)", state, err)
				}
				if finish == "deadline" {
					steps, got := heldToTheEnd(t, r.fake, read)
					if len(steps) != 4 {
						t.Fatalf("pending burst left fallback steps %v, want four five-second steps", steps)
					}
					r.requireStatus(t, asked.RequestID, got, "pending")
					r.reads.require(t, asked.RequestID, 6)
					t.Log("twenty queued pending hints: 2 initial/burst reads, 4 periodic/deadline reads; total=6, wait=20s, budget=6")
					return
				}
				heldStep(t, r.fake, read)
				r.fake.Advance(time.Second)
				committingAt := time.Now()
				if err := r.ts.machine.Cancel(t.Context(), asked.RequestID, enrollment); err != nil {
					t.Fatal(err)
				}
				r.capture.drain(t)
				got := answerBy(t, read, committingAt.Add(time.Second))
				r.requireStatus(t, asked.RequestID, got, "cancelled")
				r.reads.require(t, asked.RequestID, 3)
				t.Log("twenty queued pending hints followed by a genuine ending: total=3 request-row reads, wait=20s, budget=6; HTTP answer within one second")
			})
		}
	}
	t.Run("duplicate_terminal_hints", func(t *testing.T) {
		r := newNotificationFixture(t, false)
		enrollment, key, asked := r.ts.pendingRequest(t)
		blocked, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		t.Cleanup(unblock)
		r.reads.before = func(ctx context.Context, row heldRowRead) {
			if row.n == 2 {
				close(blocked)
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
		}
		r.watch(t, enrolled{id: enrollment, key: key}, []string{asked.RequestID}, "cancelled")
		if err := r.ts.machine.Cancel(t.Context(), asked.RequestID, enrollment); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the actual ending hint's authoritative reread", blocked)
		// Separate commits avoid PostgreSQL's own same-transaction NOTIFY deduplication.
		for range 20 {
			execNotificationSQL(t, r.ts.Store, `select pg_notify($1,$2)`, requestwake.Channel, asked.RequestID)
		}
		r.capture.drain(t)
		unblock()
		got := testwait.Receive(t, "the coalesced terminal answer", r.held[0].read.answered)
		r.requireStatus(t, asked.RequestID, got, "cancelled")
		r.reads.require(t, asked.RequestID, 2)
	})
}

func TestJudgeHoldLapseAndDeadlineKeepTheirTimers(t *testing.T) {
	// Not parallel: before_initial_snapshot and after_initial_snapshot measure answerBy's one-second commit-to-HTTP bound.
	for _, boundary := range []string{"judge_lapse_just_after_fallback", "held_deadline", "already_lapsed"} {
		t.Run(boundary, func(t *testing.T) {
			r := newNotificationFixture(t, false)
			enrollment, key, asked := r.ts.pendingRequest(t)
			start := r.fake.Now()
			judgeUntil := start.Add(5*time.Second + time.Millisecond).Truncate(time.Microsecond)
			wait := 10
			switch boundary {
			case "held_deadline":
				wait = 1
			case "already_lapsed":
				judgeUntil = start.Add(-time.Second)
			}
			execNotificationSQL(t, r.ts.Store, `update requests set judge_until=$2 where id=$1`, asked.RequestID, judgeUntil)
			r.reads.enabled.Store(true)
			read := r.ts.startRead(t, key, enrollment, "/v1/requests/"+asked.RequestID, fmt.Sprintf("wait=%d", wait))
			var wantSteps []time.Time
			if boundary == "judge_lapse_just_after_fallback" {
				wantSteps = []time.Time{start.Add(5 * time.Second), judgeUntil}
			} else if boundary == "held_deadline" {
				wantSteps = []time.Time{start.Add(time.Second)}
			} else {
				wantSteps = []time.Time{start.Add(5 * time.Second), start.Add(10 * time.Second)}
			}
			for _, want := range wantSteps {
				if step := heldStep(t, r.fake, read); !step.Equal(want) {
					t.Fatalf("%s armed %s, want exact boundary %s", boundary, step, want)
				}
				if boundary == "judge_lapse_just_after_fallback" && want.Equal(judgeUntil) {
					// Move the database hold past its own clock without a hint,
					// after the route armed the original exact lapse boundary.
					execNotificationSQL(t, r.ts.Store, `update requests set judge_until=now()-interval '1 second' where id=$1`, asked.RequestID)
				}
				r.fake.Set(want)
			}
			got := answerAtStep(t, r.fake, read, boundary)
			r.requireStatus(t, asked.RequestID, got, "pending")
			public := decode[wireRequestStatus](t, got.body)
			if boundary == "judge_lapse_just_after_fallback" && (public.JudgeDeciding != nil || public.ApproveURL == nil) {
				t.Fatalf("database-lapsed hold answered %s, want its person's approval URL and no judge_deciding", got.body)
			}
			r.reads.require(t, asked.RequestID, len(wantSteps)+1)
			if n := r.reads.count(asked.RequestID); n > wait/5+2 {
				t.Fatalf("boundary hold read %d rows, budget %d", n, wait/5+2)
			}
		})
	}
	t.Run("judge_lapse_during_status_read", func(t *testing.T) {
		r := newNotificationFixture(t, false)
		enrollment, key, asked := r.ts.pendingRequest(t)
		var judgeUntil time.Time
		if err := r.ts.Store.Pool.QueryRow(t.Context(), `update requests set judge_until=now()+interval '1 hour' where id=$1 returning judge_until`, asked.RequestID).Scan(&judgeUntil); err != nil {
			t.Fatal(err)
		}
		start := judgeUntil.Add(-5*time.Second - time.Millisecond)
		r.fake.Set(start)
		blocked, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		t.Cleanup(unblock)
		r.reads.after = func(ctx context.Context, row heldRowRead) {
			if row.n == 2 {
				close(blocked)
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
		}
		r.reads.enabled.Store(true)
		read := r.ts.startRead(t, key, enrollment, "/v1/requests/"+asked.RequestID, "wait=10")
		if step := heldStep(t, r.fake, read); !step.Equal(start.Add(5 * time.Second)) {
			t.Fatalf("first fallback = %s, want arrival+5s", step)
		}
		r.fake.Set(start.Add(5 * time.Second))
		testwait.Receive(t, "the second database-active judge snapshot", blocked)
		execNotificationSQL(t, r.ts.Store, `update requests set judge_until=now()-interval '1 second' where id=$1`, asked.RequestID)
		if notes := r.capture.drain(t); len(notes) != 0 {
			t.Fatalf("the clock-lapse control sent hints: %v", notes)
		}
		r.fake.Set(judgeUntil.Add(time.Millisecond))
		unblock()
		got := answerAtStep(t, r.fake, read, "a judge boundary crossed while its status snapshot was paused")
		if got.err != nil || got.status != http.StatusOK {
			t.Fatalf("crossed judge boundary answer = %d %s (%v)", got.status, got.body, got.err)
		}
		public := decode[wireRequestStatus](t, got.body)
		if public.State != "pending" || public.JudgeDeciding != nil || public.ApproveURL == nil || *public.ApproveURL == "" {
			t.Fatalf("crossed judge boundary did not promptly expose its person's approval URL: %s", got.body)
		}
		r.reads.require(t, asked.RequestID, 3)
		r.requireStatus(t, asked.RequestID, got, "pending")
	})
	t.Run("api_clock_does_not_lapse_database_hold", func(t *testing.T) {
		r := newNotificationFixture(t, false)
		enrollment, key, asked := r.ts.pendingRequest(t)
		var judgeUntil time.Time
		if err := r.ts.Store.Pool.QueryRow(t.Context(), `update requests set judge_until=now()+interval '1 hour' where id=$1 returning judge_until`, asked.RequestID).Scan(&judgeUntil); err != nil {
			t.Fatal(err)
		}
		start := judgeUntil.Add(-5*time.Second - time.Millisecond)
		r.fake.Set(start)
		r.reads.enabled.Store(true)
		read := r.ts.startRead(t, key, enrollment, "/v1/requests/"+asked.RequestID, "wait=10")
		for _, want := range []time.Time{start.Add(5 * time.Second), judgeUntil} {
			if step := heldStep(t, r.fake, read); !step.Equal(want) {
				t.Fatalf("API-clock control armed %s, want %s", step, want)
			}
			r.fake.Set(want)
		}
		deadline := start.Add(10 * time.Second)
		if step := heldStep(t, r.fake, read); !step.Equal(deadline) {
			t.Fatalf("an API-only lapse armed %s, want held deadline %s without a past-boundary loop", step, deadline)
		}
		var databaseHeld bool
		if err := r.ts.Store.Pool.QueryRow(t.Context(), `select state='pending' and judge_until>clock_timestamp() from requests where id=$1`, asked.RequestID).Scan(&databaseHeld); err != nil || !databaseHeld {
			t.Fatalf("control's database hold = %t (%v), want still active", databaseHeld, err)
		}
		r.fake.Set(deadline)
		got := answerAtStep(t, r.fake, read, "the held deadline with a database-active judge")
		if got.err != nil || got.status != http.StatusOK {
			t.Fatalf("API-only lapse answer = %d %s (%v)", got.status, got.body, got.err)
		}
		public := decode[wireRequestStatus](t, got.body)
		if public.State != "pending" || public.JudgeDeciding == nil || !*public.JudgeDeciding || public.ApproveURL != nil {
			t.Fatalf("API-clock advance changed database-authoritative judge status: %s", got.body)
		}
		r.reads.require(t, asked.RequestID, 4)
	})
	for _, when := range []string{"before_initial_snapshot", "after_initial_snapshot"} {
		t.Run(when, func(t *testing.T) {
			r := newNotificationFixture(t, false)
			enrollment, key, asked := r.ts.pendingRequest(t)
			blocked, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			t.Cleanup(unblock)
			pause := func(ctx context.Context, row heldRowRead) {
				if row.n == 1 {
					close(blocked)
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
			}
			if when == "before_initial_snapshot" {
				r.reads.before = pause
			} else {
				r.reads.after = pause
			}
			r.reads.enabled.Store(true)
			read := r.ts.startRead(t, key, enrollment, "/v1/requests/"+asked.RequestID, "wait=10")
			testwait.Receive(t, "subscription and the initial request-row read", blocked)
			committingAt := time.Now()
			if err := r.ts.decideOnThePage(t, r.ts.machine, *asked.RecordID, false); err != nil {
				t.Fatal(err)
			}
			r.capture.drain(t)
			unblock()
			got := answerBy(t, read, committingAt.Add(time.Second))
			r.requireStatus(t, asked.RequestID, got, "denied")
			want := 1
			if when == "after_initial_snapshot" {
				want = 2
			}
			r.reads.require(t, asked.RequestID, want)
		})
	}
	testHeldReadAuthorization(t)
}

func testHeldReadAuthorization(t *testing.T) {
	t.Helper()
	for _, change := range []string{"hidden_before_owner", "project_access_unavailable", "caller_owner_changes"} {
		t.Run(change, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			var registry requestwake.Registry
			tr := newHeldRowTracer()
			ts, access := hiddenServerOn(t, heldReadsOnFake{fake}, func(d *api.Deps) {
				reader, err := store.Open(t.Context(), d.Machine.Store.Pool.Config().ConnString(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = tr })
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(reader.Close)
				d.Machine.Store, d.RequestWakes = reader, &registry
			})
			access.Serve(privAndPubDispatch(t))
			holder := ts.sessionAs(t, "held-holder", testApprover, "PRIV")
			caller := ts.sessionAs(t, "held-observer", testApprover, "PRIV")
			asked := ts.askWith(t, holder, privReason, "SHARED_KEY", "pending")
			capture := captureRequestNotifications(t, ts.Store, &registry)
			writer := ts.otherBroker(t)
			tr.enabled.Store(true)
			read := ts.startRead(t, caller.key, caller.id, "/v1/requests/"+asked.RequestID, "wait=10")
			heldStep(t, fake, read)
			wantStatus, wantCode := http.StatusForbidden, "NOT_YOURS"
			switch change {
			case "hidden_before_owner":
				execNotificationSQL(t, ts.Store, `update enrollments set projects='{}', owner='another-owner' where id=$1`, caller.id)
				wantStatus, wantCode = http.StatusNotFound, "NOT_FOUND"
			case "project_access_unavailable":
				access.Serve(downDispatch(t))
				wantStatus, wantCode = http.StatusServiceUnavailable, "PROJECT_ACCESS_UNAVAILABLE"
			case "caller_owner_changes":
				execNotificationSQL(t, ts.Store, `update enrollments set owner='another-owner' where id=$1`, caller.id)
			}
			committingAt := time.Now()
			if err := writer.Cancel(t.Context(), asked.RequestID, holder.id); err != nil {
				t.Fatal(err)
			}
			capture.drain(t)
			got := answerBy(t, read, committingAt.Add(time.Second))
			if got.err != nil || got.status != wantStatus || decode[wireError](t, got.body).Code != wantCode {
				t.Fatalf("authorization on the hinted snapshot = %d %s (%v), want %d %s", got.status, got.body, got.err, wantStatus, wantCode)
			}
			tr.require(t, asked.RequestID, 2)
			if change == "hidden_before_owner" {
				missing := ts.startRead(t, caller.key, caller.id, "/v1/requests/"+uuid.NewString(), "wait=10")
				absent := answerAtStep(t, fake, missing, "a nonexistent id")
				if absent.status != got.status || decode[wireError](t, absent.body).Code != wantCode ||
					decode[wireError](t, absent.body).Error != decode[wireError](t, got.body).Error {
					t.Fatalf("hidden and nonexistent request answers differ: %s / %s", got.body, absent.body)
				}
			}
		})
	}
}

type heldSecretStore struct {
	secretstore.Store
	blocked chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *heldSecretStore) Describe(ctx context.Context, id string, options secretstore.ReadOptions) (secretstore.Listing, error) {
	s.once.Do(func() { close(s.blocked) })
	select {
	case <-s.release:
	case <-ctx.Done():
		return secretstore.Listing{}, ctx.Err()
	}
	return s.Store.Describe(ctx, id, options)
}

func TestAHeldReadWakesWhileASecretRereadIsBlocked(t *testing.T) {
	// Not parallel: r.check enforces answerBy's one-second HTTP bound while secret-store I/O is held.
	var current *policy.Current
	r := newNotificationFixture(t, false, func(ctx context.Context, name string) error {
		_, err := current.RefreshOne(ctx, name)
		return err
	})
	blocked := &heldSecretStore{Store: r.ts.Secrets, blocked: make(chan struct{}), release: make(chan struct{})}
	unblock := sync.OnceFunc(func() { close(blocked.release) })
	t.Cleanup(unblock)
	current = policytest.Current(t, blocked)
	r.reader.Policy, r.ts.machine.Policy = current, current
	enrollment, key, asked := r.ts.pendingRequest(t)
	r.watch(t, enrolled{id: enrollment, key: key}, []string{asked.RequestID}, "denied")
	if err := reread.Notifier(r.ts.Store.Pool, "peer")(t.Context(), "WORKER_TOKEN"); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the real RefreshOne to block in Store.Describe", blocked.blocked)
	r.check(t, []string{asked.RequestID}, func() error {
		return r.ts.decideOnThePage(t, r.ts.machine, *asked.RecordID, false)
	})
	if r.capture.dials.Load() != 1 {
		t.Fatalf("request and blocked secret channels used %d LISTEN connections, want one", r.capture.dials.Load())
	}
	unblock()
}
