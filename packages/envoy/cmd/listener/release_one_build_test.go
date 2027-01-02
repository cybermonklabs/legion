//go:build releaseonebuild

package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachDirectPostFramePassesTheGuardsEdgeListener(t *testing.T) {
	t.Parallel()
	build := openReleaseOneListenerBuild(t)
	data, err := os.ReadFile("testdata/release_one_direct_post_frames.json")
	if err != nil {
		t.Fatalf("read the frames fixture: %v", err)
	}
	var entries []releaseOneFrame
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("decode the frames fixture: %v", err)
	}

	sends := map[string][]releaseOneEdgeSend{}
	kinds := map[string]bool{}
	for _, entry := range entries {
		if !slices.Contains(releaseOneFrameKinds, entry.Kind) || kinds[entry.Kind] {
			t.Fatalf("the frames fixture holds an unexpected or repeated kind %q", entry.Kind)
		}
		kinds[entry.Kind] = true
		session, found := strings.CutPrefix(releaseOneDeliveryTarget(t, entry.Frame), "session:")
		if !found || session == "" || releaseOneDirectSession(t, entry.Frame) != session {
			t.Fatalf("the %s frame does not name one session in its delivery and direct_session_id", entry.Kind)
		}
		sends[session] = append(sends[session], releaseOneEdgeSend{
			kind: entry.Kind, item: releaseOneSent(t, session, entry.Kind, entry.Frame), passes: true,
		})
		for _, change := range []string{"extra payload key", "artifact owner", "second mention", "another delivery target"} {
			changed := releaseOneGuardChangedFrame(t, entry.Frame, change)
			kind := entry.Kind + " with " + change
			sends[session] = append(sends[session], releaseOneEdgeSend{
				kind: kind, item: releaseOneSent(t, session, kind, changed),
			})
		}
	}
	for _, kind := range releaseOneFrameKinds {
		if !kinds[kind] {
			t.Fatalf("the frames fixture holds no %s frame", kind)
		}
	}

	client := setupTestNATS(t)
	uri := client.Conn.ConnectedUrl()
	listenertest.Provision(t, uri, nil)
	broker := ciphertokentest.NewStubBroker(t)
	repositories := newRepositoryStandIn(t, []string{edgeProject}, edgeRepositoryFixture())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ciphertoken.IntrospectPath {
			broker.Server.Config.Handler.ServeHTTP(w, r)
			return
		}
		repositories.server.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	listener := startEdgeListenerProcess(t, build.binary, uri, "release-one-edge", edgeProject, server.URL, edgeAccountToken)
	listener.waitHealth(t, "healthy", nil)
	caller := ciphertokentest.NewCaller(t)
	origin := "http://127.0.0.1:" + strconv.Itoa(listener.port)

	for _, session := range slices.Sorted(maps.Keys(sends)) {
		token := "release-one-token-of-" + session
		answer := sessionAnswer(session, "outside@example.test", caller.JKT())
		answer.ProjectScope = ciphertoken.ProjectScopeNamed
		answer.Projects = []string{edgeProject}
		answer.ExpiresAt = time.Now().Add(time.Hour).Unix()
		broker.Says(token, answer)
		standIn := startSessionStandIn(t, uri, session, answerDone)
		url := origin + "/v1/interests/subscribe"
		signed := caller.Signed(t, http.MethodPost, url, token)
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, url, strings.NewReader(consumerRegistration(session, "release-one-epoch")))
		if err != nil {
			t.Fatal(err)
		}
		request.Header = signed.Header
		request.Header.Set("Content-Type", "application/json")
		status, body := do(t, request)
		if status != http.StatusOK || !strings.Contains(body, `"mode":"consumer"`) {
			t.Fatalf("register %s on the pinned edge listener: status %d %s\n%s", session, status, body, listener.Output.String())
		}
		for _, send := range sends[session] {
			if _, err := client.JS().Publish(send.item.Topic, marshalListenerEnvelope(t, send.item)); err != nil {
				t.Fatalf("store the %s frame on %s: %v", send.kind, send.item.Topic, err)
			}
		}
		marker := listenerTestEnvelope(contracts.LegacyAgentSubject(session), "release-one-marker-"+session)
		if _, err := client.JS().Publish(marker.Topic, marshalListenerEnvelope(t, marker)); err != nil {
			t.Fatalf("store the marker for %s: %v", session, err)
		}
		received := map[string]string{}
		for {
			frame := testwait.Receive(t, "the pinned edge listener's marker for "+session, standIn.frames)
			if frame.item.EventID == marker.EventID {
				break
			}
			received[frame.item.EventID] = frame.item.Payload
		}
		for _, send := range sends[session] {
			payload, passed := received[send.item.EventID]
			if passed != send.passes {
				t.Errorf("the pinned edge listener delivered %s to %s = %t, want %t: %s", send.kind, session, passed, send.passes, send.item.Payload)
			}
			if passed && payload != send.item.Payload {
				t.Errorf("the pinned edge listener gave %s %s as %s, want %s", session, send.kind, payload, send.item.Payload)
			}
		}
	}
}

func releaseOneGuardChangedFrame(t *testing.T, original json.RawMessage, change string) json.RawMessage {
	t.Helper()
	var frame struct {
		Event    map[string]json.RawMessage `json:"event"`
		Delivery map[string]json.RawMessage `json:"delivery"`
	}
	if err := json.Unmarshal(original, &frame); err != nil {
		t.Fatalf("decode the frame for %s: %v", change, err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(frame.Event["payload"], &payload); err != nil {
		t.Fatalf("decode the payload for %s: %v", change, err)
	}
	switch change {
	case "extra payload key":
		payload["thread_logins"] = json.RawMessage(`["outside"]`)
	case "artifact owner":
		payload["artifact_id"] = json.RawMessage(`"outside-artifact"`)
	case "second mention":
		var mentions []json.RawMessage
		if err := json.Unmarshal(payload["mentions"], &mentions); err != nil || len(mentions) != 1 {
			t.Fatalf("decode the frame's one mention: %s: %v", payload["mentions"], err)
		}
		mentions = append(mentions, json.RawMessage(`{"target":"session:release-one-other","delivery":"steer","session_id":"release-one-other"}`))
		var err error
		payload["mentions"], err = json.Marshal(mentions)
		if err != nil {
			t.Fatal(err)
		}
	case "another delivery target":
		frame.Delivery["target"] = json.RawMessage(`"session:release-one-other"`)
	default:
		t.Fatalf("unknown frame change %q", change)
	}
	var err error
	frame.Event["payload"], err = json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	return changed
}
