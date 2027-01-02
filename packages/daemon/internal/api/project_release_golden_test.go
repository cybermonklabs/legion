package api

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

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

func TestProjectReleaseResponseGolden(t *testing.T) {
	t.Parallel()
	golden(t, "project-release.json", goldenProjectRelease())
}

type projectReleaseWords struct {
	Outcomes []ReleaseOutcome            `json:"outcomes"`
	EndedBy  []store.ProjectReleaseEnder `json:"endedBy"`
	Ended    []ReleasedClaimEnd          `json:"ended"`
}

func TestProjectReleaseWordsGolden(t *testing.T) {
	t.Parallel()
	words := projectReleaseWords{
		Outcomes: ReleaseOutcomes,
		EndedBy:  []store.ProjectReleaseEnder{store.ProjectReleaseEndedByBoot},
		Ended:    ReleasedClaimEnds,
	}
	want := projectReleaseWords{
		Outcomes: []ReleaseOutcome{"waiting", "deleted_clean", "deleted_unread", "deleted_lost", "deleted_read_refused", "deleted", "left"},
		EndedBy:  []store.ProjectReleaseEnder{"boot"},
		Ended: []ReleasedClaimEnd{"queued", "launching", "shim_connected", "registered", "ready", "working", "idle",
			"failed", "exhausted", "project_release", "unrecorded"},
	}
	if !reflect.DeepEqual(words, want) {
		t.Fatalf("the project release's words = %q, want the wire words %q", words, want)
	}
	golden(t, "project-release-words.json", words)
}

func TestProjectReleaseRolesTakeEveryRoleOfTheGrammar(t *testing.T) {
	t.Parallel()
	release := goldenProjectRelease()
	release.Result.Sandboxes = append(release.Result.Sandboxes, ReleasedSandbox{Name: "legion-legion-legion-213",
		Kind: runtime.ProjectSandboxIssue, Issue: "LEGION-213", Outcome: ReleaseWaiting,
		Asked: []ReleasedAsk{{Token: "legion-legion-legion-213-checker", Role: "checker"}}})
	release.Result.Claims = append(release.Result.Claims, ReleasedClaim{Token: "legion-legion-legion-213-checker",
		Issue: "LEGION-213", Role: "checker", Session: "ses_checker",
		Ended: ReleasedClaimStopped, BootStarts: true})
	want, err := json.Marshal(release)
	if err != nil {
		t.Fatal(err)
	}
	state := populatedState(t)
	state.ProjectRelease = &release
	body := stateFrom(t, state, "192.0.2.1:41000", nil)
	if served := keysOf(t, body)["projectRelease"]; !bytes.Equal(served, want) {
		t.Errorf("the state serves projectRelease %s, want the release with the checker's ask and claim %s", served, want)
	}
}
