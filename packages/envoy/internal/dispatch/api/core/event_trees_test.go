package core

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestAnAskEventThatDoesNotDecodeIsNamedWhereItsTextsAreRead(t *testing.T) {
	// Not parallel: AttachEventTrees logs through the process-wide default logger.
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	AttachEventTrees([]model.Event{{ID: 41, Type: "ask.rewriting", Payload: json.RawMessage(`{"rewrite":7}`)}}, texttrees.Built(true))
	if line := logs.String(); !strings.Contains(line, "event_id=41 ") || !strings.Contains(line, "event_type=ask.rewriting") {
		t.Errorf("the log holds %q, want a line with the event's id and type", line)
	}
}
