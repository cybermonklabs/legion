package daemon

import (
	"net/http"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// An HTTPS request's source address is the egress gateway, not an actor.
// Resolve the role launch's token, then require the same authenticated stream
// generation and the actor locator the daemon has durably assigned to it.
func callerActorOf(s *supervision) func(*http.Request) (runtime.CallerPod, bool) {
	if s.cfg.Runtime.Name != runtime.RuntimeActors {
		return nil
	}
	return func(r *http.Request) (runtime.CallerPod, bool) {
		if r.TLS == nil {
			return runtime.CallerPod{}, false
		}
		auth := r.Header.Values("Authorization")
		if len(auth) != 1 {
			return runtime.CallerPod{}, false
		}
		bearer, ok := strings.CutPrefix(auth[0], "Bearer ")
		if !ok || bearer == "" {
			return runtime.CallerPod{}, false
		}
		launch, ok, err := s.tokens.Resolve(r.Context(), bearer)
		if err != nil || !ok || launch.Stale || !s.stream.HasGeneration(launch.Claim, launch.Generation) {
			return runtime.CallerPod{}, false
		}
		c, ok, err := s.supervisor.ClaimOfProject(r.Context(), launch.Claim)
		if err != nil || !ok || c.Generation != launch.Generation || c.Locator == nil || c.Locator.Actor == nil ||
			c.Locator.Actor.RoleGeneration != launch.Generation {
			return runtime.CallerPod{}, false
		}
		return runtime.CallerPod{UID: c.Locator.Actor.UID, Issue: c.Issue, Controller: launch.Claim.IsController()}, true
	}
}
