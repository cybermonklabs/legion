//go:build testhooks

package issuestate_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/issuestatetest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues"
)

// TestOnlyTheIssueArchitectMovesAChildToADisplayStage: testing and needs_review are the issue
// architect's display stages. On a Legion child, in a project the parent-status rule lists and in
// one it does not, the child's worker, its managing parent's architect and the architect of an
// unrelated tree are each refused on both PATCH routes with no change to the child or its parent.
// The unrelated architect is refused as well when one write attaches an issue that is not Legion
// work to the Legion parent and sets the stage. The child's own architect, a person and the
// project's controller each make the move.
func TestOnlyTheIssueArchitectMovesAChildToADisplayStage(t *testing.T) {
	t.Parallel()
	const (
		childArchitect = "ses-display-child-architect"
		childWorker    = "ses-display-child-worker"
		managing       = "ses-display-managing-parent"
		unrelated      = "ses-display-unrelated-architect"
	)
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			unrelatedTree := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, unrelatedTree, testserver.ArchitectOf(unrelated))
			for _, route := range []issuestatetest.ChildStatusRoute{childStatusRouteNamed(t, "v1 patch"), childStatusRouteNamed(t, "v2 patch")} {
				for _, stage := range []string{"testing", "needs_review"} {
					t.Run(route.Name+"/"+stage, func(t *testing.T) {
						parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
						rig.PublishRoles(t, parent, testserver.ArchitectOf(managing))
						child := rig.Issue(t, nil, parent, "in_progress")
						rig.PublishRoles(t, child, testserver.ArchitectOf(childArchitect),
							issues.IssueRoleHolderForTest{Role: "implementer", Session: childWorker})
						requireDisplayHolder(t, rig, child, childArchitect, "architect", true)
						requireDisplayHolder(t, rig, child, childWorker, "implementer", true)
						for _, caller := range []struct{ name, session string }{
							{"the child's worker", childWorker},
							{"the managing parent's architect", managing},
							{"an unrelated tree's architect", unrelated},
						} {
							before := issuestatetest.ChildStatusSnapshotOf(t, rig, child, parent)
							response := route.Write(t, rig, rig.ProvenSession(t, caller.session), child, stage, false)
							if response.Code != http.StatusForbidden {
								t.Errorf("%s moved %s to %s: status=%d body=%.300s, want 403 STATUS_WRITE_NOT_PERMITTED", caller.name, child, stage, response.Code, response.Body.String())
								continue
							}
							issuestatetest.RequireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "only the issue architect")
							issuestatetest.RequireChildStatusUnchanged(t, rig, before, child, parent)
						}

						loose := rig.Issue(t, nil, "", "in_progress")
						before := issuestatetest.ChildStatusSnapshotOf(t, rig, loose, parent)
						attach := rig.ProvenSession(t, unrelated).Send(t, route.Method, "/api/"+route.Version+"/issues/"+loose,
							map[string]any{"status": stage, "parent": parent})
						if attach.Code != http.StatusForbidden {
							t.Errorf("an unrelated tree's architect put %s under %s at %s in one write: status=%d body=%.300s, want 403 STATUS_WRITE_NOT_PERMITTED", loose, parent, stage, attach.Code, attach.Body.String())
						} else {
							issuestatetest.RequireChildStatusRefusal(t, attach, "STATUS_WRITE_NOT_PERMITTED", "only the issue architect")
							issuestatetest.RequireChildStatusUnchanged(t, rig, before, loose, parent)
						}

						for _, writer := range []struct {
							name, role string
							as         apitest.LegionCredential
							key        string
						}{
							{"the child's own architect", "", rig.ProvenSession(t, childArchitect), child},
							{"a person", "", rig.Credential(t, "a personal token holding person"), rig.Issue(t, nil, parent, "in_progress")},
							{"the project's controller", "controller", rig.ProvenSession(t, apitest.ChildStatusController), rig.Issue(t, nil, parent, "in_progress")},
						} {
							apitest.RequireTaken(t, writer.name+" sets "+stage, route.Write(t, rig, writer.as, writer.key, stage, false), http.StatusOK)
							(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, writer.key, stage, parent)
							var role string
							if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(payload->>'status_role', '') from events
								where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, writer.key).Scan(&role); err != nil {
								t.Fatalf("read the status event of %s: %v", writer.key, err)
							}
							if role != writer.role {
								t.Errorf("the move of %s to %s by %s records status_role %q, want %q", writer.key, stage, writer.name, role, writer.role)
							}
						}
						(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, parent, "in_progress", "")
					})
				}
			}
		})
	}
}
