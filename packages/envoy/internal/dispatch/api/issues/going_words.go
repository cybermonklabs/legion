package issues

import (
	"encoding/json"
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
)

var goingResultWords = map[string]string{
	"check": "check", "commit": "commit", "excluded": "excluded", "failed": "failed", "negative_control": "negative control",
	"observed": "observed", "role": "role", "run": "run", "run_branch": "run branch", "skipped": "skipped", "surface": "surface",
	"ran": "attempt ran", "request_id": "answered request",
}

var goingResultUnfilled = map[string]string{
	"request_id": "it names the request an agent's attempt answered, and a person's result answers no request",
	"ran":        "it marks an agent's attempt that did not run, and a person records the check they saw run",
}

var goingAcceptancePicks = map[string]any{
	"task": contracts.AssigneeAcceptanceTask, "step": json.Number(strconv.Itoa(contracts.AssigneeAcceptancePlace)),
	"kind": contracts.AssigneeAcceptanceKind, "role": contracts.AssigneeAcceptanceRole,
	"generation": json.Number(strconv.Itoa(contracts.AssigneeAcceptanceGeneration)),
}

var goingAcceptanceWords = map[string]string{
	"repo": "repository", "pull_request": "pull request", "start_commit": "start commit", "end_commit": "accepted commit",
	"started_at": "start", "ended_at": "end", "result": "result",
}

func goingAcceptanceUnfilled(members ...string) map[string]string {
	unfilled := make(map[string]string, len(members))
	for _, member := range members {
		unfilled[member] = "a person's acceptance states only its identity, its moments, its result, its pull request and its commits"
	}
	return unfilled
}
