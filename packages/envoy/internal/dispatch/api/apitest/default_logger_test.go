//go:build testhooks

package apitest

import (
	"log"
	"log/slog"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type heldOutput struct{ release chan struct{} }

func (o heldOutput) Write(line []byte) (int, error) {
	<-o.release
	return len(line), nil
}

// TestALineOfTheDefaultLoggerWaitsForNoDisk: while the write of one line to the file does not
// return, each goroutine of the process goes on past the lines that it logs.
//
//nolint:paralleltest // it swaps the default logger's output.
func TestALineOfTheDefaultLoggerWaitsForNoDisk(t *testing.T) {
	before, held := log.Writer(), heldOutput{release: make(chan struct{})}
	stop := queueDefaultLogger(held)
	testcleanup.Add(t, func() {
		close(held.release)
		stop()
		log.SetOutput(before)
	})
	logged := make(chan struct{}, 2)
	for range cap(logged) {
		go func() {
			slog.Info("a line of a write that has committed")
			logged <- struct{}{}
		}()
	}
	for range cap(logged) {
		testwait.Receive(t, "a goroutine to go on past its log line", logged)
	}
}
