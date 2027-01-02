package shimwire

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestTheTestExecFramesRoundTripAndRefuseTheirMalformedForms(t *testing.T) {
	request := LauncherTestExec{ID: "x1", Argv: []string{"cat", "/proc/1/status"}, Dir: "/workspace", TimeoutMs: 5000}
	for _, frame := range []Frame{
		request,
		LauncherTestExecResult{ID: "x1", ExitCode: 1, Ended: "exit status 1", Stdout: []byte("out\n"), Stderr: []byte("err\n"), StderrCut: true},
		LauncherTestExecResult{ID: "x2", ExitCode: -1, Error: "no such command"},
	} {
		line, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("encode %#v: %v", frame, err)
		}
		decoded, err := Decode(line)
		if err != nil {
			t.Fatalf("decode %s: %v", line, err)
		}
		if !reflect.DeepEqual(decoded, frame) {
			t.Errorf("%s decoded as %#v, want %#v", line, decoded, frame)
		}
	}
	for _, tc := range []struct {
		name  string
		frame LauncherTestExec
	}{
		{"no id", LauncherTestExec{Argv: request.Argv, TimeoutMs: 1000}},
		{"no command", LauncherTestExec{ID: "x1", TimeoutMs: 1000}},
		{"an empty command", LauncherTestExec{ID: "x1", Argv: []string{""}, TimeoutMs: 1000}},
		{"no timeout", LauncherTestExec{ID: "x1", Argv: request.Argv}},
	} {
		if err := tc.frame.Validate(); !errors.Is(err, ErrMalformedFrame) {
			t.Errorf("%s: Validate = %v, want ErrMalformedFrame", tc.name, err)
		}
	}
	full := LauncherTestExecResult{
		ID: "x1", Stdout: []byte(strings.Repeat("o", MaxTestExecStreamBytes)), Stderr: []byte(strings.Repeat("e", MaxTestExecStreamBytes)),
		StdoutCut: true, StderrCut: true,
	}
	if err := full.Validate(); err != nil {
		t.Fatalf("a result of MaxTestExecStreamBytes in each stream: Validate = %v", err)
	}
	line, err := full.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if len(line) >= MaxFrameBytes {
		t.Fatalf("a result of MaxTestExecStreamBytes in each stream encodes as %d bytes, over MaxFrameBytes %d", len(line), MaxFrameBytes)
	}
	for _, tc := range []struct {
		name  string
		frame LauncherTestExecResult
	}{
		{"no id", LauncherTestExecResult{Stdout: []byte("ok")}},
		{"stdout over the limit", LauncherTestExecResult{ID: "x1", Stdout: []byte(strings.Repeat("o", MaxTestExecStreamBytes+1))}},
		{"stderr over the limit", LauncherTestExecResult{ID: "x1", Stderr: []byte(strings.Repeat("e", MaxTestExecStreamBytes+1))}},
	} {
		if err := tc.frame.Validate(); !errors.Is(err, ErrMalformedFrame) {
			t.Errorf("%s: Validate = %v, want ErrMalformedFrame", tc.name, err)
		}
	}
}
