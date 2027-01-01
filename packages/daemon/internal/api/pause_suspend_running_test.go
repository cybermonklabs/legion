package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
)

type sandboxesStandIn struct {
	mu                     sync.Mutex
	suspends, restores     []int64
	suspendErr, restoreErr error
}

func (s *sandboxesStandIn) SuspendProject(_ context.Context, pause int64) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.suspends = append(s.suspends, pause)
	return []string{"legion-legion-legion-209"}, s.suspendErr
}

func (s *sandboxesStandIn) RestoreProject(_ context.Context, pause int64) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restores = append(s.restores, pause)
	return []string{"legion-legion-legion-209"}, s.restoreErr
}

func (s *sandboxesStandIn) calls() (suspends, restores []int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.suspends), slices.Clone(s.restores)
}

func (s *sandboxesStandIn) fail(suspend, restore error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.suspendErr, s.restoreErr = suspend, restore
}

func (h *settingsPauseHarness) withSandboxes() *sandboxesStandIn {
	sandboxes := &sandboxesStandIn{}
	h.svc.SetSandboxes(sandboxes)
	return sandboxes
}

func TestPauseSuspendingTheProjectsRunningSandboxes(t *testing.T) {
	t.Parallel()
	operator := PauseActorView{Kind: "operator"}
	const reason = "an agent sends to a broken Envoy hub"
	suspending := map[string]any{"reason": reason, "suspendRunning": true}

	t.Run("suspendRunning suspends the project's running Sandboxes for the pause, and its resume restores them", func(t *testing.T) {
		h := newSettingsPauseHarness(t)
		sandboxes := h.withSandboxes()
		began := beganPause(t, h.pauseOK(controllerPauseRoute, suspending, tokenHeader(settingsToken)))
		if began.ID == 0 || began.By != operator || began.Reason != reason || began.EndedAt != nil {
			t.Fatalf("the pause = %+v, want an open pause by the operator for %q", began, reason)
		}
		suspends, restores := sandboxes.calls()
		if !slices.Equal(suspends, []int64{began.ID}) || len(restores) != 0 {
			t.Fatalf("the pause asked the runtime to suspend for %v and restore for %v, want one suspension for pause %d", suspends, restores, began.ID)
		}
		if !h.svc.HoldsSandboxes() {
			t.Fatal("the pause that suspended the Sandboxes does not hold them")
		}
		var resumed ProjectResumeResponse
		decodeInto(t, h.pauseOK(controllerResumeRoute, "{}", tokenHeader(settingsToken)), &resumed)
		if resumed.Pause.ID != began.ID {
			t.Fatalf("the resume ended %+v, want pause %d", resumed.Pause, began.ID)
		}
		if _, restores := sandboxes.calls(); !slices.Equal(restores, []int64{began.ID}) {
			t.Fatalf("the resume asked the runtime to restore for %v, want once for pause %d", restores, began.ID)
		}
		if _, open := h.svc.Paused(); open || h.svc.HoldsSandboxes() {
			t.Fatalf("after the resume the project is paused %t and its Sandboxes held %t, want neither", open, h.svc.HoldsSandboxes())
		}
	})

	t.Run("the controller's grant suspends running too", func(t *testing.T) {
		h := newSettingsPauseHarness(t)
		sandboxes := h.withSandboxes()
		grant := h.controllerSession()
		began := beganPause(t, h.pauseOK(controllerPauseRoute, ProjectPauseRequest{GrantID: grant, Reason: reason, SuspendRunning: true}, nil))
		if suspends, _ := sandboxes.calls(); !slices.Equal(suspends, []int64{began.ID}) {
			t.Fatalf("the controller's pause asked the runtime to suspend for %v, want once for pause %d", suspends, began.ID)
		}
	})

	for name, body := range map[string]any{
		"a body without suspendRunning":        map[string]any{"reason": reason},
		"a body whose suspendRunning is false": map[string]any{"reason": reason, "suspendRunning": false},
	} {
		t.Run(name+" suspends nothing", func(t *testing.T) {
			h := newSettingsPauseHarness(t)
			sandboxes := h.withSandboxes()
			began := beganPause(t, h.pauseOK(controllerPauseRoute, body, tokenHeader(settingsToken)))
			h.wantStillPaused("the pause", began.ID)
			if h.svc.HoldsSandboxes() {
				t.Fatal("the pause without suspendRunning holds the Sandboxes")
			}
			h.pauseOK(controllerResumeRoute, "{}", tokenHeader(settingsToken))
			if suspends, restores := sandboxes.calls(); len(suspends)+len(restores) != 0 {
				t.Fatalf("the pause and its resume asked the runtime to suspend for %v and restore for %v, want neither", suspends, restores)
			}
		})
	}

	t.Run("a suspension or a restore that fails answers 502 with the pause, which stands", func(t *testing.T) {
		h := newSettingsPauseHarness(t)
		sandboxes := h.withSandboxes()
		sandboxes.fail(errors.New("suspend Sandbox legion-legion-legion-209: the API server refused the patch"), nil)
		failure := h.pauseRefused(controllerPauseRoute, suspending, tokenHeader(settingsToken), http.StatusBadGateway, "SANDBOXES_NOT_SUSPENDED")
		if failure.Pause == nil || failure.Pause.ID == 0 || failure.Pause.EndedAt != nil || failure.Pause.By != operator {
			t.Fatalf("the failed suspension answered %+v, want the open pause by the operator", failure)
		}
		if !strings.Contains(failure.Error, "legion-legion-legion-209") {
			t.Fatalf("the failed suspension answered %q, which does not name the Sandbox whose patch failed", failure.Error)
		}
		h.wantStillPaused("the failed suspension", failure.Pause.ID)

		sandboxes.fail(nil, errors.New("set Sandbox legion-legion-legion-209 running: the API server refused the patch"))
		restore := h.pauseRefused(controllerResumeRoute, "{}", tokenHeader(settingsToken), http.StatusBadGateway, "SANDBOXES_NOT_RESTORED")
		if restore.Pause == nil || restore.Pause.ID != failure.Pause.ID || restore.Pause.EndedAt != nil {
			t.Fatalf("the failed restore answered %+v, want pause %d, open", restore, failure.Pause.ID)
		}
		h.wantStillPaused("the failed restore", failure.Pause.ID)

		sandboxes.fail(nil, nil)
		h.pauseOK(controllerResumeRoute, "{}", tokenHeader(settingsToken))
		if _, open := h.svc.Paused(); open {
			t.Fatal("the retried resume left the project paused")
		}
		if _, restores := sandboxes.calls(); !slices.Equal(restores, []int64{failure.Pause.ID, failure.Pause.ID}) {
			t.Fatalf("the runtime was asked to restore for %v, want the failed restore and its retry, both for pause %d", restores, failure.Pause.ID)
		}
	})
}
