//go:build linux

package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnAdoptedControllerWithAnUnreapedProcessCannotWriteOrProveACredential(t *testing.T) {
	ctx := testwait.Context(t)
	gate := newMintGate(t, "first")
	f := newFakeServerRuntimeWith(t, gate.credential, nil, func(o *Options) {
		o.ControllerCredential = func(ctx context.Context, _ string) (ghconfig.Bundle, error) {
			return gate.credential(ctx, "", claim.RoleController, ghrepo.Repository{})
		}
	})
	spec := controllerSpec(t, "omp")
	dir := ghconfig.Dir(runtime.GHConfigDir(f.stateDir, spec.Claim), "acme")
	child := exec.Command("/bin/sh", "-c", "read -r released; exit 0")
	child.Dir, child.Env = f.stateDir, []string{"GH_CONFIG_DIR=" + dir}
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		_ = stdin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = child.Process.Kill()
		if err := child.Wait(); child.ProcessState == nil {
			t.Errorf("reap the controller's child: %v", err)
		}
	})
	run := f.run
	f.run = func(ctx context.Context, argv []string) (result, error) {
		if verb(argv) == "new-window" {
			return result{stdout: fmt.Sprintf("@1 %%1 %d\n", child.Process.Pid)}, nil
		}
		return run(ctx, argv)
	}
	f.readProc = os.ReadFile
	loc, err := f.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	inc, err := parseIncarnation(loc.Incarnation)
	if err != nil {
		t.Fatal(err)
	}
	adoptAfterARestart(t, f, loc)
	operations := []struct {
		name string
		run  func() error
	}{
		{name: "write", run: func() error { return f.WriteSlotCredential(ctx, spec.Claim) }},
		{name: "proof", run: func() error { return f.SlotHoldsCredential(ctx, spec.Claim, spec.Role) }},
	}
	for _, operation := range operations {
		if err := operation.run(); err != nil {
			t.Fatalf("the live controller's %s = %v", operation.name, err)
		}
	}
	gate.hold()
	answered := make(chan error, 1)
	go func() { answered <- f.SlotHoldsCredential(ctx, spec.Claim, spec.Role) }()
	testwait.Receive(t, "the live controller's proof to mint", gate.minting)
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	statPath := fmt.Sprintf("/proc/%d/stat", child.Process.Pid)
	// Only cleanup calls Wait, so the exited child keeps its pid through every slot operation.
	ticks := testwait.Until(t, "the controller's child to exit without being reaped", func() (uint64, bool) {
		stat, err := os.ReadFile(statPath)
		if err != nil {
			t.Fatal(err)
		}
		ticks, state, err := parseProcStatStartTicks(string(stat))
		if err != nil {
			t.Fatal(err)
		}
		return ticks, state == "Z"
	})
	if ticks != inc.ticks {
		t.Fatalf("the unreaped child's start ticks = %d, want its recorded %d", ticks, inc.ticks)
	}
	// Probe and spawn read identity through startTicks, which still finds the exited child alive.
	if shared, alive, err := f.startTicks(child.Process.Pid); err != nil || !alive || shared != inc.ticks {
		t.Fatalf("startTicks on the unreaped child = (%d, %t, %v), want (%d, true, nil)", shared, alive, err, inc.ticks)
	}
	gate.release()
	if err := testwait.Receive(t, "the proof after the controller exited during its mint", answered); !errors.Is(err, runtime.ErrSlotCredentialPending) || errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Fatalf("an exited controller proved its credential after minting: %v", err)
	}
	for _, operation := range operations {
		if err := operation.run(); !errors.Is(err, runtime.ErrSlotCredentialPending) || errors.Is(err, runtime.ErrAwaitsPodUpdate) {
			t.Fatalf("the unreaped controller's %s = %v, want pending", operation.name, err)
		}
	}
}
