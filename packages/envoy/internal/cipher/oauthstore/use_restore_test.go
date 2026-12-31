package oauthstore_test

import (
	"slices"
	"strconv"
	"strings"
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
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	batch, err = s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	bad := own
	bad.Session = "another-session"
	wrapper := oauthwire.NumberedUse{Number: 100, Kind: oauthwire.DispatchOwnRecord, Session: bad.Session, Own: &bad, Principals: []string{}, CoveredBy: []int64{}}
	answer = useAnswer(batch, nil)
	answer.BrokerUses = []oauthwire.NumberedUse{wrapper}
	if err := s.ConfirmUses(t.Context(), batch, answer); err == nil || !strings.Contains(err.Error(), "another immutable payload") {
		t.Fatalf("another payload under a stored own number: %v", err)
	}
	var session string
	if err := pool.QueryRow(t.Context(), `select payload->>'session' from oauth_dispatch_own_uses where number=50`).Scan(&session); err != nil || session != own.Session {
		t.Fatalf("original payload=%s %v", session, err)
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
			closed, err := s.PrepareSessionUseRestore(t.Context(), oauthwire.SessionUseRestore{Restore: "the-restore", ID: "restored", Sessions: []string{"sealed", "envoy-only"}, Projects: []string{"ACME"}, RowRulesSince: "on"}, []string{"sealed"})
			if err != nil || !slices.Equal(closed, []string{"envoy-only", "sealed"}) {
				t.Fatalf("off/unknown closure=%v %v", closed, err)
			}
			if number, err := s.RecordUse(t.Context(), numberedUse("new", factsIssued)); err != nil || number <= 0 {
				t.Fatalf("restore allocation=%d %v", number, err)
			}
		})
	}
}

func TestEachPageOfARestoreReadsWhatTheRestoredDatabaseItselfSaid(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		on   *bool
		want []string
	}{
		{"it never said that the rules are on", nil, []string{"sealed-a", "sealed-b"}},
		{"it said that the rules are on", new(true), []string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _ := newStore(t)
			if c.on != nil {
				confirmUsePage(t, s, *c.on)
			}
			closed := []string{}
			for i, session := range []string{"sealed-a", "sealed-b"} {
				page, err := s.PrepareSessionUseRestore(t.Context(), oauthwire.SessionUseRestore{Restore: "two-pages", ID: "page-" + strconv.Itoa(i), Sessions: []string{session}, RowRulesSince: "on"}, []string{session})
				if err != nil {
					t.Fatal(err)
				}
				closed = append(closed, page...)
			}
			if !slices.Equal(closed, c.want) {
				t.Errorf("the two pages closed %q, want %q", closed, c.want)
			}
			unlisted, err := s.PrepareSessionUseRestore(t.Context(), oauthwire.SessionUseRestore{Restore: "two-pages", ID: "page-without-seals", Sessions: []string{"open"}, RowRulesSince: "on"}, nil)
			if err != nil || !slices.Equal(unlisted, []string{"open"}) {
				t.Errorf("a page without a list of sealed sessions closed %q, %v; want its session closed", unlisted, err)
			}
		})
	}
}

func TestTheRestoreCensusPagesEveryKnownSessionBesideTheLastAnswer(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	markOld(t, pool, "marked")
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	partly := useAnswer(batch, nil)
	partly.OwnUses, partly.OwnNewest = []oauthwire.OwnSessionUse{{Number: 5, Kind: oauthwire.OwnUseRecord, Session: "only-dispatch-knew"}}, 5
	partly.SessionsToSeal, partly.BrokerNewest, partly.BrokerComplete = []string{"named-to-seal"}, 10, false
	if err := s.ConfirmUses(t.Context(), batch, partly); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PrepareSessionUseRestore(t.Context(), oauthwire.SessionUseRestore{Restore: "the-restore", ID: "earlier-page", Sessions: []string{"closed"}, Projects: []string{}, RowRulesSince: "last-on"}, []string{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"closed", "marked", "named-to-seal", "only-dispatch-knew"}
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
