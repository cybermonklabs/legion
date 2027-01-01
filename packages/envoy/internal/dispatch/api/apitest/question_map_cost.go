//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func QuestionBlockText(id, question string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
}

func CountedMapRequest(ctx context.Context, handler http.Handler, login, target string, ifNoneMatch ...string) (*httptest.ResponseRecorder, *questionMapRead) {
	read := &questionMapRead{}
	request := httptest.NewRequestWithContext(context.WithValue(ctx, questionMapReadKey{}, read), http.MethodGet, target, nil)
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	for _, tag := range ifNoneMatch {
		request.Header.Add("If-None-Match", tag)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response, read
}

func RanStatements(t *testing.T, sent *storetest.SentStatements, before int, read *questionMapRead) []storetest.SentStatement {
	t.Helper()
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("the recorder could not read %q, so a statement of the read may be missing", blind)
	}
	recorded := sent.Statements()[before:]
	matched := make([]bool, len(recorded))
	var statements []storetest.SentStatement
	for _, sql := range read.sql() {
		found := false
		for index, statement := range recorded {
			if matched[index] || statement.SQL != sql {
				continue
			}
			if statement.Failed {
				t.Fatalf("the server refused the read's statement with %s: %s", statement.Code, sql)
			}
			matched[index], found = true, true
			statements = append(statements, statement)
			break
		}
		if !found {
			t.Fatalf("the read sent a statement the recorder did not see run: %s", sql)
		}
	}
	return statements
}

func TransactionControl(sql string) bool {
	sql = strings.ToLower(strings.TrimSpace(sql))
	return strings.HasPrefix(sql, "begin") || sql == "commit" || sql == "rollback"
}

type questionMapRead struct {
	Mu         sync.Mutex
	statements []string
	Acquires   int
}

type questionMapReadKey struct{}

func questionMapReadOf(ctx context.Context) *questionMapRead {
	read, _ := ctx.Value(questionMapReadKey{}).(*questionMapRead)
	return read
}

func (r *questionMapRead) sql() []string {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	return slices.Clone(r.statements)
}

func (r *questionMapRead) ran(sql string) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	r.statements = append(r.statements, sql)
}

type QuestionMapTracer struct{}

func (q *QuestionMapTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if read := questionMapReadOf(ctx); read != nil {
		read.ran(data.SQL)
	}
	return ctx
}

func (q *QuestionMapTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (q *QuestionMapTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

// TraceBatchQuery runs as pgx reads each statement's result, with the context TraceBatchStart
// returned: the request's.
// TraceBatchQuery runs as pgx reads each statement's result, with the context TraceBatchStart
// returned: the request's.
func (q *QuestionMapTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if read := questionMapReadOf(ctx); read != nil {
		read.ran(data.SQL)
	}
}

func (q *QuestionMapTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (q *QuestionMapTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return ctx
}

func (q *QuestionMapTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	read := questionMapReadOf(ctx)
	if read == nil || data.Conn == nil {
		return
	}
	read.Mu.Lock()
	defer read.Mu.Unlock()
	read.Acquires++
}
