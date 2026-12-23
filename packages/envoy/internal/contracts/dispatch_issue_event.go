package contracts

import (
	"encoding/json"
	"slices"
	"strings"
)

func IsDispatchIssueEvent(kind string) bool { return strings.HasPrefix(kind, "issue.") }

// RedactDispatchIssueEvent returns a replacement only when an issue event names a relationship
// outside the reader's projects. It may change the decoded fields, not the stored JSON.
func RedactDispatchIssueEvent(kind string, payload map[string]json.RawMessage, sees func(project string) bool) (json.RawMessage, error) {
	hidden := func(key string) bool {
		project, ok := IssueProject(key)
		return ok && !sees(project)
	}
	hiddenKey := func(value json.RawMessage) bool {
		var key string
		return len(value) > 0 && json.Unmarshal(value, &key) == nil && hidden(key)
	}
	changed := false
	nullKey := func(field string) bool {
		if !hiddenKey(payload[field]) {
			return false
		}
		payload[field] = json.RawMessage(`null`)
		changed = true
		return true
	}
	nullKey("parent")
	if nullKey("priority_from") {
		if _, reported := payload["resolved_priority"]; reported {
			payload["resolved_priority"] = json.RawMessage(`null`)
		}
	}
	if kind == "issue.pull_request_attribution_changed" {
		nullKey("from")
		nullKey("to")
	}
	for _, field := range [...]string{"ancestors", "blocked_by", "needs"} {
		changed = redactIssueEventList(payload, field, hiddenKey) || changed
	}
	changed = redactEventReferences(payload, hidden) || changed
	if raw := payload["cause"]; len(raw) != 0 {
		var cause struct{ Issue string }
		if json.Unmarshal(raw, &cause) == nil && hidden(cause.Issue) {
			delete(payload, "cause")
			changed = true
		}
	}
	if raw := payload["forced"]; len(raw) != 0 {
		var forced map[string]json.RawMessage
		if json.Unmarshal(raw, &forced) == nil && redactIssueEventList(forced, "past", hiddenKey) {
			encoded, err := json.Marshal(forced)
			if err != nil {
				return nil, err
			}
			payload["forced"] = encoded
			changed = true
		}
	}
	if !changed {
		return nil, nil
	}
	return json.Marshal(payload)
}

func redactEventReferences(payload map[string]json.RawMessage, hidden func(string) bool) bool {
	return redactIssueEventList(payload, "references_changed", func(value json.RawMessage) bool {
		var reference struct {
			Kind     string `json:"kind"`
			ID       string `json:"id"`
			IssueKey string `json:"issue_key"`
		}
		return json.Unmarshal(value, &reference) == nil &&
			(reference.Kind == "issue" && hidden(reference.ID) || hidden(reference.IssueKey))
	})
}

func redactIssueEventList(payload map[string]json.RawMessage, field string, hidden func(json.RawMessage) bool) bool {
	raw := payload[field]
	if len(raw) == 0 {
		return false
	}
	var values []json.RawMessage
	if json.Unmarshal(raw, &values) != nil || len(values) == 0 {
		return false
	}
	kept := slices.DeleteFunc(values, hidden)
	if len(kept) == len(values) {
		return false
	}
	// These elements were already decoded as JSON, so encoding the slice cannot fail.
	payload[field], _ = json.Marshal(kept)
	return true
}
