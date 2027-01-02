package launcher

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

// defaultCodegraphBase is where packages/daemon/docker/worker.Dockerfile installs codegraph-base. The package's
// TestMain points it at a path that cannot exist, so that no test that runs the launcher starts the gc loop of the pod
// that runs the tests; a test that wants a start sets Config.codegraphBase.
var defaultCodegraphBase = "/opt/codegraph/bin/codegraph-base"

// codegraphLoopBound bounds the one start of the loop: gc-loop --ensure returns as soon as the loop is started.
const codegraphLoopBound = time.Minute

// startCodegraphGcLoop starts the pod store's CodeGraph gc loop once, when the launcher starts, outside every role. It
// runs `codegraph-base gc-loop --ensure` (docker/codegraph/base/lib/gc.mjs), which makes the store directory if it is
// absent and starts the loop, in a session of its own, unless one runs. The image's codegraph starts the loop on each
// command too, and so does the pod step, but a loop that a role command starts ends with that command's role-init
// (endRoleProcesses), and a pod whose agent runs no codegraph command would have none. After each pass the loop writes
// the pod's census line (INFRA-6812: c-r10-count, c-r19) to the error output of its /proc/1, here the launcher, whose
// error output is the container log. One idle loop costs one Node process. The launcher logs one line: what
// codegraph-base answered, or why it did not run. The channel closes once the start has ended.
func startCodegraphGcLoop(ctx context.Context, cfg Config, guard *pidGuard, logf func(string, ...any)) <-chan struct{} {
	done := make(chan struct{})
	base := cmp.Or(cfg.codegraphBase, defaultCodegraphBase)
	go func() {
		defer close(done)
		if _, err := os.Stat(base); err != nil {
			logf("launcher: codegraph gc loop: off reason=%v", err)
			return
		}
		ctx, cancel := context.WithTimeout(ctx, codegraphLoopBound)
		defer cancel()
		cmd := exec.CommandContext(ctx, base, "gc-loop", "--ensure")
		var answer strings.Builder
		cmd.Stdout = &answer
		cmd.Stderr = &answer
		// The loop it starts holds neither output (it starts with its standard streams on /dev/null); this bounds the
		// wait for them all the same.
		cmd.WaitDelay = 5 * time.Second
		stop, err := guard.starter()(cmd)
		if err != nil {
			logf("launcher: codegraph gc loop: did not start %s: %v", base, err)
			return
		}
		err = cmd.Wait()
		stop()
		said := strings.TrimSpace(answer.String())
		if err != nil {
			logf("launcher: codegraph gc loop: %s gc-loop --ensure failed: %v: %s", base, err, said)
			return
		}
		logf("launcher: codegraph gc loop: %s", said)
	}()
	return done
}
