package oauthstore_test

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

type closing func(t *testing.T, s *oauthstore.Store)

func answering(change func(*oauthwire.UseConfirmation)) closing {
	return func(t *testing.T, s *oauthstore.Store) {
		t.Helper()
		batch, err := s.UseBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		on := true
		answer := useAnswer(batch, &on)
		change(&answer)
		if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
			t.Fatal(err)
		}
	}
}

func closedByDispatch(number int64, session, digest string, named ...string) closing {
	projects := append([]string{}, named...)
	own := oauthwire.OwnSessionUse{Number: number, Kind: oauthwire.OwnRestoreClosed, Session: session, Projects: &projects}
	if digest != "" {
		own.SessionSHA256 = &digest
	}
	return answering(func(a *oauthwire.UseConfirmation) { a.OwnUses, a.OwnNewest = []oauthwire.OwnSessionUse{own}, number })
}

func closedBeforeTheRestore(session string, each ...[]string) closing {
	var rows []oauthwire.NumberedUse
	for i := range each {
		rows = append(rows, oauthwire.NumberedUse{Number: int64(5 + i), Kind: oauthwire.RestoreClosedRecord, Session: session, TokenUse: oauthwire.TokenUse{Projects: &each[i]}, Principals: []string{}, CoveredBy: []int64{}})
	}
	return answering(func(a *oauthwire.UseConfirmation) { a.BrokerUses, a.BrokerNewest = rows, rows[len(rows)-1].Number })
}

func closedByOperator(restore, session string, projects ...string) closing {
	return func(t *testing.T, s *oauthstore.Store) {
		t.Helper()
		input := oauthwire.SessionUseRestore{Restore: restore, ID: restore, Sessions: []string{session}, Projects: projects, RowRulesSince: "on", All: true}
		if _, err := s.PrepareSessionUseRestore(t.Context(), input, nil); err != nil {
			t.Fatal(err)
		}
	}
}

func closureRows(t *testing.T, pool *pgxpool.Pool, session string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select array_to_string(projects,' ') from oauth_token_facts where kind='restore_closed' and session=$1 order by number`, session)
	if err != nil {
		t.Fatal(err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return projects
}

func TestEachClosureOfASessionReachesDispatchWithTheProjectsOfAll(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256([]byte("closed"))
	digest := hex.EncodeToString(sum[:])
	for _, c := range []struct {
		name   string
		closed []closing
		rows   []string
	}{
		{"no project, by its name", []closing{closedByDispatch(5, "closed", "")}, []string{""}},
		{"no project, by its digest", []closing{closedByDispatch(5, "", digest)}, []string{}},
		{"no project, by the operator", []closing{closedByOperator("first", "closed")}, []string{""}},
		{"a second restore for more projects", []closing{closedByOperator("first", "closed", "A"), closedByOperator("second", "closed", "A", "B")}, []string{"A", "A B"}},
		{"a second restore for other projects", []closing{closedByOperator("first", "closed", "A"), closedByOperator("second", "closed", "B")}, []string{"A", "A B"}},
		{"a second restore for the same project", []closing{closedByOperator("first", "closed", "A"), closedByOperator("second", "closed", "A")}, []string{"A"}},
		{"a digest that the operator then names", []closing{closedByDispatch(5, "", digest, "A"), closedByOperator("first", "closed", "A")}, []string{"A"}},
		{"a digest that Dispatch then names", []closing{closedByDispatch(5, "", digest, "A"), closedByDispatch(6, "closed", "", "B")}, []string{"A B"}},
		{"a name whose digest then brings a project", []closing{closedByDispatch(5, "closed", "", "A"), closedByDispatch(6, "", digest, "B")}, []string{"A", "A B"}},
		{"the broker's own row, sent back", []closing{closedBeforeTheRestore("closed", []string{"A"})}, []string{"A"}},
		{"the broker's own rows, sent back", []closing{closedBeforeTheRestore("closed", []string{"A"}, []string{"A", "B"})}, []string{"A", "A B"}},
		{"the broker's own row, sent back before a second restore", []closing{closedBeforeTheRestore("closed", []string{"A"}), closedByOperator("second", "closed", "B")}, []string{"A", "A B"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, pool := newStore(t)
			for _, closes := range c.closed {
				closes(t, s)
				for range 3 {
					confirmUsePage(t, s, true)
				}
			}
			if rows := closureRows(t, pool, "closed"); !slices.Equal(rows, c.rows) {
				t.Errorf("the record closes the session for %q, want %q", rows, c.rows)
			}
			var kept string
			if err := pool.QueryRow(t.Context(), `select array_to_string(projects,' ') from oauth_restore_closures where session_sha256=sha256('closed')`).Scan(&kept); err != nil {
				t.Fatal(err)
			}
			if len(c.rows) != 0 && kept != c.rows[len(c.rows)-1] {
				t.Errorf("the broker keeps the closure for %q and its last row says %q", kept, c.rows[len(c.rows)-1])
			}
			number, err := s.RecordUse(t.Context(), numberedUse("closed", factsIssued))
			if err != nil {
				t.Fatal(err)
			}
			if a, err := s.ReadUseAdmission(t.Context(), "closed", number); err != nil || !a.Sealed || a.Known {
				t.Errorf("a new use of the closed session: %+v, %v; want it unknown in a sealed session", a, err)
			}
			var unsent int
			if err := pool.QueryRow(t.Context(), `select count(*) from oauth_restore_closures where session<>'' and broker_number is null`).Scan(&unsent); err != nil || unsent != 0 {
				t.Errorf("%d closures have no row of the record, %v", unsent, err)
			}
		})
	}
}
