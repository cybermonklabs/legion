package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestGlobalChildEventsConcealPrivateParent(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	parent := rig.issue(t, privateTestProject, "Private parent", nil)
	child := rig.issue(t, brokerTestProject, "Public child", map[string]any{"parent": parent})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, authorized bool) *socketClient {
		t.Helper()
		header := asUser(brokerTestPerson)
		if !authorized {
			header = rig.caller.presenting(t, http.MethodGet, "/ws/live", scopedToken, nil).Header
		}
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
			servedBy(rig.database).read()
	}
	after := eventHead(t, rig.database)
	inside, outside := dial(t, true), dial(t, false)
	subscribeEvents(t, inside, "events", nil)
	subscribeEvents(t, outside, "events", nil)
	rig.makePrivate(t)
	requireTaken(t, "read the private parent without access",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusNotFound)
	requireTaken(t, "change the public child's status",
		rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "in_progress"}), http.StatusOK)
	const markerTitle = "End of public child events"
	last := rig.issue(t, brokerTestProject, markerTitle, nil)

	assert := func(t *testing.T, events []json.RawMessage, authorized bool) {
		t.Helper()
		for _, raw := range events {
			var event struct {
				Type     string          `json:"type"`
				IssueKey json.RawMessage `json:"issue_key"`
				Project  *string         `json:"project"`
				Payload  struct {
					Child string `json:"child_key"`
					To    string `json:"to"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event.Type != "child.status" || event.Payload.Child != child {
				continue
			}
			if event.Payload.To != "in_progress" {
				t.Errorf("visible child status missing: %s", raw)
			}
			if authorized {
				if string(event.IssueKey) != fmt.Sprintf("%q", parent) || event.Project == nil || *event.Project != privateTestProject {
					t.Errorf("authorized reader lost the parent address: %s", raw)
				}
			} else if string(event.IssueKey) != "null" || event.Project == nil || *event.Project != "" || strings.Contains(string(raw), parent) {
				t.Errorf("public child event names its private parent: %s", raw)
			}
			return
		}
		t.Errorf("public child's status event is missing (authorized=%t): %s", authorized, events)
	}
	readSocket := func(t *testing.T, client *socketClient) []json.RawMessage {
		t.Helper()
		var events []json.RawMessage
		for {
			frame, event := nextEvent(t, client, "events")
			if event.IssueKey != nil && *event.IssueKey == last && event.Type == "issue.created" {
				return events
			}
			events = append(events, frame.Event)
		}
	}
	t.Run("live", func(t *testing.T) {
		assert(t, readSocket(t, inside), true)
		assert(t, readSocket(t, outside), false)
	})
	t.Run("replay", func(t *testing.T) {
		for _, authorized := range []bool{true, false} {
			client := dial(t, authorized)
			if start := subscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
				t.Fatalf("resume skipped the backlog: %+v", start)
			}
			assert(t, readSocket(t, client), authorized)
		}
	})
	for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(base, func(t *testing.T) {
			path := fmt.Sprintf("%s?after=%d", base, after)
			for _, authorized := range []bool{true, false} {
				body := awaitHorizonRead(t, rig.database, path, func() string {
					var response *httptest.ResponseRecorder
					if authorized {
						response = rig.asPerson(t, http.MethodGet, path, nil)
					} else {
						response = rig.send(t, scopedToken, http.MethodGet, path, nil)
					}
					requireTaken(t, path, response, http.StatusOK)
					return response.Body.String()
				}, func(body string) bool { return strings.Contains(body, markerTitle) }, func(body string) string { return body })
				var events []json.RawMessage
				var err error
				if base == "/api/v2/events" {
					var page struct{ Items []json.RawMessage }
					err = json.Unmarshal([]byte(body), &page)
					events = page.Items
				} else {
					err = json.Unmarshal([]byte(body), &events)
				}
				if err != nil {
					t.Fatal(err)
				}
				assert(t, events, authorized)
			}
		})
	}
}

func TestALimitedMembersFramesNameNoParentOfAnotherPublicProject(t *testing.T) {
	t.Parallel()
	const limited, full = "bob@example.com", "carol@example.com"
	database := storetest.Open(t)
	seedPeople(t, database, limited, full)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	parent := createPlainIssue(t, rig.handler, "BETA")
	child := createPlainIssue(t, rig.handler, "ALPHA")
	seedMember(t, database, rig.served.deps, limited, "restricted", "ALPHA")
	since := eventHead(t, database)
	live := map[string]*socketClient{}
	for _, login := range []string{limited, full} {
		live[login] = rig.dialBuild(t, "dev", asUser(login))
		subscribeEvents(t, live[login], "events", nil)
	}
	for _, change := range []map[string]any{{"parent": parent}, {"status": "in_progress"}} {
		requireTaken(t, fmt.Sprintf("change the child: %v", change),
			dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+child, change, "alice"), http.StatusOK)
	}
	last := seedEvents(t, database, child, 1, 0)

	read := func(t *testing.T, client *socketClient, login string) {
		t.Helper()
		updates, named := 0, 0
		for {
			frame, event := nextEvent(t, client, "events")
			if strings.Contains(string(frame.Event), parent) {
				named++
				if login == limited {
					t.Errorf("%s's %s frame names %s: %s", login, event.Type, parent, frame.Event)
				}
			}
			if event.IssueKey != nil && *event.IssueKey == child && event.Type == "issue.updated" {
				updates++
			}
			if event.ID == last {
				break
			}
		}
		if updates == 0 {
			t.Errorf("%s got no issue.updated of %s", login, child)
		}
		if login == full && named == 0 {
			t.Errorf("no frame of %s names %s, so the changes carry no parent to hide", login, parent)
		}
	}
	for _, login := range []string{limited, full} {
		t.Run("live/"+login, func(t *testing.T) { read(t, live[login], login) })
		t.Run("replay/"+login, func(t *testing.T) {
			client := rig.dialBuild(t, "dev", asUser(login))
			if start := subscribeEventsStart(t, client, "events", &since); !start.ReplayComplete {
				t.Fatalf("the replay is incomplete: %+v", start)
			}
			read(t, client, login)
		})
	}
}

func TestLiveProjectionReadsGrantsBeforeALowerEventIDArrives(t *testing.T) {
	t.Parallel()
	held := clocktest.Held()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), clock: held, liveSocketClock: held})
	parent := rig.issue(t, privateTestProject, "Parent whose project closes", nil)
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	header := rig.caller.presenting(t, http.MethodGet, "/ws/live", scopedToken, nil).Header
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
		servedBy(rig.database).read()
	subscribeEvents(t, client, "events", nil)
	child := rig.issue(t, brokerTestProject, "Visible child", map[string]any{"parent": parent})
	_, warm := eventOfType(t, client, "events", "issue.created")
	if warm.IssueKey == nil || *warm.IssueKey != child || !strings.Contains(string(warm.Payload), parent) {
		t.Fatalf("the reader did not first receive the child's public parent: %+v %s", warm, warm.Payload)
	}

	ctx := t.Context()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	queued, err := rig.deps.Events.Append(ctx, tx, issueOwner(child).event("issue.updated",
		model.Actor{Kind: "user", ID: brokerTestPerson}, map[string]any{"key": child, "parent": parent}))
	if err != nil {
		t.Fatal(err)
	}
	rig.makePrivate(t)
	if high := eventHead(t, rig.database); high <= queued.ID {
		t.Fatalf("the access change id %d must commit ahead of the lower id %d", high, queued.ID)
	}
	requireTaken(t, "read the parent after its project closes",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusNotFound)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		_, event := nextEvent(t, client, "events")
		if event.ID < queued.ID {
			continue
		}
		if event.ID != queued.ID || event.IssueKey == nil || *event.IssueKey != child {
			t.Fatalf("the visible queued event %d was lost before the access-change event: %+v", queued.ID, event)
		}
		if strings.Contains(string(event.Payload), parent) {
			t.Errorf("queued event %d named the parent after revocation: %s", event.ID, event.Payload)
		}
		break
	}
}

func TestLiveEventsHideASecondPrivateProjectWithoutANotice(t *testing.T) {
	t.Parallel()
	const secondProject = "PRIV2"
	held := clocktest.Held()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), clock: held, liveSocketClock: held})
	seedSessionProjects(t, rig.database, secondProject)
	rig.makePrivate(t)
	parent := rig.issue(t, secondProject, "Second private parent", nil)
	child := rig.issue(t, brokerTestProject, "Child of second parent", map[string]any{"parent": parent})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	header := rig.caller.presenting(t, http.MethodGet, "/ws/live", scopedToken, nil).Header
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
		servedBy(rig.database).read()
	subscribeEvents(t, client, "events", nil)

	warmIssue := rig.issue(t, secondProject, "Visible before second project closes", nil)
	_, warm := eventOfType(t, client, "events", "issue.created")
	if warm.IssueKey == nil || *warm.IssueKey != warmIssue {
		t.Fatalf("the reader did not receive the second project's event while it was public: %+v", warm)
	}

	ctx := t.Context()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.SetOwner(ctx, tx, rig.deps.Events, secondProject, brokerTestPerson, by); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, rig.deps.Events, secondProject, model.ProjectPrivate, by, noWaitRestriction); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireTaken(t, "read the second private parent without access",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusNotFound)

	hiddenIssue := rig.issue(t, secondProject, "Hidden after second project closes", nil)
	requireTaken(t, "update the public child of the second private parent",
		rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "in_progress"}), http.StatusOK)
	marker := rig.issue(t, brokerTestProject, "Marker after second project closes", nil)

	sawChild := false
	for {
		frame, event := nextEvent(t, client, "events")
		if event.IssueKey != nil && *event.IssueKey == hiddenIssue {
			t.Fatalf("live socket leaked event of second private project %s without notice: %s", secondProject, frame.Event)
		}
		if event.Type == "child.status" && strings.Contains(string(frame.Event), child) {
			sawChild = true
			var decoded struct {
				IssueKey json.RawMessage `json:"issue_key"`
				Project  *string         `json:"project"`
			}
			if err := json.Unmarshal(frame.Event, &decoded); err != nil {
				t.Fatal(err)
			}
			if string(decoded.IssueKey) != "null" || decoded.Project == nil || *decoded.Project != "" || strings.Contains(string(frame.Event), parent) {
				t.Errorf("child event leaked second private parent %s without notice: %s", parent, frame.Event)
			}
		}
		if event.IssueKey != nil && *event.IssueKey == marker && event.Type == "issue.created" {
			break
		}
	}
	if !sawChild {
		t.Fatalf("public child status event for %s was missing", child)
	}
}

func TestLiveArtifactEventsProjectPrivateWritersOnStreamAndReplay(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	issue := rig.issue(t, brokerTestProject, "Readable streamed document", nil)
	hidden := rig.issue(t, privateTestProject, "Hidden writer", nil)
	rig.makePrivate(t)
	requireTaken(t, "deny the source-only reader the private writer's issue",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+hidden, nil), http.StatusNotFound)
	const writerToken = "private-streamed-document-writer"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Projects, answer.Session = []string{privateTestProject}, "session-private-streamed-writer"
	rig.broker.Says(writerToken, answer)
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(authorized bool) *socketClient {
		t.Helper()
		header := asUser(brokerTestPerson)
		if !authorized {
			header = rig.caller.presenting(t, http.MethodGet, "/ws/live", scopedToken, nil).Header
		}
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
			servedBy(rig.database).read()
	}
	after := eventHead(t, rig.database)
	inside, outside := dial(true), dial(false)
	subscribeEvents(t, inside, "events", nil)
	subscribeEvents(t, outside, "events", nil)
	created := rig.send(t, writerToken, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{
		"name": "streamed.md", "content": "Readable streamed document.",
	})
	requireTaken(t, "upload the streamed document", created, http.StatusCreated)
	document := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	edited := rig.send(t, writerToken, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "Readable streamed revision."}},
		"summary": "Readable revision",
	})
	requireTaken(t, "write the streamed revision", edited, http.StatusOK)
	written := decodeBody[editArtifactResponse](t, edited)
	if written.Version == nil || len(written.Version.Authors) != 1 || written.Version.Authors[0].Project == nil ||
		*written.Version.Authors[0].Project != privateTestProject {
		t.Fatalf("real streamed write did not record the private writer: %s", edited.Body)
	}
	requireTaken(t, "rename the streamed document", rig.asPerson(t, http.MethodPatch, "/api/v2/artifacts/"+document.ID,
		map[string]string{"name": "renamed-streamed.md"}), http.StatusOK)
	last := rig.issue(t, brokerTestProject, "End of streamed attribution", nil)
	read := func(client *socketClient, authorized bool) {
		t.Helper()
		seen := map[string]bool{}
		for {
			frame, event := nextEvent(t, client, "events")
			if event.IssueKey != nil && *event.IssueKey == last {
				break
			}
			if event.IssueKey == nil || *event.IssueKey != issue || !strings.HasPrefix(event.Type, "artifact.") {
				continue
			}
			var published struct {
				model.Event
				Payload struct {
					Artifact   model.Artifact `json:"artifact"`
					ArtifactID string         `json:"artifact_id"`
					Version    model.Version  `json:"version"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(frame.Event, &published); err != nil {
				t.Fatal(err)
			}
			if published.Payload.Artifact.ID != document.ID && published.Payload.ArtifactID != document.ID {
				continue
			}
			seen[event.Type] = true
			var canonical struct {
				Actor model.Actor `json:"actor"`
				Seq   int         `json:"seq"`
			}
			var stored []byte
			if err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_object('actor', actor, 'seq', seq) from events where id = $1`,
				published.ID).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(stored, &canonical); err != nil {
				t.Fatal(err)
			}
			want := canonical.Actor
			if !authorized && want.Project != nil && *want.Project == privateTestProject {
				want = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
			}
			if published.Seq != canonical.Seq || published.Project != brokerTestProject || !reflect.DeepEqual(published.Actor, want) {
				t.Fatalf("streamed event identity or actor changed: %s", frame.Event)
			}
			versions := published.Payload.Artifact.Versions
			if event.Type == "artifact.version" {
				versions = []model.Version{published.Payload.Version}
			} else if !authorized && !reflect.DeepEqual(published.Payload.Artifact.CreatedBy,
				model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}) {
				t.Errorf("streamed snapshot disclosed the creator: %s", frame.Event)
			}
			for _, version := range versions {
				privateAuthor := slices.ContainsFunc(version.Authors, func(author model.Actor) bool {
					return author.Project != nil && *author.Project == privateTestProject
				})
				if authorized != privateAuthor {
					t.Errorf("streamed version attribution authorized=%t: %s", authorized, frame.Event)
				}
			}
		}
		for _, kind := range []string{"artifact.created", "artifact.version", "artifact.renamed"} {
			if !seen[kind] {
				t.Errorf("readable %s was dropped", kind)
			}
		}
	}
	read(inside, true)
	read(outside, false)
	for _, authorized := range []bool{true, false} {
		client := dial(authorized)
		if start := subscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
			t.Fatalf("replay omitted readable document history: %+v", start)
		}
		read(client, authorized)
	}
}
