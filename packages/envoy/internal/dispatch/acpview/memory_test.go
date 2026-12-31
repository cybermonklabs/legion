//go:build !race && testhooks

package acpview

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"runtime"
	"runtime/metrics"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/legionacp"
)

const (
	hugeAgents = 10
	hugeParts  = 110
	linesAPart = 16
	mostHeld   = 192 << 20
	hugeStart  = 1_798_600_000_000
)

type hugeTurn struct {
	parts [hugeParts][]byte
	last  int64
	total int
}

func newHugeTurn() *hugeTurn {
	h := &hugeTurn{last: hugeParts * linesAPart}
	number := 0
	line := func(update string) string {
		number++
		return fmt.Sprintf(`{"sessionId":%q,"update":%s,"_meta":{%q:%d,%q:%d}}`, "root", update,
			"dev.theorem.legion/line", number, "dev.theorem.legion/at", hugeStart+int64(number))
	}
	output := strings.Repeat("x", 63<<10)
	for i := range h.parts {
		var updates []json.RawMessage
		for j := range linesAPart {
			switch {
			case number == 0:
				updates = append(updates, json.RawMessage(line(`{"sessionUpdate":"_turn_started","turn":"t1"}`)))
			case number == 1:
				updates = append(updates, json.RawMessage(line(`{"sessionUpdate":"tool_call","toolCallId":"make","name":"bash","status":"pending"}`)))
			case j%2 == 0:
				updates = append(updates, json.RawMessage(line(fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":"make","_meta":{"terminal_output_delta":{"data":%q}}}`, output))))
			default:
				updates = append(updates, json.RawMessage(line(fmt.Sprintf(`{"sessionUpdate":"tool_call","toolCallId":"c%d","status":"completed","rawOutput":%q}`, number, output))))
			}
		}
		h.parts[i] = encode(legionacp.SessionHistoryResult[json.RawMessage]{
			From: int64(i*linesAPart + 1), To: int64((i + 1) * linesAPart), Updates: updates,
		})
		h.total += len(h.parts[i])
	}
	return h
}

func (h *hugeTurn) serve(conn net.Conn) {
	asks := json.NewDecoder(conn)
	for {
		var asked struct {
			ID     json.RawMessage                `json:"id"`
			Method string                         `json:"method"`
			Params legionacp.SessionHistoryParams `json:"params"`
		}
		if asks.Decode(&asked) != nil {
			return
		}
		result := []byte(`{"protocolVersion":1}`)
		switch asked.Method {
		case "session/attach":
			result = fmt.Appendf(nil, `{"sessionId":%q,"historyPolicy":"pending_only","_meta":{%q:"log-1",%q:%d,%q:1,%q:%d,%q:"t1"}}`, "root",
				legionacp.KeyLog, legionacp.KeyLogStart, hugeStart, legionacp.KeyFirst, legionacp.KeyLast, h.last, legionacp.KeyTurn)
		case "_session/history":
			result = h.parts[(asked.Params.To-1)/linesAPart]
		}
		for _, piece := range [][]byte{fmt.Appendf(nil, `{"jsonrpc":"2.0","id":%s,"result":`, asked.ID), result, []byte("}\n")} {
			if _, err := conn.Write(piece); err != nil {
				return
			}
		}
	}
}

func heap() (live, withGarbage uint64) {
	samples := []metrics.Sample{{Name: "/gc/heap/live:bytes"}, {Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(samples)
	return samples[0].Value.Uint64(), samples[1].Value.Uint64()
}

func TestTenLongTurnsOpenedAtOnceStayWithinTheirMemory(t *testing.T) {
	h := newHugeTurn()
	if h.total < 100<<20 {
		t.Fatalf("a turn of %d bytes is no long turn", h.total)
	}
	source := New(func(context.Context, string) (io.ReadWriteCloser, error) {
		near, far := net.Pipe()
		go h.serve(far)
		return near, nil
	}, agentstream.NewMemory(), clocktest.Held())
	t.Cleanup(source.Close)
	runtime.GC()
	before, _ := heap()
	began := time.Now()
	answers := make(chan error, hugeAgents)
	for i := range hugeAgents {
		sessionID := fmt.Sprint("session", i)
		stop, err := source.Subscribe(sessionID, func(agentstream.Frame) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		go func() {
			frame, err := source.Replay(context.Background(), sessionID)
			if err == nil && !strings.Contains(string(frame), fmt.Sprintf("result\",\"seq\":%d", hugeStart*linesPerMillisecond+h.last)) {
				err = fmt.Errorf("an opening of a long turn gives %.300s", frame)
			}
			answers <- err
		}()
	}
	most, mostWithGarbage := uint64(0), uint64(0)
	for opened := 0; opened < hugeAgents; {
		if err, ok := testwait.Within(answers, 2*time.Millisecond); ok {
			opened++
			if err != nil {
				t.Error(err)
			}
		}
		live, withGarbage := heap()
		most, mostWithGarbage = max(most, live), max(mostWithGarbage, withGarbage)
	}
	took := time.Since(began)
	runtime.GC()
	after, _ := heap()
	t.Logf("%d openings of a turn of %d MiB took %s, held at most %d MiB (%d with garbage), and %d MiB once they were open", hugeAgents, h.total>>20,
		took.Round(time.Millisecond), (most-before)>>20, (mostWithGarbage-before)>>20, (after-before)>>20)
	if most-before > mostHeld {
		t.Errorf("the openings held %d MiB, want at most %d", (most-before)>>20, mostHeld>>20)
	}
}
