//go:build testhooks

package apitest

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
