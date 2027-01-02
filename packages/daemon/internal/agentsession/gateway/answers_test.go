package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// Two prompts one turn takes are answered in the order they arrived, however their JSON-RPC ids
// are spelled: the SDK writes the string id "<" back as "\u003c", and a client may escape an id
// that needs none.
func TestJoinedPromptsAnswerInArrivalOrderWhateverTheirIDs(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sid, err := r.log.Create(r.ctx, event.Person(testOwner), sessionlog.SessionSpec{Agent: "default"})
	if err != nil {
		t.Fatal(err)
	}
	agentEnd, clientEnd := net.Pipe()
	go func() { _ = r.g.ServeStdio(r.ctx, agentEnd, agentEnd) }()
	t.Cleanup(func() { _ = clientEnd.Close(); _ = agentEnd.Close() })
	lines := make(chan []byte, 64)
	go func() {
		defer close(lines)
		scan := bufio.NewScanner(clientEnd)
		scan.Buffer(make([]byte, 0, 64<<10), maxLine)
		for scan.Scan() {
			lines <- bytes.Clone(scan.Bytes())
		}
	}()
	write := func(line string) {
		t.Helper()
		if _, err := clientEnd.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	answers := func(want int) []string {
		t.Helper()
		var ids []string
		deadline := time.After(10 * time.Second)
		for len(ids) < want {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("the connection closed after the answers to %v", ids)
				}
				var msg struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
				}
				if err := json.Unmarshal(line, &msg); err != nil {
					t.Fatalf("the gateway wrote %q: %v", line, err)
				}
				if msg.Method == "" && len(msg.ID) > 0 {
					ids = append(ids, canonicalID(msg.ID))
				}
			case <-deadline:
				t.Fatalf("the gateway answered %v, want %d answers", ids, want)
			}
		}
		return ids
	}
	prompt := func(id, delivery string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"go"}],"_meta":{%q:%q}}}`,
			id, sid.String(), legionacp.KeyDeliveryID, delivery)
	}

	write(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	answers(1)
	write(prompt(`"<"`, "d-1"))
	first := r.waitInput(sid, "d-1")
	r.startTurn(sid, 1, first)
	write(prompt(`"\u003e"`, "d-2"))
	second := r.waitInput(sid, "d-2")
	r.endTurn(sid, 1, event.CodeDone, first, second)
	if got, want := answers(2), []string{canonicalID(json.RawMessage(`"<"`)), canonicalID(json.RawMessage(`">"`))}; got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("the gateway answered %v, want %v: the prompt that arrived first answered first", got, want)
	}
}

func TestCanonicalIDKeysEverySpellingOfOneID(t *testing.T) {
	t.Parallel()
	for _, spellings := range [][]string{{`1`, `1.0`, ` 1 `, `1e0`}, {`"<"`, `"\u003c"`}, {`"a b"`, `"a\u0020b"`}} {
		for _, spelling := range spellings[1:] {
			if got, want := canonicalID(json.RawMessage(spelling)), canonicalID(json.RawMessage(spellings[0])); got != want {
				t.Errorf("canonicalID(%s) = %q, want %q, the key of %s", spelling, got, want, spellings[0])
			}
		}
	}
	if canonicalID(json.RawMessage(`1`)) == canonicalID(json.RawMessage(`"1"`)) {
		t.Error("the number 1 and the string \"1\" share a key")
	}
}
