package main

// edge_frames.go is the edge listener's rule for every frame it hands an outside session: the
// relay's, before it publishes a frame on the session's relay subject (sessionRelays.edgeWithholds),
// and the relay socket's, before it writes one to the client (relaySocket.forward). A frame passes
// only when it is of a project the session's token lists, when it is the session's own message, or
// when it is a GitHub event that the repository rule passes (edgeRepositories.relayVerdict).
//
// The projects are a token's own, and never a stored record's: the socket holds the token it was
// opened with, which it asks the broker about again and closes on when the answer names other
// projects (relaySocket.admitted, relaySocket.verdict), and the relay holds the token this replica
// admitted the session's registration on, in memory (edgeAdmissions). So nothing the bus stores -
// a session's entry, an interest row, a role claim, the filter of the session's consumer - can
// put another project's frame in front of the session. Every frame the rule drops is acknowledged
// undelivered and counted under its verdict's reason (frameVerdict.reason); frameAction names the
// other ways it withholds one.

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubevent"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/natsgrant"
)

// withheldProjectNotHeld is the reason envoy_edge_github_withheld_total counts a frame under that
// is of no project the session's token lists.
const withheldProjectNotHeld = "project_not_held"

// withheldAmbiguousKey is the reason envoy_edge_github_withheld_total counts a frame under that
// names a field the edge judges by under more than one top-level key, or under a key that differs
// from the field's name only in case (githubevent.ErrAmbiguousKey).
const withheldAmbiguousKey = "ambiguous_key"

// withheldPrototypeKey is the reason envoy_edge_github_withheld_total counts a frame under that
// holds a top-level "__proto__" key (githubevent.ErrPrototypeKey).
const withheldPrototypeKey = "prototype_key"

// withheldDispatchProjectUnread is the reason envoy_edge_github_withheld_total counts a Dispatch
// frame under that the edge cannot place in a project: no payload, or a payload the session's
// plugin reads as no event (dispatchFrameEvent, contracts.DispatchPayloadIsEvent), an event that
// names no project and no issue and is no person's message in the session's own conversation
// (dispatchDirectMessage), or two projects that disagree (dispatchEventProject). The frame cannot
// be shown to be of a project the token lists, so it is withheld; the log line names its subject
// and this reason, never its content.
const withheldDispatchProjectUnread = "dispatch_project_unread"

// frameKeyWithheld is the verdict on a frame whose read of a field the edge judges by answered err
// (githubevent.ExactField): withheld, counted under withheldPrototypeKey for a "__proto__" key and
// under withheldAmbiguousKey for a key readers disagree on, so the log and the count say why.
func frameKeyWithheld(err error) frameVerdict {
	if errors.Is(err, githubevent.ErrPrototypeKey) {
		return frameDrops(withheldPrototypeKey)
	}
	return frameDrops(withheldAmbiguousKey)
}

// withheldNotAdmitted is why the relay withholds, unacknowledged and uncounted, a frame of a
// session this listener admitted no registration of (sessionRelays.edgeWithholds).
const withheldNotAdmitted = "not_admitted"

// frameAction is what the edge does with a frame (edgeFrameVerdict): the control flow its callers
// switch on, so a new mode is a value they must handle rather than a reason string that falls
// through to acknowledge-and-count. The metric label a counted drop or a withhold carries is
// frameVerdict.reason, a field apart from the action.
type frameAction uint8

const (
	// framePass delivers the frame.
	framePass frameAction = iota
	// frameDrop acknowledges the frame undelivered and counts it under its reason.
	frameDrop
	// frameHold withholds the frame unacknowledged, for the consumer to deliver again, and is never
	// counted: the relay leaves a frame of a session it admitted no registration of so
	// (withheldNotAdmitted), and the relay socket answers nak a too-large notice it could not verify
	// (relaySocket.noticeVerdict), so the relay sends it again.
	frameHold
	// frameAnswerUnknown withholds a GitHub frame for want of a fresh repository answer: the relay
	// marks the session's gap and acknowledges it, the socket answers it nak, and it is sent again.
	frameAnswerUnknown
	// frameGiveBack hands the frame back with the relay's nak delay, uncounted, to be judged again
	// at its redelivery: a frame of a private project a listener that is not an edge cannot yet
	// place for its session (privateWithholds). Only that relay reaches it.
	frameGiveBack
)

// frameVerdict is the edge's decision on one frame: its action, the metric label (reason) a
// counted drop or a withhold logs under, and whether a fresh repository answer made it (answered):
// a GitHub event relayed because a fresh answer names its repository, or dropped because every
// answer of the session's projects is fresh and none names it (relayVerdict). Only such a verdict
// ends a run of GitHub frames given back for want of an answer (sessionRelays.endGiveBacks,
// relaySocket.endUnknownNaks); a drop of an event that names no repository, or of an envelope that
// is no GitHub event, says nothing of the answer.
type frameVerdict struct {
	action   frameAction
	reason   string
	answered bool
}

func framePasses() frameVerdict             { return frameVerdict{action: framePass} }
func frameDrops(reason string) frameVerdict { return frameVerdict{action: frameDrop, reason: reason} }
func frameHolds() frameVerdict              { return frameVerdict{action: frameHold, reason: withheldNotAdmitted} }
func frameAnswerUnknownVerdict() frameVerdict {
	return frameVerdict{action: frameAnswerUnknown, reason: withheldAnswerUnknown}
}
func frameGivesBack() frameVerdict { return frameVerdict{action: frameGiveBack} }

// edgeFrameVerdict is whether the edge withholds from sessionID, whose token lists projects, a
// frame of the message stored on subject with data, and why. Every field of data it judges by is
// read by its exact top-level key, as the session's plugin reads the frame
// (githubevent.ExactField), and a frame that holds such a field under more than one key, or under
// a key that differs from the field's name only in case, is withheld: readers disagree on which of
// those keys a field is. A frame with a top-level "__proto__" key is withheld too, on every
// branch: the plugin reads that key's fields as the envelope's own (githubevent.ErrPrototypeKey).
// A Dispatch frame (source "dispatch") is never a task-subagent frame. On other subjects it is
// withheld unless its payload is an event the session's plugin shows
// (contracts.DispatchPayloadIsEvent) of a project the token lists (dispatchFrameWithheld,
// dispatchEventProject), or a person's message in the session's own conversation on its own agent
// subject (dispatchDirectMessage); one the edge cannot place in a project is withheld under
// dispatch_project_unread.
//
//   - a GitHub event is the repository rule's (relayVerdict), with no reader withheld
//     answer_unknown, and one whose envelope names a topic that is no GitHub event's is withheld;
//   - a message on an agent subject passes only on the session's own (ownFrameAgentSubject): a
//     role message - a role-lane forward or a role-marked send, told by the read the session
//     relay tells one by (readRoleFrame) - is judged by the project its role's claim works for
//     (roleOfProjects), not by the subject it is stored on, since a forged role claim or a kept
//     or taken copy can store another project's role's message on the session's own subject, but
//     only where a role message's topic is: a role lane, or an agent subject (roleFrameVerdict,
//     roleMarkOnAgentSubject). A frame with a role mark of a project the token does not list is
//     withheld wherever its topic points; one whose topic is neither, or names no topic, is
//     judged by its topic, as a frame with no role mark. Any other frame, a message whose role
//     that read cannot tell among them, as the relay sends one, passes by the topic its envelope
//     names: the session's own agent subject is a message to the session, a send or a dead
//     letter, which passes, and any other topic is judged as a frame of that topic. A forward of
//     a GitHub event or of another agent subject, an envelope that names no topic, and a frame
//     encoding/json does not read (githubevent.IsJSON) that is no role message whose topic is a
//     role lane or an agent subject, are withheld;
//   - every other frame passes when contracts.SubjectProject gives it a project the token lists
//     and, where its envelope names a topic, that topic is of the same project: the subject a
//     relay header names and the envelope it carries are both what a publisher on the relay
//     subject writes, so a frame whose envelope names another project's event under a header of
//     the token's project is withheld.
func edgeFrameVerdict(repositories *edgeRepositories, sessionID string, projects []string, subject string, data []byte) frameVerdict {
	topic, named, err := exactFrameTopic(data)
	if err != nil {
		return frameKeyWithheld(err)
	}
	if bus.IsTaskSubagentAgentTopic(subject) || bus.IsTaskSubagentAgentTopic(topic) {
		// A task subagent is not a role holder and cannot receive forwards of other topics.
		if topic != subject || !ownTaskSubagentTopic(sessionID, projects, subject) || !githubevent.IsJSON(data) {
			return frameDrops(withheldProjectNotHeld)
		}
		source, _, err := githubevent.ExactField(data, "source")
		if err != nil {
			return frameKeyWithheld(err)
		}
		role, _, err := githubevent.ExactField(data, "role")
		if err != nil {
			return frameKeyWithheld(err)
		}
		if source != "agent" || role != "" {
			return frameDrops(withheldProjectNotHeld)
		}
		return framePasses()
	}
	// A Dispatch frame (source "dispatch") is judged by the project of the event its payload
	// carries before the subject or topic can admit it: a route, claim, follow, mention, targeted
	// message or role forward names its recipient but need not name its project in the topic.
	// A person's message in their own conversation is the exception.
	if verdict, withheld := dispatchFrameWithheld(data, sessionID, projects, subject); withheld {
		return verdict
	}
	if strings.HasPrefix(subject, contracts.GithubTopicPrefix) {
		if named && !strings.HasPrefix(topic, contracts.GithubTopicPrefix) {
			return frameDrops(withheldProjectNotHeld)
		}
		if contracts.IsGithubCIKindSubject(subject) && topic != subject {
			return frameDrops(withheldProjectNotHeld)
		}
		if repositories == nil {
			return frameAnswerUnknownVerdict()
		}
		return repositories.relayVerdict(projects, subject, data)
	}
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		if !ownFrameAgentSubject(sessionID, projects, subject) {
			return frameDrops(withheldProjectNotHeld)
		}
		// A role message - a role-lane forward, whose topic names the lane, or a role-marked
		// send, whose role mark names the role - is judged by the project its role's claim works
		// for (roleOfProjects), not by the subject the frame is stored on. A forged role claim can
		// name the session for another project's role and have Dispatch send that role's message
		// on the session's own subject, and a kept or a taken copy of the session's own project's
		// role keeps the previous holder's subject as its topic; both reach the session on its own
		// agent subject. The role is read as the session relay, a takeover pass and the kept
		// lane's walk read it (readRoleFrame): its topic, as the plugins' transport reads it, and
		// its role mark, each by its exact key, past a byte order mark and at any depth, so a frame
		// the relay tells a role message is judged by that role here, whatever encoding/json makes
		// of its other fields. It holds a role lane to the project edgeTopicRule does
		// (contracts.RoleClaimOf). A frame whose role mark readers disagree on - one under more
		// than one "role" key, or under a key that differs from "role" only in case, which
		// readRoleFrame passes over and encoding/json takes - is withheld first, as one whose topic
		// they disagree on is above (githubevent.ExactField). A role mark is judged by its role only
		// where a role message's topic is (roleFrameVerdict): the plugin shows the frame by its
		// topic, so a mark of the token's project on another project's event would pass that
		// event. A message whose role that read cannot tell is no role message, as the relay sends
		// it, and is judged by its topic below, and so is a role-marked frame roleFrameVerdict
		// leaves to it; one encoding/json does not read (githubevent.IsJSON) is withheld there, as it
		// was when the edge read the topic with encoding/json.
		if _, _, err := githubevent.ExactField(data, "role"); err != nil {
			return frameKeyWithheld(err)
		}
		if frame, err := readRoleFrame(data); err == nil && frame.role != "" {
			if verdict, judged := roleFrameVerdict(frame, projects); judged {
				return verdict
			}
		}
		if !named || !githubevent.IsJSON(data) {
			return frameDrops(withheldProjectNotHeld)
		}
		if ownFrameAgentSubject(sessionID, projects, topic) {
			return framePasses()
		}
		if strings.HasPrefix(topic, contracts.GithubTopicPrefix) || strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
			return frameDrops(withheldProjectNotHeld)
		}
		subject = topic
	}
	project, _, ok := contracts.SubjectProject(subject)
	if !ok || !slices.Contains(projects, project) {
		return frameDrops(withheldProjectNotHeld)
	}
	if named {
		if topicProject, _, ok := contracts.SubjectProject(topic); !ok || topicProject != project {
			return frameDrops(withheldProjectNotHeld)
		}
	}
	return framePasses()
}

// exactFrameTopic is the topic of the envelope that data holds, read by its exact top-level key
// (githubevent.ExactField), and false when data holds no JSON object or its object names no topic.
// It answers githubevent.ErrAmbiguousKey for a frame whose topic readers disagree on: the
// session's plugin reads the last "topic" key (JSON.parse), and encoding/json, which the edge read
// the topic with before, the last key equal to "topic" ignoring case, so a later "Topic" key passed
// a frame under one topic that the session then read under another. It answers
// githubevent.ErrPrototypeKey for a frame with a top-level "__proto__" key, whose "topic" the
// plugin reads when the frame holds none.
func exactFrameTopic(data []byte) (string, bool, error) {
	return githubevent.ExactField(data, "topic")
}

// roleFrameVerdict is the edge's verdict on frame, a role message on the session's own agent
// subject (readRoleFrame), and false for one it leaves to be judged by its topic, as a frame with
// no role mark. A role message's topic is a role lane (a lane forward, roleForward.forwarded) or
// an agent subject (a role-marked send, contracts.AgentSendEnvelope, or a kept or taken copy, on
// the previous holder's subject). The edge cannot tell which session held a role before, so it
// checks the topic's form alone (roleMarkOnAgentSubject): an agent subject in the old form, or in
// the new form under one of the token's projects. On a lane or such a subject the frame is judged
// by its role, the lane's for a lane forward and the role mark's otherwise (roleOfProjects). A
// role mark of a project the token does not list is withheld on any topic, a lane of the token's
// project among them: off a lane that is the verdict readRoleFrame's role already gives such a
// frame, and on a lane it costs nothing, since no producer puts a role mark on a lane forward. A
// frame whose topic is neither - another project's event, a GitHub event, an agent subject of a
// project the token does not list - or that names no topic is left to its topic, since a mark of
// the token's project there would pass another project's event, which the plugin shows by its
// topic. The verdict beside false is a drop, so a caller that ignores the bool withholds the frame
// rather than delivering it (framePass is frameAction's zero value).
func roleFrameVerdict(frame roleFrame, projects []string) (frameVerdict, bool) {
	topic, _ := fieldText("topic", frame.topic)
	if mark, _ := fieldText("role", frame.mark); mark != "" {
		if markRole := store.RoleClaimKeyOf(mark); markRole != "" && !roleOfProjects(markRole, projects) {
			return frameDrops(withheldProjectNotHeld), true
		}
	}
	if _, lane := roleOfLaneTopic(topic); !lane && !roleMarkOnAgentSubject(projects, topic) {
		return frameDrops(withheldProjectNotHeld), false
	}
	if roleOfProjects(frame.role, projects) {
		return framePasses(), true
	}
	return frameDrops(withheldProjectNotHeld), true
}

// roleMarkOnAgentSubject reports whether a role mark counts on a frame whose topic is topic: the
// topic is an agent subject in a form a message is stored on, the old form naming one session
// alone (contracts.LegacyAgentSubject, which contracts.AgentSendEnvelope writes) or the new form
// naming one session under one of projects (contracts.AgentSubject). The wildcard project, which no
// publisher stores a message under, and another project's agent subject are none.
func roleMarkOnAgentSubject(projects []string, topic string) bool {
	rest, ok := strings.CutPrefix(topic, contracts.AgentTopicPrefix)
	if !ok {
		return false
	}
	project, session, scoped := strings.Cut(rest, ".")
	if !scoped {
		return natsgrant.SessionToken(project)
	}
	return slices.Contains(projects, project) && natsgrant.SessionToken(session)
}

// dispatchFrameWithheld is the edge's verdict on a Dispatch frame (an envelope whose exact "source"
// key holds "dispatch", as the plugin tells one, packages/envoy-client/src/delivery.ts) and true
// when it withholds it: under withheldProjectNotHeld when the project of the event it carries
// (dispatchFrameEvent, dispatchEventProject) is not one of projects, under
// withheldDispatchProjectUnread when the edge cannot place the event in a project and it is no
// person's message to the session on its own agent subject (dispatchDirectMessage), and under
// ambiguous_key or prototype_key when the source, the payload or a field of the event is a key
// readers disagree on. It answers false for any other frame, for a Dispatch frame of one of
// projects, and for such a direct message, each of which the rest of the rule then judges; the
// verdict beside false is a drop, so a caller that ignores the bool withholds the frame. Every edge
// token is an outside token, restricted to the projects it lists, and edgeFrameVerdict runs at the
// edge alone (sessionRelays.edgeWithholds, relaySocket.forward); a listener that is no edge one
// reads a Dispatch frame's event project with the same readers for the private rule alone
// (privateFrameProjects).
func dispatchFrameWithheld(data []byte, sessionID string, projects []string, subject string) (frameVerdict, bool) {
	source, _, err := githubevent.ExactField(data, "source")
	if err != nil {
		return frameKeyWithheld(err), true
	}
	if source != "dispatch" {
		return frameDrops(withheldProjectNotHeld), false
	}
	event, delivery, err := dispatchFrameEvent(data)
	if err != nil {
		return frameKeyWithheld(err), true
	}
	if event == nil {
		return frameDrops(withheldDispatchProjectUnread), true
	}
	project, named := dispatchEventProject(event)
	switch {
	case project != "" && slices.Contains(projects, project):
		return frameDrops(withheldProjectNotHeld), false
	case project != "":
		return frameDrops(withheldProjectNotHeld), true
	case named || delivery == nil:
		return frameDrops(withheldDispatchProjectUnread), true
	}
	direct, err := dispatchDirectMessage(event, delivery, sessionID)
	switch {
	case err != nil:
		return frameKeyWithheld(err), true
	case direct && ownFrameAgentSubject(sessionID, projects, subject):
		return frameDrops(withheldProjectNotHeld), false
	}
	return frameDrops(withheldDispatchProjectUnread), true
}

// dispatchFrameEvent is the event a Dispatch frame's payload carries, as the session's plugin
// shows it, and, for a targeted payload, its delivery line; a nil event for a payload the plugin
// shows no event of. The plugin reads the payload with readDispatchPayload (packages/contracts),
// and contracts.DispatchPayloadIsEvent reads it by the shapes gen-go renders from that function's
// schemas, so the edge judges a payload only when the plugin would show it as an event; one it
// shows as no event - no JSON, or no event's or targeted frame's shape - the plugin shows only as
// unrecognised. A payload with a "delivery" key is a targeted frame (a mention or a targeted
// message the API sends), whose event is its "event" field and which holds those two keys and no
// other, so nothing beside the event can disagree with it; any other payload is the event itself
// (an outbox copy on an owner topic, a route, a follow or a role forward). A key of the payload or
// the event that readers disagree on is githubevent.ErrAmbiguousKey or githubevent.ErrPrototypeKey
// (exactJSONObject).
func dispatchFrameEvent(data []byte) (event map[string]json.RawMessage, delivery json.RawMessage, err error) {
	payload, named, err := githubevent.ExactPayload(data)
	if err != nil || !named {
		return nil, nil, err
	}
	frame, err := exactJSONObject(payload)
	if err != nil || frame == nil {
		return nil, nil, err
	}
	event = frame
	if raw, targeted := frame["delivery"]; targeted {
		if len(frame) != 2 || frame["event"] == nil {
			return nil, nil, nil
		}
		if event, err = exactJSONObject(frame["event"]); err != nil || event == nil {
			return nil, nil, err
		}
		delivery = raw
	}
	if !contracts.DispatchPayloadIsEvent(payload) {
		return nil, nil, nil
	}
	return event, delivery, nil
}

// dispatchEventProject is the project of event, a Dispatch event dispatchFrameEvent read: its
// "project", or, where that is empty, the project its "issue_key" names (contracts.IssueProject),
// since Dispatch's mention and targeted-message frames carry an issue's event with an empty
// project; both named must agree. It answers "" for an event it cannot place in one project (an
// issue key that is none, or a project and an issue key that disagree), and named false for an
// event that names neither field.
func dispatchEventProject(event map[string]json.RawMessage) (project string, named bool) {
	project, issueKey := jsonText(event["project"]), jsonText(event["issue_key"])
	if issueKey == "" {
		return project, project != ""
	}
	issueProject, ok := contracts.IssueProject(issueKey)
	if !ok || (project != "" && project != issueProject) {
		return "", true
	}
	return issueProject, true
}

// directMessageEventKeys and directMessageKeys are the keys a direct message's delivery frame may
// hold in its event and in the event's payload (dispatchDirectMessage): the event's header, and the
// message - its id, its sender, its body, its target, the thread it answers in the same
// conversation, the broadcast it is a copy of, its times, its edit and delete marks ("edited_at",
// "deleted_at", "deleted_by") and its attempts - which is all a person's message to a session in
// its own conversation carries (message_delivery.go builds the frame from messageEvent and
// messageReplyThread.payload). A key of neither list, such as an issue, a document, a project,
// references or thread logins, makes a frame no direct message.
var (
	directMessageEventKeys = []string{"id", "issue_key", "artifact_id", "project", "seq", "type", "actor", "notify", "created_at", "payload"}
	directMessageKeys      = []string{"id", "issue_key", "author", "body", "target", "in_reply_to", "broadcast_id",
		"created_at", "edited_at", "deleted_at", "deleted_by", "deliveries", "reply_block", "body_truncated", "reply_body", "thread_target"}
)

// dispatchDirectMessage reports whether event, the event of a targeted Dispatch payload whose
// delivery is delivery and that names no project and no issue (dispatchEventProject), is a direct
// message to sessionID: a person's message in the session's own conversation (POST
// /api/v1/agents/{session_id}/messages, the dashboard's conversation send, a broadcast's copy to
// the session), which belongs to no issue. Such a message is the session's own, as a send to it
// is, and the edge passes it on the session's own agent subject. Dispatch's targeted frame of a
// message names its recipient in the message's "target" ("session:<id>"); its delivery line holds
// the attempt and the mode alone. The outbox publishes no issue-less event (its batch skips an
// event with no owner), and a message's delivery receipt is never sent to a session, so this
// payload is the API's delivery frame alone (message_delivery.go). It holds the message and
// nothing else (the keys directMessageEventKeys and directMessageKeys name); an event naming a
// document, a message aimed at another session or in another session's thread, or an event of any
// other type is none, and is withheld as a frame the edge cannot place in a project. A comment
// mention's event names its project on every send (lockEventOwner stamps the first send's event,
// and a re-send reads it back), so it never reaches here; one whose event names no project is a
// comment.created event, which this refuses.
func dispatchDirectMessage(event map[string]json.RawMessage, delivery json.RawMessage, sessionID string) (bool, error) {
	target := "session:" + sessionID
	if !jsonKeysAmong(event, directMessageEventKeys...) || jsonText(event["type"]) != "message.created" ||
		jsonText(event["artifact_id"]) != "" {
		return false, nil
	}
	steps, err := exactJSONObject(delivery)
	if err != nil || steps == nil || !jsonKeysAmong(steps, "attempt", "mode") {
		return false, err
	}
	message, err := exactJSONObject(event["payload"])
	if err != nil || message == nil {
		return false, err
	}
	thread := jsonText(message["thread_target"])
	return jsonKeysAmong(message, directMessageKeys...) && jsonText(message["issue_key"]) == "" &&
		jsonText(message["target"]) == target && (thread == "" || thread == target), nil
}

// exactJSONObject is the top-level fields of the JSON object doc by their exact keys, read once
// (githubevent.TopLevelFields), and nil for a doc that is no JSON object. A doc holding a key
// twice, or two keys equal ignoring case as encoding/json matches a key into a struct field
// (strings.EqualFold), is githubevent.ErrAmbiguousKey: readers disagree on which value such a
// field has. A doc with a top-level "__proto__" key is githubevent.ErrPrototypeKey.
func exactJSONObject(doc []byte) (map[string]json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	folded := map[string]bool{}
	ambiguous, prototype := false, false
	_, err := githubevent.TopLevelFields(doc, func(token, raw []byte) {
		name := githubevent.Key(token)
		if name == "__proto__" {
			prototype = true
			return
		}
		fold := foldedKey(name)
		if folded[fold] {
			ambiguous = true
			return
		}
		folded[fold], fields[name] = true, raw
	})
	switch {
	case err != nil:
		return nil, nil
	case prototype:
		return nil, githubevent.ErrPrototypeKey
	case ambiguous:
		return nil, githubevent.ErrAmbiguousKey
	}
	return fields, nil
}

// foldedKey is key with each rune replaced by the least rune of its case-folding orbit
// (unicode.SimpleFold), so two keys strings.EqualFold matches fold to one string.
func foldedKey(key string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		return least
	}, key)
}

// jsonText is the string raw holds, empty for an absent, null, empty or non-string value.
func jsonText(raw json.RawMessage) string {
	var text string
	if raw == nil || json.Unmarshal(raw, &text) != nil {
		return ""
	}
	return text
}

// jsonKeysAmong reports whether every key of fields is one of keys.
func jsonKeysAmong(fields map[string]json.RawMessage, keys ...string) bool {
	for name := range fields {
		if !slices.Contains(keys, name) {
			return false
		}
	}
	return true
}

// ownFrameAgentSubject reports whether subject is sessionID's own agent subject in a form a
// message is stored on: ownAgentSubject's forms without the wildcard project, which no publisher
// stores a message under, so it is no one's here.
func ownFrameAgentSubject(sessionID string, projects []string, subject string) bool {
	return ownAgentSubject(sessionID, projects, subject) && subject != contracts.AgentTopicPrefix+"*."+sessionID
}

// edgeAdmissions is the projects of the token each session's latest registration or role claim on
// this replica was admitted on (subscribeHandler, and the claim's admitHeld in api.go), the list
// the relay holds that session's frames to (sessionRelays.edgeWithholds). It is memory only and is
// never read back from a record: a session this replica admitted no registration or role claim of
// since it started has none here, and the relay holds its messages in its consumer until it
// registers or claims a role through this replica (sessionRelays.relayNATS),
// which the plugin does at every heartbeat. An entry is forgotten once its session's record has
// left the session cache (prune): the map holds the sessions whose records the bucket holds and
// those admitted within the last edgeAdmissionGrace, each one session id and its token's list, at
// most oauthwire.MaxProjects keys.
type edgeAdmissions struct {
	mu       sync.Mutex
	admitted map[string]edgeAdmission
}

// edgeAdmission is the list of the token one session's latest registration on this replica was
// admitted on, and when this replica admitted it.
type edgeAdmission struct {
	projects []string
	at       time.Time
}

// edgeAdmissionGrace is how long an admission is kept whatever the session cache holds
// (edgeAdmissions.prune). A registration admits its session before it writes the session's entry
// (subscribeHandler), within sendRequestBudget, and the entry reaches the cache by the watch after
// that write; an admission younger than this may be one whose entry is still on its way, and is
// kept.
const edgeAdmissionGrace = relayPruneInterval

// admit records projects as the list of the token sessionID's registration was admitted on.
func (a *edgeAdmissions) admit(sessionID string, projects []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.admitted == nil {
		a.admitted = map[string]edgeAdmission{}
	}
	a.admitted[sessionID] = edgeAdmission{projects: slices.Clone(projects), at: time.Now()}
}

// of is the list sessionID's latest admitted registration's token carried, and whether this
// replica admitted one.
func (a *edgeAdmissions) of(sessionID string) ([]string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	admission, admitted := a.admitted[sessionID]
	return admission.projects, admitted
}

// prune forgets each admission made before cutoff whose session gone reports has no record, so a
// replica keeps no list for a session that deregistered or lapsed. gone runs under a.mu, so it may
// not reach the admissions; the session cache's Get does not. A session that registers here again
// is admitted again.
func (a *edgeAdmissions) prune(cutoff time.Time, gone func(sessionID string) bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for sessionID, admission := range a.admitted {
		if admission.at.Before(cutoff) && gone(sessionID) {
			delete(a.admitted, sessionID)
		}
	}
}
