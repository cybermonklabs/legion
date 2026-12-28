package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/agentframetest"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestNoLiveOrReplayedFrameNamesAHiddenAgent searches the whole bytes of each frame that the event feed sends a reader
// outside the agent's project, over the socket as it is written and as it is replayed. The control in each case is the
// reader who sees the agent. A limited member has no live feed.
func TestNoLiveOrReplayedFrameNamesAHiddenAgent(t *testing.T) {
	t.Parallel()
	f, project := newProjectEventFixture(t, nil)
	issue := createdIssue(t, "file the agent's issue", f.send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "An issue that the agent works on", "force": true}, accessOwner)).Key
	asked := f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way?"}, accessOwner)
	requireTaken(t, "ask on the agent's issue", asked, http.StatusCreated)
	question := decodeBody[struct {
		ID string `json:"id"`
	}](t, asked).ID
	scene := agentframetest.Scene{Issue: issue, IssueProject: project, Question: question, AgentProject: "HIDDEN", Person: accessOwner, Limited: accessRestricted,
		Agent: agentframetest.Agent{ID: "the-agent-of-the-hidden-project", Title: "Night watch of the vault"}}
	scene.Seed(t, f.database)
	framed := scene.Cases(t)
	server := httptest.NewServer(f.handler)
	testcleanup.Add(t, server.Close)
	dial := func(login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=hidden-agent-test", asUser(login)).
			servedBy(f.database).read()
	}
	readTo := func(client *socketClient, last int64, frames map[int64][]byte) {
		t.Helper()
		for {
			arrived := horizontest.WaitInProcess(t, "an event of the feed", client.arrival(), f.database)
			if arrived.ended {
				t.Fatalf("the socket ended before event %d: %v", last, arrived.err)
			}
			sent, ok := decodeSocketFrame(t, arrived.data).(LiveEventFrame)
			if !ok {
				t.Fatalf("the feed sent %s, want an event", arrived.data)
			}
			var event feedEvent
			if err := json.Unmarshal(sent.Event, &event); err != nil {
				t.Fatal(err)
			}
			frames[event.ID] = arrived.data
			if event.ID == last {
				return
			}
		}
	}

	requireNoLiveFeed(t, server, asUser(accessRestricted))
	readers := map[string]agentframetest.Reader{accessOwner: agentframetest.Inside, accessFull: agentframetest.Outside}
	live, liveFrames, replayed := map[string]*socketClient{}, map[string]map[int64][]byte{}, map[string]map[int64][]byte{}
	for login := range readers {
		live[login], liveFrames[login], replayed[login] = dial(login), map[int64][]byte{}, map[int64][]byte{}
		subscribeEvents(t, live[login], "events", nil)
	}
	since := eventHead(t, f.database)
	var ids []int64
	var last int64
	for part := range slices.Chunk(framed, liveEventsBuffer/2) {
		events := make([]model.Event, len(part), len(part)+1)
		for index := range part {
			events[index] = part[index].Event
		}
		// A reader is sent every marker, so an event that is kept from one fails its own case and holds back no other.
		marker := agentframetest.Event(t, issue, "issue.updated", model.Actor{Kind: "user", ID: accessOwner}, `{"key":"`+issue+`"}`)
		appended := f.appendEvents(t, append(events, marker)...)
		ids, last = append(ids, appended[:len(part)]...), appended[len(part)]
		for login := range readers {
			readTo(live[login], last, liveFrames[login])
		}
	}
	for login := range readers {
		client := dial(login)
		if start := subscribeEventsStart(t, client, "events", &since); !start.ReplayComplete {
			t.Fatalf("the replay to %s left out events: %+v", login, start)
		}
		readTo(client, last, replayed[login])
	}

	used := map[string]bool{}
	for way, frames := range map[string]map[string]map[int64][]byte{"live": liveFrames, "replay": replayed} {
		for login, reader := range readers {
			for index, event := range framed {
				t.Run(way+"/"+string(reader)+"/"+event.Name, func(t *testing.T) {
					frame := frames[login][ids[index]]
					if reader == agentframetest.Outside {
						frame = withoutExcused(t, scene.Agent, event.Event.Type, frame, used)
					}
					event.Check(t, reader, frame)
				})
			}
		}
	}
	for _, excuse := range excusedFrameFields {
		if !used[excuse.what] {
			t.Errorf("no frame names %s to the outside reader any more: take away its excuse (%s)", excuse.what, excuse.why)
		}
	}
}

// excusedFrameFields are the fields of a payload that still name a hidden agent to a reader outside its project, each with the reason.
// Without kinds an entry holds for every event, and with a list for each entry of that list.
var excusedFrameFields = []struct {
	what, why string
	kinds     []string
	list      string
	fields    []string
}{
	{"the receiver in the event of a delivery", "INFRA-10021 hides the receiver of a delivery: remove this once that is in",
		[]string{"comment.delivery", "message.delivery", "message.accepted", "message.withdrawn"}, "", []string{"session_id", "title", "error"}},
	{"the receivers of a post", "INFRA-10021 hides the receiver of a delivery: remove this once that is in",
		nil, "deliveries", []string{"session_id", "error", "resolve_error"}},
	{"control: a field that names nobody", "the control", nil, "", []string{"no_such_field"}},
	{"the agents that a comment mentions", "INFRA-10021 hides the receiver of a delivery: remove this once that is in",
		nil, "mentions", []string{"session_id"}},
	{"the subscriber in the event of a removed subscription", "INFRA-10021 leaves a hidden subscriber out: remove this once that is in",
		[]string{"subscription.remove_requested"}, "", []string{"session_id"}},
}

// withoutExcused takes the excused fields that name agent out of a frame, notes in used which excuses they needed, and leaves every
// other field of the event to be judged.
func withoutExcused(t *testing.T, agent agentframetest.Agent, kind string, frame []byte, used map[string]bool) []byte {
	t.Helper()
	if frame == nil {
		return nil
	}
	var sent map[string]json.RawMessage
	var event map[string]json.RawMessage
	var payload map[string]any
	if err := json.Unmarshal(frame, &sent); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(sent["event"], &event); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(event["payload"], &payload); err != nil {
		t.Fatal(err)
	}
	for _, excuse := range excusedFrameFields {
		if excuse.kinds != nil && !slices.Contains(excuse.kinds, kind) {
			continue
		}
		holders := []any{payload}
		if excuse.list != "" {
			holders, _ = payload[excuse.list].([]any)
		}
		for _, holder := range holders {
			fields := holder.(map[string]any)
			for _, field := range excuse.fields {
				if text, _ := fields[field].(string); len(agent.NamedIn([]byte(text))) != 0 {
					used[excuse.what] = true
					delete(fields, field)
				}
			}
		}
	}
	var err error
	if event["payload"], err = json.Marshal(payload); err != nil {
		t.Fatal(err)
	}
	if sent["event"], err = json.Marshal(event); err != nil {
		t.Fatal(err)
	}
	rest, err := json.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	return rest
}
