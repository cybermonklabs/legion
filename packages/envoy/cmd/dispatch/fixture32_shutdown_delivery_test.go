package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestFixture32NormalStopStoresItsLeavingEvent(t *testing.T) {
	t.Parallel()
	defer fixture32ObserveFromStart(t)()
	binary := currentTwoBuildExecutable(t)
	database := soloDatabase(t, binary)
	_, natsURL := multiprocessNATS(t)
	_, js := streamCheckBus(t, natsURL)
	before, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	launched := time.Now()
	process := binary.start(t, databaseURLOf(t, database), dispatchOptions{
		NATSURL: natsURL, SkipProvision: true, SigningKey: multiprocessSigningKey,
	})
	t.Cleanup(func() {
		output := process.Output.String()
		t.Logf("complete server output for pid %d:\n%s", process.Cmd.Process.Pid, output)
		if root, err := twoBuildEvidenceRoot(); err != nil {
			t.Error(err)
		} else if root != "" {
			writeTwoBuildEvidence(t, filepath.Join(root, fmt.Sprintf("fixture32-server-%d.log", process.Cmd.Process.Pid)), []byte(output))
		}
	})
	waitTwoBuildHealthy(t, process)
	startedStop := process.Terminate(t)
	process.WaitExit(t, "the ordinary SIGTERM shutdown")
	elapsed := time.Since(startedStop)
	code := process.Cmd.ProcessState.ExitCode()
	t.Logf("normal stop pid=%d signal_at=%s elapsed=%s exit=%d", process.Cmd.Process.Pid, startedStop.UTC().Format(time.RFC3339Nano), elapsed, code)
	if code != 0 {
		t.Fatalf("normal stop exited %d, want 0", code)
	}
	after, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if !before.Created.Equal(after.Created) {
		t.Fatalf("the notification stream was recreated: before %s, after %s", before.Created, after.Created)
	}
	pidSuffix := "/" + strconv.Itoa(process.Cmd.Process.Pid)
	var leaving []storedGitHubRate
	var observed []map[string]any
	for _, item := range storedGitHubRates(t, js) {
		if !strings.HasSuffix(item.payload.Process, pidSuffix) || item.payload.ProcessStartedAt.Before(launched) {
			continue
		}
		t.Logf("server telemetry stream_seq=%d subject=%s envelope=%s", item.msg.Sequence, item.msg.Subject, item.raw)
		observed = append(observed, map[string]any{"sequence": item.msg.Sequence, "subject": item.msg.Subject, "envelope": item.envelope, "payload": item.payload})
		if item.payload.Program == "dispatch" && string(item.payload.ScopeKind) == "none" && item.payload.ScopeID == "dispatch" && item.payload.Leaving {
			leaving = append(leaving, item)
		}
	}
	evidence, err := json.MarshalIndent(map[string]any{
		"test": t.Name(), "pid": process.Cmd.Process.Pid, "signal_at": startedStop,
		"elapsed_ns": elapsed.Nanoseconds(), "exit": code, "leaving_count": len(leaving), "messages": observed,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("final delivery evidence: %s", evidence)
	if root, err := twoBuildEvidenceRoot(); err != nil {
		t.Fatal(err)
	} else if root != "" {
		writeTwoBuildEvidence(t, filepath.Join(root, "fixture32-final-leaving.json"), append(evidence, '\n'))
	}
	if len(leaving) != 1 {
		t.Fatalf("normal stop stored %d final leaving events for pid %d, want exactly one none/dispatch event", len(leaving), process.Cmd.Process.Pid)
	}
	item := leaving[0]
	if err := item.envelope.Validate(); err != nil {
		t.Fatal(err)
	}
	if item.envelope.EventID == "" || item.envelope.SourceEventID == "" || item.envelope.Source != "dispatch" || item.envelope.Topic != item.msg.Subject || item.payload.ReadAt.Before(startedStop) {
		t.Fatalf("final leaving identity or time is not this server's shutdown: envelope=%+v payload=%+v", item.envelope, item.payload)
	}
}
