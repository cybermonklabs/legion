package api

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A status controller closes a group of two issues, and the first write's confirmation finds its
// issue changed: a pass was recorded and its spec has an edit not yet settled. In that
// confirmation the project's status controller is unbound, so the write's retry must check the
// caller's authority before it reads the checks again or settles a document: the close answers
// 403 STATUS_WRITE_NOT_PERMITTED, the spec keeps its versions and no issue or event changes.
func TestAGroupClosesRetryChecksTheCallersAuthorityBeforeItReadsOrSettlesAgain(t *testing.T) {
	t.Parallel()
	rig := childStatusRigOn(t, resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged))
	setDefaultRepository(t, rig.handler, brokerTestProject, closeCheckRepo)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	child := rig.issue(t, nil, root, "todo")
	grandchild := rig.personIssue(t, map[string]any{"parent": child, "spec": "Context\n"})
	closeCheckDocument(t, rig.handler, grandchild.Key, ciCheckBlock("k1", ciCheckOrdinary))
	head := closeCheckStoredMerge(t, rig.database, grandchild.Key)
	pass := resultBody("k1", "pass", head, nil)
	delete(pass, "role")
	requireTaken(t, "record a person's pass", recordResult(t, rig.handler, grandchild.Key, pass), http.StatusCreated)
	controller := rig.provenSession(t, childStatusController)

	var mu sync.Mutex
	confirmed := map[string]int{}
	var before []childStatusSnapshot
	versions := 0
	rig.served.closeConfirming = func(_ context.Context, key string) func() {
		mu.Lock()
		confirmed[key]++
		n := confirmed[key]
		mu.Unlock()
		switch {
		case key == child && n == 1:
			requireTaken(t, "record another pass", recordResult(t, rig.handler, grandchild.Key, pass), http.StatusCreated)
			if _, err := replaceDocumentText(rig.database, rig.served.deps.Docs, grandchild.PrimaryArtifactID,
				"Context\n\nAn edit made after the group was read.\n", model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
				t.Errorf("edit the grandchild's spec: %v", err)
			}
		case key == grandchild.Key && n == 2:
			seedExec(t, rig.database, "unbind the project's status controller", `
				update project_controllers set status_session = null where project_key = $1
			`, brokerTestProject)
			before = childStatusSnapshotOf(t, rig, root, child, grandchild.Key)
			versions = uploadedVersionCount(t, rig.database, grandchild.PrimaryArtifactID)
		}
		return nil
	}

	answer := controller.send(t, http.MethodPost, legionStatusChangePath(child), map[string]any{"status": "done", "include_children": true})
	if before == nil {
		t.Fatalf("the group close never reached its first write's confirmation: status=%d body=%s", answer.Code, answer.Body.String())
	}
	requireRefused(t, answer, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
	requireChildStatusUnchanged(t, rig, before, root, child, grandchild.Key)
	if after := uploadedVersionCount(t, rig.database, grandchild.PrimaryArtifactID); after != versions {
		t.Errorf("the refused retry left the grandchild's spec %d versions, want %d: it settled the pending edit", after, versions)
	}
}
