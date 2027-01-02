package gateway

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestStockConcurrentPromptsAnswerInOrder(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	agent, peer := net.Pipe()
	t.Cleanup(func() { _ = agent.Close(); _ = peer.Close() })
	if err := peer.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	go func() { _ = r.g.ServeStdio(r.ctx, agent, agent) }()
	wire := bufio.NewReader(peer)
	send := func(id int, method, params string) {
		t.Helper()
		if _, err := fmt.Fprintf(peer, `{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`+"\n", id, method, params); err != nil {
			t.Fatal(err)
		}
	}
	nextResponse := func() (int, json.RawMessage) {
		t.Helper()
		for {
			line, err := wire.ReadBytes('\n')
			if err != nil {
				t.Fatal(err)
			}
			var m struct {
				ID     int             `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
				Error  json.RawMessage `json:"error"`
			}
			if err := json.Unmarshal(line, &m); err != nil {
				t.Fatalf("decode response %q: %v", line, err)
			}
			if m.ID != 0 && m.Method == "" {
				if m.Error != nil || m.Result == nil {
					t.Fatalf("request %d did not succeed: %s", m.ID, m.Error)
				}
				return m.ID, m.Result
			}
		}
	}
	send(1, "initialize", `{"protocolVersion":1}`)
	nextResponse()
	send(2, "session/new", `{"cwd":"/work","mcpServers":[]}`)
	_, raw := nextResponse()
	var opened struct {
		SessionID uuid.UUID `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &opened); err != nil || opened.SessionID == uuid.Nil {
		t.Fatalf("stock session/new = %s (%v)", raw, err)
	}
	sid := opened.SessionID
	prompt := func(id int, text string) event.Event {
		t.Helper()
		send(id, "session/prompt", fmt.Sprintf(`{"sessionId":%q,"prompt":[{"type":"text","text":%q}]}`, sid.String(), text))
		return r.waitEvent(sid, event.KindInput, func(ev event.Event) bool { return strings.Contains(string(ev.Body), text) })
	}
	first := prompt(3, "first stock prompt")
	r.startTurn(sid, 1, first.Seq)
	second := prompt(4, "second stock prompt")
	for _, ev := range []event.Event{first, second} {
		in, err := event.Decode[event.Input](ev.Body)
		if err != nil || !strings.HasPrefix(in.DeliveryID, "acp:") {
			t.Fatalf("missing default ACP delivery identifier: %+v (%v)", in, err)
		}
	}
	r.reply(sid, 1, 1, "the joined response")
	r.endTurn(sid, 1, event.CodeDone, first.Seq, second.Seq)
	for _, expected := range []int{3, 4} {
		id, raw := nextResponse()
		if id != expected {
			t.Fatalf("prompt response order: got %d, want %d", id, expected)
		}
		var response struct {
			StopReason string                         `json:"stopReason"`
			Meta       map[string]legionacp.TurnEnded `json:"_meta"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		end := response.Meta[legionacp.KeyTurnEnded]
		if response.StopReason != "end_turn" || end.Turn != 1 || len(end.InputSeqs) != 2 || end.InputSeqs[0] != first.Seq || end.InputSeqs[1] != second.Seq {
			t.Fatalf("prompt %d did not finish in the shared turn: %s", id, raw)
		}
	}
}

func TestStockDeliveryPreservesWireIDs(t *testing.T) {
	t.Parallel()
	conn := uuid.New()
	reader := &deliveryReader{conn: conn, arrive: func(string, string, string) int64 { return 1 }}
	for _, id := range []string{"3", "4"} {
		request := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":"session/prompt","params":{"sessionId":%q}}`, id, uuid.Nil)
		var raw struct {
			Params struct {
				Meta map[string]json.RawMessage `json:"_meta"`
			} `json:"params"`
		}
		if err := json.Unmarshal(reader.rewrite([]byte(request)), &raw); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := json.Unmarshal(raw.Params.Meta[legionacp.KeyDeliveryID], &got); err != nil || got != "acp:"+conn.String()+":"+id {
			t.Fatalf("default delivery id for wire request %s: %q (%v)", id, got, err)
		}
	}
}
