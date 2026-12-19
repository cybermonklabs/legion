//go:build unix

package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// With its NATS server paused just before SIGTERM, the processor's drain never ends, and the
// processor exits nonzero no later than 1 second after its drain limit of 30 seconds, with no
// further wait on NATS (R19).
func TestBuiltProcessorStopsAtItsDeadlineWhenNATSIsSilent(t *testing.T) {
	// Not parallel: it reads a real process's thirty-second drain deadline.
	server, url := testnats.Start(t)
	proctest.NewRigOn(t, url, 1)
	process, metrics := processorProcess(t, url, nil)
	awaitCLIHealth(t, process, metrics, "/readyz", 200)
	resume := server.Freeze(t)
	defer resume()
	signalled := process.Terminate(t)
	select {
	case <-process.Exited:
	case <-time.After(processor.DrainLimit + 2*time.Second):
		t.Fatalf("the processor outlived its drain limit: %s", process.Output.String())
	}
	took := time.Since(signalled)
	require.NotZero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
	require.Less(t, took, processor.DrainLimit+time.Second, "the processor exited later than 1 second after its drain limit")
	require.Contains(t, process.Output.String(), "processor stop failed")
}
