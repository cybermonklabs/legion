package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

// releaseOneFrameKinds is the six frames that deliver a direct post, by the name the frames fixture
// gives each.
var releaseOneFrameKinds = []string{
	"direct post",
	"reply in a direct conversation",
	"broadcast copy",
	"Ask Rewrite side question",
	"Define side question",
	"carried direct post",
}

// releaseOneFrame is one entry of testdata/release_one_direct_post_frames.json, which the capture
// of TestReleaseOneWritesNoMessage writes: the kind of frame, whether the edge withholds it, and
// the targeted frame {event, delivery} as Dispatch sent it.
type releaseOneFrame struct {
	Kind     string          `json:"kind"`
	Withheld bool            `json:"withheld"`
	Frame    json.RawMessage `json:"frame"`
}

// releaseOneEdgeSend is a frame of the fixture as the listener's send route stores it on a
// session's own agent subject, and whether the edge passes it.
type releaseOneEdgeSend struct {
	kind   string
	item   contracts.Envelope
	passes bool
}

// TestTheEdgeRulePassesEachReleaseOneDirectPostFrame holds the edge listener's rule
// (edge_frames.go) to the frames release 1 sends for a direct post: an edge listener passes each
// of the six to its session on the session's own agent subject, and withholds the fixture's
// seventh, a carried role post's frame, whose delivery names the role and not the session, as it
// withholds a role's message on no issue. Each frame is stored as the listener's send route stores
// Dispatch's send, and the session's relay is read up to a marker stored after them. The rule that
// passes a direct post's comment.created frame is the guard's; an edge listener whose rule takes a
// direct message alone withholds all six. Under ENVOY_EDGE_PROJECTS set empty, the control of every
// edge row, the listener passes the seventh too, and the test fails naming it.
func TestTheEdgeRulePassesEachReleaseOneDirectPostFrame(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/release_one_direct_post_frames.json")
	if err != nil {
		t.Fatalf("read the frames fixture: %v", err)
	}
	var entries []releaseOneFrame
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("decode the frames fixture: %v", err)
	}
	kinds := map[string]releaseOneFrame{}
	var withheld []releaseOneFrame
	for _, entry := range entries {
		switch {
		case entry.Withheld:
			withheld = append(withheld, entry)
		case !slices.Contains(releaseOneFrameKinds, entry.Kind):
			t.Errorf("the frames fixture holds a frame of kind %q, which is none of the six %q", entry.Kind, releaseOneFrameKinds)
		case kinds[entry.Kind].Frame != nil:
			t.Errorf("the frames fixture holds more than one frame of kind %q", entry.Kind)
		default:
			kinds[entry.Kind] = entry
		}
	}
	for _, kind := range releaseOneFrameKinds {
		if kinds[kind].Frame == nil {
			t.Errorf("the frames fixture holds no frame of kind %q; the capture of TestReleaseOneWritesNoMessage writes one of each of the six kinds", kind)
		}
	}
	if len(withheld) != 1 {
		t.Errorf("the frames fixture holds %d withheld frames, want one: the carried role post's", len(withheld))
	}
	if t.Failed() {
		t.FailNow()
	}

	sends := map[string][]releaseOneEdgeSend{}
	for _, kind := range releaseOneFrameKinds {
		frame := kinds[kind].Frame
		session, found := strings.CutPrefix(releaseOneDeliveryTarget(t, frame), "session:")
		if !found {
			t.Fatalf("the %s frame's delivery names %q, not a session", kind, releaseOneDeliveryTarget(t, frame))
		}
		sends[session] = append(sends[session], releaseOneEdgeSend{kind: kind, item: releaseOneSent(t, session, kind, frame), passes: true})
	}
	role, found := strings.CutPrefix(releaseOneDeliveryTarget(t, withheld[0].Frame), "role:")
	if !found {
		t.Fatalf("the withheld frame's delivery names %q, not a role", releaseOneDeliveryTarget(t, withheld[0].Frame))
	}
	// The role's holder: the owner release 1 wrote on the post, or, for an attempt the listener
	// kept, the session the direct post went to. The frame is stored as a send to that session,
	// with no role mark, so the edge judges its content alone: a role mark would have the relay
	// judge the session's claim of the role first, at any listener, and the control would not bite.
	holder := releaseOneDirectSession(t, withheld[0].Frame)
	if holder == "" {
		holder = releaseOneDirectSession(t, kinds["direct post"].Frame)
	}
	sends[holder] = append(sends[holder], releaseOneEdgeSend{kind: withheld[0].Kind, item: releaseOneSent(t, holder, withheld[0].Kind, withheld[0].Frame)})

	rig := newEdgeRig(t)
	for _, session := range slices.Sorted(maps.Keys(sends)) {
		token := rig.personToken(session, "PRIV")
		standIn := startSessionStandIn(t, rig.url, session, answerDone)
		requireStatus(t, rig.subscribe(t, token, session), http.StatusOK, "the registration of "+session)
		for _, send := range sends[session] {
			if _, err := rig.harness.client.JS().Publish(send.item.Topic, marshalListenerEnvelope(t, send.item)); err != nil {
				t.Fatalf("store the %s frame on %s: %v", send.kind, send.item.Topic, err)
			}
		}
		marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
		received := map[string]bool{}
		for {
			frame := testwait.Receive(t, fmt.Sprintf("the marker frame of %s, after its direct posts' frames", session), standIn.frames)
			if frame.item.EventID == marker.EventID {
				break
			}
			received[frame.item.EventID] = true
		}
		for _, send := range sends[session] {
			switch {
			case send.passes && !received[send.item.EventID]:
				t.Errorf("the edge withheld the %s frame from %s on its own agent subject: %s", send.kind, session, send.item.Payload)
			case !send.passes && received[send.item.EventID]:
				t.Errorf("the edge passed the %s frame to %s, whose delivery names role %s and not the session: %s", send.kind, session, role, send.item.Payload)
			}
		}
	}
}

// releaseOneSent is frame as the listener's send route stores Dispatch's send of it to session
// (contracts.AgentSendEnvelope), on the session's own agent subject, its payload compact as
// Dispatch marshals it.
func releaseOneSent(t *testing.T, session, kind string, frame json.RawMessage) contracts.Envelope {
	t.Helper()
	var compact bytes.Buffer
	if err := json.Compact(&compact, frame); err != nil {
		t.Fatalf("compact the %s frame: %v", kind, err)
	}
	payload := compact.String()
	return contracts.AgentSendEnvelope(session, "release-one-"+id.New(), contracts.Message{Source: "dispatch", Text: kind, Payload: &payload})
}

// releaseOneDeliveryTarget is the target frame's delivery line names.
func releaseOneDeliveryTarget(t *testing.T, frame json.RawMessage) string {
	t.Helper()
	var read struct {
		Delivery struct {
			Target string `json:"target"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal(frame, &read); err != nil {
		t.Fatalf("decode a frame of the fixture: %v", err)
	}
	return read.Delivery.Target
}

// releaseOneDirectSession is the direct_session_id frame's payload names, "" for none.
func releaseOneDirectSession(t *testing.T, frame json.RawMessage) string {
	t.Helper()
	var read struct {
		Event struct {
			Payload struct {
				DirectSessionID *string `json:"direct_session_id"`
			} `json:"payload"`
		} `json:"event"`
	}
	if err := json.Unmarshal(frame, &read); err != nil {
		t.Fatalf("decode a frame of the fixture: %v", err)
	}
	if read.Event.Payload.DirectSessionID == nil {
		return ""
	}
	return *read.Event.Payload.DirectSessionID
}
