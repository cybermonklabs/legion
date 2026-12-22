package daemon

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// streamRefusal is the error of the 409 a listener that tells the stream's refusal apart answers a
// send or publish whose forward a sealed stream refused: that listener's words for the refusal,
// then the bus's own error. Only such a listener answers that 409. The answer's code,
// listenerwire.CodeStreamRefused, is what the daemon reads it by.
const streamRefusal = "envoy: the message bus stream refused the message, and refuses it however often it is sent: " +
	"bus: the stream did not acknowledge storing the forward: nats: invalid operation on sealed stream"

// streamRefusedLine holds that logs, the JSON lines an executor wrote, carry exactly one ERROR
// line, that it carries the stream's refusal under `refusal`, and that it carries each of fields
// with the value given. It returns the line.
func streamRefusedLine(t *testing.T, logs string, fields map[string]any) map[string]any {
	t.Helper()
	lines := loggedLines(t, logs, `"level":"ERROR"`)
	if len(lines) != 1 {
		t.Fatalf("ERROR lines = %v in\n%s\nwant exactly one, naming the stream's refusal", lines, logs)
	}
	line := lines[0]
	if line["refusal"] != streamRefusal {
		t.Fatalf("the ERROR line %v carries refusal %q, want the stream's refusal %q", line, line["refusal"], streamRefusal)
	}
	for key, want := range fields {
		if line[key] != want {
			t.Fatalf("the ERROR line %v carries %s = %v, want %v", line, key, line[key], want)
		}
	}
	return line
}

// settleFinalAnswer settles row, leased in runner's pool, on err, its run's answer, as runRow does,
// and fails the test unless err is a final answer that ends the row (permanentRefusal), the run
// logged no ERROR line before the settle, and the settle ended the row.
func settleFinalAnswer(t *testing.T, runner *outbox, logs *syncBuffer, row record.OutboxRow, err error) {
	t.Helper()
	if !permanentRefusal(row, err) {
		t.Fatalf("the run of row %d = %v, want its final answer, on which its settle ends the row", row.ID, err)
	}
	if lines := loggedLines(t, logs.String(), `"level":"ERROR"`); len(lines) != 0 {
		t.Fatalf("ERROR lines %v before the settle of row %d, want none: the row's finish logs the line once it commits", lines, row.ID)
	}
	runner.settle(context.Background(), row, err)
	if outboxRowStands(t, runner.pool, row.ID) {
		t.Fatalf("row %d stands after its settle, want it ended", row.ID)
	}
}

// A role message whose forward the message bus stream refuses is answered 409 stream_refused, with
// no Retry-After, by a listener that tells the stream's refusal apart, the only listener that
// answers it: the stream refuses that message however often it is sent (a sealed stream, a message
// past its maxima), until an operator changes the stream. So the row ends at the first answer,
// with one ERROR line naming the row, its issue, its role and the stream's refusal, rather than
// being retried for as long as the stream stands. The publisher is the daemon's own HTTPPublisher,
// against a listener answering that 409's body, since the row's fate turns on how that body is read.
func TestARoleMessageTheStreamRefusesEndsWithOneError(t *testing.T) {
	t.Parallel()
	var publishes atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			http.NotFound(w, req)
			return
		}
		publishes.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"code":"`+listenerwire.CodeStreamRefused+`","error":"`+streamRefusal+`"}`)
	}))
	t.Cleanup(listener.Close)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2", record.RoleMessage{Role: "implementer", Body: "CI settled at head"}, time.Now()))
	logs := &syncBuffer{}
	// The publisher sends on the server's own transport, whose connections no other test's server
	// closes (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
	runner := &outbox{pool: pool, records: records, log: jsonLogger(logs), now: time.Now,
		notices: notify.NewWithTransport(listener.URL, listener.Client().Transport)}

	err := runner.execute(context.Background(), row)
	if got := publishes.Load(); got != 1 {
		t.Fatalf("the listener was sent %d publishes, want the one the stream refused", got)
	}
	settleFinalAnswer(t, runner, logs, row, err)
	streamRefusedLine(t, logs.String(), map[string]any{"row": float64(row.ID), "issue": row.Issue, "role": "implementer"})
}
