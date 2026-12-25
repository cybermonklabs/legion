package contracts

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/releaseonepin"
)

// releaseOneFrameKinds is the six frames that deliver a direct post, by the name the frames fixture
// gives each; the fixture's seventh entry, a carried role post's frame, is withheld and none of
// them.
var releaseOneFrameKinds = []string{
	"direct post",
	"reply in a direct conversation",
	"broadcast copy",
	"Ask Rewrite side question",
	"Define side question",
	"carried direct post",
}

// releaseOneFrame is one entry of the frames fixture: the kind of frame, whether the edge withholds
// it, and the targeted frame {event, delivery} as Dispatch sent it.
type releaseOneFrame struct {
	Kind     string          `json:"kind"`
	Withheld bool            `json:"withheld"`
	Frame    json.RawMessage `json:"frame"`
}

// TestEachReleaseOneFrameIsValidUnderTheBaseSchema holds each frame release 1 sends for a direct
// post (packages/envoy/cmd/listener/testdata/release_one_direct_post_frames.json, which the capture
// of TestReleaseOneWritesNoMessage writes) to the base build's reader: the base's
// DispatchPayloadIsEvent reading the frozen base schema, which a plugin of the base release reads a
// frame by, so such a plugin shows a direct post as a card and refuses none. Each is a targeted
// comment.created frame marked by its payload's direct_session_id. A frame with a member or a value
// the base's schema refuses, a frame of a message.created event, and a fixture that lacks one of
// the six kinds fail here.
func TestEachReleaseOneFrameIsValidUnderTheBaseSchema(t *testing.T) {
	t.Parallel()
	schema, err := os.ReadFile("../../../contracts/fixtures/base-dispatch-frame-schema.json")
	if err != nil {
		t.Fatalf("read the frozen base schema: %v", err)
	}
	if string(bytes.TrimSuffix(schema, []byte("\n"))) != releaseonepin.FrameSchema {
		t.Fatal("the base's reader (releaseonepin) does not read the frozen base schema")
	}
	data, err := os.ReadFile("../../cmd/listener/testdata/release_one_direct_post_frames.json")
	if err != nil {
		t.Fatalf("read the frames fixture: %v", err)
	}
	var entries []releaseOneFrame
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("decode the frames fixture: %v", err)
	}
	frames := map[string]json.RawMessage{}
	for _, entry := range entries {
		switch {
		case entry.Withheld:
		case !slices.Contains(releaseOneFrameKinds, entry.Kind):
			t.Errorf("the frames fixture holds a frame of kind %q, which is none of the six %q", entry.Kind, releaseOneFrameKinds)
		case frames[entry.Kind] != nil:
			t.Errorf("the frames fixture holds more than one frame of kind %q", entry.Kind)
		default:
			frames[entry.Kind] = entry.Frame
		}
	}
	for _, kind := range releaseOneFrameKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			frame := frames[kind]
			if frame == nil {
				t.Fatalf("the frames fixture holds no frame of kind %q; the capture of TestReleaseOneWritesNoMessage writes one of each of the six kinds", kind)
			}
			if !releaseonepin.DispatchPayloadIsEvent(frame) {
				t.Errorf("the base's DispatchPayloadIsEvent refuses the %s frame %s under the frozen base schema", kind, frame)
			}
			var read struct {
				Event struct {
					Type    string `json:"type"`
					Payload struct {
						DirectSessionID json.RawMessage `json:"direct_session_id"`
					} `json:"payload"`
				} `json:"event"`
			}
			if err := json.Unmarshal(frame, &read); err != nil {
				t.Fatalf("decode the %s frame: %v", kind, err)
			}
			var session string
			if read.Event.Type != "comment.created" || json.Unmarshal(read.Event.Payload.DirectSessionID, &session) != nil || session == "" {
				t.Errorf("the %s frame is of event type %q with direct_session_id %s; a direct post's frame is a comment.created marked by its session's id",
					kind, read.Event.Type, read.Event.Payload.DirectSessionID)
			}
		})
	}
}
