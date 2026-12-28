package requests

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pageIssuer is the identity provider of every approval-page session these tests sign in.
const pageIssuer = "https://accounts.google.com"

// ApplyDecision decides recordID as login on the broker's own approval page, the way a person
// signed in there does: it signs login in to the page first (signInToThePage) and decides under
// that session (ApplyPageDecision), so a test that decides as a person goes through the session's
// hold as every decision of the page does. The broker itself has no such method: a person decides
// only under a session the page read.
func (m *Machine) ApplyDecision(ctx context.Context, recordID string, approve bool, login string) (Decision, error) {
	session, err := m.signInToThePage(ctx, login)
	if err != nil {
		return Decision{}, err
	}
	return m.ApplyPageDecision(ctx, recordID, approve, session, m.scopeForDecision(ctx, recordID))
}

// scopeForDecision is the scope immediately read by a direct decision in these
// tests. Tests of a stale review capture it before changing the policy instead.
func (m *Machine) scopeForDecision(ctx context.Context, recordID string) string {
	_, digest, err := m.RecordScope(ctx, recordID)
	if err != nil {
		panic(err)
	}
	return digest
}

// signInToThePage writes an approval-page session of login, signed in by its own account of
// pageIssuer, live for an hour, as the page's sign-in callback does (store.Store.CreateBrowserSession),
// and answers it as a decision names it.
func (m *Machine) signInToThePage(ctx context.Context, login string) (store.BrowserSessionRef, error) {
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	session := store.BrowserSessionRef{Hash: sha256.Sum256(secret), Login: login}
	return session, m.Store.CreateBrowserSession(ctx, store.BrowserSignIn{
		Hash: session.Hash, Login: login, Account: pageAccount(login), Expires: time.Now().Add(time.Hour),
	})
}

// pageAccount is the account signInToThePage signs login in by.
func pageAccount(login string) store.IssuerSubject {
	return store.IssuerSubject{Issuer: pageIssuer, Subject: "sub-" + login}
}

// TestAPageDecisionThatWaitsForItsPersonHoldsNoName: a decision whose person's lock another
// transaction holds waits for it, and no name of its request is locked meanwhile. Three transactions
// rest on that. A confirmed policy change holds the person's lock and waits for the policy head
// (store.ApplyPolicyChange), and a Create holds the head's share and waits for a name
// (beginFenced, lockPendingNames): a decision that waited for its person holding that name would
// close the ring, and Postgres would end one of the three with SQLSTATE 40P01. Once the person's lock
// is free, the decision grants.
//
// Its control is testdata/mutants/requests-decision-locks-names-before-its-person.patch.
func TestAPageDecisionThatWaitsForItsPersonHoldsNoName(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key, approver := newFixture(t)
	ctx := testwait.Context(t)
	req, err := m.Create(ctx, fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "hold no name while it waits", "SHARED_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("Create = %+v, %v; want a pending request with a record", req, err)
	}
	session, err := m.signInToThePage(ctx, approver)
	if err != nil {
		t.Fatalf("sign %s in to the page: %v", approver, err)
	}
	shown := m.scopeForDecision(ctx, *req.RecordID)

	person, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = person.Rollback(context.Background()) }()
	if err := store.LockPerson(ctx, person, approver); err != nil {
		t.Fatalf("hold %s's lock: %v", approver, err)
	}
	decided := make(chan error, 1)
	go func() {
		decision, err := m.ApplyPageDecision(ctx, *req.RecordID, true, session, shown)
		if err == nil && decision.State != "granted" {
			err = fmt.Errorf("the decision is %+v; want granted", decision)
		}
		decided <- err
	}()
	storetest.AwaitLockWaiters(t, m.Store.Pool, person, 1)

	name, err := json.Marshal([]string{enrollmentID, "SHARED_KEY"})
	if err != nil {
		t.Fatal(err)
	}
	var free bool
	if err := m.Store.Pool.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtextextended($1, 0))`, string(name)).Scan(&free); err != nil {
		t.Fatalf("try the name's lock: %v", err)
	}
	if !free {
		t.Error("the decision waits for its person and holds SHARED_KEY's lock; a Create that waits for that name holds the policy head's share, which a policy change of this person waits for")
	}
	if err := person.Rollback(ctx); err != nil {
		t.Fatalf("let %s's lock go: %v", approver, err)
	}
	if err := <-decided; err != nil {
		t.Errorf("the decision once its person's lock was free: %v", err)
	}
}

// TestAPageDecisionSignedOutWhileItWaitsForANameDecidesNothing: a person who signs out while the decision
// waits for a name of its request has decided nothing, since the decision reads its session after that wait.
//
// Its control is testdata/mutants/requests-decision-reads-its-session-before-the-names.patch.
func TestAPageDecisionSignedOutWhileItWaitsForANameDecidesNothing(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key, approver := newFixture(t)
	ctx := testwait.Context(t)
	req, err := m.Create(ctx, fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "signed out while it waits", "SHARED_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("Create = %+v, %v; want a pending request with a record", req, err)
	}
	session, err := m.signInToThePage(ctx, approver)
	if err != nil {
		t.Fatalf("sign %s in to the page: %v", approver, err)
	}
	shown := m.scopeForDecision(ctx, *req.RecordID)

	name, err := json.Marshal([]string{enrollmentID, "SHARED_KEY"})
	if err != nil {
		t.Fatal(err)
	}
	holder, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, string(name)); err != nil {
		t.Fatalf("hold the name's lock: %v", err)
	}
	decided := make(chan error, 1)
	go func() {
		_, err := m.ApplyPageDecision(ctx, *req.RecordID, true, session, shown)
		decided <- err
	}()
	storetest.AwaitLockWaiters(t, m.Store.Pool, holder, 1)
	if err := m.Store.DeleteBrowserSession(ctx, session.Hash); err != nil {
		t.Fatalf("sign %s out: %v", approver, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the name's lock go: %v", err)
	}
	if err := <-decided; !errors.Is(err, store.ErrBrowserSessionEnded) {
		t.Errorf("the decision of a person who signed out while it waited for a name = %v; want ErrBrowserSessionEnded", err)
	}
}

// BenchmarkPageDecisionsUnderThePersonLock measures what the person's lock a page decision takes
// (store.HoldBrowserSessionTx) costs in contention. Each iteration opens decisions pending
// requests for the shared human-tier SHARED_KEY, each from an enrollment of its own, and decides
// them all at once, approving: under one person's sessions, whose decisions wait for each other on
// that person's lock, or under the sessions of as many different persons, whose do not. Each of
// the two runs alone and beside a subject revoke of the (first) person that starts with the
// decisions (enroll.Service.RevokePersonSubject), which takes the same lock; it names an account
// none of the sessions signed in by, so it ends nothing and every decision still decides. Each run
// reports the decisions' latency percentiles in milliseconds, and the revoke's where one runs; its
// ns/op counts each iteration's setup as well and is not the figure.
//
// Run it with -run '^$' -bench PageDecisionsUnderThePersonLock -benchtime 20x. For the same
// figures without the lock, take LockPerson out of both places that take it, applyDecisionAttempt
// and store.HoldBrowserSessionTx, and run it again.
func BenchmarkPageDecisionsUnderThePersonLock(b *testing.B) {
	logtest.SetDefault(b, slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	const decisions = 16
	for _, persons := range []int{1, decisions} {
		for _, revoke := range []bool{false, true} {
			name := fmt.Sprintf("persons=%d", persons)
			if revoke {
				name += "/revoke"
			}
			b.Run(name, func(b *testing.B) {
				benchmarkPageDecisions(b, decisions, persons, revoke)
			})
		}
	}
}

func benchmarkPageDecisions(b *testing.B, decisions, persons int, revoke bool) {
	m, _, _, _ := newFixture(b)
	ctx := context.Background()
	revoker := enrollments(b, m.Store)
	login := func(k int) string { return fmt.Sprintf("person-%d@example.com", k%persons) }
	var mu sync.Mutex
	var latencies, revokes []time.Duration
	iteration := 0
	for b.Loop() {
		iteration++
		records := make([]string, decisions)
		sessions := make([]store.BrowserSessionRef, decisions)
		shown := make([]string, decisions)
		for k := range decisions {
			enrollmentID, key := newEnrollment(b, m.Store, "session", fmt.Sprintf("bench-%d-%d", iteration, k), new(fixtureOperator), nil)
			req, err := m.Create(ctx, fixturePrincipal(b, m, enrollmentID), signRequest(b, m, key, "measure the lock", "SHARED_KEY"), "")
			if err != nil || req.State != "pending" || req.RecordID == nil {
				b.Fatalf("Create = %+v, %v; want a pending request with a record", req, err)
			}
			records[k] = *req.RecordID
			shown[k] = m.scopeForDecision(ctx, records[k])
			if sessions[k], err = m.signInToThePage(ctx, login(k)); err != nil {
				b.Fatalf("sign %s in to the page: %v", login(k), err)
			}
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for k := range decisions {
			wg.Go(func() {
				<-start
				began := time.Now()
				decision, err := m.ApplyPageDecision(ctx, records[k], true, sessions[k], shown[k])
				took := time.Since(began)
				if err != nil || decision.State != "granted" {
					b.Errorf("the decision of %s under %s = %+v, %v; want granted", records[k], login(k), decision, err)
					return
				}
				mu.Lock()
				latencies = append(latencies, took)
				mu.Unlock()
			})
		}
		if revoke {
			wg.Go(func() {
				<-start
				began := time.Now()
				_, err := revoker.RevokePersonSubject(ctx, login(0), pageIssuer, fmt.Sprintf("bench-replaced-%d", iteration), pageAccount(login(0)).Subject, 1)
				took := time.Since(began)
				if err != nil {
					b.Errorf("the revoke of %s: %v", login(0), err)
					return
				}
				mu.Lock()
				revokes = append(revokes, took)
				mu.Unlock()
			})
		}
		close(start)
		wg.Wait()
	}
	reportPercentiles(b, "decision", latencies)
	if revoke {
		reportPercentiles(b, "revoke", revokes)
	}
}

// reportPercentiles reports the 50th, 99th and 100th percentiles of what, in milliseconds.
func reportPercentiles(b *testing.B, what string, latencies []time.Duration) {
	if len(latencies) == 0 {
		b.Errorf("no %s latency was measured", what)
		return
	}
	slices.Sort(latencies)
	for _, percentile := range []int{50, 99, 100} {
		at := min(len(latencies)*percentile/100, len(latencies)-1)
		b.ReportMetric(float64(latencies[at])/float64(time.Millisecond), fmt.Sprintf("%s-p%d-ms", what, percentile))
	}
}
