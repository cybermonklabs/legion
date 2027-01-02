//go:build testhooks

package apitest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type DpopProof struct {
	JTI string
	HTU string
}

func DpopProofOf(t *testing.T, sending *http.Request) (DpopProof, bool) {
	t.Helper()
	header := sending.Header.Get("DPoP")
	if scheme, _, _ := strings.Cut(sending.Header.Get("Authorization"), " "); header == "" || !strings.EqualFold(scheme, "DPoP") {
		return DpopProof{}, false
	}
	parts := strings.Split(header, ".")
	if len(parts) != 3 {
		t.Fatalf("the DPoP header is no compact JWT: %q", header)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode the DPoP proof's claims: %v", err)
	}
	var claims struct {
		JTI string `json:"jti"`
		HTU string `json:"htu"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.JTI == "" {
		t.Fatalf("read the DPoP proof's claims %s: %v", payload, err)
	}
	return DpopProof{JTI: claims.JTI, HTU: claims.HTU}, true
}

func DpopProofRows(t *testing.T, database *store.Store) map[DpopProof]bool {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select jti, htu from dpop_proofs`)
	if err != nil {
		t.Fatalf("read dpop_proofs: %v", err)
	}
	proofs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (DpopProof, error) {
		var proof DpopProof
		return proof, row.Scan(&proof.JTI, &proof.HTU)
	})
	if err != nil {
		t.Fatalf("read dpop_proofs: %v", err)
	}
	held := make(map[DpopProof]bool, len(proofs))
	for _, proof := range proofs {
		held[proof] = true
	}
	return held
}

func SessionOwnerRows(t *testing.T, database *store.Store) map[string]bool {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select session_id || ' ' || login from session_owners`)
	if err != nil {
		t.Fatalf("read session_owners: %v", err)
	}
	ties, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read session_owners: %v", err)
	}
	held := make(map[string]bool, len(ties))
	for _, tie := range ties {
		held[tie] = true
	}
	return held
}

// AgentSessionRows is each row of agent_sessions as a digest, by its session.
func AgentSessionRows(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select id, md5(s::text) from agent_sessions s`)
	if err != nil {
		t.Fatalf("read agent_sessions: %v", err)
	}
	held := map[string]string{}
	var id, row string
	if _, err := pgx.ForEachRow(rows, []any{&id, &row}, func() error { held[id] = row; return nil }); err != nil {
		t.Fatalf("read agent_sessions: %v", err)
	}
	return held
}

// AllowTheUseOf takes agent_sessions out of both fingerprints where no row but writer's changed: Dispatch records the use
// of a request's own session before it judges the request, so a refused request keeps that record.
func AllowTheUseOf(writer string, before, after, sessionsBefore, sessionsAfter map[string]string) {
	ofWriter := func(id, _ string) bool { return id == writer }
	othersBefore, othersAfter := maps.Clone(sessionsBefore), maps.Clone(sessionsAfter)
	maps.DeleteFunc(othersBefore, ofWriter)
	maps.DeleteFunc(othersAfter, ofWriter)
	if maps.Equal(othersBefore, othersAfter) {
		delete(before, "agent_sessions")
		delete(after, "agent_sessions")
	}
}

func RefusedWriteProblems(before, after map[string]string, proofsBefore, proofsAfter map[DpopProof]bool, ownersBefore, ownersAfter map[string]bool, proof DpopProof, carried bool, wantTie string) []string {
	var problems []string
	for _, table := range slices.Sorted(maps.Keys(after)) {
		if table != "dpop_proofs" && table != "session_owners" && before[table] != after[table] {
			problems = append(problems, "changed table "+table)
		}
	}
	var added []DpopProof
	for held := range proofsAfter {
		if !proofsBefore[held] {
			added = append(added, held)
		}
	}
	for held := range proofsBefore {
		if !proofsAfter[held] {
			problems = append(problems, fmt.Sprintf("removed the proof %+v from dpop_proofs", held))
		}
	}
	var tied []string
	for tie := range ownersAfter {
		if !ownersBefore[tie] {
			tied = append(tied, tie)
		}
	}
	for tie := range ownersBefore {
		if !ownersAfter[tie] {
			problems = append(problems, fmt.Sprintf("removed the tie %q from session_owners", tie))
		}
	}
	switch {
	case wantTie == "" && len(tied) != 0:
		problems = append(problems, fmt.Sprintf("added %v to session_owners for a request whose token ties no session", tied))
	case len(tied) > 1 || (len(tied) == 1 && tied[0] != wantTie):
		problems = append(problems, fmt.Sprintf("added %v to session_owners, want at most this request's session's tie %q", tied, wantTie))
	}
	rowsBefore, beforeRead := fingerprintRows(before["session_owners"])
	rowsAfter, afterRead := fingerprintRows(after["session_owners"])
	switch {
	case !beforeRead || !afterRead:
		problems = append(problems, fmt.Sprintf("could not read session_owners' row count from the fingerprints %q and %q", before["session_owners"], after["session_owners"]))
	case rowsAfter-rowsBefore != len(tied):
		problems = append(problems, fmt.Sprintf("session_owners went from %d to %d rows for %d new ties %v: a row repeats a tie it held already", rowsBefore, rowsAfter, len(tied), tied))
	}
	switch {
	case carried && (len(added) != 1 || added[0] != proof):
		problems = append(problems, fmt.Sprintf("added %v to dpop_proofs, want exactly this request's proof %+v", added, proof))
	case !carried && len(added) != 0:
		problems = append(problems, fmt.Sprintf("added %v to dpop_proofs for a request that carried no proof", added))
	}
	return problems
}

func fingerprintRows(fingerprint string) (int, bool) {
	count, _, found := strings.Cut(fingerprint, ":")
	if !found {
		return 0, false
	}
	rows, err := strconv.Atoi(count)
	return rows, err == nil
}
