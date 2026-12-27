package contracts

import (
	"cmp"
	"encoding/json"
	"fmt"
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

// DispatchInReplyTo is the item that the envelope of an event of kind names in in_reply_to: the question that an
// answer settles or that a reply is on, else the comment or the message that it replies to. It is empty where the
// event's payload names none.
func DispatchInReplyTo(kind string, payload map[string]any) string {
	switch kind {
	case "ask.answered", "ask.resolved":
		return nestedString(payload, "id")
	case "comment.created", "comment.answered":
		return cmp.Or(nestedString(payload, "ask_id"), nestedString(payload, "reply_to"))
	case "message.created", "message.answered":
		return nestedString(payload, "in_reply_to")
	default:
		return ""
	}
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
	case "artifact.created", "artifact.renamed", "artifact.removed", "artifact.approved", "artifact.changes_requested", "document.retired", dispatchArtifactVersion:
		return true
	default:
		return false
	}
}

// DispatchApprovalAskEvent reports whether an event can carry an approval ask row.
func DispatchApprovalAskEvent(kind string) bool {
	switch kind {
	case "ask.opened", "ask.answered", "ask.edited", "ask.resolved", "ask.handed_back", "ask.asked_of", "ask.anchor_refreshed":
		return true
	default:
		return false
	}
}

// The removal of a subscription names its session and who removed it as a follower event does.
func dispatchAskFollowerEvent(kind string) bool {
	switch kind {
	case "ask.follower_added", "ask.follower_removed", "subscription.remove_requested", "subscription.removed":
		return true
	default:
		return false
	}
}

// DispatchWorkflowActorScoped reports whether an event can name a foreign project actor.
func DispatchWorkflowActorScoped(kind string) bool {
	switch kind {
	case "workflow.task.changed", "workflow.report.accepted", "handoff.recorded", "step.recorded", dispatchPlanRecorded:
		return true
	default:
		return dispatchArtifactAttributionEvent(kind) || dispatchAskFollowerEvent(kind)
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
	for _, session := range [...]string{actor.ID, actor.ActingSession} {
		if project, daemon := strings.CutPrefix(session, LegionDaemonSessionPrefix); daemon && hidden(project) {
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
		strings.HasPrefix(kind, "ask.") || strings.HasPrefix(kind, "artifact.") ||
		strings.HasPrefix(kind, "comment.") || strings.HasPrefix(kind, "suggestion.") ||
		strings.HasPrefix(kind, "message.") || kind == "references.published" {
		return DispatchEventProjection(kind)
	}
	return ""
}

func (projection DispatchEventProjection) Needed() bool { return projection != "" }

// ActorScoped reports whether this payload carries workflow or approval attribution.
func (projection DispatchEventProjection) ActorScoped(payload map[string]json.RawMessage) bool {
	if DispatchWorkflowActorScoped(string(projection)) {
		return true
	}
	if !DispatchApprovalAskEvent(string(projection)) {
		return false
	}
	var kind string
	return json.Unmarshal(payload["kind"], &kind) == nil && kind == "approval"
}

func (projection DispatchEventProjection) NeedsPayload() bool { return projection.Needed() }

func (projection DispatchEventProjection) namesDetails() bool {
	return projection == dispatchPlanRecorded || dispatchArtifactAttributionEvent(string(projection)) ||
		dispatchAskFollowerEvent(string(projection)) ||
		projection.Needed() && !DispatchWorkflowActorScoped(string(projection))
}

// Apply returns a replacement only when the event has details outside the reader's projects.
// It may change the decoded fields, not the stored JSON. An event of any kind has its
// references_changed filtered; RedactDispatchActors hides the session actors that no kind's own
// rule names.
func (projection DispatchEventProjection) Apply(payload map[string]json.RawMessage, source string, sees func(project string) bool, seesUnknownReplySource func() bool, readsReference func(kind, id string) bool) (json.RawMessage, error) {
	changed, err := redactEventReferences(payload, sees, seesUnknownReplySource, readsReference)
	if err != nil {
		return nil, err
	}
	if projection.namesDetails() {
		projected, err := projection.applyPayload(payload, source, sees, seesUnknownReplySource)
		if err != nil || projected != nil {
			return projected, err
		}
	}
	if !changed {
		return nil, nil
	}
	return json.Marshal(payload)
}

func (projection DispatchEventProjection) applyPayload(payload map[string]json.RawMessage, source string, sees func(string) bool, seesUnknownReplySource func() bool) (json.RawMessage, error) {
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
	if projection == dispatchPlanRecorded {
		return projectDispatchPlanEvent(payload, sees)
	}
	if dispatchAskFollowerEvent(string(projection)) {
		return projectDispatchAskFollowerEvent(payload, source, sees)
	}
	if DispatchApprovalAskEvent(string(projection)) {
		if !projection.ActorScoped(payload) {
			return nil, nil
		}
		changed := false
		for _, field := range [...]string{"author", "edited_by"} {
			hidden, err := dispatchArtifactActorHidden(payload[field], source, sees)
			if err != nil {
				return nil, err
			}
			if hidden {
				payload[field] = json.RawMessage(`{"kind":"system","id":"` + DispatchHiddenWorkflowActorID + `"}`)
				changed = true
			}
		}
		for _, nested := range []struct{ outer, inner, actor string }{{"approval", "approved", "by"}, {"resolution", "", "actor"}} {
			var outer map[string]json.RawMessage
			if raw := payload[nested.outer]; len(raw) != 0 {
				if err := json.Unmarshal(raw, &outer); err != nil {
					return nil, err
				}
			}
			fields := outer
			if nested.inner != "" {
				fields = nil
				if raw := outer[nested.inner]; len(raw) != 0 {
					if err := json.Unmarshal(raw, &fields); err != nil {
						return nil, err
					}
				}
			}
			hidden, err := dispatchArtifactActorHidden(fields[nested.actor], source, sees)
			if err != nil {
				return nil, err
			}
			if !hidden {
				continue
			}
			fields[nested.actor] = json.RawMessage(`{"kind":"system","id":"` + DispatchHiddenWorkflowActorID + `"}`)
			if nested.inner != "" {
				outer[nested.inner], err = json.Marshal(fields)
				if err != nil {
					return nil, err
				}
			}
			payload[nested.outer], err = json.Marshal(outer)
			if err != nil {
				return nil, err
			}
			changed = true
		}
		if !changed {
			return nil, nil
		}
		return json.Marshal(payload)
	}
	if dispatchArtifactAttributionEvent(string(projection)) {
		return projectDispatchArtifactEvent(projection, payload, source, sees)
	}
	followersChanged, err := projectDispatchApprovalFollowers(payload, source, sees)
	if err != nil {
		return nil, err
	}
	projected, err := projectDispatchCommentEvent(payload, sees, seesUnknownReplySource)
	if err != nil || projected != nil || !followersChanged {
		return projected, err
	}
	return json.Marshal(payload)
}

func projectDispatchAskFollowerEvent(payload map[string]json.RawMessage, source string, sees func(string) bool) (json.RawMessage, error) {
	var follower string
	_ = json.Unmarshal(payload["session_id"], &follower)
	byHidden, err := dispatchArtifactActorHidden(payload["by"], source, sees)
	if err != nil {
		return nil, err
	}
	changed := false
	omitFollower := follower != "" && (DispatchWorkflowActor{Kind: "session", ID: follower}).HiddenFrom(source, sees)
	if byHidden {
		if follower != "" && !omitFollower {
			var actor struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			}
			if json.Unmarshal(payload["by"], &actor) == nil && actor.Kind == "session" && actor.ID == follower {
				omitFollower = true
			}
		}
		payload["by"] = json.RawMessage(`{"kind":"system","id":"` + DispatchHiddenWorkflowActorID + `"}`)
		changed = true
	}
	if omitFollower {
		delete(payload, "session_id")
		changed = true
	}
	if !changed {
		return nil, nil
	}
	return json.Marshal(payload)
}

func projectDispatchApprovalFollowers(payload map[string]json.RawMessage, source string, sees func(string) bool) (bool, error) {
	raw, held := payload["approval_followers"]
	if !held {
		return false, nil
	}
	var followers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &followers); err != nil {
		return false, err
	}
	hidden := make(map[string]bool)
	for session, rawActor := range followers {
		concealed, err := dispatchArtifactActorHidden(rawActor, source, sees)
		if err != nil {
			return false, err
		}
		if !concealed {
			continue
		}
		var actor struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		}
		if json.Unmarshal(rawActor, &actor) == nil && actor.Kind == "session" && actor.ID == session {
			hidden[session] = true
		}
	}
	var sessions []string
	if err := json.Unmarshal(payload["ask_sessions"], &sessions); err != nil {
		return false, err
	}
	sessions = slices.DeleteFunc(sessions, func(session string) bool { return hidden[session] })
	payload["ask_sessions"], _ = json.Marshal(sessions)
	delete(payload, "approval_followers")
	return true, nil
}

func projectDispatchArtifactEvent(projection DispatchEventProjection, payload map[string]json.RawMessage, source string, sees func(string) bool) (json.RawMessage, error) {
	if projection == "document.retired" {
		var approval map[string]json.RawMessage
		if raw := payload["superseded_approval"]; len(raw) != 0 {
			if err := json.Unmarshal(raw, &approval); err != nil {
				return nil, err
			}
		}
		hidden, err := dispatchArtifactActorHidden(approval["approved_by"], source, sees)
		if err != nil {
			return nil, err
		}
		if !hidden {
			return nil, nil
		}
		if hidden {
			approval["approved_by"] = json.RawMessage(`{"kind":"system","id":"` + DispatchHiddenWorkflowActorID + `"}`)
			payload["superseded_approval"], err = json.Marshal(approval)
			if err != nil {
				return nil, err
			}
		}
		return json.Marshal(payload)
	}
	if projection == "artifact.approved" || projection == "artifact.changes_requested" {
		hidden, err := dispatchArtifactActorHidden(payload["actor"], source, sees)
		if err != nil {
			return nil, err
		}
		changed := false
		if hidden {
			payload["actor"] = json.RawMessage(`{"kind":"system","id":"` + DispatchHiddenWorkflowActorID + `"}`)
			changed = true
		}
		if hiddenDispatchIssueKey(payload["parent_issue_key"], sees) {
			delete(payload, "parent_issue_key")
			changed = true
		}
		if !changed {
			return nil, nil
		}
		return json.Marshal(payload)
	}
	if projection == dispatchArtifactVersion {
		version, err := projectDispatchVersionAuthors(payload["version"], source, sees)
		if err != nil {
			return nil, err
		}
		if version == nil {
			return nil, nil
		}
		payload["version"] = version
		return json.Marshal(payload)
	}
	var err error
	var artifact map[string]json.RawMessage
	if raw := payload["artifact"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &artifact); err != nil {
			return nil, err
		}
	}
	actorsChanged := false
	for _, field := range [...]string{"created_by", "deleted_by"} {
		hidden, err := dispatchArtifactActorHidden(artifact[field], source, sees)
		if err != nil {
			return nil, err
		}
		if hidden {
			artifact[field] = json.RawMessage(`{"kind":"system","id":"` + DispatchHiddenWorkflowActorID + `"}`)
			actorsChanged = true
		}
	}
	if raw := artifact["approval"]; len(raw) != 0 {
		var approval map[string]json.RawMessage
		if err := json.Unmarshal(raw, &approval); err != nil {
			return nil, err
		}
		changed := false
		for _, field := range [...]string{"by", "requested_by"} {
			hidden, err := dispatchArtifactActorHidden(approval[field], source, sees)
			if err != nil {
				return nil, err
			}
			if hidden {
				approval[field] = json.RawMessage(`{"kind":"system","id":"` + DispatchHiddenWorkflowActorID + `"}`)
				changed = true
			}
		}
		if changed {
			artifact["approval"], err = json.Marshal(approval)
			if err != nil {
				return nil, err
			}
			actorsChanged = true
		}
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
	if !actorsChanged && !versionsChanged {
		return nil, nil
	}
	if versionsChanged {
		artifact["versions"], err = json.Marshal(versions)
		if err != nil {
			return nil, err
		}
	}
	if actorsChanged || versionsChanged {
		payload["artifact"], err = json.Marshal(artifact)
		if err != nil {
			return nil, err
		}
	}
	return json.Marshal(payload)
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
	return json.Marshal(version)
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

func redactEventReferences(payload map[string]json.RawMessage, sees func(string) bool, seesUnknownSource func() bool, readsReference func(kind, id string) bool) (bool, error) {
	raw := payload["references_changed"]
	if len(raw) == 0 {
		return false, nil
	}
	var values []json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return false, err
	}
	kept := values[:0]
	for _, value := range values {
		var reference DispatchReference
		if err := json.Unmarshal(value, &reference); err != nil {
			return false, err
		}
		if reference.Kind == "" {
			return false, fmt.Errorf("reference change has no kind")
		}
		if project := reference.NamedProject(); project != "" {
			if !sees(project) {
				continue
			}
		} else if readsReference != nil {
			kind, id := reference.Item()
			if !readsReference(kind, id) {
				continue
			}
		} else if seesUnknownSource == nil || !seesUnknownSource() {
			continue
		}
		kept = append(kept, value)
	}
	if len(kept) == len(values) {
		return false, nil
	}
	payload["references_changed"], _ = json.Marshal(kept)
	return true, nil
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

func projectDispatchPlanEvent(payload map[string]json.RawMessage, sees func(string) bool) (json.RawMessage, error) {
	raw, present := payload["tasks"]
	if !present {
		return nil, nil
	}
	var tasks []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &tasks); err != nil {
		return nil, err
	}
	changed := false
	for _, task := range tasks {
		projected, err := projectDispatchPlanTask(task, sees)
		if err != nil {
			return nil, err
		}
		changed = changed || projected
	}
	if !changed {
		return nil, nil
	}
	payload["tasks"], _ = json.Marshal(tasks)
	return json.Marshal(payload)
}

func projectDispatchPlanTask(task map[string]json.RawMessage, sees func(string) bool) (bool, error) {
	changed := hiddenDispatchIssueKey(task["child_issue"], sees)
	if changed {
		delete(task, "child_issue")
	}
	hiddenNeeds := make(map[string]bool)
	for _, field := range [...]string{"qualified_needs", "dependency_inputs"} {
		raw, present := task[field]
		if !present {
			continue
		}
		var references []json.RawMessage
		if err := json.Unmarshal(raw, &references); err != nil {
			return false, err
		}
		kept := references[:0]
		for _, item := range references {
			var target struct {
				Issue     string `json:"issue"`
				Reference string `json:"reference"`
			}
			if err := json.Unmarshal(item, &target); err != nil {
				return false, err
			}
			project, known := IssueProject(target.Issue)
			if !known || field == "qualified_needs" && target.Reference == "" {
				return false, fmt.Errorf("unreadable plan target in %s", field)
			}
			if sees(project) {
				kept = append(kept, item)
			} else if field == "qualified_needs" {
				hiddenNeeds[target.Reference] = true
			}
		}
		if len(kept) != len(references) {
			task[field], _ = json.Marshal(kept)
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
			task["needs"], _ = json.Marshal(kept)
			changed = true
		}
	}
	return changed, nil
}
