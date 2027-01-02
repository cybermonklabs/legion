package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/copyrules"
)

// The copy the listener stores of each of cybermonklabs/legion's CI deliveries, sent without the
// repository's full name, names its repository to the session relay as the body does, by the
// owner's login and the repository's name: resolveCICopy drops a copy it cannot name, so a session
// following the topic would receive none. Mutant: a repository shape without the owner and name.
func TestACICopyNamesItsRepositoryToTheRelayAsItsBodyDoes(t *testing.T) {
	t.Parallel()
	for event, name := range map[string]string{
		"check_run":    "legion-check_run-completed",
		"check_suite":  "legion-check_suite-completed",
		"workflow_job": "legion-workflow_job-completed",
		"workflow_run": "legion-workflow_run-completed",
		"status":       "legion-status-failure",
		"merge_group":  "legion-merge_group-checks_requested",
		"pull_request": "legion-pull_request-enqueued",
	} {
		var body map[string]any
		dec := json.NewDecoder(bytes.NewReader(recordedDelivery(t, name)))
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil {
			t.Fatal(err)
		}
		repository, _ := body["repository"].(map[string]any)
		if _, ok := repository["full_name"]; !ok {
			t.Fatalf("UNKNOWN: the %s fixture names no full name to remove", name)
		}
		delete(repository, "full_name")
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		want, named, err := copyrules.CIRepository(raw)
		if err != nil || !named {
			t.Fatalf("UNKNOWN: the %s body without its full name names no repository (%v)", name, err)
		}
		copied, err := githubbody.ProjectCICopy(event, raw)
		if err != nil {
			t.Fatalf("%s: project: %v", name, err)
		}
		if got, named, err := copyrules.CIRepository([]byte(copied)); err != nil || !named || got != want {
			t.Errorf("the %s copy %s names repository %q (named %t, %v) to the relay, the body %q", name, copied, got, named, err, want)
		}
	}
}
