package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var whatIsNoGate = map[string][]string{
	"the handler goes on to use what it reads, and an access clause only bounds it": {
		"api.(*server).githubAccount", "api.(*server).issueChildBranch", "api.(*server).issueCoverage", "api.(*server).issueEventBasis",
		"api.(*server).readEventPage", "api.(*server).readGoingRunWithPlan", "api.(*server).readIssueDetails",
		"api.(*server).readIssueParts", "api.(*server).readOwnerAskRows", "api.(*server).readPersonNodes", "api.(*server).relatedSearch", "api.(*server).resolveCheck",
		"api.(*server).undoGoingEffects", "api.WaitingPairs", "api.readIssueWriteRows", "api.sendAskDetails",
		"deliveryrank.(*Loaded).readInputs", "deliveryrank.(*rankExplanation).readDone", "deliveryrank.readClosure", "deliveryrank.readStackLending",
		"goingplan.readGoingPlan", "goingrun.LockOwned", "refs.IssueDescendants", "refs.loadArtifactNodes", "refs.loadCommentNodes",
		"refs.readLinkRows",
	},
	"it shares its round trip with the content that the handler reads": {"api.(*server).getAsk", "api.(*server).readAskListDetails"},
	"its answer is the same for every caller":                          {"api.(*server).readLegionIssue", "api.(*server).writeIssueAttempt", "api.readNewComment"},
	"it asks who may make one change to a record":                      {"api.readIssuePriorityStanding"},
	"it writes what the request asked for":                             {"writequeue.(*Writes).CommitReading"},
	"it reads the grant a run stored, not the request's credential":    {"api.(*server).goingGrantCallerChecked"},
	"it is a read that requests share":                                 {"api.(*gitHubSnippetFiles).read"},
}

var accessMark = regexp.MustCompile(regexp.QuoteMeta(access.Marker) + `|/\* visibility predicate: |\bvisibility = 'private'`)

var unmarkedGates = []string{
	"select 1 from project_controllers where",
	"select kind from asks where",
	"select generation from user_sessions where",
	"select refresh_token, now() - confirmed_at",
	"select access_token from github_connections",
	"coalesce(github_login, '')",
	"left join github_reader_proofs",
	"where token_hash = $1",
	"from agent_tokens where id = $1 and owner = $2",
	"from agent_read_tokens where id = $1 and owner = $2",
	"r.author_login = $2",
	"from browser_principals b",
	"select author, now() < ends_at from going_requests",
	"from going_plan_landings where run_id = $1::uuid and (plan, row) in",
	"select project_key from issues where key = $1",
	"repeated_observations",
	"select exists (select 1 from projects where key = $1 and ",
	"select count(*) from issues i join readable_projects p on p.key = i.project_key",
	goneNodeUnderIssueQuery,
	projectNamedPeopleSQL,
	"or exists (select from issues i where i.repo = $2::text and i.project_key = any($1::text[]))",
	ownedPodSessionsStatement,
	documentProjectsByID,
}

func isGateRead(sql string) bool {
	return accessMark.MatchString(sql) ||
		slices.ContainsFunc(unmarkedGates, func(part string) bool { return strings.Contains(sql, part) })
}

type gateReads struct {
	mu       sync.Mutex
	timed    map[string]bool
	untimed  map[string]string
	timer    *authTime
	answered string
}

func (g *gateReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.read(ctx, data.SQL)
	return ctx
}

func (g *gateReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (g *gateReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		g.read(ctx, query.SQL)
	}
	return ctx
}

func (g *gateReads) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (g *gateReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (g *gateReads) read(ctx context.Context, sql string) {
	timed := authTimeOf(ctx)
	if timed == nil {
		return
	}
	g.mu.Lock()
	g.timer = timed
	g.mu.Unlock()
	if !isGateRead(sql) {
		return
	}
	timed.mu.Lock()
	open, observed := timed.open > 0, timed.observed
	timed.mu.Unlock()
	if observed {
		return
	}
	sender := statementSender()
	g.mu.Lock()
	defer g.mu.Unlock()
	if open {
		g.timed[sender] = true
	} else {
		g.untimed[sender] = strings.Join(strings.Fields(sql), " ")
	}
}

func (g *gateReads) taken() (timed map[string]bool, untimed map[string]string, answered string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	timed, untimed, answered = g.timed, g.untimed, g.answered
	g.timed, g.untimed, g.timer, g.answered = map[string]bool{}, map[string]string{}, nil, ""
	return timed, untimed, answered
}

type watchedAnswer struct {
	http.ResponseWriter
	gates *gateReads
	by    string
	begun bool
}

func (w *watchedAnswer) begin() {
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
	timer.mu.Lock()
	defer timer.mu.Unlock()
	if timer.open > 0 && !timer.observed {
		w.gates.answered = w.by
	}
}

func (w *watchedAnswer) WriteHeader(status int) {
	w.begin()
	w.ResponseWriter.WriteHeader(status)
}

func (w *watchedAnswer) Write(p []byte) (int, error) {
	w.begin()
	return w.ResponseWriter.Write(p)
}

func (w *watchedAnswer) WriteJSON(status int, body any) {
	w.begin()
	WriteJSON(w.ResponseWriter, status, body)
}

func (w *watchedAnswer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (g *gateReads) watched(by string, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(&watchedAnswer{ResponseWriter: w, gates: g, by: by}, r)
	}
}

func (g *gateReads) serve(served *server) http.Handler {
	mux := http.NewServeMux()
	for _, route := range served.routes() {
		route.Handler = g.watched("its handler", route.Handler)
		mux.HandleFunc(route.Method+" "+route.Pattern, served.routeHandler(route))
	}
	return g.watched("a layer of its route", mux.ServeHTTP)
}

func (g *gateReads) inside(served *server, asked *http.Request, gate func(r *http.Request) error) func() *httptest.ResponseRecorder {
	return func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		g.watched("the gate", served.timeAuth(func(w http.ResponseWriter, r *http.Request) {
			if err := gate(r); err != nil {
				served.writeHandlerError(w, r, err)
			}
		}))(response, asked.WithContext(served.requestContext(asked.Context())))
		return response
	}
}

var namedByTheirCaller = []string{
	"api.queryProjectControllerMatch", "api.projectControllerMatches",
	"api.(*server).goingSignInStands", "api.goingSignInCurrent", "api.(*server).goingMembershipStands",
	"api.currentGoingMembership", "identity.(*Membership).ConfirmCurrent",
	"api.closureBudget.Query", "refs.taggedQueryer.Query", "refs.taggedQueryer.QueryRow", "api.(*server).readHeldV2", "api.(*server).sendStage", "api.projectNamedPeople", "goingrun.Read",
	"identity.CookieIdentity.Principal", "graphstore.ScopeOf", "specresults.IsProjectsDefaultRepository",
}

var closureSuffix = regexp.MustCompile(`(\.func\d+|-range\d+|\.\d+|\[\.\.\.\])+$`)

func statementSender() string {
	callers := make([]uintptr, 64)
	frames := runtime.CallersFrames(callers[:runtime.Callers(2, callers)])
	for {
		frame, more := frames.Next()
		_, name, ours := strings.Cut(frame.Function, "/internal/dispatch/")
		if ours && !strings.HasPrefix(name, "store.") && !strings.HasPrefix(name, "store/") && !strings.HasPrefix(name, "asof.") && !strings.HasSuffix(frame.File, "/auth_gates_test.go") {
			sender := closureSuffix.ReplaceAllString(name[strings.LastIndex(name, "/")+1:], "")
			if !slices.Contains(namedByTheirCaller, sender) {
				return sender
			}
		}
		if !more {
			return "an unknown sender"
		}
	}
}

type gateRow struct {
	what, gate string
	status     int
	send       func() *httptest.ResponseRecorder
}

// Each read whose answer depends on a request's own caller or its credential, and that the handler
// uses only to go on, to refuse or to hide, is on the request's open timer. The rows send about one
// request for each such gate, as a person, as a limited member and by a credential that a private
// project is hidden from, so that each gate asks the store. A row runs a gate inside the context a
// route gives it (inside) where the route needs more than these fixtures hold.
//
// A row fails where its request sends any access read on no open timer, unless whatIsNoGate says
// what the read is instead, and where it no longer reaches its own gate. An access read is known by
// the mark an access clause carries (accessMark), or by its words where it carries none
// (unmarkedGates), and by the function that sent it. A function that reads for a gate and for other
// work alike, or that only sends another's statement, goes by its caller (namedByTheirCaller).
//
// A gate that only another route reaches, whose words are not here, or that another service answers
// (TestAGateThatEnvoyAnswersIsInItsRequestsObservedAuthTime) can still be missed.
//
// A row fails too where its answer starts while the request's timer is open, since an answer can wait
// for the client: the rest of a late body, or a slow reader. It is checked at the writer the route's
// own handler is given, since a layer outside keeps a GET's 200 until the handler has returned, and at
// the server's edge, for what a layer answers itself. A request that sends no statement is not checked.
//
// Controls: each timer of a gate removed alone fails this test or a row of auth_series_test.go here
// or in the routes package, but for the two of gateCallerScopes, the one of refuseLimitedToken and the
// one of presentedCredential, which hold only work in memory and what optionalActor's own timer holds.
// requireAgentTokenV2, refuseLimitedToken and gateCallerScopes stopping their timers after their
// refusals each fail the row of a request they refuse.
func TestEachAccessReadOfARequestIsOnItsOpenTimer(t *testing.T) {
	t.Parallel()
	gates := &gateReads{timed: map[string]bool{}, untimed: map[string]string{}}
	unused := map[string]string{}
	for reason, senders := range whatIsNoGate {
		for _, sender := range senders {
			unused[sender] = reason
		}
	}
	excused := maps.Clone(unused)
	for _, world := range []struct {
		name string
		rows func(*testing.T, *gateReads) []gateRow
	}{
		{"a private project beside a public one", twoProjectGateRows},
		{"a command run's plan", planGateRows},
		{"a GitHub snippet", snippetGateRows},
		{"a limited member in one project", limitedMemberGateRows},
		{"a CI job's results", resultsTokenGateRows},
	} {
		t.Run(world.name, func(t *testing.T) {
			rows := world.rows(t, gates)
			gates.taken()
			for _, row := range rows {
				response := row.send()
				timed, untimed, answered := gates.taken()
				if answered != "" {
					t.Errorf("%s: %s began the answer while the request's timer was open: stop the timer once its read has answered", row.what, answered)
				}
				if response.Code != row.status {
					t.Errorf("%s: %d %.300s, want %d", row.what, response.Code, response.Body.String(), row.status)
				}
				if !timed[row.gate] {
					t.Errorf("%s sent no read of %s on an open timer: it sent %v on one, and %v on none", row.what, row.gate,
						slices.Sorted(maps.Keys(timed)), slices.Sorted(maps.Keys(untimed)))
				}
				for sender, sql := range untimed {
					if _, known := excused[sender]; !known {
						t.Errorf("%s: %s sent an access read on no open timer: time it (authTimeOf(ctx).span), or say in whatIsNoGate what it is instead\n\t%.300s",
							row.what, sender, sql)
					}
					delete(unused, sender)
				}
			}
		})
	}
	for sender, reason := range unused {
		t.Errorf("whatIsNoGate excuses %s because %s, and no row sends an untimed access read of it: remove it", sender, reason)
	}
}

func twoProjectGateRows(t *testing.T, gates *gateReads) []gateRow {
	const (
		person                          = "bob"
		approver, delegated, controller = "an-approve-only-token", "a-delegated-token", "controller"
		unseen                          = "a-token-for-a-project-its-person-does-not-see"
	)
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listed := `[]`
		if r.URL.Path == "/v1/sessions" {
			listed = `[{"session_id":"ses-of-a-pod","title":"In a pod","roles":["legion-` + strings.ToLower(privateTestProject) + `-tester"],"last_seen":100}]`
		}
		_, _ = w.Write([]byte(listed))
	}))
	testcleanup.Add(t, envoy.Close)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		metrics: metrics.New(), tracer: gates, envoyURL: envoy.URL, pushPublicKey: pushTestPublicKey,
		podView: &fakePodReader{bindings: map[string]podview.Binding{"ses-of-a-pod": {Owner: person}}}, serve: gates.serve,
	}, serveDelegationForTest)
	caller := newBrokerCaller(t)
	scoped := liveNamedToken(caller.jkt)
	scoped.Projects = []string{brokerTestProject}
	rig.broker.Says(scopedToken, scoped)
	ofHidden := liveNamedToken(caller.jkt)
	ofHidden.Person, ofHidden.Projects = person, []string{privateTestProject}
	rig.broker.Says(unseen, ofHidden)
	rig.broker.Says(approver, approveOnlyAnswer(caller.jkt))
	rig.broker.SaysRaw(delegated, strings.ReplaceAll(delegationWireAnswer(t, caller.jkt, "s1"), "ACME", brokerTestProject))

	own := seedCheckResult(t, rig, seedProject(t, rig, brokerTestProject, "Open"))
	hidden := seedCheckResult(t, rig, seedProject(t, rig, privateTestProject, "Hidden"))
	seedExec(t, rig.database, "one project made private", `update projects set owner = 'alice', visibility = 'private' where key = $1`, hidden.key)
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 7, HeadSHA: headCommit, HeadRef: "legion/" + hidden.issue, BaseRef: "main", State: "merged",
		IssueKey: &hidden.issue, AttributionSource: "title", AttributionComplete: true, Title: hidden.issue + ": a change",
		URL: "https://github.com/acme/widgets/pull/7",
	}); err != nil {
		t.Fatalf("store the merged pull request of %s: %v", hidden.issue, err)
	}
	seedPeople(t, rig.database, person)
	seedExec(t, rig.database, "the sessions' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	seedExec(t, rig.database, "a session of the project the person sees", `insert into session_projects (session_id, project_key) values ('ses-seen', $1)`, own.key)
	rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+own.issue+"/comments", map[string]any{"body": "It is in dispatch://" + own.key + "/artifact/notes-md."})
	parent := createdIssue(t, "file a parent", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": own.key, "title": "The parent", "spec": "# The parent\n\n:::requirement{#r1}\nIt opens.\n:::\n", "force": true})).Key
	asController := &controllerAPIRig{brokerTokenRig: rig, caller: caller}
	daemon := liveDaemonToken(caller.jkt)
	daemon.Session, daemon.Projects = "legion-daemon:"+own.key, []string{own.key}
	rig.broker.Says("daemon-"+own.key, daemon)
	asController.publishRevision(t, own.key, new(brokerTestSession), 1)
	asController.saySession(controller, own.key, brokerTestSession)

	issue := "/api/v1/issues/" + own.issue
	gone := uploadDocument(t, rig.handler, issue, "gone.md", deletedDocumentText("gone.md", "gone_ask")).Artifact
	awaitSettled(t, rig.database, gone.ID)
	markDeleted(t, rig.database, gone.ID, 1)
	goneBlock := refs.BlockRef("dispatch://"+own.issue+"/artifact/"+gone.Slug, "gone_ask")
	seedExec(t, rig.database, "a comment's event of before events listed their reply's projects",
		`update events set payload = payload || '{"reply_block":{"node":"comment/`+own.comment+`#p1","text":"A remark."}}'::jsonb
			where type = 'comment.created' and issue_key = $1`, own.issue)
	nameLegionDaemon(t, rig.handler, own.key, "https://legion.example")
	seedLegionObservation(t, rig.database, own.key, own.issue, legion.FieldPhase, `"awaiting_person"`, time.Now())
	seedLegionObservation(t, rig.database, own.key, own.issue, legion.FieldWaitingOn, `{"kind":"ask","ask":"`+own.ask+`"}`, time.Now())

	asPerson := func(method, path string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder { return dispatchRequest(t, rig.handler, method, path, body, person) }
	}
	by := func(token, method, path string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder { return rig.serve(caller.presenting(t, method, path, token, body)) }
	}
	inside := func(asked *http.Request, gate func(context.Context) error) func() *httptest.ResponseRecorder {
		return gates.inside(rig.served, asked, func(r *http.Request) error {
			caller, _, err := rig.served.optionalActor(r)
			if err != nil {
				return err
			}
			r = requestWithViewer(r, caller)
			if _, err := rig.served.requestViewer(r.Context()); err != nil {
				return err
			}
			return gate(r.Context())
		})
	}
	token := mintPersonalToken(t, rig.handler, person, "on the page", nil)
	readOnly := mintPersonalToken(t, rig.handler, person, "that only reads", []string{model.ScopeRead})
	unscoped := mintPersonalToken(t, rig.handler, person, "that holds no scope", []string{})
	another := mintPersonalToken(t, rig.handler, "alice", "of another person", nil)
	scopes := map[string]any{"scopes": []string{model.ScopePerson}}
	byToken := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
	byToken.Header.Set("Authorization", "Bearer "+token.Token)
	byPersonal := func(token agentTokenResponse, method, path string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, method, path, body, token.Token)
		}
	}
	child := func(title string) map[string]any {
		return map[string]any{"project": own.key, "title": title, "parent": parent, "blocked_by": []string{own.issue}, "force": true}
	}
	return []gateRow{
		{"a person's read of an issue", "api.(*server).sightOf", http.StatusOK, asPerson(http.MethodGet, issue, nil)},
		{"a person's read of an issue's subscribers", "api.issueProject", http.StatusOK, asPerson(http.MethodGet, issue+"/subscribers", nil)},
		{"a person's read of an issue's references", "api.(*server).sightOf", http.StatusOK, asPerson(http.MethodGet, issue+"/references", nil)},
		{"a person's read of an issue's events", "api.(*server).eventSeesUnknownReplySource", http.StatusOK, asPerson(http.MethodGet, issue+"/events", nil)},
		{"a person's read of what an issue waits on", "api.askSeen", http.StatusOK, asPerson(http.MethodGet, issue+"/legion", nil)},
		{"a person's read of the Legion board", "api.asksSeen", http.StatusOK, asPerson(http.MethodGet, "/api/v2/projects/"+own.key+"/legion/board", nil)},
		{"a person's read of what a Legion daemon reported", "api.repeatedObservations", http.StatusOK, asPerson(http.MethodGet, "/api/v2/projects/"+own.key+"/legion/observations?from="+
			url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))+"&to="+url.QueryEscape(time.Now().Add(time.Hour).UTC().Format(time.RFC3339)), nil)},
		{"a person's read of every project's admission block", "api.missesProject", http.StatusOK, asPerson(http.MethodGet, "/api/v2/legion/admission-blocks", nil)},
		{"a person's read of an ask", "api.readAskSeen", http.StatusOK, asPerson(http.MethodGet, "/api/v1/asks/"+own.ask, nil)},
		{"a person's read of a comment's followers", "api.commentProject", http.StatusOK, asPerson(http.MethodGet, "/api/v1/comments/"+own.comment+"/followers", nil)},
		{"a person's read of their mark on a document", "api.artifactProject", http.StatusOK, asPerson(http.MethodGet, "/api/v1/me/documents/"+own.document+"/read", nil)},
		{"a person's read of a deleted document's block", "api.hidesBlock", http.StatusGone, asPerson(http.MethodGet, "/api/v1/references?to="+url.QueryEscape(goneBlock), nil)},
		{"a person's read of the search's coverage", "api.(*server).searchCoverage", http.StatusNotFound, asPerson(http.MethodGet, "/api/v1/search/coverage", nil)},
		{"a person's read of the roster", "api.(*server).addOwnedPodSessions", http.StatusOK, asPerson(http.MethodGet, "/api/v1/agents", nil)},
		{"a person's read of the pods of a session they see and of one their pod runs", "api.(*server).addOwnedPodSessions", http.StatusOK,
			asPerson(http.MethodGet, "/api/v2/agents/pods?id=ses-seen&id=ses-of-a-pod", nil)},
		{"a person's read of the roster, where an agent's role names a hidden project", "api.(*server).withoutHiddenRoles", http.StatusOK, asPerson(http.MethodGet, "/api/v1/agents", nil)},
		{"a person's read of that agent's state", "api.(*server).withoutHiddenRoles", http.StatusOK,
			asPerson(http.MethodGet, "/api/v2/agents/states?id=ses-of-a-pod", nil)},
		{"a person's marks on a document", "api.(*server).hiddenDocuments", http.StatusOK, asPerson(http.MethodPatch, "/api/v2/me/marks",
			map[string]any{"items": []map[string]any{{"kind": "document", "id": own.document, "read_version": 1}}})},
		{"a person's marks on an ask", "api.(*server).unseenAsks", http.StatusOK, asPerson(http.MethodPatch, "/api/v2/me/marks",
			map[string]any{"items": []map[string]any{{"kind": "ask", "id": own.ask, "snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}}})},
		{"a person's first device", "api.(*server).postPushSubscription", http.StatusOK, func() *httptest.ResponseRecorder {
			return pushTestRequest(t, rig.handler, http.MethodPost, pushSubscriptionsPath, person, testServerURL, pushTestBody(pushTestEndpoint, "Phone"))
		}},
		{"a person's create under a parent, behind a blocker", "api.seenIssueKeys", http.StatusCreated, asPerson(http.MethodPost, "/api/v1/issues", child("By a person"))},
		{"a credential's create under a parent, behind a blocker", "api.readCreateParent", http.StatusCreated, by(scopedToken, http.MethodPost, "/api/v1/issues", child("By a credential"))},
		{"a person's create, sent again with its key", "api.readsEveryIssue", http.StatusCreated, func() *httptest.ResponseRecorder {
			var response *httptest.ResponseRecorder
			for range 2 {
				again := newDispatchRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": own.key, "title": "Sent twice"}, person)
				again.Header.Set(contracts.IdempotencyKeyHeader, "a-create-sent-twice")
				response = httptest.NewRecorder()
				rig.handler.ServeHTTP(response, again)
			}
			return response
		}},
		{"a credential's create in its project", "api.projectVisibility", http.StatusCreated, by(scopedToken, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": own.key, "title": "Alone", "force": true})},
		{"a person's read of the coverage of an issue with children", "api.seenDescendants", http.StatusOK, asPerson(http.MethodGet, "/api/v1/issues/"+parent+"/coverage", nil)},
		{"a credential's change of a blocker", "api.readDependencyKeys", http.StatusOK, by(scopedToken, http.MethodPatch, issue, map[string]any{"parent": parent})},
		{"a person's comment, whose answer names who it reaches", "api.(*server).seenWriteEvents", http.StatusCreated, asPerson(http.MethodPost, issue+"/comments", map[string]any{"body": "Who reads this?"})},
		{"a credential's comment on an issue", "api.issueProject", http.StatusCreated, by(scopedToken, http.MethodPost, issue+"/comments", map[string]any{"body": "Seen."})},
		{"a credential's change of an issue's status", "api.issueProject", http.StatusOK, by(scopedToken, http.MethodPost, issue+"/status-change", map[string]any{"status": "todo"})},
		{"a credential's result of a check", "api.issueProject", http.StatusOK, by(scopedToken, http.MethodPost, issue+"/results/dry-run", resultBody("k1", "pass", headCommit, nil))},
		{"a credential's close of a merged issue that its person does not see", "api.listedIssueProject", http.StatusConflict, by(unseen, http.MethodPost, "/api/v1/issues/"+hidden.issue+"/status-change", map[string]any{"status": "done"})},
		{"a credential's retraction of a result", "api.issueProject", http.StatusCreated, by(scopedToken, http.MethodPost, "/api/v1/results/"+own.result+"/retract", map[string]any{"reason": "It read another commit."})},
		{"a credential's read of a head's checks", "api.(*server).getCIVerification", http.StatusNotFound, by(scopedToken, http.MethodGet, ciVerificationPath("v1", own.issue, ciVerificationHead()), nil)},
		{"an approve-only token's answer to an ask", "api.(*server).askKind", http.StatusForbidden, func() *httptest.ResponseRecorder {
			answer := caller.presenting(t, http.MethodPost, "/api/v1/asks/"+own.ask+"/answer", approver, map[string]any{"text": "This way.", "expected_edited_at": nil})
			answer.Header.Set(contracts.IdempotencyKeyHeader, "an-approve-only-answer")
			return rig.serve(answer)
		}},
		{"a delegated token's reply to a comment", "api.commentProject", http.StatusCreated, by(delegated, http.MethodPost, issue+"/comments", map[string]any{"body": "Agreed.", "reply_to": own.comment})},
		{"a controller's write of its project's assignee", "api.lockProjectP0ControllerMatch", http.StatusOK, by(controller, http.MethodPut, "/api/v1/projects/"+own.key+"/default-assignee", map[string]any{"assignee": brokerTestPerson})},
		{"a controller's create of a P0 issue", "api.projectP0ControllerMatches", http.StatusCreated, by(controller, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": own.key, "title": "At once", "priority": 0, "force": true})},
		{"a personal token's sign-in to the page", "api.(*server).lookUpPersonalToken", http.StatusOK, inside(byToken, func(context.Context) error { return nil })},
		{"a read-only token's comment, which the limited-token gate refuses", "api.(*server).lookUpPersonalToken", http.StatusForbidden,
			byPersonal(readOnly, http.MethodPost, issue+"/comments", map[string]any{"body": "It only reads."})},
		{"a token's marks with no scope, which the scope gate refuses", "api.(*server).lookUpPersonalToken", http.StatusForbidden,
			byPersonal(unscoped, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{{"kind": "document", "id": own.document, "read_version": 1}}})},
		{"a person's change of their token's scopes", "api.(*server).requireAgentTokenV2", http.StatusOK, asPerson(http.MethodPatch, "/api/v2/me/agent-tokens/"+token.ID, scopes)},
		{"a person's revocation of another person's token", "api.(*server).requireAgentTokenV2", http.StatusNotFound, asPerson(http.MethodDelete, "/api/v2/me/agent-tokens/"+another.ID, nil)},
		{"a person's change of their read-only token's scopes", "api.(*server).updateAgentTokenScopesFrom", http.StatusBadRequest, asPerson(http.MethodPatch, "/api/v1/me/agent-tokens/"+readOnly.ID, scopes)},
		{"a write made for a run of the command bar", "api.(*server).readLiveGoingRun", http.StatusNotFound, func() *httptest.ResponseRecorder {
			asked := newDispatchRequest(t, http.MethodPost, issue+"/comments", map[string]any{"body": "For a run."}, person)
			asked.Header.Set(contracts.GoingRunHeader, uuid.NewString())
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, asked)
			return response
		}},
		{"a person's read of a person's page", "api.(*server).readPersonNodes", http.StatusOK, asPerson(http.MethodGet, "/api/v1/people/"+brokerTestPerson+"/nodes", nil)},
		{"a daemon's read of a run's report", "api.readReportProject", http.StatusNotFound, by("daemon-"+own.key, http.MethodGet, "/api/v2/issues/"+own.issue+"/runs/"+uuid.NewString()+"/report", nil)},
		{"a person's search for related work, an issue left out", "api.(*server).requireProjectIssue", http.StatusOK, asPerson(http.MethodPost, "/api/v1/projects/"+own.key+"/related",
			map[string]any{"title": "The parent", "exclude_issue": own.issue, "keywords_only": true})},
		{"a person's read of the children of an issue", "api.issueTreeRoot", http.StatusOK, asPerson(http.MethodGet, "/api/v2/issues/"+parent+"/tree?kind=issue", nil)},
		{"a person's read of the children of an issue, behind blockers", "api.visibleTreeBlockers", http.StatusOK, asPerson(http.MethodGet, "/api/v2/issues/"+parent+"/tree?kind=issue", nil)},
		{"a person's order of issues to deliver", "deliveryrank.loadAcross", http.StatusOK, asPerson(http.MethodPost, "/api/v2/delivery-rank", map[string]any{"issues": []string{own.issue}})},
		{"a write on a node no issue holds", "api.findWrittenNode", http.StatusNotFound, inside(newDispatchRequest(t, http.MethodGet, "/", nil, person), func(ctx context.Context) error {
			caller := model.BrowserActor(person)
			ctx = withRequestViewer(ctx, caller)
			reader, err := rig.served.graphReader(ctx, caller)
			if err == nil {
				_, _, err = findWrittenNode(ctx, rig.served.deps.Store.Pool, reader.Reader(), own.issue, "comment/"+uuid.NewString())
			}
			return err
		})},
		{"a definition of an ask's words", "api.readAskSeen", http.StatusOK, inside(newDispatchRequest(t, http.MethodGet, "/", nil, person), func(ctx context.Context) error {
			_, err := rig.served.defineSubject(ctx, defineInput{AskID: own.ask}, person, []string{"way"})
			return err
		})},
		{"a spec form's finding in another document", "api.specFormHeldFrom", http.StatusOK, inside(newDispatchRequest(t, http.MethodGet, "/", nil, person), func(ctx context.Context) error {
			_, _, _, err := specFormAnswerFor(ctx, rig.served.deps.Store.Pool, gone.ID, nil, []specFormFinding{{ArtifactID: own.document}}, specFormList{})
			return err
		})},
	}
}

func planGateRows(t *testing.T, gates *gateReads) []gateRow {
	w := newCookieCommandWitness(t, testServerOptions{store: storetest.TracedStore(t, storetest.Open(t), gates), metrics: metrics.New(), serve: gates.serve})
	createTestIssue(t, w.bob, "HIDE", "Out of alice's sight")
	seedExec(t, w.db, "another person's project made private", `update projects set owner = $1, visibility = 'private' where key = 'HIDE'`, commandWitnessBob)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	ask := decodeBody[struct{ ID string }](t, dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Which chart is next?"}, "")).ID
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"),
		agentwire.PlanChange{Tool: "dispatch_issue", Arguments: commandJSON(t, map[string]any{"project": commandWitnessProject, "title": "Draw the next chart"})})
	var plan goingplan.Plan
	approve := func() *httptest.ResponseRecorder {
		asked := newDispatchRequest(t, http.MethodPut, path+"/plan-review", map[string]any{
			"decision": "approve", "plan": plan.Number, "version": plan.Version,
			"rows": []commandTick{{Row: 0, Tick: true}, {Row: 1, Tick: true}},
		}, "")
		asked.Header.Set(contracts.IdempotencyKeyHeader, "one-approval")
		response := httptest.NewRecorder()
		w.alice.ServeHTTP(response, asked)
		return response
	}
	undo := func() *httptest.ResponseRecorder {
		asked := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
		asked.Header.Set(contracts.IdempotencyKeyHeader, "one-undo")
		response := httptest.NewRecorder()
		w.alice.ServeHTTP(response, asked)
		return response
	}
	follow := newDispatchRequest(t, http.MethodGet, "/", nil, "")
	follow.AddCookie(w.aliceCookie)
	return []gateRow{
		{"a person's read of the GitHub account their sign-in linked", "api.TimePrincipal", http.StatusOK, func() *httptest.ResponseRecorder {
			return dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/me/github-account", nil, "")
		}},
		{"a person's read of a run's plan", "api.(*planBackend).issue", http.StatusOK, func() *httptest.ResponseRecorder {
			response := dispatchRequest(t, w.alice, http.MethodGet, path+"/plan", nil, "")
			plan = decodeBody[goingplan.Plan](t, response)
			return response
		}},
		{"a person's approval of a plan's rows", "api.(*planBackend).project", http.StatusOK, func() *httptest.ResponseRecorder {
			response := approve()
			applyCommandRows(t, client, plan.Run, []int{0, 1})
			return response
		}},
		{"the same approval, sent again", "api.(*server).requireOwnGoingRun", http.StatusOK, approve},
		{"what its rows name, read again", "api.(*planBackend).issue", http.StatusOK, approve},
		{"their sign-in, read again", "api.(*server).ownGoingSignInStands", http.StatusOK, approve},
		{"a person's stream of a run's events", "api.(*server).requireOwnGoingRun", http.StatusOK, func() *httptest.ResponseRecorder {
			return dispatchRequest(t, w.alice, http.MethodGet, path+"/events", nil, "")
		}},
		{"a person's undo of a plan", "api.(*planBackend).issue", http.StatusOK, undo},
		{"the same undo, sent again", "api.storedGoingReversalVisible", http.StatusOK, undo},
		{"the issues that undo names", "api.(*planBackend).visibleIssues", http.StatusOK, undo},
		{"a plan's follow of an ask", "api.(*planBackend).ask", http.StatusOK, gates.inside(w.server, follow, func(r *http.Request) error {
			person, _, err := w.server.optionalActor(r)
			if err != nil {
				return err
			}
			r = requestWithViewer(r, person)
			reader, err := w.server.goingPlanReader(r.Context(), w.server.deps.Store.Pool, person)
			if err != nil {
				return err
			}
			_, err = reader.ask(r.Context(), ask)
			return err
		})},
	}
}

func snippetGateRows(t *testing.T, gates *gateReads) []gateRow {
	database := storetest.Open(t)
	rig := snippetRigOn(t, testServerOptions{
		store: storetest.TracedStore(t, database, gates), metrics: metrics.New(), serve: gates.serve,
		identity: &onePrincipalIdentity{header: headerIdentity(database), login: "alice", principal: drivePrincipal},
	})
	rig.github.private = true
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	linkGitHubAccount(t, database, "alice", drivePrincipal, "a-linked-token-not-a-secret", "a-refresh-token-not-a-secret")
	seedPeople(t, database, "bob")
	read := func(login string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, snippetTarget(snippetRepository, snippetCommit, "main.go", 10, 20), nil, login)
		}
	}
	return []gateRow{
		{"a person's snippet of a repository no project they see names", "api.(*server).getGitHubSnippet", http.StatusOK, read("bob")},
		{"a person's snippet through their linked account", "api.(*server).linkedConnection", http.StatusOK, read("alice")},
		{"their linked account's token", "api.(*server).snippetReader", http.StatusOK, read("alice")},
		{"their linked account, read again", "api.(*server).currentSnippetReader", http.StatusOK, read("alice")},
		{"what they may see of the repository", "api.snippetAuthority", http.StatusOK, read("alice")},
	}
}

func limitedMemberGateRows(t *testing.T, gates *gateReads) []gateRow {
	f := newNamedPersonFixtureOn(t, testServerOptions{metrics: metrics.New(), tracer: gates, serve: gates.serve})
	ask := f.openAsk(t, f.issue)
	issue := "/api/v1/issues/" + f.issue
	created := f.send(t, http.MethodPost, issue+"/artifacts", map[string]string{"name": "draft.md", "content": "# Draft"}, accessOwner)
	namedPersonStatus(t, "create a readable draft", created, http.StatusCreated)
	document := decodeBody[artifactUploadResponse](t, created).Artifact.ID
	send := func(method, path string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder { return f.send(t, method, path, body, accessRestricted) }
	}
	atPresentCut := func(path string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return f.send(t, http.MethodGet, path+"?as_of="+url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano)), nil, accessRestricted)
		}
	}
	timed := &server{deps: f.deps}
	timed.authSeconds = registerAuthSeconds(metrics.New())
	limited := model.Viewer{Person: accessRestricted, Restricted: true, Sees: []string{namedPersonProject}}
	asked := httptest.NewRequest(http.MethodPost, "/", nil)
	asked = asked.WithContext(withHeldViewer(asked.Context(), limited))
	inside := func(gate func(context.Context) error) func() *httptest.ResponseRecorder {
		return gates.inside(timed, asked, func(r *http.Request) error { return gate(r.Context()) })
	}
	return []gateRow{
		{"their issue given to another person", "api.(*server).allowedProjectLogin", http.StatusOK, send(http.MethodPatch, issue, map[string]any{"assignee": namedPersonAuthor})},
		{"their mention of another person", "api.visiblePersonMentions", http.StatusCreated, send(http.MethodPost, issue+"/comments",
			map[string]any{"body": "The notes are ready.", "mentions": []map[string]string{{"target": "person:" + namedPersonAuthor}}})},
		{"their read of an issue's events", "api.(*namedPeopleFilter).names", http.StatusOK, send(http.MethodGet, issue+"/events", nil)},
		{"their edit beside another person's", "api.(*server).participantsSeen", http.StatusConflict, inside(func(context.Context) error {
			return &docs.ErrEditLost{ArtifactID: document, Participants: []model.Actor{{Kind: "user", ID: namedPersonAuthor}}}
		})},
		{"their read of an ask at a past time", "api.readAskSeen", http.StatusOK, atPresentCut("/api/v1/asks/" + ask)},
		{"their read of an issue's asks at a past time", "api.(*server).sightOf", http.StatusOK, atPresentCut(issue + "/asks")},
		{"their read of a past ask", "api.(*server).leaveOutPastWaitingOn", http.StatusOK, inside(func(ctx context.Context) error {
			past := asof.WithCut(ctx, asof.CutAt(time.Now()))
			return timed.leaveOutPastWaitingOn(past, []model.Ask{{ID: ask, WaitingOnPerson: accessRestricted}}, func(int) string { return "" })
		})},
	}
}

func resultsTokenGateRows(t *testing.T, gates *gateReads) []gateRow {
	rig := newSpecResultsRigOn(t, testServerOptions{metrics: metrics.New(), tracer: gates, serve: gates.serve})
	token := rig.token(nil)
	return []gateRow{
		{"a job's result for the project of its repository", "api.(*server).recordSpecCheckResult", http.StatusCreated, func() *httptest.ResponseRecorder {
			return rig.post(t, specResultsProject, token, passOf(probeCheck))
		}},
	}
}
