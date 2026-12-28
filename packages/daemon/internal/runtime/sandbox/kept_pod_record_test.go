package sandbox

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func keptPodStore(t *testing.T) *store.Store {
	t.Helper()
	st := migratedStore(t)
	if _, err := st.Pool().Exec(context.Background(), `insert into issues
		(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1)`, testTree); err != nil {
		t.Fatalf("record %s: %v", testTree, err)
	}
	return st
}

func TestAReleasedPodStartsAgainWithTheSameSandboxVolume(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
	spec := workerSpec(t)
	first := g.spawn(spec)
	s := g.sandbox(first.Sandbox.Name)
	if s == nil || !ownsKeptVolume(s) {
		t.Fatalf("the issue's Sandbox = %+v, want one that owns the kept volume, or this case proves nothing", s)
	}

	g.connectEveryRole(first.Sandbox.Name)
	if _, err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &first}, stillDue); err != nil {
		t.Fatalf("ReplacePod: %v", err)
	}
	next := g.relaunchOnNewPod(first, &spec)
	if kept := g.sandbox(next.Sandbox.Name); kept == nil || kept.UID != s.UID || !ownsKeptVolume(kept) {
		t.Fatalf("after release the issue's Sandbox is %+v, want %s with its kept volume", kept, s.UID)
	}
}
