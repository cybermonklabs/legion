//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Rule7Snapshot struct {
	Status   string          `json:"status"`
	Labeled  *bool           `json:"labeled"`
	Parent   json.RawMessage `json:"parent"`
	Children json.RawMessage `json:"children"`
	Tasks    []struct {
		Key        string          `json:"key"`
		Role       string          `json:"role"`
		Serves     json.RawMessage `json:"serves"`
		Occurrence json.RawMessage `json:"merge_occurrence"`
		Child      json.RawMessage `json:"child"`
		Cancelled  bool            `json:"cancelled"`
	} `json:"tasks"`
	Admission *struct {
		Eligible              bool     `json:"eligible"`
		Rank                  *string  `json:"rank"`
		BlockedBy             []string `json:"blocked_by"`
		ClosedWithoutDelivery []string `json:"closed_without_delivery,omitempty"`
	} `json:"admission"`
	CIFailures []struct {
		Head  string          `json:"head"`
		Check string          `json:"check"`
		Log   json.RawMessage `json:"log_url"`
		Job   json.RawMessage `json:"job_name"`
	} `json:"ci_failures"`
}

// SeedVerifiedCloseMark gives an already closed fixture the recorded disposition a checked
// admission must see before its concurrent reopen or retry.
func SeedVerifiedCloseMark(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	SeedExec(t, database, "record a verified close of "+issue, `
		update events set payload = jsonb_set(payload, '{close,disposition}', '"verified"')
		where issue_key = $1 and type = 'issue.closed'
		  and seq = (select max(e.seq) from events e where e.issue_key = $1 and e.type = 'issue.closed')`, issue)
}
