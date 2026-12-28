package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// TestATodoChildThatAHiddenIssueBlocksSaysThatItWaitsForAnother reads two Todo children of a Legion tree that an issue of another
// project blocks: one that the daemon records and one that it does not. Both say `dependency` to every reader, also once that
// project is private. A reader outside it finds the blocker nowhere in the answer, and a member still finds it in the recorded child.
func TestATodoChildThatAHiddenIssueBlocksSaysThatItWaitsForAnother(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject}})
	blocker := rig.issue(t, privateTestProject, "Hidden work", nil)
	root := rig.issue(t, brokerTestProject, "A Legion tree", map[string]any{"labels": []string{"Legion"}})
	children := map[string]string{}
	var blocked []string
	for _, kind := range []string{"recorded", "unrecorded"} {
		child := rig.issue(t, brokerTestProject, "A child that is "+kind, map[string]any{"parent": root})
		requireTaken(t, "set "+child+" to todo", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"}), http.StatusOK)
		children[kind] = child
		blocked = append(blocked, fmt.Sprintf(`{"issue":%q,"blockedBy":[%q]}`, child, blocker))
	}
	nameLegionDaemon(t, rig.handler, brokerTestProject, "http://legion.example.invalid")
	now := time.Now()
	seedLegionObservation(t, rig.database, brokerTestProject, legion.AdmissionKey, legion.FieldAdmission, `{"blocked":[`+strings.Join(blocked, ",")+`]}`, now)
	seedLegionObservation(t, rig.database, brokerTestProject, children["recorded"], legion.FieldPhase, fmt.Sprintf("%q", legion.PhaseAdmitted), now)
	requireWaits := func(when string, inside bool, namesBlocker []string) {
		t.Helper()
		var named []string
		for _, kind := range []string{"recorded", "unrecorded"} {
			path := "/api/v2/issues/" + children[kind] + "?include=legion"
			response := rig.send(t, scopedToken, http.MethodGet, path, nil)
			if inside {
				response = rig.asPerson(t, http.MethodGet, path, nil)
			}
			requireTaken(t, when+", GET "+path, response, http.StatusOK)
			if strings.Contains(response.Body.String(), blocker) {
				named = append(named, kind)
			}
			got := decodeBody[struct {
				StartWait string `json:"start_wait"`
			}](t, response)
			if got.StartWait != "dependency" {
				t.Errorf("%s, member of the blocker's project %t: the %s child says start_wait %q, want dependency", when, inside, kind, got.StartWait)
			}
		}
		if !slices.Equal(named, namesBlocker) {
			t.Errorf("%s, member of the blocker's project %t: the children %v name the blocker, want %v", when, inside, named, namesBlocker)
		}
	}
	requireWaits("with both projects public", false, []string{"recorded"})
	rig.makePrivate(t)
	requireWaits("with the blocker's project private", true, []string{"recorded"})
	requireWaits("with the blocker's project private", false, nil)
}
