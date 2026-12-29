package contracts

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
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

// DispatchWorkflowActor holds the fields that can identify the project executing a task. Owner is
// the person that the agent works for, and ReaderOwns says that this is whoever reads the record.
type DispatchWorkflowActor struct {
	Kind, ID, Project, ActingSession, Owner string
	ReaderOwns                              bool
}

// Sessions are the ids that the actor gives for its agent.
func (actor DispatchWorkflowActor) Sessions() []string {
	return slices.DeleteFunc([]string{actor.ID, actor.ActingSession}, func(id string) bool { return id == "" })
}

// Projects are the projects that the actor itself names: its own, and that of a project's daemon.
func (actor DispatchWorkflowActor) Projects() []string {
	projects := []string{actor.Project}
	for _, session := range actor.Sessions() {
		project, _ := strings.CutPrefix(session, LegionDaemonSessionPrefix)
		if project != session {
			projects = append(projects, project)
		}
	}
	return slices.DeleteFunc(projects, func(project string) bool { return project == "" })
}

// HiddenFrom reports whether the actor names a foreign project outside the recipient's scope.
func (actor DispatchWorkflowActor) HiddenFrom(source string, sees func(string) bool) bool {
	if actor.Kind != "session" {
		return false
	}
	return slices.ContainsFunc(actor.Projects(), func(project string) bool { return project != source && !sees(project) })
}

// DispatchHiddenWorkflowActorID is the system actor shown where an event's actual actor is private.
const DispatchHiddenWorkflowActorID = "dispatch"

// DispatchEventProjection identifies an event that needs actor or payload projection.
type DispatchEventProjection string

func ProjectableDispatchEvent(kind string) DispatchEventProjection {
	if IsDispatchIssueEvent(kind) || DispatchWorkflowActorScoped(kind) ||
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
// It may change the decoded fields, not stored, the JSON they were decoded from, whose member
// order the replacement keeps. An event of any kind has its references_changed filtered, and the
// member goes with its last entry: the event of a text that names no item has none. The members
// that name a kind past the cap go too, unless the reader sees every project or is a full member,
// for whom sees("") holds, and the kind's public items that they still see pass the cap.
// RedactDispatchActors hides the session actors that no kind's own rule names. readsReference judges
// a named item whose project the event does not establish. A caller that cannot read items passes
// nil, and seesUnknownReplySource then judges that item.
func (projection DispatchEventProjection) Apply(stored json.RawMessage, payload map[string]json.RawMessage, source string, sees func(project string) bool, seesUnknownReplySource func() bool, readsReference func(kind, id string) bool) (json.RawMessage, error) {
	return projection.Judged(stored, payload, hiddenFrom(source, sees), sees, seesUnknownReplySource, readsReference)
}

// Judged is Apply for a caller that decides itself which agents it hides from the reader.
func (projection DispatchEventProjection) Judged(stored json.RawMessage, payload map[string]json.RawMessage, hides func(DispatchWorkflowActor) bool, sees func(project string) bool, seesUnknownReplySource func() bool, readsReference func(kind, id string) bool) (json.RawMessage, error) {
	changed, err := redactEventReferences(payload, sees, seesUnknownReplySource, readsReference)
	if err != nil {
		return nil, err
	}
	if projection.namesDetails() {
		detailed, err := projection.redactDetails(payload, hides, sees, seesUnknownReplySource)
		if err != nil {
			return nil, err
		}
		changed = changed || detailed
	}
	if !changed {
		return nil, nil
	}
	return EncodeInStoredOrder(stored, payload)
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

func (projection DispatchEventProjection) redactDetails(payload map[string]json.RawMessage, hides func(DispatchWorkflowActor) bool, sees func(string) bool, seesUnknownReplySource func() bool) (bool, error) {
	if IsDispatchIssueEvent(string(projection)) {
		return redactDispatchIssueEvent(string(projection), payload, sees)
	}
	if projection == dispatchPlanRecorded {
		return projectDispatchPlanEvent(payload, sees)
	}
	if dispatchAskFollowerEvent(string(projection)) {
		return projectDispatchAskFollowerEvent(payload, hides)
	}
	if DispatchApprovalAskEvent(string(projection)) {
		return projection.redactApprovalAsk(payload, hides)
	}
	if dispatchArtifactAttributionEvent(string(projection)) {
		return projectDispatchArtifactEvent(projection, payload, hides, sees)
	}
	followersChanged, err := projectDispatchApprovalFollowers(payload, hides)
	if err != nil {
		return false, err
	}
	changed, err := projectDispatchCommentEvent(payload, sees, seesUnknownReplySource)
	return changed || followersChanged, err
}

func (projection DispatchEventProjection) redactApprovalAsk(payload map[string]json.RawMessage, hides func(DispatchWorkflowActor) bool) (bool, error) {
	if !projection.ActorScoped(payload) {
		return false, nil
	}
	changed, err := hideDispatchArtifactActors(payload, hides, "author", "edited_by")
	if err != nil {
		return false, err
	}
	approvalChanged, err := rewriteObject(payload, "approval", func(approval map[string]json.RawMessage) (bool, error) {
		return rewriteObject(approval, "approved", func(approved map[string]json.RawMessage) (bool, error) {
			return hideDispatchArtifactActors(approved, hides, "by")
		})
	})
	if err != nil {
		return false, err
	}
	resolutionChanged, err := rewriteObject(payload, "resolution", func(resolution map[string]json.RawMessage) (bool, error) {
		return hideDispatchArtifactActors(resolution, hides, "actor")
	})
	return changed || approvalChanged || resolutionChanged, err
}

func rewriteObject(fields map[string]json.RawMessage, field string, rewrite func(map[string]json.RawMessage) (bool, error)) (bool, error) {
	raw := fields[field]
	if len(raw) == 0 {
		return false, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return false, err
	}
	changed, err := rewrite(object)
	if err != nil || !changed {
		return false, err
	}
	fields[field], err = EncodeInStoredOrder(raw, object)
	return err == nil, err
}

func hideDispatchArtifactActors(fields map[string]json.RawMessage, hides func(DispatchWorkflowActor) bool, names ...string) (bool, error) {
	changed := false
	for _, name := range names {
		hidden, err := dispatchArtifactActorHidden(fields[name], hides)
		if err != nil {
			return false, err
		}
		if hidden {
			fields[name] = json.RawMessage(dispatchHiddenActorJSON)
			changed = true
		}
	}
	return changed, nil
}

func projectDispatchAskFollowerEvent(payload map[string]json.RawMessage, hides func(DispatchWorkflowActor) bool) (bool, error) {
	var follower string
	_ = json.Unmarshal(payload["session_id"], &follower)
	byHidden, err := dispatchArtifactActorHidden(payload["by"], hides)
	if err != nil {
		return false, err
	}
	changed := false
	omitFollower := follower != "" && hides(DispatchWorkflowActor{Kind: "session", ID: follower})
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
		payload["by"] = json.RawMessage(dispatchHiddenActorJSON)
		changed = true
	}
	if omitFollower {
		delete(payload, "session_id")
		changed = true
	}
	return changed, nil
}

func projectDispatchApprovalFollowers(payload map[string]json.RawMessage, hides func(DispatchWorkflowActor) bool) (bool, error) {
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
		concealed, err := dispatchArtifactActorHidden(rawActor, hides)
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

func projectDispatchArtifactEvent(projection DispatchEventProjection, payload map[string]json.RawMessage, hides func(DispatchWorkflowActor) bool, sees func(string) bool) (bool, error) {
	switch projection {
	case "document.retired":
		return rewriteObject(payload, "superseded_approval", func(approval map[string]json.RawMessage) (bool, error) {
			return hideDispatchArtifactActors(approval, hides, "approved_by")
		})
	case "artifact.approved", "artifact.changes_requested":
		changed, err := hideDispatchArtifactActors(payload, hides, "actor")
		if err != nil {
			return false, err
		}
		if hiddenDispatchIssueKey(payload["parent_issue_key"], sees) {
			delete(payload, "parent_issue_key")
			changed = true
		}
		return changed, nil
	case dispatchArtifactVersion:
		return hideDispatchVersionAuthors(payload, "version", hides)
	}
	return rewriteObject(payload, "artifact", func(artifact map[string]json.RawMessage) (bool, error) {
		changed, err := hideDispatchArtifactActors(artifact, hides, "created_by", "deleted_by")
		if err != nil {
			return false, err
		}
		approvalChanged, err := rewriteObject(artifact, "approval", func(approval map[string]json.RawMessage) (bool, error) {
			return hideDispatchArtifactActors(approval, hides, "by", "requested_by")
		})
		if err != nil {
			return false, err
		}
		changed = changed || approvalChanged
		var versions []json.RawMessage
		if raw := artifact["versions"]; len(raw) != 0 {
			if err := json.Unmarshal(raw, &versions); err != nil {
				return false, err
			}
		}
		versionsChanged := false
		for i := range versions {
			version := map[string]json.RawMessage{"version": versions[i]}
			hidden, err := hideDispatchVersionAuthors(version, "version", hides)
			if err != nil {
				return false, err
			}
			if hidden {
				versions[i], versionsChanged = version["version"], true
			}
		}
		if versionsChanged {
			if artifact["versions"], err = json.Marshal(versions); err != nil {
				return false, err
			}
		}
		return changed || versionsChanged, nil
	})
}

func hideDispatchVersionAuthors(fields map[string]json.RawMessage, field string, hides func(DispatchWorkflowActor) bool) (bool, error) {
	return rewriteObject(fields, field, func(version map[string]json.RawMessage) (bool, error) {
		if len(version["authors"]) == 0 {
			return false, nil
		}
		var authors []json.RawMessage
		if err := json.Unmarshal(version["authors"], &authors); err != nil {
			return false, err
		}
		visible := authors[:0]
		for _, author := range authors {
			hidden, err := dispatchArtifactActorHidden(author, hides)
			if err != nil {
				return false, err
			}
			if !hidden {
				visible = append(visible, author)
			}
		}
		if len(visible) == len(authors) {
			return false, nil
		}
		var err error
		version["authors"], err = json.Marshal(visible)
		return err == nil, err
	})
}

func dispatchArtifactActorHidden(raw json.RawMessage, hides func(DispatchWorkflowActor) bool) (bool, error) {
	if len(raw) == 0 {
		return false, nil
	}
	actor, err := decodeDispatchActor(raw)
	if err != nil {
		return false, err
	}
	return hides(actor), nil
}

func decodeDispatchActor(raw json.RawMessage) (DispatchWorkflowActor, error) {
	var fields struct {
		Kind    string          `json:"kind"`
		ID      string          `json:"id"`
		Project string          `json:"project"`
		Owner   json.RawMessage `json:"owner"`
		Act     struct {
			Session string `json:"session"`
		} `json:"act"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return DispatchWorkflowActor{}, err
	}
	actor := DispatchWorkflowActor{Kind: fields.Kind, ID: fields.ID, Project: fields.Project, ActingSession: fields.Act.Session}
	_ = json.Unmarshal(fields.Owner, &actor.Owner)
	return actor, nil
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

// hideAttributionReason replaces the reason of an attribution event where it names an issue outside sees. The reason of a
// move to such an issue goes too: it can quote a branch that names the issue in lower case, which is no key.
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

func redactDispatchIssueEvent(kind string, payload map[string]json.RawMessage, sees func(project string) bool) (bool, error) {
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
				return false, err
			}
			payload["forced"] = encoded
			changed = true
		}
	}
	return changed, nil
}

func redactEventReferences(payload map[string]json.RawMessage, sees func(string) bool, seesUnknownSource func() bool, readsReference func(kind, id string) bool) (bool, error) {
	seesEverything := func() bool { return seesUnknownSource != nil && seesUnknownSource() }
	changed := false
	if _, cut := payload[referencesChangedTruncated]; cut && !seesEverything() {
		if err := keepPublicCuts(payload, sees); err != nil {
			return false, err
		}
		changed = true
	}
	raw := payload[referencesChanged]
	if len(raw) == 0 {
		return changed, nil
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
		} else if !seesEverything() {
			continue
		}
		kept = append(kept, value)
	}
	if len(kept) == len(values) {
		return changed, nil
	}
	if len(kept) == 0 {
		delete(payload, referencesChanged)
		return true, nil
	}
	payload[referencesChanged], _ = json.Marshal(kept)
	return true, nil
}

// HideReferenceCuts takes the kinds that a payload names as cut at the limit out of it, but for those whose items in the
// projects that sees accepts pass the limit alone. It reports whether the payload named any.
func HideReferenceCuts(payload map[string]json.RawMessage, sees func(string) bool) (bool, error) {
	if _, cut := payload[referencesChangedTruncated]; !cut {
		return false, nil
	}
	return true, keepPublicCuts(payload, sees)
}

func keepPublicCuts(payload map[string]json.RawMessage, sees func(string) bool) error {
	var kinds []string
	var projects map[string]map[string]int
	if raw := payload[referencesChangedTruncatedProjects]; len(raw) != 0 && sees("") {
		if err := json.Unmarshal(raw, &projects); err != nil {
			return err
		}
		if err := json.Unmarshal(payload[referencesChangedTruncatedKinds], &kinds); err != nil {
			return err
		}
	}
	delete(payload, referencesChangedTruncatedProjects)
	told := slices.DeleteFunc(slices.Clone(kinds), func(kind string) bool {
		seen := 0
		for project, count := range projects[kind] {
			if sees(project) {
				seen += count
			}
		}
		return seen <= CountedReferenceLimit
	})
	switch len(told) {
	case 0:
		delete(payload, referencesChangedTruncated)
		delete(payload, referencesChangedTruncatedKinds)
	case len(kinds):
	default:
		payload[referencesChangedTruncatedKinds], _ = json.Marshal(told)
	}
	return nil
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

func projectDispatchPlanEvent(payload map[string]json.RawMessage, sees func(string) bool) (bool, error) {
	raw, present := payload["tasks"]
	if !present {
		return false, nil
	}
	var tasks []json.RawMessage
	if err := json.Unmarshal(raw, &tasks); err != nil {
		return false, err
	}
	changed := false
	for i := range tasks {
		task := map[string]json.RawMessage{"task": tasks[i]}
		hidden, err := rewriteObject(task, "task", func(fields map[string]json.RawMessage) (bool, error) {
			return projectDispatchPlanTask(fields, sees)
		})
		if err != nil {
			return false, err
		}
		if hidden {
			tasks[i], changed = task["task"], true
		}
	}
	if changed {
		payload["tasks"], _ = json.Marshal(tasks)
	}
	return changed, nil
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
