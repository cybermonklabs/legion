//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func QuotingFrames(kind, id, phrase string) []going.Event {
	return []going.Event{
		going.Text("The note says " + phrase + "."),
		going.Item(going.Hit{Kind: kind, ID: id, Title: "Posts an answer reads", Href: "/items/" + id}),
		going.End(4, 1),
	}
}

func QuotingStream(kind, id, phrase string) string {
	return fmt.Sprintf("id: 1\nevent: text\ndata: {\"text\":\"The note says %s.\"}\n\n", phrase) +
		fmt.Sprintf("id: 2\nevent: item\ndata: {\"id\":%q,\"href\":\"/items/%s\",\"kind\":%q,\"title\":\"Posts an answer reads\"}\n\n", id, id, kind) +
		"id: 3\nevent: end\ndata: {\"items\":1,\"words\":4}\n\n"
}

func GraphFrameOf(t *testing.T, sequence int, name string, data []byte) model.GraphFrame {
	t.Helper()
	frame := model.GraphFrame{Sequence: sequence, Name: name}
	if err := json.Unmarshal(data, &frame.Data); err != nil {
		t.Fatalf("decode the data %s of frame %d %s: %v", data, sequence, name, err)
	}
	return frame
}

func StreamedFrames(t *testing.T, stream string) []model.GraphFrame {
	t.Helper()
	var frames []model.GraphFrame
	for written := range strings.SplitSeq(stream, "\n\n") {
		if written == "" {
			continue
		}
		var sequence int
		var name, data string
		for line := range strings.SplitSeq(written, "\n") {
			field, value, _ := strings.Cut(line, ": ")
			switch field {
			case "id":
				parsed, err := strconv.Atoi(value)
				if err != nil {
					t.Fatalf("the stream wrote the id %q, which is no sequence: %q", value, stream)
				}
				sequence = parsed
			case "event":
				name = value
			case "data":
				data = value
			default:
				t.Fatalf("the stream wrote the line %q, which no frame holds: %q", line, stream)
			}
		}
		frames = append(frames, GraphFrameOf(t, sequence, name, []byte(data)))
	}
	return frames
}
