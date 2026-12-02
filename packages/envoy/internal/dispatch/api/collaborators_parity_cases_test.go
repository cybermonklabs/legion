package api

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// collaboratorsParityGoldenPath is the golden of the collaborators view: for each case of
// collaboratorsParityCases, the exact bodies both versions of GET collaborators answered at the
// base commit, which read an issue's Legion agents from the listener's registry. The base's
// recorder wrote it, and TestTheCollaboratorsViewFromRoleHoldersEqualsTheRegistryView compares the
// view that reads them from role holders with it.
const collaboratorsParityGoldenPath = "testdata/collaborators_parity.json"

// The two routes of the view, as the golden names each body. Both read issueCollaboratorsOf: v1
// answers it whole, and v2 pages its people and its sessions into one list
// (listIssueCollaboratorsV2), which readCollaboratorsParityBodies reads in one page.
const (
	collaboratorsParityV1Route = "GET /api/v1/issues/{key}/collaborators"
	collaboratorsParityV2Route = "GET /api/v2/issues/{key}/collaborators"
)

// collaboratorsParityKey is the issue every case seeds: the first issue of project TEST on a
// database of its own (storetest.Open), so each case's bodies name the same key at the base and at
// the head, and the registry entries the base was served could be written out by hand.
const collaboratorsParityKey = "TEST-1"

// collaboratorsParityGolden is collaboratorsParityGoldenPath: the base commit the bodies were
// recorded at, the command that recorded them, and by case name the body of each route.
type collaboratorsParityGolden struct {
	BaseCommit string                       `json:"base_commit"`
	RecordedBy string                       `json:"recorded_by"`
	Cases      map[string]map[string]string `json:"cases"`
}

// collaboratorsParityListener is the listener a case's server runs beside when the view that reads
// role holders answers it. Each kind is one the view must answer the same body beside, because it
// asks the listener nothing.
type collaboratorsParityListener int

const (
	// collaboratorsParityQuietListener answers a session lookup "no live session", as a listener
	// does for a session that is not running, and fails the test on any other request: the view
	// asks it nothing.
	collaboratorsParityQuietListener collaboratorsParityListener = iota
	// collaboratorsParityFailingListener answers every other request 503, as a listener with no
	// NATS responder does.
	collaboratorsParityFailingListener
	// collaboratorsParitySilentListener never answers, and the server's client gives it 100 ms.
	collaboratorsParitySilentListener
	// collaboratorsParityNoListener is the deployment that configured no listener.
	collaboratorsParityNoListener
)

// options are the server options of the listener l, serving for the length of t.
func (l collaboratorsParityListener) options(t *testing.T) testServerOptions {
	t.Helper()
	switch l {
	case collaboratorsParityQuietListener:
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if session, lookup := strings.CutPrefix(r.URL.Path, "/v1/registry/"); lookup {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "no live session " + session})
				return
			}
			t.Errorf("the listener was asked %s %s, and the collaborators view asks it nothing", r.Method, r.URL.String())
			http.NotFound(w, r)
		}))
		t.Cleanup(server.Close)
		return testServerOptions{envoyURL: server.URL}
	case collaboratorsParityFailingListener:
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if session, lookup := strings.CutPrefix(r.URL.Path, "/v1/registry/"); lookup {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "no live session " + session})
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "nats: no responders available for request"})
		}))
		t.Cleanup(server.Close)
		return testServerOptions{envoyURL: server.URL}
	case collaboratorsParitySilentListener:
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(server.Close)
		t.Cleanup(func() { close(release) })
		return testServerOptions{envoyURL: server.URL, envoyTimeout: 100 * time.Millisecond}
	case collaboratorsParityNoListener:
		return testServerOptions{}
	}
	t.Fatalf("collaboratorsParityListener %d is no listener a case runs beside", l)
	return testServerOptions{}
}

// collaboratorsParityPublication is one publication of the issue's daemon: the whole set of the
// issue's role holders at a time, as PUT /api/v1/issues/{key}/role-holders takes it.
type collaboratorsParityPublication struct {
	at      time.Time
	holders []issueRoleHolder
}

// collaboratorsParityEvent is one event a person or a session wrote on the issue, at a time.
type collaboratorsParityEvent struct {
	at        time.Time
	eventType string
	actor     model.Actor
}

// collaboratorsParityCase is one row of the parity table: the daemon's publications of the issue's
// role holders, the events people and sessions wrote on it, and the listener the server runs beside
// when the view reads role holders. Every time is a whole second of UTC (collaboratorsParityAt), so
// a time the base's registry spelled in RFC 3339 and one the server formats (timestampValue) are
// one string.
type collaboratorsParityCase struct {
	name         string
	listener     collaboratorsParityListener
	publications []collaboratorsParityPublication
	events       []collaboratorsParityEvent
}

// collaboratorsParityAt is hour:minute of 2026-10-26, UTC, the day every case is written on.
func collaboratorsParityAt(hour, minute int) time.Time {
	return time.Date(2026, time.October, 26, hour, minute, 0, 0, time.UTC)
}

// collaboratorsParityPerson is the actor of a person's write.
func collaboratorsParityPerson(login string) model.Actor {
	return model.Actor{Kind: "user", ID: login}
}

// collaboratorsParitySession is the actor of a session's write, stamping title as the session's
// own where it is not empty, as every route stamps the origin a request's actor carries: the
// events' trigger records it in session_titles, where delivery.ResolveSessionTitles reads it.
func collaboratorsParitySession(id, title string) model.Actor {
	actor := model.Actor{Kind: "session", ID: id}
	if title != "" {
		actor.Origin = &model.ActorOrigin{SessionTitle: title}
	}
	return actor
}

// collaboratorsParityTesterCase is a case of the base's
// TestIssueCollaboratorsAnswersWithoutTheRegistry (TestIssueCollaboratorsAskNoListener now): the
// tester role held by ses-tester, a person's comment and the tester's comment under its stamped
// title. Its three cases differ by the listener alone, so they hold the same data.
func collaboratorsParityTesterCase(name string, listener collaboratorsParityListener) collaboratorsParityCase {
	return collaboratorsParityCase{
		name:     name,
		listener: listener,
		publications: []collaboratorsParityPublication{
			{collaboratorsParityAt(0, 30), []issueRoleHolder{{Role: "tester", Session: "ses-tester"}}},
		},
		events: []collaboratorsParityEvent{
			{collaboratorsParityAt(1, 0), "comment.created", collaboratorsParityPerson("bob")},
			{collaboratorsParityAt(1, 10), "comment.created", collaboratorsParitySession("ses-tester", "Legion tester")},
		},
	}
}

// collaboratorsParityCases are the parity table's rows: one for the case of
// TestIssueCollaboratorsListsEverySourceOncePerPersonAndSession, one for each case of the base's
// TestIssueCollaboratorsAnswersWithoutTheRegistry (TestIssueCollaboratorsAskNoListener now), and
// the role orders and successions those two leave out.
var collaboratorsParityCases = []collaboratorsParityCase{
	{
		// The assignee (alice, as createInteractionIssue leaves the issue), a claim, a person's
		// comment, a person's message, the tester's message under its stamped title, the daemon's
		// own message (nobody), an ask, a person's answer and a document edit; the tester held by
		// one session, and the reviewer by one session and then by another. The publication at
		// 02:30 names the set already stored, as each boot of the daemon does, and so appends no
		// event.
		name:     "every source",
		listener: collaboratorsParityQuietListener,
		publications: []collaboratorsParityPublication{
			{collaboratorsParityAt(0, 30), []issueRoleHolder{{Role: "tester", Session: "ses-tester"}}},
			{collaboratorsParityAt(1, 0), []issueRoleHolder{{Role: "tester", Session: "ses-tester"}, {Role: "reviewer", Session: "ses-old-reviewer"}}},
			{collaboratorsParityAt(2, 0), []issueRoleHolder{{Role: "reviewer", Session: "ses-new-reviewer"}, {Role: "tester", Session: "ses-tester"}}},
			{collaboratorsParityAt(2, 30), []issueRoleHolder{{Role: "tester", Session: "ses-tester"}, {Role: "reviewer", Session: "ses-new-reviewer"}}},
		},
		events: []collaboratorsParityEvent{
			{collaboratorsParityAt(3, 0), "issue.claimed", collaboratorsParitySession("ses-claimer", "Implementer worker")},
			{collaboratorsParityAt(3, 10), "comment.created", collaboratorsParityPerson("bob")},
			{collaboratorsParityAt(3, 20), "message.created", collaboratorsParityPerson("carol")},
			{collaboratorsParityAt(3, 30), "message.created", collaboratorsParitySession("ses-tester", "stamped tester title")},
			{collaboratorsParityAt(3, 40), "message.created", collaboratorsParitySession(legionDaemonSessionOf(collaboratorsParityKey), "")},
			{collaboratorsParityAt(3, 50), "ask.opened", collaboratorsParitySession("ses-asker", "")},
			{collaboratorsParityAt(4, 0), "ask.answered", collaboratorsParityPerson("alice")},
			{collaboratorsParityAt(4, 10), "artifact.version", collaboratorsParitySession("ses-editor", "")},
		},
	},
	collaboratorsParityTesterCase("listener errors", collaboratorsParityFailingListener),
	collaboratorsParityTesterCase("listener times out", collaboratorsParitySilentListener),
	collaboratorsParityTesterCase("no listener configured", collaboratorsParityNoListener),
	{
		// The planner comes before the implementer in the order of legionclaim.Roles, though its
		// name sorts after the implementer's and the implementer started later, so neither an order
		// by name nor one newest first puts the planner there.
		name:     "planner and implementer",
		listener: collaboratorsParityQuietListener,
		publications: []collaboratorsParityPublication{
			{collaboratorsParityAt(0, 30), []issueRoleHolder{{Role: "planner", Session: "ses-planner"}}},
			{collaboratorsParityAt(1, 0), []issueRoleHolder{{Role: "planner", Session: "ses-planner"}, {Role: "implementer", Session: "ses-implementer"}}},
		},
		events: []collaboratorsParityEvent{
			{collaboratorsParityAt(1, 10), "ask.opened", collaboratorsParitySession("ses-planner", "Legion planner")},
			{collaboratorsParityAt(1, 20), "comment.created", collaboratorsParityPerson("bob")},
			{collaboratorsParityAt(1, 30), "message.created", collaboratorsParitySession("ses-implementer", "Legion implementer")},
		},
	},
	{
		// Two roles the deployment defines come after Legion's six, by name, whatever order they
		// started in; a session that holds no role comes after every one that does.
		name:     "a role the deployment defines",
		listener: collaboratorsParityQuietListener,
		publications: []collaboratorsParityPublication{
			{collaboratorsParityAt(0, 30), []issueRoleHolder{{Role: "code-checker", Session: "ses-code-checker"}}},
			{collaboratorsParityAt(1, 0), []issueRoleHolder{{Role: "code-checker", Session: "ses-code-checker"}, {Role: "architect", Session: "ses-architect"}}},
			{collaboratorsParityAt(1, 30), []issueRoleHolder{
				{Role: "code-checker", Session: "ses-code-checker"}, {Role: "architect", Session: "ses-architect"}, {Role: "checker", Session: "ses-checker"},
			}},
		},
		events: []collaboratorsParityEvent{
			{collaboratorsParityAt(2, 0), "message.created", collaboratorsParitySession("ses-code-checker", "Legion code-checker")},
			{collaboratorsParityAt(2, 10), "comment.created", collaboratorsParityPerson("bob")},
			{collaboratorsParityAt(2, 20), "comment.created", collaboratorsParitySession("ses-visitor", "A visitor")},
		},
	},
	{
		// A session holds the reviewer role, a publication leaves the role out, and a later one
		// gives it to another session: the first session was replaced by the second at the
		// second's start, not at the publication that left the role out.
		name:     "a role held, released, then held by another",
		listener: collaboratorsParityQuietListener,
		publications: []collaboratorsParityPublication{
			{collaboratorsParityAt(0, 30), []issueRoleHolder{{Role: "architect", Session: "ses-architect"}, {Role: "reviewer", Session: "ses-first-reviewer"}}},
			{collaboratorsParityAt(1, 0), []issueRoleHolder{{Role: "architect", Session: "ses-architect"}}},
			{collaboratorsParityAt(2, 0), []issueRoleHolder{{Role: "architect", Session: "ses-architect"}, {Role: "reviewer", Session: "ses-second-reviewer"}}},
		},
		events: []collaboratorsParityEvent{
			{collaboratorsParityAt(0, 45), "comment.created", collaboratorsParitySession("ses-first-reviewer", "First reviewer")},
			{collaboratorsParityAt(2, 30), "comment.created", collaboratorsParitySession("ses-second-reviewer", "Second reviewer")},
			{collaboratorsParityAt(2, 40), "comment.created", collaboratorsParityPerson("bob")},
		},
	},
}

// seedCollaboratorsParityCase builds a server with options and seeds case c on it: alice files
// collaboratorsParityKey, and then every publication and every event of c is written by SQL at its
// own time, in the order of their times, each event taking the issue's next sequence.
//
// The role holders are written as putIssueRoleHoldersFrom writes them, on the shared token where a
// daemon names its session in the body: each publication replaces the whole set, a pair it names
// again keeps the time it was first stored, and the set is held in the order the routes answer it
// (Legion's six in the order of legionclaim.Roles, then every other role by name). A publication
// that changes the set appends one issue.role_holders_changed event as the issue's daemon
// (legionDaemonSessionOf), at the publication's time, whose payload is issueRoleHoldersChange; one
// that names the set already stored appends none (sameRoleHolders). The last set is left in
// issue_role_holders, each pair with its time and daemon_proven false, and the project carries the
// mark of a project whose daemon publishes (project_role_holder_marks).
func seedCollaboratorsParityCase(t *testing.T, c collaboratorsParityCase, options testServerOptions) (http.Handler, string) {
	t.Helper()
	handler, database, _ := newTestServer(t, options)
	key := createInteractionIssue(t, handler, "TEST", "Collaborators parity", "The quick brown fox").Key
	if key != collaboratorsParityKey {
		t.Fatalf("the case's issue is %s, want %s: the golden's bodies and the base's registry entries name that key", key, collaboratorsParityKey)
	}

	type write struct {
		at        time.Time
		eventType string
		actor     model.Actor
		payload   any
	}
	writes := make([]write, 0, len(c.publications)+len(c.events))
	daemon := model.Actor{Kind: "session", ID: legionDaemonSessionOf(key)}
	stored := []issueRoleHolderRecord{}
	for _, publication := range c.publications {
		next := make([]issueRoleHolderRecord, 0, len(publication.holders))
		for _, holder := range publication.holders {
			recordedAt := publication.at
			if kept := slices.IndexFunc(stored, func(pair issueRoleHolderRecord) bool {
				return pair.Role == holder.Role && pair.Session == holder.Session
			}); kept >= 0 {
				recordedAt = stored[kept].RecordedAt
			}
			next = append(next, issueRoleHolderRecord{Role: holder.Role, Session: holder.Session, RecordedAt: recordedAt})
		}
		slices.SortFunc(next, func(left, right issueRoleHolderRecord) int {
			return cmp.Or(cmp.Compare(collaboratorsParityRoleRank(left.Role), collaboratorsParityRoleRank(right.Role)), strings.Compare(left.Role, right.Role))
		})
		if !sameRoleHolders(stored, next) {
			writes = append(writes, write{publication.at, "issue.role_holders_changed", daemon,
				issueRoleHoldersChange{Key: key, Holders: next, PreviousHolders: stored}})
		}
		stored = next
	}
	for _, event := range c.events {
		writes = append(writes, write{event.at, event.eventType, event.actor, struct{}{}})
	}
	slices.SortStableFunc(writes, func(left, right write) int { return left.at.Compare(right.at) })
	for _, written := range writes {
		insertEventAt(t, database, key, written.eventType, written.actor, written.payload, written.at)
	}

	ctx := context.Background()
	for _, pair := range stored {
		if _, err := database.Pool.Exec(ctx, `
			insert into issue_role_holders (issue_key, role, session, recorded_at, daemon_proven) values ($1, $2, $3, $4, false)
		`, key, pair.Role, pair.Session, pair.RecordedAt); err != nil {
			t.Fatalf("store %s's %s %s: %v", key, pair.Role, pair.Session, err)
		}
	}
	if len(c.publications) > 0 {
		if _, err := database.Pool.Exec(ctx, `
			insert into project_role_holder_marks (project_key, marked_at) values ($1, $2) on conflict do nothing
		`, legionProjectOf(key), c.publications[0].at); err != nil {
			t.Fatalf("mark project %s as one whose daemon publishes: %v", legionProjectOf(key), err)
		}
	}
	return handler, key
}

// collaboratorsParityRoleRank is role's place in legionclaim.Roles, every other role after the
// six, as the stored set is ordered (issueRoleHoldersStatement).
func collaboratorsParityRoleRank(role string) int {
	if rank := slices.Index(legionclaim.Roles, role); rank >= 0 {
		return rank
	}
	return len(legionclaim.Roles)
}

// insertEventAt appends one event of eventType to key's log by SQL, as actor and at the time at,
// with payload as its payload, taking the issue's next sequence as insertIssueEvent does. It
// notifies nobody, as an event the broker appends quietly.
func insertEventAt(t *testing.T, database *store.Store, key, eventType string, actor model.Actor, payload any, at time.Time) {
	t.Helper()
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		t.Fatalf("encode the actor of a %s event: %v", eventType, err)
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the payload of a %s event: %v", eventType, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, last_seq, $2, $3::jsonb, $4::jsonb, false, $5 from next
	`, key, eventType, string(actorJSON), string(payloadJSON), at); err != nil {
		t.Fatalf("insert a %s event on %s: %v", eventType, key, err)
	}
}

// readCollaboratorsParityBodies reads the collaborators of key through both routes as alice, and
// answers each body byte for byte by its route. The v2 read asks for the largest page a list
// answers (maxListLimit), and fails unless that page holds the whole list, so it is the whole
// answer, as v1's is.
func readCollaboratorsParityBodies(t *testing.T, handler http.Handler, key string) map[string]string {
	t.Helper()
	bodies := map[string]string{}
	for route, target := range map[string]string{
		collaboratorsParityV1Route: "/api/v1/issues/" + key + "/collaborators",
		collaboratorsParityV2Route: "/api/v2/issues/" + key + "/collaborators?limit=" + strconv.Itoa(maxListLimit),
	} {
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		bodies[route] = response.Body.String()
	}
	var page struct {
		Items []json.RawMessage `json:"items"`
		Total int               `json:"total"`
	}
	if err := json.Unmarshal([]byte(bodies[collaboratorsParityV2Route]), &page); err != nil {
		t.Fatalf("decode %s: %v", collaboratorsParityV2Route, err)
	}
	if len(page.Items) != page.Total {
		t.Fatalf("%s answered %d of %d rows in one page, want the whole list", collaboratorsParityV2Route, len(page.Items), page.Total)
	}
	return bodies
}
