//go:build testhooks

package apitest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const CloseRepo = "acme/widgets"

func VerifyFixturePullRepository(t *testing.T, database *store.Store, repo string, number int) {
	t.Helper()
	SeedExec(t, database, "the fixture's exact pull repository",
		`update pull_request_heads
		   set event_at = observed.at, verified_head_repository = repo,
		       verified_repository_head_sha = head_sha, verified_repository_event_at = observed.at,
		       verified_repository_pull_repository_id = pull_repository_id, verified_repository_pull_request_id = pull_request_id
		  from (select clock_timestamp() as at) observed
		 where repo = $1 and number = $2`, repo, number)
}

// HoldFixtureSignedLaunchObservation seeds an already ingested pull for tests of later operations.
func HoldFixtureSignedLaunchObservation(t *testing.T, database *store.Store, repo string, number int) {
	t.Helper()
	SeedExec(t, database, "the fixture's signed launch observation", `
		update pull_request_heads h set signed_launch_observation = `+store.PullRequestLaunchObservation+`
		where h.repo = $1 and h.number = $2`, repo, number)
}

const CloseDocumentCheck = ":::check{#d1 when=\"default_branch\"}\nThe trunk carries the document.\n:::\n"

func CloseTask(id string, fields map[string]any) map[string]any {
	task := map[string]any{"id": id, "role": "implementer"}
	for name, value := range fields {
		task[name] = value
	}
	return task
}
