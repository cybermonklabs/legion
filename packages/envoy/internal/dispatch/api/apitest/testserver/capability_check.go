//go:build testhooks

package testserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	apiMoveAccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

var sessionMoveStatement = sync.OnceValue(func() string {
	var sent statementRecorder
	_, _ = core.CurrentSessionMoveForTest(context.Background(), &sent, "")
	return apitest.NormalizedStatement(sent.sql)
})

var sessionTieLocks = sync.OnceValue(func() []recordedStatement {
	var sent statementRecorder
	_ = access.LockSessionTieForTest(context.Background(), &sent, recordedSession, recordedPerson)
	return sent.batch
})

var liftedPrepares = sync.OnceValue(func() []string {
	statements := make([]string, 0, len(advisorystore.LiftedPrepareStatementsForTest))
	for _, statement := range advisorystore.LiftedPrepareStatementsForTest {
		statements = append(statements, apitest.NormalizedStatement(statement))
	}
	return statements
})

const recordedSession, recordedPerson = "recorded session", "recorded person"

type recordedStatement struct {
	sql  string
	args []any
}

type statementRecorder struct {
	sql   string
	batch []recordedStatement
}

func (sent *statementRecorder) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	sent.sql = sql
	return nil, pgx.ErrNoRows
}

func (sent *statementRecorder) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	sent.sql = sql
	return *core.NewRefusedRowForTest(core.RefusedRowFieldsForTest{Err: pgx.ErrNoRows})
}

func (sent *statementRecorder) SendBatch(_ context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		sent.batch = append(sent.batch, recordedStatement{apitest.NormalizedStatement(queued.SQL), queued.Arguments})
	}
	return apitest.ErrorBatch{Err: pgx.ErrNoRows}
}

type capabilityCaller struct {
	person, session, tokenHash, tokenTable string
	proofID, proofTarget                   string
	cookie, pod, recordPerson, tieSession  bool
}

func capabilityRequestCaller(t *testing.T, rig *BrokerTokenRig, database *store.Store, request *http.Request) capabilityCaller {
	t.Helper()
	caller := capabilityCaller{}
	scheme, token, _ := strings.Cut(request.Header.Get("Authorization"), " ")
	switch {
	case strings.EqualFold(scheme, "DPoP"):
		form := url.Values{"token": {token}}
		query := httptest.NewRequest(http.MethodPost, ciphertoken.IntrospectPath, strings.NewReader(form.Encode()))
		query.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response := httptest.NewRecorder()
		rig.Broker.Server.Config.Handler.ServeHTTP(response, query)
		var answer ciphertoken.Introspection
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &answer) != nil || !answer.Active {
			t.Fatalf("read the actual capability credential's broker identity: %d %s", response.Code, response.Body)
		}
		caller.person, caller.session, caller.pod = answer.Person, answer.Session, answer.PersonPod
		caller.tieSession = answer.Person != "" && answer.ProjectScope != ciphertoken.ProjectScopeResults
		parts := strings.Split(request.Header.Get("DPoP"), ".")
		if len(parts) != 3 {
			t.Fatal("the capability request has no readable DPoP claims")
		}
		claims, err := base64.RawURLEncoding.DecodeString(parts[1])
		var proof struct {
			ID     string `json:"jti"`
			Target string `json:"htu"`
		}
		if err != nil || json.Unmarshal(claims, &proof) != nil || proof.ID == "" || proof.Target == "" {
			t.Fatal("the capability request has no DPoP proof identity or target")
		}
		caller.proofID, caller.proofTarget = proof.ID, proof.Target
	case strings.EqualFold(scheme, "Bearer"):
		if !strings.HasPrefix(token, apiMoveAccess.PersonalAgentTokenPrefix) {
			break
		}
		hash := sha256.Sum256([]byte(token))
		rows, err := database.Pool.Query(t.Context(), `
			select owner, 'agent_tokens' from agent_tokens where token_hash = $1
			union all
			select owner, 'agent_read_tokens' from agent_read_tokens where token_hash = $1`, hash[:])
		if err != nil {
			t.Fatalf("read the actual capability credential's owner: %v", err)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			count++
			if err := rows.Scan(&caller.person, &caller.tokenTable); err != nil {
				t.Fatalf("read the actual capability credential's row: %v", err)
			}
		}
		if err := rows.Err(); err != nil || count != 1 {
			t.Fatalf("the actual capability credential has %d owner rows (%v), want one", count, err)
		}
		caller.tokenHash = string(hash[:])
	default:
		switch configured := api.ServerDepsForTest(rig.Served).Identity.(type) {
		case identity.CookieIdentity:
			session, ok := auth.SessionFromRequest(request, configured.SigningKey)
			if !ok || configured.Sessions == nil || configured.Membership != nil || configured.RecordRequest != nil || configured.Principals != nil {
				t.Fatal("the capability proof requires the configured cookie session-only resolution")
			}
			caller.person, caller.cookie = session.Login, true
		case identity.HeaderIdentity:
			if configured.People == nil {
				t.Fatal("the capability proof requires the configured header person recorder")
			}
			if caller.person = strings.ToLower(strings.TrimSpace(request.Header.Get(identity.UserHeader))); caller.person == "" {
				t.Fatal("the capability proof requires a header login on a HeaderIdentity server")
			}
			caller.recordPerson = true
		default:
			t.Fatalf("the capability proof does not account for configured identity %T", configured)
		}
	}
	return caller
}

func (caller capabilityCaller) permits(statement storetest.SentStatement) bool {
	bound := func(index int, want string) bool {
		got, ok := statement.Text(index)
		return ok && want != "" && got == want
	}
	sql := apitest.NormalizedStatement(statement.SQL)
	switch {
	case sql == apitest.CallerSessionStatement:
		return caller.cookie && bound(0, caller.person)
	case sql == sessionMoveStatement():
		return caller.pod && bound(0, caller.session)
	case sql == apitest.CallerProofStatement:
		return bound(0, caller.proofID) && bound(1, caller.proofTarget)
	case sql == apitest.CallerTokenStatement || caller.tokenTable != "" && sql == apitest.NormalizedStatement("update "+caller.tokenTable+" "+core.AgentTokenUseForTest):
		hash, ok := statement.Text(0)
		return ok && caller.tokenHash != "" && (hash == caller.tokenHash || hash == fmt.Sprintf("\\x%x", caller.tokenHash))
	case apitest.PersonRecordStatement.MatchString(statement.SQL):
		return caller.recordPerson && bound(0, caller.person)
	default:
		return false
	}
}

func (caller capabilityCaller) markSessionUse(statements []apitest.RequestTraceStatement, sent []storetest.SentStatement) {
	begin := apitest.NormalizedStatement(core.SessionUseBeginForTest)
	first := apitest.CheckBegins(statements)
	if caller.session == "" || first < 0 || apitest.NormalizedStatement(statements[first].Sql) != begin {
		return
	}
	limit, known, record := store.SessionUseStatementsForTest()
	recorded, previous := false, ""
	for i := first; i < len(statements); i++ {
		sql := apitest.NormalizedStatement(statements[i].Sql)
		completesTheSameText := sql == previous
		if statements[i].Connection != statements[first].Connection || statements[i].Failed || !statements[i].Traced && !completesTheSameText {
			return
		}
		previous = sql
		switch sql {
		case begin, apitest.NormalizedStatement(limit):
		case apitest.NormalizedStatement(known), apitest.NormalizedStatement(record):
			if session, ok := sent[i].Text(0); !ok || session != caller.session {
				return
			}
			recorded = recorded || sql == apitest.NormalizedStatement(record)
		case "commit":
			if !recorded {
				return
			}
			for j := first; j <= i; j++ {
				statements[j].CallerResolution, statements[j].CallerTransaction, statements[j].Traced = true, true, true
			}
			return
		default:
			return
		}
	}
}

func (caller capabilityCaller) markSessionTie(statements []apitest.RequestTraceStatement, sent []storetest.SentStatement) {
	if !caller.tieSession || caller.session == "" || caller.person == "" {
		return
	}
	expected := slices.Concat(
		[]recordedStatement{{sql: "begin isolation level read committed"}},
		sessionTieLocks(),
		[]recordedStatement{{apitest.SessionTieWriteStatement, []any{recordedSession, recordedPerson}}, {sql: "commit"}},
	)
	i := apitest.CheckBegins(statements)
	if i < 0 {
		return
	}
	connection := statements[i].Connection
	var tie, prepares []int
	next := i
	for k, want := range expected {
		for k == 1 && next < len(statements) && statements[next].Connection == connection && !statements[next].Failed &&
			slices.Contains(liftedPrepares(), apitest.NormalizedStatement(statements[next].Sql)) {
			prepares = append(prepares, next)
			next++
		}
		if next >= len(statements) {
			return
		}
		statement := statements[next]
		before, after := byte('T'), byte('T')
		if k == 0 {
			before = 'I'
		} else if k == len(expected)-1 {
			after = 'I'
		}
		if apitest.NormalizedStatement(statement.Sql) != want.sql || statement.Connection != connection ||
			!statement.Traced || statement.Failed || statement.Before != before || statement.After != after {
			return
		}
		for index, argument := range want.args {
			var value string
			switch argument {
			case recordedSession:
				value = caller.session
			case recordedPerson:
				value = caller.person
			default:
				continue
			}
			if bound, ok := sent[next].Text(index); !ok || bound != value {
				return
			}
		}
		tie = append(tie, next)
		next++
	}
	for _, index := range slices.Concat(tie, prepares) {
		statements[index].CallerResolution = true
		statements[index].CallerTransaction = true
	}
	for _, index := range prepares {
		statements[index].LiftedPrepare = true
	}
}
