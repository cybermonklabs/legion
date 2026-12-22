package sandbox

import (
	"bufio"
	"context"
	"net"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestWorkspaceMoveWindowEndsOnlyAtCompletion(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	completed := make(chan error, 1)
	launchers.workspaceMove = func(ctx context.Context, issue, pod string, move func(context.Context) error) (bool, error) {
		if issue != testTree || pod != "pod" {
			t.Errorf("window identity = %s, %s", issue, pod)
		}
		err := move(ctx)
		completed <- err
		return true, err
	}
	session := launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)
	if err := writer.WriteFrame(shimwire.WorkspaceMoveWindow{Issue: testTree, UpperEntries: 10000}); err != nil {
		t.Fatal(err)
	}
	reader := shimwire.NewReader(peer)
	line, err := reader.ReadLine()
	if err != nil {
		t.Fatal(err)
	}
	frame, err := shimwire.Decode(line)
	if err != nil || frame.FrameType() != shimwire.TypeWorkspaceMove {
		t.Fatalf("grant = %v, %v", frame, err)
	}
	select {
	case err := <-completed:
		t.Fatalf("window ended before completion: %v", err)
	default:
	}
	if err := writer.WriteFrame(shimwire.WorkspaceMoved{Commit: "base", Carried: 4, Seconds: 1.25}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-completed:
		if err != nil {
			t.Fatal(err)
		}
	case <-testwait.Context(t).Done():
		t.Fatal("completion did not release the window")
	}
	// A state frame still reaches the same session after the completion.
	if err := writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 2}}); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "resumed generation", func() (bool, bool) {
		state, ok := launchers.state(workerToken, "pod")
		return ok, ok && state.Child != nil && state.Child.Generation == 2
	})
}
