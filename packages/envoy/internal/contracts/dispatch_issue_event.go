package contracts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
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

const (
	dispatchPlanRecorded    = "plan.recorded"
	dispatchArtifactVersion = "artifact.version"
)

func dispatchArtifactAttributionEvent(kind string) bool {
	switch kind {
	case "artifact.created", "artifact.renamed", "artifact.removed", dispatchArtifactVersion:
		return true
	default:
		return false
	}
}

// DispatchWorkflowActorScoped reports whether an event can name a foreign project actor.
func DispatchWorkflowActorScoped(kind string) bool {
	switch kind {
	case "workflow.task.changed", "workflow.report.accepted", "handoff.recorded", dispatchPlanRecorded:
		return true
	default:
		return dispatchArtifactAttributionEvent(kind)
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
	return projection == dispatchPlanRecorded || dispatchArtifactAttributionEvent(string(projection)) ||
		projection.Needed() && !DispatchWorkflowActorScoped(string(projection))
}

// Apply returns a replacement only when the event has details outside the reader's projects.
// It may change the decoded fields. The replacement keeps the stored member order.
func (projection DispatchEventProjection) Apply(stored json.RawMessage, payload map[string]json.RawMessage, source string, sees func(project string) bool, seesUnknownReplySource func() bool) (json.RawMessage, error) {
	if !projection.NeedsPayload() {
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
	if projection == dispatchPlanRecorded {
		return projectDispatchPlanEvent(stored, payload, sees)
	}
	if dispatchArtifactAttributionEvent(string(projection)) {
		return projectDispatchArtifactEvent(projection, stored, payload, source, sees)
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

func projectDispatchArtifactEvent(projection DispatchEventProjection, stored json.RawMessage, payload map[string]json.RawMessage, source string, sees func(string) bool) (json.RawMessage, error) {
	referencesChanged := redactEventReferences(payload, sees)
	if projection == dispatchArtifactVersion {
		version, err := projectDispatchVersionAuthors(payload["version"], source, sees)
		if err != nil || version == nil && !referencesChanged {
			return nil, err
		}
		if version != nil {
			payload["version"] = version
		}
		return EncodeInStoredOrder(stored, payload)
	}
	raw := payload["artifact"]
	var artifact map[string]json.RawMessage
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &artifact); err != nil {
			return nil, err
		}
	}
	creatorHidden, err := dispatchArtifactActorHidden(artifact["created_by"], source, sees)
	if err != nil {
		return nil, err
	}
	if creatorHidden {
		artifact["created_by"] = json.RawMessage(`{"kind":"system","id":"` + DispatchHiddenWorkflowActorID + `"}`)
	}
	var versions []json.RawMessage
	if raw := artifact["versions"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &versions); err != nil {
			return nil, err
		}
	}
	versionsChanged := false
	for i, version := range versions {
		projected, err := projectDispatchVersionAuthors(version, source, sees)
		if err != nil {
			return nil, err
		}
		if projected != nil {
			versions[i] = projected
			versionsChanged = true
		}
	}
	if !creatorHidden && !versionsChanged {
		if !referencesChanged {
			return nil, nil
		}
		return EncodeInStoredOrder(stored, payload)
	}
	if versionsChanged {
		artifact["versions"], err = json.Marshal(versions)
		if err != nil {
			return nil, err
		}
	}
	payload["artifact"], err = EncodeInStoredOrder(raw, artifact)
	if err != nil {
		return nil, err
	}
	return EncodeInStoredOrder(stored, payload)
}

func projectDispatchVersionAuthors(raw json.RawMessage, source string, sees func(string) bool) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var version map[string]json.RawMessage
	if err := json.Unmarshal(raw, &version); err != nil {
		return nil, err
	}
	if len(version["authors"]) == 0 {
		return nil, nil
	}
	var authors []json.RawMessage
	if err := json.Unmarshal(version["authors"], &authors); err != nil {
		return nil, err
	}
	visible := authors[:0]
	for _, author := range authors {
		hidden, err := dispatchArtifactActorHidden(author, source, sees)
		if err != nil {
			return nil, err
		}
		if !hidden {
			visible = append(visible, author)
		}
	}
	if len(visible) == len(authors) {
		return nil, nil
	}
	projected, err := json.Marshal(visible)
	if err != nil {
		return nil, err
	}
	version["authors"] = projected
	return EncodeInStoredOrder(raw, version)
}

func dispatchArtifactActorHidden(raw json.RawMessage, source string, sees func(string) bool) (bool, error) {
	if len(raw) == 0 {
		return false, nil
	}
	var fields struct {
		Kind    string `json:"kind"`
		ID      string `json:"id"`
		Project string `json:"project"`
		Act     struct {
			Session string `json:"session"`
		} `json:"act"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return false, err
	}
	actor := DispatchWorkflowActor{Kind: fields.Kind, ID: fields.ID, Project: fields.Project, ActingSession: fields.Act.Session}
	return actor.HiddenFrom(source, sees), nil
}

func hiddenDispatchIssueKey(value json.RawMessage, sees func(project string) bool) bool {
	var key string
	if len(value) == 0 || json.Unmarshal(value, &key) != nil {
		return false
	}
	project, ok := IssueProject(key)
	return ok && !sees(project)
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
		nullKey("from")
		nullKey("to")
	}
	for _, field := range [...]string{"ancestors", "blocked_by", "needs", "unmet_blockers"} {
		changed = redactIssueEventList(payload, field, hiddenKey) || changed
	}
	changed = redactEventReferences(payload, sees) || changed
	if raw := payload["cause"]; len(raw) != 0 {
		var cause struct{ Issue string }
		if json.Unmarshal(raw, &cause) == nil && hidden(cause.Issue) {
			delete(payload, "cause")
			delete(payload, "reason")
			changed = true
		}
	}
	if raw := payload["close"]; kind == "issue.closed" && len(raw) != 0 {
		var close map[string]json.RawMessage
		if json.Unmarshal(raw, &close) == nil && hiddenKey(close["folded_into"]) {
			delete(close, "folded_into")
			delete(close, "reason")
			encoded, err := EncodeInStoredOrder(raw, close)
			if err != nil {
				return nil, err
			}
			payload["close"] = encoded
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

func projectDispatchPlanEvent(stored json.RawMessage, payload map[string]json.RawMessage, sees func(string) bool) (json.RawMessage, error) {
	raw, present := payload["tasks"]
	if !present {
		return nil, nil
	}
	var tasks []json.RawMessage
	if err := json.Unmarshal(raw, &tasks); err != nil {
		return nil, err
	}
	changed := false
	for i, raw := range tasks {
		var task map[string]json.RawMessage
		if err := json.Unmarshal(raw, &task); err != nil {
			return nil, err
		}
		projected, err := projectDispatchPlanTask(task, sees)
		if err != nil {
			return nil, err
		}
		if projected {
			if tasks[i], err = EncodeInStoredOrder(raw, task); err != nil {
				return nil, err
			}
			changed = true
		}
	}
	if !changed {
		return nil, nil
	}
	payload["tasks"], _ = json.Marshal(tasks)
	return EncodeInStoredOrder(stored, payload)
}

// RetainDispatchPlanList encodes a typed subsequence with the original JSON values.
func RetainDispatchPlanList[T comparable](stored json.RawMessage, kept []T) (json.RawMessage, error) {
	var elements []json.RawMessage
	if err := json.Unmarshal(stored, &elements); err != nil {
		return nil, err
	}
	retained := elements[:0]
	for _, element := range elements {
		if len(retained) == len(kept) {
			break
		}
		var value T
		if err := json.Unmarshal(element, &value); err != nil {
			return nil, err
		}
		if value == kept[len(retained)] {
			retained = append(retained, element)
		}
	}
	if len(retained) != len(kept) {
		return nil, fmt.Errorf("projected plan references are not a subsequence of the stored list")
	}
	return json.Marshal(retained)
}

func projectDispatchPlanTask(task map[string]json.RawMessage, sees func(string) bool) (bool, error) {
	changed := hiddenDispatchIssueKey(task["child_issue"], sees)
	if changed {
		delete(task, "child_issue")
	}
	hiddenNeeds := make(map[string]bool)
	for _, field := range []string{"qualified_needs", "dependency_inputs"} {
		raw, present := task[field]
		if !present {
			continue
		}
		var references []struct {
			Issue     string `json:"issue"`
			Reference string `json:"reference"`
		}
		if err := json.Unmarshal(raw, &references); err != nil {
			return false, err
		}
		kept := references[:0]
		for _, target := range references {
			project, known := IssueProject(target.Issue)
			if !known || field == "qualified_needs" && target.Reference == "" {
				return false, fmt.Errorf("unreadable plan target in %s", field)
			}
			if sees(project) {
				kept = append(kept, target)
			} else if field == "qualified_needs" {
				hiddenNeeds[target.Reference] = true
			}
		}
		if len(kept) != len(references) {
			retained, err := RetainDispatchPlanList(raw, kept)
			if err != nil {
				return false, err
			}
			task[field] = retained
			changed = true
		}
	}
	if raw, present := task["needs"]; present {
		var needs []string
		if err := json.Unmarshal(raw, &needs); err != nil {
			return false, err
		}
		kept := slices.DeleteFunc(needs, func(ref string) bool {
			if hiddenNeeds[ref] {
				return true
			}
			address, dispatch := strings.CutPrefix(ref, "dispatch://")
			issue, _, document := strings.Cut(address, "/")
			project, qualified := IssueProject(issue)
			return qualified && (dispatch || document) && !sees(project)
		})
		if len(kept) != len(needs) {
			retained, err := RetainDispatchPlanList(raw, kept)
			if err != nil {
				return false, err
			}
			task["needs"] = retained
			changed = true
		}
	}
	return changed, nil
}
