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
// Each case asserts the refusal, its reason, and that the prior status is unchanged. Two
// permitted cases stop it passing vacuously, for two different reasons: a person's move, because
// an all-refused assertion also passes if nobody can write anything at all; and the published
// architect's own move, because the refusals alone cannot tell a published architect from an
// absent one.
func TestAStartedChildsWorkIsTakenAwayOnlyByAPersonOrTheController(t *testing.T) {
	t.Parallel()
	for _, route := range childStatusRoutes {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			for _, away := range []string{"backlog", "icebox", "triage", "done"} {
				t.Run(away, func(t *testing.T) {
					rig := childStatusRigOn(t, testServerOptions{})
					parent := rig.issue(t, []string{"legion"}, "", "in_progress")
					child := rig.issue(t, []string{"legion"}, parent, "in_progress")
					// Without this the architect writer is the stranger writer under a
					// false label: no role holder is published, so before.architect is
					// false and the write never reaches the architect branch of
					// authorizeChildStatus.
					rig.publishRoles(t, parent, architectOf(childStatusArchitect))

					// The architect session that holds the tree, and a session that holds
					// nothing: #14007's "session-architect" and "session-stranger".
					for _, writer := range []struct{ name, session string }{
						{"the managing architect's own session", childStatusArchitect},
						{"a session with no claim of the tree", "ses-stranger-of-the-tree"},
					} {
						t.Run(writer.name, func(t *testing.T) {
							credential := rig.provenSession(t, writer.session)
							response := route.write(t, rig, credential, child, away, false)
							// The code alone would also be satisfied by a refusal for
							// another reason, so check the reason the server gives.
							requireRefusedNaming(t, writer.name, response, http.StatusForbidden,
								"STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
							requireChildStatus(t, rig, child, "in_progress")
						})
					}

					// The person's permitted move, which varies with the status and so
					// belongs in this loop: without it, an all-refused assertion would
					// pass even if nobody could write anything at all.
					t.Run("a person moves it", func(t *testing.T) {
						setChildStatusAsPerson(t, rig, child, away)
						requireChildStatus(t, rig, child, away)
					})
				})
			}

			// The published architect's own permitted action, once per route rather than
			// per status because it does not vary with the status: proof that the role
			// holder above is really published. Line 159 of issue_status_rights.go refuses
			// every status other than todo BEFORE the architect branch at 162, so a
			// published architect is refused the four statuses exactly as a stranger is,
			// and the refusals alone cannot tell a published architect from an absent one.
			// Setting an unstarted child to todo reaches the architect branch and is
			// allowed only while the publication stands.
			t.Run("the published architect can still start an unstarted child", func(t *testing.T) {
				rig := childStatusRigOn(t, testServerOptions{})
				parent := rig.issue(t, []string{"legion"}, "", "in_progress")
				rig.publishRoles(t, parent, architectOf(childStatusArchitect))
				unstarted := rig.issue(t, []string{"legion"}, parent, "")
				credential := rig.provenSession(t, childStatusArchitect)
				requireTaken(t, "the published architect sets an unstarted child to todo",
					route.write(t, rig, credential, unstarted, "todo", false), http.StatusOK)
				requireChildStatus(t, rig, unstarted, "todo")
			})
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
