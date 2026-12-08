package api_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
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
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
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
	st       *store.Store
	registry *requestwake.Registry
	notes    chan string
}

func captureRequestNotifications(t *testing.T, st *store.Store, registry *requestwake.Registry) *notificationCapture {
	t.Helper()
	capture := &notificationCapture{st: st, registry: registry, notes: make(chan string, 2002)}
	hub := &pglisten.Hub{Owner: "broker", Dial: st.Listener}
	hub.Handle(requestwake.Channel, func(id string) {
		registry.Notify(id)
		capture.notes <- id
	})
	hub.Handle(notificationBarrierChannel, func(marker string) { capture.notes <- marker })
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); hub.Run(ctx) }()
	t.Cleanup(func() { cancel(); testwait.Receive(t, "the notification Hub to close", done) })
	testwait.Receive(t, "the request LISTEN to succeed", connected)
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
}

func newNotificationFixture(t *testing.T, judged bool) notificationFixture {
	t.Helper()
	tr := &notificationCommitTracer{txs: make(map[uint32]*notificationTransaction), commit: make(chan []string, 1), release: make(chan struct{})}
	tr.unblock = sync.OnceFunc(func() { close(tr.release) })
	r := notificationFixture{tracer: tr}
	registry := &requestwake.Registry{}
	r.ts = newTestServerWith(t, func(d *api.Deps) {
		if judged {
			withJudge(t)(d)
		}
		traced, err := store.Open(t.Context(), d.Machine.Store.Pool.Config().ConnString(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = tr })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(traced.Close)
		d.Machine.Store, d.Enroll.Store = traced, traced
		d.RequestWakes = registry
		d.Machine.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
		r.deps = *d
	})
	t.Cleanup(tr.unblock)
	r.capture = captureRequestNotifications(t, r.ts.Store, registry)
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
}

// These subcases prove writers and infrastructure, not the held HTTP route or its read budget.
func TestEveryHeldReadEndingWriterNotifies(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"approve", "deny", "judge_approve", "judge_deny"} {
		t.Run(name, func(t *testing.T) {
			judged := strings.HasPrefix(name, "judge_")
			r := newNotificationFixture(t, judged)
			enrollment, key := r.ts.newSessionEnrollment(t, "decision", testApprover)
			_, asked, _ := r.ts.createFor(t, key, enrollment, "export payroll", 600, "DEEL_API_KEY")
			if asked.RecordID == nil || asked.State != "pending" {
				t.Fatalf("create = %+v, want pending", asked)
			}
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
			enrollment, _, asked := r.ts.pendingRequest(t)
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
				_, state, _, err := r.ts.machine.OwnerAndState(t.Context(), asked.RequestID)
				if err != nil || state != "pending" {
					t.Fatalf("after rollback: %s, %v", state, err)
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
				// A hold that has run out by the database's own clock is no hold OwnerAndState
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
				_, state, _, err := r.ts.machine.OwnerAndState(t.Context(), asked.RequestID)
				if err != nil || state != "pending" {
					t.Fatalf("dormant carry: %s, %v", state, err)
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
			before, _, _, err := r.ts.machine.OwnerAndState(t.Context(), asked.RequestID)
			if err != nil {
				t.Fatal(err)
			}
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
			after, _, _, err := r.ts.machine.OwnerAndState(t.Context(), asked.RequestID)
			if err != nil {
				t.Fatal(err)
			}
			if (before != after) != (name == "adoption_changed_owner" || name == "adoption_terminal") {
				t.Fatalf("owners before/after = %q/%q", before, after)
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
				before, _, _, err := r.ts.machine.OwnerAndState(t.Context(), asked.RequestID)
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
				after, _, _, err := r.ts.machine.OwnerAndState(t.Context(), asked.RequestID)
				if err != nil || (before != after) != (mapping != "mapped") {
					t.Fatalf("resolved owners %q -> %q (%v), mapping %s", before, after, err, mapping)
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
			owner, state, judging, err := r.ts.machine.OwnerAndState(t.Context(), asked.RequestID)
			if err != nil {
				t.Fatal(err)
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
			afterOwner, afterState, afterJudging, err := r.ts.machine.OwnerAndState(t.Context(), asked.RequestID)
			if err != nil || afterOwner != owner || afterState != state || afterJudging != judging {
				t.Fatalf("rollback changed owner/state/judge hold: %q/%s/%t -> %q/%s/%t (%v)",
					owner, state, judging, afterOwner, afterState, afterJudging, err)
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
