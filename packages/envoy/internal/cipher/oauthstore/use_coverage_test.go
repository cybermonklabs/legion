package oauthstore_test

import (
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestAnUnsettledRowOfDispatchSealsItsSessionAndGivesItNothing(t *testing.T) {
	t.Parallel()
	for _, unresolved := range []bool{false, true} {
		t.Run("unresolved "+strconv.FormatBool(unresolved), func(t *testing.T) {
			t.Parallel()
			s, pool := newStore(t)
			first := numberedUse("unsettled", factsIssued)
			confirmed, err := s.RecordUse(t.Context(), first)
			if err != nil {
				t.Fatal(err)
			}
			batch, err := s.UseBatch(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			on, projects := true, []string{"BETA"}
			answer := useAnswer(batch, &on)
			answer.OwnUses, answer.OwnNewest = []oauthwire.OwnSessionUse{{Number: 5, Kind: oauthwire.OwnUseRecord, Session: "unsettled", Person: first.Person, Projects: &projects, Unresolved: unresolved}}, 5
			if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
				t.Fatal(err)
			}
			if err := guardUse(t, s, confirmed, "unsettled"); err != nil {
				t.Fatal(err)
			}
			wanted := numberedUse("unsettled", factsIssued)
			wanted.Projects = &projects
			number, err := s.RecordUse(t.Context(), wanted)
			if err != nil {
				t.Fatal(err)
			}
			a, err := s.ReadUseAdmission(t.Context(), "unsettled", number)
			if err != nil || !a.Sealed || a.Known == unresolved || a.Project != unresolved {
				t.Fatalf("a use of the project that Dispatch's row alone names: %+v, %v; want it known %t in a sealed session", a, err, !unresolved)
			}
			var own int64
			if err := pool.QueryRow(t.Context(), `select number from oauth_token_facts where kind='dispatch_own'`).Scan(&own); err != nil {
				t.Fatal(err)
			}
			attestation := oauthwire.NumberedUse{Number: number + 1, Kind: oauthwire.IssuedWithCoverage, Session: "unsettled", UseNumber: &number, CoveredBy: []int64{confirmed, own}}
			if err := s.ValidateUseCoverage(t.Context(), attestation); (err != nil) != unresolved {
				t.Errorf("an attestation that names Dispatch's row: %v, want it refused %t", err, unresolved)
			}
			if err := guardUse(t, s, number, "unsettled"); errors.Is(err, oauthstore.ErrUseUnconfirmed) != unresolved || !unresolved && err != nil {
				t.Errorf("the guard with the row rules on: %v, want it refused %t", err, unresolved)
			}
		})
	}
}

func sendsWholeRecord(t *testing.T, s *oauthstore.Store) {
	t.Helper()
	for {
		batch, err := s.UseBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(batch.Request)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := oauthwire.DecodeNumberedUses(raw); err != nil {
			t.Fatalf("Dispatch cannot read the message after %d: %v", batch.Request.After, err)
		}
		if len(batch.Request.Uses) == 0 {
			return
		}
		on := true
		if err := s.ConfirmUses(t.Context(), batch, useAnswer(batch, &on)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWhatDispatchConfirmedIsNotNewWhetherOrNotItWasIssued(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	if _, err := s.RecordUse(t.Context(), numberedUse("confirmed", factsIssued)); err != nil {
		t.Fatal(err)
	}
	unknown := numberedUse("confirmed", factsIssued)
	unknown.Projects = nil
	if _, err := s.RecordUse(t.Context(), unknown); err != nil {
		t.Fatal(err)
	}
	confirmUsePage(t, s, true)
	paired, earlier := "account:paired-worker", factsIssued.Add(-time.Second)
	same := numberedUse("confirmed", factsIssued)
	same.Principal = &paired
	older := unknown
	older.FirstTokenAt = &earlier
	other := unknown
	other.Principal = &paired
	for _, c := range []struct {
		name string
		use  oauthwire.NumberedUse
		new  bool
	}{
		{"another account with the confirmed person and project", same, false},
		{"the use of unknown projects with an earlier time", older, false},
		{"another account with unknown projects", other, true},
	} {
		number, err := s.RecordUse(t.Context(), c.use)
		if err != nil {
			t.Fatal(err)
		}
		if err := guardUse(t, s, number, "confirmed"); errors.Is(err, oauthstore.ErrUseUnconfirmed) != c.new || !c.new && err != nil {
			t.Errorf("%s: %v, want it refused as new %t", c.name, err, c.new)
		}
	}
	sendsWholeRecord(t, s)
}
