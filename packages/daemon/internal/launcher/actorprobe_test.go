package launcher

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const aProbeImage = `#!/bin/sh
echo "args: $*"
echo "run: $LEGION_IMAGE_PROBE_RUN"
echo "cwd: $(pwd)"
echo "from stderr" >&2
exit 3
`

// An actor's launcher says in its hello that it runs the image probe, and answers
// launcher_probe_image with its own executable's `probe-image` run: the frame's arguments and
// `--role-namespaces` of a directory of its own, the frame's variables, a working directory of its
// own, and the run's exit and output, stdout and stderr together. A run whose output passes the
// bound answers the bound's first bytes and Cut.
func TestAnActorsLauncherRunsTheImageProbeTheDaemonAsksFor(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, func(cfg *Config) {
		cfg.launcherExecutable = standInForTheLauncher(t, aProbeImage)
	})
	if hello := received(ctx, t, r.daemon.hellos, r.done, "the actor hello"); !hello.ProbesImage {
		t.Fatalf("the actor hello is %+v, want it to say that the launcher runs the image probe", hello)
	}
	link := received(ctx, t, r.daemon.links, r.done, "the actor link")
	if answer, ok := received(ctx, t, r.daemon.actor, r.done, "the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", answer)
	}
	request := shimwire.LauncherProbeImage{ID: "probe-1", Args: []string{"--daemon-api-version", "7"}, Env: []string{"LEGION_IMAGE_PROBE_RUN=boot"}, BudgetMs: 60_000}
	if err := link.writer.WriteFrame(request); err != nil {
		t.Fatal(err)
	}
	var result shimwire.LauncherProbeImageResult
	for {
		frame := received(ctx, t, r.daemon.actor, r.done, "the probe's answer")
		if answer, ok := frame.(shimwire.LauncherProbeImageResult); ok {
			result = answer
			break
		}
	}
	output := string(result.Output)
	if result.ID != "probe-1" || result.ExitCode != 3 || result.Ended != "exit status 3" || result.Cut || result.Error != "" {
		t.Fatalf("the probe's answer is %+v (output %q), want probe-1's exit 3 with its whole output", result, output)
	}
	if !strings.Contains(output, "args: probe-image --daemon-api-version 7 --role-namespaces /") || !strings.Contains(output, "run: boot\n") || !strings.Contains(output, "from stderr\n") {
		t.Fatalf("the probe's output is %q, want the frame's arguments, a role-namespaces directory, the frame's variable and its stderr", output)
	}
	cwd, _ := os.Getwd()
	if got := lineAfter(output, "cwd: "); got == "" || got == cwd {
		t.Fatalf("the probe ran in %q, want a working directory of its own, not the launcher's %q", got, cwd)
	}
	namespaces := strings.Fields(lineAfter(output, "args: "))
	if dir := namespaces[len(namespaces)-1]; dirExists(dir) {
		t.Errorf("the probe's role-namespaces directory %s outlived the probe", dir)
	}
	cancel()
	if err := <-r.done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}

func TestTheImageProbesOutputIsBoundAndSaysItWasCut(t *testing.T) {
	t.Parallel()
	output := &boundedOutput{limit: 8}
	for _, chunk := range []string{"12345", "6789", "abc"} {
		if n, err := output.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("Write(%q) = %d, %v, want all of it taken", chunk, n, err)
		}
	}
	if kept, cut := output.taken(); string(kept) != "12345678" || !cut {
		t.Fatalf("the bound kept %q, cut %t; want the first 8 bytes and cut", kept, cut)
	}
	whole := &boundedOutput{limit: 8}
	_, _ = whole.Write([]byte("12345678"))
	if kept, cut := whole.taken(); string(kept) != "12345678" || cut {
		t.Fatalf("the bound kept %q, cut %t; want all 8 bytes, not cut", kept, cut)
	}
}

func lineAfter(output, prefix string) string {
	for line := range strings.SplitSeq(output, "\n") {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return rest
		}
	}
	return ""
}

func dirExists(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}
