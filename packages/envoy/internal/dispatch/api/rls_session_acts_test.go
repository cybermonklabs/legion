package api

// rls_session_acts_test.go holds TestSessionActsAreRecordedAndFilled: the record of the projects a
// session acted in (session_projects), written by each append of a proven session's event and
// filled once from the stored events by the backfill that then writes session_projects_filled's
// row (access.FillSessionProjects), as the agents list reads them through the session rule
// (access.SessionClause).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The sessions the rows name. The stand-in listener lists each of them (actsSessions) but
// actsPerson.
const (
	// actsViewer is the viewer's own session: rlsMember's, a full member who does not see rlsHush.
	actsViewer = "ses_acts_viewer"
	// actsPublic is rlsOwner's session that acts only in rlsOpen, a public project.
	actsPublic = "ses_acts_public"
	// actsHush is rlsOwner's session that acts in rlsHush before the fill.
	actsHush = "ses_acts_hush"
	// actsLive is rlsOwner's session that acts in rlsHush after the fill.
	actsLive = "ses_acts_live"
	// actsNamed is a session that a shared or a personal token names in a request body.
	actsNamed = "ses_acts_named"
	// actsListedHush is a session that never acts, whose listener list names rlsHush.
	actsListedHush = "ses_acts_listed_hush"
	// actsListedOpen is a session that never acts, whose listener list names rlsOpen alone.
	actsListedOpen = "ses_acts_listed_open"
	// actsPerson is a session of rlsOwner's that acts in rlsHush after the fill for its person:
	// its writes are recorded as rlsOwner, with an act naming the session (api's actingPerson).
	actsPerson = "ses_acts_person"
)

// actsSessions is the stand-in listener's record of the sessions. Every session but
// actsListedHush is listed with rlsOpen alone, a list the viewer sees: such a session with no pair
// passes an open viewer once the pairs are filled, so only its pair in rlsHush keeps it from the
// viewer, and a pair that is missing shows it.
const actsSessions = `[` +
	`{"session_id":"` + actsViewer + `","title":"Bob's agent","projects":["` + rlsOpen + `"]},` +
	`{"session_id":"` + actsPublic + `","title":"Alice's open agent","projects":["` + rlsOpen + `"]},` +
	`{"session_id":"` + actsHush + `","title":"Alice's early agent","projects":["` + rlsOpen + `"]},` +
	`{"session_id":"` + actsLive + `","title":"Alice's late agent","projects":["` + rlsOpen + `"]},` +
	`{"session_id":"` + actsNamed + `","title":"A named agent","projects":["` + rlsOpen + `"]},` +
	`{"session_id":"` + actsListedHush + `","title":"An agent listing HUSH","projects":["` + rlsHush + `"]},` +
	`{"session_id":"` + actsListedOpen + `","title":"An agent listing OPEN","projects":["` + rlsOpen + `"]}]`

// newActsListener is a stand-in Envoy listener serving actsSessions as its list and its records.
func newActsListener(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			writeSessionRecord(t, w, actsSessions, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(actsSessions))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// actsWorld is a row's world: rlsOwner and rlsMember, full members; rlsOpen, public, and rlsHush,
// private unless the world is all public, owned by rlsOwner, each with its first issue; no
// session_projects_filled row; the stand-in listener and broker; and the viewer, rlsMember's
// broker-issued token naming actsViewer.
type actsWorld struct {
	*rlsServer
	broker *ciphertokentest.StubBroker
	caller *brokerCaller
	issue  map[string]string
	viewer string
}

func newActsWorld(t *testing.T, private bool) *actsWorld {
	t.Helper()
	database := storetest.Open(t)
	seedPeople(t, database, rlsOwner, rlsMember)
	broker := ciphertokentest.NewStubBroker(t)
	w := &actsWorld{
		rlsServer: newRLSServer(t, database, rlsServerConfig{broker: broker, envoyURL: newActsListener(t).URL}),
		broker:    broker, caller: newBrokerCaller(t), issue: map[string]string{},
	}
	for _, project := range []string{rlsOpen, rlsHush} {
		w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
		w.issue[project] = createdIssue(t, "file "+project+"'s issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "The " + rlsWord[project] + " issue",
		})).Key
	}
	if private {
		makeRLSPrivate(t, database, w.deps.Events, rlsHush)
	}
	w.awaitWork(t)
	w.viewer = w.token("a-broker-token-of-bobs-viewer", actsViewer, rlsMember)
	return w
}

// token has the broker answer name as a token of person's own naming session and listing projects,
// bound to the world's caller, and answers name.
func (w *actsWorld) token(name, session, person string, projects ...string) string {
	answer := personScopedTokenAnswer(w.caller.jkt)
	answer.Session, answer.Person, answer.Projects = session, person, projects
	w.broker.Says(name, answer)
	return name
}

// act is session's act in project: a comment on project's issue under a broker-issued token of
// rlsOwner's that names session and lists project, which proves the session.
func (w *actsWorld) act(t *testing.T, session, project string) {
	t.Helper()
	token := w.token("a-broker-token-of-"+session+"-in-"+project, session, rlsOwner, project)
	commented := w.serve(t, w.caller.presenting(t, http.MethodPost, "/api/v1/issues/"+w.issue[project]+"/comments", token,
		map[string]any{"body": session + " was here."}))
	if commented.Code != http.StatusCreated {
		t.Fatalf("%s's comment on %s: %d %s, want 201", session, w.issue[project], commented.Code, cutBody(commented.Body.String()))
	}
	w.awaitWork(t)
}

// agentsResponse is the viewer's answer of the agents list of version (v1 or v2).
func (w *actsWorld) agentsResponse(t *testing.T, version string) *httptest.ResponseRecorder {
	t.Helper()
	listed := w.serve(t, w.caller.presenting(t, http.MethodGet, "/api/"+version+"/agents", w.viewer, nil))
	if listed.Code != http.StatusOK {
		t.Fatalf("the viewer's GET /api/%s/agents: %d %s, want 200", version, listed.Code, cutBody(listed.Body.String()))
	}
	return listed
}

// agents is the session ids the viewer's agents list of version holds, in its order.
func (w *actsWorld) agents(t *testing.T, version string) []string {
	t.Helper()
	listed := w.agentsResponse(t, version)
	var rows []agentResponse
	if version == "v2" {
		rows = decodeBody[page[agentResponse]](t, listed).Items
	} else {
		rows = decodeBody[[]agentResponse](t, listed)
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.SessionID)
	}
	return ids
}

// requireAgents fails t unless the viewer's agents list of version holds each of holds and none
// of lacks, after what names.
func (w *actsWorld) requireAgents(t *testing.T, version, after string, holds, lacks []string) {
	t.Helper()
	listed := w.agents(t, version)
	for _, session := range holds {
		if !slices.Contains(listed, session) {
			t.Errorf("%s, the viewer's GET /api/%s/agents is %v, which leaves out %s", after, version, listed, session)
		}
	}
	for _, session := range lacks {
		if slices.Contains(listed, session) {
			t.Errorf("%s, the viewer's GET /api/%s/agents is %v, which holds %s", after, version, listed, session)
		}
	}
}

// requireKnown fails t unless the viewer's GET /api/v1/agents/known, asked about each of holds and
// lacks, answers each of holds and none of lacks, after what names.
func (w *actsWorld) requireKnown(t *testing.T, after string, holds, lacks []string) {
	t.Helper()
	answered := w.serve(t, w.caller.presenting(t, http.MethodGet, knownSessionsPath(slices.Concat(holds, lacks)...), w.viewer, nil))
	if answered.Code != http.StatusOK {
		t.Fatalf("the viewer's GET /api/v1/agents/known: %d %s, want 200", answered.Code, cutBody(answered.Body.String()))
	}
	known := []string{}
	for _, session := range decodeBody[knownSessions](t, answered).Sessions {
		known = append(known, session.SessionID)
	}
	for _, session := range holds {
		if !slices.Contains(known, session) {
			t.Errorf("%s, the viewer's GET /api/v1/agents/known answers %v, which leaves out %s", after, known, session)
		}
	}
	for _, session := range lacks {
		if slices.Contains(known, session) {
			t.Errorf("%s, the viewer's GET /api/v1/agents/known answers %v, which holds %s", after, known, session)
		}
	}
}

// requireOnlyOwn fails t unless the viewer's agents list holds its own session alone.
func (w *actsWorld) requireOnlyOwn(t *testing.T, after string) {
	t.Helper()
	if listed := w.agents(t, "v1"); !reflect.DeepEqual(listed, []string{actsViewer}) {
		t.Errorf("%s, the viewer's GET /api/v1/agents is %v, want its own session %s alone", after, listed, actsViewer)
	}
}

// pairs is the projects session_projects records for session, comma-separated and sorted, "" for
// none.
func (w *actsWorld) pairs(t *testing.T, session string) string {
	t.Helper()
	return actsPairs(t, w.database, session)
}

func actsPairs(t *testing.T, database *store.Store, session string) string {
	t.Helper()
	var pairs string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(project_key, ',' order by project_key), '') from session_projects where session_id = $1
	`, session).Scan(&pairs); err != nil {
		t.Fatalf("read %s's pairs: %v", session, err)
	}
	return pairs
}

// actsFill runs the backfill in a transaction of the system store and commits it, failing t
// unless it wrote the marker (it did not find it written) or the commit fails.
func actsFill(t *testing.T, database *store.Store) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fill: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	pairs, alreadyFilled, err := access.FillSessionProjects(ctx, tx)
	if err != nil {
		t.Fatalf("fill session_projects: %v", err)
	}
	if alreadyFilled {
		t.Fatalf("the fill found session_projects filled already, want it to fill it")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fill: %v", err)
	}
	return pairs
}

// TestSessionActsAreRecordedAndFilled: with rlsHush private and the viewer actsViewer, rlsMember's
// session, a full member who does not see rlsHush. Before the backfill has written
// session_projects_filled's row the viewer's agents list holds no session but its own (P1). The
// backfill, which Dispatch runs at start while the row is absent, records the pairs and writes the
// row in its caller's transaction: while that transaction is open the list is still the viewer's
// own session alone, and once it commits the list holds another member's session that acted only
// in rlsOpen and not the one that acted in rlsHush before the fill (P2). A session that acts in
// rlsHush after the fill under a broker-issued token naming it is recorded and kept from the
// viewer's list, and one that acts there for its person through such a token is recorded too
// (P3); an act whose session a shared or personal token names in the body records no pair (P4).
// With no private project the list is the same before and after the fill (P5). The backfill
// reads the proven mark: a marked act, a session's or a person's act's session, records its pair,
// an unmarked one records it where the mark may not yet have been written - before the first
// marked event plus the rollout's margin, or anywhere when no event carries the mark - and not
// after that line (P6). Both versions of the agents list, and GET /api/v1/agents/known, keep only
// the sessions access.SessionClause passes for the viewer (P7).
func TestSessionActsAreRecordedAndFilled(t *testing.T) {
	t.Parallel()
	t.Run("P1_before_the_fill_only_the_viewers_own_session", func(t *testing.T) {
		t.Parallel()
		w := newActsWorld(t, true)
		w.act(t, actsPublic, rlsOpen)
		w.act(t, actsHush, rlsHush)
		if pairs := w.pairs(t, actsHush); pairs != rlsHush {
			t.Fatalf("session_projects records %q for %s, which acted in %s: the row proves nothing", pairs, actsHush, rlsHush)
		}
		w.requireOnlyOwn(t, "before the fill")
	})
	t.Run("P2_the_fill_shows_what_the_rule_shows", func(t *testing.T) {
		t.Parallel()
		w := newActsWorld(t, true)
		w.act(t, actsPublic, rlsOpen)
		w.act(t, actsHush, rlsHush)
		// The deployment as the release before the live writer leaves it: the acts are stored and
		// no pair records them (migration 20261116081157_session_projects_proven emptied the
		// table), so only the fill places actsHush in rlsHush.
		if _, err := w.database.Pool.Exec(context.Background(), `delete from session_projects`); err != nil {
			t.Fatalf("empty session_projects: %v", err)
		}
		ctx := context.Background()
		tx, err := w.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the fill: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		pairs, alreadyFilled, err := access.FillSessionProjects(ctx, tx)
		if err != nil || alreadyFilled {
			t.Fatalf("fill session_projects: %d pairs, already filled %t, %v; want the fill", pairs, alreadyFilled, err)
		}
		// The fill has written its pairs and the marker and not committed: every other connection
		// reads the state before it, with no marker, which shows no session but the viewer's own.
		w.requireOnlyOwn(t, "while the fill's transaction is open")
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the fill: %v", err)
		}
		if got := w.pairs(t, actsHush) + " " + w.pairs(t, actsPublic); got != rlsHush+" "+rlsOpen {
			t.Errorf("after the fill session_projects records %q for %s and %s, want %s and %s", got, actsHush, actsPublic, rlsHush, rlsOpen)
		}
		w.requireAgents(t, "v1", "after the fill commits", []string{actsViewer, actsPublic}, []string{actsHush})
	})
	t.Run("P3_a_live_act_is_recorded", func(t *testing.T) {
		t.Parallel()
		w := newActsWorld(t, true)
		actsFill(t, w.database)
		w.act(t, actsLive, rlsHush)
		w.act(t, actsPublic, rlsOpen)
		if pairs := w.pairs(t, actsLive); pairs != rlsHush {
			t.Errorf("after %s's act in %s under a token naming it, session_projects records %q for it, want %s", actsLive, rlsHush, pairs, rlsHush)
		}
		// actsPerson acts as its person: rlsOwner's answer to an ask on rlsHush's issue, through a
		// broker-issued token that names actsPerson, is recorded as rlsOwner with an act naming the
		// session the token proved.
		ask := decodeBody[model.Ask](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+w.issue[rlsHush]+"/asks", map[string]any{
			"question": "Ship it?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}, http.StatusCreated)).ID
		answerToken := w.token("a-broker-token-of-"+actsPerson+"-in-"+rlsHush, actsPerson, rlsOwner, rlsHush)
		answered := w.serve(t, w.caller.presenting(t, http.MethodPost, "/api/v1/asks/"+ask+"/answer", answerToken,
			map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}))
		if answered.Code != http.StatusOK {
			t.Fatalf("%s's answer for %s: %d %s, want 200", actsPerson, rlsOwner, answered.Code, cutBody(answered.Body.String()))
		}
		w.awaitWork(t)
		if actor := latestAskEventActor(t, w.database, ask, "ask.answered"); actor.Kind != "user" || actor.Act == nil ||
			actor.Act.Session != actsPerson || !actor.Act.SessionProven {
			t.Fatalf("the ask.answered event's actor is %+v, want %s with an act naming %s, proven: the row proves nothing", actor, rlsOwner, actsPerson)
		}
		if pairs := w.pairs(t, actsPerson); pairs != rlsHush {
			t.Errorf("after %s's act in %s for its person, session_projects records %q for it, want %s", actsPerson, rlsHush, pairs, rlsHush)
		}
		// actsPublic, which acted in rlsOpen alone, is the control: the list is not empty.
		w.requireAgents(t, "v1", "after "+actsLive+"'s act in "+rlsHush, []string{actsViewer, actsPublic}, []string{actsLive})
	})
	t.Run("P4_a_named_session_records_no_pair", func(t *testing.T) {
		t.Parallel()
		// The fill runs first, so only the live writer could record a pair of either act. The
		// viewer's agents list stores the listener's answer, whose record lists actsNamed with
		// rlsOpen alone, so the session rule passes actsNamed to the writers below, which name it.
		w := newActsWorld(t, true)
		actsFill(t, w.database)
		w.requireAgents(t, "v1", "with the pairs filled", []string{actsNamed}, nil)
		named := map[string]any{"kind": "session", "id": actsNamed}
		if shared := w.bearer(t, "agent-token", http.MethodPost, "/api/v1/issues/"+w.issue[rlsOpen]+"/comments",
			map[string]any{"body": "Named under the shared token.", "actor": named}); shared.Code != http.StatusCreated {
			t.Fatalf("a comment under the shared token naming %s: %d %s, want 201", actsNamed, shared.Code, cutBody(shared.Body.String()))
		}
		personal := personalTokenOwnedBy(t, w.database, rlsOwner, model.ScopePerson)
		if _, err := w.database.Pool.Exec(context.Background(), `update agent_tokens set projects = $2 where id = $1::uuid`,
			personalTokenID(t, w.database, personal), []string{rlsHush}); err != nil {
			t.Fatalf("list %s on the personal token: %v", rlsHush, err)
		}
		if mine := w.bearer(t, personal, http.MethodPost, "/api/v1/issues/"+w.issue[rlsHush]+"/comments",
			map[string]any{"body": "Named under a personal token.", "actor": named}); mine.Code != http.StatusCreated {
			t.Fatalf("a comment under %s's personal token naming %s: %d %s, want 201", rlsOwner, actsNamed, mine.Code, cutBody(mine.Body.String()))
		}
		w.awaitWork(t)
		if pairs := w.pairs(t, actsNamed); pairs != "" {
			t.Errorf("acts whose session a shared and a personal token named in the body recorded %q for %s, want no pair", pairs, actsNamed)
		}
		// The control: a proved act in the same world records its pair.
		w.act(t, actsPublic, rlsOpen)
		if pairs := w.pairs(t, actsPublic); pairs != rlsOpen {
			t.Errorf("%s's act under a token naming it recorded %q, want %s: the row proves nothing", actsPublic, pairs, rlsOpen)
		}
	})
	t.Run("P5_all_public_unchanged", func(t *testing.T) {
		t.Parallel()
		w := newActsWorld(t, false)
		w.act(t, actsPublic, rlsOpen)
		w.act(t, actsHush, rlsHush)
		before := decodeBody[[]map[string]any](t, w.agentsResponse(t, "v1"))
		actsFill(t, w.database)
		after := decodeBody[[]map[string]any](t, w.agentsResponse(t, "v1"))
		if !reflect.DeepEqual(before, after) {
			t.Errorf("with no private project the viewer's agents list moved with the fill:\nbefore %v\nafter  %v", before, after)
		}
		w.requireAgents(t, "v1", "with no private project", []string{actsViewer, actsPublic, actsHush, actsListedHush}, nil)
	})
	t.Run("P6_the_backfill_reads_the_proven_mark", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ('SIX', 'Six', 'alice');
			insert into issues (key, project_key, number, title, status, created_by, rank)
				values ('SIX-1', 'SIX', 1, 'Six', 'todo', '{"kind":"user","id":"alice"}', 'U');
		`); err != nil {
			t.Fatalf("seed SIX and its issue: %v", err)
		}
		// line is the first event that carries the mark, which phase two stores; the line the
		// fill draws is a margin past it.
		line := time.Now().UTC().Add(-10 * 24 * time.Hour).Truncate(time.Microsecond)
		margin := access.SessionActsMarkMargin
		seq := 0
		storeEvent := func(actor map[string]any, at time.Time) {
			t.Helper()
			seq++
			if _, err := database.Pool.Exec(ctx, `
				insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				values ('SIX-1', $1, 'comment.created', $2, '{}', false, $3)
			`, seq, actor, at); err != nil {
				t.Fatalf("store %v's act at %s: %v", actor, at, err)
			}
		}
		storeAct := func(session string, proven bool, at time.Time) {
			t.Helper()
			actor := map[string]any{"kind": "session", "id": session}
			if proven {
				actor["proven"] = true
			}
			storeEvent(actor, at)
		}
		require := func(phase string, want map[string]string) {
			t.Helper()
			for session, pairs := range want {
				if got := actsPairs(t, database, session); got != pairs {
					t.Errorf("%s, session_projects records %q for %s, want %q", phase, got, session, pairs)
				}
			}
		}
		// Phase one: no stored event carries the mark, so the fill cannot rule out a proved act
		// anywhere, and every unmarked act records its pair.
		storeAct("ses_six_early", false, line.Add(-5*24*time.Hour))
		storeAct("ses_six_late", false, line.Add(margin+time.Hour))
		if pairs := actsFill(t, database); pairs != 2 {
			t.Errorf("with no marked event the fill recorded %d pairs, want 2", pairs)
		}
		require("with no marked event", map[string]string{"ses_six_early": "SIX", "ses_six_late": "SIX"})
		// Phase two, the marker taken back: the first marked act draws the line a margin past it.
		// An unmarked act before the line, as one a build of the rollout that did not write the
		// mark stored, records its pair; one after it, which a build writing the mark stored
		// unmarked, records none. A marked act records its pair from its first act, and so does a
		// person's act whose act carries a session with its mark (api's actingPerson), after the
		// line too.
		if _, err := database.Pool.Exec(ctx, `delete from session_projects_filled`); err != nil {
			t.Fatalf("take the marker back: %v", err)
		}
		storeAct("ses_six_marked", true, line)
		storeAct("ses_six_marked", true, line.Add(2*24*time.Hour))
		storeAct("ses_six_rollout", false, line.Add(margin-time.Hour))
		storeEvent(map[string]any{
			"kind": "user", "id": "alice", "proven": true,
			"act": map[string]any{"session": "ses_six_person", "session_proven": true},
		}, line.Add(margin+2*time.Hour))
		if pairs := actsFill(t, database); pairs != 4 {
			t.Errorf("with a marked event the fill recorded %d pairs, want 4", pairs)
		}
		require("with a marked event", map[string]string{
			"ses_six_early": "SIX", "ses_six_marked": "SIX", "ses_six_rollout": "SIX", "ses_six_late": "",
		})
		require("with a marked act for a person", map[string]string{"ses_six_person": "SIX"})
		var firstAt time.Time
		if err := database.Pool.QueryRow(ctx, `select first_at from session_projects where session_id = 'ses_six_marked'`).Scan(&firstAt); err != nil {
			t.Fatalf("read ses_six_marked's first_at: %v", err)
		}
		if !firstAt.Equal(line) {
			t.Errorf("ses_six_marked's first_at is %s, want its first act's %s", firstAt, line)
		}
		// A third start finds the marker and writes nothing.
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the third fill: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if pairs, alreadyFilled, err := access.FillSessionProjects(ctx, tx); err != nil || !alreadyFilled || pairs != 0 {
			t.Errorf("a fill after the marker: %d pairs, already filled %t, %v; want nothing written", pairs, alreadyFilled, err)
		}
	})
	t.Run("P7_the_agents_list_keeps_what_the_session_rule_passes", func(t *testing.T) {
		t.Parallel()
		w := newActsWorld(t, true)
		actsFill(t, w.database)
		for _, version := range []string{"v1", "v2"} {
			w.requireAgents(t, version, "with the pairs filled", []string{actsViewer, actsListedOpen}, []string{actsListedHush})
		}
		// The agents list has stored the listener's answer, which lists all three, so each is a
		// session Dispatch holds a record of: only the session rule leaves actsListedHush out.
		w.requireKnown(t, "with the pairs filled", []string{actsViewer, actsListedOpen}, []string{actsListedHush})
	})
}
