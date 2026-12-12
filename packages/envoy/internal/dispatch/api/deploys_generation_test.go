package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// generationDeploy is a deploy as both versions of the deploy routes answer it, with the members a
// sender gives of a roll.
type generationDeploy struct {
	observedDeploy
	Generation        *int64  `json:"generation"`
	ImageDigest       *string `json:"image_digest"`
	ConfigFingerprint *string `json:"config_fingerprint"`
}

// deployVersions are the two versions of POST deploys, each a test runs its rows on.
var deployVersions = []string{"v1", "v2"}

// postGenerationDeploy posts body to POST /api/<version>/deploys and answers the deploy, failing
// the test unless the route answers status. A refusal answers the zero deploy and the body.
func postGenerationDeploy(t *testing.T, handler http.Handler, version string, body map[string]any, status int) (generationDeploy, string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/deploys", body, "alice")
	if response.Code != status {
		t.Fatalf("POST /api/%s/deploys %v: HTTP %d, want %d: %s", version, body, response.Code, status, response.Body)
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return generationDeploy{}, response.Body.String()
	}
	if version == "v1" {
		return decodeBody[struct {
			Deploy generationDeploy `json:"deploy"`
		}](t, response).Deploy, ""
	}
	return decodeBody[generationDeploy](t, response), ""
}

// currentGenerationDeploys reads GET /api/<version>/deploys of acme/widgets.
func currentGenerationDeploys(t *testing.T, handler http.Handler, version string) []generationDeploy {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/deploys?repo=acme%2Fwidgets", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/%s/deploys: %d %s", version, response.Code, response.Body)
	}
	if version == "v1" {
		return decodeBody[struct {
			Deploys []generationDeploy `json:"deploys"`
		}](t, response).Deploys
	}
	return decodeBody[struct {
		Items []generationDeploy `json:"items"`
	}](t, response).Items
}

func generationBody(program, commit string, generation int64, fingerprint string) map[string]any {
	body := deployBody(program, commit)
	body["generation"] = generation
	if fingerprint != "" {
		body["config_fingerprint"] = fingerprint
	}
	return body
}

// deployRows counts the rows of deploys.
func deployRows(t *testing.T, rig *afterMergeRig) int {
	t.Helper()
	var count int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from deploys`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// TestTheSameGenerationAgainRecordsNothing: a deploy that names a generation the program holds
// answers that generation's deploy with 200, whatever commit it names, and records nothing.
func TestTheSameGenerationAgainRecordsNothing(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newAfterMergeRig(t)
			first, _ := postGenerationDeploy(t, rig.handler, version, generationBody("renderer", afterMergeC1, 2, "config-a"), http.StatusCreated)
			again, _ := postGenerationDeploy(t, rig.handler, version, generationBody("renderer", afterMergeC2, 2, "config-b"), http.StatusOK)
			if again.ID != first.ID || again.Commit != afterMergeC1 || *again.ConfigFingerprint != "config-a" {
				t.Fatalf("the same generation again answered %+v, want the stored deploy %+v", again, first)
			}
			if rows := deployRows(t, rig); rows != 1 {
				t.Fatalf("deploys holds %d rows, want 1", rows)
			}
		})
	}
}

// TestARollbackRecordsADistinctDeploy: an older commit at a newer generation is a deploy of its
// own, the program's current one, and both read routes answer its members.
func TestARollbackRecordsADistinctDeploy(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newAfterMergeRig(t)
			digest := "sha256:" + strings.Repeat("ab", 32)
			forward := generationBody("renderer", afterMergeC2, 1, "")
			forward["image_digest"] = digest
			newer, _ := postGenerationDeploy(t, rig.handler, version, forward, http.StatusCreated)
			back := generationBody("renderer", afterMergeC1, 2, "config-back")
			back["image_digest"] = digest
			rollback, _ := postGenerationDeploy(t, rig.handler, version, back, http.StatusCreated)
			if rollback.ID == newer.ID || rollback.Commit != afterMergeC1 {
				t.Fatalf("the rollback is %+v, want a deploy of its own of %s", rollback, afterMergeC1)
			}
			for _, read := range deployVersions {
				current := currentGenerationDeploys(t, rig.handler, read)
				if len(current) != 1 || current[0].ID != rollback.ID || current[0].Generation == nil || *current[0].Generation != 2 ||
					current[0].ImageDigest == nil || *current[0].ImageDigest != digest ||
					current[0].ConfigFingerprint == nil || *current[0].ConfigFingerprint != "config-back" {
					t.Fatalf("GET /api/%s/deploys reads %+v, want the rollback with its generation, digest and fingerprint", read, current)
				}
			}
		})
	}
}

// TestAGenerationBelowTheNewestIsRefused: a generation the program has not recorded, below its
// newest, is 409 DEPLOY_NOT_NEWEST, and nothing is written.
func TestAGenerationBelowTheNewestIsRefused(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newAfterMergeRig(t)
			postGenerationDeploy(t, rig.handler, version, generationBody("renderer", afterMergeC1, 3, ""), http.StatusCreated)
			_, refusal := postGenerationDeploy(t, rig.handler, version, generationBody("renderer", afterMergeC2, 2, ""), http.StatusConflict)
			if !strings.Contains(refusal, "DEPLOY_NOT_NEWEST") || !strings.Contains(refusal, "generation of the program is 3") {
				t.Fatalf("a generation below the newest answered %s, want DEPLOY_NOT_NEWEST naming generation 3", refusal)
			}
			if rows := deployRows(t, rig); rows != 1 {
				t.Fatalf("deploys holds %d rows, want 1", rows)
			}
		})
	}
}

// TestADeployWithNoGenerationKeepsTodaysRule: a deploy that names no generation is recorded as the
// senders deployed before generations are: the current commit again is 200 and the same deploy,
// a deployed_at before the current deploy's is 409, and the deploy answers no generation member.
func TestADeployWithNoGenerationKeepsTodaysRule(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newAfterMergeRig(t)
			first, _ := postGenerationDeploy(t, rig.handler, version, deployBody("renderer", afterMergeC1), http.StatusCreated)
			if first.Generation != nil || first.ImageDigest != nil || first.ConfigFingerprint != nil {
				t.Fatalf("a deploy with no generation answered %+v, want no generation, digest or fingerprint", first)
			}
			same, _ := postGenerationDeploy(t, rig.handler, version, deployBody("renderer", afterMergeC1), http.StatusOK)
			if same.ID != first.ID {
				t.Fatalf("the current commit again answered %+v, want %+v", same, first)
			}
			older := deployBody("renderer", afterMergeC2)
			older["deployed_at"] = first.DeployedAt.Add(-1e9)
			if _, refusal := postGenerationDeploy(t, rig.handler, version, older, http.StatusConflict); !strings.Contains(refusal, "DEPLOY_NOT_NEWEST") {
				t.Fatalf("an older deploy answered %s, want DEPLOY_NOT_NEWEST", refusal)
			}
			if rows := deployRows(t, rig); rows != 1 {
				t.Fatalf("deploys holds %d rows, want 1", rows)
			}
		})
	}
}
