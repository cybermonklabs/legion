// Package results holds the bodies and answers of the check result calls that the dispatch command
// sends: a role's result of an issue's check, a carried pass, a CI job's result of a spec check and
// a retraction.
package results

import "github.com/sjawhar/envoy/dispatchwire/issues"

// Input is the body of POST /api/v2/issues/{key}/results: one result of one check from a run. A
// member the caller did not give is left out.
type Input struct {
	Actor           *issues.Actor `json:"actor"`
	Check           string        `json:"check"`
	Commit          string        `json:"commit"`
	Screenshots     []string      `json:"screenshots,omitzero"`
	Verdict         string        `json:"verdict"`
	Surface         *string       `json:"surface,omitempty"`
	Run             *string       `json:"run,omitempty"`
	Observed        *string       `json:"observed,omitempty"`
	NegativeControl *string       `json:"negative_control,omitempty"`
	Failed          *int          `json:"failed,omitempty"`
	Skipped         *int          `json:"skipped,omitempty"`
	Excluded        *int          `json:"excluded,omitempty"`
	RequestID       *string       `json:"request_id,omitempty"`
	Ran             *bool         `json:"ran,omitempty"`
}

// CarryInput is the body of POST /api/v2/issues/{key}/result-carries: a pass carried from an
// earlier head of the same pull request, with the reason it still holds.
type CarryInput struct {
	Actor       *issues.Actor `json:"actor"`
	Check       string        `json:"check"`
	Commit      string        `json:"commit"`
	Screenshots []string      `json:"screenshots,omitzero"`
	CarriedFrom string        `json:"carried_from"`
	Reason      string        `json:"reason"`
}

// ProjectInput is the body of POST /api/v2/projects/{key}/spec-check-results: a CI job's result of
// a check of the spec files at a commit.
type ProjectInput struct {
	Commit   string  `json:"commit"`
	Check    string  `json:"check"`
	Verdict  string  `json:"verdict"`
	Observed *string `json:"observed,omitempty"`
}

// StateInput is the body of PUT /api/v2/results/{id}/state. State retracted stops the result from
// counting, for the reason given.
type StateInput struct {
	Actor  *issues.Actor `json:"actor"`
	Reason string        `json:"reason"`
	State  string        `json:"state"`
}

// Recorded is the answer to a recorded or carried result: the stored result, its result line and,
// when the session recorded with no role, the reason.
type Recorded struct {
	Line       string `json:"line"`
	Result     Result `json:"result"`
	RoleNotice string `json:"role_notice,omitempty"`
}

// Result is one stored result of a check.
type Result struct {
	ID            string       `json:"id"`
	IssueKey      string       `json:"issue_key"`
	CheckIssueKey string       `json:"check_issue_key"`
	CheckBlockID  string       `json:"check_block_id"`
	Role          string       `json:"role"`
	CommitSHA     string       `json:"commit_sha"`
	CarriedFrom   *string      `json:"carried_from,omitempty"`
	Verdict       string       `json:"verdict"`
	Session       string       `json:"session"`
	Actor         issues.Actor `json:"actor"`
}

// StateAnswer is the answer to PUT /api/v2/results/{id}/state: the result's id and its retraction.
type StateAnswer struct {
	ID        string     `json:"id"`
	Retracted Retraction `json:"retracted"`
}

// Retraction says who retracted a result, when, and why.
type Retraction struct {
	Actor     issues.Actor `json:"actor"`
	CreatedAt string       `json:"created_at"`
	Reason    string       `json:"reason"`
}
