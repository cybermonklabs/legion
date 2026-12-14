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
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// TestASessionNamedInTheBodyWritesAPublicProjectWhileAProjectIsPrivate: a session that a
// shared-token request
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
//
// Every write carries actor.origin.session_title, as the dispatch client sends it (titledActor), so
// events_session_title, the trigger that keeps session_titles in step with events at the commit,
// runs too: each session's session_titles row is stored with that title, and each viewer reads it
// exactly where SessionClause admits the session, as it reads the session's node.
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
			"body": "A session's remark " + when + ".", "actor": titledActor(session),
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
			"actor": titledActor(session),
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
	const sessionTitled = `select count(*) from session_titles where session_id = $1`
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
	titled := map[string]bool{}
	for _, written := range comments {
		titled[written.session] = true
	}
	for _, follow := range follows {
		titled[follow.session] = true
	}
	for _, session := range slices.Sorted(maps.Keys(titled)) {
		if stored := count(t, ctx, database.Pool, sessionTitled+` and title = $2`, session, sessionTitle(session)); stored != 1 {
			t.Errorf("session_titles holds %d rows of %s titled %q, want 1", stored, session, sessionTitle(session))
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
			// session_titles' policy is the session rule alone, so a viewer reads the title
			// exactly where it reads the node.
			got := []int{
				count(t, as, server.deps.Store.Pool, sessionNode, written.session),
				count(t, as, server.deps.Store.Pool, authoredBy, written.comment, written.session),
				count(t, as, server.deps.Store.Pool, sessionTitled, written.session),
			}
			if want := []int{wantNode, wantFact, wantNode}; !slices.Equal(got, want) {
				t.Errorf("%s (SessionClause admits %s: %t) reads [%s's node; comment %s's authored_by to it; %s's session_titles row] %v, want %v",
					read.who, written.session, admits, written.session, written.comment, written.session, got, want)
			}
		}
	}
	if admitted == 0 || refusedSight == 0 {
		t.Errorf("of the viewers' reads SessionClause admitted %d and refused %d: the row needs a viewer of each to say what it says",
			admitted, refusedSight)
	}
	// A later writer's edit restates the author of each retained block whose author facts the
	// writer cannot read: a reading's authored_by, and a decision's node alone, whose decided_by its
	// block_refs row already holds. The earlier session follows the document, so the edit's own
	// event reaches it and only the answer's mask keeps its id out.
	for _, row := range []struct {
		name, content string
		retained      []struct {
			block, kind string
			fresh       int
		}
	}{
		{
			name: "a retained reading by a hidden session",
			content: "::::decision{#a1}\nWe chose the store.\n\n" +
				":::reading{#g1}\nUse Postgres.\n:::\n::::\n\nA later choice.\n",
			retained: []struct {
				block, kind string
				fresh       int
			}{{"a1", graphstore.TupleDecidedBy, 0}, {"g1", graphstore.TupleAuthoredBy, 1}},
		},
		{
			name:    "a retained decision by a hidden session",
			content: ":::decision{#a1}\nWe chose the store.\n:::\n\nA later choice.\n",
			retained: []struct {
				block, kind string
				fresh       int
			}{{"a1", graphstore.TupleDecidedBy, 0}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			trace := &refusedStatements{}
			tour := newRouteTourTraced(t, trace)
			ctx := t.Context()
			const earlier, later = "ses_earlier_reader", "ses_later_decider"
			for _, project := range []string{rlsOpen, rlsHush} {
				created(t, "create "+project, dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/projects",
					map[string]any{"key": project, "name": project}, rlsOwner))
			}
			uploaded := sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/projects/"+rlsOpen+"/artifacts", map[string]any{
				"name": "retained-author.md", "actor": titledActor(earlier), "content": row.content,
			})
			document := decodeBody[artifactUploadResponse](t, created(t, "upload the earlier session's blocks", uploaded)).Artifact
			awaitSettled(t, tour.database, document.ID)
			paragraph := blockIDsByText(t, tour.handler, document.ID)["A later choice."]
			if paragraph == "" {
				t.Fatal("the uploaded document holds no paragraph to retype")
			}
			if _, err := tour.database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
				t.Fatalf("fill the session ties: %v", err)
			}
			placeSessions(t, tour.database, rlsHush, earlier)
			tour.listener.mu.Lock()
			tour.listener.interests[earlier] = []string{documentSubscriberBase(rlsOpen, document.Slug) + ".>"}
			tour.listener.mu.Unlock()
			tour.served.deps.ResolveWriteDestinations = func(ctx context.Context, system *store.Store, ids []int64) ([]model.WriteEventDestinations, error) {
				return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: system}, ids)
			}
			makeRLSPrivate(t, tour.database, tour.served.deps.Events, rlsHush)
			viewer, err := access.Resolve(ctx, tour.database.Pool, model.Actor{Credential: &model.Credential{}})
			if err != nil {
				t.Fatalf("resolve the later writer's shared-token viewer: %v", err)
			}
			if _, held, err := graphstore.ReadAnyNode(ctx, tour.database.Pool, graphstore.KindSession, earlier); err != nil || !held {
				t.Fatalf("the earlier author has no stored session node before the edit: held=%t, err=%v", held, err)
			}
			viewed := store.WithViewer(ctx, viewer)
			var visible bool
			if err := tour.served.deps.Store.Pool.QueryRow(viewed, `select dispatch_session_visible($1)`, earlier).Scan(&visible); err != nil {
				t.Fatalf("read the earlier session's visibility before the edit: %v", err)
			}
			if visible {
				t.Fatal("the later writer sees the earlier session before the edit, so the row has no hidden author")
			}
			const blockAuthor = `select count(*) from graph_tuples
				where from_kind = 'block' and from_id = $1 and kind = $2
				and to_kind = 'session' and to_id = $3 and asserted`
			for _, held := range row.retained {
				var recorded model.Actor
				if err := tour.database.Pool.QueryRow(ctx, `
					select actor from doc_ask_block_authors where artifact_id = $1 and block_id = $2
				`, document.ID, held.block).Scan(&recorded); err != nil {
					t.Fatalf("read block %s's recorded author: %v", held.block, err)
				}
				if recorded.Kind != "session" || recorded.ID != earlier {
					t.Fatalf("block %s's recorded author is %+v, want %s", held.block, recorded, earlier)
				}
				var prior int
				if err := tour.database.Pool.QueryRow(ctx, blockAuthor, document.RefKey+"#"+held.block, held.kind, earlier).Scan(&prior); err != nil || prior != 1 {
					t.Fatalf("block %s holds %d stored %s facts (%v), want 1", held.block, prior, held.kind, err)
				}
				if err := tour.served.deps.Store.Pool.QueryRow(viewed, blockAuthor, document.RefKey+"#"+held.block, held.kind, earlier).Scan(&prior); err != nil || prior != 0 {
					t.Fatalf("the later writer reads %d of block %s's %s facts (%v), want none", prior, held.block, held.kind, err)
				}
			}
			var priorSeq int64
			if err := tour.database.Pool.QueryRow(ctx, `select coalesce(max(seq), 0) from graph_tuples`).Scan(&priorSeq); err != nil {
				t.Fatalf("read the tuple sequence before the edit: %v", err)
			}
			before := trace.count()
			edited := sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "retype", "block": paragraph, "type": "decision"}}, "actor": titledActor(later),
			})
			if edited.Code != http.StatusOK {
				t.Fatalf("retype a paragraph beside the hidden session's retained blocks: %d %s, want 200; refused:\n\t%s",
					edited.Code, edited.Body.String(), trace.since(before))
			}
			if strings.Contains(edited.Body.String(), earlier) {
				t.Errorf("the edit answer names the hidden earlier session: %s", edited.Body.String())
			}
			answer := decodeBody[struct {
				Recipients *model.WriteRecipients `json:"write_recipients"`
			}](t, edited).Recipients
			if answer == nil || answer.Known || len(answer.EventIDs) == 0 {
				t.Fatalf("the edit answers no masked, incomplete audience with event ids: %+v", answer)
			}
			unmasked, _ := tour.served.writeRecipients(ctx, answer.EventIDs)
			if !unmasked.Known || !slices.ContainsFunc(unmasked.Items, func(item model.WriteRecipient) bool {
				return item.Kind == "session" && item.ID == earlier && item.State == "subscribed"
			}) {
				t.Fatalf("the real edit event does not reach the hidden document follower: %+v", unmasked)
			}
			const stated = `select count(*) filter (where seq <= $4),
				count(*) filter (where seq > $4),
				count(*) filter (where seq > $4 and source_event = any($5::bigint[]) and who->>'kind' = 'session' and who->>'id' = $3)
				from graph_tuples where from_kind = 'block' and from_id = $1 and kind = $2
				and to_kind = 'session' and to_id = $3 and asserted`
			var prior, fresh, caused int
			if err := tour.database.Pool.QueryRow(ctx, stated, document.RefKey+"#"+paragraph, graphstore.TupleDecidedBy, later, priorSeq, answer.EventIDs).Scan(&prior, &fresh, &caused); err != nil ||
				prior != 0 || fresh != 1 || caused != 1 {
				t.Errorf("the retyped paragraph holds %d prior, %d new and %d new caused by the edit decided_by facts to %s (%v), want 0, 1 and 1",
					prior, fresh, caused, later, err)
			}
			for _, held := range row.retained {
				if err := tour.database.Pool.QueryRow(ctx, stated, document.RefKey+"#"+held.block, held.kind, earlier, priorSeq, answer.EventIDs).Scan(&prior, &fresh, &caused); err != nil ||
					prior != 1 || fresh != held.fresh || caused != held.fresh {
					t.Errorf("retained block %s holds %d prior, %d new and %d new caused by the edit %s facts to %s (%v), want 1, %d and %d",
						held.block, prior, fresh, caused, held.kind, earlier, err, held.fresh, held.fresh)
				}
				var seen int
				if err := tour.served.deps.Store.Pool.QueryRow(viewed, blockAuthor, document.RefKey+"#"+held.block, held.kind, earlier).Scan(&seen); err != nil || seen != 0 {
					t.Errorf("the later writer reads %d %s facts of %s to %s after the edit (%v), want none",
						seen, held.kind, held.block, earlier, err)
				}
			}
			var nodes int
			if err := tour.served.deps.Store.Pool.QueryRow(viewed, `
				select count(*) from graph_nodes where kind = 'session' and id = $1
			`, earlier).Scan(&nodes); err != nil || nodes != 0 {
				t.Errorf("the later writer reads %d nodes of the earlier session after the edit (%v), want none", nodes, err)
			}
		})
	}
	t.Run("a retained reading by a hidden person", func(t *testing.T) {
		trace := &refusedStatements{}
		tour := newRouteTourTraced(t, trace)
		ctx := t.Context()
		const earlier, later = "retained-earlier@example.test", "retained-later@example.test"
		const follower = "ses_retained_person_follower"
		seedRLSPeople(t, tour.database)
		if _, err := tour.database.Pool.Exec(ctx, `
			insert into people (email, member_kind) values ($1, 'restricted'), ($2, 'restricted')
		`, earlier, later); err != nil {
			t.Fatalf("seed the subcase's restricted people: %v", err)
		}
		if _, err := tour.database.Pool.Exec(ctx, `
			insert into access_group_members (group_name, person) values ($1, $2)
		`, rlsGroup, later); err != nil {
			t.Fatalf("seed the later writer's group membership: %v", err)
		}
		created(t, "create the shared project", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/projects",
			map[string]any{"key": rlsList, "name": rlsList, "default_assignee": rlsOwner}, rlsOwner))
		for _, principal := range []string{"people/" + earlier, "groups/" + rlsGroup} {
			listed := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+rlsList+"/access/"+principal, nil, rlsOwner)
			if listed.Code != http.StatusOK {
				t.Fatalf("grant the shared project to %s: %d %s, want 200", principal, listed.Code, listed.Body)
			}
		}
		issue := decodeBody[tourIssue](t, created(t, "create the shared issue", dispatchRequest(t, tour.handler,
			http.MethodPost, "/api/v1/issues", map[string]any{
				"project": rlsList, "title": "The retained person's reading", "force": true,
				"spec": "# Spec\n\nA shared document.\n",
			}, rlsOwner)))
		awaitSettled(t, tour.database, issue.Document)
		uploaded := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"name": "retained-person-author.md",
			"content": "::::decision{#a1}\nWe chose the store.\n\n" +
				":::reading{#g1}\nUse Postgres.\n:::\n::::\n\nA later choice.\n",
		}, earlier)
		document := decodeBody[artifactUploadResponse](t, created(t, "upload the earlier person's blocks", uploaded)).Artifact
		awaitSettled(t, tour.database, document.ID)
		paragraph := blockIDsByText(t, tour.handler, document.ID)["A later choice."]
		if paragraph == "" {
			t.Fatal("the uploaded document holds no paragraph to retype")
		}
		caller := newBrokerCaller(t)
		const token = "the-earlier-persons-follower-token"
		credential := liveNamedToken(caller.jkt)
		credential.Session, credential.Person, credential.Projects = follower, earlier, []string{rlsList}
		tour.brokerTokens.Says(token, credential)
		who := tour.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
		if who.Code != http.StatusOK {
			t.Fatalf("register the earlier person's real session: %d %s, want 200", who.Code, who.Body)
		}
		identity := decodeBody[whoamiAnswer](t, who)
		if identity.Owner == nil || *identity.Owner != earlier || identity.Session == nil || *identity.Session != follower {
			t.Fatalf("the follower's proved identity is %+v, want session %s owned by %s", identity, follower, earlier)
		}
		tour.listener.mu.Lock()
		tour.listener.interests[follower] = []string{issueSubscriberBase(issue.Key) + ".>"}
		tour.listener.mu.Unlock()
		tour.served.deps.ResolveWriteDestinations = func(ctx context.Context, system *store.Store, ids []int64) ([]model.WriteEventDestinations, error) {
			return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: system}, ids)
		}
		viewer, err := access.Resolve(ctx, tour.database.Pool, model.Actor{
			Kind: "user", ID: later, Credential: &model.Credential{},
		})
		if err != nil || !viewer.Restricted || !slices.Contains(viewer.Sees, rlsList) {
			t.Fatalf("resolve the limited later writer on the shared project: %+v, %v", viewer, err)
		}
		viewed := store.WithViewer(ctx, viewer)
		const personNode = `select count(*) from graph_nodes where kind = 'person' and id = $1`
		var nodes int
		if err := tour.served.deps.Store.Pool.QueryRow(viewed, personNode, earlier).Scan(&nodes); err != nil || nodes != 1 {
			t.Fatalf("the later writer reads %d nodes of the earlier person before grant removal (%v), want 1", nodes, err)
		}
		removed := dispatchRequest(t, tour.handler, http.MethodDelete,
			"/api/v1/projects/"+rlsList+"/access/people/"+earlier, nil, rlsOwner)
		if removed.Code != http.StatusOK {
			t.Fatalf("remove the earlier person's last shared grant: %d %s, want 200", removed.Code, removed.Body)
		}
		if err := tour.served.deps.Store.Pool.QueryRow(viewed, personNode, earlier).Scan(&nodes); err != nil || nodes != 0 {
			t.Fatalf("the later writer reads %d nodes of the earlier person after grant removal (%v), want none", nodes, err)
		}
		var visible bool
		if err := tour.served.deps.Store.Pool.QueryRow(viewed, `select dispatch_session_visible($1)`, follower).Scan(&visible); err != nil || visible {
			t.Fatalf("the later writer sees the earlier person's follower session: %t (%v), want false", visible, err)
		}
		retained := []struct {
			block, kind string
			fresh       int
		}{{"a1", graphstore.TupleDecidedBy, 0}, {"g1", graphstore.TupleAuthoredBy, 1}}
		const blockAuthor = `select count(*) from graph_tuples
			where from_kind = 'block' and from_id = $1 and kind = $2
			and to_kind = 'person' and to_id = $3 and asserted`
		for _, held := range retained {
			var recorded model.Actor
			if err := tour.database.Pool.QueryRow(ctx, `
				select actor from doc_ask_block_authors where artifact_id = $1 and block_id = $2
			`, document.ID, held.block).Scan(&recorded); err != nil {
				t.Fatalf("read block %s's recorded author: %v", held.block, err)
			}
			if recorded.Kind != "user" || recorded.ID != earlier {
				t.Fatalf("block %s's recorded author is %+v, want person %s", held.block, recorded, earlier)
			}
			var prior int
			if err := tour.database.Pool.QueryRow(ctx, blockAuthor, document.RefKey+"#"+held.block, held.kind, earlier).Scan(&prior); err != nil || prior != 1 {
				t.Fatalf("block %s holds %d stored %s facts (%v), want 1", held.block, prior, held.kind, err)
			}
			if err := tour.served.deps.Store.Pool.QueryRow(viewed, blockAuthor, document.RefKey+"#"+held.block, held.kind, earlier).Scan(&prior); err != nil || prior != 0 {
				t.Fatalf("the later writer reads %d of block %s's %s facts (%v), want none", prior, held.block, held.kind, err)
			}
		}
		var priorSeq int64
		if err := tour.database.Pool.QueryRow(ctx, `select coalesce(max(seq), 0) from graph_tuples`).Scan(&priorSeq); err != nil {
			t.Fatalf("read the tuple sequence before the edit: %v", err)
		}
		before := trace.count()
		edited := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
			"ops": []map[string]any{{"op": "retype", "block": paragraph, "type": "decision"}},
		}, later)
		if edited.Code != http.StatusOK {
			t.Fatalf("retype a paragraph beside the hidden person's retained blocks: %d %s, want 200; refused:\n\t%s",
				edited.Code, edited.Body.String(), trace.since(before))
		}
		for _, hidden := range []string{earlier, follower} {
			if strings.Contains(edited.Body.String(), hidden) {
				t.Errorf("the edit answer names the hidden earlier person or their session %q: %s", hidden, edited.Body.String())
			}
		}
		answer := decodeBody[struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}](t, edited).Recipients
		if answer == nil || answer.Known || len(answer.EventIDs) == 0 {
			t.Fatalf("the edit answers no masked, incomplete audience with event ids: %+v", answer)
		}
		unmasked, _ := tour.served.writeRecipients(ctx, answer.EventIDs)
		if !unmasked.Known || !slices.ContainsFunc(unmasked.Items, func(item model.WriteRecipient) bool {
			return item.Kind == "session" && item.ID == follower && item.State == "subscribed"
		}) {
			t.Fatalf("the real edit event does not reach the hidden person's issue follower: %+v", unmasked)
		}
		const stated = `select count(*) filter (where seq <= $4),
			count(*) filter (where seq > $4),
			count(*) filter (where seq > $4 and source_event = any($5::bigint[]) and who->>'kind' = 'user' and who->>'id' = $3)
			from graph_tuples where from_kind = 'block' and from_id = $1 and kind = $2
			and to_kind = 'person' and to_id = $3 and asserted`
		var prior, fresh, caused int
		if err := tour.database.Pool.QueryRow(ctx, stated, document.RefKey+"#"+paragraph, graphstore.TupleDecidedBy, later, priorSeq, answer.EventIDs).Scan(&prior, &fresh, &caused); err != nil ||
			prior != 0 || fresh != 1 || caused != 1 {
			t.Errorf("the retyped paragraph holds %d prior, %d new and %d new caused by the edit decided_by facts to %s (%v), want 0, 1 and 1",
				prior, fresh, caused, later, err)
		}
		for _, held := range retained {
			if err := tour.database.Pool.QueryRow(ctx, stated, document.RefKey+"#"+held.block, held.kind, earlier, priorSeq, answer.EventIDs).Scan(&prior, &fresh, &caused); err != nil ||
				prior != 1 || fresh != held.fresh || caused != held.fresh {
				t.Errorf("retained block %s holds %d prior, %d new and %d new caused by the edit %s facts to %s (%v), want 1, %d and %d",
					held.block, prior, fresh, caused, held.kind, earlier, err, held.fresh, held.fresh)
			}
			var seen int
			if err := tour.served.deps.Store.Pool.QueryRow(viewed, blockAuthor, document.RefKey+"#"+held.block, held.kind, earlier).Scan(&seen); err != nil || seen != 0 {
				t.Errorf("the later writer reads %d %s facts of %s to the hidden person after the edit (%v), want none",
					seen, held.kind, held.block, err)
			}
		}
		if err := tour.served.deps.Store.Pool.QueryRow(viewed, personNode, earlier).Scan(&nodes); err != nil || nodes != 0 {
			t.Errorf("the later writer reads %d nodes of the earlier person after the edit (%v), want none", nodes, err)
		}
	})
}

// sessionActorWrite is how TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic makes one
// route's write as a session a shared-token request names in its body.
type sessionActorWrite struct {
	// setup makes what the write names, on the phase's public project (actorSweep.project), and
	// answers the request, whose actor is session unless the request names another.
	setup func(t *testing.T, sweep *actorSweep, session string) actorRequest
	// setupForCaller prepares caller-owned rows under the tested credential rather than the
	// privileged setup caller. seesProject is the reader fixture's expected project access.
	setupForCaller func(t *testing.T, sweep *actorSweep, session string, caller tourCaller, seesProject bool) actorRequest
	// refused is the status the route answers such a session with every project public where that
	// is no 2xx, and why its answer is that status; zero and empty for a route that writes. A route
	// that needs a scope refuses the shared token before it reads anything (gateRouteScopes). A
	// route that needs none has a refusal here only where its own rule, unchanged, refuses that same
	// credential on that route; code is the code that rule gives it, which the answer must carry, as
	// settle's maySettle refuses the shared token 403 SETTLE_NOT_PERMITTED. No route that can write
	// under the shared token has one.
	refused int
	why     string
	code    string
	// stored, where it is set, reads what the write stored once it answered the status it must,
	// where that status does not show it - a membership row a removal takes out, an attempt that
	// settled sent, the node of the session it reached, the author's node and authored_by a
	// reasoning write states (actorSweep.authored), a settled node's state tuple - and fails t for
	// what is not so.
	stored func(t *testing.T, sweep *actorSweep, sent sweepSent)
}

// sweepSent is one sweep write as it was made: its request, the session it was made as, and its
// answer.
type sweepSent struct {
	request  actorRequest
	session  string
	response *httptest.ResponseRecorder
}

// sessionActorCase is a write of TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic
// besides the one sessionActorWrites gives its route: another shape of that route's write, named
// by what it is, which the route's own write does not make.
type sessionActorCase struct {
	name, route string
	write       sessionActorWrite
}

// sessionTitle is the title of session that titledActor stamps on its origin.
func sessionTitle(session string) string { return "The work of " + session }

// titledActor is the actor a test's write names session by, as the dispatch client sends it
// (toolActor, packages/envoy-client/src/dispatch-commands/command-context.ts): the session's id,
// and the origin it writes from, with the session's title (sessionTitle), which
// events_session_title writes to session_titles at the commit of every write that appends an
// event.
func titledActor(session string) map[string]any {
	return map[string]any{"kind": "session", "id": session, "origin": map[string]any{
		"host": "sweep-host", "cwd": "/work/sweep", "session_title": sessionTitle(session),
	}}
}

// actorRequest is the request one sweep write sends: its path values, its query, its body, to which
// the sweep adds the actor, and, where the write must be made by a session of its own, that
// session. file, where it is set, sends the body as a multipart upload of a text file of that name,
// each member a field and the actor its JSON, as an agent uploads a file. made is what the setup
// made that the request does not name, by what it is, for the write's stored check. as, where it
// is set, is the credential TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic sends
// the request under in place of the shared token: one a route's own rule passes where it refuses
// that token (settleCases). The tests that send each write under their own caller's credential
// (TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCaller and
// TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing) make no write that sets it.
type actorRequest struct {
	path    map[string]string
	query   url.Values
	header  http.Header
	body    map[string]any
	session string
	file    string
	made    map[string]string
	as      tourCaller
}

// sent is request's body as the sweep sends it, its actor named session.
func (request actorRequest) sent(t *testing.T, session string) any {
	t.Helper()
	body := maps.Clone(request.body)
	if body == nil {
		body = map[string]any{}
	}
	body["actor"] = titledActor(session)
	return request.encoded(t, body)
}

// encoded is body as request sends it: body itself, or, where request uploads a file, the
// multipart upload of it, each member a field.
func (request actorRequest) encoded(t *testing.T, body map[string]any) any {
	t.Helper()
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
// every name the sweep makes is numbered by. caller is the person the sweep writes as where its
// login is set (TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCaller), and stand the
// session a write's setup is handed for that person: a session the person sees, which a write
// that names a session names, and which as reads as the person. owner is the person each session
// the sweep ties acts for, bob where it is empty.
type actorSweep struct {
	*routeTour
	refused      *refusedStatements
	project      string
	caller       writeCaller
	stand        string
	owner        string
	readyProject string
	readyIssues  []tourIssue
}

// as is the write of who, failing t unless it answers want: the sweep's caller at a browser where
// who is the session that stands for it, and else the session who under the shared token, named
// in body's actor.
func (s *actorSweep) as(t *testing.T, who, method, target string, body map[string]any, want int) *httptest.ResponseRecorder {
	t.Helper()
	before := s.refused.count()
	var response *httptest.ResponseRecorder
	if s.caller.login != "" && who == s.stand {
		response = dispatchRequest(t, s.handler, method, target, body, s.caller.login)
	} else {
		body["actor"] = titledActor(who)
		response = sessionRequest(t, s.handler, method, target, body)
	}
	if response.Code != want {
		t.Fatalf("%s %s as %s: status=%d body=%s, want %d; refused:\n\t%s",
			method, target, who, response.Code, cutBody(response.Body.String()), want, s.refused.since(before))
	}
	return response
}

// next is a number no other name the sweep makes holds.
func (s *actorSweep) next() int { return int(s.keys.Add(1)) }

// preseedIssues files count issues on the phase's project, as alice, and waits once for every
// spec's settlement, queuing them for issue to hand out while s.project stays unchanged. Any call
// past count falls back to filing an issue on demand.
func (s *actorSweep) preseedIssues(t *testing.T, count int) {
	t.Helper()
	issues := make([]tourIssue, 0, count)
	documents := make([]string, 0, count)
	for range count {
		created := dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": s.project, "title": fmt.Sprintf("The sweep's issue %d", s.next()),
			"spec": "# Spec\n\nA passage the sweep reads.\n", "force": true,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("file an issue on %s: %d %s", s.project, created.Code, created.Body.String())
		}
		issue := decodeBody[tourIssue](t, created)
		issues = append(issues, issue)
		documents = append(documents, issue.Document)
	}
	awaitSettled(t, s.database, documents...)
	s.readyProject = s.project
	s.readyIssues = issues
}

// issue files an issue on the phase's project, as alice, answering it once its spec owes no
// settlement, or pops the next issue preseedIssues already filed and settled on that project.
func (s *actorSweep) issue(t *testing.T) tourIssue {
	t.Helper()
	if len(s.readyIssues) > 0 && s.project == s.readyProject {
		issue := s.readyIssues[0]
		s.readyIssues = s.readyIssues[1:]
		return issue
	}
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
	return idOf(t, "session message", s.as(t, session, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Is the sweep green?", "target": "session:" + tourRecipient, "delivery": "btw",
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

// aliceLens is alice's lens of kind on issue's spec, answering its address.
func (s *actorSweep) aliceLens(t *testing.T, issue tourIssue, kind string) string {
	t.Helper()
	created := dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/lenses",
		map[string]any{"on": "dispatch://" + issue.Key + "/spec", "kind": kind}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("alice's %s lens on %s: %d %s", kind, issue.Key, created.Code, created.Body.String())
	}
	return decodeBody[lensInvoked](t, created).Address
}

// sweepPremortem is the pre-mortem document the sweep's session converts: a verdict, risk 0 with
// its early warning and its prevention, and the two closing sections (parsePremortem).
const sweepPremortem = "# Pre-mortem\n\n## Verdict (confidence: high)\n\nThe sweep holds.\n\n" +
	"## Risk 0, the sweep outgrows its bound\n\n- **Early warning:** The check runs long.\n- **Prevention:** Each route is written once.\n\n" +
	"## What a world-class implementation looks like\n\nEach write answers as it does with every project public.\n\n" +
	"## The smallest first slice that proves the model\n\nOne route, written twice.\n"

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
	// the sweep's owner, else bob, a full member who sees no private project, whom a conversation
	// with the session is read through (access.SessionContentClause).
	owner := cmp.Or(s.owner, rlsMember)
	if _, err := s.database.Pool.Exec(t.Context(), `
		insert into session_owners (session_id, login) values ($1, $2) on conflict do nothing
	`, session, owner); err != nil {
		t.Fatalf("tie %s to %s: %v", session, owner, err)
	}
}

// seenSession is a session of its own tied to the phase's project (tie), which every viewer that
// sees that project sees: a session group's member, or the agent whose conversation a file goes in.
func (s *actorSweep) seenSession(t *testing.T) string {
	t.Helper()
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

// ownGroup makes session's own session group, as session, holding session and each of members,
// answering its id once the store holds session's membership of it, which every case that edits
// the group stands on.
func (s *actorSweep) ownGroup(t *testing.T, session string, members ...string) string {
	t.Helper()
	id := idOf(t, "the session's own group", s.as(t, session, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": "sweep group " + uuid.NewString(), "sessions": append([]string{session}, members...),
	}, http.StatusCreated))
	if held := s.membership(t, id, session); held != 1 {
		t.Fatalf("group %s, which %s made holding itself, holds %d memberships of it, want 1", id, session, held)
	}
	return id
}

// membership is how many membership rows of session the group id holds, read as the owner.
func (s *actorSweep) membership(t *testing.T, id, session string) int {
	t.Helper()
	var held int
	if err := s.database.Pool.QueryRow(t.Context(), `
		select count(*) from delivery_session_group_members where group_id = $1::uuid and session_id = $2
	`, id, session).Scan(&held); err != nil {
		t.Fatalf("count group %s's memberships of %s: %v", id, session, err)
	}
	return held
}

// holds fails t unless the group id holds want membership rows of session (membership).
func (s *actorSweep) holds(t *testing.T, id, session string, want int) {
	t.Helper()
	if held := s.membership(t, id, session); held != want {
		t.Errorf("group %s holds %d memberships of %s, want %d", id, held, session, want)
	}
}

// heldSession is a session of the test's own under prefix, which the tour's listener holds live
// (tourHeldSession) and no write has named: the store holds no node of it, and nothing ties it to
// a project.
func (s *actorSweep) heldSession(t *testing.T, prefix string) string {
	t.Helper()
	session := fmt.Sprintf("%s%d", prefix, s.next())
	requireNoSessionNode(t, s.database, session, "a session no write has named")
	return session
}

// failedMention is alice's comment on issue mentioning session, answering its id once the mention's
// first attempt has settled, and failing t unless that attempt failed pinned to session: the
// listener held the session, and the send fell over.
func (s *actorSweep) failedMention(t *testing.T, issue tourIssue, session string) string {
	t.Helper()
	created := dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Can the sweep ship?", "mentions": []map[string]any{{"target": "session:" + session}}, "delivery": "btw",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("alice's comment mentioning %s: %d %s", session, created.Code, created.Body.String())
	}
	id := idOf(t, "alice's mentioning comment", created)
	if attempts := settledCommentDeliveries(t, s.database, id); len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed ||
		attempts[0].SessionID == nil || *attempts[0].SessionID != session {
		t.Fatalf("the mention's settled attempts = %#v, want one failed attempt pinned to %s", attempts, session)
	}
	return id
}

// failedMessage is alice's message on issue to session, answering its id, and failing t unless its
// first attempt, which the post answers once it has settled, failed pinned to session.
func (s *actorSweep) failedMessage(t *testing.T, issue tourIssue, session string) string {
	t.Helper()
	created := dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Is the sweep green?", "target": "session:" + session, "delivery": "btw",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("alice's message to %s: %d %s", session, created.Code, created.Body.String())
	}
	id := idOf(t, "alice's message", created)
	if attempts := messageAttempts(t, s.database, id); len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed ||
		attempts[0].SessionID != session {
		t.Fatalf("the message's attempts = %#v, want one failed attempt pinned to %s", attempts, session)
	}
	return id
}

// recorded fails t unless the store holds the node of session, which a delivery that reached it
// owes it (graphstore.QueueSessionRecorded).
func (s *actorSweep) recorded(t *testing.T, session string) {
	t.Helper()
	if _, held, err := graphstore.ReadAnyNode(t.Context(), s.database.Pool, graphstore.KindSession, session); err != nil || !held {
		t.Errorf("the store holds a node of %s: %t (err %v), want one", session, held, err)
	}
}

// authored fails t unless the store holds, read as the owner, the node of the author a reasoning
// write of the sweep states, made as session, and one authored_by tuple from each of nodes to that
// author (graphstore.AuthorFacts). The author is session, which a write under a bearer records,
// and whose node and facts writeReasoningNodes states as the owner (graphstore.PlanAuthored), since
// graph_nodes' and graph_tuples' policies refuse a session no viewer but its own sees while a
// project is private; and it is the person at the browser where the sweep writes as one
// (TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCaller), whose write records the person.
func (s *actorSweep) authored(t *testing.T, session string, nodes ...storedEnd) {
	t.Helper()
	kind, id := graphstore.KindSession, session
	if s.caller.login != "" {
		kind, id = graphstore.KindPerson, model.CanonicalLogin(s.caller.login)
	}
	if len(nodes) == 0 {
		t.Errorf("the write answered no node it made, so no authored_by to %s %s is read", kind, id)
	}
	count := func(what, sql string, args ...any) int {
		t.Helper()
		var counted int
		if err := s.database.Pool.QueryRow(t.Context(), sql, args...).Scan(&counted); err != nil {
			t.Fatalf("count %s: %v", what, err)
		}
		return counted
	}
	if held := count("the author's node", `select count(*) from graph_nodes where kind = $1 and id = $2`, kind, id); held != 1 {
		t.Errorf("the store holds %d nodes of %s %s, the write's author, want 1", held, kind, id)
	}
	for _, node := range nodes {
		if stated := count("an authored_by", `
			select count(*) from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $5 and asserted
		`, node.kind, node.id, graphstore.TupleAuthoredBy, kind, id); stated != 1 {
			t.Errorf("%s %s holds %d authored_by tuples to %s %s, want 1", node.kind, node.id, stated, kind, id)
		}
	}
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

// TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic: every write route of the server
// whose body takes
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
// route's refusal and why - a refusal of the shared token's scopes, or, on a route that needs no
// scope, a refusal of the route's own rule, whose code the answer carries - and its second answer
// is its first. Each route is logged with its two answers. Every write the sweep makes as a
// session carries actor.origin.session_title, as the dispatch client sends it (titledActor), so
// the triggers that write at the commit run too (events_session_title). The tie the later slice's
// backfill leaves is filled
// (session_projects_filled), as the rows of TestDispatchRLSReadsWritesAndSearch fill it, and a
// session a write names other than its actor - tourRecipient, which the writes deliver to and which
// answers them, and a session group's member - has worked in both public projects
// (session_projects), so every viewer that sees those projects sees it (access.SessionClause): whom
// a viewer sees is no part of this test. Every other session that writes as the actor has no tie at
// all.
//
// The cases of sessionActorCases are made the same way, each at both versions of its route, and
// logged with their two answers as a route is: a delivery to a session that has no graph node and
// no project tie (heldSession), which settles sent or which that session answers after its send
// failed, and a session's change of its own group membership. So are the cases of settleCases, at
// the one version of settle: each settles a proposal under a credential of its own that maySettle
// passes (actorRequest.as), where it refuses the shared token - a person's token, and the
// proposal's own session through a broker token that proves it. Where a write's status does not
// show what it stored, the write reads it (sessionActorWrite.stored): among them the author's node
// and authored_by of each write that makes a reasoning node, which a session's write states as the
// owner (actorSweep.authored), and the state tuple of each settle.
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
	cases := append(sessionActorCases(), settleCases()...)
	var unwritten, unrouted, unexplained []string
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		write, named := writes[name]
		switch {
		case !named:
			unwritten = append(unwritten, name)
		case write.refused != 0 && len(routes[name].OAuthScopes) == 0 && write.code == "":
			unexplained = append(unexplained, fmt.Sprintf("%s: %d, %s", name, write.refused, write.why))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(writes)) {
		if _, routed := routes[name]; !routed {
			unrouted = append(unrouted, name)
		}
	}
	for _, written := range cases {
		if _, routed := routes[written.route]; !routed {
			unrouted = append(unrouted, written.route+" ("+written.name+")")
		}
	}
	if len(unwritten) > 0 {
		t.Errorf("%d of the server's %d write routes whose body takes a session actor have no write of the sweep:\n\t%s\n"+
			"Give each its write in sessionActorWrites.", len(unwritten), len(routes), strings.Join(unwritten, "\n\t"))
	}
	if len(unrouted) > 0 {
		t.Errorf("sessionActorWrites and sessionActorCases name %d routes the server registers no write taking a session actor for:\n\t%s",
			len(unrouted), strings.Join(unrouted, "\n\t"))
	}
	if len(unexplained) > 0 {
		t.Errorf("sessionActorWrites names a refusal of the shared token's scopes for routes that need no scope, and no code of the route's own rule that refuses it:\n\t%s",
			strings.Join(unexplained, "\n\t"))
	}
	if t.Failed() {
		t.FailNow()
	}

	// rows are every route's write, by route, then every case, by its route and name.
	type sweepRow struct {
		name  string
		route apiRoute
		write sessionActorWrite
	}
	var rows []sweepRow
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		rows = append(rows, sweepRow{name: name, route: routes[name], write: writes[name]})
	}
	for _, written := range cases {
		rows = append(rows, sweepRow{name: written.route + ", " + written.name, route: routes[written.route], write: written.write})
	}
	answers := make([][2]int, len(rows))
	for phase := range phases {
		if phase == 1 {
			makeRLSPrivate(t, sweep.database, sweep.served.deps.Events, private)
		}
		sweep.project = phases[phase].project
		for index, row := range rows {
			t.Run(phases[phase].name+" "+row.name, func(t *testing.T) {
				session := fmt.Sprintf("ses_sweep%d_%03d", phase, index)
				request := row.write.setup(t, sweep, session)
				if request.session != "" {
					session = request.session
				}
				before := refused.count()
				response := sweep.send(t, row.route, tourRequest{Path: request.path, Query: request.query, Header: request.header, Body: request.sent(t, session), As: cmp.Or(request.as, tourBearer("agent-token"))}, "")
				answers[index][phase] = response.Code
				if want := sweepWant(row.write.refused, response.Code); response.Code != want {
					t.Errorf("answered %d %s, want %d; refused:\n\t%s", response.Code, cutBody(response.Body.String()), want, refused.since(before))
					return
				}
				if row.write.code != "" && refusalCode(response.Body.Bytes()) != row.write.code {
					t.Errorf("answered %d %s, want the refusal %s (%s)", response.Code, cutBody(response.Body.String()), row.write.code, row.write.why)
					return
				}
				if row.write.stored != nil {
					row.write.stored(t, sweep, sweepSent{request: request, session: session, response: response})
				}
			})
		}
	}
	var differing []string
	for index, row := range rows {
		public, private := answers[index][0], answers[index][1]
		t.Logf("%s: %d with every project public, %d with one project private", row.name, public, private)
		switch write := row.write; {
		case write.refused != 0 && public != write.refused:
			differing = append(differing, fmt.Sprintf("%s answered %d with every project public, want %d (%s)", row.name, public, write.refused, write.why))
		case write.refused == 0 && (public < 200 || public > 299):
			differing = append(differing, fmt.Sprintf("%s answered %d with every project public, want a 2xx", row.name, public))
		}
		if private != public {
			differing = append(differing, fmt.Sprintf("%s answered %d with one project private, %d with every project public", row.name, private, public))
		}
	}
	if len(differing) > 0 {
		t.Errorf("%d answers of the %d writes differ from what they must be (0 is a write whose setup failed):\n\t%s",
			len(differing), len(rows), strings.Join(differing, "\n\t"))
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
	// A delivery's answer is the answer of the session it reached, tourRecipient, which the tour's
	// listener holds and every viewer of the phase's project sees.
	replyTo := func(object func(t *testing.T, sweep *actorSweep, issue tourIssue) string) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{
				path:    map[string]string{"id": object(t, sweep, sweep.issue(t))},
				body:    map[string]any{"attempt": 1, "body": "The sweep can ship."},
				session: tourRecipient,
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
	// no write of a group of the private project can be made: every viewer writes every group. The
	// group the write answers is read under the request role, which does not show the session's own
	// membership while a project is private, so the store's rows are read.
	group := sessionActorWrite{
		setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			return actorRequest{body: map[string]any{"name": "sweep group " + uuid.NewString(), "sessions": []string{session, sweep.seenSession(t)}}}
		},
		stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			id := idOf(t, "session group", sent.response)
			for _, member := range sent.request.body["sessions"].([]string) {
				sweep.holds(t, id, member, 1)
			}
		},
	}
	selfAdded := func(session string) map[string]any {
		return map[string]any{"name": "sweep group " + uuid.NewString(), "add": []string{session}}
	}
	// The session adds itself to alice's group of one, and renames it.
	joined := onGroup(selfAdded)
	joined.stored = func(t *testing.T, sweep *actorSweep, sent sweepSent) {
		sweep.holds(t, sent.request.path["id"], sent.session, 1)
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
	v2(http.MethodPut, "/comments/{id}/body", sessionActorWrite{
		setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			id := ownComment(t, sweep, session)
			_, etag := commentBodyRead(t, sweep.handler, id)
			return actorRequest{path: map[string]string{"id": id}, header: http.Header{"If-Match": {etag}},
				body: map[string]any{"body": "A remark of the session's own, saved at its ETag."}}
		},
		stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			stored := readThreadComment(t, sweep.handler, sent.request.path["id"])
			if stored.Body != sent.request.body["body"] {
				t.Errorf("the conditional save stored %q, want %q", stored.Body, sent.request.body["body"])
			}
		},
	})
	both(http.MethodDelete, "/comments/{id}", onID(ownComment, none))
	v1(http.MethodPost, "/comments/{id}/resolve", onID(ownComment, none))
	// /api/v2's state of a comment, an ask, a delivery and a result is one route of several
	// operations by the body's state; each is written in the state the session's own write takes.
	v2(http.MethodPut, "/comments/{id}/state", onID(ownComment, func() map[string]any { return map[string]any{"state": "resolved"} }))
	suggested := func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.suggestion(t, sweep.issue(t), true)}}
	}
	// A suggestion's accept and reject, and a thread's reopen, record the session that makes them
	// (correctionActor) and need no scope.
	v1(http.MethodPost, "/comments/{id}/accept", sessionActorWrite{setup: suggested})
	v1(http.MethodPost, "/comments/{id}/reject", sessionActorWrite{setup: suggested})
	v1(http.MethodPost, "/comments/{id}/reopen", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		comment := sweep.routeTour.comment(t, sweep.issue(t))
		if resolved := dispatchRequest(t, sweep.handler, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", map[string]any{}, "alice"); resolved.Code != http.StatusOK {
			t.Fatalf("resolve alice's thread %s: %d %s", comment, resolved.Code, resolved.Body.String())
		}
		return actorRequest{path: map[string]string{"id": comment}}
	}})
	// A document's title correction records the session that makes it (correctionActor).
	both(http.MethodPatch, "/artifacts/{id}", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
		document := sweep.document(t)
		return actorRequest{path: map[string]string{"id": document}, body: map[string]any{"name": "Renamed by " + session + " " + document + ".md"}}
	}})
	both(http.MethodDelete, "/artifacts/{id}", sessionActorWrite{
		setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{path: map[string]string{"id": sweep.document(t)}}
		},
		stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			kind, id := "session", sent.session
			if sweep.caller.login != "" {
				kind, id = "user", sweep.caller.login
			}
			requireDeletedBy(t, sweep.database, sent.request.path["id"], kind, id)
		},
	})
	both(http.MethodPost, "/artifacts/{id}/restores", sessionActorWrite{
		setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			document := sweep.document(t)
			removedDocument(t, sweep.handler, document)
			return actorRequest{path: map[string]string{"id": document}}
		},
		stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			requireLive(t, sweep.database, sent.request.path["id"])
		},
	})
	// A session removes its own subscription with no scope: the session the write names is the
	// one the setup subscribed (subscriptionRemover).
	both(http.MethodDelete, "/issues/{key}/subscribers/{session_id}", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		issue := sweep.issue(t)
		subscribed := sweep.routeTour.subscribeToIssue(t, issue.Key)
		return actorRequest{path: map[string]string{"key": issue.Key, "session_id": subscribed}, session: subscribed}
	}})
	both(http.MethodDelete, "/artifacts/{id}/subscribers/{session_id}", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		document := sweep.document(t)
		subscribed := sweep.routeTour.subscribeToDocument(t, document)
		return actorRequest{path: map[string]string{"id": document, "session_id": subscribed}, session: subscribed}
	}})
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
	both(http.MethodPost, "/issues/{key}/messages", onIssue(func(*testing.T, *actorSweep, tourIssue, string) map[string]any {
		return map[string]any{"body": "A message the sweep's session posts.", "target": "session:" + tourRecipient, "delivery": "btw"}
	}))
	both(http.MethodPatch, "/messages/{id}", onID(ownMessage, func() map[string]any { return map[string]any{"body": "Is the sweep green yet?"} }))
	both(http.MethodDelete, "/messages/{id}", onID(ownMessage, none))
	both(http.MethodPost, "/messages/{id}/deliveries", onID(ownMessage, func() map[string]any { return map[string]any{"delivery": "btw"} }))
	v1(http.MethodPost, "/messages/{id}/reply", replyTo(targeted))
	v2(http.MethodPost, "/messages/{id}/replies", replyTo(targeted))
	v1(http.MethodPost, "/messages/{id}/deliveries/{attempt}/accept", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.directMessage(t), "attempt": "1"}, session: tourRecipient}
	}})
	v2(http.MethodPut, "/messages/{id}/deliveries/{attempt}/state", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.directMessage(t), "attempt": "1"}, body: map[string]any{"state": "accepted"}, session: tourRecipient}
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
	// An answer names the ask's edit it answers, none for an ask never edited.
	askedOfAlice := func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.aliceAsk(t, sweep.issue(t))}, body: map[string]any{"text": "Yes.", "expected_edited_at": nil}}
	}
	v1(http.MethodPost, "/asks/{id}/answer", scoped(askedOfAlice))
	v1(http.MethodPost, "/asks/{id}/decline", scoped(askedOfAlice))
	both(http.MethodPut, "/asks/{id}/followers/{session_id}", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.aliceAsk(t, sweep.issue(t)), "session_id": session}}
	}})
	// The session that asks follows its own ask, so there is a follower to remove; a person's ask
	// has no session follower, so the person makes the session that stands for it follow first.
	both(http.MethodDelete, "/asks/{id}/followers/{session_id}", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
		ask := sweep.ask(t, sweep.issue(t), session)
		if sweep.caller.login != "" {
			sweep.as(t, session, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+session, map[string]any{}, http.StatusNoContent)
		}
		return actorRequest{path: map[string]string{"id": ask, "session_id": session}}
	}})
	both(http.MethodPost, "/artifacts/{id}/approval-requests", onSpec(map[string]any{"summary": "The sweep asks for the spec's approval."}))

	// The documents: an upload to an issue, a project and the session's own conversation, an edit,
	// a named version and a plan review, each by id and, at /api/v1, by slug; a review is a
	// person's.
	both(http.MethodPost, "/issues/{key}/artifacts", sessionActorWrite{
		setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			body := upload(sweep, "sweep-findings")
			body["content"] = "::::decision{#choice}\nWe chose the store.\n\n" +
				":::reading{#interpretation}\nThe store holds every record.\n:::\n::::\n"
			return actorRequest{path: map[string]string{"key": sweep.issue(t).Key}, body: body}
		},
		stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			if sent.response.Code != http.StatusCreated {
				t.Fatalf("the decision and reading upload answered %d, want 201", sent.response.Code)
			}
			document := decodeBody[artifactUploadResponse](t, sent.response).Artifact
			kind, id := graphstore.KindSession, sent.session
			if sweep.caller.login != "" {
				kind, id = graphstore.KindPerson, model.CanonicalLogin(sweep.caller.login)
			}
			count := func(ctx context.Context, q store.Queryer, sql string, args ...any) int {
				t.Helper()
				var n int
				if err := q.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
					t.Fatalf("count the uploaded blocks' author facts: %v", err)
				}
				return n
			}
			ctx := t.Context()
			const authorNode = `select count(*) from graph_nodes where kind = $1 and id = $2`
			if n := count(ctx, sweep.database.Pool, authorNode+` and source_event > 0`, kind, id); n != 1 {
				t.Errorf("the store holds %d nodes of %s %s caused by an event, want 1", n, kind, id)
			}
			const authorFact = `select count(*) from graph_tuples
				where from_kind = 'block' and from_id = $1 and kind = $2 and to_kind = $3 and to_id = $4 and asserted`
			for _, fact := range []struct{ block, kind string }{
				{"choice", graphstore.TupleDecidedBy},
				{"interpretation", graphstore.TupleAuthoredBy},
			} {
				if n := count(ctx, sweep.database.Pool, authorFact, document.RefKey+"#"+fact.block, fact.kind, kind, id); n != 1 {
					t.Errorf("block %s holds %d %s tuples to %s %s, want 1", fact.block, n, fact.kind, kind, id)
				}
			}
			if kind == graphstore.KindSession && count(ctx, sweep.database.Pool, `select count(*) from projects where private_since is not null`) > 0 {
				hidden := store.WithViewer(ctx, model.Viewer{Person: rlsUnlisted, Restricted: true, AnyPrivate: true})
				if n := count(hidden, sweep.served.deps.Store.Pool, authorNode, kind, id); n != 0 {
					t.Errorf("a limited viewer who sees no project reads %d nodes of %s, want 0", n, id)
				}
			}
		},
	})
	both(http.MethodPost, "/projects/{key}/artifacts", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"key": sweep.project}, body: upload(sweep, "sweep-design")}
	}})
	// An agent's conversation holds files, so the session uploads one as an agent does, into the
	// conversation of a session every viewer of the phase's project sees (seenSession): the file's
	// node is that conversation's, between its parties (graphstore.SessionScope), whom a viewer
	// sees or does not by the session rules, which are no part of this test.
	both(http.MethodPost, "/agents/{session_id}/artifacts", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		name := fmt.Sprintf("sweep-report-%d.txt", sweep.next())
		return actorRequest{path: map[string]string{"session_id": sweep.seenSession(t)}, body: map[string]any{"name": name}, file: name}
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
	both(http.MethodPatch, "/issues/{key}", sessionActorWrite{
		setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			issue, removed, added := sweep.issue(t), sweep.issue(t), sweep.issue(t)
			sweep.as(t, session, http.MethodPatch, "/api/v1/issues/"+issue.Key,
				map[string]any{"blocked_by": []string{removed.Key}}, http.StatusOK)
			return actorRequest{path: map[string]string{"key": issue.Key}, body: map[string]any{
				"title": "The sweep's session renamed this issue", "needs_add": []string{added.Key}, "needs_remove": []string{removed.Key},
			}, made: map[string]string{"added": added.Key, "removed": removed.Key}}
		},
		stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			added, removed := sent.request.made["added"], sent.request.made["removed"]
			requireBlockerChange(t, "the caller's blocker merge", decodeBody[blockerChangeAnswer](t, sent.response),
				[]string{added}, []string{added}, []string{removed})
			if stored := readTestIssue(t, sweep.handler, sent.request.path["key"]); !slices.Equal(stored.BlockedBy, []string{added}) {
				t.Errorf("the caller's blocker merge stored %v, want [%s]", stored.BlockedBy, added)
			}
		},
	})
	claim := onIssue(func(*testing.T, *actorSweep, tourIssue, string) map[string]any { return map[string]any{} })
	v1(http.MethodPost, "/issues/{key}/claim", claim)
	v2(http.MethodPut, "/issues/{key}/claim", claim)
	both(http.MethodDelete, "/issues/{key}/claim", onIssue(func(t *testing.T, sweep *actorSweep, issue tourIssue, session string) map[string]any {
		sweep.as(t, session, http.MethodPost, "/api/v1/issues/"+issue.Key+"/claim", map[string]any{}, http.StatusOK)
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
	both(http.MethodPost, "/issues/{key}/status-writes", onIssue(func(t *testing.T, sweep *actorSweep, issue tourIssue, _ string) map[string]any {
		return map[string]any{
			"status": "todo", "expected_sequence": readMarkedIssueState(t, sweep.database, issue.Key).lastSeq,
			"write_id": uuid.NewString(),
		}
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

	// The reasoning nodes under an issue: a lens on its spec, a constraint, a risk under alice's
	// pre-mortem, a finding of alice's lens, a triggered_by from alice's lens to the lens she
	// invoked before it, her lens marked overtaken, the settle of her proposal, and the conversion
	// of a pre-mortem document of one risk into a lens and that risk. The shared token proves no
	// author (graphstore.ProvesAuthor), so each node the session writes is its project's, and its
	// authored_by names the session. Each write that makes a node - the lens, the constraint, the
	// risk, the finding and the conversion - reads back its author's node and the authored_by to it
	// of each node it made (authors), which writeReasoningNodes states as the owner for a session,
	// so its private phase shows they land while a project is private.
	//
	// authors is write with a stored check that reads the nodes the write made off its answer
	// (made) and holds each to its author's node and authored_by (actorSweep.authored).
	authors := func(write sessionActorWrite, made func(t *testing.T, response *httptest.ResponseRecorder) []storedEnd) sessionActorWrite {
		write.stored = func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			sweep.authored(t, sent.session, made(t, sent.response)...)
		}
		return write
	}
	// madeOne is the one node of kind a write answers by its id: a lens, a constraint, a risk, or a
	// finding, which the store holds as a block (newFinding).
	madeOne := func(kind string) func(t *testing.T, response *httptest.ResponseRecorder) []storedEnd {
		return func(t *testing.T, response *httptest.ResponseRecorder) []storedEnd {
			return []storedEnd{{kind: kind, id: idOf(t, "the "+kind+" the write made", response)}}
		}
	}
	// converted is the lens and each risk a conversion answers, by their addresses.
	converted := func(t *testing.T, response *httptest.ResponseRecorder) []storedEnd {
		t.Helper()
		report := decodeBody[PremortemReport](t, response)
		addresses := []*string{report.Lens.Address}
		for _, risk := range report.Risks {
			addresses = append(addresses, risk.Address)
		}
		nodes := make([]storedEnd, 0, len(addresses))
		for _, address := range addresses {
			if address == nil {
				t.Fatalf("the conversion answered a node it made with no address: %s", response.Body.String())
			}
			kind, id, ok := decodeNodeAddress(*address)
			if !ok {
				t.Fatalf("decode the node address %s", *address)
			}
			nodes = append(nodes, storedEnd{kind: kind, id: id}.stored())
		}
		return nodes
	}
	both(http.MethodPost, "/issues/{key}/lenses", authors(onIssue(func(_ *testing.T, _ *actorSweep, issue tourIssue, _ string) map[string]any {
		return map[string]any{"on": "dispatch://" + issue.Key + "/spec", "kind": "trade-off"}
	}), madeOne(graphstore.KindLens)))
	v1(http.MethodPost, "/issues/{key}/constraints", authors(onIssue(func(*testing.T, *actorSweep, tourIssue, string) map[string]any {
		return map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}
	}), madeOne(graphstore.KindConstraint)))
	v1(http.MethodPost, "/issues/{key}/risks", authors(onIssue(func(t *testing.T, sweep *actorSweep, issue tourIssue, _ string) map[string]any {
		return map[string]any{
			"lens": sweep.aliceLens(t, issue, graphstore.LensKindPreMortem), "heading": "The sweep outgrows its bound.",
			"early_warning": "The check runs long.", "prevention": "Each route is written once.",
		}
	}), madeOne(graphstore.KindRisk)))
	// onLens is a write on a trade-off lens alice invoked on the issue's spec, which {id} names by
	// its address; body is the write's body, made once the lens is.
	onLens := func(body func(t *testing.T, sweep *actorSweep, issue tourIssue, lens string) map[string]any) sessionActorWrite {
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			issue := sweep.issue(t)
			lens := sweep.aliceLens(t, issue, "trade-off")
			return actorRequest{path: map[string]string{"key": issue.Key, "id": lens}, body: body(t, sweep, issue, lens)}
		}}
	}
	v1(http.MethodPost, "/issues/{key}/nodes/{id}/findings", authors(onLens(func(*testing.T, *actorSweep, tourIssue, string) map[string]any {
		return map[string]any{"text": "A finding the sweep's session adds."}
	}), madeOne(refs.BlockNodeKind)))
	v1(http.MethodPost, "/issues/{key}/nodes/{id}/state", onLens(func(*testing.T, *actorSweep, tourIssue, string) map[string]any {
		return map[string]any{"state": graphstore.StateOvertaken}
	}))
	// A triggered_by points at a lens invoked before the one it goes out of, so the lens it names
	// is alice's first.
	v1(http.MethodPost, "/issues/{key}/nodes/{id}/pointers", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		issue := sweep.issue(t)
		trigger := sweep.aliceLens(t, issue, "trade-off")
		return actorRequest{
			path: map[string]string{"key": issue.Key, "id": sweep.aliceLens(t, issue, "trade-off")},
			body: map[string]any{"kind": graphstore.TupleTriggeredBy, "action": pointerAppend, "to": trigger},
		}
	}})
	// A person settles any proposal, and any other caller only one whose author its credential
	// proves (maySettle). The shared token proves none, so maySettle refuses its settle of alice's
	// proposal 403 SETTLE_NOT_PERMITTED: the code settle's own rule, unchanged, gives that same
	// credential on this route, the one ground on which the sweep takes a refusal by its code
	// (sessionActorWrite.code), and it takes none for a route that can write under the shared token.
	// settleCases settle with credentials maySettle passes, and read back what each settle writes.
	settle := onLens(func(t *testing.T, sweep *actorSweep, issue tourIssue, lens string) map[string]any {
		if proposed := writeStateAs(t, sweep.handler, issue.Key, lens, graphstore.StateProposed, "alice"); proposed.Code != http.StatusOK {
			t.Fatalf("alice proposes %s: %d %s", lens, proposed.Code, proposed.Body.String())
		}
		return nil
	})
	settle.refused, settle.code = http.StatusForbidden, "SETTLE_NOT_PERMITTED"
	settle.why = "a caller that is no person settles only a proposal whose author its credential proves, and the shared token proves none (graphstore.ProvesAuthor): maySettle refuses it 403 SETTLE_NOT_PERMITTED"
	v1(http.MethodPost, "/issues/{key}/nodes/{id}/settle", settle)
	v1(http.MethodPost, "/issues/{key}/artifacts/{slug}/premortem-convert", authors(sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		issue := sweep.issue(t)
		document := sweep.issueDocument(t, issue.Key, "premortem.md", sweepPremortem)
		return actorRequest{path: map[string]string{"key": issue.Key, "slug": sweep.slugOf(t, document.ID)}, body: map[string]any{
			"prevented_by": []map[string]any{{"risk": 0, "checks": []string{}, "reason": "No check of the sweep covers it."}},
		}}
	}}, converted))

	// The records the issue's Legion daemon writes: its role holders, one session per role and
	// by session, a run's plan, and a run's end, rating, experiment and commits once its start is
	// written.
	holders := daemon(func(*testing.T, *actorSweep, tourIssue, string) (string, map[string]any) {
		return "", map[string]any{"holders": tourHolders}
	})
	v1(http.MethodPut, "/issues/{key}/role-holders", holders)
	v2(http.MethodPut, "/issues/{key}/role-holder-set", holders)
	// The set by session names two sessions of one role, one of them by the claim that works its
	// step, as the route tour publishes it (tourSessionHolders).
	v2(http.MethodPut, "/issues/{key}/role-holder-session-set", daemon(func(_ *testing.T, _ *actorSweep, issue tourIssue, _ string) (string, map[string]any) {
		return "", map[string]any{"holders": tourSessionHolders(issue)}
	}))
	both(http.MethodPut, "/issues/{key}/plans/{id}", daemon(func(*testing.T, *actorSweep, tourIssue, string) (string, map[string]any) {
		return uuid.NewString(), tourDefaultPlan()
	}))
	both(http.MethodPut, "/issues/{key}/steps/{id}", run(tourStepStart, tourStepEnd))
	both(http.MethodPut, "/issues/{key}/steps/{id}/rating", run(tourRetroStart, tourRating))
	both(http.MethodPut, "/issues/{key}/steps/{id}/experiment", run(tourStepStart, tourExperiment))
	both(http.MethodPut, "/issues/{key}/steps/{id}/commit-set", run(tourStepStart, tourCommits))

	// The projects: a new project, its settings on a project of its own, its spec and
	// architecture sources, its Legion daemon, and the clear of its Legion controller, which any
	// writer may make (publishing one is its daemon's broker credential's alone).
	// A credential that acts for no person names the person a project's unowned work lands on; a
	// person names none, so the project is the person's own (projects_owner_from_default).
	both(http.MethodPost, "/projects", sessionActorWrite{setup: func(_ *testing.T, sweep *actorSweep, _ string) actorRequest {
		body := map[string]any{"key": fmt.Sprintf("SWN%d", sweep.next()), "name": "A project the sweep's session creates"}
		if sweep.caller.login == "" {
			body["default_assignee"] = "alice"
		}
		return actorRequest{body: body}
	}})
	v2(http.MethodPatch, "/projects/{key}", onProject(func(*testing.T, *actorSweep) map[string]any {
		return map[string]any{"gated_steps": []string{"decisions", "spec"}}
	}))
	v1(http.MethodPut, "/projects/{key}/default-repository", onProject(func(*testing.T, *actorSweep) map[string]any {
		return map[string]any{"repo": "acme/widgets"}
	}))
	v1(http.MethodPut, "/projects/{key}/gated-steps", onProject(func(*testing.T, *actorSweep) map[string]any {
		return map[string]any{"steps": []string{"spec"}}
	}))
	v1(http.MethodPut, "/projects/{key}/proven-sessions", onProject(func(*testing.T, *actorSweep) map[string]any { return map[string]any{} }))
	both(http.MethodPut, "/projects/{key}/legion/daemon", onProject(func(*testing.T, *actorSweep) map[string]any {
		return map[string]any{"state_url": "http://legion-sweep.example:13370"}
	}))
	both(http.MethodPut, "/projects/{key}/controller", onProject(func(*testing.T, *actorSweep) map[string]any {
		return map[string]any{"session": nil}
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
	v1(http.MethodPatch, "/delivery/session-groups/{id}", joined)
	v2(http.MethodPatch, "/session-groups/{id}", joined)
	v1(http.MethodDelete, "/delivery/session-groups/{id}", onGroup(noGroupBody))
	v2(http.MethodDelete, "/session-groups/{id}", onGroup(noGroupBody))
	both(http.MethodPut, "/settings/delivery", sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		owner, name := sourceRepo(t, sweep)
		return actorRequest{body: map[string]any{
			"deploy_repo": owner + "/" + name, "deploy_workflow_path": ".github/workflows/deploy.yml",
			"production_job_names": []string{"release"}, "pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
			"population_authors": []string{"octocat"},
		}}
	}})
	return writes
}

// sessionActorCases is every case of TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic
// beyond its routes' own writes and settleCases, each at both versions of its route.
//
// The deliveries are to a session the tour's listener holds that has no graph node and no project
// tie (heldSession), which no viewer but its own sees while a project is private: a message the
// sweep's session sends it, which settles sent; a mention of it sent again after its first send
// failed, which settles sent; and its own answer to a mention and to a message whose send failed,
// which flips the attempt to sent. Each settle or answer writes the node of the session the stored
// attempt names (graphstore.QueueSessionRecorded), and the answer of a mention the delivered_to
// from its comment to that session (api's queueAnsweredDelivery), all of which each case reads.
//
// The group writes are a session's change of its own membership, in a group it made holding itself
// (ownGroup): it adds itself again, which changes nothing; it takes itself out, which leaves the
// other member; it renames a group that holds only itself; and it adds itself to alice's group
// while its own group holds it, which is refused 409 SESSION_IN_GROUP. The group a write answers
// is read under the request role, which does not show the session's own membership while a project
// is private, so each case reads the store's rows (delivery's holdsActor and refuseHeldSessions).
func sessionActorCases() []sessionActorCase {
	var cases []sessionActorCase
	add := func(name, method, v1, v2 string, write sessionActorWrite) {
		cases = append(cases,
			sessionActorCase{name: name, route: method + " /api/v1" + v1, write: write},
			sessionActorCase{name: name, route: method + " /api/v2" + v2, write: write})
	}
	attempt := func(t *testing.T, attempts []model.CommentDelivery, number int) model.CommentDelivery {
		t.Helper()
		for _, attempt := range attempts {
			if attempt.Attempt == number {
				return attempt
			}
		}
		t.Fatalf("the mention holds no attempt %d: %#v", number, attempts)
		return model.CommentDelivery{}
	}
	mentionSettled := func(t *testing.T, sweep *actorSweep, comment, session string, number int) {
		t.Helper()
		settled := attempt(t, settledCommentDeliveries(t, sweep.database, comment), number)
		if settled.State != model.DeliveryStateSent || settled.SessionID == nil || *settled.SessionID != session {
			t.Errorf("the mention's attempt %d settled %#v, want sent, pinned to %s", number, settled, session)
		}
		sweep.recorded(t, session)
	}
	messageSettled := func(t *testing.T, sweep *actorSweep, message, session string) {
		t.Helper()
		if attempts := messageAttempts(t, sweep.database, message); len(attempts) != 1 ||
			attempts[0].State != model.DeliveryStateSent || attempts[0].SessionID != session {
			t.Errorf("the message's attempts = %#v, want one sent attempt pinned to %s", attempts, session)
		}
		sweep.recorded(t, session)
	}

	add("a message to a session with no node and no project tie, which settles sent", http.MethodPost,
		"/issues/{key}/messages", "/issues/{key}/messages", sessionActorWrite{
			setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
				issue, reached := sweep.issue(t), sweep.heldSession(t, tourTakenSessions)
				return actorRequest{path: map[string]string{"key": issue.Key}, body: map[string]any{
					"body": "A message the sweep's session sends.", "target": "session:" + reached, "delivery": "btw",
				}}
			},
			stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
				reached := strings.TrimPrefix(sent.request.body["target"].(string), "session:")
				messageSettled(t, sweep, idOf(t, "the sweep's message", sent.response), reached)
			},
		})
	add("a mention sent again to such a session, which settles sent", http.MethodPost,
		"/comments/{id}/deliveries", "/comments/{id}/deliveries", sessionActorWrite{
			setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
				issue, reached := sweep.issue(t), sweep.heldSession(t, tourRetriedSessions)
				comment := sweep.failedMention(t, issue, reached)
				return actorRequest{path: map[string]string{"id": comment}, body: map[string]any{"delivery": "btw"}, made: map[string]string{"reached": reached}}
			},
			stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
				mentionSettled(t, sweep, sent.request.path["id"], sent.request.made["reached"], 2)
			},
		})
	add("such a session answers a mention whose send failed", http.MethodPost,
		"/comments/{id}/reply", "/comments/{id}/replies", sessionActorWrite{
			setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
				issue, reached := sweep.issue(t), sweep.heldSession(t, tourFailedSessions)
				return actorRequest{
					path:    map[string]string{"id": sweep.failedMention(t, issue, reached)},
					body:    map[string]any{"attempt": 1, "body": "Back, and the sweep can ship."},
					session: reached,
				}
			},
			stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
				comment := sent.request.path["id"]
				mentionSettled(t, sweep, comment, sent.session, 1)
				delivered, err := graphstore.CurrentOut(t.Context(), sweep.database.Pool, graphstore.KindComment, comment,
					[]string{graphstore.TupleDeliveredTo})
				if err != nil {
					t.Fatalf("read what comment %s was delivered to: %v", comment, err)
				}
				if len(delivered) != 1 || delivered[0].ToKind != graphstore.KindSession || delivered[0].ToID != sent.session {
					t.Errorf("comment %s states %+v as delivered, want one delivered_to %s", comment, delivered, sent.session)
				}
			},
		})
	add("such a session answers a message whose send failed", http.MethodPost,
		"/messages/{id}/reply", "/messages/{id}/replies", sessionActorWrite{
			setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
				issue, reached := sweep.issue(t), sweep.heldSession(t, tourFailedSessions)
				return actorRequest{
					path:    map[string]string{"id": sweep.failedMessage(t, issue, reached)},
					body:    map[string]any{"attempt": 1, "body": "Back, and green."},
					session: reached,
				}
			},
			stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
				messageSettled(t, sweep, sent.request.path["id"], sent.session)
			},
		})

	// own is a group the session made holding itself and, with other, one more session every
	// viewer of the phase's project sees, made "other", whose id the request's path names, with the
	// body edit gives.
	own := func(other bool, edit func(session string) map[string]any) func(t *testing.T, sweep *actorSweep, session string) actorRequest {
		return func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			made := map[string]string{}
			var members []string
			if other {
				made["other"] = sweep.seenSession(t)
				members = append(members, made["other"])
			}
			return actorRequest{path: map[string]string{"id": sweep.ownGroup(t, session, members...)}, body: edit(session), made: made}
		}
	}
	const groups, groupsV2 = "/delivery/session-groups/{id}", "/session-groups/{id}"
	add("the actor's session adds itself to a group that already holds it", http.MethodPatch, groups, groupsV2, sessionActorWrite{
		setup: own(true, func(session string) map[string]any { return map[string]any{"add": []string{session}} }),
		stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			sweep.holds(t, sent.request.path["id"], sent.session, 1)
			sweep.holds(t, sent.request.path["id"], sent.request.made["other"], 1)
		},
	})
	add("the actor's session takes itself out of a group", http.MethodPatch, groups, groupsV2, sessionActorWrite{
		setup: own(true, func(session string) map[string]any { return map[string]any{"remove": []string{session}} }),
		stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			sweep.holds(t, sent.request.path["id"], sent.session, 0)
			sweep.holds(t, sent.request.path["id"], sent.request.made["other"], 1)
		},
	})
	add("the actor's session renames a group that holds only itself", http.MethodPatch, groups, groupsV2, sessionActorWrite{
		setup: own(false, func(string) map[string]any { return map[string]any{"name": "sweep group renamed " + uuid.NewString()} }),
		stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			id, want := sent.request.path["id"], sent.request.body["name"].(string)
			var name string
			if err := sweep.database.Pool.QueryRow(t.Context(), `select name from delivery_session_groups where id = $1::uuid`, id).Scan(&name); err != nil {
				t.Fatalf("read group %s's name: %v", id, err)
			}
			if name != want {
				t.Errorf("group %s is named %q, want %q", id, name, want)
			}
			sweep.holds(t, id, sent.session, 1)
		},
	})
	add("the actor's session adds itself while another group holds it", http.MethodPatch, groups, groupsV2, sessionActorWrite{
		setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			held := sweep.ownGroup(t, session)
			return actorRequest{path: map[string]string{"id": sweep.group(t)}, body: map[string]any{"add": []string{session}}, made: map[string]string{"held": held}}
		},
		refused: http.StatusConflict,
		why:     "the session's own group holds it: delivery's refuseHeldSessions refuses its add 409 SESSION_IN_GROUP",
		stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			if code := refusalCode(sent.response.Body.Bytes()); code != "SESSION_IN_GROUP" {
				t.Errorf("the add was refused %q, want SESSION_IN_GROUP", code)
			}
			sweep.holds(t, sent.request.path["id"], sent.session, 0)
			sweep.holds(t, sent.request.made["held"], sent.session, 1)
		},
	})
	return cases
}

// settleCases are the cases of TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic that
// settle a proposal on an issue of the phase's public project with a credential maySettle passes,
// where it refuses the route's own write under the shared token (sessionActorWrites), each body
// naming the session as every write of the sweep names it: a person's token, alice's personal token
// holding the person scope (routeTour.personToken), settling alice's proposal; and the proposal's
// own session, through a broker token that proves it and names no person - a job's token naming
// the phase's project, which the case makes, since the sweep's world holds no such credential -
// whose author the proposal's made_by and the credential prove alike (graphstore.SameAuthor). Each
// carries its credential on its request (actorRequest.as), and each answers 200 in both phases.
//
// A settle writes the node's state and one state tuple at settled, and no author's node
// (graphstore.WriteState), so each case reads that, as the owner: the node's row at settled, and
// its newest state tuple at settled, signed by the actor the route recorded - alice for her token,
// as the person it acts for (writeNodeStateAs, actingPerson), whatever session the body names; and
// the session for the broker token (bearerSessionActor), for the job the token names - proven.
//
// TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCaller and
// TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing send every write under their own
// caller's credential, so neither makes these cases.
func settleCases() []sessionActorCase {
	const route = http.MethodPost + " /api/v1/issues/{key}/nodes/{id}/settle"
	// proposed is the settle's path of lens on issue, once alice, a person, has moved it into
	// proposed.
	proposed := func(t *testing.T, sweep *actorSweep, issue tourIssue, lens string) map[string]string {
		t.Helper()
		if moved := writeStateAs(t, sweep.handler, issue.Key, lens, graphstore.StateProposed, "alice"); moved.Code != http.StatusOK {
			t.Fatalf("alice proposes %s: %d %s", lens, moved.Code, moved.Body.String())
		}
		return map[string]string{"key": issue.Key, "id": lens}
	}
	// settled fails t unless the settle answered 200, its node settled from proposed, and the store
	// holds, read as the owner, the node's row at settled and its newest state tuple at settled,
	// signed by writer, proven.
	settled := func(t *testing.T, sweep *actorSweep, sent sweepSent, writer model.Actor) {
		t.Helper()
		address := sent.request.path["id"]
		if sent.response.Code != http.StatusOK {
			t.Errorf("the settle of %s answered %d %s, want 200", address, sent.response.Code, cutBody(sent.response.Body.String()))
		}
		if answered := decodeBody[nodeStateWritten](t, sent.response); answered.Node.State != graphstore.StateSettled ||
			answered.Previous != graphstore.StateProposed {
			t.Errorf("the settle of %s answered it %s from %s, want settled from proposed", address, answered.Node.State, answered.Previous)
		}
		node := storedNodeOf(t, sweep.database, address)
		if node.State != graphstore.StateSettled {
			t.Errorf("the store holds %s at %s, want settled", address, node.State)
		}
		if newest := newestStateTuple(t, sweep.database, node.Kind, node.ID); newest.ToID != graphstore.StateSettled ||
			!newest.Who.SameCredential(writer) || !newest.Who.Proven {
			t.Errorf("%s's newest state tuple is %s signed by %+v, want settled signed by %+v, proven", address, newest.ToID, newest.Who, writer)
		}
	}
	// job is the session a job's broker token proves, as the route records it: that session, for
	// the job, and for no person.
	job := func(session string) model.Actor {
		service := brokerTestJob
		return model.Actor{Kind: "session", ID: session, Service: &service}
	}
	return []sessionActorCase{{
		name: "a person's token settles alice's proposal, its body naming the session", route: route,
		write: sessionActorWrite{
			setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
				issue := sweep.issue(t)
				return actorRequest{path: proposed(t, sweep, issue, sweep.aliceLens(t, issue, "trade-off")), as: tourBearer(sweep.personToken)}
			},
			stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
				settled(t, sweep, sent, model.Actor{Kind: "user", ID: "alice"})
			},
		},
	}, {
		name: "the proposal's own session settles it through a broker token that proves it", route: route,
		write: sessionActorWrite{
			setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
				issue, caller, token := sweep.issue(t), newBrokerCaller(t), "a-sweep-token-of-"+session
				answer := liveJobNamedToken(caller.jkt)
				answer.Session, answer.Projects = session, []string{sweep.project}
				sweep.brokerTokens.Says(token, answer)
				invoked := sweep.serve(caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/lenses", token, map[string]any{
					"on": "dispatch://" + issue.Key + "/spec", "kind": "trade-off",
				}))
				if invoked.Code != http.StatusCreated {
					t.Fatalf("%s's lens on %s: %d %s", session, issue.Key, invoked.Code, invoked.Body.String())
				}
				lens := decodeBody[lensInvoked](t, invoked).Address
				// The case's premise: the proposal is the session's own, which its credential proved.
				if made := storedNodeOf(t, sweep.database, lens).MadeBy; !made.SameCredential(job(session)) || !made.Proven {
					t.Fatalf("%s is made by %+v, want %+v, proven: the proposal must be the session's own", lens, made, job(session))
				}
				return actorRequest{path: proposed(t, sweep, issue, lens), session: session, as: tourCaller{Token: token, Broker: caller}}
			},
			stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) { settled(t, sweep, sent, job(sent.session)) },
		},
	}}
}
