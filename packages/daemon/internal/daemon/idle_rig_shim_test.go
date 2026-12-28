package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	workershim "github.com/sjawhar/legion/daemon/internal/shim"
)

// The rig's role process runs the product's worker shim (shim.Run) as its stream client when its
// legion stand-in exports idleRigRealShimVariable: the shim dials the --connect its generation was
// started with, says the hello, buffers and replays its frames and redials that one address for
// ever, as a pod's does. The rig's role process is the process it wraps (idleRigShimChildVariable),
// and speaks to the daemon over the shim's stdin and stdout.
const (
	idleRigRealShimVariable  = "LEGION_IDLE_RIG_REAL_SHIM"
	idleRigShimChildVariable = "LEGION_IDLE_RIG_SHIM_CHILD"
	idleRigPlannedExit       = 3
)

func runIdleRigRealShim(rig string, argv []string) int {
	p, err := newIdleRigRoleProcess(rig, argv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "idle rig worker shim:", err)
		return 1
	}
	token, err := p.bootToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, "idle rig worker shim:", err)
		return 1
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "idle rig worker shim:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	code, err := workershim.Run(ctx, workershim.Config{
		Network: "tcp", Address: p.connect, BootToken: token,
		Argv: append([]string{self}, argv[1:]...),
		Env:  append(os.Environ(), idleRigShimChildVariable+"=1"),
		Log:  os.Stderr,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "idle rig worker shim:", err)
		return 1
	}
	return code
}

// overShim takes the stdin and stdout the worker shim wraps this process with as its stream: the
// shim said the hello and redials for it, so this process says none, and its pipes never come back.
func (p *idleRigRoleProcess) overShim() error {
	p.connMu.Lock()
	defer p.connMu.Unlock()
	if p.conn != nil || p.hungUp {
		return net.ErrClosed
	}
	p.lines = bufio.NewReader(os.Stdin)
	p.conn = idleRigShimPipes{}
	p.dialled++
	p.connChanged.Broadcast()
	return nil
}

type idleRigShimPipes struct{}

func (idleRigShimPipes) Read(b []byte) (int, error)  { return os.Stdin.Read(b) }
func (idleRigShimPipes) Write(b []byte) (int, error) { return os.Stdout.Write(b) }

func (idleRigShimPipes) Close() error {
	return errors.Join(os.Stdin.Close(), os.Stdout.Close())
}

func (idleRigShimPipes) LocalAddr() net.Addr              { return idleRigShimAddr{} }
func (idleRigShimPipes) RemoteAddr() net.Addr             { return idleRigShimAddr{} }
func (idleRigShimPipes) SetDeadline(time.Time) error      { return nil }
func (idleRigShimPipes) SetReadDeadline(time.Time) error  { return nil }
func (idleRigShimPipes) SetWriteDeadline(time.Time) error { return nil }

type idleRigShimAddr struct{}

func (idleRigShimAddr) Network() string { return "pipe" }
func (idleRigShimAddr) String() string  { return "the worker shim's stdin and stdout" }
