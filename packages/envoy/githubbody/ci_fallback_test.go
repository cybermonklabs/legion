package githubbody_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/githubbody"
)

// A CI copy of every kind keeps the repository's owner login and name beside its full name: the
// session relay names the copied repository from them where the body names no full name, and
// drops a copy it cannot name. Mutant: a repository shape without them, which every kind but a
// status fails.
func TestACICopyKeepsTheRepositoryOwnerAndNameTheRelayFallsBackTo(t *testing.T) {
	t.Parallel()
	repository := `"repository":{"id":9,"name":"legion","owner":{"login":"acme","id":3},"default_branch":"main","hooks_url":"x"}`
	for event, body := range map[string]string{
		"check_run":    `{"action":"completed",` + repository + `,"check_run":{"id":1}}`,
		"check_suite":  `{"action":"completed",` + repository + `,"check_suite":{"id":1}}`,
		"workflow_job": `{"action":"completed",` + repository + `,"workflow_job":{"id":1}}`,
		"workflow_run": `{"action":"completed",` + repository + `,"workflow_run":{"id":1}}`,
		"status":       `{"id":1,"state":"failure",` + repository + `}`,
		"merge_group":  `{"action":"checks_requested",` + repository + `,"merge_group":{"head_sha":"abc"}}`,
		"pull_request": `{"action":"enqueued",` + repository + `,"number":5}`,
	} {
		copied, err := githubbody.ProjectCICopy(event, []byte(body))
		if err != nil {
			t.Fatalf("%s: %v", event, err)
		}
		var got struct {
			Repository struct {
				Name  *string `json:"name"`
				Owner *struct {
					Login *string `json:"login"`
				} `json:"owner"`
			} `json:"repository"`
		}
		if err := json.Unmarshal([]byte(copied), &got); err != nil {
			t.Fatalf("%s: decode %s: %v", event, copied, err)
		}
		if got.Repository.Name == nil || *got.Repository.Name != "legion" || got.Repository.Owner == nil ||
			got.Repository.Owner.Login == nil || *got.Repository.Owner.Login != "acme" {
			t.Errorf("the %s copy %s does not hold repository.owner.login acme and repository.name legion", event, copied)
		}
	}
}

// A CI copy matches a body's member names exactly, as the subject router and Dispatch's readers do:
// a member named in another letter case is not the shape's member and is not stored, so a status
// whose body says "state":"failure" and then "STATE":"success" is stored as a failure. Mutant: the
// case-blind match, which stores both under "state", so a reader of the last one reads success.
func TestACICopyMatchesAMembersNameExactly(t *testing.T) {
	t.Parallel()
	body := `{"id":1,"sha":"abc","context":"gate","state":"failure","STATE":"success",` +
		`"repository":{"full_name":"acme/legion","FULL_NAME":"other/repo"}}`
	copied, err := githubbody.ProjectCICopy("status", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(strings.ToLower(copied), `"state":`); n != 1 || !strings.Contains(copied, `"state":"failure"`) {
		t.Errorf("the copy %s holds %d states, want one, failure", copied, n)
	}
	if n := strings.Count(strings.ToLower(copied), `"full_name":`); n != 1 || !strings.Contains(copied, `"full_name":"acme/legion"`) {
		t.Errorf("the copy %s holds %d full names, want one, acme/legion", copied, n)
	}
	var last struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal([]byte(copied), &last); err != nil || last.State != "failure" {
		t.Errorf("a reader of the copy %s reads state %q (%v), want failure", copied, last.State, err)
	}
}
