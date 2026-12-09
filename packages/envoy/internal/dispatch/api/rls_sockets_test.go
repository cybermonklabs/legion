package api

// rls_sockets_test.go holds the rows of the state table of the sockets of plan.md (INFRA-6168,
// "The state table of the sockets") that run with no private project and no limited member: the
// live socket's events, agent and delivery views and the document socket each send what main
// sends (spec R5). The rows with a private project or a limited member are INFRA-6668's. Each row
// builds a world of its own (newSocketWorld) on the fixture of rls_world_test.go.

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

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rlsMover is a full member whose listing on rlsHush the socket rows write and take away. A
// person an access list's own write names must be an email (access.PersonPrincipal), and the
// world's other people are not, so a row that adds or removes a person through the access
// package's writes, which append project.access_changed and announce store.AccessChangedChannel
// as an owner's write does, names this one.
const rlsMover = "mo@rls.example"

// socketHeartbeat is the sockets' heartbeat in these rows (Deps.StreamHeartbeat): each socket
// resolves its caller again on it, which is the backstop for an access change no event or
// notification told it of. The pong deadline runs on a clock nobody moves (liveSocketClock), so a
// heartbeat this short ends no socket a loaded machine is slow to answer.
const socketHeartbeat = 300 * time.Millisecond

// socketQuiet is how long a row waits for a frame or an end that must not come. It is a lower
// bound on quiet: a loaded machine only shortens what it sees, so it never fails a correct server.
const socketQuiet = 5 * socketHeartbeat

// The agent frames a row writes and reads: a session's replay, and a frame it publishes.
const (
	socketReplay = `{"v":1,"kind":"replay","from":"the session's history"}`
	socketFrame  = `{"v":1,"kind":"turn","from":"the session's next batch"}`
)

// agentResponding is the responder verdict the agent view of a streaming session opens with.
const agentResponding = `{"v":1,"responding":true}`

// socketWorldOptions is what a row's world is built with.
type socketWorldOptions struct {
	// public is the deployment with no private project and no limited member: rlsOwner and
	// rlsMember, both full members, and rlsOpen and rlsList, both public. Otherwise the world is
	// rls_world_test.go's: its people and group, rlsOpen, rlsHush, rlsVeil and rlsList, with
	// their lists, rlsHush and rlsVeil private, and rlsMover beside them on no list.
	public bool
	// requestTracer sees every statement of the request store (rlsServerConfig.requestTracer).
	requestTracer pgx.QueryTracer
	// broker builds the server with a stub secrets broker (rlsServerConfig.broker), which the world
	// holds with a caller whose key each broker token a row says is bound to (socketWorld.broker,
	// socketWorld.caller), so a row opens a socket with a broker-issued token.
	broker bool
	// heartbeat replaces socketHeartbeat as the sockets' heartbeat (rlsServerConfig.streamHeartbeat):
	// a row in which an access notification, and no heartbeat, must close a socket sets one longer
	// than the row; zero keeps socketHeartbeat.
	heartbeat time.Duration
	// agentStream replaces the in-memory relay for a row that holds or records a session's answer.
	agentStream agentstream.Source
}

// socketWorld is one row's server, on a listener of its own, and the issue and document of each
// of its projects.
type socketWorld struct {
	*rlsServer
	// url is the listener's websocket origin, ws://host.
	url string
	// held gates every write the server makes on a connection its listener accepted (heldWrites),
	// for the row that holds a page's reads.
	held *heldWrites
	// stream is the agent conversation relay the server watches sessions through.
	stream *agentstream.Memory
	// issue is each project's first issue, and spec its primary document.
	issue, spec map[string]string
	// broker is the stub secrets broker the server asks about a broker token, and caller the agent
	// whose key each token a row says to it is bound to: both nil on a world built without
	// socketWorldOptions.broker.
	broker *ciphertokentest.StubBroker
	caller *brokerCaller
}

// newSocketWorld builds a row's world: the people, the server, each project with one issue and its
// spec written while every project is public, then the lists and the private projects.
func newSocketWorld(t *testing.T, options socketWorldOptions) *socketWorld {
	t.Helper()
	database := storetest.Open(t)
	projects := []string{rlsOpen, rlsList}
	if options.public {
		seedPeople(t, database, rlsOwner, rlsMember)
	} else {
		seedRLSPeople(t, database)
		seedPeople(t, database, rlsMover)
		projects = []string{rlsOpen, rlsHush, rlsVeil, rlsList}
	}
	stream := agentstream.NewMemory()
	var broker *ciphertokentest.StubBroker
	if options.broker {
		broker = ciphertokentest.NewStubBroker(t)
	}
	source := options.agentStream
	if source == nil {
		source = stream
	}
	server := newRLSServer(t, database, rlsServerConfig{
		streamHeartbeat: cmp.Or(options.heartbeat, socketHeartbeat), liveSocketClock: clocktest.Held(), agentStream: source,
		requestTracer: options.requestTracer, broker: broker,
	})
	url, held := serveSockets(t, server)
	world := &socketWorld{rlsServer: server, url: url, held: held, stream: stream, issue: map[string]string{}, spec: map[string]string{}, broker: broker}
	if options.broker {
		world.caller = newBrokerCaller(t)
	}
	for _, project := range projects {
		world.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
		issue := createdIssue(t, "file "+project+"'s issue", world.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "The " + rlsWord[project] + " issue", "spec": "# Spec\n\nThe " + rlsWord[project] + " spec.\n", "force": true,
		}))
		world.issue[project], world.spec[project] = issue.Key, issue.PrimaryArtifactID
	}
	if !options.public {
		listOnProject(t, database, rlsHush, access.PrincipalGroup, rlsGroup)
		listOnProject(t, database, rlsVeil, access.PrincipalPerson, rlsListed)
		listOnProject(t, database, rlsList, access.PrincipalPerson, rlsListed)
		makeRLSPrivate(t, database, world.deps.Events, rlsHush)
		makeRLSPrivate(t, database, world.deps.Events, rlsVeil)
	}
	awaitSettledDocuments(t, database)
	world.awaitWork(t)
	return world
}

// serveSockets serves server on a listener of its own whose every accepted connection writes
// through a gate the row can hold (heldWrites), and answers its websocket origin and the gate.
func serveSockets(t *testing.T, server *rlsServer) (string, *heldWrites) {
	t.Helper()
	held := &heldWrites{}
	listener := httptest.NewUnstartedServer(server.handler)
	listener.Listener = held.listen(listener.Listener)
	listener.Start()
	t.Cleanup(listener.Close)
	return "ws://" + strings.TrimPrefix(listener.URL, "http://"), held
}

// dial opens login's live socket and reads it.
func (w *socketWorld) dial(t *testing.T, login string) *socketClient {
	t.Helper()
	return openLiveSocketAt(t, gws.DefaultDialer, w.url+liveSocketPattern, asUser(login)).servedBy(w.database).read()
}

// sessionActsIn records that session acted in project, as an act its own credential proved
// records it (session_projects), and announces it on events.SessionAccessChannel in the same
// transaction, as every write the session content rule reads announces itself.
func (w *socketWorld) sessionActsIn(t *testing.T, session, project string) {
	t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the act: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project); err != nil {
		t.Fatalf("record %s's act in %s: %v", session, project, err)
	}
	if _, err := tx.Exec(ctx, `select `+events.AnnounceSessionAccess); err != nil {
		t.Fatalf("announce %s's act: %v", session, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the act: %v", err)
	}
}

// viewerStatements counts the statements recorder saw that set a viewer's settings (plan D2,
// store.ViewerSettingsStatement): the first statement of every read and write the request
// pool runs under a viewer.
func viewerStatements(recorder *storetest.StatementRecorder) int {
	count := 0
	for _, statement := range recorder.Statements() {
		if store.ViewerSettingsStatement(statement) {
			count++
		}
	}
	return count
}

// roomURL is the document websocket of document's room on w's listener.
func (w *socketWorld) roomURL(document string) string {
	return w.url + "/ws/doc/" + document + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
}

// openRoom connects login's browser to document's room (openRoomWith).
func (w *socketWorld) openRoom(t *testing.T, login, document string) *docstest.Peer {
	t.Helper()
	return w.openRoomWith(t, login, asUser(login), document)
}

// openRoomWith connects who, the caller whose credential header carries, to document's room and
// waits for the room's answer to the peer's sync step 1: the socket is admitted.
func (w *socketWorld) openRoomWith(t *testing.T, who string, header http.Header, document string) *docstest.Peer {
	t.Helper()
	peer := docstest.Dial(t, w.roomURL(document), header, document, crdt.New())
	testwait.Receive(t, who+"'s answer from the room of "+document, peer.Answers)
	return peer
}

// requireOpenRoom fails t when peer's socket has ended.
func requireOpenRoom(t *testing.T, what string, peer *docstest.Peer) {
	t.Helper()
	select {
	case <-peer.Ended:
		t.Fatalf("%s: the room closed the socket (close frame %d), want it open", what, peer.CloseFrame())
	default:
	}
}

// hubViewCount is how many views the delivery hub holds, each shared by every sub that names it.
func hubViewCount(hub *deliveryHub) int {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if hub.generation == nil {
		return 0
	}
	return len(hub.generation.views)
}

// deliveryAnswer reads client's frames until sub's first answer, a snapshot or a refusal, passing
// over the freshness frames that follow another sub's snapshot.
func deliveryAnswer(t *testing.T, client *socketClient, sub string) any {
	t.Helper()
	for {
		switch frame := client.next(t, "the answer to "+sub).(type) {
		case DeliveryLiveFreshness:
		case DeliveryLiveSnapshot:
			if frame.Sub == sub {
				return frame
			}
		case LiveError:
			if frame.Sub == sub {
				return frame
			}
		default:
			t.Fatalf("frame = %+v while waiting for the answer to %s", frame, sub)
		}
	}
}

// snapshotOf is sub's snapshot, failing t on a refusal.
func snapshotOf(t *testing.T, client *socketClient, sub string) DeliveryLiveSnapshot {
	t.Helper()
	snapshot, ok := deliveryAnswer(t, client, sub).(DeliveryLiveSnapshot)
	if !ok {
		t.Fatalf("%s was refused, want its snapshot", sub)
	}
	return snapshot
}

// seedTimeline writes the delivery settings and two merged pull requests: acme/widgets#1 of
// rlsOpen's issue and acme/widgets#2 of rlsHush's, and answers the timeline view of the last two
// days that holds both.
func (w *socketWorld) seedTimeline(t *testing.T) DeliveryLiveView {
	t.Helper()
	seedHubSettings(t, w.database)
	now := time.Now().UTC()
	w.upsertIssuePR(t, 1, rlsOpen, now.Add(-3*time.Hour))
	if _, private := w.issue[rlsHush]; private {
		w.upsertIssuePR(t, 2, rlsHush, now.Add(-2*time.Hour))
	}
	return timelineRange(now.Add(-48*time.Hour), now.Add(time.Hour), "")
}

// upsertIssuePR writes acme/widgets#n, merged at merged, as the pull request of project's issue.
func (w *socketWorld) upsertIssuePR(t *testing.T, n int, project string, merged time.Time) {
	t.Helper()
	pr := hubPR(n, merged)
	key := w.issue[project]
	pr.IssueKey = &key
	upsertPR(t, w.database, pr)
}

// TestSocketsSendWhatMainSendsWithNoPrivateProject (spec R5): with no private project and no
// limited member every socket behaves as on main: the live socket's event feed (L7), the document
// socket (D7), the agent view (A3) and the delivery view (V3).
func TestSocketsSendWhatMainSendsWithNoPrivateProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"L7_all_public_frames_as_on_main_with_no_per_batch_read", socketRowL7},
		{"D7_all_public_stays_open_with_no_room_read", socketRowD7},
		{"A3_all_public_agent_view_as_on_main", socketRowA3},
		{"V3_all_public_one_shared_view", socketRowV3},
	} {
		t.Run(row.name, row.run)
	}
}

// L7: with no private project and no limited member, bob's feed on the server production builds
// sends, frame for frame, what the baseline server (main's behaviour, storetest.RequestAsOwner)
// sends, and relays every event with no read of the request store under his viewer: the events
// are written straight to the log, so the request store runs nothing else meanwhile, and the
// heartbeat's viewer read runs on the system store.
func socketRowL7(t *testing.T) {
	recorder := &storetest.StatementRecorder{}
	w := newSocketWorld(t, socketWorldOptions{public: true, requestTracer: recorder})
	baseline := newRLSServer(t, w.database, rlsServerConfig{asOwner: true, streamHeartbeat: socketHeartbeat, liveSocketClock: clocktest.Held()})
	baselineURL, _ := serveSockets(t, baseline)
	clients := []*socketClient{
		w.dial(t, rlsMember),
		openLiveSocketAt(t, gws.DefaultDialer, baselineURL+liveSocketPattern, asUser(rlsMember)).servedBy(w.database).read(),
	}
	for _, client := range clients {
		subscribeEvents(t, client, "e", nil)
	}
	before := viewerStatements(recorder)
	seedEvents(t, w.database, w.issue[rlsOpen], 3, 0)
	head := seedEvents(t, w.database, w.issue[rlsList], 3, 0)
	var frames [][]string
	for _, client := range clients {
		var sent []string
		for last := ""; last != strconv.FormatInt(head, 10); {
			frame, ok := eventFeedFrame(t, client, "the seeded events").(LiveEventFrame)
			if !ok {
				t.Fatalf("frame = %+v, want the seeded events", frame)
			}
			encoded, err := json.Marshal(frame)
			if err != nil {
				t.Fatalf("encode the frame: %v", err)
			}
			sent, last = append(sent, string(encoded)), frame.ID
		}
		frames = append(frames, sent)
	}
	if !slices.Equal(frames[0], frames[1]) {
		t.Errorf("bob's feed differs from main's:\n%v\nwant\n%v", frames[0], frames[1])
	}
	if len(frames[0]) != 6 {
		t.Errorf("bob was sent %d frames of the 6 events written, want every one", len(frames[0]))
	}
	if read := viewerStatements(recorder) - before; read != 0 {
		t.Errorf("relaying 6 events to bob read the request store under a viewer %d times, want none: every viewer sees every project", read)
	}
}

// requireAgentView subscribes sub to session's conversation and fails t unless the view opens as
// one of a session the caller reads: the responder verdict, then the session's replay.
func requireAgentView(t *testing.T, client *socketClient, sub, session string) {
	t.Helper()
	client.subscribeAgent(t, sub, session)
	if data := client.agentFrame(t, sub, agentEventResponder); data != agentResponding {
		t.Fatalf("the view of %s opens with %s, want %s", session, data, agentResponding)
	}
	if data := client.agentFrame(t, sub, agentEventReplay); data != socketReplay {
		t.Fatalf("the view of %s replays %s, want %s", session, data, socketReplay)
	}
}

// D7: with no private project and no limited member, bob is admitted to the room of rlsOpen's
// spec; access changes are announced and heartbeats pass. His socket stays open, and the request
// store reads nothing under a viewer meanwhile: no room is read again.
func socketRowD7(t *testing.T) {
	recorder := &storetest.StatementRecorder{}
	w := newSocketWorld(t, socketWorldOptions{public: true, requestTracer: recorder})
	peer := w.openRoom(t, rlsMember, w.spec[rlsOpen])
	before := viewerStatements(recorder)
	notifyChannel(t, w.database, store.AccessChangedChannel, "")
	time.Sleep(socketQuiet / 2)
	notifyChannel(t, w.database, store.AccessChangedChannel, "")
	time.Sleep(socketQuiet / 2)
	requireOpenRoom(t, "bob in OPEN's document", peer)
	if read := viewerStatements(recorder) - before; read != 0 {
		t.Errorf("the notifications and heartbeats read the request store under a viewer %d times, want no room read: every viewer sees every project", read)
	}
}

// A3: with no private project, bob watches a session that acted in rlsOpen: the responder, the
// replay and the next frame it publishes, as on main; and from his subscribe to that frame the
// request store reads nothing under his viewer, as main reads nothing there: no check of the
// session before its replay or before a batch of its frames.
func socketRowA3(t *testing.T) {
	recorder := &storetest.StatementRecorder{}
	w := newSocketWorld(t, socketWorldOptions{public: true, requestTracer: recorder})
	session := uuid.NewString()
	w.sessionActsIn(t, session, rlsOpen)
	w.stream.SetReplay(session, agentstream.Frame(socketReplay))
	client := w.dial(t, rlsMember)
	before := viewerStatements(recorder)
	requireAgentView(t, client, "a", session)
	w.stream.Publish(session, agentstream.Frame(socketFrame))
	if data := client.agentFrame(t, "a", agentEventFrame); data != socketFrame {
		t.Fatalf("bob's view sends %s, want the session's frame %s", data, socketFrame)
	}
	if read := viewerStatements(recorder) - before; read != 0 {
		t.Errorf("bob's view of the session read the request store under his viewer %d times before its replay and its frame, want none: main checks no session, and every viewer sees every project", read)
	}
}

// V3: with no private project and no limited member, alice and bob subscribe the same timeline:
// the hub holds one view for both, and each is sent the GET route's body.
func socketRowV3(t *testing.T) {
	w := newSocketWorld(t, socketWorldOptions{public: true})
	view := w.seedTimeline(t)
	var bodies []json.RawMessage
	for _, login := range []string{rlsOwner, rlsMember} {
		client := w.dial(t, login)
		client.send(t, deliverySubscribe("t", view))
		bodies = append(bodies, snapshotOf(t, client, "t").Body)
	}
	if views := hubViewCount(w.served.deliveryHub); views != 1 {
		t.Errorf("the hub holds %d views of one timeline two subscribers name, want one shared view", views)
	}
	requireSameBody(t, "bob's snapshot beside alice's of one shared view", bodies[1], bodies[0])
	requireSameBody(t, "the shared snapshot", bodies[1], getBody(t, w.handler, windowTarget(t, deliveryLiveTimeline, bodies[1], "")))
}
