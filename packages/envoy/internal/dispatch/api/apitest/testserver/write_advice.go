//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type AdviceLimitProbe struct {
	Read    string
	last    sync.Map
	started atomic.Int64
}

func (p *AdviceLimitProbe) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	last, _ := p.last.Swap(conn, data.SQL)
	if last == store.StatementTimeoutSetting(documentkit.AdviceBoundForTest) && strings.Contains(data.SQL, p.Read) {
		p.started.Add(1)
	}
	return ctx
}

func (*AdviceLimitProbe) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (p *AdviceLimitProbe) RequireLimitedRead(t *testing.T) {
	t.Helper()
	if started := p.started.Load(); started != 1 {
		t.Fatalf("%d reads with %q started under the server's limit of %s, want 1", started, p.Read, documentkit.AdviceBoundForTest)
	}
}

func NewFailingAdviceHandler(t *testing.T, query string, suggestionTimeout time.Duration) (http.Handler, *store.Store) {
	t.Helper()
	return newFailingAdviceHandlerLoggingTo(t, query, suggestionTimeout, nil)
}

func newFailingAdviceHandlerLoggingTo(t *testing.T, query string, suggestionTimeout time.Duration, logger *slog.Logger) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _, served := NewRegisteredTestServer(t, TestServerOptions{
		Clock: clocktest.Held(), Settle: apitest.PastTheRun, Logger: logger,
	})
	(*api.ServerSuggestionTimeoutForTest(served)) = suggestionTimeout

	const lockKey int64 = 0x616476696365
	ctx := testwait.Context(t)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin advice lock transaction: %v", err)
	}
	release := sync.OnceFunc(func() {
		if err := holder.Rollback(context.Background()); err != nil {
			t.Errorf("release advice lock: %v", err)
		}
	})
	testcleanup.Add(t, release)
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock($1)", lockKey); err != nil {
		t.Fatalf("hold advice lock: %v", err)
	}
	stopRelease := context.AfterFunc(ctx, release)
	testcleanup.Add(t, func() { stopRelease() })

	var reached atomic.Bool
	testcleanup.Add(t, func() {
		if !reached.Load() {
			t.Errorf("the %s advice read never reached the held lock", query)
		}
	})
	(*api.ServerAdviceQueryHookForTest(served)) = func(ctx context.Context, tx pgx.Tx, got string) error {
		if got != query {
			return nil
		}
		_, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", lockKey)
		reached.Store(true)
		state := store.ReadSQLState(err)
		if !state.Is(pgerrcode.QueryCanceled) || state.PgError().Message != "canceling statement due to statement timeout" {
			t.Errorf("the %s advice read did not hit statement_timeout at the held lock: %v", query, err)
		}
		return err
	}
	return handler, database
}

type TestWriteAdvice struct {
	IssueStatus             string                             `json:"issue_status"`
	SessionWritesSinceHuman int                                `json:"session_writes_since_human"`
	YourOpenAsks            []apitest.TestAdviceAsk            `json:"your_open_asks"`
	DecisionBlocks          *int                               `json:"decision_blocks"`
	DecisionBlocksAdded     *int                               `json:"decision_blocks_added"`
	SupersededApproval      *displaymodel.SupersededApproval   `json:"superseded_approval"`
	MovedApprovalRequest    *displaymodel.MovedApprovalRequest `json:"moved_approval_request"`
	LegionManagedStatus     *bool                              `json:"legion_managed_status"`
	UnparsedOpeners         *struct {
		Count    int      `json:"count"`
		Examples []string `json:"examples"`
	} `json:"unparsed_openers"`
}

type testAdviceEnvelope struct {
	Advice *TestWriteAdvice `json:"advice"`
}

func CreateAdviceIssue(t *testing.T, handler http.Handler, project, title string, spec *string) struct {
	Key               string           `json:"key"`
	PrimaryArtifactID string           `json:"primary_artifact_id"`
	Advice            *TestWriteAdvice `json:"advice"`
} {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if spec != nil {
		body["spec"] = *spec
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key               string           `json:"key"`
		PrimaryArtifactID string           `json:"primary_artifact_id"`
		Advice            *TestWriteAdvice `json:"advice"`
	}](t, response)
}

func AdviceFromResponse(t *testing.T, responseCode int, responseBody string) *TestWriteAdvice {
	t.Helper()
	if responseCode != http.StatusCreated && responseCode != http.StatusOK {
		t.Fatalf("write: status=%d body=%s", responseCode, responseBody)
	}
	var envelope testAdviceEnvelope
	if err := json.Unmarshal([]byte(responseBody), &envelope); err != nil {
		t.Fatalf("decode advice response %q: %v", responseBody, err)
	}
	if envelope.Advice == nil {
		t.Fatalf("response omitted advice: %s", responseBody)
	}
	return envelope.Advice
}
