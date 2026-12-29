package contracts

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/prtext"
)

// DispatchPayloadSummary is the one-line summary in an outbox envelope. A listener uses the
// projected detail when the original event text is not visible to its recipient.
func DispatchPayloadSummary(owner, kind, detail string) string {
	summary := owner + " " + strings.ReplaceAll(kind, ".", " ")
	if detail != "" {
		summary += ": " + detail
	}
	summary = strings.Join(strings.Fields(summary), " ")
	var runes int
	for index := range summary {
		if runes == 160 {
			return string([]rune(summary[:index]))
		}
		runes++
	}
	return summary
}

func IsDispatchIssueEvent(kind string) bool { return strings.HasPrefix(kind, "issue.") }

func isDispatchResultEvent(kind string) bool {
	return kind == "result.recorded" || kind == "result.retracted"
}

// DispatchEventProjection selects the redactor for a Dispatch event. The zero value does not
// project; the caller can forward its payload without decoding it.
type DispatchEventProjection string

func ProjectableDispatchEvent(kind string) DispatchEventProjection {
	if IsDispatchIssueEvent(kind) || isDispatchResultEvent(kind) ||
		strings.HasPrefix(kind, "comment.") || strings.HasPrefix(kind, "suggestion.") {
		return DispatchEventProjection(kind)
	}
	return ""
}

func (projection DispatchEventProjection) Needed() bool { return projection != "" }

// Apply returns a replacement only when the event has details outside the reader's projects.
// It may change the decoded fields, not stored, the JSON they were decoded from, whose member
// order the replacement keeps.
func (projection DispatchEventProjection) Apply(stored json.RawMessage, payload map[string]json.RawMessage, sees func(project string) bool, seesUnknownReplySource func() bool) (json.RawMessage, error) {
	if !projection.Needed() {
		return nil, nil
	}
	if IsDispatchIssueEvent(string(projection)) {
		return redactDispatchIssueEvent(string(projection), stored, payload, sees)
	}
	if isDispatchResultEvent(string(projection)) {
		if !hiddenDispatchIssueKey(payload["issue"], sees) {
			return nil, nil
		}
		delete(payload, "issue")
		return EncodeInStoredOrder(stored, payload)
	}
	return projectDispatchCommentEvent(stored, payload, sees, seesUnknownReplySource)
}

// EncodeInStoredOrder encodes members in the order of stored, the object they were decoded from,
// so that a redacted object has the shape of one with nothing to redact. A name that stored repeats
// is written once, where it first stands. A member that stored does not hold comes last.
func EncodeInStoredOrder(stored []byte, members map[string]json.RawMessage) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(stored))
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(members))
	listed := make(map[string]bool, len(members))
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		if name := name.(string); !listed[name] {
			listed[name] = true
			names = append(names, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if !listed[name] {
			names = append(names, name)
		}
	}
	encoded := append(make([]byte, 0, len(stored)), '{')
	for _, name := range names {
		value, kept := members[name]
		if !kept {
			continue
		}
		if len(encoded) > 1 {
			encoded = append(encoded, ',')
		}
		text, err := json.Marshal(name)
		if err != nil {
			return nil, err
		}
		encoded = append(append(append(encoded, text...), ':'), value...)
	}
	return append(encoded, '}'), nil
}

func hiddenDispatchIssueKey(value json.RawMessage, sees func(project string) bool) bool {
	var key string
	if len(value) == 0 || json.Unmarshal(value, &key) != nil {
		return false
	}
	project, ok := IssueProject(key)
	return ok && !sees(project)
}

const hiddenAttributionReason = "the source of this change is not shown"

// A move to a hidden issue can quote a branch that names the issue in lower case, which is no key.
func hideAttributionReason(payload map[string]json.RawMessage, sees func(project string) bool) bool {
	var reason string
	if json.Unmarshal(payload["reason"], &reason) != nil {
		return false
	}
	hidden := func(key string) bool {
		project, ok := IssueProject(key)
		return ok && !sees(project)
	}
	if !hiddenDispatchIssueKey(payload["to"], sees) && !slices.ContainsFunc(prtext.Keys(reason), hidden) {
		return false
	}
	payload["reason"] = json.RawMessage(`"` + hiddenAttributionReason + `"`)
	return true
}

func redactDispatchIssueEvent(kind string, stored json.RawMessage, payload map[string]json.RawMessage, sees func(project string) bool) (json.RawMessage, error) {
	hidden := func(key string) bool {
		project, ok := IssueProject(key)
		return ok && !sees(project)
	}
	hiddenKey := func(value json.RawMessage) bool { return hiddenDispatchIssueKey(value, sees) }
	changed := false
	nullKey := func(field string) {
		if !hiddenKey(payload[field]) {
			return
		}
		payload[field] = json.RawMessage(`null`)
		changed = true
	}
	nullKey("parent")
	nullKey("priority_from")
	if kind == "issue.pull_request_attribution_changed" {
		changed = hideAttributionReason(payload, sees) || changed
		nullKey("from")
		nullKey("to")
	}
	for _, field := range [...]string{"ancestors", "blocked_by", "needs"} {
		changed = redactIssueEventList(payload, field, hiddenKey) || changed
	}
	changed = redactEventReferences(payload, sees) || changed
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
			encoded, err := EncodeInStoredOrder(raw, forced)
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
	return EncodeInStoredOrder(stored, payload)
}

func redactEventReferences(payload map[string]json.RawMessage, sees func(string) bool) bool {
	hidden := func(key string) bool {
		project, ok := IssueProject(key)
		return ok && !sees(project)
	}
	redacted := redactIssueEventList(payload, "references_changed", func(value json.RawMessage) bool {
		var reference struct {
			Kind     string `json:"kind"`
			ID       string `json:"id"`
			IssueKey string `json:"issue_key"`
			Ref      string `json:"ref"`
		}
		if json.Unmarshal(value, &reference) != nil {
			return false
		}
		if (reference.Kind == "issue" && hidden(reference.ID)) || hidden(reference.IssueKey) {
			return true
		}
		address, dispatch := strings.CutPrefix(reference.Ref, "dispatch://")
		if dispatch && hiddenDispatchAddress(address, sees) {
			return true
		}
		return reference.Kind == "block" && hiddenDispatchAddress(reference.ID, sees)
	})
	if redacted && string(payload["references_changed"]) == "[]" {
		delete(payload, "references_changed")
	}
	return redacted
}

func hiddenDispatchAddress(address string, sees func(string) bool) bool {
	owner, path, found := strings.Cut(address, "/")
	if !found {
		return false
	}
	if project, ok := IssueProject(owner); ok {
		return !sees(project)
	}
	return strings.HasPrefix(path, "artifact/") && projectKey.MatchString(owner) && !sees(owner)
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
	payload[field], _ = json.Marshal(kept)
	return true
}
