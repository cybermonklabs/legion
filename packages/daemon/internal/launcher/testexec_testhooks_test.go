//go:build testhooks

package launcher

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestATesthooksActorLauncherRunsTheCommandTheDaemonSendsAndBoundsEachStream(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, nil)
	if hello := received(ctx, t, r.daemon.hellos, r.done, "the actor hello"); !hello.ExecsTests {
		t.Fatalf("the actor hello is %+v, want it to say that the launcher runs launcher_test_exec", hello)
	}
	link := received(ctx, t, r.daemon.links, r.done, "the actor link")
	if answer, ok := received(ctx, t, r.daemon.actor, r.done, "the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", answer)
	}
	dir := t.TempDir()
	result := testExecAnswer(ctx, t, r, link, shimwire.LauncherTestExec{
		ID: "exec-1", Argv: []string{"sh", "-c", "printf 'out in '; pwd; printf 'err\\n' >&2; exit 4"}, Dir: dir, TimeoutMs: 60_000,
	})
	if result.ID != "exec-1" || result.ExitCode != 4 || result.Ended != "exit status 4" || result.Error != "" ||
		string(result.Stdout) != "out in "+dir+"\n" || string(result.Stderr) != "err\n" || result.StdoutCut || result.StderrCut {
		t.Fatalf("the answer is %+v (stdout %q, stderr %q), want exec-1's exit 4 with its stdout in %s and its stderr apart", result, result.Stdout, result.Stderr, dir)
	}
	over := shimwire.MaxTestExecStreamBytes + 4096
	big := testExecAnswer(ctx, t, r, link, shimwire.LauncherTestExec{
		ID: "exec-2", Argv: []string{"sh", "-c", "head -c " + strconv.Itoa(over) + " /dev/zero | tr '\\0' o; head -c " + strconv.Itoa(over) + " /dev/zero | tr '\\0' e >&2"}, TimeoutMs: 60_000,
	})
	if big.ExitCode != 0 || big.Error != "" || len(big.Stdout) != shimwire.MaxTestExecStreamBytes || !big.StdoutCut ||
		len(big.Stderr) != shimwire.MaxTestExecStreamBytes || !big.StderrCut || strings.Trim(string(big.Stdout), "o") != "" || strings.Trim(string(big.Stderr), "e") != "" {
		t.Fatalf("the answer of a command that wrote %d bytes to each stream is exit %d, error %q, %d bytes of stdout (cut %t), %d of stderr (cut %t); want %d of each, cut",
			over, big.ExitCode, big.Error, len(big.Stdout), big.StdoutCut, len(big.Stderr), big.StderrCut, shimwire.MaxTestExecStreamBytes)
	}
	cancel()
	if err := <-r.done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}
