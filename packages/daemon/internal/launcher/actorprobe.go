package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func (p *poolLink) probeImage(ctx context.Context, f shimwire.LauncherProbeImage) shimwire.LauncherProbeImageResult {
	refuse := func(err error) shimwire.LauncherProbeImageResult {
		return shimwire.LauncherProbeImageResult{ID: f.ID, ExitCode: -1, Error: err.Error()}
	}
	if err := f.Validate(); err != nil {
		return refuse(err)
	}
	self, err := p.cfg.ownExecutable()
	if err != nil {
		return refuse(fmt.Errorf("find the launcher's own executable: %w", err))
	}
	scratch, err := os.MkdirTemp("", "legion-probe-image-")
	if err != nil {
		return refuse(fmt.Errorf("make the probe's directory: %w", err))
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	namespaces, work := scratch+"/role-namespaces", scratch+"/work"
	for _, dir := range []string{namespaces, work} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return refuse(fmt.Errorf("make the probe's directory: %w", err))
		}
	}
	budget := time.Duration(f.BudgetMs) * time.Millisecond
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	cmd := exec.CommandContext(bounded, self, slices.Concat([]string{"probe-image"}, f.Args, []string{"--role-namespaces", namespaces})...)
	cmd.Dir = work
	cmd.Env = append(os.Environ(), f.Env...)
	output := &boundedOutput{limit: shimwire.MaxProbeImageOutputBytes}
	cmd.Stdout, cmd.Stderr = output, output
	killed := procgroup.Configure(cmd)
	err = procgroup.Run(cmd, p.guard.starter())
	result := shimwire.LauncherProbeImageResult{ID: f.ID, ExitCode: procgroup.ExitStatus(cmd.ProcessState)}
	result.Output, result.Cut = output.taken()
	var exited *exec.ExitError
	switch {
	case killed() && ctx.Err() == nil:
		result.ExitCode, result.Ended = -1, fmt.Sprintf("stopped after its budget of %s", budget)
	case ctx.Err() != nil:
		return refuse(fmt.Errorf("the launcher's connection to the daemon ended while the probe ran: %w", ctx.Err()))
	case errors.As(err, &exited):
		result.Ended = exited.String()
	case err != nil:
		return refuse(fmt.Errorf("run %s probe-image: %w", self, err))
	}
	return result
}

type boundedOutput struct {
	mu    sync.Mutex
	limit int
	kept  []byte
	cut   bool
}

func (b *boundedOutput) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	room := b.limit - len(b.kept)
	if len(data) > room {
		b.kept, b.cut = append(b.kept, data[:max(room, 0)]...), true
		return len(data), nil
	}
	b.kept = append(b.kept, data...)
	return len(data), nil
}

func (b *boundedOutput) taken() ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.kept), b.cut
}
