package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movedWriteCase is one kept census row of a write of this package whose lock wait runs before its
// transaction begins: ready stands up a server of the row's own, seeds what the write needs, and
// answers the server's database and the case storetest.RunCheckCase drives on it.
type movedWriteCase struct {
	row   string
	ready func(t *testing.T) (*store.Store, storetest.CheckCase)
}

// Each moved write of this package still makes, after its outside wait, the check it made under
// its lock before the wait moved: every case changes the checked state while the write waits and
// requires the exact answer the changed state calls for. The cases are the census slices' own
// tables (movedWriteCasesA, movedWriteCasesB, movedWriteCasesRelay).
//
//nolint:paralleltest // RunCheckCase samples each write's wait for a whole lock try, a wall-clock bound.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, row := range append(movedWriteCasesA, append(movedWriteCasesB, movedWriteCasesRelay...)...) {
		t.Run(row.row, func(t *testing.T) {
			database, check := row.ready(t)
			storetest.RunCheckCase(t, database, check)
		})
	}
}

// checkFixture is the server a case seeds on, with an issue of project TEST that alice filed with
// a spec.
type checkFixture struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
	issue    string
	spec     string
}

func newCheckFixture(t *testing.T) checkFixture {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "A moved write's check", "A spec.\n")
	return checkFixture{handler: handler, database: database, deps: deps, served: served, issue: issue.Key, spec: issue.PrimaryArtifactID}
}

// quiet waits out the writes the seeding left running: a document settlement or a detached run
// that queued behind the case's held lock would be a second waiter beside the write.
func (f checkFixture) quiet(t *testing.T) {
	t.Helper()
	awaitBackgroundWrites(t, f.served)
	waitOutOwedSettlements(t, f.database)
}

// serve is a CheckCase.Write that serves request, built on the test's goroutine, on f's handler,
// and answers its status and refusal code, then each of left's reads of what the write left.
func (f checkFixture) serve(request *http.Request, left ...func(context.Context) string) func(context.Context) string {
	return func(ctx context.Context) string {
		response := httptest.NewRecorder()
		f.handler.ServeHTTP(response, request)
		answer := fmt.Sprintf("status=%d code=%s", response.Code, refusalCode(response.Body.Bytes()))
		for _, read := range left {
			answer += " " + read(ctx)
		}
		return answer
	}
}

// counted reads name=<count of statement's rows> on f's pool, the error in its place where the
// read fails.
func (f checkFixture) counted(name, statement string, args ...any) func(context.Context) string {
	return func(ctx context.Context) string {
		var count int
		if err := f.database.Pool.QueryRow(ctx, `select count(*) from (`+statement+`) counted`, args...).Scan(&count); err != nil {
			return name + "=" + storetest.CheckErr(err)
		}
		return fmt.Sprintf("%s=%d", name, count)
	}
}

// heldIssueOwner is the issue's owner lock, held as a write that holds that one owner waits for it.
func heldIssueOwner(key string) storetest.HeldWaitLock {
	return storetest.HeldOwner(store.IssueOwner(key), store.OwnerHoldStatement)
}

// changing is a CheckCase.Change that runs statement in the holder's transaction.
func changing(statement string, args ...any) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}
}

// closingIssue is a Change that closes the issue as a PATCH to done does.
func closingIssue(key string) func(context.Context, pgx.Tx) error {
	return changing(`update issues set status = 'done', closed_at = now() where key = $1`, key)
}

// sessionCheckRequest is the request sessionRequest serves, built for a case's write.
func sessionCheckRequest(t *testing.T, method, target string, body any) *http.Request {
	t.Helper()
	request := newDispatchRequest(t, method, target, body, "")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}
