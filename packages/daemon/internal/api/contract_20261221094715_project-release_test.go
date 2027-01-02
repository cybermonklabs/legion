package api

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func withGoldenProjectRelease(state State) State {
	release := goldenProjectRelease()
	state.ProjectRelease = &release
	return state
}

func goldenProjectRelease() ProjectReleaseResponse {
	started := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	answered, finished := started.Add(4*time.Minute), started.Add(31*time.Minute)
	one, changed, unchanged := 1, true, false
	none := 0
	return ProjectReleaseResponse{
		ID: 7, StartedAt: started, BoundAt: started.Add(30 * time.Minute), Bound: (30 * time.Minute).String(), FinishedAt: &finished,
		Result: ProjectReleaseResult{
			Sandboxes: []ReleasedSandbox{
				{Name: "legion-legion-cache-legion-legion", Kind: "cache", Outcome: ReleaseLeft,
					Reason: "sandbox runtime: refused to delete a Sandbox whose volume holds session files"},
				{Name: "legion-legion-controller", Kind: "controller", Outcome: ReleaseDeleted},
				{Name: "legion-legion-legion-208", Kind: "issue", Issue: "LEGION-208", Outcome: ReleaseDeletedClean,
					Commits: &none, WorkingCopyChanged: &unchanged},
				{Name: "legion-legion-legion-209", Kind: "issue", Issue: "LEGION-209", Outcome: ReleaseDeletedLost,
					Commits: &one, WorkingCopyChanged: &changed,
					Asked: []ReleasedAsk{{Token: "legion-legion-legion-209-implementer", Role: claim.RoleImplementer, AnsweredAt: &answered}}},
				{Name: "legion-legion-legion-210", Kind: "issue", Issue: "LEGION-210", Outcome: ReleaseDeletedReadRefused,
					Refusal: "Unknown command: read-unpushed", OtherImage: true,
					Asked: []ReleasedAsk{{Token: "legion-legion-legion-210-tester", Role: claim.RoleTester, Bound: true}}},
				{Name: "legion-legion-legion-211", Kind: "issue", Issue: "LEGION-211", Outcome: ReleaseDeletedUnread},
				{Name: "legion-legion-legion-212", Kind: "issue", Issue: "LEGION-212", Outcome: ReleaseLeft,
					Reason: "the ask to its running roles could not be written"},
			},
			Claims: []ReleasedClaim{
				{Token: "legion-legion-controller", Role: claim.RoleController, Session: "ses_controller", Ended: "project_release", BootStarts: true},
				{Token: "legion-legion-legion-208-architect", Issue: "LEGION-208", Role: claim.RoleArchitect, Session: "ses_architect",
					Ended: "project_release", BootStarts: true},
				{Token: "legion-legion-legion-209-implementer", Issue: "LEGION-209", Role: claim.RoleImplementer, Session: "ses_implementer",
					Ended: "project_release", BootStarts: true},
				{Token: "legion-legion-legion-210-tester", Issue: "LEGION-210", Role: claim.RoleTester, Session: "ses_tester",
					Ended: "queued"},
				{Token: "legion-legion-legion-212-planner", Issue: "LEGION-212", Role: claim.RolePlanner, Session: "ses_planner",
					Ended: "working", Detail: "not stopped by the release within 20s: it stands working"},
			},
		},
	}
}
