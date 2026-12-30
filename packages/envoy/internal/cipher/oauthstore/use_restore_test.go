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
		answer.MissingOwn = []int64{900}
		if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
			t.Fatal(err)
		}
		next, err := s.UseBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if held := next.Request.OwnUses; len(held) != 1 || held[0].Number != 900 || *held[0].SessionSHA256 != hash || !slices.Equal(*held[0].Projects, projects) {
			t.Fatalf("closure replay=%+v", held)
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
	answer.MissingOwn = []int64{90}
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	next, err := s.UseBatch(t.Context())
	if err != nil || len(next.Request.OwnUses) != 0 || len(next.Request.NotHeldOwn) != 0 {
		t.Fatalf("incomplete negative=%+v %v", next.Request, err)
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

func TestTheRestoreCensusPagesEveryKnownSessionBesideTheLastAnswer(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	markOld(t, pool, "marked")
	if _, err := s.PrepareSessionUseRestore(t.Context(), oauthwire.SessionUseRestore{ID: "earlier-page", Sessions: []string{"closed"}, Projects: []string{}, RowRulesSince: "last-on"}, []string{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"closed", "marked"}
	for i := range oauthwire.MaxNumberedUses {
		session := "used-" + strconv.Itoa(1000+i)
		if _, err := s.RecordUse(t.Context(), numberedUse(session, factsIssued)); err != nil {
			t.Fatal(err)
		}
		want = append(want, session)
	}
	first, err := s.ReadSessionUseRestoreState(t.Context(), "")
	if err != nil || first.Complete || len(first.Sessions) != oauthwire.MaxNumberedUses {
		t.Fatalf("first census page holds %d sessions, complete=%t, %v", len(first.Sessions), first.Complete, err)
	}
	if first.EffectiveOn == nil || !*first.EffectiveOn || first.RowRulesSince == nil || *first.RowRulesSince != "last-on" {
		t.Fatalf("the census names the last answer %+v", first)
	}
	last, err := s.ReadSessionUseRestoreState(t.Context(), first.Next)
	if err != nil || !last.Complete {
		t.Fatalf("last census page complete=%t, %v", last.Complete, err)
	}
	if got := slices.Concat(first.Sessions, last.Sessions); !slices.Equal(got, want) {
		t.Fatalf("the census pages name %d sessions, want each of %d once in order", len(got), len(want))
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
