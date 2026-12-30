package oauthstore_test

import (
	"errors"
	"strconv"
	"testing"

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
