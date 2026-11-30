package stream

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// Under a pane user every pane's shim dials the worker stream as that user, so the listener
// gives its unix socket that user's group and 0660 right after the bind (the table of decision
// D14). The socket the kernel makes belongs to the daemon's own group, which no pane is in.
func TestTheListenerGivesItsSocketToTheGroup(t *testing.T) {
	path := shortSocketPath(t)
	// The account stands for the operator's pane user. Its group is this process's own, since a
	// process may give a file away only to a group it is itself in, and this pod has one user.
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := Listen(ctx, "unix://"+path, defaultResolver().resolve,
		Options{RPCTimeout: time.Second, Modes: paneuser.ModesFor(account)}); err != nil {
		t.Fatalf("Listen under a pane user: %v", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("stat the socket: %v", err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	if mode := stat.Mode & 0o7777; mode != 0o660 {
		t.Errorf("the socket is %04o, want 0660", mode)
	}
	if int(stat.Gid) != account.GID {
		t.Errorf("the socket belongs to group %d, want the pane user's own group %d", stat.Gid, account.GID)
	}
}
