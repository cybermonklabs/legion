package intake

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type decodedMessage struct {
	Source     string
	EventID    string
	EnvelopeID string
	Fact       Fact
	Unread     []string
	LegacyName bool
	IssueKey   string
	ProjectKey string
	ClaimedSeq int64
}

var errIssueNameInNeitherForm = errors.New("issue event named in neither form of an issue's name")

type envoyEnvelope struct {
	EventID        string `json:"event_id"`
	Source         string `json:"source"`
	SourceEventID  string `json:"source_event_id"`
	Topic          string `json:"topic"`
	DedupeKey      string `json:"dedupe_key"`
	IssuedAt       int64  `json:"issued_at"`
	PayloadSummary string `json:"payload_summary"`
	Payload        string `json:"payload"`
	TraceID        string `json:"trace_id"`
}

func decodeMessage(subject, project string, data []byte, rankWatch func(string, []string) bool) (decodedMessage, error) {
	subject = intakeSubject(project, subject)
	key, legacy, issueSubject := subjectforms.IssueEventKey(subject)
	if issueSubject && !projectIssueKey(key, project) {
		if rankWatch == nil {
			return decodedMessage{LegacyName: legacy}, nil
		}
		return decodeWatchedForeignIssue(key, project, legacy, data, rankWatch), nil
	}
	var envelope envoyEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return decodedMessage{}, fmt.Errorf("decode Envoy envelope: %w", err)
	}
	if err := envelope.valid(); err != nil {
		return decodedMessage{}, err
	}

	var fact Fact
	var unread []string
	var err error
	var issueKey string
	var projectKey string
	var claimedSeq int64
	switch {
	case subject == legionWakeSubject:
		if envelope.Source != "envoy" {
			return decodedMessage{}, fmt.Errorf("the listener wake subject has envelope source %q", envelope.Source)
		}
		fact, err = decodeListenerWake(envelope.EventID, project, envelope.Payload)
	case strings.HasPrefix(subject, subjectforms.IssueTopicPrefix):
		if envelope.Source != "dispatch" {
			return decodedMessage{}, fmt.Errorf("Dispatch subject has envelope source %q", envelope.Source)
		}
		if !issueSubject {
			return decodedMessage{}, fmt.Errorf("%w: %s", errIssueNameInNeitherForm, subject)
		}
		var dispatched dispatchDecoded
		dispatched, err = decodeDispatchIssueEvent(key, project, []byte(envelope.Payload))
		fact, unread, issueKey, claimedSeq = dispatched.fact, dispatched.unread, key, dispatched.seq
	case strings.HasPrefix(subject, projectTopicPrefix):
		if envelope.Source != "dispatch" {
			return decodedMessage{}, fmt.Errorf("Dispatch subject has envelope source %q", envelope.Source)
		}
		var dispatched dispatchDecoded
		dispatched, err = decodeProjectUpdate(subject, []byte(envelope.Payload))
		fact, claimedSeq = dispatched.fact, dispatched.seq
		projectKey = projectOfSubject(subject)
	default:
		return decodedMessage{}, fmt.Errorf("unsupported durable subject %q", subject)
	}
	if err != nil {
		return decodedMessage{}, err
	}
	eventID := envelope.EventID
	switch fact.(type) {
	case ProjectUpdated, RankOrder:
		eventID = rankEventID(project, eventID)
	}
	return decodedMessage{Source: envelope.Source, EventID: eventID, EnvelopeID: envelope.EventID, Fact: fact, Unread: unread, LegacyName: legacy,
		IssueKey: issueKey, ProjectKey: projectKey, ClaimedSeq: claimedSeq}, nil
}

func rankEventID(project, eventID string) string {
	return "rank:" + project + ":" + eventID
}

func (e envoyEnvelope) valid() error {
	switch {
	case strings.TrimSpace(e.EventID) == "":
		return fmt.Errorf("Envoy envelope has no event_id")
	case strings.TrimSpace(e.Source) == "":
		return fmt.Errorf("Envoy envelope has no source")
	case strings.TrimSpace(e.SourceEventID) == "":
		return fmt.Errorf("Envoy envelope has no source_event_id")
	case strings.TrimSpace(e.Topic) == "":
		return fmt.Errorf("Envoy envelope has no topic")
	case strings.TrimSpace(e.DedupeKey) == "":
		return fmt.Errorf("Envoy envelope has no dedupe_key")
	case e.IssuedAt == 0:
		return fmt.Errorf("Envoy envelope has no issued_at")
	case strings.TrimSpace(e.PayloadSummary) == "":
		return fmt.Errorf("Envoy envelope has no payload_summary")
	case strings.TrimSpace(e.TraceID) == "":
		return fmt.Errorf("Envoy envelope has no trace_id")
	case !json.Valid([]byte(e.Payload)):
		return fmt.Errorf("Envoy envelope payload is not JSON")
	}
	return nil
}

const (
	legionSubjectPrefix = "notifications.legion."
	legionWakeSubject   = legionSubjectPrefix + "wake"
)

func decodeListenerWake(eventID, project, payload string) (Fact, error) {
	var named struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal([]byte(payload), &named) == nil && named.Kind == ListenerWakeReady {
		ready, err := listenerwire.DecodeDeliveryReady(payload)
		if err != nil {
			return nil, fmt.Errorf("decode the listener's wake report: %w", err)
		}
		return ListenerWake{Kind: ListenerWakeReady, Session: ready.Session, At: wakeReportTime(ready.At), Report: eventID}, nil
	}
	var report struct {
		Kind    string          `json:"kind"`
		Role    string          `json:"role"`
		Session string          `json:"session"`
		Topic   wakeReportTopic `json:"topic"`
		At      int64           `json:"at"`
		Kept    bool            `json:"kept"`
	}
	if err := json.Unmarshal([]byte(payload), &report); err != nil {
		return nil, fmt.Errorf("decode the listener's wake report: %w", err)
	}
	switch report.Kind {
	case ListenerWakeRole:
		role, ok := roleOfProject(report.Role, project)
		if !ok {
			return nil, nil
		}
		report.Role = role
	case ListenerWakeAgent, ListenerWakeFollowed:
		if report.Session == "" {
			return nil, nil
		}
	default:
		return nil, nil
	}
	if report.At <= 0 {
		return nil, nil
	}
	return ListenerWake{Kind: report.Kind, Role: report.Role, Session: report.Session, Topic: string(report.Topic), At: wakeReportTime(report.At), Kept: report.Kept, Report: eventID}, nil
}

func wakeReportTime(millis int64) time.Time {
	at := time.UnixMilli(millis).UTC()
	if now := time.Now().UTC(); at.After(now) {
		return now
	}
	return at
}

const maxWakeReportTopicBytes = 255

type wakeReportTopic string

func (t *wakeReportTopic) UnmarshalJSON(raw []byte) error {
	*t = ""
	var subject string
	if err := json.Unmarshal(raw, &subject); err != nil || subject == "" || len(subject) > maxWakeReportTopicBytes {
		return nil
	}
	if subject[0] == '.' || subject[len(subject)-1] == '.' || strings.Contains(subject, "..") ||
		strings.ContainsAny(subject, "*>") {
		return nil
	}
	for i := range len(subject) {
		if b := subject[i]; b < '!' || b > '~' || b == '`' {
			return nil
		}
	}
	*t = wakeReportTopic(subject)
	return nil
}

func roleOfProject(role, project string) (string, bool) {
	token, err := claim.ProjectToken(project)
	if err != nil {
		return "", false
	}
	named, name, legacy := subjectforms.CanonicalRole(role)
	return name, (legacy || named == project) && strings.HasPrefix(name, "legion-"+token+"-")
}

const keptNoticePrefix = "notifications.envoy.kept.daemon."

// KeptNoticeSource is the processed-event source a stored notice applies under (KeptNotice), its
// event id the notice's whole id.
const KeptNoticeSource = "envoy-kept-notice"

func decodeDelivery(subject string, headers nats.Header, data []byte, project string, rankWatch func(string, []string) bool) (decodedMessage, error) {
	if strings.HasPrefix(subject, keptNoticePrefix) {
		return decodeKeptNotice(subject, project, headers.Get(jetstream.MsgIDHeader), data)
	}
	if strings.HasPrefix(subject, reportPrefix) && strings.HasSuffix(subject, reportSuffix) {
		if subject != reportPrefix+project+reportSuffix {
			return decodedMessage{}, nil
		}
		return decodeReport(subject, data)
	}
	return decodeMessage(subject, project, data, rankWatch)
}

const (
	reportPrefix          = "notifications.legion."
	reportSuffix          = ".reports"
	reportDeadLetter      = "envoy.dead-letter."
	reportReceipt         = "envoy.receipt."
	reportDroppedOpening  = "Envoy dropped your message to role "
	reportDroppedFallback = "Envoy dropped it and named no cause this daemon reads"
)

// KeptCopySource is the processed-event source a listener's report of a kept role message applies under
// (KeptCopyEnded), its event id the report's event id.
const KeptCopySource = "envoy-kept-copy"

func decodeReport(subject string, data []byte) (decodedMessage, error) {
	var report listenerwire.Envelope
	if err := json.Unmarshal(data, &report); err != nil {
		return decodedMessage{}, fmt.Errorf("decode the report on %s: %w", subject, err)
	}
	ended := KeptCopyEnded{Key: report.SourceDedupeKey}
	switch {
	case !record.IsDaemonSendKey(report.SourceDedupeKey):
		return decodedMessage{}, nil
	case strings.HasPrefix(report.DedupeKey, reportDeadLetter):
		ended.Dropped = droppedCause(report.PayloadSummary)
	case strings.HasPrefix(report.DedupeKey, reportReceipt):
		ended.Taken = true
	default:
		return decodedMessage{}, nil
	}
	if report.EventID == "" {
		return decodedMessage{}, fmt.Errorf("the report %s on %s has no event id", report.DedupeKey, subject)
	}
	return decodedMessage{Source: KeptCopySource, EventID: report.EventID, EnvelopeID: report.EventID, Fact: ended}, nil
}

func droppedCause(summary string) string {
	rest, named := strings.CutPrefix(summary, reportDroppedOpening)
	_, cause, found := strings.Cut(rest, ": ")
	cause = strings.TrimSuffix(cause, ".")
	if !named || !found || cause == "" {
		return reportDroppedFallback
	}
	return cause
}

func decodeKeptNotice(subject, project, id string, data []byte) (decodedMessage, error) {
	if !strings.HasPrefix(subject, keptNoticePrefix+project+".") {
		return decodedMessage{}, nil
	}
	if id == "" {
		return decodedMessage{}, fmt.Errorf("the stored notice on %s has no %s header", subject, jetstream.MsgIDHeader)
	}
	var exception *listenerwire.RoleLaneException
	if err := json.Unmarshal(data, &exception); err != nil {
		return decodedMessage{}, fmt.Errorf("decode the stored notice %s: %w", id, err)
	}
	if exception == nil {
		return decodedMessage{}, fmt.Errorf("the stored notice %s has a null body", id)
	}
	return decodedMessage{Source: KeptNoticeSource, EventID: id, EnvelopeID: id, Fact: KeptNotice{ID: id, Exception: *exception}}, nil
}

const projectTopicPrefix = "notifications.dispatch.project."

var projectRankEventTypes = []string{"project.updated", "project.access_changed"}

func projectEventSubject(project, eventType string) string {
	return projectTopicPrefix + project + "." + eventType
}

func projectOfSubject(subject string) string {
	trimmed := strings.TrimPrefix(subject, projectTopicPrefix)
	for _, eventType := range projectRankEventTypes {
		if key, found := strings.CutSuffix(trimmed, "."+eventType); found {
			return key
		}
	}
	return trimmed
}

type projectEvent struct {
	ID      int64           `json:"id"`
	Type    string          `json:"type"`
	Project string          `json:"project"`
	Seq     int64           `json:"seq"`
	Payload json.RawMessage `json:"payload"`
}

func unmarshalProjectEvent(payload []byte) (projectEvent, error) {
	var event projectEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return projectEvent{}, fmt.Errorf("decode Dispatch project event: %w", err)
	}
	return event, nil
}

func decodeProjectUpdate(subject string, payload []byte) (dispatchDecoded, error) {
	event, err := unmarshalProjectEvent(payload)
	if err != nil {
		return dispatchDecoded{}, err
	}
	return event.decoded(subject)
}

func decodeProjectReadBack(project string, payload []byte) (dispatchDecoded, error) {
	event, err := unmarshalProjectEvent(payload)
	if err != nil {
		return dispatchDecoded{}, err
	}
	return event.decoded(projectEventSubject(project, event.Type))
}

func (event projectEvent) decoded(subject string) (dispatchDecoded, error) {
	if !slices.Contains(projectRankEventTypes, event.Type) {
		return dispatchDecoded{id: event.ID, seq: event.Seq}, nil
	}
	if !claim.IsProjectKey(event.Project) || event.Seq <= 0 || subject != projectEventSubject(event.Project, event.Type) || !isJSONObject(event.Payload) {
		return dispatchDecoded{}, fmt.Errorf("invalid Dispatch %s event", event.Type)
	}
	var project struct {
		RankRevision *int64          `json:"rank_revision"`
		Changed      []string        `json:"changed"`
		RankOrder    json.RawMessage `json:"rank_order"`
	}
	if err := json.Unmarshal(event.Payload, &project); err != nil {
		return dispatchDecoded{}, fmt.Errorf("decode Dispatch project rank revision: %w", err)
	}
	if event.Type == "project.updated" && isJSONObject(project.RankOrder) {
		var order struct {
			Revision int64    `json:"revision"`
			Keys     []string `json:"keys"`
		}
		if err := json.Unmarshal(project.RankOrder, &order); err != nil {
			return dispatchDecoded{}, fmt.Errorf("decode Dispatch project rank order: %w", err)
		}
		if order.Revision <= 0 || order.Keys == nil || project.RankRevision != nil && *project.RankRevision != order.Revision {
			return dispatchDecoded{}, fmt.Errorf("invalid Dispatch rank order of %s at revision %d", event.Project, order.Revision)
		}
		return dispatchDecoded{fact: RankOrder{Project: event.Project, Seq: event.Seq, Revision: order.Revision,
			Keys: order.Keys}, id: event.ID, seq: event.Seq}, nil
	}
	return dispatchDecoded{fact: ProjectUpdated{Project: event.Project, Seq: event.Seq, RankRevision: project.RankRevision,
		AsksReread: slices.Contains(project.Changed, "rank_order")}, id: event.ID, seq: event.Seq}, nil
}

func decodeWatchedForeignIssue(key, daemon string, legacy bool, data []byte, watch func(string, []string) bool) decodedMessage {
	decoded := decodedMessage{LegacyName: legacy}
	var envelope envoyEnvelope
	if json.Unmarshal(data, &envelope) != nil {
		return decoded
	}
	decoded.EnvelopeID = envelope.EventID
	if envelope.valid() != nil || envelope.Source != "dispatch" {
		return decoded
	}
	event, err := decodeForeignIssueEvent(key, []byte(envelope.Payload), watch)
	if err != nil || event.fact == nil {
		return decoded
	}
	decoded.Source, decoded.EventID = envelope.Source, rankEventID(daemon, envelope.EventID)
	decoded.Fact, decoded.IssueKey, decoded.ClaimedSeq = event.fact, key, event.seq
	return decoded
}

func decodeForeignIssueEvent(key string, payload []byte, watch func(string, []string) bool) (dispatchDecoded, error) {
	var event dispatchEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return dispatchDecoded{}, fmt.Errorf("decode Dispatch foreign issue event: %w", err)
	}
	decoded := dispatchDecoded{id: event.ID, seq: event.Seq}
	if !IsIssueEvent(event.Type) {
		return decoded, nil
	}
	var issue struct {
		Status       string   `json:"status"`
		RankRevision *int64   `json:"rank_revision"`
		Blockers     []string `json:"blocked_by"`
	}
	if err := json.Unmarshal(event.Payload, &issue); err != nil {
		return dispatchDecoded{}, fmt.Errorf("decode Dispatch foreign issue event: %w", err)
	}
	if event.ID <= 0 || event.IssueKey != key || event.Seq <= 0 || issue.Status == "" {
		return dispatchDecoded{}, fmt.Errorf("invalid Dispatch foreign issue event of %s", key)
	}
	if watch != nil && watch(key, issue.Blockers) {
		decoded.fact = ForeignIssue{Key: key, Seq: event.Seq, RankRevision: issue.RankRevision, Status: issue.Status, Blockers: issue.Blockers}
	}
	return decoded, nil
}

type dispatchEvent struct{ dispatch.Event }

func (e dispatchEvent) mark() record.EventMark {
	return record.EventMark{Seq: e.Seq, At: e.CreatedAt.UTC()}
}

func (e dispatchEvent) daemonActor() bool {
	return e.Actor.Kind == "session" && e.Actor.ID == dispatch.DaemonSession(e.IssueKey)
}

type issueCloseDisposition struct {
	Disposition string          `json:"disposition"`
	RequestID   json.RawMessage `json:"request_id"`
	Reason      string          `json:"reason"`
	FoldedInto  string          `json:"folded_into"`
	Actor       dispatch.Actor  `json:"actor"`
}

func (e dispatchEvent) cancelledCloseSeq(status string, close issueCloseDisposition) int64 {
	if e.Type == "issue.closed" && status == record.DoneStatus && close.Disposition == "cancelled" &&
		close.requestID() != "" && strings.TrimSpace(close.Reason) != "" {
		return e.Seq
	}
	return 0
}

func (close issueCloseDisposition) requestID() string {
	var id string
	_ = json.Unmarshal(close.RequestID, &id)
	return id
}

func (e dispatchEvent) foldedCloseSeq(status string, close issueCloseDisposition) int64 {
	if e.Type != "issue.closed" || status != record.DoneStatus || e.Seq <= 0 {
		return 0
	}
	// Dispatch omits the target and reason together for a reader who cannot see the target.
	if close.Disposition != "cancelled" || close.Actor.Kind != "session" || close.Actor.ID == "" || string(close.RequestID) != "null" {
		return 0
	}
	if (close.FoldedInto != "" || close.Reason != "") &&
		(!claim.IsIssueKey(close.FoldedInto) || close.FoldedInto == e.IssueKey || strings.TrimSpace(close.Reason) == "") {
		return 0
	}
	return e.Seq
}

type dispatchDecoded struct {
	fact    Fact
	unread  []string
	id, seq int64
}

func decodeDispatchIssueEvent(key, project string, payload []byte) (dispatchDecoded, error) {
	if !projectIssueKey(key, project) {
		return dispatchDecoded{}, nil
	}
	var event dispatchEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return dispatchDecoded{}, fmt.Errorf("decode Dispatch event: %w", err)
	}
	if event.ID <= 0 || event.Seq <= 0 || event.Notify == nil || !claim.IsIssueKey(event.IssueKey) || event.Type == "" || !isJSONObject(event.Payload) {
		return dispatchDecoded{}, fmt.Errorf("Dispatch durable message payload is not a valid Dispatch event")
	}
	if key != event.IssueKey {
		return dispatchDecoded{}, fmt.Errorf("Dispatch durable subject key %s disagrees with event issue_key %s", key, event.IssueKey)
	}
	var unread []string
	fact, err := decodeDispatchEvent(event, &unread)
	if err != nil {
		return dispatchDecoded{}, err
	}
	return dispatchDecoded{fact: fact, unread: unread, id: event.ID, seq: event.Seq}, nil
}

func projectIssueKey(key, project string) bool {
	keyProject, _, _ := strings.Cut(key, "-")
	return keyProject == project && claim.IsIssueKey(key)
}

func DecodeDispatchEvent(project, key string, event []byte) (Fact, []string, error) {
	decoded, err := decodeDispatchIssueEvent(key, project, event)
	return decoded.fact, decoded.unread, err
}

const issueCreatedType = "issue.created"

var issueEventTypes = []string{issueCreatedType, "issue.updated", "issue.closed"}

func IsIssueEvent(typ string) bool {
	return slices.Contains(issueEventTypes, typ)
}

var dispatchFactTypes = slices.Concat(issueEventTypes, []string{
	"artifact.approved", "artifact.changes_requested", "artifact.version", "artifact.digest",
	"ask.opened", "ask.answered", "ask.resolved", "ask.handed_back", "ask.edited",
	"comment.created", "comment.answered",
	"issue.claimed", "issue.released",
	"check.state_changed",
	report.Event,
	"result.recorded", "result.retracted", "result.superseded",
	PullRequestFinalizedEventType,
	StopReachedEventType,
})

// managingParentStatusRole is the status_role Dispatch writes on the park it permits a child's
// current managing architect (envoy issue_status_rights.go, managingParentParkRole).
const managingParentStatusRole = "managing_parent"

func decodeDispatchEvent(event dispatchEvent, unread *[]string) (Fact, error) {
	if !slices.Contains(dispatchFactTypes, event.Type) {
		return nil, nil
	}
	if IsIssueEvent(event.Type) {
		var issue struct {
			Key               string                     `json:"key"`
			CreatedAt         dispatch.IssueCreationTime `json:"created_at"`
			Status            string                     `json:"status"`
			Title             string                     `json:"title"`
			Parent            json.RawMessage            `json:"parent"`
			Ancestors         json.RawMessage            `json:"ancestors"`
			Rank              string                     `json:"rank"`
			RankRevision      *int64                     `json:"rank_revision"`
			Priority          json.RawMessage            `json:"priority"`
			ResolvedPriority  json.RawMessage            `json:"resolved_priority"`
			PriorityFrom      *string                    `json:"priority_from"`
			Changed           []string                   `json:"changed"`
			Labels            []string                   `json:"labels"`
			ResolvedRepo      json.RawMessage            `json:"resolved_repo"`
			BlockedBy         []string                   `json:"blocked_by"`
			Claim             json.RawMessage            `json:"claim"`
			ExternalLinks     json.RawMessage            `json:"external_links"`
			ClosedAt          *time.Time                 `json:"closed_at"`
			Close             issueCloseDisposition      `json:"close"`
			CancelledCloseSeq int64                      `json:"cancelled_close_seq"`
			StatusRole        string                     `json:"status_role"`
			StatusRights      *bool                      `json:"status_rights"`
			LegionLabelChange string                     `json:"legion_label_change"`
		}
		if err := json.Unmarshal(event.Payload, &issue); err != nil {
			return nil, fmt.Errorf("decode Dispatch issue payload: %w", err)
		}
		if issue.Key != event.IssueKey {
			return nil, fmt.Errorf("Dispatch issue event payload key disagrees with event issue_key")
		}
		missing := issue.ResolvedRepo == nil
		var resolved *string
		if !missing {
			if err := json.Unmarshal(issue.ResolvedRepo, &resolved); err != nil {
				return nil, fmt.Errorf("decode Dispatch issue payload resolved_repo: %w", err)
			}
		}
		var parentKey *string
		if issue.Parent != nil {
			if err := json.Unmarshal(issue.Parent, &parentKey); err != nil {
				return nil, fmt.Errorf("decode Dispatch issue payload parent: %w", err)
			}
		}
		parent := ""
		if parentKey != nil {
			if !claim.IsIssueKey(*parentKey) {
				return nil, fmt.Errorf("Dispatch issue event payload has an invalid parent key")
			}
			parent = *parentKey
		}
		parentKnown := parent != "" || issue.Parent != nil && slices.Contains(issue.Changed, "parent")
		ancestors, ancestorsKnown := issueEventAncestors(issue.Ancestors, unread)
		actorSession := ""
		daemonActor := event.daemonActor()
		if event.Actor.Kind == "session" && !daemonActor {
			actorSession = event.Actor.ID
		}
		personActor := personOf(event.Actor.Actor)
		moved := statusChanged(event.Type, issue.Changed)
		labelSetter := ""
		if actorSession != "" && issue.StatusRole == string(claim.RoleController) &&
			slices.Contains(issue.Changed, "labels") && !dispatch.CarriesLegionLabel(issue.Labels) {
			labelSetter = issue.StatusRole
		}
		// Dispatch names the controller as the status writer only where it granted the controller's
		// status right on an actual status move (issuekit's queueChange), so that move carries the controller's
		// authority as the daemon's own write for the controller does.
		controllerMove := actorSession != "" && moved && issue.StatusRole == string(claim.RoleController)
		// Dispatch names the managing parent only on the park it verified for that parent's proven
		// session, so that move carries the managing parent's authority over its child (R35).
		managingPark := actorSession != "" && moved && issue.StatusRole == managingParentStatusRole
		statusRole := sessionStatusRole(actorSession, moved, issue.StatusRole)
		claimedBy, claimKnown := issueEventClaim(issue.Claim, unread)
		links, linksKnown := issueEventLinks(issue.ExternalLinks, unread)
		var verifiedCloseAt *time.Time
		if (parent == "" || daemonActor || personActor != "") &&
			event.Type == "issue.closed" && issue.Status == record.DoneStatus &&
			issue.Close.Disposition == "verified" && uuid.Validate(issue.Close.requestID()) == nil &&
			issue.ClosedAt != nil && !issue.ClosedAt.IsZero() {
			verifiedCloseAt = issue.ClosedAt
		}
		cancelled := issue.CancelledCloseSeq
		if event.Type == "issue.closed" {
			cancelled = event.cancelledCloseSeq(issue.Status, issue.Close)
		}
		requester := statusRequester(event, moved, issue.StatusRole)
		var moveSeq int64
		if requester != "" {
			moveSeq = event.Seq
		}
		return DispatchIssue{Key: event.IssueKey, CreatedAt: issue.CreatedAt.Time, Seq: event.Seq, RankRevision: issue.RankRevision, Type: event.Type, Status: issue.Status, Title: issue.Title, Parent: parent, ParentKnown: parentKnown,
			Ancestors: ancestors, AncestorsKnown: ancestorsKnown, Rank: issue.Rank,
			Priority: issueEventPriority("priority", issue.Priority, unread), Resolved: issueEventResolved(issue.ResolvedPriority, issue.PriorityFrom, unread),
			ResolvedOnly: resolvedOnly(issue.Changed), HandedOver: dispatch.CarriesLegionLabel(issue.Labels), Labels: issue.Labels,
			ActorSession: actorSession, DaemonActor: daemonActor, PersonActor: personActor, Requester: requester, StatusRole: statusRole, ResolvedRepo: deref(resolved),
			ResolvedRepoMissing: missing, Blockers: issue.BlockedBy, ClaimedBy: claimedBy, ClaimKnown: claimKnown, Links: links, LinksKnown: linksKnown,
			StatusChanged: moved, StatusMoveSeq: moveSeq, VerifiedCloseAt: verifiedCloseAt, CancelledCloseSeq: cancelled,
			FoldedCloseSeq: event.foldedCloseSeq(issue.Status, issue.Close), LabelSetter: labelSetter, ControllerStatusMove: controllerMove,
			ManagingParentPark: managingPark, ExplicitStop: explicitStop(event.Type, issue.Changed, issue.Status, issue.StatusRights, issue.LegionLabelChange)}, nil
	}
	switch event.Type {
	case StopReachedEventType:
		return decodeStopReached(event)
	case report.Event:
		var wake report.Wake
		if err := json.Unmarshal(event.Payload, &wake); err != nil {
			return nil, fmt.Errorf("decode Dispatch report wake: %w", err)
		}
		if uuid.Validate(wake.Run) != nil || uuid.Validate(wake.Receipt) != nil {
			return nil, errors.New("Dispatch report wake requires a run and receipt ID")
		}
		return DispatchReport{Issue: event.IssueKey, Run: wake.Run, Receipt: wake.Receipt}, nil
	case "artifact.approved", "artifact.changes_requested":
		var artifact struct {
			ArtifactID     string          `json:"artifact_id"`
			Version        int             `json:"version"`
			Reason         string          `json:"reason"`
			Kind           json.RawMessage `json:"kind"`
			CarriesVersion json.RawMessage `json:"carries_version"`
		}
		if err := json.Unmarshal(event.Payload, &artifact); err != nil {
			return nil, fmt.Errorf("decode Dispatch artifact payload: %w", err)
		}
		if artifact.ArtifactID == "" {
			return nil, fmt.Errorf("Dispatch %s payload has no artifact_id", event.Type)
		}
		if artifact.Version <= 0 {
			return nil, fmt.Errorf("Dispatch %s payload has no positive integer version", event.Type)
		}
		carries, carryKnown, err := dispatch.DecodeCarriesVersion(artifact.CarriesVersion)
		if err != nil {
			return nil, fmt.Errorf("Dispatch %s payload: %w", event.Type, err)
		}
		kind := DispatchArtifactApproved
		if event.Type == "artifact.changes_requested" {
			if artifact.Reason == "" {
				return nil, fmt.Errorf("Dispatch artifact.changes_requested payload has no reason")
			}
			kind = DispatchArtifactChangesRequested
		}
		return DispatchArtifact{Key: event.IssueKey, ArtifactID: artifact.ArtifactID, Kind: kind, Version: artifact.Version, Reason: artifact.Reason,
			Actor: event.Actor.Actor, Mark: event.mark(), ReviewKind: dispatch.DecodeReviewKind(artifact.Kind), CarriesVersion: carries,
			CarryKnown: carryKnown}, nil
	case "artifact.version":
		var artifact struct {
			ArtifactID string `json:"artifact_id"`
			Version    struct {
				Number int `json:"number"`
			} `json:"version"`
			DigestOwed    *bool  `json:"digest_owed"`
			ContentSHA256 string `json:"content_sha256"`
		}
		if err := json.Unmarshal(event.Payload, &artifact); err != nil {
			return nil, fmt.Errorf("decode Dispatch artifact version payload: %w", err)
		}
		if artifact.ArtifactID == "" {
			return nil, fmt.Errorf("Dispatch artifact.version payload has no artifact_id")
		}
		if artifact.Version.Number <= 0 {
			return nil, fmt.Errorf("Dispatch artifact.version payload has no positive integer version.number")
		}
		return DispatchArtifact{Key: event.IssueKey, ArtifactID: artifact.ArtifactID, Kind: DispatchArtifactVersion, Version: artifact.Version.Number,
			Mark: event.mark(), Actor: event.Actor.Actor, DigestOwed: artifact.DigestOwed, ContentSHA256: artifact.ContentSHA256}, nil
	case "artifact.digest":
		var digest struct {
			ArtifactID      string `json:"artifact_id"`
			Version         int    `json:"version"`
			ContentSHA256   string `json:"content_sha256"`
			ApprovalCurrent *bool  `json:"approval_current"`
			ApprovedSHA256  string `json:"approved_sha256"`
		}
		if err := json.Unmarshal(event.Payload, &digest); err != nil {
			return nil, fmt.Errorf("decode Dispatch artifact digest payload: %w", err)
		}
		if digest.ArtifactID == "" {
			return nil, fmt.Errorf("Dispatch artifact.digest payload has no artifact_id")
		}
		if digest.Version <= 0 {
			return nil, fmt.Errorf("Dispatch artifact.digest payload has no positive integer version")
		}
		if digest.ApprovalCurrent == nil {
			return nil, fmt.Errorf("Dispatch artifact.digest payload has no approval_current")
		}
		return DispatchArtifact{Key: event.IssueKey, ArtifactID: digest.ArtifactID, Kind: DispatchArtifactDigest, Version: digest.Version,
			Verdict: digest.ApprovalCurrent, Mark: event.mark(), Actor: event.Actor.Actor, ContentSHA256: digest.ContentSHA256,
			ApprovedSHA256: digest.ApprovedSHA256}, nil
	case "ask.opened":
		ask, err := decodeAskPayload(event, unread)
		if err != nil {
			return nil, err
		}
		if ask.Restored {
			return DispatchAskRestored{Key: event.IssueKey, Ask: ask.ID, Kind: ask.kind, Artifact: ask.artifact(), Open: true, Mark: event.mark()}, nil
		}
		session := ""
		if ask.Author.Kind == "session" {
			if ask.Author.ID == "" {
				*unread = append(*unread, "ask.opened has a session author with no id")
			}
			session = ask.Author.ID
		}
		return DispatchAskOpened{Key: event.IssueKey, Ask: ask.ID, Kind: ask.kind, Artifact: ask.artifact(), AuthorSession: session, Mark: event.mark()}, nil
	case "ask.answered", "ask.resolved":
		ask, err := decodeAskPayload(event, unread)
		if err != nil {
			return nil, err
		}
		if ask.Restored {
			return DispatchAskRestored{Key: event.IssueKey, Ask: ask.ID, Kind: ask.kind, Artifact: ask.artifact(), Mark: event.mark()}, nil
		}
		if ask.Quiet {
			return nil, nil
		}
		closed := DispatchAskClosed{Key: event.IssueKey, Ask: ask.ID, Kind: ask.kind, Artifact: ask.artifact(), State: strings.TrimPrefix(event.Type, "ask."),
			Actor: event.Actor.Actor, Mark: event.mark()}
		if ask.Resolution != nil && ask.Resolution.Kind == ResolutionDeclined {
			closed.Decline = &record.AskDecline{Note: ask.Resolution.Reason, Words: ask.Resolution.DispatchWords}
		}
		return closed, nil
	case "ask.handed_back":
		ask, err := decodeAskPayload(event, unread)
		if err != nil {
			return nil, err
		}
		return DispatchAskReply{Key: event.IssueKey, Ask: ask.ID, Kind: ask.kind, Artifact: ask.artifact(), WaitingOn: "human",
			Actor: event.Actor.Actor, Mark: event.mark()}, nil
	case "ask.edited":
		ask, err := decodeAskPayload(event, unread)
		if err != nil {
			return nil, err
		}
		if ask.kind != record.AskApproval || ask.Approval == nil || ask.Approval.ArtifactID == "" {
			return nil, nil
		}
		if ask.Approval.Version == nil || ask.Approval.RequestedVersion == nil {
			*unread = append(*unread, "ask.edited of an approval request has no version or requested_version")
			return nil, nil
		}
		if *ask.Approval.RequestedVersion >= *ask.Approval.Version {
			return nil, nil
		}
		return DispatchApprovalMoved{Key: event.IssueKey, Ask: ask.ID, Artifact: ask.Approval.ArtifactID, Mark: event.mark()}, nil
	case "comment.created", "comment.answered":
		var comment struct {
			ID        string `json:"id"`
			Ask       string `json:"ask_id"`
			State     string `json:"ask_state"`
			WaitingOn string `json:"ask_waiting_on"`
			Body      string `json:"body"`
		}
		if err := json.Unmarshal(event.Payload, &comment); err != nil {
			return nil, fmt.Errorf("decode Dispatch %s payload: %w", event.Type, err)
		}
		if comment.Ask == "" {
			return nil, nil
		}
		if event.Actor.Kind == "session" && strings.Contains(comment.Body, AnswerMarker) {
			return nil, nil
		}
		switch comment.WaitingOn {
		case "", "human", "agent":
		default:
			*unread = append(*unread, fmt.Sprintf("ask_waiting_on %q is no turn", comment.WaitingOn))
			return nil, nil
		}
		if comment.State != "" && (comment.State == "open") != (comment.WaitingOn != "") {
			*unread = append(*unread, fmt.Sprintf("ask_state %q disagrees with ask_waiting_on %q", comment.State, comment.WaitingOn))
			return nil, nil
		}
		return DispatchAskReply{Key: event.IssueKey, Ask: comment.Ask, WaitingOn: comment.WaitingOn, Actor: event.Actor.Actor,
			Mark: event.mark(), Comment: comment.ID}, nil
	case "issue.claimed", "issue.released":
		var payload struct {
			Claim json.RawMessage `json:"claim"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			return nil, fmt.Errorf("decode Dispatch %s payload: %w", event.Type, err)
		}
		holder, known := issueEventClaim(payload.Claim, unread)
		if known && event.Type == "issue.claimed" && holder == "" {
			*unread = append(*unread, "claim is null on issue.claimed")
			known = false
		}
		if !known {
			return nil, nil
		}
		return DispatchClaim{Key: event.IssueKey, Seq: event.Seq, ClaimedBy: holder}, nil
	case "check.state_changed":
		return decodeCheckState(event)
	case PullRequestFinalizedEventType:
		var pull struct {
			Repository string `json:"repository"`
			Number     int    `json:"number"`
			Merge      string `json:"merge"`
			State      string `json:"state"`
			Protected  bool   `json:"protected"`
		}
		if err := json.Unmarshal(event.Payload, &pull); err != nil {
			return nil, fmt.Errorf("decode Dispatch %s payload: %w", event.Type, err)
		}
		if !pull.Protected || pull.State != "merged" || pull.Repository == "" || pull.Number < 1 || !commitid.Valid(pull.Merge) {
			return nil, nil
		}
		return DispatchPullRequestFinalized{Key: event.IssueKey, Repository: pull.Repository, PullRequest: pull.Number, MergeCommit: pull.Merge}, nil
	case "result.recorded", "result.retracted", "result.superseded":
		var result struct {
			ResultID       string `json:"result_id"`
			Check          string `json:"check_block_id"`
			Verdict        string `json:"verdict"`
			Commit         string `json:"commit_sha"`
			CheckIssue     string `json:"check_issue"`
			RecordingIssue string `json:"issue"`
			Role           string `json:"role"`
			When           string `json:"when"`
		}
		if err := json.Unmarshal(event.Payload, &result); err != nil {
			return nil, fmt.Errorf("decode Dispatch %s payload: %w", event.Type, err)
		}
		if result.ResultID == "" {
			*unread = append(*unread, event.Type+" has no result_id")
		}
		if result.Check == "" {
			*unread = append(*unread, event.Type+" has no check_block_id")
		}
		changed := DispatchResultChanged{Key: event.IssueKey, Seq: event.Seq, ResultID: result.ResultID, Check: result.Check, Commit: result.Commit,
			CheckIssue: result.CheckIssue, RecordingIssue: result.RecordingIssue}
		if event.Type == "result.recorded" {
			if result.Verdict == "" {
				*unread = append(*unread, "result.recorded has no verdict")
			}
			changed.Verdict = result.Verdict
			changed.DirectVerification = event.Actor.Proven && event.Actor.Kind == "session" && result.Role == string(claim.RoleArchitect) &&
				(result.When == dispatch.CheckAfterMerge || result.When == dispatch.CheckDefaultBranch)
		}
		return changed, nil
	default:
		return nil, nil
	}
}

var checkStateReasons = []string{"", dispatch.PassStandsReasonFail, dispatch.PassStandsReasonNoResult,
	dispatch.PassStandsReasonPassAndFail, dispatch.PassStandsReasonReadFailed}

func decodeCheckState(event dispatchEvent) (Fact, error) {
	var payload struct {
		Issue           string   `json:"issue"`
		CheckArtifactID *string  `json:"check_artifact_id"`
		Repo            string   `json:"repo"`
		Head            string   `json:"head"`
		PullRequests    []int    `json:"pull_requests"`
		Checks          []string `json:"checks"`
		Check           *string  `json:"check"`
		CheckVersion    *int     `json:"check_version"`
		State           *string  `json:"state"`
		Reason          string   `json:"reason"`
		Roles           []string `json:"roles"`
		Results         []string `json:"results"`
		CICase          string   `json:"ci_case"`
		FailedCIRunIDs  []int64  `json:"failed_ci_run_ids"`
		Serial          int64    `json:"serial"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return nil, fmt.Errorf("decode Dispatch check.state_changed payload: %w", err)
	}
	switch {
	case payload.Issue != event.IssueKey:
		return nil, fmt.Errorf("Dispatch check.state_changed payload issue %q disagrees with event issue_key %s", payload.Issue, event.IssueKey)
	case payload.Repo == "":
		return nil, fmt.Errorf("Dispatch check.state_changed payload has no repo")
	case !commitid.Valid(payload.Head):
		return nil, fmt.Errorf("Dispatch check.state_changed payload head %q is not a whole commit id: %s", payload.Head, commitid.Words)
	case !slices.Contains(checkStateReasons, payload.Reason):
		return nil, fmt.Errorf("Dispatch check.state_changed payload reason %q is no reason the event's schema accepts", payload.Reason)
	case !cicase.Known(payload.CICase):
		return nil, fmt.Errorf("Dispatch check.state_changed payload ci_case %q is no case the event's schema accepts", payload.CICase)
	}
	fact := DispatchCheckState{Key: event.IssueKey, Mark: event.mark(), Repo: payload.Repo, Head: payload.Head,
		PullRequests: payload.PullRequests, Checks: payload.Checks, Reason: payload.Reason, Roles: payload.Roles,
		Results: payload.Results, CICase: payload.CICase, FailedCIRunIDs: payload.FailedCIRunIDs, Serial: payload.Serial}
	if payload.CheckArtifactID != nil {
		fact.CheckArtifactID = *payload.CheckArtifactID
	}
	if payload.CheckVersion != nil {
		fact.CheckVersion = *payload.CheckVersion
	}
	if payload.Check == nil {
		if payload.State != nil {
			return nil, fmt.Errorf("Dispatch check.state_changed payload has state %q of no check", *payload.State)
		}
		return fact, nil
	}
	if payload.State == nil {
		return nil, fmt.Errorf("Dispatch check.state_changed payload has no state of check %q", *payload.Check)
	}
	switch *payload.State {
	case "yes", "no", "unknown":
	default:
		return nil, fmt.Errorf("Dispatch check.state_changed payload state %q is not yes, no or unknown", *payload.State)
	}
	fact.Check, fact.State = *payload.Check, *payload.State
	return fact, nil
}

func issueEventClaim(raw json.RawMessage, unread *[]string) (string, bool) {
	if raw == nil {
		return "", false
	}
	var claimed *struct {
		Actor struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"actor"`
	}
	if err := json.Unmarshal(raw, &claimed); err != nil {
		*unread = append(*unread, fmt.Sprintf("claim %s is not a claim: %v", raw, err))
		return "", false
	}
	if claimed == nil {
		return "", true
	}
	if claimed.Actor.Kind == "" || claimed.Actor.ID == "" {
		*unread = append(*unread, fmt.Sprintf("claim %s names no actor", raw))
		return "", false
	}
	return claimed.Actor.Kind + ":" + claimed.Actor.ID, true
}

const UnreadExternalLinksPrefix = "external_links "

func issueEventLinks(raw json.RawMessage, unread *[]string) ([]PullRequestLink, bool) {
	if raw == nil {
		return nil, false
	}
	var listed *[]struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		*unread = append(*unread, fmt.Sprintf(UnreadExternalLinksPrefix+"%s is no list of links: %v", raw, err))
		return nil, false
	}
	if listed == nil {
		return nil, false
	}
	var links []PullRequestLink
	for _, link := range *listed {
		links = appendPullRequestLink(links, link.URL)
	}
	return links, true
}

var pullRequestURL = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$`)

func pullRequestLink(url string) (PullRequestLink, bool) {
	part := pullRequestURL.FindStringSubmatch(url)
	if part == nil || part[2] == "." || part[2] == ".." {
		return PullRequestLink{}, false
	}
	number, _ := strconv.Atoi(part[3])
	return PullRequestLink{Repo: strings.ToLower(part[1] + "/" + part[2]), Number: number}, true
}

func appendPullRequestLink(links []PullRequestLink, url string) []PullRequestLink {
	if pull, ok := pullRequestLink(url); ok && !slices.Contains(links, pull) {
		return append(links, pull)
	}
	return links
}

func issueEventPriority(field string, raw json.RawMessage, unread *[]string) record.Priority {
	if raw == nil {
		return record.NoPriority
	}
	priority, read, err := record.DecodePriority(raw)
	switch {
	case err != nil:
		*unread = append(*unread, fmt.Sprintf("%s %s is not a priority: %v", field, raw, err))
	case !read:
		*unread = append(*unread, fmt.Sprintf("%s %s is no level Dispatch writes", field, raw))
	}
	return priority
}

func issueEventResolved(raw json.RawMessage, from *string, unread *[]string) record.Resolved {
	if raw == nil {
		return record.Resolved{}
	}
	resolved := record.Resolved{Priority: issueEventPriority("resolved_priority", raw, unread), Known: true}
	if key := deref(from); claim.IsIssueKey(key) {
		resolved.From = key
	} else if key != "" {
		*unread = append(*unread, fmt.Sprintf("priority_from %q is no issue key", key))
	}
	return resolved
}

func issueEventAncestors(raw json.RawMessage, unread *[]string) ([]string, bool) {
	if raw == nil || string(raw) == "null" {
		return nil, false
	}
	var keys []*string
	if err := json.Unmarshal(raw, &keys); err != nil {
		*unread = append(*unread, fmt.Sprintf("ancestors %s is no list of issue keys: %v", raw, err))
		return nil, false
	}
	ancestors := make([]string, 0, len(keys))
	for _, key := range keys {
		if key == nil || !claim.IsIssueKey(*key) {
			*unread = append(*unread, fmt.Sprintf("ancestors %s holds an entry that is no issue key", raw))
			return nil, false
		}
		ancestors = append(ancestors, *key)
	}
	return ancestors, true
}

func resolvedOnly(changed []string) bool {
	if len(changed) == 0 {
		return false
	}
	for _, field := range changed {
		if field != "resolved_priority" && field != "priority_from" {
			return false
		}
	}
	return true
}

type askPayload struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Author struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"author"`
	Restored bool `json:"restored"`
	Quiet    bool `json:"quiet"`
	Approval *struct {
		ArtifactID       string `json:"artifact_id"`
		Version          *int   `json:"version"`
		RequestedVersion *int   `json:"requested_version"`
	} `json:"approval"`
	Resolution *struct {
		Kind          string `json:"kind"`
		Reason        string `json:"reason"`
		DispatchWords string `json:"dispatch_words"`
	} `json:"resolution"`
	kind string
}

func decodeAskPayload(event dispatchEvent, unread *[]string) (askPayload, error) {
	var ask askPayload
	if err := json.Unmarshal(event.Payload, &ask); err != nil {
		return askPayload{}, fmt.Errorf("decode Dispatch %s payload: %w", event.Type, err)
	}
	if ask.ID == "" {
		return askPayload{}, fmt.Errorf("Dispatch %s payload has no id", event.Type)
	}
	ask.kind = askKind(ask.Kind, unread)
	return ask, nil
}

func (a askPayload) artifact() string {
	if a.kind != record.AskApproval || a.Approval == nil {
		return ""
	}
	return a.Approval.ArtifactID
}

func askKind(kind string, unread *[]string) string {
	switch kind {
	case record.AskQuestion, record.AskApproval, "":
		return kind
	}
	*unread = append(*unread, fmt.Sprintf("ask kind %q is not one the daemon knows", kind))
	return ""
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func isJSONObject(raw json.RawMessage) bool {
	var item map[string]json.RawMessage
	return json.Unmarshal(raw, &item) == nil && item != nil
}
