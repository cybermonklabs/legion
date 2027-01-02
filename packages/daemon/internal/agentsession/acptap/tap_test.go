package acptap

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTapForwardsAndRecords(t *testing.T) {
	t.Parallel()
	lines := []string{`{"jsonrpc":"2.0","id":1,"method":"initialize"}`, `not json`, `{"jsonrpc":"2.0","method":"_x"}`}
	in := strings.Join(lines, "\n") + "\n"
	log := filepath.Join(t.TempDir(), "tap.jsonl")
	var out, errb bytes.Buffer
	code, err := Run(testContext(t), Config{Log: log, Command: agentCommand(t, "echo")}, strings.NewReader(in), &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("Run = %d, %v; want 0, nil (stderr %q)", code, err, errb.String())
	}
	if out.String() != in {
		t.Errorf("the client read %q, want %q", out.String(), in)
	}
	records := readLog(t, log)
	want := []string{"frame " + lines[0], "bad " + lines[1], "frame " + lines[2]}
	for _, dir := range []string{"c2a", "a2c"} {
		var got []string
		for _, r := range records {
			switch {
			case r.Dir != dir:
			case r.Frame != nil && r.Bad == nil:
				got = append(got, "frame "+string(r.Frame))
			case r.Bad != nil && r.Frame == nil:
				got = append(got, "bad "+string(r.Bad))
			default:
				got = append(got, fmt.Sprintf("frame %q and bad %q", r.Frame, r.Bad))
			}
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s records %q, want %q", dir, got, want)
		}
	}
	if n := len(records); n != 7 {
		t.Errorf("the log holds %d records, want 3 c2a, 3 a2c and the exit: %+v", n, records)
	}
	last := records[len(records)-1]
	if last.Dir != "exit" || last.Exit == nil || *last.Exit != 0 {
		t.Errorf("the last record is %+v, want the agent's exit 0", last)
	}
	for _, r := range records[:len(records)-1] {
		if r.TNs <= 0 || r.TNs > last.TNs {
			t.Errorf("a %s record has t_ns %d, want one after the start and no later than the exit's %d", r.Dir, r.TNs, last.TNs)
		}
	}
}

func TestTapForwardsALineOfAnyLength(t *testing.T) {
	t.Parallel()
	line := `{"jsonrpc":"2.0","method":"x","params":{"text":"` + strings.Repeat("a", 16<<20) + `"}}`
	log := filepath.Join(t.TempDir(), "tap.jsonl")
	var out bytes.Buffer
	code, err := Run(testContext(t), Config{Log: log, Command: agentCommand(t, "echo")}, strings.NewReader(line+"\n"), &out, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("Run = %d, %v; want 0, nil", code, err)
	}
	if out.String() != line+"\n" {
		t.Errorf("the client read %d bytes, want the %d-byte line and its newline", out.Len(), len(line))
	}
	frames := 0
	for _, r := range readLog(t, log) {
		if r.Dir != "exit" && string(r.Frame) != line {
			t.Errorf("a %s record holds %d bytes of frame and %d bad, want the %d-byte line", r.Dir, len(r.Frame), len(r.Bad), len(line))
		}
		if r.Frame != nil {
			frames++
		}
	}
	if frames != 2 {
		t.Errorf("the log holds %d frames, want the line once each way", frames)
	}
}

func TestTapInjectsOnceAfterResponse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "inject.jsonl")
	frames := `{"jsonrpc":"2.0","method":"_dev.theorem.legion/turn_ended","params":{"sessionId":"${sessionId}"}}` + "\n\n" +
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"child-1","update":{}}}` + "\n"
	if err := os.WriteFile(file, []byte(frames), 0o600); err != nil {
		t.Fatal(err)
	}
	inject, err := ParseInject("after-response:session/prompt=" + file)
	if err != nil {
		t.Fatalf("ParseInject: %v", err)
	}
	in := `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-\"2"}}` + "\n" +
		`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"s-3"}}` + "\n"
	log := filepath.Join(dir, "tap.jsonl")
	var out, errb bytes.Buffer
	code, err := Run(testContext(t), Config{Log: log, Command: agentCommand(t, "respond"), Injects: []Inject{inject}}, strings.NewReader(in), &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("Run = %d, %v; want 0, nil (stderr %q)", code, err, errb.String())
	}
	injected := []string{
		`{"jsonrpc":"2.0","method":"_dev.theorem.legion/turn_ended","params":{"sessionId":"s-\"2"}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"child-1","update":{}}}`,
	}
	want := `{"jsonrpc":"2.0","id":1,"result":{}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"result":{}}` + "\n" +
		strings.Join(injected, "\n") + "\n" +
		`{"jsonrpc":"2.0","id":3,"result":{}}` + "\n"
	if out.String() != want {
		t.Errorf("the client read\n%s\nwant\n%s", out.String(), want)
	}
	var inj []string
	for _, r := range readLog(t, log) {
		if r.Dir == "inj" {
			inj = append(inj, string(r.Frame))
		}
	}
	if strings.Join(inj, "\n") != strings.Join(injected, "\n") {
		t.Errorf("inj records %q, want the injected frames %q", inj, injected)
	}
}

func TestTapKeepsStdoutClean(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "tap.jsonl")
	var out, errb bytes.Buffer
	code, err := Run(testContext(t), Config{Log: log, Command: agentCommand(t, "stderr")}, strings.NewReader(""), &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("Run = %d, %v; want 0, nil (stderr %q)", code, err, errb.String())
	}
	if want := `{"jsonrpc":"2.0","method":"x"}` + "\n"; out.String() != want {
		t.Errorf("the client read %q, want only %q", out.String(), want)
	}
	if !strings.Contains(errb.String(), "log line") {
		t.Errorf("the tap's stderr is %q, want the agent's %q", errb.String(), "log line")
	}
}

func TestTapAnswersTheAgentsExitCode(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "tap.jsonl")
	code, err := Run(testContext(t), Config{Log: log, Command: agentCommand(t, "exit3")}, strings.NewReader(""), io.Discard, io.Discard)
	if err != nil || code != 3 {
		t.Fatalf("Run = %d, %v; want 3, nil", code, err)
	}
	records := readLog(t, log)
	if last := records[len(records)-1]; last.Dir != "exit" || last.Exit == nil || *last.Exit != 3 {
		t.Errorf("the last record is %+v, want the agent's exit 3", last)
	}
}

func TestTapSendsTheAgentSIGTERMWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "tap.jsonl")
	ctx, cancel := context.WithCancel(testContext(t))
	defer cancel()
	out, in := io.Pipe()
	cancelled := make(chan time.Time, 1)
	go func() {
		r := bufio.NewReader(out)
		if _, err := r.ReadBytes('\n'); err == nil {
			cancelled <- time.Now()
			cancel()
		}
		_, _ = io.Copy(io.Discard, r)
	}()
	code, err := Run(ctx, Config{Log: log, Command: agentCommand(t, "block")}, strings.NewReader(""), in, io.Discard)
	returned := time.Now()
	_ = in.Close()
	if err != nil || code != 143 {
		t.Fatalf("Run = %d, %v; want 143 (SIGTERM), nil", code, err)
	}
	var at time.Time
	select {
	case at = <-cancelled:
	default:
		t.Fatal("the agent's first frame never reached the client")
	}
	if took := returned.Sub(at); took >= stopDelay {
		t.Errorf("Run returned %v after its context ended, want under stopDelay (%v)", took, stopDelay)
	}
	records := readLog(t, log)
	if last := records[len(records)-1]; last.Dir != "exit" || last.Exit == nil || *last.Exit != 143 {
		t.Errorf("the last record is %+v, want the agent's exit 143", last)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("client gone") }

func TestTapRecordsALineTheClientDidNotTake(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "tap.jsonl")
	code, err := Run(testContext(t), Config{Log: log, Command: agentCommand(t, "stderr")}, strings.NewReader(""), failingWriter{}, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("Run = %d, %v; want 0, nil", code, err)
	}
	var a2c []Record
	for _, r := range readLog(t, log) {
		if r.Dir == "a2c" {
			a2c = append(a2c, r)
		}
	}
	if len(a2c) != 1 || a2c[0].Err != "client gone" {
		t.Errorf("a2c records %+v, want the agent's one line with the client's write error", a2c)
	}
}

func TestTapReturnsWhenTheClientStopsReading(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "tap.jsonl")
	stalled, out := io.Pipe()
	defer stalled.Close()
	start := time.Now()
	code, err := Run(testContext(t), Config{Log: log, Command: agentCommand(t, "stderr")}, strings.NewReader(""), out, io.Discard)
	if took := time.Since(start); took >= 3*stopDelay {
		t.Errorf("Run returned after %v with a client that reads nothing, want under %v", took, 3*stopDelay)
	}
	if err != nil || code != 0 {
		t.Fatalf("Run = %d, %v; want 0, nil", code, err)
	}
	records := readLog(t, log)
	if last := records[len(records)-1]; last.Dir != "exit" || last.Exit == nil || *last.Exit != 0 {
		t.Errorf("the last record is %+v, want the agent's exit 0", last)
	}
}
