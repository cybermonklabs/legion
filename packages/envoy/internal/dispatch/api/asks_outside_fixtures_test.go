package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const outsideOddsSession = "session-asks-at-odds"

type outsideRig struct {
	handler   http.Handler
	database  *store.Store
	deps      Deps
	documents *docs.Service
	settles   *clocktest.Fake
}

func newOutsideRig(t *testing.T, adjust ...func(*testServerOptions)) outsideRig {
	t.Helper()
	settles := clocktest.New(time.Now())
	options := testServerOptions{documentClock: settles, browserPeers: true}
	for _, change := range adjust {
		change(&options)
	}
	handler, database, deps, served := newRegisteredTestServer(t, options)
	liftAdviceLimit(served)
	return outsideRig{handler: handler, database: database, deps: deps, documents: deps.Docs.(*docs.Service), settles: settles}
}

func serveOutside(t *testing.T, deps Deps) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	testcleanup.Add(t, served.waitBackground)
	liftAdviceLimit(served)
	return mux
}

func liftAdviceLimit(served *server) {
	served.adviceQueryHook = func(ctx context.Context, tx pgx.Tx, _ string) error {
		_, err := tx.Exec(ctx, `set local statement_timeout = 0`)
		return err
	}
}

func (rig outsideRig) settle(t *testing.T, document string) {
	t.Helper()
	settleNow(t, rig.documents, rig.database, document, rig.settles)
}

type outsideCaller struct{ person, session string }

func outsidePerson(login string) outsideCaller { return outsideCaller{person: login} }

func outsideSession(id string) outsideCaller { return outsideCaller{session: id} }

func (caller outsideCaller) actor() outsideActor {
	if caller.session != "" {
		return outsideActor{Kind: "session", ID: caller.session}
	}
	return outsideActor{Kind: "user", ID: caller.person}
}

func (caller outsideCaller) send(t *testing.T, handler http.Handler, method, target string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if caller.session == "" {
		return dispatchRequest(t, handler, method, target, body, caller.person)
	}
	body = maps.Clone(body)
	if body == nil {
		body = map[string]any{}
	}
	body["actor"] = map[string]any{"kind": "session", "id": caller.session}
	return sessionRequest(t, handler, method, target, body)
}

func (caller outsideCaller) must(t *testing.T, handler http.Handler, method, target string, body map[string]any, status int) *httptest.ResponseRecorder {
	t.Helper()
	response := caller.send(t, handler, method, target, body)
	if response.Code != status {
		t.Fatalf("%s %s: status=%d body=%s, want %d", method, target, response.Code, response.Body.String(), status)
	}
	return response
}

func outsideRead[T any](t *testing.T, handler http.Handler, target string) T {
	t.Helper()
	return decodeBody[T](t, outsidePerson("alice").must(t, handler, http.MethodGet, target, nil, http.StatusOK))
}

type outsideActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type outsideOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type outsideApprovalDocument struct {
	ArtifactID       string `json:"artifact_id"`
	Name             string `json:"name"`
	Version          int    `json:"version"`
	RequestedVersion int    `json:"requested_version"`
}

type outsideAsk struct {
	ID            string          `json:"id"`
	Kind          string          `json:"kind"`
	Author        outsideActor    `json:"author"`
	Question      string          `json:"question"`
	Options       []outsideOption `json:"options"`
	Multiple      bool            `json:"multiple"`
	Urgency       string          `json:"urgency"`
	State         string          `json:"state"`
	WaitingOn     string          `json:"waiting_on"`
	Ref           string          `json:"ref"`
	BlockID       string          `json:"block_id"`
	EditedAt      *string         `json:"edited_at"`
	OpenedEventID int64           `json:"opened_event_id"`
	Anchor        any             `json:"anchor"`
	Answer        *struct {
		User     string   `json:"user"`
		Selected []string `json:"selected"`
		Text     string   `json:"text"`
	} `json:"answer"`
	Approval *struct {
		Documents []outsideApprovalDocument `json:"documents"`
	} `json:"approval"`
	Thread *struct {
		Answers []struct {
			Text string `json:"text"`
		} `json:"answers"`
		Followers []struct {
			SessionID string `json:"session_id"`
		} `json:"followers"`
	} `json:"thread"`
}

func (ask outsideAsk) followers() []string {
	followers := []string{}
	if ask.Thread != nil {
		for _, follower := range ask.Thread.Followers {
			followers = append(followers, follower.SessionID)
		}
	}
	slices.Sort(followers)
	return followers
}

type outsideAskPage struct {
	Items []outsideAsk `json:"items"`
	Total int          `json:"total"`
}

func outsideAsksOf(t *testing.T, handler http.Handler, issue, state string) []outsideAsk {
	t.Helper()
	page := outsideRead[outsideAskPage](t, handler, "/api/v2/issues/"+issue+"/asks?limit=20&include=thread&state="+state)
	if len(page.Items) != page.Total {
		t.Fatalf("the %s asks of %s: %d items of a total of %d, want one page", state, issue, len(page.Items), page.Total)
	}
	return page.Items
}

func outsideAskAt(t *testing.T, handler http.Handler, id string) outsideAsk {
	t.Helper()
	return outsideRead[outsideAsk](t, handler, "/api/v2/asks/"+id+"?include=thread")
}

type outsideEvent struct {
	ID      int64        `json:"id"`
	Type    string       `json:"type"`
	Actor   outsideActor `json:"actor"`
	Payload struct {
		ID           string       `json:"id"`
		BlockID      string       `json:"block_id"`
		Reason       string       `json:"reason"`
		AskID        string       `json:"ask_id"`
		AskState     string       `json:"ask_state"`
		AskWaitingOn string       `json:"ask_waiting_on"`
		Turn         string       `json:"turn"`
		SessionID    string       `json:"session_id"`
		By           outsideActor `json:"by"`
		ThreadLogins []string     `json:"thread_logins"`
	} `json:"payload"`
}

func outsideEventsOf(t *testing.T, handler http.Handler, issue string) []outsideEvent {
	t.Helper()
	return outsideRead[[]outsideEvent](t, handler, "/api/v1/issues/"+issue+"/events?limit=200")
}

func outsideEventsOfType(events []outsideEvent, eventType string) []outsideEvent {
	return slices.DeleteFunc(slices.Clone(events), func(event outsideEvent) bool { return event.Type != eventType })
}

func outsideEventLines(events []outsideEvent) []string {
	lines := make([]string, len(events))
	for index, event := range events {
		lines[index] = event.Type
		if event.Payload.BlockID != "" {
			lines[index] += " " + event.Payload.BlockID
		}
	}
	return lines
}

type outsideIssue struct {
	Key  string `json:"key"`
	Spec string `json:"primary_artifact_id"`
}

func createOutsideIssue(t *testing.T, handler http.Handler, project, title, spec string) outsideIssue {
	t.Helper()
	if project := outsidePerson("alice").send(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": project, "name": project + " project"}); project.Code != http.StatusCreated && project.Code != http.StatusConflict {
		t.Fatalf("create the project: status=%d body=%s", project.Code, project.Body.String())
	}
	return decodeBody[outsideIssue](t, outsidePerson("alice").must(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": title, "spec": spec, "force": true}, http.StatusCreated))
}

func outsideAskBlock(id, body string) string {
	return ":::ask{#" + id + "}\n" + body + "\n:::\n"
}

func outsideInsert(markdown string) map[string]any {
	return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}}}
}

func outsideReferences(t *testing.T, handler http.Handler, ask outsideAsk, kinds string) []string {
	t.Helper()
	read := graphEdges(t, handler, url.Values{"from": {ask.Ref}, "kind": {kinds}})
	if len(read.UnknownKinds) > 0 {
		t.Fatalf("the references read knows no kind %v", read.UnknownKinds)
	}
	edges := make([]string, len(read.Edges))
	for index, edge := range read.Edges {
		edges[index] = edge.Kind + " " + edge.Node.Kind + " " + edge.Node.ID
	}
	slices.Sort(edges)
	return edges
}

func outsideAskOfBlock(t *testing.T, asks []outsideAsk, block string) outsideAsk {
	t.Helper()
	for _, ask := range asks {
		if ask.BlockID == block {
			return ask
		}
	}
	t.Fatalf("no ask of the question block %s among %s", block, asJSON(t, asks))
	return outsideAsk{}
}

type outsideApprovalAnswer struct {
	Ask        *outsideAsk `json:"ask"`
	ArtifactID string      `json:"artifact_id"`
	Version    int         `json:"version"`
	Approval   struct {
		State         string        `json:"state"`
		LatestVersion int           `json:"latest_version"`
		AskID         string        `json:"ask_id"`
		WaitingOn     string        `json:"waiting_on"`
		RequestedBy   *outsideActor `json:"requested_by"`
	} `json:"approval"`
	Coverage       []string `json:"coverage"`
	CoverageUnread bool     `json:"coverage_unread"`
}

func approvalRequestsAt(version, document string) string {
	return "/api/" + version + "/artifacts/" + document + "/approval-requests"
}

type outsideRelated struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Href string `json:"href"`
}

type outsideAdvice struct {
	IssueStatus             string `json:"issue_status"`
	SessionWritesSinceHuman int    `json:"session_writes_since_human"`
	YourOpenAsks            []struct {
		ID       string `json:"id"`
		Question string `json:"question"`
	} `json:"your_open_asks"`
	DeclinedAsks []struct {
		ID       string `json:"id"`
		Question string `json:"question"`
		Note     string `json:"note"`
	} `json:"declined_asks"`
	Suggestions *struct {
		Outcome string           `json:"outcome"`
		Related []outsideRelated `json:"related"`
	} `json:"suggestions"`
}

type outsideTextAsk struct {
	BlockID    string `json:"block_id"`
	State      string `json:"state"`
	AnsweredBy string `json:"answered_by"`
	Answer     string `json:"answer"`
}

type outsideText struct {
	Markdown string           `json:"markdown"`
	Asks     []outsideTextAsk `json:"asks"`
}

func outsideTextOf(t *testing.T, handler http.Handler, document string) outsideText {
	t.Helper()
	return outsideRead[outsideText](t, handler, "/api/v1/artifacts/"+document+"/text")
}

type askAtOdds struct {
	issue outsideIssue
	ask   outsideAsk
}

type asksAtOdds struct{ closedIssue, openRow, openNode askAtOdds }

func putAsksAtOdds(t *testing.T, database *store.Store, decided, open string) {
	t.Helper()
	moved, err := database.Pool.Exec(t.Context(), `
		update graph_tuples set from_id = $2
		where from_kind = 'ask' and from_id = $1
			and kind in ('answer_state', 'answer', 'answered_at', 'answered_by', 'selected', 'resolution', 'decided_by')
	`, decided, open)
	if err != nil || moved.RowsAffected() == 0 {
		t.Fatalf("move the decision on the node of %s to %s: %d tuples moved, %v", decided, open, moved.RowsAffected(), err)
	}
}

type outsideRelation struct{ Kind, ToKind, To, Event string }

func outsideRelationsOf(t *testing.T, database *store.Store, ask string) []outsideRelation {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select kind, to_kind, to_id, coalesce((select type from events where id = source_event), 'no event')
		from (
			select distinct on (kind, to_kind, case when to_kind <> 'value' then to_id end) kind, to_kind, to_id, source_event, asserted
			from graph_tuples where from_kind = 'ask' and from_id = $1
			order by kind, to_kind, case when to_kind <> 'value' then to_id end, seq desc
		) newest
		where asserted
		order by kind, to_kind, to_id
	`, ask)
	if err != nil {
		t.Fatalf("read the relations of the ask %s: %v", ask, err)
	}
	relations, err := pgx.CollectRows(rows, pgx.RowToStructByPos[outsideRelation])
	if err != nil {
		t.Fatalf("read the relations of the ask %s: %v", ask, err)
	}
	return relations
}

func seedAsksAtOdds(t *testing.T, handler http.Handler, database *store.Store, project string) asksAtOdds {
	t.Helper()
	ask := func(title string) askAtOdds {
		issue := createOutsideIssue(t, handler, project, title, "A spec.\n")
		return askAtOdds{issue: issue, ask: decodeBody[outsideAsk](t, outsideSession(outsideOddsSession).must(t, handler, http.MethodPost,
			"/api/v2/issues/"+issue.Key+"/asks", map[string]any{"question": title + "?"}, http.StatusCreated))}
	}
	seeded := asksAtOdds{
		closedIssue: ask("An open ask on a closed issue"),
		openRow:     ask("An ask open in its row and answered in its node"),
		openNode:    ask("An ask answered in its row and open in its node"),
	}
	outsidePerson("alice").must(t, handler, http.MethodPut, "/api/v2/asks/"+seeded.openNode.ask.ID+"/state",
		map[string]any{"state": "answered", "text": "Answered.", "expected_edited_at": nil}, http.StatusOK)
	putAsksAtOdds(t, database, seeded.openNode.ask.ID, seeded.openRow.ask.ID)
	closeOverItsOpenAsk(t, database, seeded.closedIssue.issue.Key)
	return seeded
}

func closeOverItsOpenAsk(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	seedExec(t, database, "the issue closed under its open ask", `update issues set status = 'done', closed_at = now() where key = $1`, issue)
}

type outsideBackend struct {
	handler http.Handler
	pid     uint32
}

func (rig outsideRig) backends(t *testing.T) (first, second outsideBackend) {
	t.Helper()
	first.handler, first.pid = oneConnectionHandler(t, rig.deps)
	second.handler, second.pid = oneConnectionHandler(t, rig.deps)
	return first, second
}

type outsideWriter struct {
	backend outsideBackend
	send    func(http.Handler) *httptest.ResponseRecorder
	settles string
}

func (rig outsideRig) queue(t *testing.T, issue string, writers ...outsideWriter) []*httptest.ResponseRecorder {
	t.Helper()
	holder, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds %s: %v", issue, err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(t.Context(), holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold the owner lock of %s: %v", issue, err)
	}
	answered := make([]chan *httptest.ResponseRecorder, len(writers))
	for index, writer := range writers {
		if writer.settles != "" {
			rig.documents.SettleNow(writer.settles)
			storetest.WaitForLockWaiters(t, holder, index+1)
			continue
		}
		answered[index] = make(chan *httptest.ResponseRecorder, 1)
		go func() { answered[index] <- writer.send(writer.backend.handler) }()
		if answer, early := storetest.WaitForQueuedBehind(t, holder, writer.backend.pid, answered[index]); early {
			t.Fatalf("writer %d answered %d %s and did not wait for the owner lock of %s", index+1, answer.Code, answer.Body.String(), issue)
		}
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("release the owner lock of %s: %v", issue, err)
	}
	answers := make([]*httptest.ResponseRecorder, len(writers))
	for index := range writers {
		if answered[index] != nil {
			answers[index] = testwait.Receive(t, fmt.Sprintf("the answer to writer %d of %s", index+1, issue), answered[index])
		}
	}
	return answers
}
