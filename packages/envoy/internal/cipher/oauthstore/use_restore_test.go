package oauthstore_test

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestOriginalReplayRejectsPayloadMismatchAndKeepsAllStateAtomic(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	projects := []string{"ACME"}
	person := "ada@example.com"
	own := oauthwire.OwnSessionUse{Number: 50, Kind: oauthwire.OwnUseRecord, Session: "own-original", Person: &person, Projects: &projects}
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	answer := useAnswer(batch, nil)
	answer.OwnUses = []oauthwire.OwnSessionUse{own}
	answer.OwnNewest = 50
	answer.OwnProjectNewest = 50
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	batch, err = s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	bad := own
	bad.Session = "another-session"
	answer = useAnswer(batch, nil)
	answer.OwnUses = []oauthwire.OwnSessionUse{bad}
	answer.OwnNewest = 50
	batch.Request.MissingOwn = []int64{50}
	if err := s.ConfirmUses(t.Context(), batch, answer); err == nil {
		t.Fatal("immutable own number was rewritten")
	}
	var session string
	if err := pool.QueryRow(t.Context(), `select payload->>'session' from oauth_dispatch_own_uses where number=50`).Scan(&session); err != nil || session != own.Session {
		t.Fatalf("original payload=%s %v", session, err)
	}
}

func TestOwnClosureReplaysTwiceUnderOriginalHashAndNeverMatchesAnotherName(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	projects := []string{"ACME", "BETA"}
	sum := sha256.Sum256([]byte("closed"))
	hash := hex.EncodeToString(sum[:])
	own := oauthwire.OwnSessionUse{Number: 900, Kind: oauthwire.OwnRestoreClosed, SessionSHA256: &hash, Projects: &projects}
	for range 2 {
		batch, err := s.UseBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		answer := useAnswer(batch, nil)
		answer.OwnNewest = 900
		answer.OwnProjectNewest = 900
		if batch.Request.OwnNewest == 0 {
			answer.OwnUses = []oauthwire.OwnSessionUse{own}
		}
		if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
			t.Fatal(err)
		}
		proof, err := s.OwnUseProof(t.Context(), []int64{900})
		if err != nil || len(proof.Uses) != 1 || proof.Uses[0].Number != 900 || *proof.Uses[0].SessionSHA256 != hash || !slices.Equal(*proof.Uses[0].Projects, projects) {
			t.Fatalf("closure replay=%+v %v", proof, err)
		}
	}
	for _, name := range []string{"closed", "another"} {
		number, err := s.RecordUse(t.Context(), numberedUse(name, factsIssued))
		if err != nil {
			t.Fatal(err)
		}
		a, err := s.ReadUseAdmission(t.Context(), name, number)
		if err != nil || a.Sealed != (name == "closed") {
			t.Fatalf("later name=%s sealed=%t %v", name, a.Sealed, err)
		}
	}
}

func TestIncompleteBothStreamReplayNeverGivesExactNegativeProof(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	answer := useAnswer(batch, nil)
	answer.OwnNewest = 100
	answer.OwnComplete = false
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	proof, err := s.OwnUseProof(t.Context(), []int64{90})
	if err != nil || proof.Complete || len(proof.NotHeld) != 0 {
		t.Fatalf("incomplete negative=%+v %v", proof, err)
	}
}

func TestRestoredOffAndUnknownCloseEveryOperatorNameIncludingSealed(t *testing.T) {
	t.Parallel()
	for _, known := range []bool{false, true} {
		t.Run(map[bool]string{false: "unknown", true: "off"}[known], func(t *testing.T) {
			s, _ := newStore(t)
			if known {
				confirmUsePage(t, s, false)
			}
			closed, err := s.PrepareSessionUseRestore(t.Context(), oauthwire.SessionUseRestore{ID: "restored", Sessions: []string{"sealed", "envoy-only"}, Projects: []string{"ACME"}, RowRulesSince: "on"}, []string{"sealed"})
			if err != nil || !slices.Equal(closed, []string{"envoy-only", "sealed"}) {
				t.Fatalf("off/unknown closure=%v %v", closed, err)
			}
			if number, err := s.RecordUse(t.Context(), numberedUse("new", factsIssued)); err != nil || number <= 0 {
				t.Fatalf("restore allocation=%d %v", number, err)
			}
		})
	}
}

func TestPartialOutboundPageNeverCarriesExactNegativeOwnProof(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	answer := useAnswer(batch, nil)
	answer.MissingOwn = []int64{90}
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	for i := range 501 {
		if _, err := s.RecordUse(t.Context(), numberedUse("proof-page-"+strconv.Itoa(i), factsIssued)); err != nil {
			t.Fatal(err)
		}
	}
	batch, err = s.UseBatch(t.Context())
	if err != nil || len(batch.Request.Uses) != 500 || len(batch.Request.NotHeldOwn) != 0 {
		t.Fatalf("partial outbound negative proof=%+v %v", batch.Request, err)
	}
}
