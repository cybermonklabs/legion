//go:build testhooks

package apitest

import (
	"encoding/json"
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
