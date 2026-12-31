//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (rig GoingRoutesRig) ReadStream(t *testing.T, id, lastEventID string) string {
	t.Helper()
	response := rig.Stream(t, id, "alice", lastEventID)
	if response.Code != http.StatusOK {
		t.Fatalf("stream: status=%d body=%s", response.Code, response.Body.String())
	}
	return response.Body.String()
}

func (rig GoingRoutesRig) StoredFrames(t *testing.T, id string) []model.GraphFrame {
	t.Helper()
	lines := GoingRig{Server: rig.Server, Database: rig.Database}.Frames(t, id)
	frames := make([]model.GraphFrame, 0, len(lines))
	for _, line := range lines {
		sequence, rest, _ := strings.Cut(line, " ")
		name, data, _ := strings.Cut(rest, " ")
		parsed, err := strconv.Atoi(sequence)
		if err != nil {
			t.Fatalf("run %s stored the frame %q, which names no sequence", id, line)
		}
		frames = append(frames, apitest.GraphFrameOf(t, parsed, name, []byte(data)))
	}
	return frames
}

func (rig GoingRoutesRig) GraphFrames(t *testing.T, id string) []model.GraphFrame {
	t.Helper()
	address := "dispatch://" + graphstore.KindInteraction + "/" + id
	read := apitest.GraphEdges(t, rig.Handler, url.Values{"from": {address}})
	if read.Node.Ref != address {
		t.Fatalf("alice's ?from=%s answers the node %+v, want her run", address, read.Node)
	}
	return read.Node.Frames
}

func (rig GoingRoutesRig) RequireTheGraphReadAnswersTheStream(t *testing.T, id, when string) []model.GraphFrame {
	t.Helper()
	streamed := apitest.StreamedFrames(t, rig.ReadStream(t, id, ""))
	read := rig.GraphFrames(t, id)
	for index, frame := range read {
		if index >= len(streamed) || !reflect.DeepEqual(frame, streamed[index]) {
			t.Fatalf("%s, the graph read of run %s answers frame %d %s %v past what its stream answers: the stream wrote %+v, and the graph read answers %+v",
				when, id, frame.Sequence, frame.Name, frame.Data, streamed, read)
		}
	}
	if len(streamed) > len(read) {
		left := streamed[len(read)]
		t.Fatalf("%s, the stream of run %s wrote frame %d %s %v, which the graph read leaves out: the stream wrote %+v, and the graph read answers %+v",
			when, id, left.Sequence, left.Name, left.Data, streamed, read)
	}
	return streamed
}
