//go:build testhooks

package testserver

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

var UnmarkedGates = []string{
	"select 1 from project_controllers where",
	asks.FactsStatement,
	"select coalesce(a.project_key, '') from",
	"select generation from user_sessions where",
	"select refresh_token, clock_timestamp() - confirmed_at",
	"select access_token from github_connections",
	"coalesce(github_login, '')",
	"left join github_reader_proofs",
	"where token_hash = $1",
	"from agent_tokens where id = $1 and owner = $2",
	"from agent_read_tokens where id = $1 and owner = $2",
	"r.author_login = $2",
	"from browser_principals b",
	"select author, now() < ends_at from going_request_facts",
	"from going_plan_landings where run_id = $1::uuid and (plan, row) in",
	"select project_key from issues where key = $1",
	"repeated_observations",
	"select exists (select 1 from projects where key = $1 and ",
	"select exists (select from projects p where p.key = any($1::text[])",
	"select count(*) from issues i join readable_projects p on p.key = i.project_key",
	"select " + access.SessionOfAnotherPersonSQL("$1", "$2"),
	nodes.GoneNodeUnderIssueQueryForTest,
	core.ProjectNamedPeopleSQLForTest,
	core.OwnedPodSessionsStatementForTest,
	"select team_project, coalesce(task->>'team_issue', '')",
	"select exists (select 1 from workflow_task_attempts",
	"from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = $3",
	"select p.key, p.proven_sessions, coalesce(h.role, '')",
	"select e.id, coalesce(e.project_key, i.project_key, ar.project_key, '')",
	"select issue_key from check_results where id = $1",
	"left join check_results result on result.id = listed.id",
	"select number from pull_request_former_heads",
	"select project_key from issues where repo = $1 and project_key is not null",
	"select s.members from merge_bot_stagings s where s.repo=$1 and ",
	"select distinct (pull->>'number')::int, ",
	"select coalesce(bool_and(newest.login = $2), false) from",
	"c.number, 1 as depth",
	core.PullRequestIssuesSQLForTest,
}

type GateReads struct {
	mu       sync.Mutex
	Timed    map[string]bool
	Untimed  map[string]string
	words    []string
	timer    *core.AuthTimeForTest
	answered string
}

func (g *GateReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.Read(ctx, data.SQL)
	return ctx
}

func (g *GateReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (g *GateReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		g.Read(ctx, query.SQL)
	}
	return ctx
}

func (g *GateReads) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (g *GateReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (g *GateReads) Read(ctx context.Context, sql string) {
	timed := core.AuthTimeOfForTest(ctx)
	if timed == nil {
		return
	}
	g.mu.Lock()
	g.timer = timed
	g.mu.Unlock()
	words := slices.DeleteFunc(slices.Clone(UnmarkedGates), func(part string) bool { return !strings.Contains(sql, part) })
	if len(words) == 0 && !apitest.AccessMark.MatchString(sql) {
		return
	}
	core.AuthTimeMuForTest(timed).Lock()
	open, observed := core.AuthTimeOpenForTest(timed) > 0, core.AuthTimeObservedForTest(timed)
	core.AuthTimeMuForTest(timed).Unlock()
	if observed {
		return
	}
	sender := apitest.StatementSender()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.words = append(g.words, words...)
	if open {
		g.Timed[sender] = true
	} else {
		g.Untimed[sender] = sql
	}
}

func (g *GateReads) Taken() (timed map[string]bool, untimed map[string]string, words []string, answered string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	timed, untimed, words, answered = g.Timed, g.Untimed, g.words, g.answered
	g.Timed, g.Untimed, g.words, g.timer, g.answered = map[string]bool{}, map[string]string{}, nil, nil, ""
	return timed, untimed, words, answered
}

var answersByARow = regexp.MustCompile(`(?is)^\s*(?:/\*.*?\*/\s*)*select\s+(?:1|from)\b`)

// UntimedQuestions takes what g saw and answers, by its sender, each access read that was on no open
// timer and whose statement answers only yes or no: by whether it finds a row, or with booleans alone, as
// database describes it. A handler can use such an answer only to go on, to refuse or to hide, so the
// read needs a timer whatever its route does with it.
func (g *GateReads) UntimedQuestions(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	_, untimed, _, _ := g.Taken()
	if len(untimed) == 0 {
		return nil
	}
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("open a connection to describe the access reads: %v", err)
	}
	defer connection.Release()
	maps.DeleteFunc(untimed, func(sender, sql string) bool {
		if answersByARow.MatchString(sql) {
			return false
		}
		described, err := connection.Conn().PgConn().Prepare(t.Context(), "", sql, nil)
		if err != nil {
			t.Errorf("describe the access read of %s: %v\n\t%.300s", sender, err, sql)
			return true
		}
		return len(described.Fields) == 0 || slices.ContainsFunc(described.Fields, func(field pgconn.FieldDescription) bool {
			return field.DataTypeOID != pgtype.BoolOID
		})
	})
	return untimed
}

type watchedAnswer struct {
	http.ResponseWriter
	gates *GateReads
	by    string
	begun bool
}

func (w *watchedAnswer) Begin() {
	if w.begun {
		return
	}
	w.begun = true
	w.gates.mu.Lock()
	defer w.gates.mu.Unlock()
	timer := w.gates.timer
	if timer == nil {
		return
	}
	core.AuthTimeMuForTest(timer).Lock()
	defer core.AuthTimeMuForTest(timer).Unlock()
	if core.AuthTimeOpenForTest(timer) > 0 && !core.AuthTimeObservedForTest(timer) {
		w.gates.answered = w.by
	}
}

func (w *watchedAnswer) WriteHeader(status int) {
	w.Begin()
	w.ResponseWriter.WriteHeader(status)
}

func (w *watchedAnswer) Write(p []byte) (int, error) {
	w.Begin()
	return w.ResponseWriter.Write(p)
}

func (w *watchedAnswer) WriteJSON(status int, body any) {
	w.Begin()
	core.WriteJSON(w.ResponseWriter, status, body)
}

func (w *watchedAnswer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (g *GateReads) watched(by string, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(&watchedAnswer{ResponseWriter: w, gates: g, by: by}, r)
	}
}

// Serve serves the routes of served with a watch around each route's handler and one around its layers.
// An operation has the outer one alone: its answer begins once its handler has returned, when only a
// timer that the handler never stopped is still open, and the outer watch sees that timer too.
func (g *GateReads) Serve(served *api.ServerForTest) http.Handler {
	mux := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(served) {
		name := route.Method + " " + route.Pattern
		if route.Ref.NamesOperation() {
			mux.Handle(name, api.ServerMountedForTest(served))
			continue
		}
		if !route.HasCases() {
			route.Handler = g.watched("its handler", route.Handler)
		}
		route.Entries = slices.Clone(route.Entries)
		for index := range route.Entries {
			entry := &route.Entries[index].Route
			entry.Handler = g.watched("its handler", entry.Handler)
		}
		mux.HandleFunc(name, api.ServerRouteHandlerForTest(served, route))
	}
	return g.watched("a layer of its route", mux.ServeHTTP)
}

func (g *GateReads) Inside(served *api.ServerForTest, asked *http.Request, gate func(r *http.Request) error) func() *httptest.ResponseRecorder {
	return func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		g.watched("the gate", api.ServerTimeAuthForTest(served, func(w http.ResponseWriter, r *http.Request) {
			if err := gate(r); err != nil {
				api.ServerWriteHandlerErrorForTest(served, w, r, err)
			}
		}))(response, asked)
		return response
	}
}

func PlanGateRows(t *testing.T, gates *GateReads) []apitest.GateRow {
	w := NewCookieCommandWitnessOn(t, TestServerOptions{Store: storetest.TracedStore(t, storetest.Open(t), gates), Metrics: metrics.New(), Serve: gates.Serve})
	CreateTestIssue(t, w.Bob, "HIDE", "Out of alice's sight")
	apitest.SeedExec(t, w.Db, "another person's project made private", `update projects set owner = $1, visibility = 'private' where key = 'HIDE'`, apitest.CommandWitnessBob)
	issue := CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	ask := apitest.DecodeBody[struct{ ID string }](t, apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Which chart is next?"}, "")).ID
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"),
		agentwire.PlanChange{Tool: "dispatch_issue", Arguments: apitest.CommandJSON(t, map[string]any{"project": apitest.CommandWitnessProject, "title": "Draw the next chart"})})
	var plan goingplan.Plan
	approve := func() *httptest.ResponseRecorder {
		asked := apitest.NewDispatchRequest(t, http.MethodPut, path+"/plan-review", map[string]any{
			"decision": "approve", "plan": plan.Number, "version": plan.Version,
			"rows": []apitest.CommandTick{{Row: 0, Tick: true}, {Row: 1, Tick: true}},
		}, "")
		asked.Header.Set(contracts.IdempotencyKeyHeader, "one-approval")
		response := httptest.NewRecorder()
		w.Alice.ServeHTTP(response, asked)
		return response
	}
	undo := func() *httptest.ResponseRecorder {
		asked := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
		asked.Header.Set(contracts.IdempotencyKeyHeader, "one-undo")
		response := httptest.NewRecorder()
		w.Alice.ServeHTTP(response, asked)
		return response
	}
	start := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, map[string]any{"words": "What is due?"}, "", "one-start")
	}
	apitest.WantStatus(t, "start a run", start(), http.StatusCreated)
	follow := apitest.NewDispatchRequest(t, http.MethodGet, "/", nil, "")
	follow.AddCookie(w.AliceCookie)
	return []apitest.GateRow{
		{What: "a person's read of the GitHub account their sign-in linked", Gate: "sightkit.TimePrincipal", Status: http.StatusOK, Send: func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/me/github-account", nil, "")
		}},
		{What: "a person's read of a run's plan", Gate: "going.(*PlanBackend).IssueForAPI", Status: http.StatusOK, Send: func() *httptest.ResponseRecorder {
			response := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "")
			plan = apitest.DecodeBody[goingplan.Plan](t, response)
			return response
		}},
		{What: "a person's approval of a plan's rows", Gate: "going.(*PlanBackend).project", Status: http.StatusOK, Send: func() *httptest.ResponseRecorder {
			response := approve()
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0, 1})
			return response
		}},
		{What: "the same approval, sent again", Gate: "going.(*Server).ownGoingRun", Status: http.StatusOK, Send: approve},
		{What: "what its rows name, read again", Gate: "going.(*PlanBackend).IssueForAPI", Status: http.StatusOK, Send: approve},
		{What: "their sign-in, read again", Gate: "going.(*Server).OwnGoingSignInStands", Status: http.StatusOK, Send: approve},
		{What: "a person's stream of a run's events", Gate: "going.(*Server).ownGoingRun", Status: http.StatusOK, Send: func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/events", nil, "")
		}},
		{What: "a person's start of a run, sent again", Gate: "going.(*Server).ownGoingRun", Status: http.StatusCreated, Send: func() *httptest.ResponseRecorder {
			again := start()
			if !apitest.Replayed(again) {
				t.Errorf("the start sent again is not the kept answer: %s", again.Body.String())
			}
			return again
		}},
		{What: "a person's undo of a plan", Gate: "going.(*PlanBackend).IssueForAPI", Status: http.StatusOK, Send: undo},
		{What: "the same undo, sent again", Gate: "going.storedGoingReversalVisible", Status: http.StatusOK, Send: undo},
		{What: "the issues that undo names", Gate: "going.(*PlanBackend).VisibleIssues", Status: http.StatusOK, Send: undo},
		{What: "a plan's follow of an ask", Gate: "going.(*PlanBackend).ask", Status: http.StatusOK, Send: gates.Inside(w.Server, follow, func(r *http.Request) error {
			person, _, err := api.ServerOptionalActorForTest(w.Server, r)
			if err != nil {
				return err
			}
			reader, err := api.ServerGoingPlanReaderForTest(w.Server, r.Context(), api.ServerDepsForTest(w.Server).Store.Pool, person)
			if err != nil {
				return err
			}
			_, err = going.PlanBackendAskForTest(reader, r.Context(), ask)
			return err
		})},
	}
}
