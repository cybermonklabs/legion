package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const secondJudgeKey = "SECOND_JUDGED_KEY"

func newScopedFixture(t *testing.T) (*Machine, string, *ecdsa.PrivateKey) {
	t.Helper()
	m, enr, key := newJudgeFixture(t)
	retag(t, m, policytest.Judged(policytest.Secret(secondJudgeKey, otherPerson, policy.TierJudge, "second-v1"), 900, "grant ordinary work"))
	return m, enr, key
}

func scopedPending(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey, names ...string) Request {
	t.Helper()
	r, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "perform the requested work", 600, names...), "")
	if err != nil || r.State != "pending" || r.RecordID == nil {
		t.Fatalf("Create = %+v, %v", r, err)
	}
	s, err := m.ReadKeyRequest(t.Context(), *r.RecordID)
	if err != nil || len(s.Keys) != len(names) {
		t.Fatalf("ReadKeyRequest = %+v, %v", s, err)
	}
	return r
}

func keyClaim(t *testing.T, m *Machine, r Request, name string) JudgeKeyClaim {
	t.Helper()
	c, err := tryKeyClaim(t, m, r, name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func tryKeyClaim(t *testing.T, m *Machine, r Request, name string) (JudgeKeyClaim, error) {
	t.Helper()
	_, shown, err := m.KeyScope(t.Context(), *r.RecordID, name)
	if err != nil {
		return JudgeKeyClaim{}, err
	}
	return m.ClaimJudgeKey(t.Context(), *r.RecordID, name, shown)
}

// saveRejectedKeyAnswer is the runner's separate evidence-only recovery step:
// first resolve the write, then preserve the paid answer without granting it.
func saveRejectedKeyAnswer(t *testing.T, m *Machine, claim JudgeKeyClaim, result JudgeKeyResult, failure error) KeyDecision {
	t.Helper()
	if failure == nil {
		t.Fatal("the authority write was not refused")
	}
	key, err := m.ReadJudgeKeyOutcome(t.Context(), claim)
	if err != nil || key.Result != "pending" || key.Verdict != "" {
		t.Fatalf("rolled-back authority readback = %+v,%v", key, err)
	}
	out, err := m.SaveJudgeKeyEvidence(t.Context(), claim, result, failure.Error())
	if err != nil || out.Key.Result != "pending" || out.Key.Error == "" || out.Key.RecordID != "" {
		t.Fatalf("unapplied paid answer = %+v,%v", out, err)
	}
	return out
}

func keyResult(t *testing.T, m *Machine, c JudgeKeyClaim, word string) KeyDecision {
	t.Helper()
	d, err := m.ApplyJudgeKeyResult(t.Context(), c, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: word, Reason: "the guidance admits this work"})
	if err != nil || d.AdmissionError != nil || d.FinalizeError != nil {
		t.Fatalf("ApplyJudgeKeyResult = %+v, %v", d, err)
	}
	return d
}

func scopedGrant(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey, names ...string) (Request, string) {
	t.Helper()
	r := scopedPending(t, m, enr, key, names...)
	s, err := m.ReadKeyRequest(t.Context(), *r.RecordID)
	if err != nil {
		t.Fatal(err)
	}
	var d KeyDecision
	for _, k := range s.Keys {
		if k.Decision == policy.Approval {
			d = keyResult(t, m, keyClaim(t, m, r, k.Name), "grant")
		}
	}
	if d.State != "granted" || d.GrantID == "" || d.AggregateRecordID == "" || d.AggregateRecordID == *r.RecordID {
		t.Fatalf("final decision = %+v", d)
	}
	return r, d.GrantID
}

func personScopes(t *testing.T, m *Machine, r Request, names ...string) []PersonKeyScope {
	t.Helper()
	scopes := make([]PersonKeyScope, len(names))
	for i, name := range names {
		_, shown, err := m.KeyScope(t.Context(), *r.RecordID, name)
		if err != nil {
			t.Fatal(err)
		}
		scopes[i] = PersonKeyScope{Name: name, ScopeDigest: shown.Digest}
	}
	return scopes
}

func restartedScoped(m *Machine) *Machine {
	return &Machine{Store: m.Store, Policy: m.Policy, Secrets: m.Secrets, PendingTTL: m.PendingTTL, Audience: m.Audience, EdgeAudience: m.EdgeAudience, Skew: m.Skew, Replay: m.Replay, Chain: m.Chain, Groups: m.Groups, Projects: m.Projects, ServicesByAccount: m.ServicesByAccount, ServiceEnrollers: m.ServiceEnrollers, PodOperators: m.PodOperators, Subjects: m.Subjects, Exchange: m.Exchange, SourcePrefix: m.SourcePrefix, SecondSourcePrefix: m.SecondSourcePrefix, Judge: func(PendingRequest) {}}
}

func keyState(t *testing.T, m *Machine, r Request) KeyRequestState {
	t.Helper()
	s, err := m.ReadKeyRequest(t.Context(), *r.RecordID)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func terminalCounts(t *testing.T, m *Machine, r Request) (grants, events, audits int) {
	t.Helper()
	if err := m.Store.Pool.QueryRow(t.Context(), `select (select count(*) from grants where request_id=$1),(select count(*) from credential_request_events where record_id=$2 and event in ('approved','denied','cancelled','expired')),(select count(*) from audit where request_id=$1 and kind in ('request.granted','request.denied','request.cancelled','request.expired'))`, r.ID, *r.RecordID).Scan(&grants, &events, &audits); err != nil {
		t.Fatal(err)
	}
	return
}

func TestJudgeKeyDecisionRaces(t *testing.T) {
	t.Parallel()
	t.Run("attempt-one-claim", func(t *testing.T) {
		m, enr, key := newScopedFixture(t)
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
		start := make(chan struct{})
		done := make(chan error, 2)
		for range 2 {
			go func() { <-start; _, err := tryKeyClaim(t, m, r, "DEEL_API_KEY"); done <- err }()
		}
		close(start)
		successes := 0
		for range 2 {
			err := testwait.Receive(t, "a claim", done)
			if err == nil {
				successes++
			} else if !errors.Is(err, ErrTerminal) {
				t.Fatal(err)
			}
		}
		if successes != 1 || keyState(t, m, r).Keys[0].Attempt != "claimed" {
			t.Fatal("the durable claim did not serialize")
		}
	})
	t.Run("attempt-crash-restart-original-hold", func(t *testing.T) {
		m, enr, key := newScopedFixture(t)
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
		c := keyClaim(t, m, r, "DEEL_API_KEY")
		keyResult(t, m, keyClaim(t, m, r, secondJudgeKey), "grant")
		before := keyState(t, m, r)
		fresh := restartedScoped(m)
		if _, err := tryKeyClaim(t, fresh, r, c.Name); !errors.Is(err, ErrTerminal) {
			t.Fatalf("reclaim = %v", err)
		}
		after := keyState(t, fresh, r)
		if !reflect.DeepEqual(before, after) {
			t.Fatal("restart changed durable decisions or deadlines")
		}
		endHold(t, m, r.ID)
		due := keyState(t, m, r)
		if !due.PersonControls(c.Name) || due.PersonControls(secondJudgeKey) {
			t.Fatal("logical due control is wrong")
		}
		moved, err := fresh.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "hold-expired", true)
		if err != nil || len(moved) != 1 || moved[0].Name != c.Name {
			t.Fatalf("handover = %+v, %v", moved, err)
		}
		moved, err = fresh.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "hold-expired", true)
		if err != nil || len(moved) != 0 {
			t.Fatalf("repeated handover = %+v, %v", moved, err)
		}
		if _, err := fresh.ApplyJudgeKeyResult(t.Context(), c, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"}); err == nil {
			t.Fatal("late result applied")
		}
	})
	for _, kind := range []string{"applied-lost-answer", "partial-applied-lost-answer", "commit-did-not-apply", "definitely-not-applied", "failed-read", "lost-read-connection", "cancel-during-read", "run-ended-during-read", "refused-before-commit"} {
		t.Run("attempt-"+kind, func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			names := []string{"DEEL_API_KEY"}
			if kind == "partial-applied-lost-answer" {
				names = append(names, secondJudgeKey)
			}
			r := scopedPending(t, m, enr, key, names...)
			c := keyClaim(t, m, r, "DEEL_API_KEY")
			lost := errors.New("lost commit answer")
			terminate := func(pid uint32) error {
				var ended bool
				if err := m.Store.Pool.QueryRow(t.Context(), `select pg_terminate_backend($1)`, pid).Scan(&ended); err != nil {
					return err
				}
				if !ended {
					return errors.New("the intended backend was not ended")
				}
				return nil
			}
			applied := kind == "applied-lost-answer" || kind == "partial-applied-lost-answer"
			if applied {
				m.testCommitCut = func() error { return lost }
			}
			if kind == "refused-before-commit" {
				m.testHoldCommit = func(uint32) error { return lost }
			}
			if kind == "commit-did-not-apply" {
				m.testHoldCommit = terminate
			}
			if applied || kind == "refused-before-commit" || kind == "commit-did-not-apply" {
				_, err := m.ApplyJudgeKeyResult(t.Context(), c, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"})
				if kind == "commit-did-not-apply" {
					if !errors.Is(err, ErrCommitUncertain) {
						t.Fatalf("failed COMMIT = %v", err)
					}
				} else if !errors.Is(err, lost) {
					t.Fatalf("cut result = %v", err)
				}
				if (applied || kind == "commit-did-not-apply") != errors.Is(err, ErrCommitUncertain) {
					t.Fatalf("uncertainty = %v", err)
				}
				m.testCommitCut, m.testHoldCommit = nil, nil
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if kind == "failed-read" {
				m.testLandedRead = func(uint32) error { return lost }
			}
			if kind == "lost-read-connection" {
				m.testLandedRead = terminate
			}
			if kind == "cancel-during-read" {
				m.testLandedRead = func(uint32) error { cancel(); return context.Canceled }
			}
			if kind == "run-ended-during-read" {
				fake := clocktest.New(time.Now())
				run, end := fake.WithTimeout(t.Context(), time.Second)
				defer end()
				ctx = run
				m.testLandedRead = func(uint32) error { fake.Advance(time.Second); return run.Err() }
			}
			got, err := m.ReadJudgeKeyOutcome(ctx, c)
			if kind == "failed-read" || kind == "lost-read-connection" || kind == "cancel-during-read" || kind == "run-ended-during-read" {
				if err == nil || got.Result != "" {
					t.Fatalf("unread outcome invented a result: %+v, %v", got, err)
				}
				if kind == "run-ended-during-read" && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("run did not reach its deadline: %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				want := "pending"
				if applied {
					want = "granted"
				}
				if got.Result != want || got.AttemptID != c.AttemptID {
					t.Fatalf("outcome = %+v, want %s", got, want)
				}
				if kind == "partial-applied-lost-answer" {
					if s := keyState(t, m, r); s.State != "pending" || s.Keys[0].RecordID == "" {
						t.Fatalf("partial result was not independently durable: %+v", s)
					}
					if g, e, a := terminalCounts(t, m, r); g != 0 || e != 0 || a != 0 {
						t.Fatalf("partial result finalized early: %d/%d/%d", g, e, a)
					}
				}
			}
			if _, err := tryKeyClaim(t, m, r, c.Name); err == nil {
				t.Fatal("a spent attempt became another model opportunity")
			}
		})
	}
	t.Run("attempt-admission-failure-is-durable", func(t *testing.T) {
		m, enr, key := newScopedFixture(t)
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
		claim := keyClaim(t, m, r, "DEEL_API_KEY")
		dispatch := answerFrom(t, m, judgeRows(publicTeam))
		dispatch.SetDown(true)
		d, err := m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant", Reason: "the model's ordinary grant"})
		if err != nil || d.AdmissionError == nil || d.Key.Verdict != "grant" || d.Key.Result != "pending" || d.Key.RecordID != "" || d.GrantID != "" {
			t.Fatalf("unapplied completed result = %+v,%v", d, err)
		}
		saved, err := m.ReadJudgeKeyOutcome(t.Context(), claim)
		if err != nil || saved.Verdict != "grant" || saved.Result != "pending" || saved.Error == "" {
			t.Fatalf("durable unapplied outcome = %+v,%v", saved, err)
		}
		rows := readJudged(t, m, *r.RecordID)
		if len(rows) != 1 || rows[0].applied != "false" || rows[0].verdict != "grant" {
			t.Fatalf("unapplied audit = %+v", rows)
		}
		dispatch.SetDown(false)
		m.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
		if _, err := m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"}); !errors.Is(err, ErrTerminal) {
			t.Fatalf("replayed completed answer = %v", err)
		}
		if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "calls settled", false); err != nil {
			t.Fatal(err)
		}
		session, err := m.signInToThePage(t.Context(), fixtureOperator)
		if err != nil {
			t.Fatal(err)
		}
		if d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, "DEEL_API_KEY"), true, session); err != nil || d.GrantID == "" {
			t.Fatalf("fresh person decision = %+v,%v", d, err)
		}
	})
	for _, row := range []struct{ word, purpose, modelError, want string }{
		{"grant", "ordinary", "", "granted"}, {"deny", "ordinary", "", "denied"},
		{"maybe", "ordinary", "", "pending"}, {"grant", "", "", "pending"}, {"deny", "", "", "pending"},
		{"grant", "unknown", "", "pending"}, {"grant", "seed-approval", "", "pending"},
		{"deny", "seed-approval", "", "pending"}, {"grant", "root-pr-approval", "", "pending"},
		{"deny", "root-pr-approval", "", "pending"}, {"deny", "ordinary", "model failed", "pending"},
	} {
		t.Run("attempt-output/"+row.word+"/"+row.purpose+"/"+row.modelError, func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
			claim := keyClaim(t, m, r, "DEEL_API_KEY")
			d, err := m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Verdict: row.word, Purpose: row.purpose, Error: row.modelError, Reason: "ordinary fixture data"})
			if err != nil || d.State != row.want {
				t.Fatalf("normalized output = %+v,%v; want %s", d, err, row.want)
			}
			s := keyState(t, m, r)
			if row.want == "pending" {
				if s.Keys[0].Verdict != "none" || s.Keys[0].Controller != "judge" || s.Keys[0].HandedOverAt != nil {
					t.Fatal("no-verdict denied or notified early")
				}
				if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "calls settled", false); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	for _, rr := range []bool{false, true} {
		t.Run(fmt.Sprintf("last-key-read-committed-%v", rr), func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
			a, b := keyClaim(t, m, r, "DEEL_API_KEY"), keyClaim(t, m, r, secondJudgeKey)
			if rr {
				original := m.Store.Pool
				m.Store.Pool = storetest.RepeatableReadByDefault(t, m.Store)
				t.Cleanup(func() { m.Store.Pool = original })
			}
			barrier, err := m.Store.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer barrier.Release()
			if _, err := barrier.Exec(t.Context(), `select pg_advisory_lock(7994001)`); err != nil {
				t.Fatal(err)
			}
			unlocked := false
			defer func() {
				// Release the barrier before DDL waits for any result transaction.
				if !unlocked {
					_, _ = barrier.Exec(context.Background(), `select pg_advisory_unlock(7994001)`)
				}
				_, _ = m.Store.Pool.Exec(context.Background(), `drop trigger if exists key_result_commit_barrier on request_secrets; drop function if exists key_result_commit_barrier()`)
			}()
			if _, err := m.Store.Pool.Exec(t.Context(), `create function key_result_commit_barrier() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock(7994001); return new; end $$;
    create constraint trigger key_result_commit_barrier after update on request_secrets deferrable initially deferred for each row when (new.key_result='granted' and old.key_result='pending') execute function key_result_commit_barrier()`); err != nil {
				t.Fatal(err)
			}
			committing := make(chan uint32, 2)
			m.testHoldCommit = func(pid uint32) error { committing <- pid; return nil }
			begun := make(chan uint32, 6)
			m.testKeyedTxStarted = func(pid uint32) { begun <- pid }
			start := make(chan struct{})
			done := make(chan error, 2)
			for _, claim := range []JudgeKeyClaim{a, b} {
				go func() {
					<-start
					_, err := m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"})
					done <- err
				}()
			}
			close(start)
			first := testwait.Receive(t, "the first result to reach commit", committing)
			one, two := testwait.Receive(t, "the first result backend", begun), testwait.Receive(t, "the second result backend", begun)
			other := one
			if one == first {
				other = two
			} else if two != first {
				t.Fatal("the commit backend was not one of the two results")
			}
			testwait.Until(t, "the parent waiter or two independent commit waiters", func() (struct{}, bool) {
				commits := storetest.LockWaitersBehind(t, m.Store.Pool, barrier.Conn().PgConn().PID())
				parents := storetest.LockWaitersBehind(t, m.Store.Pool, first)
				return struct{}{}, slices.Contains(commits, int32(first)) && (slices.Contains(commits, int32(other)) || slices.Contains(parents, int32(other)))
			})
			if _, err := barrier.Exec(t.Context(), `select pg_advisory_unlock(7994001)`); err != nil {
				t.Fatal(err)
			}
			unlocked = true
			for range 2 {
				if err := testwait.Receive(t, "a last-key result", done); err != nil {
					t.Fatal(err)
				}
			}
			g, e, aud := terminalCounts(t, m, r)
			if g != 1 || e != 1 || aud != 1 {
				t.Fatalf("grants/events/audits = %d/%d/%d", g, e, aud)
			}
			s := keyState(t, m, r)
			if s.State != "granted" || s.Keys[0].Result != "granted" || s.Keys[1].Result != "granted" {
				t.Fatalf("final state = %+v", s)
			}
		})
	}
	for _, terminal := range []string{"cancel", "sibling-deny", "expired", "granted"} {
		t.Run("terminal-"+terminal, func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
			late := keyClaim(t, m, r, "DEEL_API_KEY")
			sibling := keyClaim(t, m, r, secondJudgeKey)
			switch terminal {
			case "cancel":
				if err := m.Cancel(t.Context(), r.ID, enr); err != nil {
					t.Fatal(err)
				}
			case "sibling-deny":
				keyResult(t, m, sibling, "deny")
			case "expired":
				if _, err := m.Store.Pool.Exec(t.Context(), `update requests set pending_expires_at=now()-interval '1 second' where id=$1`, r.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := m.ExpirePending(t.Context(), time.Now()); err != nil {
					t.Fatal(err)
				}
			case "granted":
				keyResult(t, m, sibling, "grant")
				keyResult(t, m, late, "grant")
			}
			before := keyState(t, m, r)
			g, e, aud := terminalCounts(t, m, r)
			if terminal == "cancel" || terminal == "sibling-deny" {
				if before.Keys[0].Controller != "judge" || !before.JudgeHeld || before.Keys[0].Result != "pending" {
					t.Fatal("late key is not still judge-held")
				}
			}
			if _, err := m.ApplyJudgeKeyResult(t.Context(), late, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"}); !errors.Is(err, ErrTerminal) && !errors.Is(err, ErrExpired) {
				t.Fatalf("terminal result = %v", err)
			}
			if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "settled", false); !errors.Is(err, ErrTerminal) && !errors.Is(err, ErrExpired) {
				t.Fatalf("terminal handover = %v", err)
			}
			session, err := m.signInToThePage(t.Context(), fixtureOperator)
			if err != nil {
				t.Fatal(err)
			}
			for _, approve := range []bool{false, true} {
				if _, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, "DEEL_API_KEY"), approve, session); !errors.Is(err, ErrTerminal) && !errors.Is(err, ErrExpired) {
					t.Fatalf("terminal person decision = %v", err)
				}
			}
			after := keyState(t, m, r)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("terminal parent accepted a later mutation")
			}
			ng, ne, na := terminalCounts(t, m, r)
			if ng != g || ne != e || na != aud {
				t.Fatal("terminal events changed")
			}
		})
	}
	t.Run("handover-result", func(t *testing.T) {
		m, enr, key := newScopedFixture(t)
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
		c := keyClaim(t, m, r, "DEEL_API_KEY")
		start := make(chan struct{})
		done := make(chan error, 2)
		go func() {
			<-start
			_, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "calls settled", false)
			done <- err
		}()
		go func() {
			<-start
			_, err := m.ApplyJudgeKeyResult(t.Context(), c, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"})
			done <- err
		}()
		close(start)
		for range 2 {
			err := testwait.Receive(t, "a controller race", done)
			if err != nil && !errors.Is(err, ErrTerminal) && !errors.Is(err, ErrJudgeHoldEnded) {
				t.Fatal(err)
			}
		}
		s := keyState(t, m, r)
		k := s.Keys[0]
		if !((k.Result == "granted" && k.Controller == "judge" && s.State == "granted") || (k.Result == "pending" && k.Controller == "person" && s.State == "pending")) {
			t.Fatalf("race = %+v", s)
		}
	})
	t.Run("person-judge", func(t *testing.T) {
		m, enr, key := newScopedFixture(t)
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
		judge := keyClaim(t, m, r, "DEEL_API_KEY")
		old := keyClaim(t, m, r, secondJudgeKey)
		if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{secondJudgeKey}, "one call settled without verdict", false); err != nil {
			t.Fatal(err)
		}
		session, err := m.signInToThePage(t.Context(), otherPerson)
		if err != nil {
			t.Fatal(err)
		}
		scopes := personScopes(t, m, r, secondJudgeKey)
		start := make(chan struct{})
		done := make(chan error, 2)
		go func() {
			<-start
			_, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, scopes, true, session)
			done <- err
		}()
		go func() {
			<-start
			_, err := m.ApplyJudgeKeyResult(t.Context(), judge, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"})
			done <- err
		}()
		close(start)
		for range 2 {
			if err := testwait.Receive(t, "a person/judge result", done); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := m.ApplyJudgeKeyResult(t.Context(), old, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "deny"}); !errors.Is(err, ErrTerminal) {
			t.Fatalf("late = %v", err)
		}
		g, e, aud := terminalCounts(t, m, r)
		if g != 1 || e != 1 || aud != 1 {
			t.Fatalf("counts = %d/%d/%d", g, e, aud)
		}
	})
	for _, condition := range []string{"live", "dormant", "lapsed-would-carry", "lapsed-no-principal", "permanent-end", "adoption"} {
		t.Run("enrollment-"+condition, func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
			c := keyClaim(t, m, r, "DEEL_API_KEY")
			holder := enr
			switch condition {
			case "dormant":
				endDormant(t, m, enr)
			case "lapsed-would-carry":
				nameTheSession(t, m, enr, "carried", exchange.PersonPrincipal(fixtureOperator))
				lapseLease(t, m, enr)
			case "lapsed-no-principal":
				nameTheSession(t, m, enr, "uncarried", "")
				lapseLease(t, m, enr)
			case "permanent-end":
				if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set revoked_at=now() where id=$1`, enr); err != nil {
					t.Fatal(err)
				}
			case "adoption":
				holder, _ = nextBox(t, m)
				var once sync.Once
				m.testAdoptionHook = func() { once.Do(func() { moveSession(t, m, enr, holder) }) }
			}
			d, err := m.ApplyJudgeKeyResult(t.Context(), c, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"})
			if err != nil || d.FinalizeError != nil {
				t.Fatalf("decision = %+v, %v", d, err)
			}
			denied := condition == "permanent-end" || condition == "lapsed-no-principal"
			if denied {
				if d.State != "denied" || d.GrantID != "" {
					t.Fatalf("ended enrollment got %+v", d)
				}
			} else if d.State != "granted" || grantHolder(t, m, d.GrantID) != holder {
				t.Fatalf("carry got %+v", d)
			}
		})
	}
}

func TestJudgeKeyAggregateChain(t *testing.T) {
	t.Parallel()
	t.Run("actor-shared-notify-is-not-approval-authority", func(t *testing.T) {
		m, enr, key := newScopedFixture(t)
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY", "SHARED_KEY")
		keyResult(t, m, keyClaim(t, m, r, "DEEL_API_KEY"), "grant")
		if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{"SHARED_KEY"}, "no verdict", false); err != nil {
			t.Fatal(err)
		}
		s := keyState(t, m, r)
		shared := s.Keys[keyIndex(s, "SHARED_KEY")]
		if shared.Approver != record.AnyoneApprover || shared.Notify != record.CanonicalLogin(fixtureOperator) {
			t.Fatalf("shared responsibility = %+v", shared)
		}
		session, err := m.signInToThePage(t.Context(), otherPerson)
		if err != nil {
			t.Fatal(err)
		}
		d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, "SHARED_KEY"), true, session)
		if err != nil || d.GrantID == "" || d.Key.Actor != record.HumanActor(otherPerson) {
			t.Fatalf("a different signed-in person's shared approval = %+v,%v", d, err)
		}
		if _, err := m.Values(t.Context(), d.GrantID, enr, ReleaseCall{}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("actor-mixed-and-summary-is-not-authority", func(t *testing.T) {
		m, enr, key := newScopedFixture(t)
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey, "AUTO_TOKEN")
		first := keyResult(t, m, keyClaim(t, m, r, "DEEL_API_KEY"), "grant")
		if first.State != "pending" {
			t.Fatal(first)
		}
		if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{secondJudgeKey}, "no verdict", false); err != nil {
			t.Fatal(err)
		}
		wrong, err := m.signInToThePage(t.Context(), fixtureOperator)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, secondJudgeKey), true, wrong); !errors.Is(err, record.ErrNotApprover) {
			t.Fatalf("wrong scoped owner = %v", err)
		}
		session, err := m.signInToThePage(t.Context(), otherPerson)
		if err != nil {
			t.Fatal(err)
		}
		d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, secondJudgeKey), true, session)
		if err != nil || d.FinalizeError != nil || d.GrantID == "" {
			t.Fatalf("final = %+v,%v", d, err)
		}
		if _, err := m.Store.Pool.Exec(t.Context(), `update requests set decided_by='unrelated@example.com',allowed_approver='unrelated@example.com' where id=$1`, r.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Store.Pool.Exec(t.Context(), `update grants set approver='unrelated@example.com' where id=$1`, d.GrantID); err != nil {
			t.Fatal(err)
		}
		if err := m.VerifyChain(t.Context(), d.GrantID); err != nil {
			t.Fatal(err)
		}
		if v, err := m.Values(t.Context(), d.GrantID, enr, ReleaseCall{}); err != nil || len(v.Values) != 3 {
			t.Fatalf("scoped release = %+v,%v", v, err)
		}
		state := keyState(t, m, r)
		var humanID string
		for _, k := range state.Keys {
			if k.Name == secondJudgeKey {
				humanID = k.RecordID
			}
		}
		original := m.Chain.FetchDecisions
		m.Chain.FetchDecisions = func(ctx context.Context, id string) ([]record.TerminalEvent, error) {
			if id == humanID {
				return []record.TerminalEvent{{Event: "approved", Actor: record.HumanActor(fixtureOperator), Login: fixtureOperator}}, nil
			}
			return original(ctx, id)
		}
		if v, err := m.Values(t.Context(), d.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantChainInvalid) || len(v.Values) != 0 {
			t.Fatalf("foreign actor = %+v,%v", v, err)
		}
	})
	t.Run("changed-prior-profile", func(t *testing.T) {
		// The same-name profile of a stored value is scoped by a proxy kind;
		// without one the loader refuses it and the key is not judge tier.
		profile := func(cap string) string {
			return policytest.KindsFile(fmt.Sprintf(`{"name":"DEEL_API_KEY","proxy":"example","maxGrant":%q}`, cap))
		}
		file := profile("15m")
		m, enr, key := newAirlockFixture(t, file)
		policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 900, "")
		retag(t, m, policytest.Judged(policytest.Secret(secondJudgeKey, otherPerson, policy.TierJudge, "second-v1"), 900, "ordinary"))
		m.Judge = func(PendingRequest) {}
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
		keyResult(t, m, keyClaim(t, m, r, "DEEL_API_KEY"), "grant")
		before := keyState(t, m, r).Keys[0]
		rollProfiles(t, m, profile("12m"))
		c := keyClaim(t, m, r, secondJudgeKey)
		d, err := m.ApplyJudgeKeyResult(t.Context(), c, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"})
		// The prior key's changed profile ends its decision, as it ends a grant of it at a release,
		// so the final grant denies the request rather than wait for the profile to come back.
		const want = "the decision on DEEL_API_KEY no longer stands: DEEL_API_KEY's profile changed since this grant was decided: its entry in the profiles file, or the tier or max-grant tag of its source key DEEL_API_KEY"
		if err != nil || d.State != "denied" || d.FinalizeError != nil || d.GrantID != "" || d.Detail != want {
			t.Fatalf("changed prior authority = %+v,%v; want the request denied with %q", d, err, want)
		}
		after := keyState(t, m, r).Keys[0]
		if !reflect.DeepEqual(before, after) {
			t.Fatal("the last actor rebound the prior key")
		}
		if g, events, audits := terminalCounts(t, m, r); g != 0 || events != 1 || audits != 1 {
			t.Fatalf("changed authority wrote %d grants, %d events and %d audits; want one denial and no grant", g, events, audits)
		}
	})
	// The trace of a judged key whose authority is taken away after the judge granted it and then
	// given back: the judge grants DEEL_API_KEY; its owner tags it an administrator's
	// (admin-tag), takes its judge tier off (tier-removed), or lowers its max-grant below the
	// request's 600 seconds (cap-lowered); SECOND_JUDGED_KEY's person then approves the last key.
	// The final grant denies the request, since a release of a grant of DEEL_API_KEY would end it
	// for good on the same refusal (perKeyRefusalEnds). The owner then puts the key back as it
	// was, and the next final grant, the sweeper's FinalizeKeyRequest, finds the request denied
	// and grants nothing: the judge's decision the owner overrode is not revived.
	for _, change := range []struct{ name, want string }{
		{"admin-tag", "the decision on DEEL_API_KEY no longer stands: a person approves every release of DEEL_API_KEY, an administrator's or an Anthropic federation secret"},
		{"tier-removed", "the decision on DEEL_API_KEY no longer stands: DEEL_API_KEY is not judge tier now"},
		{"cap-lowered", "the decision on DEEL_API_KEY no longer stands: DEEL_API_KEY now allows grants of at most 5m, shorter than this request asks, so no one may approve it now; its session asks again within that bound"},
	} {
		t.Run("judged-"+change.name, func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
			keyResult(t, m, keyClaim(t, m, r, "DEEL_API_KEY"), "grant")
			if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{secondJudgeKey}, "no verdict", false); err != nil {
				t.Fatal(err)
			}
			judged := policytest.Judged(policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1"), 900, "")
			switch change.name {
			case "admin-tag":
				retag(t, m, deelAsAdmin())
			case "tier-removed":
				retag(t, m, policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1"))
			case "cap-lowered":
				retag(t, m, policytest.Judged(policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1"), 300, ""))
			}
			session, err := m.signInToThePage(t.Context(), otherPerson)
			if err != nil {
				t.Fatal(err)
			}
			d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, secondJudgeKey), true, session)
			if err != nil || d.State != "denied" || d.FinalizeError != nil || d.GrantID != "" || d.Key.Result != "granted" || d.Detail != change.want {
				t.Fatalf("the last key's approval after %s = %+v, %v; want the key granted and the request denied with %q", change.name, d, err, change.want)
			}
			retag(t, m, judged)
			if again, err := m.FinalizeKeyRequest(t.Context(), *r.RecordID); !errors.Is(err, ErrTerminal) || again.GrantID != "" {
				t.Fatalf("the final grant once DEEL_API_KEY is as it was = %+v, %v; want ErrTerminal and no grant", again, err)
			}
			s := keyState(t, m, r)
			if s.State != "denied" || s.DecidedBy != PolicyDeniedActor || s.Detail != change.want {
				t.Fatalf("request after the owner undid %s = %s by %q (%q); want denied by %s with %q", change.name, s.State, s.DecidedBy, s.Detail, PolicyDeniedActor, change.want)
			}
			if g, events, audits := terminalCounts(t, m, r); g != 0 || events != 1 || audits != 1 {
				t.Fatalf("terminal rows = %d grants, %d events, %d audits; want one denial and no grant", g, events, audits)
			}
		})
	}
	// A refusal of an automatic companion that would end a per-key grant of it at its first
	// release (perKeyRefusalEnds) denies the request at its final grant, as a scoped key's does,
	// with a detail worded for a request that never had a grant: the companion is now an approval
	// no one in this request can give (automatic-tier), allows less than the request's lifetime
	// (automatic-cap), is served from another source (automatic-source), or no longer lists the
	// requester (automatic-requesters). A revoked constituent leaves it pending for the final
	// grant to try again.
	denies := map[string]string{
		"automatic-tier":       "the decision on AUTO_TOKEN no longer stands: the current policy requires approval for AUTO_TOKEN",
		"automatic-cap":        "the decision on AUTO_TOKEN no longer stands: AUTO_TOKEN now allows grants of at most 1s, shorter than this request asks",
		"automatic-source":     "the decision on AUTO_TOKEN no longer stands: AUTO_TOKEN is now served from another source than this grant's",
		"automatic-requesters": (&policyDenial{name: "AUTO_TOKEN", reason: policy.CallerReason(policy.ReasonRequesterNotListed)}).Error(),
	}
	for _, change := range []string{"automatic-tier", "automatic-cap", "automatic-source", "automatic-requesters", "revoked-constituent"} {
		t.Run(change, func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey, "AUTO_TOKEN")
			keyResult(t, m, keyClaim(t, m, r, "DEEL_API_KEY"), "grant")
			switch change {
			case "automatic-tier":
				retag(t, m, policytest.Secret("AUTO_TOKEN", fixtureOperator, policy.TierHuman, "auto-v1"))
			case "automatic-cap":
				s := policytest.Secret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, "auto-v1")
				s.Tags[policy.TagMaxGrant] = "1s"
				retag(t, m, s)
			case "automatic-source":
				s := policytest.TypeSecret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin))
				retag(t, m, s)
			case "automatic-requesters":
				s := policytest.Secret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, "auto-v1")
				s.Tags[policy.TagRequesters] = otherPerson
				retag(t, m, s)
			case "revoked-constituent":
				s := keyState(t, m, r)
				id := s.Keys[keyIndex(s, "DEEL_API_KEY")].RecordID
				if _, err := m.Store.Pool.Exec(t.Context(), `insert into credential_request_events (record_id,event,actor) values ($1,'revoked','human:owner@example.com')`, id); err != nil {
					t.Fatal(err)
				}
			}
			d, err := m.ApplyJudgeKeyResult(t.Context(), keyClaim(t, m, r, secondJudgeKey), JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"})
			want, deny := denies[change]
			if !deny {
				if err != nil || d.FinalizeError == nil || d.GrantID != "" {
					t.Fatalf("invalid companion = %+v,%v", d, err)
				}
				return
			}
			if err != nil || d.State != "denied" || d.FinalizeError != nil || d.GrantID != "" || !strings.Contains(d.Detail, "AUTO_TOKEN") || d.Detail != want {
				t.Fatalf("deterministically refused companion = %+v,%v; want the request denied with %q", d, err, want)
			}
			var state, decidedBy, detail string
			if err := m.Store.Pool.QueryRow(t.Context(), `select state,coalesce(decided_by,''),coalesce(decision_detail,'') from requests where id=$1`, r.ID).Scan(&state, &decidedBy, &detail); err != nil {
				t.Fatal(err)
			}
			if state != "denied" || decidedBy != PolicyDeniedActor || detail != d.Detail {
				t.Fatalf("request row = %s by %s (%q); want denied by %s with %q", state, decidedBy, detail, PolicyDeniedActor, d.Detail)
			}
			if g, events, audits := terminalCounts(t, m, r); g != 0 || events != 1 || audits != 1 {
				t.Fatalf("terminal rows = %d grants, %d events, %d audits; want one denial and no grant", g, events, audits)
			}
		})
	}
	t.Run("actor-group-judge-does-not-borrow-membership", func(t *testing.T) {
		f := newGroupFixture(t)
		m := f.m
		m.Judge = func(PendingRequest) {}
		policytest.JudgeTags(t, f.local, m.Policy, "TEAM_KEY", 900, "ordinary")
		_, grant := scopedGrant(t, m, f.asker, f.askerKey, "TEAM_KEY")
		f.directory.MarkStale(approversGroup)
		if v, err := m.Values(t.Context(), grant, f.asker, ReleaseCall{}); err != nil || v.Values["TEAM_KEY"] == "" {
			t.Fatalf("a judge's group-owned key borrowed membership: %+v,%v", v, err)
		}
	})
	for _, personName := range []string{"DEEL_API_KEY", "TEAM_KEY"} {
		for _, path := range []string{"values", "reuse"} {
			t.Run("actor-group-pause-versus-permanent/"+personName+"/"+path, func(t *testing.T) {
				f := newGroupFixture(t)
				m := f.m
				m.Judge = func(PendingRequest) {}
				retag(t, m, policytest.Judged(policytest.Secret("DEEL_API_KEY", approversForm, policy.TierJudge, "deel-v1"), 900, "ordinary"))
				policytest.JudgeTags(t, f.local, m.Policy, "TEAM_KEY", 900, "ordinary")
				judgeName := "TEAM_KEY"
				if personName == judgeName {
					judgeName = "DEEL_API_KEY"
				}
				r := scopedPending(t, m, f.asker, f.askerKey, "DEEL_API_KEY", "TEAM_KEY")
				if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{personName}, "no verdict", false); err != nil {
					t.Fatal(err)
				}
				session, err := m.signInToThePage(t.Context(), groupMember)
				if err != nil {
					t.Fatal(err)
				}
				if d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, personName), true, session); err != nil || d.GrantID != "" {
					t.Fatalf("partial member approval = %+v,%v", d, err)
				}
				d := keyResult(t, m, keyClaim(t, m, r, judgeName), "grant")
				grant := d.GrantID
				if _, err := m.Values(t.Context(), grant, f.asker, ReleaseCall{}); err != nil {
					t.Fatal(err)
				}
				use := func() bool {
					if path == "values" {
						_, err := m.Values(t.Context(), grant, f.asker, ReleaseCall{})
						return err == nil
					}
					enr, err := m.enrollment(t.Context(), f.asker)
					if err != nil {
						t.Fatal(err)
					}
					_, ok, err := m.reuseLiveGrant(t.Context(), enr, []string{"DEEL_API_KEY", "TEAM_KEY"}, new(600), true, m.Policy.Get(), record.Target{}, projectFacts{}, nil)
					if err != nil {
						t.Fatal(err)
					}
					return ok
				}
				f.directory.MarkStale(approversGroup)
				if use() || grantRevoked(t, m, grant) {
					t.Fatal("a stale member approval did not remain a temporary pause")
				}
				f.directory.Set(approversGroup, groupMember)
				if !use() {
					t.Fatal("fresh membership did not resume a valid aggregate")
				}
				f.directory.MarkStale(approversGroup)
				policytest.JudgeTags(t, f.local, m.Policy, judgeName, 599, "ordinary")
				if use() || !grantRevoked(t, m, grant) {
					t.Fatal("a stale group hid another key's permanent loss of authority")
				}
				f.directory.Set(approversGroup, groupMember)
				policytest.JudgeTags(t, f.local, m.Policy, judgeName, 900, "ordinary")
				if _, err := m.Values(t.Context(), grant, f.asker, ReleaseCall{}); err == nil {
					t.Fatal("restoration revived an ended aggregate")
				}
			})
		}
	}
}
