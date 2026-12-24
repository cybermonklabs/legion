package launcher

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func (m *manager) runActorImageProbe(ctx context.Context, req shimwire.LauncherProbe) shimwire.LauncherProbeResult {
	out := shimwire.LauncherProbeResult{ID: req.ID}
	if !m.cfg.Actor || req.ID == "" || req.DaemonAPIVersion < 1 {
		out.Error = "image probe requires an actor, a request ID and a positive API version"
		return out
	}
	m.mu.Lock()
	busy := m.child != nil || m.freezeRequested
	m.mu.Unlock()
	if busy {
		out.Error = "image probe cannot run beside an active or frozen role"
		return out
	}
	self, err := os.Executable()
	if err != nil {
		out.Error = "cannot locate the actor image's Legion binary"
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "probe-image", "--daemon-api-version", strconv.Itoa(req.DaemonAPIVersion),
		"--plugin-root", PiLegionRoot, "--envoy-plugin-root", "/opt/legion/pi-envoy", "--probe-budget", "20s")
	cmd.Env = mergeEnv(os.Environ(), []string{bootprobe.ImageProbeRunVariable + "=" + bootprobe.ImageProbeRunBoot})
	cmd.Dir = m.cfg.Workspace
	stdout, stderr := newAnswerBuffer(32<<10), newAnswerBuffer(8<<10)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if _, err := m.guard.start(cmd); err != nil {
		out.Error = "cannot start the fixed image probe"
		return out
	}
	err = cmd.Wait()
	m.guard.done(cmd.Process.Pid)
	if err != nil {
		out.Error = fmt.Sprintf("fixed image probe did not complete: %v", err)
		return out
	}
	if stdout.over() || stderr.over() {
		out.Error = "fixed image probe exceeded its output budget"
		return out
	}
	out.Output = stdout.buf.String()
	return out
}
