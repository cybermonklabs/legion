package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type taskLoginRuntime struct {
	*fake.Runtime
	login privacy.Login
}

func (r *taskLoginRuntime) PodSessionLogin(loc runtime.SandboxLocator) privacy.Login {
	if loc.Name != "issue" || loc.PodUID != "current-pod" {
		return privacy.LoginUnknown
	}
	return r.login
}

func TestTaskDeliveryRequiresTheActualPodsLogin(t *testing.T) {
	t.Parallel()
	for _, state := range []dispatch.PrivacyState{dispatch.PrivacyPublic, dispatch.PrivacyPrivate} {
		t.Run(string(state), func(t *testing.T) {
			gate := privacy.New("ACME", privacyStateReader(func(context.Context, string) (dispatch.Privacy, error) {
				return dispatch.Privacy{Project: "ACME", State: state}, nil
			}), privacy.Options{PrivateLoginConfigured: true})
			rt := &taskLoginRuntime{Runtime: fake.NewRuntime()}
			hold := privacyTaskHold(gate, rt)
			for _, login := range []privacy.Login{privacy.LoginUnknown, privacy.LoginNone, privacy.LoginPublic, privacy.LoginPrivate} {
				rt.login = login
				c := supervise.Claim{Locator: &runtime.Locator{Runtime: runtime.RuntimeSandbox, Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "issue", PodUID: "current-pod"}}}
				wantHeld := login != privacy.LoginPublic
				if state == dispatch.PrivacyPrivate {
					wantHeld = login != privacy.LoginPrivate
				}
				if got := hold(t.Context(), c); (got != "") != wantHeld {
					t.Errorf("%s task on %s login: hold %q, want held %v", state, login, got, wantHeld)
				}
				c.Locator.Sandbox.PodUID = "replaced-pod"
				if got := hold(t.Context(), c); got == "" {
					t.Error("a stale locator authorized a new task")
				}
			}
			for _, loc := range []*runtime.Locator{nil, {Runtime: runtime.RuntimeSandbox}, {Runtime: runtime.RuntimeTmux}} {
				got := hold(t.Context(), supervise.Claim{Locator: loc})
				if state == dispatch.PrivacyPrivate && got == "" {
					t.Errorf("private task with locator %+v was authorized", loc)
				}
			}
			missingReader := privacyTaskHold(gate, fake.NewRuntime())
			if got := missingReader(t.Context(), supervise.Claim{Locator: &runtime.Locator{Runtime: runtime.RuntimeSandbox, Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "issue", PodUID: "current-pod"}}}); got == "" {
				t.Error("a Sandbox runtime without actual-login data authorized a task")
			}
		})
	}
}
