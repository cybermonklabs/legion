package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// recordedRepositoryIDs is project LEGION's row of project_default_repo_ids where it holds ids: the
// repository they were read for and the ids, or held false where it has no row or a refusal.
func recordedRepositoryIDs(t *testing.T, rig *actionsResultsRig) (repo string, id, ownerID int64, held bool) {
	t.Helper()
	err := rig.database.Pool.QueryRow(t.Context(), `select repo, repo_id, owner_id from project_default_repo_ids where project = $1 and refusal is null`, actionsProject).Scan(&repo, &id, &ownerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return repo, id, ownerID, true
}

// recordedRefusal is project LEGION's refusal in project_default_repo_ids, why Dispatch's fill
// recorded no ids of its default repository, or "" where it holds none.
func recordedRefusal(t *testing.T, rig *actionsResultsRig) string {
	t.Helper()
	var refusal string
	err := rig.database.Pool.QueryRow(t.Context(), `select refusal from project_default_repo_ids where project = $1 and refusal is not null`, actionsProject).Scan(&refusal)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return refusal
}

// setLegionDefaultRepository sets project LEGION's default repository to repo, nil to clear it, as a
// person: through PUT /api/v1/projects/{key}/default-repository, or through PATCH
// /api/v2/projects/{key}'s default_repository where v2 is true. Each answers 200.
func setLegionDefaultRepository(t *testing.T, rig *actionsResultsRig, v2 bool, repo any) {
	t.Helper()
	method, path, body := http.MethodPut, "/api/v1/projects/"+actionsProject+"/default-repository", map[string]any{"repo": repo}
	if v2 {
		method, path, body = http.MethodPatch, "/api/v2/projects/"+actionsProject, map[string]any{"default_repository": repo}
	}
	if written := rig.asPerson(t, method, path, body); written.Code != http.StatusOK {
		t.Fatalf("%s %s %v: status=%d body=%s", method, path, body, written.Code, written.Body.String())
	}
}

// TestASetOfTheDefaultRepositoryRecordsItsIDs: through each of its two routes, a set of a
// project's default repository records GitHub's ids of the repository and of its owner as the App
// reads them, for the repository set, and a set of the repository the project holds already
// records them too, so it records them by hand for a project that holds none.
func TestASetOfTheDefaultRepositoryRecordsItsIDs(t *testing.T) {
	t.Parallel()
	for _, v2 := range []bool{false, true} {
		name := "PUT /api/v1/projects/{key}/default-repository"
		if v2 {
			name = "PATCH /api/v2/projects/{key}"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newActionsResultsRig(t)
			if repo, id, ownerID, held := recordedRepositoryIDs(t, rig); !held || repo != actionsRepository || id != specGitHubRepositoryID || ownerID != specGitHubOwnerID {
				t.Fatalf("after the rig's set the project holds %q %d %d (held %t), want %s's ids %d and %d", repo, id, ownerID, held, actionsRepository, specGitHubRepositoryID, specGitHubOwnerID)
			}
			rig.github.mu.Lock()
			rig.github.repositoryID, rig.github.ownerID = 5001, 5002
			rig.github.mu.Unlock()
			setLegionDefaultRepository(t, rig, v2, "example-org/other")
			if repo, id, ownerID, held := recordedRepositoryIDs(t, rig); !held || repo != "example-org/other" || id != 5001 || ownerID != 5002 {
				t.Fatalf("after a set to example-org/other the project holds %q %d %d (held %t), want example-org/other's ids 5001 and 5002", repo, id, ownerID, held)
			}
			forgetDefaultRepositoryIDs(t, rig)
			setLegionDefaultRepository(t, rig, v2, "example-org/other")
			if repo, id, ownerID, held := recordedRepositoryIDs(t, rig); !held || repo != "example-org/other" || id != 5001 || ownerID != 5002 {
				t.Fatalf("after a set of the repository it holds already the project holds %q %d %d (held %t), want example-org/other's ids 5001 and 5002", repo, id, ownerID, held)
			}
		})
	}
}

// TestASetWhoseReadFailsKeepsTheIDsOfTheSameRepositoryAndDeletesThemOnAChange: through each route,
// with GitHub refusing the App the repository's read, a set of the repository the project holds
// already keeps the ids it recorded, while a change of the repository deletes them, as a clear
// does, which reads nothing: a deleted row is filled again at Dispatch's next fill pass, and a kept
// one is never read again.
func TestASetWhoseReadFailsKeepsTheIDsOfTheSameRepositoryAndDeletesThemOnAChange(t *testing.T) {
	t.Parallel()
	for _, v2 := range []bool{false, true} {
		name := "PUT /api/v1/projects/{key}/default-repository"
		if v2 {
			name = "PATCH /api/v2/projects/{key}"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newActionsResultsRig(t)
			refuse := func(status int) {
				rig.github.mu.Lock()
				rig.github.repositoryStatus = status
				rig.github.mu.Unlock()
			}
			refuse(http.StatusNotFound)
			setLegionDefaultRepository(t, rig, v2, actionsRepository)
			if repo, id, ownerID, held := recordedRepositoryIDs(t, rig); !held || repo != actionsRepository || id != specGitHubRepositoryID || ownerID != specGitHubOwnerID {
				t.Fatalf("after a set of the repository it holds already whose read failed the project holds %q %d %d (held %t), want the ids it recorded", repo, id, ownerID, held)
			}
			setLegionDefaultRepository(t, rig, v2, "example-org/other")
			if repo, _, _, held := recordedRepositoryIDs(t, rig); held {
				t.Fatalf("after a change to example-org/other whose read failed the project holds ids of %s, want none", repo)
			}
			refuse(0)
			setLegionDefaultRepository(t, rig, v2, actionsRepository)
			if _, _, _, held := recordedRepositoryIDs(t, rig); !held {
				t.Fatal("after a set back to the probe's repository while GitHub answers the project holds no ids")
			}
			setLegionDefaultRepository(t, rig, v2, nil)
			if repo, _, _, held := recordedRepositoryIDs(t, rig); held {
				t.Fatalf("after a clear the project holds ids of %s, want none", repo)
			}
		})
	}
}

// TestTheFillRecordsNoIDsGitHubDidNotAnswerOrAnIDDisagrees: for a project with no row of
// recorded ids, a fill pass whose read GitHub does not answer (its 502), or refuses the App for
// good (its 404, as for an App not installed on the repository), writes nothing, so the job's write
// is 503 REPOSITORY_IDS_UNREADABLE, which asks for the write again: an App installed later lets
// the next pass read. A pass whose read answers an id other than one Dispatch recorded for that
// name before (here its visibility row, as after another account registered the name) records a
// refusal and no ids, so the write is 409 DEFAULT_REPOSITORY_IDS_NOT_RECORDED naming both ids and
// the set that records them by hand. That refusal stays through a later pass that finds no
// disagreement: the fill writes a project's row once. A person's set of the same repository while
// GitHub answers records the ids, and the write is stored.
func TestTheFillRecordsNoIDsGitHubDidNotAnswerOrAnIDDisagrees(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	forgetDefaultRepositoryIDs(t, rig)
	token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
	write := func() *httptest.ResponseRecorder {
		return rig.postBearer(t, actionsProject, token, actionsPassOf(actionsGoChecksCheck, actionsPullHead))
	}
	for _, status := range []int{http.StatusBadGateway, http.StatusNotFound} {
		rig.github.mu.Lock()
		rig.github.repositoryStatus = status
		rig.github.mu.Unlock()
		fillPass(t, rig)
		if refused := write(); refused.Code != http.StatusServiceUnavailable || decodeBody[refusalAnswer](t, refused).Code != "REPOSITORY_IDS_UNREADABLE" {
			t.Fatalf("after a pass GitHub answered %d the write got %d %s, want 503 REPOSITORY_IDS_UNREADABLE", status, refused.Code, refused.Body.String())
		}
		if refusal := recordedRefusal(t, rig); refusal != "" {
			t.Fatalf("a pass GitHub answered %d recorded the refusal %q, want nothing", status, refusal)
		}
	}
	rig.github.mu.Lock()
	rig.github.repositoryStatus = 0
	rig.github.mu.Unlock()
	seedExec(t, rig.database, "an earlier id of the name", `insert into github_repository_visibility (repository, repository_id, visibility, generation, validated_at) values ($1, $2, 'PUBLIC', 0, now())`,
		actionsRepository, specGitHubRepositoryID+7)
	fillPass(t, rig)
	refused := write()
	refusal := decodeBody[refusalAnswer](t, refused)
	hand := `dispatch api --method PUT --path /api/v1/projects/LEGION/default-repository --body '{"repo":"` + actionsRepository + `"}'`
	if refused.Code != http.StatusConflict || refusal.Code != "DEFAULT_REPOSITORY_IDS_NOT_RECORDED" ||
		!strings.Contains(refusal.Error, "the repository 1146927990, and Dispatch recorded that name as the repository 1146927997 before") || !strings.Contains(refusal.Error, hand) {
		t.Fatalf("after a pass whose id disagrees the write got %d %+v, want 409 DEFAULT_REPOSITORY_IDS_NOT_RECORDED naming both ids and %s", refused.Code, refusal, hand)
	}
	if _, _, _, held := recordedRepositoryIDs(t, rig); held {
		t.Fatal("a pass whose id disagrees recorded ids")
	}
	seedExec(t, rig.database, "no earlier id", `delete from github_repository_visibility where repository = $1`, actionsRepository)
	fillPass(t, rig)
	if refused := write(); refused.Code != http.StatusConflict {
		t.Fatalf("after a later pass with no disagreement the write got %d %s, want the 409 the refusal keeps", refused.Code, refused.Body.String())
	}
	setLegionDefaultRepository(t, rig, false, actionsRepository)
	stored201(t, write())
	if repo, id, ownerID, held := recordedRepositoryIDs(t, rig); !held || repo != actionsRepository || id != specGitHubRepositoryID || ownerID != specGitHubOwnerID {
		t.Fatalf("after a person's set the project holds %q %d %d (held %t), want %s's ids %d and %d", repo, id, ownerID, held, actionsRepository, specGitHubRepositoryID, specGitHubOwnerID)
	}
}

// TestWithNoGitHubAppTheRefusalNamesNoStep: a Dispatch with no GitHub App records no ids, and
// its refusal of a GitHub Actions token's result says so and names no set, since no set would
// record them.
func TestWithNoGitHubAppTheRefusalNamesNoStep(t *testing.T) {
	t.Parallel()
	var refusal *apiError
	if !errors.As((&server{}).defaultRepositoryIDsRefusal(actionsProject, actionsRepository, ""), &refusal) ||
		refusal.code != apicode.DefaultRepositoryIDsNotRecorded || strings.Contains(refusal.message, "dispatch api") || !strings.Contains(refusal.message, "has no GitHub App") {
		t.Fatalf("with no App the refusal is %+v, want DEFAULT_REPOSITORY_IDS_NOT_RECORDED saying there is no App and naming no set", refusal)
	}
}
