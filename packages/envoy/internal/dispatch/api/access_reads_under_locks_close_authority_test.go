package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

const closeAuthorityDaemon = "a-token-of-BETA's-daemon"

type closeAuthoritySnapshot struct {
	row    string
	events int64
}

// A close's authority: a PATCH that closes an issue, from the project's status controller on a
// credential that names one project, reads on the pool, before the close settles the issue's
// documents, whether its caller may remove the issue's legion label and, where the parent-status
// rule holds for the project, whether it may close a child of a Legion tree
// (refuseUnauthorizedCloseBeforeSettlement). It decides both again in its transaction, under its
// locks (authorizeChildStatus and checkLegionLabelRemoval in writeIssueAttempt), so once the
// project's daemon clears its controller while the PATCH waits for its first lock, the PATCH is
// refused as the locked check refuses it and writes nothing. That first lock is the project's
// dependency lock, which a close takes where the parent-status rule holds (lockIssueDependencyWrite),
// not the issue's owner lock: the settlement before the transaction takes the owner lock too, to
// write the issue's own documents, and would wait on it instead. Each case has a twin that lands:
// the same close, held at the same lock, with the binding left alone.
func TestACloseIsRefusedWhenItsAuthorityGoesBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	for _, authority := range []struct {
		name, code, reason string
		labels             []string
		body               map[string]any
		issue              func(t *testing.T, rig scopedRig, title string) string
	}{
		{
			name: "legion label removal", code: "LEGION_LABEL_NOT_PERMITTED", reason: "only a person or its project controller can remove it",
			labels: []string{"keep"}, body: map[string]any{"status": "done", "labels": []string{"keep"}},
			issue: func(t *testing.T, rig scopedRig, title string) string {
				return closeAuthorityIssue(t, rig, title, "", "legion", "keep")
			},
		},
		{
			name: "child status", code: "STATUS_WRITE_NOT_PERMITTED", reason: "only a person or the project's controller can move it to done",
			body: map[string]any{"status": "done"},
			issue: func(t *testing.T, rig scopedRig, title string) string {
				return closeAuthorityIssue(t, rig, title, closeAuthorityIssue(t, rig, "The Legion parent of "+title, "", "legion"))
			},
		},
	} {
		t.Run(authority.name, func(t *testing.T) {
			t.Parallel()
			rig := newScopedRigOn(t, testServerOptions{parentStatusRuleProjects: []string{"BETA"}})
			rig.broker.Says(closeAuthorityDaemon, liveDaemonTokenOf(rig.caller.jkt, "BETA"))
			requireTaken(t, "bind BETA's controller to the token's session", rig.serve(rig.caller.presenting(t, http.MethodPut, controllerAPIPath("BETA"),
				closeAuthorityDaemon, map[string]any{"session": brokerTestSession, "revision": 1})), http.StatusOK)

			twin := authority.issue(t, rig, "Closed by the controller it stays bound to")
			requireTaken(t, "the close of "+twin+" with the binding left alone", heldClose(t, rig, twin, authority.body, false), http.StatusOK)
			var status string
			var labels []string
			if err := rig.database.Pool.QueryRow(context.Background(), `select status, labels from issues where key = $1`, twin).Scan(&status, &labels); err != nil {
				t.Fatalf("read %s: %v", twin, err)
			}
			if status != "done" || !slices.Equal(labels, authority.labels) {
				t.Fatalf("the close with the binding left alone left %s at status %s with labels %v, want done with labels %v", twin, status, labels, authority.labels)
			}

			raced := authority.issue(t, rig, "Closed by a controller cleared while it waits")
			before := closeAuthoritySnapshotOf(t, rig, raced)
			requireChildStatusRefusal(t, heldClose(t, rig, raced, authority.body, true), authority.code, authority.reason)
			if after := closeAuthoritySnapshotOf(t, rig, raced); after != before {
				t.Fatalf("the refused close changed %s or its events: before %+v, after %+v", raced, before, after)
			}
		})
	}
}

func closeAuthorityIssue(t *testing.T, rig scopedRig, title, parent string, labels ...string) string {
	t.Helper()
	body := map[string]any{"project": "BETA", "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	if len(labels) > 0 {
		body["labels"] = labels
	}
	key := createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
	requireTaken(t, "start "+key, rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "in_progress"}), http.StatusOK)
	return key
}

func heldClose(t *testing.T, rig scopedRig, key string, body map[string]any, clearController bool) *httptest.ResponseRecorder {
	t.Helper()
	hold := holdDependencyLock(t, rig, "BETA")
	what := "the controller's close of " + key
	answered, backend := rig.asBeta(t, http.MethodPatch, "/api/v1/issues/"+key, body)
	requireQueuedBehind(t, hold, backend, answered, what)
	if clearController {
		requireTaken(t, "the daemon's clear of BETA's controller", rig.serve(rig.caller.presenting(t, http.MethodPut, controllerAPIPath("BETA"),
			closeAuthorityDaemon, map[string]any{"session": nil, "revision": 2})), http.StatusOK)
	}
	hold.Release()
	return awaitAnswer(t, answered, what)
}

func closeAuthoritySnapshotOf(t *testing.T, rig scopedRig, key string) closeAuthoritySnapshot {
	t.Helper()
	var snapshot closeAuthoritySnapshot
	if err := rig.database.Pool.QueryRow(context.Background(), `select to_jsonb(i)::text,
		(select count(*) from events e where e.issue_key = i.key) from issues i where i.key = $1`, key).Scan(&snapshot.row, &snapshot.events); err != nil {
		t.Fatalf("read %s and its events: %v", key, err)
	}
	return snapshot
}
