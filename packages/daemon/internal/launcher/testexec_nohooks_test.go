//go:build !testhooks

package launcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestANormalActorLauncherSaysItRunsNoTestExecAndRunsNone(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, nil)
	if hello := received(ctx, t, r.daemon.hellos, r.done, "the actor hello"); hello.ExecsTests {
		t.Fatalf("the actor hello of a build without testhooks is %+v, want it to say nothing of launcher_test_exec", hello)
	}
	link := received(ctx, t, r.daemon.links, r.done, "the actor link")
	if answer, ok := received(ctx, t, r.daemon.actor, r.done, "the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", answer)
	}
	ran := filepath.Join(t.TempDir(), "ran")
	result := testExecAnswer(ctx, t, r, link, shimwire.LauncherTestExec{ID: "exec-1", Argv: []string{"touch", ran}, TimeoutMs: 60_000})
	if result.ExitCode != -1 || !strings.Contains(result.Error, "testhooks") || len(result.Stdout) != 0 || len(result.Stderr) != 0 {
		t.Fatalf("the answer is %+v, want a refusal naming the testhooks tag", result)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatalf("a launcher without testhooks ran the command: %s exists", ran)
	}
	cancel()
	if err := <-r.done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}
