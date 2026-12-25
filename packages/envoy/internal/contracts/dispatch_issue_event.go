package contracts

import (
	"encoding/json"
	"slices"
	"strings"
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

// DispatchWorkflowActorScoped reports whether a public workflow event can name a foreign team.
func DispatchWorkflowActorScoped(kind string) bool {
	switch kind {
	case "workflow.task.changed", "workflow.report.accepted", "handoff.recorded", "plan.recorded":
		return true
	default:
		return false
	}
}

// DispatchWorkflowActor holds the fields that can identify the project executing a task.
type DispatchWorkflowActor struct {
	Kind, ID, Project, ActingSession string
}

// HiddenFrom reports whether the actor names a foreign project outside the recipient's scope.
func (actor DispatchWorkflowActor) HiddenFrom(source string, sees func(string) bool) bool {
	if actor.Kind != "session" {
		return false
	}
	hidden := func(project string) bool {
		return project != "" && project != source && !sees(project)
	}
	if hidden(actor.Project) {
		return true
	}
	for _, session := range []string{actor.ID, actor.ActingSession} {
		if project, daemon := strings.CutPrefix(session, "legion-daemon:"); daemon && hidden(project) {
			return true
		}
	}
	return false
}

// DispatchHiddenWorkflowActorID is the system actor shown where an event's actual actor is private.
const DispatchHiddenWorkflowActorID = "dispatch"

// DispatchEventProjection identifies an event that needs actor or payload projection.
type DispatchEventProjection string

func ProjectableDispatchEvent(kind string) DispatchEventProjection {
	if IsDispatchIssueEvent(kind) || isDispatchResultEvent(kind) || DispatchWorkflowActorScoped(kind) ||
		strings.HasPrefix(kind, "comment.") || strings.HasPrefix(kind, "suggestion.") {
		return DispatchEventProjection(kind)
	}
	return ""
}

func (projection DispatchEventProjection) Needed() bool { return projection != "" }

func (projection DispatchEventProjection) NeedsPayload() bool {
	return projection.Needed() && !DispatchWorkflowActorScoped(string(projection))
}

// Apply returns a replacement only when the event has details outside the reader's projects.
// It may change the decoded fields, not the stored JSON.
func (projection DispatchEventProjection) Apply(payload map[string]json.RawMessage, sees func(project string) bool, seesUnknownReplySource func() bool) (json.RawMessage, error) {
	if !projection.NeedsPayload() {
		return nil, nil
	}
	if IsDispatchIssueEvent(string(projection)) {
		return redactDispatchIssueEvent(string(projection), payload, sees)
	}
	if isDispatchResultEvent(string(projection)) {
		if !hiddenDispatchIssueKey(payload["issue"], sees) {
			return nil, nil
		}
		delete(payload, "issue")
		return json.Marshal(payload)
	}
	return projectDispatchCommentEvent(payload, sees, seesUnknownReplySource)
}

func hiddenDispatchIssueKey(value json.RawMessage, sees func(project string) bool) bool {
	var key string
	if len(value) == 0 || json.Unmarshal(value, &key) != nil {
		return false
	}
	project, ok := IssueProject(key)
	return ok && !sees(project)
}

func redactDispatchIssueEvent(kind string, payload map[string]json.RawMessage, sees func(project string) bool) (json.RawMessage, error) {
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

func redactEventReferences(payload map[string]json.RawMessage, sees func(string) bool) bool {
	hidden := func(key string) bool {
		project, ok := IssueProject(key)
		return ok && !sees(project)
	}
	return redactIssueEventList(payload, "references_changed", func(value json.RawMessage) bool {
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
