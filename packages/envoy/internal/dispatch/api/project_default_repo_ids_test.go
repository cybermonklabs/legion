package api

import (
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
)

// recordedRepositoryIDs is project LEGION's row of project_default_repo_ids: the repository its
// ids were read for and the ids, or held false where it has none.
func recordedRepositoryIDs(t *testing.T, rig *actionsResultsRig) (repo string, id, ownerID int64, held bool) {
	t.Helper()
	err := rig.database.Pool.QueryRow(t.Context(), `select repo, repo_id, owner_id from project_default_repo_ids where project = $1`, actionsProject).Scan(&repo, &id, &ownerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return repo, id, ownerID, true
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
// does, which reads nothing: a deleted row is filled again from the App's first read at the
// results route's next write, and a kept one is never read again.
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

// TestAFillAnswersEachGitHubFailureAsTheRouteDoes: for a project with no recorded ids, a read of
// them that GitHub refuses the App for good (its 404) is 409 DEFAULT_REPOSITORY_IDS_NOT_RECORDED
// naming the set that records them by hand, a read GitHub does not answer (its 502) is 503
// REPOSITORY_IDS_UNREADABLE, which asks for the write again, and the write again, once GitHub
// answers, records them and stores the result.
func TestAFillAnswersEachGitHubFailureAsTheRouteDoes(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	forgetDefaultRepositoryIDs(t, rig)
	token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
	for _, row := range []struct {
		status int
		answer int
		code   string
	}{
		{http.StatusNotFound, http.StatusConflict, "DEFAULT_REPOSITORY_IDS_NOT_RECORDED"},
		{http.StatusBadGateway, http.StatusServiceUnavailable, "REPOSITORY_IDS_UNREADABLE"},
	} {
		rig.github.mu.Lock()
		rig.github.repositoryStatus = row.status
		rig.github.mu.Unlock()
		refused := rig.postBearer(t, actionsProject, token, actionsPassOf(actionsGoChecksCheck, actionsPullHead))
		if refusal := decodeBody[refusalAnswer](t, refused); refused.Code != row.answer || refusal.Code != row.code {
			t.Fatalf("with GitHub answering the repository's read %d the write got %d %+v, want %d %s", row.status, refused.Code, refusal, row.answer, row.code)
		}
	}
	rig.github.mu.Lock()
	rig.github.repositoryStatus = 0
	rig.github.mu.Unlock()
	stored201(t, rig.postBearer(t, actionsProject, token, actionsPassOf(actionsGoChecksCheck, actionsPullHead)))
	if _, _, _, held := recordedRepositoryIDs(t, rig); !held {
		t.Fatal("after the write once GitHub answers the project holds no ids")
	}
}
