//go:build testhooks

package apitest

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func AgentSocketExchange(t *testing.T, client agentwire.Client, send func(net.Conn) error) []byte {
	t.Helper()
	ctx := testwait.Context(t)
	var dial net.Dialer
	conn, err := dial.DialContext(ctx, "unix", client.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	if err := send(conn); err != nil {
		t.Fatalf("send agent request: %v", err)
	}
	frame, err := io.ReadAll(io.LimitReader(conn, (3<<20)+5))
	if err != nil {
		t.Fatalf("read the complete agent answer: %v", err)
	}
	if len(frame) < 4 {
		t.Fatalf("agent answer has no four-byte header: %q", frame)
	}
	if size := binary.BigEndian.Uint32(frame[:4]); uint64(size) != uint64(len(frame)-4) {
		t.Fatalf("agent header announces %d bytes, followed by %d bytes; want exactly one frame and no residue", size, len(frame)-4)
	}
	return frame[4:]
}

func AgentSocketRequest(t *testing.T, request agentwire.Request) []byte {
	t.Helper()
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func AgentSocketCall(t *testing.T, client agentwire.Client, call string, request any) []byte {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	payload := AgentSocketRequest(t, agentwire.Request{Version: agentwire.Version, Secret: client.Secret, Call: call, Body: body})
	return AgentSocketExchange(t, client, func(conn net.Conn) error {
		return agentwire.WriteFrame(conn, payload, agentwire.MaxRequestLimit)
	})
}

func AgentSocketCallAnswer(t *testing.T, client agentwire.Client, request agentwire.CallRequest) (agentwire.CallAnswer, []byte) {
	t.Helper()
	payload := AgentSocketCall(t, client, agentwire.CallCall, request)
	var envelope agentwire.Answer
	if err := json.Unmarshal(payload, &envelope); err != nil {
		t.Fatalf("decode agent envelope %q: %v", payload, err)
	}
	if envelope.Error != nil {
		t.Fatalf("agent call refused: %v", envelope.Error)
	}
	var answer agentwire.CallAnswer
	if err := json.Unmarshal(envelope.Body, &answer); err != nil {
		t.Fatalf("decode agent call answer %q: %v", envelope.Body, err)
	}
	return answer, payload
}
