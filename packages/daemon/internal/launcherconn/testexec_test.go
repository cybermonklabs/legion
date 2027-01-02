package launcherconn

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestExec refuses on a link whose launcher did not say ExecsTests, or that was accepted without
// actor frames, and writes nothing there; on a link with both it sends launcher_test_exec and
// returns the launcher's answer of its ID. An answer on a link that sent none ends the link.
func TestTestExecOnlyOnALinkWhoseLauncherExecsTests(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	request := shimwire.LauncherTestExec{Argv: []string{"cat", "/proc/1/status"}, TimeoutMs: 1000}
	execs := shimwire.LauncherHello{Actor: true, Token: "actor-token", Sandbox: "actor-uid-1", PodUID: "actor-uid-1", LauncherID: "launcher-1", ExecsTests: true}

	for name, refused := range map[string]struct {
		hello       shimwire.LauncherHello
		actorFrames bool
	}{
		"a launcher built without testhooks": {shimwire.LauncherHello{Actor: true, Token: "actor-token", Sandbox: "actor-uid-0", PodUID: "actor-uid-0", LauncherID: "launcher-0"}, true},
		"a link without actor frames":        {execs, false},
	} {
		link, end := serveLinkOf(t, NewLinks(), refused.hello, refused.actorFrames)
		if _, err := link.TestExec(ctx, request); !errors.Is(err, ErrNoTestExec) {
			t.Fatalf("%s: TestExec = %v, want ErrNoTestExec", name, err)
		}
		end.quiet(300*time.Millisecond, name)
	}

	link, end := serveLinkOf(t, NewLinks(), execs, true)
	type ran struct {
		result shimwire.LauncherTestExecResult
		err    error
	}
	answered := make(chan ran, 1)
	go func() {
		result, err := link.TestExec(ctx, request)
		answered <- ran{result, err}
	}()
	sent, ok := end.next(10*time.Second, "the exec request").(shimwire.LauncherTestExec)
	if !ok || sent.ID == "" || sent.TimeoutMs != 1000 || len(sent.Argv) != 2 {
		t.Fatalf("the daemon wrote %#v, want launcher_test_exec with an id and the request's command", sent)
	}
	end.write(shimwire.LauncherTestExecResult{ID: "another", ExitCode: 9})
	end.write(shimwire.LauncherTestExecResult{ID: sent.ID, ExitCode: 0, Ended: "exit status 0", Stdout: []byte("Name:\tlauncher\n"), Stderr: []byte("warn\n")})
	got := <-answered
	if got.err != nil || got.result.ExitCode != 0 || string(got.result.Stdout) != "Name:\tlauncher\n" || string(got.result.Stderr) != "warn\n" {
		t.Fatalf("TestExec = %+v, %v, want the launcher's answer of its id", got.result, got.err)
	}

	links := NewLinks()
	_, other := serveLink(t, links, "actor-uid-2", "actor-uid-2", true)
	other.write(shimwire.LauncherTestExecResult{ID: "x1"})
	other.ended("a test exec answer from a launcher that runs none")
	if links.Link("actor-uid-2", "actor-uid-2") != nil {
		t.Fatal("Links still holds the ended link")
	}
}
