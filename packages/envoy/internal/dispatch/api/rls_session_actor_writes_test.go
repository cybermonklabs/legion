package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// refusedStatements is a tracer that keeps every statement Postgres refused on the pool it
// traces, sent on its own or in a batch: the server's message, its SQLSTATE and the head of its
// SQL. A statement refused only because an earlier one aborted its transaction (25P02) says
// nothing of its own and is left out. A write that row security refuses answers as a missing
// object does, so its refusal here is how a test names the statement behind that answer.
type refusedStatements struct {
	mu      sync.Mutex
	refused []string
}

// refusedStatementSQL carries a statement's SQL from its start to its end.
type refusedStatementSQL struct{}

func (r *refusedStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, refusedStatementSQL{}, data.SQL)
}

func (r *refusedStatements) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	sql, _ := ctx.Value(refusedStatementSQL{}).(string)
	r.keep(sql, data.Err)
}

func (r *refusedStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *refusedStatements) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.keep(data.SQL, data.Err)
}

func (r *refusedStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (r *refusedStatements) keep(sql string, err error) {
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.Code == "25P02" {
		return
	}
	statement := strings.Join(strings.Fields(sql), " ")
	if len(statement) > 160 {
		statement = statement[:160] + "…"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refused = append(r.refused, fmt.Sprintf("%s (SQLSTATE %s) :: %s", refusal.Message, refusal.Code, statement))
}

// count is how many refusals r holds so far.
func (r *refusedStatements) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.refused)
}

// since is the refusals r kept after the first from, one to a line, or a line saying there were
// none.
func (r *refusedStatements) since(from int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.refused) <= from {
		return "(no statement refused)"
	}
	return strings.Join(r.refused[from:], "\n\t")
}

// TestASessionNamedInTheBodyWritesAPublicProjectWhileAProjectIsPrivate (INFRA-6168 R2 and R3;
// INFRA-3862 r-visibility-rule and r-unchanged-when-unused): a session that a shared-token request
// names only in its body comments on a public issue as it did while every project was public once
// another project is private. Such a request's viewer is the shared token's, open and seeing every
// public project, and not the session, which wrote in no project a tie records
// (access.SessionClause), so graph_nodes' policy refused the insert of the session's own node
// (dispatch_node_visible) and the comment answered 404. The write states the session's node and
// its actor facts as the owner inside its own transaction (graphstore.QueueAuthored).
//
// The comment is written as ses_pangolin0001 and as a session with no earlier row, first with every
// project public and then with HUSH private, and each answers 201. The session's node, moved onto
// an event, and the comment's authored_by to it are stored, and each viewer reads them exactly
// where SessionClause admits the session (dispatch_session_visible under that viewer): the session
// itself reads both, and bob, lena and una, whom it does not admit, read neither.
//
// A session with no earlier row follows, in each phase, an ask a process of the release before
// stored with no node (its row written straight to the table, naming none), as a follow by the
// write's own session is held in its name (graphstore.InNameOfActor): no followed_by names the
// session's node, since the ask has no node to state it from, and the follow still answers 204,
// its node moved onto the follow's event.
func TestASessionNamedInTheBodyWritesAPublicProjectWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	refused := &refusedStatements{}
	server := newRLSServer(t, database, rlsServerConfig{requestTracer: refused})
	for _, project := range []string{rlsOpen, rlsHush} {
		server.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
	}
	issue := createdIssue(t, "file OPEN's issue", server.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsOpen, "title": "The pangolin lantern issue", "force": true,
	}))
	type written struct{ session, comment string }
	var comments []written
	comment := func(when, session string) {
		t.Helper()
		before := refused.count()
		response := sessionRequest(t, server.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "A session's remark " + when + ".", "actor": map[string]any{"kind": "session", "id": session},
		})
		if response.Code != http.StatusCreated {
			t.Errorf("%s comments on %s %s: status=%d body=%s, want 201; the request store refused:\n\t%s",
				session, issue.Key, when, response.Code, cutBody(response.Body.String()), refused.since(before))
			return
		}
		comments = append(comments, written{session: session, comment: decodeBody[model.Comment](t, response).ID})
	}
	type followed struct{ session, ask string }
	var follows []followed
	follow := func(when, session string) {
		t.Helper()
		var ask string
		if err := database.Pool.QueryRow(context.Background(), `
			insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text
		`, issue.Key, "Which ask of the release before is followed "+when+"?").Scan(&ask); err != nil {
			t.Fatalf("store an ask with no node: %v", err)
		}
		before := refused.count()
		response := sessionRequest(t, server.handler, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+session, map[string]any{
			"actor": map[string]any{"kind": "session", "id": session},
		})
		if response.Code != http.StatusNoContent {
			t.Errorf("%s follows ask %s, which has no node, %s: status=%d body=%s, want 204; the request store refused:\n\t%s",
				session, ask, when, response.Code, cutBody(response.Body.String()), refused.since(before))
			return
		}
		follows = append(follows, followed{session: session, ask: ask})
	}
	comment("while every project is public", "ses_pangolin0001")
	comment("while every project is public", "ses_fresh0001")
	follow("while every project is public", "ses_follower0001")
	makeRLSPrivate(t, database, server.deps.Events, rlsHush)
	comment("while HUSH is private", "ses_pangolin0001")
	comment("while HUSH is private", "ses_fresh0002")
	follow("while HUSH is private", "ses_follower0002")
	if t.Failed() {
		t.FailNow()
	}

	ctx := context.Background()
	count := func(t *testing.T, ctx context.Context, q store.Queryer, sql string, args ...any) int {
		t.Helper()
		var n int
		if err := q.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatalf("count (%s): %v", strings.Join(strings.Fields(sql), " "), err)
		}
		return n
	}
	const sessionNode = `select count(*) from graph_nodes where kind = 'session' and id = $1`
	const authoredBy = `select count(*) from graph_tuples
		where from_kind = 'comment' and from_id = $1 and kind = 'authored_by' and to_kind = 'session' and to_id = $2 and asserted`
	for _, written := range comments {
		// A node the move onto its event missed would keep the node write's mark, a negative
		// source_event.
		if stored := count(t, ctx, database.Pool, sessionNode+` and source_event > 0`, written.session); stored != 1 {
			t.Errorf("the store holds %d nodes of %s caused by an event, want 1", stored, written.session)
		}
		if stored := count(t, ctx, database.Pool, authoredBy, written.comment, written.session); stored != 1 {
			t.Errorf("comment %s holds %d authored_by tuples to %s, want 1", written.comment, stored, written.session)
		}
	}
	for _, follow := range follows {
		if stored := count(t, ctx, database.Pool, sessionNode+` and source_event > 0`, follow.session); stored != 1 {
			t.Errorf("the store holds %d nodes of %s caused by an event, want 1", stored, follow.session)
		}
		if stored := count(t, ctx, database.Pool, `select count(*) from ask_followers where ask_id = $1 and session_id = $2`, follow.ask, follow.session); stored != 1 {
			t.Errorf("ask %s holds %d follower rows of %s, want 1", follow.ask, stored, follow.session)
		}
	}

	viewers := []struct {
		who    string
		viewer func(session string) model.Viewer
	}{
		{"the session itself", func(session string) model.Viewer {
			return model.Viewer{Session: session, Open: true, Sees: []string{rlsOpen}, AnyPrivate: true}
		}},
		{"bob, an open member who sees OPEN", func(string) model.Viewer {
			return model.Viewer{Person: rlsMember, Open: true, Sees: []string{rlsOpen}, AnyPrivate: true}
		}},
		{"lena, a limited member whose list names OPEN", func(string) model.Viewer {
			return model.Viewer{Person: rlsGrouped, Restricted: true, Sees: []string{rlsOpen}, AnyPrivate: true}
		}},
		{"una, a limited member who sees no project", func(string) model.Viewer {
			return model.Viewer{Person: rlsUnlisted, Restricted: true, AnyPrivate: true}
		}},
	}
	var admitted, refusedSight int
	for _, written := range comments {
		for _, read := range viewers {
			as := store.WithViewer(ctx, read.viewer(written.session))
			var admits bool
			if err := server.deps.Store.Pool.QueryRow(as, `select dispatch_session_visible($1)`, written.session).Scan(&admits); err != nil {
				t.Fatalf("read whether %s's viewer admits %s: %v", read.who, written.session, err)
			}
			seesComment := count(t, as, server.deps.Store.Pool, `select count(*) from graph_nodes where kind = 'comment' and id = $1`, written.comment) == 1
			wantNode, wantFact := 0, 0
			if admits {
				admitted++
				wantNode = 1
				if seesComment {
					wantFact = 1
				}
			} else {
				refusedSight++
			}
			got := []int{count(t, as, server.deps.Store.Pool, sessionNode, written.session), count(t, as, server.deps.Store.Pool, authoredBy, written.comment, written.session)}
			if want := []int{wantNode, wantFact}; !slices.Equal(got, want) {
				t.Errorf("%s (SessionClause admits %s: %t) reads [%s's node; comment %s's authored_by to it] %v, want %v",
					read.who, written.session, admits, written.session, written.comment, got, want)
			}
		}
	}
	if admitted == 0 || refusedSight == 0 {
		t.Errorf("of the viewers' reads SessionClause admitted %d and refused %d: the row needs a viewer of each to say what it says",
			admitted, refusedSight)
	}
}

// sessionActorWrite is how TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic makes one
// route's write as a session a shared-token request names in its body.
type sessionActorWrite struct {
	// setup makes what the write names, on the phase's public project (actorSweep.project), and
	// answers the request, whose actor is session unless the request names another.
	setup func(t *testing.T, sweep *actorSweep, session string) actorRequest
	// refused is the status the route answers such a session with every project public where that
	// is no 2xx, and why its answer is that status; zero and empty for a route that writes.
	refused int
	why     string
}

// actorRequest is the request one sweep write sends: its path values, its body, to which the
// sweep adds the actor, and, where the write must be made by a session of its own, that session.
// file, where it is set, sends the body as a multipart upload of a text file of that name, each
// member a field and the actor its JSON, as an agent uploads a file.
type actorRequest struct {
	path    map[string]string
	body    map[string]any
	session string
	file    string
}

// sent is request's body as the sweep sends it, its actor named session.
func (request actorRequest) sent(t *testing.T, session string) any {
	t.Helper()
	body := maps.Clone(request.body)
	if body == nil {
		body = map[string]any{}
	}
	body["actor"] = map[string]any{"kind": "session", "id": session}
	if request.file == "" {
		return body
	}
	fields := map[string]string{}
	for name, value := range body {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode the upload's %s: %v", name, err)
		}
		if text, isText := value.(string); isText {
			encoded = []byte(text)
		}
		fields[name] = string(encoded)
	}
	return tourUpload{Fields: fields, Filename: request.file, ContentType: "text/plain", Content: []byte("A file the sweep's session uploads.\n")}
}

// actorSweep is the sweep's world: the route tour's server, with its listener, GitHub and secrets
// broker faked, on a traced database, the public project each phase writes on, and the counter
// every name the sweep makes is numbered by.
type actorSweep struct {
	*routeTour
	refused *refusedStatements
	project string
}

// as is session's write under the shared token, the session named in body's actor, failing t
// unless it answers want.
func (s *actorSweep) as(t *testing.T, session, method, target string, body map[string]any, want int) *httptest.ResponseRecorder {
	t.Helper()
	before := s.refused.count()
	body["actor"] = map[string]any{"kind": "session", "id": session}
	var response *httptest.ResponseRecorder
	switch {
	case strings.HasPrefix(session, legionDaemonSessionPrefix) && s.daemonSend != nil:
		response = s.daemonSend(t, method, target, body)
	case s.sessionSend != nil:
		response = s.sessionSend(t, method, target, body)
	default:
		response = sessionRequest(t, s.handler, method, target, body)
	}
	if response.Code != want {
		t.Fatalf("%s %s as %s: status=%d body=%s, want %d; refused:\n\t%s",
			method, target, session, response.Code, cutBody(response.Body.String()), want, s.refused.since(before))
	}
	return response
}

// next is a number no other name the sweep makes holds.
func (s *actorSweep) next() int { return int(s.keys.Add(1)) }

// issue files an issue on the phase's project, as alice, answering it once its spec owes no
// settlement.
func (s *actorSweep) issue(t *testing.T) tourIssue {
	t.Helper()
	created := dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": s.project, "title": fmt.Sprintf("The sweep's issue %d", s.next()),
		"spec": "# Spec\n\nA passage the sweep reads.\n", "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("file an issue on %s: %d %s", s.project, created.Code, created.Body.String())
	}
	issue := decodeBody[tourIssue](t, created)
	awaitSettled(t, s.database, issue.Document)
	return issue
}

// newProject makes a public project of its own, as alice, for a write that changes a project's
// settings, answering its key.
func (s *actorSweep) newProject(t *testing.T) string {
	t.Helper()
	if s.fixedProject != "" {
		return s.fixedProject
	}
	key := fmt.Sprintf("SWP%d", s.next())
	if created := dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": key, "name": "The sweep's " + key + " project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", key, created.Code, created.Body.String())
	}
	return key
}

// document makes a project document on the phase's project, as alice, answering its id once it
// owes no settlement.
func (s *actorSweep) document(t *testing.T) string {
	t.Helper()
	id := createProjectDocument(t, s.handler, s.project, fmt.Sprintf("sweep-notes-%d.md", s.next()), "# Notes\n\nA passage the sweep reads.").ID
	awaitSettled(t, s.database, id)
	return id
}

// comment, ask and message are session's own comment, ask and message on issue, answering each's
// id; aliceAsk is alice's ask.
func (s *actorSweep) comment(t *testing.T, issue tourIssue, session string) string {
	t.Helper()
	if s.fixedProject != "" {
		return s.routeTour.comment(t, issue)
	}
	return idOf(t, "session comment", s.as(t, session, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "A remark of the session's own."}, http.StatusCreated))
}

func (s *actorSweep) ask(t *testing.T, issue tourIssue, session string) string {
	t.Helper()
	return idOf(t, "session ask", s.as(t, session, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": "Which way does the sweep go?"}, http.StatusCreated))
}

func (s *actorSweep) message(t *testing.T, issue tourIssue, session string) string {
	t.Helper()
	if s.fixedProject != "" {
		return s.routeTour.targetedMessage(t, issue)
	}
	return idOf(t, "session message", s.as(t, session, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Is the sweep green?", "target": "session:" + s.recipientID(), "delivery": "btw",
	}, http.StatusCreated))
}

func (s *actorSweep) aliceAsk(t *testing.T, issue tourIssue) string {
	t.Helper()
	created := dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": "Which way does alice go?"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("alice's ask on %s: %d %s", issue.Key, created.Code, created.Body.String())
	}
	return idOf(t, "alice's ask", created)
}

// tie records that session worked in each of projects (session_projects), as the later slice's
// backfill records the sessions that wrote there.
func (s *actorSweep) tie(t *testing.T, session string, projects ...string) {
	t.Helper()
	for _, project := range projects {
		if _, err := s.database.Pool.Exec(t.Context(), `
			insert into session_projects (session_id, project_key, first_at) values ($1, $2, now()) on conflict do nothing
		`, session, project); err != nil {
			t.Fatalf("tie %s to %s: %v", session, project, err)
		}
	}
	// The person the session acts for, as a broker-issued token's write ties it (access.TieSession):
	// bob, a full member who sees no private project, whom a conversation with the session is read
	// through (access.SessionContentClause).
	if _, err := s.database.Pool.Exec(t.Context(), `
		insert into session_owners (session_id, login) values ($1, 'bob') on conflict do nothing
	`, session); err != nil {
		t.Fatalf("tie %s to bob: %v", session, err)
	}
}

// seenSession is a session of its own tied to the phase's project (tie), which every viewer that
// sees that project sees: a session group's member, or the agent whose conversation a file goes in.
func (s *actorSweep) seenSession(t *testing.T) string {
	t.Helper()
	if s.freshGroupSession != nil {
		return s.freshGroupSession(t)
	}
	session := fmt.Sprintf("ses_sweep_seen_%d", s.next())
	s.tie(t, session, s.project)
	return session
}

// group makes alice's session group of one member (seenSession), answering its id.
func (s *actorSweep) group(t *testing.T) string {
	t.Helper()
	created := dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": "sweep group " + uuid.NewString(), "sessions": []string{s.seenSession(t)},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create a session group: %d %s", created.Code, created.Body.String())
	}
	return idOf(t, "session group", created)
}

// takesSessionActor reports whether request, the zero value of one Go type a route's body may be
// decoded into (routeRequestTypes), carries the `actor` member a bearer names its session in: a
// model.Actor, or a pointer to one, at the top of the body or promoted from a struct it embeds.
func takesSessionActor(request any) bool {
	return carriesActor(reflect.TypeOf(request))
}

func carriesActor(request reflect.Type) bool {
	for request != nil && request.Kind() == reflect.Pointer {
		request = request.Elem()
	}
	if request == nil || request.Kind() != reflect.Struct {
		return false
	}
	actor := reflect.TypeFor[model.Actor]()
	for index := range request.NumField() {
		field := request.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.Anonymous && name == "" {
			if carriesActor(field.Type) {
				return true
			}
			continue
		}
		member := field.Type
		for member.Kind() == reflect.Pointer {
			member = member.Elem()
		}
		if name == "actor" && member == actor {
			return true
		}
	}
	return false
}

// TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic (INFRA-6168 R2 and R3; INFRA-3862
// r-visibility-rule and r-unchanged-when-unused): every write route of the server whose body takes
// the actor a bearer names its session in answers that session's write under the shared token
// while one project is private as it answers it while every project is public. The routes are the
// server's own registered table (routes()), each kept whose method writes and one of whose request
// types carries a model.Actor member named actor (takesSessionActor), and every one of them has its
// write in sessionActorWrites, and that table names no other route, so a route added later fails
// this test until it is given its write.
//
// Each write is made twice, as a session with no earlier row (or, for a write only a given session
// may make, as that session: the session a delivery reached, a project's Legion daemon), on a
// public project of its own phase, with what it names made first: once while every project is
// public, then once SHUT is private. Its first answer is a 2xx, but where the table names the
// route's refusal and why, and its second answer is its first. Each route is logged with its two
// answers. The tie the later slice's backfill leaves is filled (session_projects_filled), as the
// rows of TestDispatchRLSReadsWritesAndSearch fill it, and a session a write names other than its
// actor - tourRecipient, which the writes deliver to and which answers them, and a session group's
// member - has worked in both public projects (session_projects), so every viewer that sees those
// projects sees it (access.SessionClause): whom a viewer sees is no part of this test. Every other
// session that writes as the actor has no tie at all.
func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic(t *testing.T) {
	t.Parallel()
	refused := &refusedStatements{}
	sweep := &actorSweep{routeTour: newRouteTourTraced(t, refused), refused: refused}
	if _, err := sweep.database.Pool.Exec(t.Context(), `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("fill the session ties: %v", err)
	}
	const private = "SHUT"
	phases := [2]struct{ name, project string }{{"every project public", "SWEEPA"}, {"one project private", "SWEEPB"}}
	for _, key := range []string{private, phases[0].project, phases[1].project} {
		if created := dispatchRequest(t, sweep.handler, http.MethodPost, "/api/v1/projects", map[string]any{
			"key": key, "name": "The " + key + " project",
		}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: %d %s", key, created.Code, created.Body.String())
		}
	}
	sweep.tie(t, tourRecipient, phases[0].project, phases[1].project)

	routes := map[string]apiRoute{}
	for _, route := range sweep.served.routes() {
		if route.Method != http.MethodGet && slices.ContainsFunc(routeRequestTypes(route), takesSessionActor) {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	writes := sessionActorWrites()
	var unwritten, unrouted, unexplained []string
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		write, named := writes[name]
		switch {
		case !named:
			unwritten = append(unwritten, name)
		case write.refused != 0 && len(routes[name].OAuthScopes) == 0:
			unexplained = append(unexplained, fmt.Sprintf("%s: %d, %s", name, write.refused, write.why))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(writes)) {
		if _, routed := routes[name]; !routed {
			unrouted = append(unrouted, name)
		}
	}
	if len(unwritten) > 0 {
		t.Errorf("%d of the server's %d write routes whose body takes a session actor have no write of the sweep:\n\t%s\n"+
			"Give each its write in sessionActorWrites.", len(unwritten), len(routes), strings.Join(unwritten, "\n\t"))
	}
	if len(unrouted) > 0 {
		t.Errorf("sessionActorWrites names %d routes the server registers no write taking a session actor for:\n\t%s",
			len(unrouted), strings.Join(unrouted, "\n\t"))
	}
	if len(unexplained) > 0 {
		t.Errorf("sessionActorWrites names a refusal of the shared token's scopes for routes that need no scope:\n\t%s",
			strings.Join(unexplained, "\n\t"))
	}
	if t.Failed() {
		t.FailNow()
	}

	names := slices.Sorted(maps.Keys(routes))
	answers := map[string]*[2]int{}
	for _, name := range names {
		answers[name] = &[2]int{}
	}
	for phase := range phases {
		if phase == 1 {
			makeRLSPrivate(t, sweep.database, sweep.served.deps.Events, private)
		}
		sweep.project = phases[phase].project
		for index, name := range names {
			route, write := routes[name], writes[name]
			t.Run(phases[phase].name+" "+name, func(t *testing.T) {
				session := fmt.Sprintf("ses_sweep%d_%03d", phase, index)
				request := write.setup(t, sweep, session)
				if request.session != "" {
					session = request.session
				}
				before := refused.count()
				response := sweep.send(t, route, tourRequest{Path: request.path, Body: request.sent(t, session), As: tourBearer("agent-token")}, "")
				answers[name][phase] = response.Code
				if want := sweepWant(write.refused, response.Code); response.Code != want {
					t.Errorf("answered %d %s, want %d; refused:\n\t%s", response.Code, cutBody(response.Body.String()), want, refused.since(before))
				}
			})
		}
	}
	var differing []string
	for _, name := range names {
		public, private := answers[name][0], answers[name][1]
		t.Logf("%s: %d with every project public, %d with one project private", name, public, private)
		switch write := writes[name]; {
		case write.refused != 0 && public != write.refused:
			differing = append(differing, fmt.Sprintf("%s answered %d with every project public, want %d (%s)", name, public, write.refused, write.why))
		case write.refused == 0 && (public < 200 || public > 299):
			differing = append(differing, fmt.Sprintf("%s answered %d with every project public, want a 2xx", name, public))
		}
		if private != public {
			differing = append(differing, fmt.Sprintf("%s answered %d with one project private, %d with every project public", name, private, public))
		}
	}
	if len(differing) > 0 {
		t.Errorf("%d answers of the %d routes differ from what they must be (0 is a write whose setup failed):\n\t%s",
			len(differing), len(names), strings.Join(differing, "\n\t"))
	}
}

// sweepWant is the status a sweep write must answer: refused where the table names one, and else
// the answer itself where it is a 2xx, or 200 where it is not, so a failing write's want reads as
// a success.
func sweepWant(refused, got int) int {
	switch {
	case refused != 0:
		return refused
	case got >= 200 && got <= 299:
		return got
	}
	return http.StatusOK
}

// sessionActorWrites is every route of TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic
// by "<method> <pattern>", with its write. A route both versions serve with one body is written by
// one write at each (both).
func sessionActorWrites() map[string]sessionActorWrite {
	writes := map[string]sessionActorWrite{}
	v1 := func(method, core string, write sessionActorWrite) { writes[method+" /api/v1"+core] = write }
	v2 := func(method, core string, write sessionActorWrite) { writes[method+" /api/v2"+core] = write }
	both := func(method, core string, write sessionActorWrite) {
		v1(method, core, write)
		v2(method, core, write)
	}
	// scoped is a route the shared token is refused before the route reads anything: it needs a
	// scope (OAuthScopes) that a credential holding none does not hold (gateRouteScopes).
	scoped := func(setup func(t *testing.T, sweep *actorSweep, session string) actorRequest) sessionActorWrite {
		return sessionActorWrite{setup: setup, refused: http.StatusForbidden,
			why: "the route needs the person scope, which the shared token does not hold: gateRouteScopes refuses it 403 OAUTH_SCOPE_REQUIRED before the handler"}
	}
	onIssue := func(body func(t *testing.T, sweep *actorSweep, issue tourIssue, session string) map[string]any) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			issue := sweep.issue(t)
			return actorRequest{path: map[string]string{"key": issue.Key}, body: body(t, sweep, issue, session)}
		}}
	}
	onSpec := func(body map[string]any) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{path: map[string]string{"id": sweep.issue(t).Document}, body: maps.Clone(body)}
		}}
	}
	onDocument := func(body map[string]any) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{path: map[string]string{"id": sweep.document(t)}, body: maps.Clone(body)}
		}}
	}
	onID := func(object func(t *testing.T, sweep *actorSweep, session string) string, body func() map[string]any) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			return actorRequest{path: map[string]string{"id": object(t, sweep, session)}, body: body()}
		}}
	}
	onProject := func(body func(t *testing.T, sweep *actorSweep) map[string]any) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{path: map[string]string{"key": sweep.newProject(t)}, body: body(t, sweep)}
		}}
	}
	none := func() map[string]any { return map[string]any{} }
	ownComment := func(t *testing.T, sweep *actorSweep, session string) string {
		return sweep.comment(t, sweep.issue(t), session)
	}
	ownAsk := func(t *testing.T, sweep *actorSweep, session string) string {
		return sweep.ask(t, sweep.issue(t), session)
	}
	ownMessage := func(t *testing.T, sweep *actorSweep, session string) string {
		return sweep.message(t, sweep.issue(t), session)
	}
	insertLine := func() map[string]any {
		return map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line the sweep adds."}}}
	}
	upload := func(sweep *actorSweep, name string) map[string]any {
		return map[string]any{"name": fmt.Sprintf("%s-%d.md", name, sweep.next()), "content": "# Notes\n\nWhat the sweep's session found.\n"}
	}
	// A delivery's answer is the answer of the session it reached, tourRecipient, the one session
	// the tour's listener holds.
	replyTo := func(object func(t *testing.T, sweep *actorSweep, issue tourIssue) string) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{
				path:    map[string]string{"id": object(t, sweep, sweep.issue(t))},
				body:    map[string]any{"attempt": 1, "body": "The sweep can ship."},
				session: sweep.recipientID(),
			}
		}}
	}
	mentioned := func(t *testing.T, sweep *actorSweep, issue tourIssue) string { return sweep.mentionedComment(t, issue) }
	targeted := func(t *testing.T, sweep *actorSweep, issue tourIssue) string { return sweep.targetedMessage(t, issue) }
	// A run's records, its plan and its role holders are written by its project's Legion daemon,
	// legion-daemon:<project>, whose session the shared token names in the body (isIssueDaemon).
	daemon := func(body func(t *testing.T, sweep *actorSweep, issue tourIssue, daemon string) (string, map[string]any)) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			issue := sweep.issue(t)
			session := legionDaemonSessionOf(issue.Key)
			id, written := body(t, sweep, issue, session)
			path := map[string]string{"key": issue.Key}
			if id != "" {
				path["id"] = id
			}
			return actorRequest{path: path, body: written, session: session}
		}}
	}
	run := func(start func() map[string]any, write func() map[string]any) sessionActorWrite {
		return daemon(func(t *testing.T, sweep *actorSweep, issue tourIssue, session string) (string, map[string]any) {
			id := uuid.NewString()
			sweep.as(t, session, http.MethodPut, "/api/v2/issues/"+issue.Key+"/steps/"+id, start(), http.StatusOK)
			return id, write()
		})
	}
	sourceRepo := func(t *testing.T, sweep *actorSweep) (owner, name string) {
		owner, name, _ = strings.Cut(sweep.architectureRepo(t), "/")
		return owner, name
	}
	onSource := func(saved bool) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			owner, name := sourceRepo(t, sweep)
			if saved {
				if put := dispatchRequest(t, sweep.handler, http.MethodPut, "/api/v1/projects/"+sweep.project+"/architecture-sources/"+owner+"/"+name,
					map[string]any{"branch": "main"}, "alice"); put.Code != http.StatusOK {
					t.Fatalf("save the architecture source %s/%s: %d %s", owner, name, put.Code, put.Body.String())
				}
				return actorRequest{path: map[string]string{"key": sweep.project, "owner": owner, "repo": name}}
			}
			return actorRequest{path: map[string]string{"key": sweep.project, "owner": owner, "repo": name}, body: map[string]any{"branch": "main"}}
		}}
	}
	onPriority := func(body func() map[string]any) sessionActorWrite {
		return onID(func(t *testing.T, sweep *actorSweep, _ string) string { return sweep.priority(t) }, body)
	}
	onGroup := func(body func(session string) map[string]any) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			return actorRequest{path: map[string]string{"id": sweep.group(t)}, body: body(session)}
		}}
	}
	// A session group the session makes holds the session itself and one more session, which
	// every viewer of the phase's project sees (seenSession): the session's own membership is its
	// own record of its own write, written as the owner (delivery's insertMembers), and the other
	// is a session the caller names, which the policy judges. A session group belongs to no project
	// (delivery_session_groups holds none, and store.RowSecurityClasses classes it machinery), so
	// no write of a group of the private project can be made: every viewer writes every group.
	group := sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
		members := []string{session, sweep.seenSession(t)}
		if sweep.freshGroupSession != nil {
			members = []string{sweep.seenSession(t)}
		}
		return actorRequest{body: map[string]any{"name": "sweep group " + uuid.NewString(), "sessions": members}}
	}}
	selfAdded := func(session string) map[string]any {
		return map[string]any{"name": "sweep group " + uuid.NewString(), "add": []string{session}}
	}
	noGroupBody := func(string) map[string]any { return map[string]any{} }

	// The comments of a thread: a remark on an issue and on a document, the session's own remark
	// edited, deleted and resolved, a follow of a thread and its end, a mention retried, and the
	// answer of the session a mention reached.
	both(http.MethodPost, "/issues/{key}/comments", onIssue(func(*testing.T, *actorSweep, tourIssue, string) map[string]any {
		return map[string]any{"body": "A remark the sweep's session leaves."}
	}))
	both(http.MethodPost, "/artifacts/{id}/comments", onDocument(map[string]any{"body": "A remark the sweep's session leaves on a document."}))
	both(http.MethodPatch, "/comments/{id}", onID(ownComment, func() map[string]any { return map[string]any{"body": "A remark of the session's own, edited."} }))
	both(http.MethodDelete, "/comments/{id}", onID(ownComment, none))
	v1(http.MethodPost, "/comments/{id}/resolve", onID(ownComment, none))
	// /api/v2's state of a comment, an ask, a delivery and a result is one route of several
	// operations by the body's state; each is written in the state the session's own write takes.
	v2(http.MethodPut, "/comments/{id}/state", onID(ownComment, func() map[string]any { return map[string]any{"state": "resolved"} }))
	suggested := func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.suggestion(t, sweep.issue(t), true)}}
	}
	v1(http.MethodPost, "/comments/{id}/accept", scoped(suggested))
	v1(http.MethodPost, "/comments/{id}/reject", scoped(suggested))
	followed := func(follows bool) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			comment := sweep.routeTour.comment(t, sweep.issue(t))
			if follows {
				sweep.as(t, session, http.MethodPut, "/api/v1/comments/"+comment+"/followers/"+session, map[string]any{}, http.StatusNoContent)
			}
			return actorRequest{path: map[string]string{"id": comment, "session_id": session}}
		}}
	}
	v1(http.MethodPut, "/comments/{id}/followers/{session_id}", followed(false))
	v1(http.MethodDelete, "/comments/{id}/followers/{session_id}", followed(true))
	both(http.MethodPost, "/comments/{id}/deliveries", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.mentionedComment(t, sweep.issue(t))}, body: map[string]any{"delivery": "btw"}}
	}})
	v1(http.MethodPost, "/comments/{id}/reply", replyTo(mentioned))
	v2(http.MethodPost, "/comments/{id}/replies", replyTo(mentioned))

	// The messages: a message on an issue to a session, the session's own message edited, deleted
	// and sent again, the answer of the session it reached, and that session's take of a person's
	// direct message as its own turn, which is a conversation of no project.
	both(http.MethodPost, "/issues/{key}/messages", onIssue(func(_ *testing.T, sweep *actorSweep, _ tourIssue, _ string) map[string]any {
		return map[string]any{"body": "A message the sweep's session posts.", "target": "session:" + sweep.recipientID(), "delivery": "btw"}
	}))
	both(http.MethodPatch, "/messages/{id}", onID(ownMessage, func() map[string]any { return map[string]any{"body": "Is the sweep green yet?"} }))
	both(http.MethodDelete, "/messages/{id}", onID(ownMessage, none))
	both(http.MethodPost, "/messages/{id}/deliveries", onID(ownMessage, func() map[string]any { return map[string]any{"delivery": "btw"} }))
	v1(http.MethodPost, "/messages/{id}/reply", replyTo(targeted))
	v2(http.MethodPost, "/messages/{id}/replies", replyTo(targeted))
	v1(http.MethodPost, "/messages/{id}/deliveries/{attempt}/accept", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.directMessage(t), "attempt": "1"}, session: sweep.recipientID()}
	}})
	v2(http.MethodPut, "/messages/{id}/deliveries/{attempt}/state", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.directMessage(t), "attempt": "1"}, body: map[string]any{"state": "accepted"}, session: sweep.recipientID()}
	}})

	// The asks: an ask on an issue and on a document, the session's own ask reworded and
	// resolved, a follow of alice's ask and the end of the session's follow of its own, and an
	// approval request; answering and declining are a person's.
	both(http.MethodPost, "/issues/{key}/asks", onIssue(func(*testing.T, *actorSweep, tourIssue, string) map[string]any {
		return map[string]any{"question": "Does the sweep open asks?", "options": []map[string]any{{"label": "Yes"}, {"label": "No"}}}
	}))
	both(http.MethodPost, "/artifacts/{id}/asks", onDocument(map[string]any{"question": "Does the sweep ask on a document?"}))
	v1(http.MethodPatch, "/asks/{id}", onID(ownAsk, func() map[string]any { return map[string]any{"question": "Which way does the sweep go now?"} }))
	v2(http.MethodPatch, "/asks/{id}", onID(ownAsk, func() map[string]any {
		return map[string]any{"question": "Which way does the sweep go now?", "urgency": "high"}
	}))
	v1(http.MethodPost, "/asks/{id}/resolve", onID(ownAsk, func() map[string]any {
		return map[string]any{"kind": "resolved", "reason": "Settled on the issue."}
	}))
	v2(http.MethodPut, "/asks/{id}/state", onID(ownAsk, func() map[string]any {
		return map[string]any{"state": "resolved", "reason": "Settled on the issue."}
	}))
	askedOfAlice := func(body map[string]any) func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{path: map[string]string{"id": sweep.aliceAsk(t, sweep.issue(t))}, body: maps.Clone(body)}
		}
	}
	v1(http.MethodPost, "/asks/{id}/answer", scoped(askedOfAlice(map[string]any{"text": "Yes.", "expected_edited_at": nil})))
	v1(http.MethodPost, "/asks/{id}/decline", scoped(askedOfAlice(map[string]any{"note": "Decide it yourself."})))
	both(http.MethodPut, "/asks/{id}/followers/{session_id}", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.aliceAsk(t, sweep.issue(t)), "session_id": session}}
	}})
	// The session that asks follows its own ask, so there is a follower to remove.
	both(http.MethodDelete, "/asks/{id}/followers/{session_id}", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.ask(t, sweep.issue(t), session), "session_id": session}}
	}})
	both(http.MethodPost, "/artifacts/{id}/approval-requests", onSpec(map[string]any{"summary": "The sweep asks for the spec's approval."}))

	// The documents: an upload to an issue, a project and the session's own conversation, an edit,
	// a named version and a plan review, each by id and, at /api/v1, by slug; a review is a
	// person's.
	both(http.MethodPost, "/issues/{key}/artifacts", onIssue(func(_ *testing.T, sweep *actorSweep, _ tourIssue, _ string) map[string]any {
		return upload(sweep, "sweep-findings")
	}))
	both(http.MethodPost, "/projects/{key}/artifacts", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"key": sweep.project}, body: upload(sweep, "sweep-design")}
	}})
	// An agent's conversation holds files, so the session uploads one as an agent does, into the
	// conversation of a session every viewer of the phase's project sees (seenSession): the file's
	// node is that conversation's, between its parties (graphstore.SessionScope), whom a viewer
	// sees or does not by the session rules, which are no part of this test.
	both(http.MethodPost, "/agents/{session_id}/artifacts", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		name := fmt.Sprintf("sweep-report-%d.txt", sweep.next())
		session := sweep.seenSession(t)
		if sweep.fixedRecipient != "" {
			session = sweep.recipientID()
		}
		return actorRequest{path: map[string]string{"session_id": session}, body: map[string]any{"name": name}, file: name}
	}})
	both(http.MethodPost, "/artifacts/{id}/edits", onSpec(insertLine()))
	both(http.MethodPost, "/artifacts/{id}/versions", onSpec(map[string]any{"summary": "The version the sweep names."}))
	issueSlug := func(body func() map[string]any) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			issue := sweep.issue(t)
			return actorRequest{path: map[string]string{"key": issue.Key, "slug": sweep.slugOf(t, issue.Document)}, body: body()}
		}}
	}
	projectSlug := func(body func() map[string]any) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{path: map[string]string{"key": sweep.project, "slug": sweep.slugOf(t, sweep.document(t))}, body: body()}
		}}
	}
	named := func() map[string]any { return map[string]any{"summary": "The version the sweep names."} }
	v1(http.MethodPost, "/issues/{key}/artifacts/{slug}/edits", issueSlug(insertLine))
	v1(http.MethodPost, "/issues/{key}/artifacts/{slug}/versions", issueSlug(named))
	v1(http.MethodPost, "/projects/{key}/artifacts/{slug}/edits", projectSlug(insertLine))
	v1(http.MethodPost, "/projects/{key}/artifacts/{slug}/versions", projectSlug(named))
	both(http.MethodPost, "/artifacts/{id}/plan-reviews", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		plan := sweep.issueDocument(t, sweep.issue(t).Key, "plan.md", "# Plan\n\nThe sweep's plan.\n")
		return actorRequest{path: map[string]string{"id": plan.ID}, body: map[string]any{"version": sweep.latestVersion(t, plan.ID)}}
	}})
	reviewed := func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.issue(t).Document, "number": "1"}, body: map[string]any{"state": "approved"}}
	}
	v1(http.MethodPost, "/artifacts/{id}/reviews", scoped(reviewed))
	v1(http.MethodPost, "/artifacts/{id}/versions/{number}/reviews", scoped(reviewed))
	v2(http.MethodPost, "/artifacts/{id}/reviews", scoped(reviewed))

	// The issues: a new issue, an edit, a claim and its release, a handoff, a result, its dry run
	// and its retraction, a status change, the design gates, and a person's own state of an issue,
	// which is a person's.
	both(http.MethodPost, "/issues", sessionActorWrite{setup: func(_ *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{body: map[string]any{"project": sweep.project, "title": fmt.Sprintf("An issue the sweep's session files %d", sweep.next()), "force": true}}
	}})
	both(http.MethodPatch, "/issues/{key}", onIssue(func(*testing.T, *actorSweep, tourIssue, string) map[string]any {
		return map[string]any{"title": "The sweep's session renamed this issue"}
	}))
	claim := onIssue(func(*testing.T, *actorSweep, tourIssue, string) map[string]any { return map[string]any{} })
	v1(http.MethodPost, "/issues/{key}/claim", claim)
	v2(http.MethodPut, "/issues/{key}/claim", claim)
	both(http.MethodDelete, "/issues/{key}/claim", onIssue(func(t *testing.T, sweep *actorSweep, issue tourIssue, session string) map[string]any {
		if sweep.fixedProject != "" {
			sweep.routeTour.claim(t, issue)
		} else {
			sweep.as(t, session, http.MethodPost, "/api/v1/issues/"+issue.Key+"/claim", map[string]any{}, http.StatusOK)
		}
		return map[string]any{}
	}))
	v1(http.MethodPost, "/issues/{key}/handoffs/{phase}", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"key": sweep.issue(t).Key, "phase": "plan"}, body: map[string]any{"body": `{"plan":"the sweep"}`}}
	}})
	v2(http.MethodPost, "/issues/{key}/handoffs", onIssue(func(*testing.T, *actorSweep, tourIssue, string) map[string]any {
		return map[string]any{"phase": "plan", "body": `{"plan":"the sweep"}`}
	}))
	result := onIssue(func(t *testing.T, sweep *actorSweep, issue tourIssue, _ string) map[string]any {
		sweep.issueDocument(t, issue.Key, "verification.md", tourChecks)
		return resultBody("k1", "pass", headCommit, nil)
	})
	both(http.MethodPost, "/issues/{key}/results", result)
	both(http.MethodPost, "/issues/{key}/results/dry-run", result)
	ownResult := func(t *testing.T, sweep *actorSweep, session string) string {
		issue := sweep.issue(t)
		if sweep.fixedProject != "" {
			return sweep.routeTour.result(t, issue)
		}
		sweep.issueDocument(t, issue.Key, "verification.md", tourChecks)
		return recordResultAsSession(t, sweep.handler, issue.Key, session, resultBody("k1", "pass", headCommit, nil)).ID
	}
	v1(http.MethodPost, "/results/{id}/retract", onID(ownResult, func() map[string]any {
		return map[string]any{"reason": "The sweep ran it at the wrong commit."}
	}))
	v2(http.MethodPut, "/results/{id}/state", onID(ownResult, func() map[string]any {
		return map[string]any{"state": "retracted", "reason": "The sweep ran it at the wrong commit."}
	}))
	v1(http.MethodPost, "/issues/{key}/status-change", onIssue(func(*testing.T, *actorSweep, tourIssue, string) map[string]any {
		return map[string]any{"status": "in_progress"}
	}))
	v1(http.MethodPut, "/issues/{key}/design-gates", onIssue(func(_ *testing.T, _ *actorSweep, issue tourIssue, _ string) map[string]any {
		return map[string]any{"gates": []map[string]any{{"step": "spec", "artifact_id": issue.Document}}}
	}))
	v1(http.MethodPut, "/me/issues/{key}/state", scoped(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"key": sweep.issue(t).Key}, body: map[string]any{"pinned": true}}
	}))
	v2(http.MethodPatch, "/me/marks/{kind}/{id}", scoped(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"kind": "issue", "id": sweep.issue(t).Key}, body: map[string]any{"pinned": true}}
	}))

	// The records the issue's Legion daemon writes: its role holders, a run's plan, and a run's
	// end, rating and experiment once its start is written.
	holders := daemon(func(*testing.T, *actorSweep, tourIssue, string) (string, map[string]any) {
		return "", map[string]any{"holders": tourHolders}
	})
	v1(http.MethodPut, "/issues/{key}/role-holders", holders)
	v2(http.MethodPut, "/issues/{key}/role-holder-set", holders)
	both(http.MethodPut, "/issues/{key}/plans/{id}", daemon(func(*testing.T, *actorSweep, tourIssue, string) (string, map[string]any) {
		return uuid.NewString(), tourDefaultPlan()
	}))
	both(http.MethodPut, "/issues/{key}/steps/{id}", run(tourStepStart, tourStepEnd))
	both(http.MethodPut, "/issues/{key}/steps/{id}/rating", run(tourRetroStart, tourRating))
	both(http.MethodPut, "/issues/{key}/steps/{id}/experiment", run(tourStepStart, tourExperiment))

	// The projects: a new project, its settings on a project of its own, its spec and
	// architecture sources, and its Legion daemon.
	// A credential that acts for no person names the person a project's unowned work lands on.
	both(http.MethodPost, "/projects", sessionActorWrite{setup: func(_ *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{body: map[string]any{
			"key": fmt.Sprintf("SWN%d", sweep.next()), "name": "A project the sweep's session creates", "default_assignee": "alice",
		}}
	}})
	v2(http.MethodPatch, "/projects/{key}", onProject(func(*testing.T, *actorSweep) map[string]any {
		return map[string]any{"gated_steps": []string{"decisions", "spec"}}
	}))
	v1(http.MethodPut, "/projects/{key}/default-repository", onProject(func(_ *testing.T, sweep *actorSweep) map[string]any {
		return map[string]any{"repo": cmp.Or(sweep.fixedRepo, "acme/widgets")}
	}))
	v1(http.MethodPut, "/projects/{key}/gated-steps", onProject(func(*testing.T, *actorSweep) map[string]any {
		return map[string]any{"steps": []string{"spec"}}
	}))
	v1(http.MethodPut, "/projects/{key}/proven-sessions", onProject(func(*testing.T, *actorSweep) map[string]any { return map[string]any{} }))
	both(http.MethodPut, "/projects/{key}/legion/daemon", onProject(func(*testing.T, *actorSweep) map[string]any {
		return map[string]any{"state_url": "http://legion-sweep.example:13370"}
	}))
	v1(http.MethodPut, "/projects/{key}/spec-sources/{owner}/{repo}", onSource(false))
	both(http.MethodPut, "/projects/{key}/architecture-sources/{owner}/{repo}", onSource(false))
	both(http.MethodDelete, "/projects/{key}/architecture-sources/{owner}/{repo}", onSource(true))

	// The deployment's own: a priority, its edit and its removal, a session group, its edit and
	// its removal, and the delivery settings.
	both(http.MethodPost, "/priorities", sessionActorWrite{setup: func(_ *testing.T, sweep *actorSweep, _ string) actorRequest {
		id := fmt.Sprintf("sweep-priority-%d", sweep.next())
		return actorRequest{body: map[string]any{"id": id, "title": "A priority the sweep's session writes " + id}}
	}})
	both(http.MethodPatch, "/priorities/{id}", onPriority(func() map[string]any { return map[string]any{"title": "The sweep renamed this priority"} }))
	both(http.MethodDelete, "/priorities/{id}", onPriority(none))
	v1(http.MethodPost, "/delivery/session-groups", group)
	v2(http.MethodPost, "/session-groups", group)
	onGroupAdd := func(t *testing.T, sweep *actorSweep, session string) actorRequest {
		add := session
		if sweep.freshGroupSession != nil {
			add = sweep.seenSession(t)
		}
		return actorRequest{path: map[string]string{"id": sweep.group(t)}, body: selfAdded(add)}
	}
	v1(http.MethodPatch, "/delivery/session-groups/{id}", sessionActorWrite{setup: onGroupAdd})
	v2(http.MethodPatch, "/session-groups/{id}", sessionActorWrite{setup: onGroupAdd})
	v1(http.MethodDelete, "/delivery/session-groups/{id}", onGroup(noGroupBody))
	v2(http.MethodDelete, "/session-groups/{id}", onGroup(noGroupBody))
	both(http.MethodPut, "/settings/delivery", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		repo := sweep.fixedRepo
		if repo == "" {
			owner, name := sourceRepo(t, sweep)
			repo = owner + "/" + name
		}
		return actorRequest{body: map[string]any{
			"deploy_repo": repo, "deploy_workflow_path": ".github/workflows/deploy.yml",
			"production_job_names": []string{"release"}, "pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
			"population_authors": []string{"octocat"},
		}}
	}})
	return writes
}
