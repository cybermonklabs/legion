package agentrun_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

func TestSocketAnswersEachExampleRequest(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.settings.Run = "g1"
	r.settings.Socket = socketPath(t)
	r.settings.Clients = filepath.Join(filepath.Dir(r.settings.Socket), "acp.sock")
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		return turn.Hold()
	}
	if err := os.WriteFile(r.settings.Socket, []byte("the socket of an earlier launcher"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	opened := make(chan string, 1)
	r.daemon.onChange = func(state agentrun.State) {
		select {
		case opened <- state.Conversation:
		default:
		}
	}
	go func() { ended <- agentrun.Run(ctx, r.settings, r.program(), r.host, r.daemon, r.daemon) }()
	defer func() {
		stop()
		if err := <-ended; err != nil {
			t.Error(err)
		}
		if _, err := os.Lstat(r.settings.Socket); err != nil {
			t.Errorf("after the end the file of the socket gives %v, want it left to the caller", err)
		}
	}()
	wait := testwait.Context(t)
	var conversation string
	select {
	case conversation = <-opened:
	case err := <-ended:
		ended <- err
		t.Fatalf("the runner ended before its conversation was open: %v", err)
	case <-wait.Done():
		t.Fatal("the conversation did not open")
	}

	for _, example := range examples(t) {
		decode, known := decoders[example.Is]
		if !known {
			t.Errorf("no answer is known for the request %s", example.Is)
			continue
		}
		request := make(map[string]any)
		if err := json.Unmarshal(example.Line, &request); err != nil {
			t.Fatal(err)
		}
		if _, names := request["conversation"]; names {
			request["conversation"] = conversation
		}
		request["comment"] = "a field that the launcher does not know"
		answer := exchange(t, wait, r.settings.Socket, request)
		var id struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(answer, &id); err != nil || id.ID != request["id"] {
			t.Errorf("%s: the answer %s has another ID than the request (%v)", example.Name, answer, err)
		}
		if err := decode(answer); err != nil {
			t.Errorf("%s: the answer %s: %v", example.Name, answer, err)
		}
	}

	refused, err := launcherwire.DecodeTurnAnswer(exchange(t, wait, r.settings.Socket, map[string]any{"v": 9, "id": "r-99", "kind": "turn"}))
	if version, ok := refused.(launcherwire.VersionRefused); err != nil || !ok || len(version.Supported) != 1 || version.Supported[0] != launcherwire.Version {
		t.Errorf("a version of the future got the answer %+v (%v)", refused, err)
	}
}

type example struct {
	Name   string          `json:"name"`
	Reader string          `json:"reader"`
	Is     string          `json:"is"`
	Line   json.RawMessage `json:"line"`
}

func examples(t *testing.T) (requests []example) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "launcher", "lines.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Lines []example `json:"lines"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	for _, line := range file.Lines {
		if line.Reader == "Request" {
			requests = append(requests, line)
		}
	}
	if len(requests) == 0 {
		t.Fatal("the examples hold no request")
	}
	return requests
}

var decoders = map[string]func([]byte) error{
	"TurnRequest":         reads(launcherwire.DecodeTurnAnswer),
	"ConversationRequest": reads(launcherwire.DecodeConversationAnswer),
	"StopRequest":         reads(launcherwire.DecodeStopAnswer),
	"AgentRequest":        reads(launcherwire.DecodeAgentAnswer),
	"StartTaskRequest":    reads(launcherwire.DecodeStartTaskAnswer),
	"DeclareWaitRequest":  reads(launcherwire.DecodeDeclareWaitAnswer),
}

func reads[A any](decode func([]byte) (A, error)) func([]byte) error {
	return func(line []byte) error {
		_, err := decode(line)
		return err
	}
}

func exchange(t *testing.T, wait context.Context, socket string, request map[string]any) []byte {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if until, bounded := wait.Deadline(); bounded {
		if err := conn.SetDeadline(until); err != nil {
			t.Fatal(err)
		}
	}
	line, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	answer, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	return answer
}
