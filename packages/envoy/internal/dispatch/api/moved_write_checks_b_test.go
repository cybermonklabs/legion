package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movedWriteCasesB are the cases of the census slice api-b: the api files named n through z, with
// owner.go, server.go, the project and settings routes and controller_rule.go, without the relay's.
var movedWriteCasesB = []movedWriteCase{
	{"api-b/5", resultRetractionCheck},
	{"api-b/9", userIssueStateCheck},
	{"api-b/28", projectDefaultRepositoryCheck},
}

// sliceBProject is the project every case of this file files its issues in.
const sliceBProject = "SLB"

// sliceBServer is the server a case of this file seeds on, with an issue of sliceBProject that
// alice filed with a spec.
type sliceBServer struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
	issue    string
	spec     string
}

func newSliceBServer(t *testing.T, options testServerOptions) sliceBServer {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, options)
	issue := createInteractionIssue(t, handler, sliceBProject, "A moved write's check", "A spec.\n")
	return sliceBServer{handler: handler, database: database, deps: deps, served: served, issue: issue.Key, spec: issue.PrimaryArtifactID}
}

// quiet waits out the writes the seeding left running: a document settlement or a detached run
// that queued behind the case's held lock would be a second waiter beside the write.
func (s sliceBServer) quiet(t *testing.T) {
	t.Helper()
	awaitBackgroundWrites(t, s.served)
	waitOutOwedSettlements(t, s.database)
}

// write is a CheckCase.Write that serves request, built on the test's goroutine, on s's handler,
// and answers its status and refusal code, then each of left's reads of what the write left.
func (s sliceBServer) write(request *http.Request, left ...func(context.Context) string) func(context.Context) string {
	return func(ctx context.Context) string {
		response := httptest.NewRecorder()
		s.handler.ServeHTTP(response, request)
		answer := fmt.Sprintf("status=%d code=%s", response.Code, cmp.Or(refusalCode(response.Body.Bytes()), "none"))
		for _, read := range left {
			answer += " " + read(ctx)
		}
		return answer
	}
}

// read answers name=<the one value statement reads> on s's pool, "none" for no row and the error
// in its place where the read fails.
func (s sliceBServer) read(name, statement string, args ...any) func(context.Context) string {
	return func(ctx context.Context) string {
		var value *string
		err := s.database.Pool.QueryRow(ctx, statement, args...).Scan(&value)
		switch {
		case errors.Is(err, pgx.ErrNoRows) || err == nil && value == nil:
			return name + "=none"
		case err != nil:
			return name + "=" + storetest.CheckErr(err)
		}
		return name + "=" + *value
	}
}

// count answers name=<how many rows statement reads> on s's pool, the error in its place where
// the read fails.
func (s sliceBServer) count(name, statement string, args ...any) func(context.Context) string {
	return func(ctx context.Context) string {
		var count int
		if err := s.database.Pool.QueryRow(ctx, `select count(*) from (`+statement+`) counted`, args...).Scan(&count); err != nil {
			return name + "=" + storetest.CheckErr(err)
		}
		return fmt.Sprintf("%s=%d", name, count)
	}
}

// running is a CheckCase.Change that runs statement in the holder's transaction.
func running(statement string, args ...any) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}
}

// resultRetractionCheck: alice's retraction of a result waits for the check issue's owner, whose
// holder, another retraction, retracts the result meanwhile. The retraction reads the result's
// retractions under the lock and refuses a second one.
func resultRetractionCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t, testServerOptions{})
	uploadDocument(t, s.handler, "/api/v1/issues/"+s.issue, "verification.md", twoChecks)
	result := recordResultAsSession(t, s.handler, s.issue, "ses-recorder", resultBody("k1", "pass", headCommit, nil))
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/results/"+result.ID+"/retract",
		map[string]any{"reason": "The run used the wrong commit."}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:  "api-b/5",
		Form: "beginResultHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write: s.write(request, s.read("reasons",
			`select string_agg(reason, '|') from check_result_retractions where result_id = $1`, result.ID)),
		Change: running(`insert into check_result_retractions (result_id, reason, session, actor)
			values ($1, 'Another session retracted it first.', 'ses-recorder', '{"kind":"session","id":"ses-recorder"}')`, result.ID),
		Want: "status=409 code=RESULT_RETRACTED reasons=Another session retracted it first.",
	}
}

// userIssueStateCheck: alice's write of her state on an issue, naming seq 1, waits for the owner of
// the issue's project, whose holder, a write from her other tab, stores her row at seq 5
// meanwhile. The write reads the row under the lock and refuses its seq as stale.
func userIssueStateCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t, testServerOptions{})
	request := newDispatchRequest(t, http.MethodPut, "/api/v1/me/issues/"+s.issue+"/state",
		map[string]any{"seq": 1, "pinned": true}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:  "api-b/9",
		Form: "beginHolding",
		Lock: storetest.HeldOwner(store.ProjectOwner(sliceBProject), store.OwnerHoldStatement),
		Write: s.write(request, s.read("row",
			`select format('seq:%s,pinned:%s', seq, pinned) from user_issue_state where login = 'alice' and issue_key = $1`, s.issue)),
		Change: running(`insert into user_issue_state (login, issue_key, pinned, seq) values ('alice', $1, false, 5)`, s.issue),
		Want:   "status=409 code=STATE_STALE row=seq:5,pinned:false",
	}
}

// projectDefaultRepositoryCheck: alice's write of the project's default repository waits for the
// project's owner, whose holder, another person's write, stores the same repository meanwhile.
// The write's update names `default_repo is distinct from` the value, so it changes nothing and
// appends no event.
func projectDefaultRepositoryCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t, testServerOptions{})
	request := newDispatchRequest(t, http.MethodPut, "/api/v1/projects/"+sliceBProject+"/default-repository",
		map[string]any{"repo": "acme/widgets"}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:  "api-b/28",
		Form: "beginHolding",
		Lock: storetest.HeldOwner(store.ProjectOwner(sliceBProject), store.OwnerHoldStatement),
		Write: s.write(request,
			s.read("repo", `select default_repo from projects where key = $1`, sliceBProject),
			s.count("updates", `select 1 from events where project_key = $1 and type = 'project.updated'`, sliceBProject)),
		Change: running(`update projects set default_repo = 'acme/widgets' where key = $1`, sliceBProject),
		Want:   "status=200 code=none repo=acme/widgets updates=0",
	}
}
