//go:build linux

package executor

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// RequireCgroup2Env names the variable that turns the skip below into a failure. A leg meant to
// prove shutdown sets it, so that leg cannot report green by skipping the one case that needs a
// delegated cgroup — a skip and a pass read alike in a summary, and the skip is the dangerous one.
const RequireCgroup2Env = "LEGION_REQUIRE_CGROUP2"

// delegatedCgroupRoot is a cgroup v2 subtree this process may create children under, or a skip.
// The capability is tested by making and removing a cgroup, never assumed from the mount: a
// read-only cgroup2 mount statfs's exactly like a delegated one.
func delegatedCgroupRoot(t *testing.T) string {
	t.Helper()
	absent := func(format string, args ...any) {
		t.Helper()
		if os.Getenv(RequireCgroup2Env) != "" {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}
	root := os.Getenv("LEGION_TEST_CGROUP_ROOT")
	if root == "" {
		root = "/sys/fs/cgroup"
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		absent("no cgroup v2 at %s: type=%#x error=%v", root, fs.Type, err)
		return ""
	}
	probe, err := os.MkdirTemp(root, "legion-capability-")
	if err != nil {
		absent("no writable cgroup v2 delegation at %s: %v", root, err)
		return ""
	}
	_ = os.Remove(probe)
	return root
}

// newRigWithCgroup is the rig with a delegated subtree of its own, so its executor gives group
// evidence rather than refusing. The subtree is a child of the delegated root, made and removed
// by this test, so no cgroup the machine already had is touched.
func newRigWithCgroup(t *testing.T, root string) *rig {
	t.Helper()
	subtree, err := os.MkdirTemp(root, "legion-session-")
	if err != nil {
		t.Fatalf("make this test's own cgroup subtree: %v", err)
	}
	t.Cleanup(func() {
		entries, _ := os.ReadDir(subtree)
		for _, entry := range entries {
			if entry.IsDir() {
				_ = os.WriteFile(filepath.Join(subtree, entry.Name(), "cgroup.kill"), []byte("1"), 0)
				_ = os.Remove(filepath.Join(subtree, entry.Name()))
			}
		}
		_ = os.Remove(subtree)
	})
	r := newRigIn(t, t.TempDir(), nil)
	r.e.cfg.CgroupRoot = subtree
	return r
}

// requestStop writes a real stop request by the session's owner and answers its sequence, which
// is what EndProcesses must name. Nothing here invents a sequence number.
func (r *rig) requestStop(t *testing.T) int64 {
	t.Helper()
	ev, err := event.New(event.KindStopRequested, event.AuthorGateway, event.StopRequested{
		DeliveryID: "stop:" + r.sid.String(), Reason: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	seq, _, err := r.log.AppendInput(testwait.Context(t), r.sid, event.Person("test-owner@example.com"), ev, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// completeStop asks the log to complete the stop, as the driver does: `stop_complete` is the
// driver's event and never the executor's, so an executor cannot settle its own obligation by
// writing one. The log refuses it while any incarnation still owes evidence, so this answering
// nil is the completion, not a claim about one.
func (r *rig) completeStop(t *testing.T, request int64) error {
	t.Helper()
	ev, err := event.New(event.KindStopComplete, event.AuthorDriver, event.StopComplete{
		RequestSeq: request, DeliveryID: "close:" + r.sid.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.log.Write(testwait.Context(t), r.sid, r.epoch, ev)
	return err
}
