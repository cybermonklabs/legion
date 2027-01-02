package executor

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/toolwrap"
)

func TestFailedLateStopStillPublishesTheResult(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	const call = "failed-stop"
	r.log.plan(t, r.sid, call)
	path := recordPath(r.dir, r.sid, call)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	record := &toolwrap.Record{State: toolwrap.StateExited, Session: r.sid, Call: call,
		Epoch: r.epoch, Output: outputPath(r.dir, r.sid, call), Ended: toolwrap.EndedLost,
		GroupRemaining: []toolwrap.ProcessRef{{PID: 3742, Start: 42}}}
	if err := toolwrap.WriteRecord(path, record); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	err := r.e.collectExited(&output{e: r.e, sid: r.sid, call: call, path: record.Output}, path, record,
		func(_ string, current *toolwrap.Record) error {
			attempts++
			if !slices.Equal(current.GroupRemaining, record.GroupRemaining) {
				t.Errorf("retry did not see the remaining process: %+v", current)
			}
			return syscall.EPERM
		})
	if err != nil || attempts != 1 {
		t.Fatalf("collect made %d cleanup attempts, returned %v; want one attempt and no collection failure", attempts, err)
	}
	result := r.result(call)
	if result.Status != event.StatusError || !slices.ContainsFunc(result.Result.Content, func(c event.Content) bool {
		return strings.Contains(c.Text, "3742")
	}) {
		t.Fatalf("the terminal result did not identify the process that may remain: %+v", result)
	}
	after := r.record(call)
	if after == nil || !slices.Equal(after.GroupRemaining, record.GroupRemaining) {
		t.Fatalf("the terminal result removed the evidence needed for a later Kill: %+v", after)
	}
}
