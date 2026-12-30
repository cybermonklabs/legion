package oauthstore_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func guardUse(t *testing.T, s *oauthstore.Store, number int64, session string) error {
	t.Helper()
	ctx, err := s.BeginTX(t.Context())
	if err != nil {
		return err
	}
	defer s.Rollback(ctx)
	if err := s.GuardUse(ctx, session, number, true); err != nil {
		return err
	}
	return s.Commit(ctx)
}

func confirmUsePage(t *testing.T, s *oauthstore.Store, on bool) {
	t.Helper()
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmUses(t.Context(), batch, useAnswer(batch, &on)); err != nil {
		t.Fatal(err)
	}
}

func TestCoverageReferencesAlreadyIssuedAuthorityAndCannotBroaden(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	original := numberedUse("covered", factsIssued)
	number, err := s.RecordUse(t.Context(), original)
	if err != nil {
		t.Fatal(err)
	}
	confirmUsePage(t, s, true)
	if err := guardUse(t, s, number, original.Session); err != nil {
		t.Fatal(err)
	}
	narrow := original
	principal := "account:paired-worker"
	narrow.Principal = &principal
	required, err := s.RecordUse(t.Context(), narrow)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.ReadUseAdmission(t.Context(), narrow.Session, required)
	if err != nil || !a.Known {
		t.Fatalf("narrow coverage=%+v %v", a, err)
	}
	if err := guardUse(t, s, required, narrow.Session); err != nil {
		t.Fatal(err)
	}
	var row oauthwire.NumberedUse
	if err := pool.QueryRow(t.Context(), `select payload from oauth_token_facts where kind='issued_with_coverage'`).Scan(&row); err != nil {
		t.Fatal(err)
	}
	if row.UseNumber == nil || *row.UseNumber != required || !slices.Equal(row.CoveredBy, []int64{number}) {
		t.Fatalf("coverage relation=%+v", row)
	}
	for _, refs := range [][]int64{{required}, {row.Number + 1}, {999}, {number, number}} {
		bad := row
		bad.CoveredBy = refs
		if err := s.ValidateUseCoverage(t.Context(), bad); err == nil {
			t.Fatalf("accepted forged refs %v", refs)
		}
	}
	foreign := numberedUse("foreign", factsIssued)
	foreignNumber, err := s.RecordUse(t.Context(), foreign)
	if err != nil {
		t.Fatal(err)
	}
	bad := row
	bad.Number = foreignNumber + 1
	bad.CoveredBy = []int64{foreignNumber}
	if err := s.ValidateUseCoverage(t.Context(), bad); err == nil {
		t.Fatal("accepted foreign session coverage")
	}
	projects := []string{"BETA"}
	narrow.Projects = &projects
	newNumber, err := s.RecordUse(t.Context(), narrow)
	if err != nil {
		t.Fatal(err)
	}
	if err := guardUse(t, s, newNumber, narrow.Session); !errors.Is(err, oauthstore.ErrUseUnconfirmed) {
		t.Fatalf("broadened=%v", err)
	}
}

func TestExactOwnProofAndReceiptsSurviveLostAnswerAndHashClosure(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	projects := []string{"ACME"}
	sum := sha256.Sum256([]byte("closed-later"))
	hash := hex.EncodeToString(sum[:])
	own := oauthwire.OwnSessionUse{Number: 77, Kind: oauthwire.OwnRestoreClosed, SessionSHA256: &hash, Projects: &projects}
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	answer := useAnswer(batch, nil)
	answer.OwnUses = []oauthwire.OwnSessionUse{own}
	answer.OwnNewest = 77
	answer.OwnProjectNewest = 77
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		next, err := s.UseBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(next.Request.HeldOwn, []int64{77}) {
			t.Fatalf("lost receipt=%v", next.Request.HeldOwn)
		}
	}
	proof, err := s.OwnUseProof(t.Context(), []int64{77, 78})
	if err != nil || !proof.Complete || len(proof.Uses) != 1 || proof.Uses[0].SessionSHA256 == nil || *proof.Uses[0].SessionSHA256 != hash || !slices.Equal(proof.NotHeld, []int64{78}) {
		t.Fatalf("proof=%+v %v", proof, err)
	}
	batch, err = s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	answer = useAnswer(batch, nil)
	answer.OwnNewest = 77
	answer.OwnProjectNewest = 77
	answer.ConfirmedOwn = []int64{77}
	answer.MissingOwn = []int64{77, 78}
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	next, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Request.HeldOwn) != 0 || len(next.Request.OwnUses) != 1 || next.Request.OwnUses[0].Number != 77 || !slices.Equal(next.Request.NotHeldOwn, []int64{78}) {
		t.Fatalf("reverse exact proof=%+v", next.Request)
	}
	for _, session := range []string{"closed-later", "unrelated"} {
		number, err := s.RecordUse(t.Context(), numberedUse(session, factsIssued))
		if err != nil {
			t.Fatal(err)
		}
		a, err := s.ReadUseAdmission(t.Context(), session, number)
		if err != nil || a.Sealed != (session == "closed-later") {
			t.Fatalf("hash closure %s=%+v %v", session, a, err)
		}
	}
	var wrappers int
	if err := pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where kind='dispatch_own' and own->>'number'='77' and session=''`).Scan(&wrappers); err != nil || wrappers != 1 {
		t.Fatalf("hash wrapper=%d %v", wrappers, err)
	}
}

func TestFinalFactsLockOrdersSealAfterFallbackCommit(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	number, err := s.RecordUse(t.Context(), numberedUse("seal-race", factsIssued))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := s.GuardUse(oauthstore.WithTx(t.Context(), tx), "seal-race", number, true); err != nil {
		t.Fatal(err)
	}
	batch := oauthstore.UseBatch{Request: oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{}, MissingOwn: []int64{}, HeldOwn: []int64{}, OwnUses: []oauthwire.OwnSessionUse{}, NotHeldOwn: []int64{}}}
	answer := useAnswer(batch, nil)
	answer.SessionsToSeal = []string{"seal-race"}
	done := make(chan error, 1)
	go func() { done <- s.ConfirmUses(t.Context(), batch, answer) }()
	storetest.AwaitLockWaiters(t, pool, tx, 1)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "seal after fallback", done); err != nil {
		t.Fatal(err)
	}
	var ordered bool
	if err := pool.QueryRow(t.Context(), `select (select min(number) from oauth_token_facts where kind='issued_without_yes') < (select min(number) from oauth_token_facts where kind='sealed')`).Scan(&ordered); err != nil || !ordered {
		t.Fatalf("seal preceded fallback=%t %v", ordered, err)
	}
}

func TestUseCostCountsOffDeadlineAndLatencyForSameUseOnly(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for _, number := range []int64{1, 2} {
		if err := s.RecordUseCost(t.Context(), oauthstore.UseAdmission{Number: number, Sealed: true, Project: true}, at); err != nil {
			t.Fatal(err)
		}
		if err := s.IssueUseCost(t.Context(), number, at); err != nil {
			t.Fatal(err)
		}
	}
	before, err := s.MeasureUseCosts(t.Context(), at.Add(time.Second))
	if err != nil || len(before) != 0 {
		t.Fatalf("early metric=%+v %v", before, err)
	}
	due, err := s.MeasureUseCosts(t.Context(), at.Add(2*time.Second))
	if err != nil || len(due) != 2 || !due[0].Count || due[0].Refused {
		t.Fatalf("off count=%+v %v", due, err)
	}
	if err := s.ConfirmUseCosts(t.Context(), []int64{2}, at.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	confirmed, err := s.MeasureUseCosts(t.Context(), at.Add(10*time.Second))
	if err != nil || len(confirmed) != 1 || confirmed[0].Latency == nil || *confirmed[0].Latency != 3*time.Second {
		t.Fatalf("same-use latency=%+v %v", confirmed, err)
	}
}

func TestOperatorRestoreUsesDispatchSealsAndExactIdempotentPages(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	input := oauthwire.SessionUseRestore{ID: "restore-page-1", Sessions: []string{"ended", "envoy-only"}, Projects: []string{"ACME"}, RowRulesSince: "restored-on"}
	confirmUsePage(t, s, true)
	closed, err := s.PrepareSessionUseRestore(t.Context(), input, []string{"ended"})
	if err != nil || !slices.Equal(closed, []string{"envoy-only"}) {
		t.Fatalf("restore=%v %v", closed, err)
	}
	again, err := s.PrepareSessionUseRestore(t.Context(), input, []string{"ended"})
	if err != nil || !slices.Equal(again, closed) {
		t.Fatalf("idempotence=%v %v", again, err)
	}
	input.Projects = []string{"BETA"}
	if _, err := s.PrepareSessionUseRestore(t.Context(), input, []string{"ended"}); err == nil {
		t.Fatal("changed restore ID input was accepted")
	}
}
