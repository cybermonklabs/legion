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
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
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

const recordedSession, recordedPerson, recordedProject = "recorded session", "recorded person", "recorded project"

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
		if !strings.HasPrefix(token, apiaccess.PersonalAgentTokenPrefix) {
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

func bound(statement storetest.SentStatement, index int, want string) bool {
	got, ok := statement.Text(index)
	return ok && want != "" && got == want
}

func (caller capabilityCaller) permits(statement storetest.SentStatement) bool {
	sql := apitest.NormalizedStatement(statement.SQL)
	switch {
	case sql == apitest.CallerSessionStatement:
		return caller.cookie && bound(statement, 0, caller.person)
	case sql == sessionMoveStatement():
		return caller.pod && bound(statement, 0, caller.session)
	case sql == apitest.FenceReadStatement:
		return bound(statement, 0, caller.borrowingProject)
	case sql == apitest.CallerProofStatement:
		return bound(statement, 0, caller.proofID) && bound(statement, 1, caller.proofTarget)
	case sql == apitest.CallerTokenStatement || caller.tokenTable != "" && sql == apitest.NormalizedStatement("update "+caller.tokenTable+" "+core.AgentTokenUseForTest):
		hash, ok := statement.Text(0)
		return ok && caller.tokenHash != "" && (hash == caller.tokenHash || hash == fmt.Sprintf("\\x%x", caller.tokenHash))
	case apitest.PersonRecordStatement.MatchString(statement.SQL):
		return caller.recordPerson && bound(statement, 0, caller.person)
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
	if caller.session == "" {
		return
	}
	limit, known, record := store.SessionUseStatementsForTest()
	caller.markRecord(statements, sent, []recordedStatement{
		{apitest.NormalizedStatement(limit), nil},
		{apitest.NormalizedStatement(known), []any{recordedSession}},
		{apitest.NormalizedStatement(record), []any{recordedSession}},
	})
	if caller.tieSession && caller.person != "" {
		caller.markRecord(statements, sent, append(slices.Clone(sessionTieLocks()),
			recordedStatement{apitest.SessionTieWriteStatement, []any{recordedSession, recordedPerson}}))
	}
}

func (caller capabilityCaller) markRecord(statements []apitest.RequestTraceStatement, sent []storetest.SentStatement, record []recordedStatement) {
	begin, first := apitest.NormalizedStatement(core.SessionUseBeginForTest), apitest.CheckBegins(statements)
	if first < 0 || apitest.NormalizedStatement(statements[first].Sql) != begin {
		return
	}
	expected := append([]recordedStatement{{sql: begin}}, record...)
	if caller.borrowingProject != "" {
		expected = append(expected,
			recordedStatement{sql: apitest.NormalizedStatement(store.SaveStatementTimeout)},
			recordedStatement{sql: apitest.NormalizedStatement(store.LiftDefaultStatementTimeout)},
			recordedStatement{apitest.FenceStepGateStatement, []any{int64(legion.FenceGateNamespace), recordedProject}},
			recordedStatement{sql: apitest.NormalizedStatement(store.RestoreStatementTimeout)},
			recordedStatement{apitest.FenceStepReadStatement, []any{recordedProject}},
		)
	}
	expected = append(expected, recordedStatement{sql: "commit"})
	next, previous := 0, ""
	for i := first; i < len(statements); i++ {
		sql := apitest.NormalizedStatement(statements[i].Sql)
		if statements[i].Connection != statements[first].Connection || statements[i].Failed {
			return
		}
		if slices.Contains(liftedPrepares(), sql) || !statements[i].Traced && sql == previous && expected[next-1].args == nil {
			continue
		}
		if !statements[i].Traced || sql != expected[next].sql || !caller.binds(sent[i], expected[next].args) {
			return
		}
		previous = sql
		if next++; next < len(expected) {
			continue
		}
		for j := first; j <= i; j++ {
			statements[j].CallerResolution, statements[j].CallerTransaction = true, true
			statements[j].LiftedPrepare = slices.Contains(liftedPrepares(), apitest.NormalizedStatement(statements[j].Sql))
			statements[j].Traced = statements[j].Traced || !statements[j].LiftedPrepare
		}
		return
	}
}

func (caller capabilityCaller) binds(statement storetest.SentStatement, recorded []any) bool {
	of := map[string]string{recordedSession: caller.session, recordedPerson: caller.person, recordedProject: caller.borrowingProject}
	for index, argument := range recorded {
		switch argument := argument.(type) {
		case string:
			want, named := of[argument]
			if !named {
				want = argument
			}
			if !bound(statement, index, want) {
				return false
			}
		case int64:
			if got, ok := statement.Integer(index); !ok || got != argument {
				return false
			}
		case pgx.QueryRewriter:
		default:
			return false
		}
	}
	return true
}
