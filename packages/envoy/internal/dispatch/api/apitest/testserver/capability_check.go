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
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var sessionMoveStatement = sync.OnceValue(func() string {
	var sent statementRecorder
	_, _ = core.CurrentSessionMoveForTest(context.Background(), &sent, "")
	return apitest.NormalizedStatement(sent.sql)
})

type statementRecorder struct{ sql string }

func (sent *statementRecorder) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	sent.sql = sql
	return nil, pgx.ErrNoRows
}

func (sent *statementRecorder) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	sent.sql = sql
	return *core.NewRefusedRowForTest(core.RefusedRowFieldsForTest{Err: pgx.ErrNoRows})
}

func (*statementRecorder) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return apitest.ErrorBatch{Err: pgx.ErrNoRows}
}

type capabilityCaller struct {
	person, session, tokenHash, tokenTable string
	proofID, proofTarget                   string
	borrowingProject                       string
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
		if answer.ProjectScope == ciphertoken.ProjectScopeDelegated && answer.Act != nil {
			if project, daemon := strings.CutPrefix(answer.Act.Subject, ciphertoken.LegionDaemonSessionPrefix); daemon {
				caller.borrowingProject = project
			}
		}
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
		if !strings.HasPrefix(token, api.PersonalAgentTokenPrefix) {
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
	case sql == apitest.FenceReadStatement:
		return bound(0, caller.borrowingProject)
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

func (caller capabilityCaller) markCallerStatements(statements []apitest.RequestTraceStatement, sent []storetest.SentStatement) {
	begun, fenceRead := apitest.CheckBegins(statements), false
	for i := range statements {
		statements[i].CallerResolution = caller.permits(sent[i])
		if apitest.NormalizedStatement(statements[i].Sql) == apitest.FenceReadStatement {
			statements[i].CallerResolution = statements[i].CallerResolution && i < begun && !fenceRead
			fenceRead = true
		}
	}
	caller.markSessionTie(statements, sent)
}

func (caller capabilityCaller) markSessionTie(statements []apitest.RequestTraceStatement, sent []storetest.SentStatement) {
	if !caller.tieSession || caller.session == "" || caller.person == "" {
		return
	}
	expected := []string{
		"begin isolation level read committed",
		apitest.NormalizedStatement(store.SaveStatementTimeout),
		apitest.NormalizedStatement(store.LiftDefaultStatementTimeout),
		apitest.SessionTieLockStatement,
		apitest.NormalizedStatement(store.RestoreStatementTimeout),
		apitest.SessionTieWriteStatement,
	}
	if caller.borrowingProject != "" {
		expected = append(expected,
			apitest.NormalizedStatement(store.SaveStatementTimeout),
			apitest.NormalizedStatement(store.LiftDefaultStatementTimeout),
			apitest.FenceStepGateStatement,
			apitest.NormalizedStatement(store.RestoreStatementTimeout),
			apitest.FenceStepReadStatement,
		)
	}
	expected = append(expected, "commit")
	i := apitest.CheckBegins(statements)
	if i < 0 || i+len(expected) > len(statements) {
		return
	}
	for j, sql := range expected {
		statement := statements[i+j]
		before, after := byte('T'), byte('T')
		if j == 0 {
			before = 'I'
		} else if j == len(expected)-1 {
			after = 'I'
		}
		if apitest.NormalizedStatement(statement.Sql) != sql || statement.Connection != statements[i].Connection ||
			!statement.Traced || statement.Failed || statement.Before != before || statement.After != after {
			return
		}
		if j == 3 || j == 5 {
			session, sessionOK := sent[i+j].Text(0)
			person, personOK := sent[i+j].Text(1)
			if !sessionOK || !personOK || session != caller.session || person != caller.person {
				return
			}
		}
		if j == 3 {
			lock, ok := sent[i+j].Text(2)
			if !ok || lock != accessrule.SessionOwnerLock {
				return
			}
		}
		if index, fenced := map[string]int{apitest.FenceStepGateStatement: 1, apitest.FenceStepReadStatement: 0}[sql]; fenced {
			if project, ok := sent[i+j].Text(index); !ok || project != caller.borrowingProject {
				return
			}
		}
	}
	for j := range expected {
		statements[i+j].CallerResolution = true
		statements[i+j].CallerTransaction = true
	}
}
