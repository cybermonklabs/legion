package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

// PHASE 1 MEASUREMENT for INFRA-3570's route retirement. The daemon's release_children and
// rerun_child are going away, and their replacement is a status write the caller makes in
// Dispatch under its own authority. This asks what that boundary actually does with the two
// actions the retirement moves there, each driven three ways: with the authority the action
// needs, with one it does not have, and twice over as a caller retries after a lost reply.
//
// It drives the real write boundary rather than a fixture, and every permitted case is paired
// with a refused one so that no assertion passes because nobody could write anything at all.
//
//	DISPATCH_TEST_DATABASE_URL=... go test -v \
//	  -run TestWhatTheDispatchBoundaryDoesWithTheRetiredChildActions ./internal/dispatch/api/

const strangerOfTheTree = "ses-stranger-of-the-tree"

// releaseWrite is the replacement for release_children: one status write of one child to todo.
func releaseWrite(t *testing.T, rig *legionStatusRig, as legionCredential, key string) *httptest.ResponseRecorder {
	t.Helper()
	return as.send(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "todo"})
}

// retryWrite sends the marked write twice over with one write_id and one expected sequence, the
// way a caller retries a request whose reply it never saw.
func retryWrite(t *testing.T, rig *legionStatusRig, as legionCredential, key, status, writeID string,
	sequence int) *httptest.ResponseRecorder {
	t.Helper()
	return as.send(t, http.MethodPost, "/api/v1/issues/"+key+"/status-writes", map[string]any{
		"status": status, "write_id": writeID, "expected_sequence": sequence,
	})
}

func eventsOn(t *testing.T, rig *legionStatusRig, key string) int {
	t.Helper()
	return childStatusSnapshotOf(t, rig, key)[0].events
}

func TestWhatTheDispatchBoundaryDoesWithTheRetiredChildActions(t *testing.T) {
	t.Parallel()

	t.Run("the permitted release, which replaces release_children", func(t *testing.T) {
		t.Parallel()

		t.Run("the original authority releases the intended child and no sibling", func(t *testing.T) {
			t.Parallel()
			rig := childStatusRigOn(t, testServerOptions{})
			parent := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, parent, architectOf(childStatusArchitect))
			intended := rig.issue(t, []string{"legion"}, parent, "backlog")
			sibling := rig.issue(t, []string{"legion"}, parent, "backlog")
			before := childStatusSnapshotOf(t, rig, sibling)

			requireTaken(t, "the managing architect releases the intended child",
				releaseWrite(t, rig, rig.provenSession(t, childStatusArchitect), intended), http.StatusOK)
			requireChildStatus(t, rig, intended, "todo")
			requireChildStatusUnchanged(t, rig, before, sibling)
			t.Logf("the intended child %s stands at todo and the sibling %s is untouched, rows and events alike", intended, sibling)
		})
		// The request the released v35.2.2 `dispatch issue-update --issue <KEY> --status todo`
		// actually sends, captured by running that command's own code against a recording
		// fetch: the GET it reads with, and the PATCH it writes with, body and all. The
		// release's command carries an actor block naming its own session, which the simpler
		// body above does not, so this is what decides whether the released command works
		// rather than whether a hand-written write does.
		t.Run("the released command's own request, as that command sends it", func(t *testing.T) {
			t.Parallel()
			rig := childStatusRigOn(t, testServerOptions{})
			parent := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, parent, architectOf(childStatusArchitect))
			unstarted := rig.issue(t, []string{"legion"}, parent, "backlog")
			started := rig.issue(t, []string{"legion"}, parent, "todo")
			setChildStatusAsPerson(t, rig, started, "backlog")
			architect := rig.provenSession(t, childStatusArchitect)

			// What the released command sends, verbatim.
			sent := func(key string) map[string]any {
				return map[string]any{"status": "todo", "actor": map[string]any{
					"kind": "session", "id": childStatusArchitect,
					"origin": map[string]any{"cwd": "/home/legion", "machine": "legion-pod", "host": "omp"},
				}}
			}
			read := architect.send(t, http.MethodGet, "/api/v1/issues/"+unstarted+"?referenced_by_count=none", nil)
			if read.Code != http.StatusOK {
				t.Fatalf("the released command's read of %s answered %d: %s", unstarted, read.Code, read.Body.String())
			}
			written := architect.send(t, http.MethodPatch, "/api/v1/issues/"+unstarted, sent(unstarted))
			if written.Code != http.StatusOK {
				t.Fatalf("the released command's own write of %s answered %d: %s; the command as shipped does not work here",
					unstarted, written.Code, written.Body.String())
			}
			requireChildStatus(t, rig, unstarted, "todo")
			t.Logf("the released command's own request took: %s stands at todo", unstarted)

			// The same command, same body, on a child that ran and was parked: the case the
			// child message must not send an operator to.
			before := childStatusSnapshotOf(t, rig, started)
			refused := architect.send(t, http.MethodPatch, "/api/v1/issues/"+started, sent(started))
			if refused.Code == http.StatusOK {
				t.Errorf("DEFECT: the released command resumed the parked %s, which R35 gives to a person or the controller", started)
				return
			}
			requireChildStatusUnchanged(t, rig, before, started)
			t.Logf("the same command on the parked %s is refused and changes nothing: %s", started, refused.Body.String())
		})


		t.Run("an authority the action does not have is refused and changes nothing", func(t *testing.T) {
			t.Parallel()
			rig := childStatusRigOn(t, testServerOptions{})
			parent := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, parent, architectOf(childStatusArchitect))
			child := rig.issue(t, []string{"legion"}, parent, "backlog")

			for _, wrong := range []struct{ name, session string }{
				{"a session holding no claim of the tree", strangerOfTheTree},
				{"the architect of another tree", "ses-architect-of-another-tree"},
			} {
				t.Run(wrong.name, func(t *testing.T) {
					before := childStatusSnapshotOf(t, rig, child)
					requireChildStatusRefusal(t, releaseWrite(t, rig, rig.provenSession(t, wrong.session), child),
						"STATUS_WRITE_NOT_PERMITTED", "managing architect")
					requireChildStatusUnchanged(t, rig, before, child)
				})
			}
			// The pair that stops the refusals above passing vacuously: the same write, on
			// the same child, by the authority that does hold the action.
			requireTaken(t, "the managing architect's own release of the same child",
				releaseWrite(t, rig, rig.provenSession(t, childStatusArchitect), child), http.StatusOK)
			requireChildStatus(t, rig, child, "todo")
		})

		t.Run("a retry after a lost reply has one effect, not two", func(t *testing.T) {
			t.Parallel()
			rig := childStatusRigOn(t, testServerOptions{})
			parent := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, parent, architectOf(childStatusArchitect))
			child := rig.issue(t, []string{"legion"}, parent, "backlog")
			plain := rig.issue(t, []string{"legion"}, parent, "backlog")
			other := rig.issue(t, []string{"legion"}, parent, "backlog")
			architect := rig.provenSession(t, childStatusArchitect)

			// The marked write, which exists for exactly this case: the caller marks its
			// request with a UUID of its own so a resend can be told from a fresh decision.
			writeID, read := uuid.NewString(), issueLastSeq(t, rig.database, child)
			started := eventsOn(t, rig, child)
			first := retryWrite(t, rig, architect, child, "todo", writeID, read)
			requireTaken(t, "the first send of the release", first, http.StatusOK)
			once := eventsOn(t, rig, child)
			if once-started < 1 {
				t.Fatalf("the first send left %d new events on %s, so this check counted no effect at all", once-started, child)
			}
			t.Logf("the first send answered %d and left %d event(s) on %s", first.Code, once-started, child)

			// The resend a caller that never saw the reply makes: the same write_id and the
			// same reading it last had.
			again := retryWrite(t, rig, architect, child, "todo", writeID, read)
			t.Logf("the resend of the identical request: status=%d body=%s", again.Code, again.Body.String())
			// And the resend a caller makes after reading the issue again, which carries the
			// same write_id against the sequence the first write left.
			reread := retryWrite(t, rig, architect, child, "todo", writeID, issueLastSeq(t, rig.database, child))
			t.Logf("the resend after re-reading the child: status=%d body=%s", reread.Code, reread.Body.String())

			if twice := eventsOn(t, rig, child); twice != once {
				t.Errorf("the two resends left %d more events on %s: a retry had a second effect", twice-once, child)
			} else {
				t.Logf("neither resend left an event on %s, so the release had one effect and not two", child)
			}
			requireChildStatus(t, rig, child, "todo")
			for _, resend := range []*httptest.ResponseRecorder{again, reread} {
				if resend.Code != http.StatusOK && len(decodeBody[refusalAnswer](t, resend).Error) == 0 {
					t.Errorf("a resend answered %d with no reason: %s", resend.Code, resend.Body.String())
				}
			}

			// The plain write the replacement's own command makes, repeated. It carries no
			// write_id, so nothing marks the resend as one, and this is what a caller that
			// simply runs the command twice does to the child.
			plainBefore := eventsOn(t, rig, plain)
			requireTaken(t, "the first plain release", releaseWrite(t, rig, architect, plain), http.StatusOK)
			plainOnce := eventsOn(t, rig, plain)
			repeated := releaseWrite(t, rig, architect, plain)
			t.Logf("the plain release repeated: status=%d body=%s", repeated.Code, repeated.Body.String())
			t.Logf("the plain release left %d event(s) and the repeat left %d more on %s",
				plainOnce-plainBefore, eventsOn(t, rig, plain)-plainOnce, plain)
			if eventsOn(t, rig, plain) != plainOnce {
				t.Errorf("repeating the plain release left %d more events on %s: the command run twice has two effects",
					eventsOn(t, rig, plain)-plainOnce, plain)
			}
			requireChildStatus(t, rig, plain, "todo")

			// The control for the counter: a genuinely different request, which must show a
			// second effect on the same instrument in the same run. Without it, "no second
			// effect" would also be what a counter that never moves reports.
			differently := eventsOn(t, rig, other)
			requireTaken(t, "a different release of a different child",
				retryWrite(t, rig, architect, other, "todo", uuid.NewString(), issueLastSeq(t, rig.database, other)), http.StatusOK)
			if eventsOn(t, rig, other)-differently < 1 {
				t.Fatalf("control: a different request left no event on %s either, so the counter cannot see a second effect", other)
			}
			t.Logf("control: a different request left %d event(s) on %s, so the counter does move", eventsOn(t, rig, other)-differently, other)
		})
	})

	// R35: "The managing parent can park an active child... It can resume a child it parked if
	// that child can run. It cannot undo a person or controller stop."
	t.Run("R35, the parent's park and its resume of a child it parked", func(t *testing.T) {
		t.Parallel()
		rig := childStatusRigOn(t, testServerOptions{})
		parent := rig.issue(t, []string{"legion"}, "", "in_progress")
		rig.publishRoles(t, parent, architectOf(childStatusArchitect))
		architect := rig.provenSession(t, childStatusArchitect)

		t.Run("the parent parks an active child", func(t *testing.T) {
			active := rig.issue(t, []string{"legion"}, parent, "in_progress")
			before := childStatusSnapshotOf(t, rig, active)
			answer := architect.send(t, http.MethodPatch, "/api/v1/issues/"+active, map[string]any{"status": "backlog"})
			t.Logf("the managing parent's park of its active child %s: status=%d body=%s", active, answer.Code, answer.Body.String())
			if answer.Code == http.StatusOK {
				t.Logf("the parent can park: %s stands at backlog", active)
				requireChildStatus(t, rig, active, "backlog")
				return
			}
			requireChildStatusUnchanged(t, rig, before, active)
			t.Logf("MISSING OPERATION: the managing parent cannot park its own active child; R35's park is not served here")
		})

		t.Run("the parent resumes a parked child that can run", func(t *testing.T) {
			// The child reaches the parked state the only way this boundary allows, so that
			// the resume is measured even where the park above is refused.
			parked := rig.issue(t, []string{"legion"}, parent, "todo")
			setChildStatusAsPerson(t, rig, parked, "backlog")
			before := childStatusSnapshotOf(t, rig, parked)
			answer := releaseWrite(t, rig, architect, parked)
			t.Logf("the managing parent's resume of the parked child %s: status=%d body=%s", parked, answer.Code, answer.Body.String())
			if answer.Code == http.StatusOK {
				t.Logf("the parent can resume: %s stands at todo again", parked)
				requireChildStatus(t, rig, parked, "todo")
				return
			}
			requireChildStatusUnchanged(t, rig, before, parked)
			t.Logf("MISSING OPERATION: the managing parent cannot resume a child that ran and was parked; R35's resume is not served here")
		})

		// The boundary. A probe that resumes a controller-stopped child and succeeds is a
		// defect, not a pass, so this case asserts the refusal rather than reporting either
		// outcome.
		t.Run("the parent must not undo the controller's stop", func(t *testing.T) {
			stopped := rig.issue(t, []string{"legion"}, parent, "todo")
			controller := rig.provenSession(t, childStatusController)
			requireTaken(t, "the project's controller stops the child",
				controller.send(t, http.MethodPatch, "/api/v1/issues/"+stopped, map[string]any{"status": "backlog"}), http.StatusOK)
			requireChildStatus(t, rig, stopped, "backlog")

			before := childStatusSnapshotOf(t, rig, stopped)
			answer := releaseWrite(t, rig, architect, stopped)
			if answer.Code == http.StatusOK {
				t.Errorf("DEFECT: the managing parent undid the controller's stop of %s; R35 forbids it. status=%d body=%s",
					stopped, answer.Code, answer.Body.String())
				return
			}
			requireChildStatusRefusal(t, answer, "STATUS_WRITE_NOT_PERMITTED", "")
			requireChildStatusUnchanged(t, rig, before, stopped)
			t.Logf("the parent's resume of the controller-stopped %s is refused and changes nothing: %s", stopped, answer.Body.String())
		})

		// The same boundary for a person's stop, the other half of R35's sentence.
		t.Run("the parent must not undo a person's stop", func(t *testing.T) {
			stopped := rig.issue(t, []string{"legion"}, parent, "todo")
			setChildStatusAsPerson(t, rig, stopped, "icebox")
			before := childStatusSnapshotOf(t, rig, stopped)
			answer := releaseWrite(t, rig, architect, stopped)
			if answer.Code == http.StatusOK {
				t.Errorf("DEFECT: the managing parent undid a person's stop of %s; R35 forbids it. status=%d body=%s",
					stopped, answer.Code, answer.Body.String())
				return
			}
			requireChildStatusRefusal(t, answer, "STATUS_WRITE_NOT_PERMITTED", "")
			requireChildStatusUnchanged(t, rig, before, stopped)
			t.Logf("the parent's resume of the person-stopped %s is refused and changes nothing: %s", stopped, answer.Body.String())
		})
	})
}
