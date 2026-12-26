package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The gap check INFRA-3570's owner asked for before the daemon's corrective status write goes
// (R47: Dispatch holds sole authority). These are #14007's two scenarios at the real Dispatch
// write boundary rather than in the daemon: a session that is not a person, not the project's
// controller and not the daemon tries to take a started child's work away.
//
// Each case asserts the refusal AND that the prior status is unchanged, and the permitted case
// at the end is what stops this from passing vacuously: a zero-writes or all-refused assertion
// also passes if nobody can write anything at all.
func TestOnlyAPersonOrTheControllerTakesAStartedChildsWorkAway(t *testing.T) {
	t.Parallel()
	for _, route := range childStatusRoutes {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			for _, away := range []string{"backlog", "icebox", "triage", "done"} {
				t.Run(away, func(t *testing.T) {
					rig := childStatusRigOn(t, testServerOptions{})
					parent := rig.issue(t, []string{"legion"}, "", "in_progress")
					child := rig.issue(t, []string{"legion"}, parent, "in_progress")

					// The architect session that holds the tree, and a session that holds
					// nothing: #14007's "session-architect" and "session-stranger".
					for _, writer := range []struct{ name, session string }{
						{"the managing architect's own session", childStatusArchitect},
						{"a session with no claim of the tree", "ses-stranger-of-the-tree"},
					} {
						t.Run(writer.name, func(t *testing.T) {
							credential := rig.provenSession(t, writer.session)
							response := route.write(t, rig, credential, child, away, false)
							requireRefused(t, response, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
							requireChildStatus(t, rig, child, "in_progress")
						})
					}

					// The permitted action under the right identity.
					t.Run("a person moves it", func(t *testing.T) {
						setChildStatusAsPerson(t, rig, child, away)
						requireChildStatus(t, rig, child, away)
					})
				})
			}
		})
	}
}

func requireChildStatus(t *testing.T, rig *legionStatusRig, key, want string) {
	t.Helper()
	read := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+key, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, read.Code, read.Body.String())
	}
	if got := decodeBody[model.Issue](t, read).Status; got != want {
		t.Fatalf("%s stands at %q, want %q unchanged", key, got, want)
	}
}
