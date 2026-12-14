package runtime

import (
	"os"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// A pane reading its boot token, its Dispatch token or its system prompt while the daemon writes
// the secrets directory again is never refused: under a pane user that directory is 02750 of the
// pane user's group at every moment of the write, and never owner-only. Every launch and every
// refresh writes it again while panes run, so a moment at 0700 is a moment in which a running
// pane's open of its own secret file fails with EACCES and the pane exits.
func TestTheSecretsDirectoryIsNeverOwnerOnlyWhileItIsWrittenAgain(t *testing.T) {
	// The account stands for the operator's pane user. Its group is this process's own, since a
	// process may give a file away only to a group it is itself in, and this pod has one user.
	modes := paneuser.ModesFor(paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
	stateDir := t.TempDir()
	dir := SecretsDir(stateDir)
	path := SecretFilePath(stateDir, "claim")
	write := func() {
		t.Helper()
		if err := WriteSecretFiles(stateDir, []SecretFile{{Variable: "LEGION_BOOT_TOKEN", Path: path, Value: "a boot token"}}, modes); err != nil {
			t.Fatal(err)
		}
	}
	// The boot's own write, which makes the directory; what the pane reads it by is held to the
	// table from here on.
	write()

	reading, done := make(chan struct{}), make(chan struct{})
	var shut string
	var wg sync.WaitGroup
	wg.Go(func() {
		for first := true; ; first = false {
			info, err := os.Stat(dir)
			if first {
				close(reading)
			}
			switch {
			case err != nil:
				shut = err.Error()
				return
			// The group's read and search bits: a pane that holds neither can neither open its
			// own secret file nor list the directory it stands in.
			case info.Mode().Perm()&0o050 != 0o050:
				shut = info.Mode().Perm().String()
				return
			}
			select {
			case <-done:
				return
			default:
			}
		}
	})
	<-reading
	func() {
		defer close(done)
		for range 200 {
			write()
		}
	}()
	wg.Wait()

	if shut != "" {
		t.Fatalf("the pane user's group was shut out of %s while the daemon wrote it again (%s), want 02750 at every moment of the write", dir, shut)
	}
}
