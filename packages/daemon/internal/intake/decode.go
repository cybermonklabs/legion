package intake

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type decodedMessage struct {
	Source      string
	EventID     string
	EnvelopeID  string
	Fact        Fact
	Unread      []string
	LegacyName  bool
	Refused     *checksRefusal
	ForeignHead *foreignHead
	IssueKey    string
	ProjectKey  string
	ClaimedSeq  int64
}

type foreignHead struct {
	branch, headRepo string
}

type settlementRead struct {
	SHA        *string
	Generation *int64
	Snapshot   *string
}

func readSettlement(raw map[string]json.RawMessage) settlementRead {
	var read settlementRead
	if sha, ok := rawString(raw, "sha"); ok {
		read.SHA = &sha
	}
	if generation, ok := rawInt64(raw, "generation"); ok {
		read.Generation = &generation
	}
	if snapshot, ok := rawString(raw, "snapshot"); ok {
		read.Snapshot = &snapshot
	}
	return read
}

func (s settlementRead) attributes() []any {
	var attributes []any
	if s.SHA != nil {
		attributes = append(attributes, "sha", *s.SHA)
	}
	if s.Generation != nil {
		attributes = append(attributes, "generation", *s.Generation)
	}
	if s.Snapshot != nil {
		attributes = append(attributes, "snapshot", *s.Snapshot)
	}
	return attributes
}

type checksRefusal struct {
	reason     string
	settlement settlementRead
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

func decodeMessage(subject, project string, repositories []ghrepo.Repository, links *linkIndex, data []byte, rankWatch func(string, []string) bool) (decodedMessage, error) {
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
	var refused *checksRefusal
	var foreign *foreignHead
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
	case isStreamSubject(subject):
		fact, unread, err = decodeStream(subject, envelope, repositories)
	case strings.HasPrefix(subject, githubSubjectPrefix):
		if envelope.Source != "github" {
			return decodedMessage{}, fmt.Errorf("GitHub subject has envelope source %q", envelope.Source)
		}
		var github githubDecoded
		github, err = decodeGitHubFact(subject, repositories, links, envelope.Payload)
		fact, unread, refused, foreign = github.fact, github.unread, github.refused, github.foreign
	default:
		return decodedMessage{}, fmt.Errorf("unsupported durable subject %q", subject)
	}
	if err != nil {
		return decodedMessage{}, err
	}
	eventID := envelope.factID()
	if _, rank := fact.(ProjectUpdated); rank {
		eventID = rankEventID(project, eventID)
	}
	return decodedMessage{Source: envelope.Source, EventID: eventID, EnvelopeID: envelope.EventID, Fact: fact, Unread: unread, LegacyName: legacy, Refused: refused,
		ForeignHead: foreign, IssueKey: issueKey, ProjectKey: projectKey, ClaimedSeq: claimedSeq}, nil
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

func (e envoyEnvelope) factID() string {
	if e.Source == "github" && e.DedupeKey == "github."+e.SourceEventID {
		return e.DedupeKey
	}
	return e.EventID
}

const legionWakeSubject = "notifications.legion.wake"

func decodeListenerWake(eventID, project, payload string) (Fact, error) {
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
	case ListenerWakeReady:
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
	at := time.UnixMilli(report.At).UTC()
	if now := time.Now().UTC(); at.After(now) {
		at = now
	}
	return ListenerWake{Kind: report.Kind, Role: report.Role, Session: report.Session, Topic: string(report.Topic), At: at, Kept: report.Kept, Report: eventID}, nil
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
		RankRevision *int64 `json:"rank_revision"`
	}
	if err := json.Unmarshal(event.Payload, &project); err != nil {
		return dispatchDecoded{}, fmt.Errorf("decode Dispatch project rank revision: %w", err)
	}
	return dispatchDecoded{fact: ProjectUpdated{Project: event.Project, Seq: event.Seq, RankRevision: project.RankRevision}, id: event.ID, seq: event.Seq}, nil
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
	decoded.Source, decoded.EventID = envelope.Source, rankEventID(daemon, envelope.factID())
	decoded.Fact, decoded.IssueKey, decoded.ClaimedSeq = event.fact, key, event.seq
	return decoded
}

func decodeForeignIssueEvent(key string, payload []byte, watch func(string, []string) bool) (dispatchDecoded, error) {
	var event struct {
		ID       int64  `json:"id"`
		Type     string `json:"type"`
		IssueKey string `json:"issue_key"`
		Seq      int64  `json:"seq"`
		Payload  struct {
			Status       string   `json:"status"`
			RankRevision *int64   `json:"rank_revision"`
			Blockers     []string `json:"blocked_by"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(payload, &event); err != nil {
		return dispatchDecoded{}, fmt.Errorf("decode Dispatch foreign issue event: %w", err)
	}
	decoded := dispatchDecoded{id: event.ID, seq: event.Seq}
	if !IsIssueEvent(event.Type) {
		return decoded, nil
	}
	if event.ID <= 0 || event.IssueKey != key || event.Seq <= 0 || event.Payload.Status == "" {
		return dispatchDecoded{}, fmt.Errorf("invalid Dispatch foreign issue event of %s", key)
	}
	if watch != nil && watch(key, event.Payload.Blockers) {
		decoded.fact = ForeignIssue{Key: event.IssueKey, Seq: event.Seq, RankRevision: event.Payload.RankRevision, Status: event.Payload.Status, Blockers: event.Payload.Blockers}
	}
	return decoded, nil
}

type dispatchEvent struct {
	ID       int64  `json:"id"`
	IssueKey string `json:"issue_key"`
	Seq      int64  `json:"seq"`
	Actor    struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
	Notify    *bool           `json:"notify"`
	Type      string          `json:"type"`
	CreatedAt time.Time       `json:"created_at"`
	Payload   json.RawMessage `json:"payload"`
}

func (e dispatchEvent) mark() record.EventMark {
	return record.EventMark{Seq: e.Seq, At: e.CreatedAt.UTC()}
}

func (e dispatchEvent) daemonActor() bool {
	return e.Actor.Kind == "session" && e.Actor.ID == dispatch.DaemonSession(e.IssueKey)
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

var issueEventTypes = []string{"issue.created", "issue.updated", "issue.closed"}

func IsIssueEvent(typ string) bool {
	return slices.Contains(issueEventTypes, typ)
}

var dispatchFactTypes = slices.Concat(issueEventTypes, []string{
	"artifact.approved", "artifact.changes_requested", "artifact.version", "artifact.digest",
	"ask.opened", "ask.answered", "ask.resolved", "ask.handed_back", "ask.edited",
	"comment.created", "comment.answered",
	"issue.claimed", "issue.released",
	"check.state_changed",
	"result.recorded", "result.retracted", "issue.pull_request_attribution_changed", "deploy.recorded",
})

func decodeDispatchEvent(event dispatchEvent, unread *[]string) (Fact, error) {
	if !slices.Contains(dispatchFactTypes, event.Type) {
		return nil, nil
	}
	if IsIssueEvent(event.Type) {
		var issue struct {
			Key              string                     `json:"key"`
			CreatedAt        dispatch.IssueCreationTime `json:"created_at"`
			Status           string                     `json:"status"`
			Title            string                     `json:"title"`
			Parent           *string                    `json:"parent"`
			Rank             string                     `json:"rank"`
			RankRevision     *int64                     `json:"rank_revision"`
			Priority         json.RawMessage            `json:"priority"`
			ResolvedPriority json.RawMessage            `json:"resolved_priority"`
			PriorityFrom     *string                    `json:"priority_from"`
			Changed          []string                   `json:"changed"`
			Labels           []string                   `json:"labels"`
			ResolvedRepo     json.RawMessage            `json:"resolved_repo"`
			BlockedBy        []string                   `json:"blocked_by"`
			Claim            json.RawMessage            `json:"claim"`
			ExternalLinks    json.RawMessage            `json:"external_links"`
			WriteID          string                     `json:"write_id"`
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
		parent := ""
		if issue.Parent != nil {
			if !claim.IsIssueKey(*issue.Parent) {
				return nil, fmt.Errorf("Dispatch issue event payload has an invalid parent key")
			}
			parent = *issue.Parent
		}
		actorSession := ""
		daemonActor := event.daemonActor()
		if event.Actor.Kind == "session" && !daemonActor {
			actorSession = event.Actor.ID
		}
		personActor := personOf(dispatch.Actor(event.Actor))
		claimedBy, claimKnown := issueEventClaim(issue.Claim, unread)
		links, linksKnown := issueEventLinks(issue.ExternalLinks, unread)
		var writeSeq int64
		if issue.WriteID != "" {
			writeSeq = event.Seq
		}
		return DispatchIssue{Key: event.IssueKey, CreatedAt: issue.CreatedAt.Time, Seq: event.Seq, RankRevision: issue.RankRevision, Type: event.Type, Status: issue.Status, Title: issue.Title, Parent: parent, Rank: issue.Rank,
			Priority: issueEventPriority("priority", issue.Priority, unread), Resolved: issueEventResolved(issue.ResolvedPriority, issue.PriorityFrom, unread),
			ResolvedOnly: resolvedOnly(issue.Changed), HandedOver: dispatch.CarriesLegionLabel(issue.Labels), Labels: issue.Labels,
			ActorSession: actorSession, DaemonActor: daemonActor, PersonActor: personActor, ResolvedRepo: deref(resolved),
			ResolvedRepoMissing: missing, Blockers: issue.BlockedBy, ClaimedBy: claimedBy, ClaimKnown: claimKnown, Links: links, LinksKnown: linksKnown,
			WriteID: issue.WriteID, WriteSeq: writeSeq, StatusChanged: statusChanged(event.Type, issue.Changed)}, nil
	}
	switch event.Type {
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
			Actor: dispatch.Actor(event.Actor), Mark: event.mark(), ReviewKind: dispatch.DecodeReviewKind(artifact.Kind), CarriesVersion: carries,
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
			Mark: event.mark(), Actor: dispatch.Actor(event.Actor), DigestOwed: artifact.DigestOwed, ContentSHA256: artifact.ContentSHA256}, nil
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
			Verdict: digest.ApprovalCurrent, Mark: event.mark(), Actor: dispatch.Actor(event.Actor), ContentSHA256: digest.ContentSHA256,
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
			Actor: dispatch.Actor(event.Actor), Mark: event.mark()}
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
			Actor: dispatch.Actor(event.Actor), Mark: event.mark()}, nil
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
		return DispatchAskReply{Key: event.IssueKey, Ask: comment.Ask, WaitingOn: comment.WaitingOn, Actor: dispatch.Actor(event.Actor),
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
		return decodeCheckState(event, unread)
	case "result.recorded", "result.retracted":
		var result struct {
			ResultID string `json:"result_id"`
			Check    string `json:"check_block_id"`
			Verdict  string `json:"verdict"`
			Commit   string `json:"commit_sha"`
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
		changed := DispatchResultChanged{Key: event.IssueKey, Seq: event.Seq, ResultID: result.ResultID, Check: result.Check, Commit: result.Commit}
		if event.Type == "result.recorded" {
			if result.Verdict == "" {
				*unread = append(*unread, "result.recorded has no verdict")
			}
			changed.Verdict = result.Verdict
		}
		return changed, nil
	case "issue.pull_request_attribution_changed":
		return DispatchResultChanged{Key: event.IssueKey, Seq: event.Seq}, nil
	case "deploy.recorded":
		return DispatchResultChanged{Key: event.IssueKey, Seq: event.Seq}, nil
	default:
		return nil, nil
	}
}

// contractWord is the form of every word the event's contract closes a field of a
// check.state_changed to, its states and its CI cases: lower-case letters and underscores, one to
// 32 of them. A word of this form outside the list this release knows is read as one a later
// contract of Dispatch's added (decodeCheckState); anything else is a payload no Dispatch writes.
var contractWord = regexp.MustCompile(`^[a-z_]{1,32}$`)

// ErrUnknownCheckStateWord is a check.state_changed that otherwise reads, but whose state is a
// word of the contract's form (contractWord) outside `yes`, `no` and `unknown`. This release
// cannot judge the state, so the live consumer terminates the event as poison and its serial is
// held nowhere. The boot's catch-up keeps its cursor below the event, so the first boot of a
// release that reads the word applies it (daemon's catchUpIssueStates).
var ErrUnknownCheckStateWord = errors.New("a check state word this release does not know")

// ErrUnreadableCheckState is a check.state_changed whose issue and serial read but whose payload
// does not read whole (decodeCheckState). It is held as ErrUnknownCheckStateWord is: the live
// consumer terminates the event as poison and its serial is held nowhere, so the tester's fence
// waits for it rather than passing on states it may have changed, and the boot's catch-up keeps its
// cursor below the event, so the first boot of a release that reads the payload applies it.
var ErrUnreadableCheckState = errors.New("a check state payload this release cannot read")

var checkStateReasons = []string{"", dispatch.PassStandsReasonFail, dispatch.PassStandsReasonNoResult,
	dispatch.PassStandsReasonPassAndFail, dispatch.PassStandsReasonReadFailed}

func decodeCheckState(event dispatchEvent, unread *[]string) (Fact, error) {
	type identity struct {
		Issue  string `json:"issue"`
		Serial int64  `json:"serial"`
	}
	var payload struct {
		identity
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
	}
	decodeErr := json.Unmarshal(event.Payload, &payload)
	if decodeErr != nil {
		if _, ok := decodeErr.(*json.UnmarshalTypeError); !ok {
			return nil, fmt.Errorf("decode Dispatch check.state_changed payload: %w", decodeErr)
		}
		// One type error can hide another, so the issue and the serial are read alone.
		if err := json.Unmarshal(event.Payload, &payload.identity); err != nil {
			return nil, fmt.Errorf("decode Dispatch check.state_changed payload identity: %w", err)
		}
	}
	switch {
	case payload.Issue != event.IssueKey:
		return nil, fmt.Errorf("Dispatch check.state_changed payload issue %q disagrees with event issue_key %s", payload.Issue, event.IssueKey)
	case payload.Serial < 1:
		return nil, fmt.Errorf("Dispatch check.state_changed payload has no serial from 1 up (serial %d)", payload.Serial)
	}
	unreadable := func(reason string) (Fact, error) {
		return nil, fmt.Errorf("Dispatch check.state_changed of %s at serial %d: %s: %w", event.IssueKey, payload.Serial, reason, ErrUnreadableCheckState)
	}
	switch {
	case decodeErr != nil:
		return unreadable(decodeErr.Error())
	case payload.Repo == "":
		return unreadable("payload has no repo")
	case !commitid.Valid(payload.Head):
		return unreadable(fmt.Sprintf("payload head %q is not a whole commit id: %s", payload.Head, commitid.Words))
	case payload.Checks == nil:
		return unreadable("payload has no checks, so it tells no set of the head")
	case !slices.Contains(checkStateReasons, payload.Reason):
		return unreadable(fmt.Sprintf("payload reason %q is no reason the event's schema accepts", payload.Reason))
	case !cicase.Known(payload.CICase) && !contractWord.MatchString(payload.CICase):
		return unreadable(fmt.Sprintf("payload ci_case %q is no case the event's schema accepts, nor a word a later schema could add", payload.CICase))
	case payload.Check == nil && payload.State != nil:
		return unreadable(fmt.Sprintf("payload has state %q of no check", *payload.State))
	case payload.Check != nil && payload.State == nil:
		return unreadable(fmt.Sprintf("payload has no state of check %q", *payload.Check))
	}
	fact := DispatchCheckState{Key: event.IssueKey, Mark: event.mark(), Repo: payload.Repo, Head: payload.Head,
		PullRequests: payload.PullRequests, Checks: payload.Checks, Reason: payload.Reason, Roles: payload.Roles,
		Results: payload.Results, CICase: payload.CICase, Serial: payload.Serial}
	if payload.State != nil {
		known, err := dispatchCheckStateWord(*payload.State)
		if err != nil {
			return nil, err
		}
		if !known {
			return unreadable(fmt.Sprintf("payload state %q is not yes, no or unknown", *payload.State))
		}
		fact.Check, fact.State = *payload.Check, *payload.State
	}
	if payload.CheckArtifactID != nil {
		fact.CheckArtifactID = *payload.CheckArtifactID
	}
	if payload.CheckVersion != nil {
		fact.CheckVersion = *payload.CheckVersion
	}
	noteUnknownCICase(payload.CICase, unread)
	return fact, nil
}

// dispatchCheckStateWord reports whether this release knows state. A word of a later contract
// returns ErrUnknownCheckStateWord; a value outside the form of a state word is unreadable.
func dispatchCheckStateWord(state string) (bool, error) {
	switch state {
	case dispatch.PassStandsYes, dispatch.PassStandsNo, dispatch.PassStandsUnknown:
		return true, nil
	}
	if contractWord.MatchString(state) {
		return false, fmt.Errorf("Dispatch check.state_changed payload state %q is not yes, no or unknown: %w", state, ErrUnknownCheckStateWord)
	}
	return false, nil
}

// noteUnknownCICase names ciCase in unread where it is a case outside the closed list this
// release knows (cicase.Known), which the decoder keeps as Dispatch wrote it (decodeCheckState).
func noteUnknownCICase(ciCase string, unread *[]string) {
	if !cicase.Known(ciCase) {
		*unread = append(*unread, fmt.Sprintf("ci_case %q, a case this release does not know, kept as a CI job not known to have ended", ciCase))
	}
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

const githubSubjectPrefix = "notifications.github."

var streamTypeSources = map[string]string{
	"merge_conflict": "github", "head_changed": "github", "state_changed": "github", "review_submitted": "github",
	"check_suite_status_changed": "github", "read": "envoy", "unwatched": "envoy",
}

var streamNumber = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)

func isStreamSubject(subject string) bool {
	rest, ok := strings.CutPrefix(subject, githubSubjectPrefix)
	if !ok {
		return false
	}
	for range 2 {
		if _, rest, ok = strings.Cut(rest, "."); !ok {
			return false
		}
	}
	kind, _, _ := strings.Cut(rest, ".")
	return kind == subjectforms.GithubEventStreamsKind
}

func decodeStream(subject string, envelope envoyEnvelope, repositories []ghrepo.Repository) (Fact, []string, error) {
	tokens := strings.Split(subject, ".")
	if len(tokens) != 7 || !streamNumber.MatchString(tokens[5]) {
		return nil, nil, fmt.Errorf("stream subject %q is not notifications.github.<owner>.<name>.stream.<number>.<type>", subject)
	}
	streamType := tokens[6]
	source, known := streamTypeSources[streamType]
	switch {
	case !known:
		return nil, nil, fmt.Errorf("stream subject %q names type %q, which cipher does not publish", subject, streamType)
	case envelope.Source != source:
		return nil, nil, fmt.Errorf("stream type %s has envelope source %q, want %q", streamType, envelope.Source, source)
	}
	prefix := strings.Join(tokens[:4], ".")
	var heard []ghrepo.Repository
	for _, repository := range repositories {
		if strings.EqualFold(GitHubRepositoryPrefix(repository), prefix) {
			heard = append(heard, repository)
		}
	}
	if len(heard) == 0 {
		return nil, nil, nil
	}
	if len(heard) > 1 {
		names := make([]string, len(heard))
		for at, repository := range heard {
			names[at] = repository.String()
		}
		return nil, nil, fmt.Errorf("stream subject %q is ambiguous: heard repositories %s share its prefix", subject, strings.Join(names, ", "))
	}
	repo := heard[0].String()
	number, _ := strconv.Atoi(tokens[5])
	switch streamType {
	case "merge_conflict":
		return decodeStreamConflict(repo, number, envelope)
	case "read":
		fact, err := decodeStreamRead(repo, number, envelope.Payload)
		return fact, nil, err
	case "unwatched":
		fact, err := decodeStreamUnwatched(repo, number, envelope.Payload)
		return fact, nil, err
	}
	return nil, nil, nil
}

func decodeStreamConflict(repo string, number int, envelope envoyEnvelope) (Fact, []string, error) {
	fact := PullRequestConflictSeen{Repo: repo, Number: number, EventID: envelope.SourceEventID}
	var raw map[string]json.RawMessage
	if json.Unmarshal([]byte(envelope.Payload), &raw) != nil || raw == nil {
		return fact, []string{"time"}, nil
	}
	at, ok := rawTimestamp(raw, "time")
	if !ok {
		return fact, []string{"time"}, nil
	}
	fact.At = at
	return fact, nil, nil
}

type streamRead struct {
	Why              string    `json:"why"`
	ReadAt           time.Time `json:"read_at"`
	HeadSHA          string    `json:"head_sha"`
	BaseRef          string    `json:"base_ref"`
	BaseSHA          string    `json:"base_sha"`
	State            string    `json:"state"`
	Merged           bool      `json:"merged"`
	Draft            bool      `json:"draft"`
	Mergeable        *bool     `json:"mergeable"`
	MergeableState   string    `json:"mergeable_state"`
	ReviewsRequested *int      `json:"reviews_requested"`
}

func decodeStreamRead(repo string, number int, payload string) (Fact, error) {
	var read streamRead
	if err := json.Unmarshal([]byte(payload), &read); err != nil {
		return nil, fmt.Errorf("decode the stream read of %s#%d: %w", repo, number, err)
	}
	switch {
	case read.HeadSHA == "":
		return nil, fmt.Errorf("the stream read of %s#%d names no head_sha", repo, number)
	case read.ReadAt.IsZero():
		return nil, fmt.Errorf("the stream read of %s#%d names no read_at", repo, number)
	case read.ReviewsRequested != nil && *read.ReviewsRequested < 0:
		return nil, fmt.Errorf("the stream read of %s#%d names %d review requests", repo, number, *read.ReviewsRequested)
	}
	return PullRequestStreamRead{Repo: repo, Number: number, Why: read.Why, ReadAt: read.ReadAt.UTC(), HeadSHA: read.HeadSHA,
		BaseRef: read.BaseRef, BaseSHA: read.BaseSHA, State: read.State, Merged: read.Merged, Draft: read.Draft,
		Mergeable: read.Mergeable, MergeableState: read.MergeableState, ReviewsRequested: read.ReviewsRequested}, nil
}

type streamUnwatched struct {
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

func decodeStreamUnwatched(repo string, number int, payload string) (Fact, error) {
	var unwatched streamUnwatched
	if err := json.Unmarshal([]byte(payload), &unwatched); err != nil {
		return nil, fmt.Errorf("decode the stream unwatched notice of %s#%d: %w", repo, number, err)
	}
	if unwatched.Reason == "" {
		return nil, fmt.Errorf("the stream unwatched notice of %s#%d names no reason", repo, number)
	}
	return PullRequestUnwatched{Repo: repo, Number: number, Reason: unwatched.Reason, At: unwatched.At.UTC()}, nil
}

type githubDecoded struct {
	fact    Fact
	unread  []string
	refused *checksRefusal
	foreign *foreignHead
}

func decodeGitHubFact(subject string, repositories []ghrepo.Repository, links *linkIndex, payload string) (decoded githubDecoded, err error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &raw); err != nil || raw == nil {
		return githubDecoded{}, nil
	}
	repo, _ := rawString(raw, "repo")
	at := slices.IndexFunc(repositories, func(heard ghrepo.Repository) bool { return strings.EqualFold(heard.String(), repo) })
	if at < 0 {
		return githubDecoded{}, nil
	}
	repository := repositories[at]
	kind, ok := rawString(raw, "kind")
	if !ok {
		return githubDecoded{}, nil
	}
	switch kind {
	case "pr":
		decoded.fact, decoded.foreign, err = decodePullRequest(repository, links, raw)
	case "review":
		decoded.fact, decoded.unread, err = decodeReview(repository, links, raw)
	case "push":
		decoded.fact, err = decodePush(repository, links, raw)
	case "checks":
		var reason string
		if decoded.fact, decoded.unread, reason = decodeChecks(subject, repository, links, raw); reason != "" {
			decoded.refused = &checksRefusal{reason: reason, settlement: readSettlement(raw)}
		}
	}
	return decoded, err
}

func decodePullRequest(repository ghrepo.Repository, links *linkIndex, raw map[string]json.RawMessage) (Fact, *foreignHead, error) {
	branch, _ := rawString(raw, "head_ref")
	_, isIssueBranch := claim.BranchIssue(branch)
	named := repository.String()
	if !isIssueBranch {
		number, numbered := rawNumber(raw, "number")
		if !numbered {
			return nil, nil, nil
		}
		var linked bool
		if named, linked = links.linked(named, number); !linked {
			return nil, nil, nil
		}
	}
	if headRepo, _ := rawString(raw, "head_repo"); !strings.EqualFold(headRepo, repository.String()) {
		if !isIssueBranch {
			return nil, nil, nil
		}
		return nil, &foreignHead{branch: branch, headRepo: headRepo}, nil
	}
	fact, err := pullRequestFact(named, branch, raw)
	return fact, nil, err
}

func pullRequestFact(repo, branch string, raw map[string]json.RawMessage) (Fact, error) {
	number, action, ok := githubIdentity(raw)
	if !ok {
		return nil, nil
	}
	sha, _ := rawString(raw, "head_sha")
	base, _ := rawString(raw, "base_ref")
	body, _ := rawString(raw, "body")
	updatedAt, _ := rawTimestamp(raw, "updated_at")
	var draft *bool
	if action == "opened" || action == "reopened" || action == "synchronize" {
		if flag, ok := rawString(raw, "draft"); ok && (flag == "true" || flag == "false") {
			draft = new(flag == "true")
		}
	}
	switch action {
	case "opened", "reopened":
		if sha == "" {
			return nil, nil
		}
		url, _ := rawString(raw, "url")
		return PullRequestOpened{Repo: repo, Number: number, Branch: branch, HeadSHA: sha, Base: base, Body: body, URL: url, UpdatedAt: updatedAt,
			Reopened: action == "reopened", Draft: draft}, nil
	case "synchronize":
		if sha == "" {
			return nil, nil
		}
		before, _ := rawString(raw, "before")
		sender, _ := rawString(raw, "sender")
		return PullRequestSynchronized{Repo: repo, Number: number, Branch: branch, Before: before, Sender: sender, HeadSHA: sha, Base: base, Body: body,
			UpdatedAt: updatedAt, Draft: draft}, nil
	case "edited":
		state, _ := rawString(raw, "state")
		if state != "open" || base == "" || sha == "" || updatedAt.IsZero() {
			return nil, nil
		}
		return PullRequestSynchronized{Repo: repo, Number: number, Branch: branch, HeadSHA: sha, Base: base,
			UpdatedAt: updatedAt, BaseOnly: true}, nil
	case "closed":
		if merged, _ := rawString(raw, "merged"); merged == "true" {
			return mergedFact(repo, number, sha, base, raw), nil
		}
		closedAt, _ := rawTimestamp(raw, "closed_at")
		return PullRequestClosed{Repo: repo, Number: number, HeadSHA: sha, UpdatedAt: updatedAt, ClosedAt: closedAt}, nil
	case "dequeued":
		if sha == "" {
			return nil, nil
		}
		reason, _ := rawString(raw, "reason")
		dequeued := PullRequestDequeued{Repo: repo, Number: number, HeadSHA: sha, Reason: reason}
		if merged, _ := rawString(raw, "merged"); merged == "true" {
			merge := mergedFact(repo, number, sha, base, raw)
			dequeued.Merge = &merge
		}
		return dequeued, nil
	case "review_requested", "review_request_removed":
		if sha == "" {
			return nil, nil
		}
		return PullRequestReviewRequests{Repo: repo, Number: number, HeadSHA: sha}, nil
	case "converted_to_draft", "ready_for_review":
		return PullRequestDraft{Repo: repo, Number: number, HeadSHA: sha, Draft: action == "converted_to_draft", UpdatedAt: updatedAt}, nil
	default:
		return nil, nil
	}
}

func mergedFact(repo string, number int, sha, base string, raw map[string]json.RawMessage) PullRequestMerged {
	mergeSHA, _ := rawString(raw, "merge_commit_sha")
	mergedAt, _ := rawTimestamp(raw, "merged_at")
	return PullRequestMerged{Repo: repo, Number: number, MergeSHA: mergeSHA, HeadSHA: sha, Base: base, MergedAt: mergedAt}
}

func linkName(links *linkIndex, repository ghrepo.Repository, number int) string {
	if named, linked := links.linked(repository.String(), number); linked {
		return named
	}
	return repository.String()
}

func decodeReview(repository ghrepo.Repository, links *linkIndex, raw map[string]json.RawMessage) (Fact, []string, error) {
	number, action, ok := githubIdentity(raw)
	if !ok || (action != "submitted" && action != "dismissed") {
		return nil, nil, nil
	}
	state, _ := rawString(raw, "state")
	commitID, _ := rawString(raw, "commit_id")
	headSHA, _ := rawString(raw, "head_sha")
	author, _ := rawString(raw, "author")
	body, _ := rawString(raw, "body")
	bodyTruncated, _ := rawString(raw, "body_truncated")
	var id int64
	if text, ok := rawString(raw, "review_id"); ok && text != "" {
		parsed, err := strconv.ParseInt(text, 10, 64)
		if err != nil || parsed <= 0 {
			return nil, nil, fmt.Errorf("review_id %q is not a positive integer", text)
		}
		id = parsed
	}
	if action == "dismissed" {
		if id == 0 {
			return nil, nil, fmt.Errorf("dismissed review has no review_id")
		}
		state = "dismissed"
	}
	submittedAt, ok := rawTimestamp(raw, "submitted_at")
	var unread []string
	if !ok {
		unread = append(unread, fmt.Sprintf("submitted_at %s is not an RFC 3339 time", raw["submitted_at"]))
	}
	return PullRequestReview{Repo: linkName(links, repository, number), Number: number, ID: id, SubmittedAt: submittedAt, State: strings.ToLower(state),
		CommitID: commitID, HeadSHA: headSHA, Author: author, Body: body, BodyTruncated: bodyTruncated == "true"}, unread, nil
}

func decodePush(repository ghrepo.Repository, links *linkIndex, raw map[string]json.RawMessage) (Fact, error) {
	ref, _ := rawString(raw, "ref")
	branch, isHead := strings.CutPrefix(ref, "refs/heads/")
	if !isHead || branch == "" {
		return nil, nil
	}
	after, ok := rawString(raw, "after")
	if !ok || after == "" {
		return nil, nil
	}
	named := repository.String()
	before, _ := rawString(raw, "before")
	if _, isIssueBranch := claim.BranchIssue(branch); !isIssueBranch {
		linked := false
		if !commitid.Zero(after) {
			named, linked = links.headLinked(named, branch)
		}
		if !linked {
			return BasePush{Repo: repository.String(), Branch: branch, Before: before, After: after}, nil
		}
	}
	if commitid.Zero(after) {
		return nil, nil
	}
	pusher, _ := rawString(raw, "pusher")
	sender, _ := rawString(raw, "sender")
	push := Push{Repo: named, Branch: branch, Before: before, After: after, Pusher: pusher, Sender: sender}
	if named != repository.String() {
		push.BaseRepo = repository.String()
	}
	return push, nil
}

func decodeChecks(subject string, repository ghrepo.Repository, links *linkIndex, raw map[string]json.RawMessage) (fact Fact, unread []string, refused string) {
	number, ok := rawNumber(raw, "number")
	if !ok {
		return nil, nil, "number is absent or not a pull request number"
	}
	if subject != GitHubRepositoryPrefix(repository)+".pr."+strconv.Itoa(number)+".checks" {
		return nil, nil, fmt.Sprintf("number %d is not the pull request its subject names", number)
	}
	headSHA, ok := rawString(raw, "sha")
	if !ok {
		return nil, nil, "sha is absent or not a string"
	}
	if headSHA == "" {
		return nil, nil, "sha is empty"
	}
	runs, unread, defect := rawCheckRuns(raw["check_runs"])
	if defect != "" {
		return nil, nil, "check_runs " + defect
	}
	generation, ok := rawInt64(raw, "generation")
	if !ok {
		return nil, nil, "generation is absent or not a whole number"
	}
	if generation < 0 {
		return nil, nil, fmt.Sprintf("generation is %d, below 0", generation)
	}
	snapshot, ok := rawString(raw, "snapshot")
	if !ok {
		return nil, nil, "snapshot is absent or not a string"
	}
	if snapshot == "" {
		return nil, nil, "snapshot is empty"
	}
	failed, defect := rawStatusGroup(raw["failed"])
	if defect != "" {
		return nil, nil, "failed " + defect
	}
	cancelled, defect := rawStatusGroup(raw["cancelled"])
	if defect != "" {
		return nil, nil, "cancelled " + defect
	}
	if value, present := raw["skipped"]; present {
		skipped, unreadable := rawStatusGroup(value)
		if unreadable != "" {
			unread = append(unread, "skipped "+unreadable+": no check run of "+headSHA+" is read as skipped")
		}
		for _, name := range skipped {
			if i, found := slices.BinarySearchFunc(runs, name, func(run record.AttemptRun, name string) int {
				return strings.Compare(run.Name, name)
			}); found {
				runs[i].Conclusion = record.RunSkipped
			}
		}
	}
	concluded, unreadConcluded := rawConcludedRuns(raw["concluded_runs"])
	unread = append(unread, unreadConcluded...)
	checks := PullRequestChecks{Repo: linkName(links, repository, number), Number: number, HeadSHA: headSHA, CheckRuns: runs, Generation: generation,
		Snapshot: snapshot, Failing: failed, Cancelled: cancelled, Concluded: concluded}
	statuses, defect := rawStatuses(raw["statuses"])
	if defect != "" {
		checks.StatusesUnread = true
		return checks, append(unread, "statuses "+defect+": the pull request keeps the statuses it holds for "+headSHA), ""
	}
	checks.Statuses = statuses
	return checks, unread, ""
}

var concludedGroups = map[string]record.RunConclusion{
	"passed":    record.RunSucceeded,
	"failed":    record.RunFailed,
	"cancelled": record.RunCancelled,
	"skipped":   record.RunSkipped,
}

func rawConcludedRuns(value json.RawMessage) (runs []record.AttemptRun, unread []string) {
	if value == nil || string(value) == "null" {
		return nil, nil
	}
	var incoming []struct {
		Name       string          `json:"name"`
		ID         int64           `json:"id"`
		Conclusion json.RawMessage `json:"conclusion"`
		Group      string          `json:"group"`
	}
	if err := json.Unmarshal(value, &incoming); err != nil {
		return nil, []string{"concluded_runs does not parse as a list of runs, each a name, an id and a group: no older run of a skipped check is read"}
	}
	seen := make(map[string]struct{}, len(incoming))
	for _, item := range incoming {
		conclusion, grouped := concludedGroups[item.Group]
		_, twice := seen[item.Name]
		var defect string
		switch {
		case item.Name == "":
			defect = "concluded_runs names a run with no name"
		case item.ID <= 0:
			defect = fmt.Sprintf("concluded_runs[%s] has the id %d, not above 0", item.Name, item.ID)
		case !grouped:
			defect = fmt.Sprintf("concluded_runs[%s] is in the group %q, not passed, failed, cancelled or skipped", item.Name, item.Group)
		case twice:
			defect = fmt.Sprintf("concluded_runs names %q twice", item.Name)
		}
		if defect != "" {
			unread = append(unread, defect+": that run is not read")
			continue
		}
		seen[item.Name] = struct{}{}
		word, unreadable := rawConclusionWord(item.Conclusion)
		if unreadable != "" {
			unread = append(unread, "concluded_runs["+item.Name+"].conclusion "+unreadable+": the run is read without it")
		}
		runs = append(runs, record.AttemptRun{Name: item.Name, ID: item.ID, Conclusion: conclusion, GitHubConclusion: word})
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].Name < runs[j].Name })
	return runs, unread
}

func githubIdentity(raw map[string]json.RawMessage) (int, string, bool) {
	number, numberOK := rawNumber(raw, "number")
	action, actionOK := rawString(raw, "action")
	return number, action, numberOK && actionOK
}

func rawCheckRuns(value json.RawMessage) (runs []record.AttemptRun, unread []string, defect string) {
	if value == nil {
		return nil, nil, "is absent"
	}
	var incoming []struct {
		Name       string          `json:"name"`
		ID         int64           `json:"id"`
		Conclusion json.RawMessage `json:"conclusion"`
		AppID      json.RawMessage `json:"app_id"`
	}
	if err := json.Unmarshal(value, &incoming); err != nil {
		return nil, nil, "does not parse as a list of check runs, each a name and an id"
	}
	if len(incoming) == 0 {
		return nil, nil, "is an empty list"
	}
	seen := make(map[string]struct{}, len(incoming))
	runs = make([]record.AttemptRun, 0, len(incoming))
	for _, item := range incoming {
		if item.Name == "" {
			return nil, nil, "names a run with no name"
		}
		if item.ID <= 0 {
			return nil, nil, fmt.Sprintf("names %q with the id %d, not above 0", item.Name, item.ID)
		}
		if _, duplicate := seen[item.Name]; duplicate {
			return nil, nil, fmt.Sprintf("names %q twice", item.Name)
		}
		seen[item.Name] = struct{}{}
		word, unreadable := rawConclusionWord(item.Conclusion)
		if unreadable != "" {
			unread = append(unread, "check_runs["+item.Name+"].conclusion "+unreadable+": the run is named by its conclusion")
		}
		app, unreadable := rawAppID(item.AppID)
		if unreadable != "" {
			unread = append(unread, "check_runs["+item.Name+"].app_id "+unreadable+": the run is read with no App")
		}
		runs = append(runs, record.AttemptRun{Name: item.Name, ID: item.ID, GitHubConclusion: word, AppID: app})
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].Name < runs[j].Name })
	return runs, unread, ""
}

func rawAppID(value json.RawMessage) (app int64, defect string) {
	if value == nil || string(value) == "null" {
		return 0, ""
	}
	app, ok := rawInt64Value(value)
	if !ok {
		return 0, fmt.Sprintf("is %d bytes that are no whole number", len(value))
	}
	if app <= 0 {
		return 0, fmt.Sprintf("is %d, not above 0", app)
	}
	return app, ""
}

var conclusionWord = regexp.MustCompile(`^[a-z_]{1,32}$`)

func rawConclusionWord(value json.RawMessage) (string, string) {
	if value == nil || string(value) == "null" {
		return "", ""
	}
	var word string
	if err := json.Unmarshal(value, &word); err != nil {
		return "", "is not a string"
	}
	if len(word) > 32 {
		return "", fmt.Sprintf("is a string of %d bytes, longer than a word's 32", len(word))
	}
	if !conclusionWord.MatchString(word) {
		return "", fmt.Sprintf("is %q, not a word of lower-case letters and underscores", word)
	}
	return word, ""
}

func rawStatusGroup(value json.RawMessage) ([]string, string) {
	if value == nil {
		return nil, "is absent"
	}
	var group struct {
		Count  int      `json:"count"`
		Checks []string `json:"checks"`
	}
	if err := json.Unmarshal(value, &group); err != nil {
		return nil, "is not a group of check names"
	}
	if group.Count < 0 || len(group.Checks) != group.Count {
		return nil, fmt.Sprintf("counts %d checks and names %d", group.Count, len(group.Checks))
	}
	if slices.Contains(group.Checks, "") {
		return nil, "names a check with no name"
	}
	return group.Checks, ""
}

func rawString(raw map[string]json.RawMessage, key string) (string, bool) {
	value, present := raw[key]
	if !present {
		return "", false
	}
	var decoded string
	if err := json.Unmarshal(value, &decoded); err != nil {
		return "", false
	}
	return decoded, true
}

func rawNumber(raw map[string]json.RawMessage, key string) (int, bool) {
	value, present := raw[key]
	if !present {
		return 0, false
	}
	var integer int64
	if rawInt, ok := rawInt64Value(value); ok {
		integer = rawInt
	} else {
		var text string
		if err := json.Unmarshal(value, &text); err != nil || !decimalDigits.MatchString(text) {
			return 0, false
		}
		parsed, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return 0, false
		}
		integer = parsed
	}
	if integer < 0 || integer > int64(math.MaxInt) {
		return 0, false
	}
	return int(integer), true
}

func rawInt64(raw map[string]json.RawMessage, key string) (int64, bool) {
	value, present := raw[key]
	if !present {
		return 0, false
	}
	return rawInt64Value(value)
}

func rawInt64Value(value json.RawMessage) (int64, bool) {
	var integer int64
	if err := json.Unmarshal(value, &integer); err != nil {
		return 0, false
	}
	return integer, true
}

var decimalDigits = regexp.MustCompile(`^[0-9]+$`)

func rawTimestamp(raw map[string]json.RawMessage, key string) (time.Time, bool) {
	value, present := raw[key]
	if !present || string(value) == "null" {
		return time.Time{}, true
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		return time.Time{}, false
	}
	if text == "" {
		return time.Time{}, true
	}
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}
