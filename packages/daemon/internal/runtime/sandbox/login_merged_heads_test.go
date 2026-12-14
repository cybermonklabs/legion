package sandbox

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestLoginDrainHoldsOnAnUnreadMergedHeadRecord(t *testing.T) {
	t.Parallel()
	for _, closing := range []bool{false, true} {
		name := "publicDoesNotReadTheRecord"
		if closing {
			name = "unreadRecordKeepsTheWorkspace"
		}
		t.Run(name, func(t *testing.T) {
			reader := &placementStateReader{state: dispatch.Privacy{State: dispatch.PrivacyPublic}}
			gate := privacy.New(testProject, reader, privacy.Options{PrivateLoginConfigured: true})
			gate.Refresh(t.Context())
			g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Count: 1, AllHeads: true}), withOptions(func(o *Options) { o.Privacy = gate }))
			loc := g.spawn(workerSpec(t))
			g.suspendDelay.Store(int64(time.Hour))
			s, err := g.r.readSandbox(g.ctx, loc.Sandbox.Name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.r.suspend(g.ctx, s); err != nil {
				t.Fatal(err)
			}
			failed := errors.New("merged head record unavailable")
			g.store.mu.Lock()
			g.store.mergedErr = failed
			g.store.mu.Unlock()
			if closing {
				since := time.Now().UTC()
				reader.mu.Lock()
				reader.state = dispatch.Privacy{State: dispatch.PrivacyClosing, ClosingSince: &since}
				reader.mu.Unlock()
				gate.Refresh(g.ctx)
			}
			err = g.r.DrainPlacement(g.ctx)
			if errors.Is(err, failed) != closing || err != nil && !closing {
				t.Fatalf("closing=%t: drain = %v", closing, err)
			}
			g.store.mu.Lock()
			reads := len(g.store.mergedReads)
			g.store.mu.Unlock()
			wantReads := 0
			if closing {
				wantReads = 1
			}
			if reads != wantReads {
				t.Fatalf("merged-head reads = %d, want %d", reads, wantReads)
			}
			if frames := g.workspaceReadsSent(); len(frames) != 0 {
				t.Fatalf("an unread transition record reached the workspace: %+v", frames)
			}
			if g.sandbox(loc.Sandbox.Name) == nil {
				t.Fatal("drain deleted the held workspace")
			}
		})
	}
}
