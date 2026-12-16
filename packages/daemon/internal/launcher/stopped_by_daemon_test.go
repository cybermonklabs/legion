//go:build linux

package launcher

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// role-init reads the daemon's stop of its own generation from the mark the launcher writes in
// that generation's private directory, bound under the role's fixed root, and reads no stop from
// a mark of another generation, or from none.
func TestRoleInitReadsTheDaemonsStopOfItsOwnGeneration(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := RoleInitConfig{RoleCover: RoleCover{FixedRoot: root}, Generation: 3}
	if stoppedByDaemon(cfg) {
		t.Fatal("stoppedByDaemon with no mark = true, want false: the container's stop")
	}
	other := filepath.Join(root, RolePrivateDir, shimwire.GenerationDir(2))
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, DaemonStopMark), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if stoppedByDaemon(cfg) {
		t.Fatal("stoppedByDaemon with generation 2's mark = true for generation 3, want false")
	}
	own := filepath.Join(root, RolePrivateDir, shimwire.GenerationDir(3))
	if err := os.MkdirAll(own, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, DaemonStopMark), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !stoppedByDaemon(cfg) {
		t.Fatal("stoppedByDaemon with its own generation's mark = false, want true")
	}
}
