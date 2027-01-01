package main

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The first server takes the nkey but denies the stream read. The first try's three connections
// reach it: the start's, and the two the bus opens with the client's servers to give each refused
// read its definite answer, the client's read of the stream's subjects (readDeployedSubjects) and
// the edge's read of the stream. The later dials reach a server without nkey support. The prior
// grant refusal stays in the diagnostic, but must not turn the final dial error into a grant retry.
// The start rule ends the process on that error (connectListener), so the test runs this test
// binary again as the edge listener's start, with a credential wait of shortCredentialWait, and
// reads that child's exit and lines.
func TestAnEdgeListenerEndsOnAnUnsupportedNkeyAfterAGrantRefusal(t *testing.T) {
	t.Parallel()
	const childURL = "ENVOY_TEST_EDGE_FINAL_DIAL_URL"
	const childSeed = "ENVOY_TEST_EDGE_FINAL_DIAL_SEED"
	if uri := os.Getenv(childURL); uri != "" {
		start := newNATSStart(shortCredentialWait)
		start.extra = append(start.extra, bus.WithEnvironment(testnats.SeedOnly(os.Getenv(childSeed))))
		cfg, edge := edgeStartRun(t, uri)
		client := connectListener(cfg, edge, listenerTryInstance, logging.NewWithWriter("test", os.Stderr), start)
		client.Close()
		t.Fatal("the edge listener connected through a server without nkey support")
	}
	rig := startEdgeStartServer(t, func(t *testing.T, public, fallback string) string {
		return nkeyAuthorization(t, fallback, nkeyUserDenied(public, streamInfoSubject))
	})
	_, noUsers := testnats.Start(t)
	forwarder := startRotatingForwarder(t, append(slices.Repeat([]string{rig.uri}, 3), slices.Repeat([]string{noUsers}, 32)...))
	cmd := exec.Command(os.Args[0], "-test.run=^TestAnEdgeListenerEndsOnAnUnsupportedNkeyAfterAGrantRefusal$", "-test.timeout=1m")
	cmd.Env = append(os.Environ(), childURL+"="+forwarder.url(), childSeed+"="+rig.seed)
	child := cmdtest.Start(t, "the edge listener's start", cmd)
	const unsupported = "nkeys not supported by the server"
	testwait.Until(t, "the edge start to classify the final dial error", func() (string, bool) {
		output := child.Output.String()
		select {
		case <-child.Exited:
			return output, true
		default:
		}
		for _, line := range linesIn(output, streamRefusedLine, map[string]any{"level": "ERROR"}) {
			text, _ := line["error"].(string)
			if strings.Contains(text, unsupported) {
				t.Fatalf("the edge listener retried the final dial error as a stream grant refusal, want exit 1: %s", text)
			}
		}
		return output, false
	})
	output := child.Output.String()
	if last := lastOutputLine(output); child.Cmd.ProcessState.ExitCode() != 1 ||
		!strings.Contains(last, unsupported) || !strings.Contains(last, "last refusal of the credential") ||
		!strings.Contains(last, "Permissions Violation") {
		t.Fatalf("the edge listener ended with %s, want exit 1 naming the final dial error and the prior grant refusal:\n%s", child.Cmd.ProcessState, output)
	}
}
