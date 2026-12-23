package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	// settles is whether the server's documents settle during the case (testServerOptions.settle
	// left at its default), so quiet waits for the settlements its seeding left owed.
	settles bool
}

func newCheckFixture(t *testing.T, options testServerOptions) checkFixture {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, options)
	issue := createInteractionIssue(t, handler, "TEST", "A moved write's check", "A spec.\n")
	return checkFixture{
		handler: handler, database: database, deps: deps, served: served,
		issue: issue.Key, spec: issue.PrimaryArtifactID, settles: options.settle == 0 && options.documentClock == nil,
	}
}

// itemRow is f as the item row lock table's fixture, for the readiers that take one.
func (f checkFixture) itemRow() itemRowFixture {
	return itemRowFixture{handler: f.handler, database: f.database, deps: f.deps, served: f.served, issueKey: f.issue, artifactID: f.spec}
}

// quiet waits out the writes the seeding left running: a document settlement or a detached run
// that queued behind the case's held lock would be a second waiter beside the write.
func (f checkFixture) quiet(t *testing.T) {
	t.Helper()
	awaitBackgroundWrites(t, f.served)
	if f.settles {
		waitOutOwedSettlements(t, f.database)
	}
}

// serve is a CheckCase.Write that serves request on f's handler (serving).
func (f checkFixture) serve(request *http.Request, left ...func(context.Context) string) func(context.Context) string {
	return serving(f.handler, request, nil, left...)
}

// serving is a CheckCase.Write that serves request, built on the test's goroutine, on handler, and
// answers its status and refusal code, each of fields, top-level members of its JSON body, as
// body.<name>=<value>, then each of left's reads of what the write left.
func serving(handler http.Handler, request *http.Request, fields []string, left ...func(context.Context) string) func(context.Context) string {
	return func(ctx context.Context) string {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answer := fmt.Sprintf("status=%d code=%s", response.Code, refusalCode(response.Body.Bytes()))
		if len(fields) > 0 {
			var body map[string]json.RawMessage
			_ = json.Unmarshal(response.Body.Bytes(), &body)
			for _, name := range fields {
				value := string(body[name])
				var text string
				if json.Unmarshal(body[name], &text) == nil {
					value = text
				}
				answer += fmt.Sprintf(" body.%s=%s", name, value)
			}
		}
		for _, read := range left {
			answer += " " + read(ctx)
		}
		return answer
	}
}

// rowsCounted reads name=<count of statement's rows> on database's pool, the error in its place
// where the read fails.
func rowsCounted(database *store.Store, name, statement string, args ...any) func(context.Context) string {
	return func(ctx context.Context) string {
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from (`+statement+`) counted`, args...).Scan(&count); err != nil {
			return name + "=" + storetest.CheckErr(err)
		}
		return fmt.Sprintf("%s=%d", name, count)
	}
}

// counted is rowsCounted on f's database.
func (f checkFixture) counted(name, statement string, args ...any) func(context.Context) string {
	return rowsCounted(f.database, name, statement, args...)
}

// valued reads name=<the one text value statement selects> on database's pool: null for a null,
// the error where the read fails.
func valued(database *store.Store, name, statement string, args ...any) func(context.Context) string {
	return func(ctx context.Context) string {
		var value *string
		if err := database.Pool.QueryRow(ctx, statement, args...).Scan(&value); err != nil {
			return name + "=" + storetest.CheckErr(err)
		}
		if value == nil {
			return name + "=null"
		}
		return name + "=" + *value
	}
}

// checkErr is the error of a direct call as a case answers it: the refusal's code, nil, or
// storetest.CheckErr's form.
func checkErr(err error) string {
	if code := refusalCodeOf(err); code != "" {
		return code
	}
	return storetest.CheckErr(err)
}

// heldIssueOwner is the issue's owner lock, held as a write that holds that one owner waits for it.
func heldIssueOwner(key string) storetest.HeldWaitLock {
	return storetest.HeldOwner(store.IssueOwner(key), store.OwnerHoldStatement)
}

// heldProjectOwner is the project's owner lock, held as a write that holds that one owner waits
// for it.
func heldProjectOwner(key string) storetest.HeldWaitLock {
	return storetest.HeldOwner(store.ProjectOwner(key), store.OwnerHoldStatement)
}

// heldRows is the lock of the rows statement locks (select ... for update), which a write waits
// for in tries.
func heldRows(statement string, args ...any) storetest.HeldWaitLock {
	return storetest.HeldWaitLock{Take: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}}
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

// resolvingAsk is a Change that withdraws the ask through the one writer of an ask's answer state
// (asks.Settle), as an issue's close withdraws its open asks.
func resolvingAsk(id string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := asks.Settle(ctx, tx, id, asks.Resolved(model.AskResolution{
			Kind: model.AskResolutionWithdrawn, Reason: "Withdrawn while the write waited.",
			Actor: model.Actor{Kind: "user", ID: "bob"}, At: time.Now(),
		}))
		return err
	}
}

// sessionCheckRequest is the request sessionRequest serves, built for a case's write.
func sessionCheckRequest(t *testing.T, method, target string, body any) *http.Request {
	t.Helper()
	request := newDispatchRequest(t, method, target, body, "")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}
