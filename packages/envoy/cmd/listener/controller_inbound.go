package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/store"
)

func controllerProject(role string) (string, bool) {
	claim, err := contracts.RoleClaimOf(role)
	return claim.Project, err == nil && claim.Project != contracts.NoProject &&
		claim.Role == contracts.ControllerRoleToken(strings.ToLower(claim.Project))
}

// holdsControllerRole reports a proved grant. Delivery callers use the error-bearing lookup so
// they do not treat an unreadable claim as evidence that a session is unrestricted.
func (d *listenerDeps) holdsControllerRole(ctx context.Context, session string) (project string, ok bool) {
	project, err := controllerClaimProject(ctx, d.registry, session)
	return project, err == nil && project != ""
}

// The watch can name claims missing from an interest row. The session's own row can name a grant
// the watch has not delivered yet, because a grant records its role topic before writing the
// claim. Neither proves ownership: the role bucket leader decides each candidate.
func controllerClaimProject(ctx context.Context, registry *store.Registry, session string) (string, error) {
	if session == "" {
		return "", nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if registry == nil {
		return "", errors.New("this listener has no registry to read controller claims")
	}
	read := func(role string) (string, error) {
		project, controller := controllerProject(role)
		if !controller {
			return "", nil
		}
		claim, err := registry.RoleClaimFromLeader(ctx, role)
		if err != nil {
			return "", err
		}
		if claim.HolderSessionID != session {
			return "", nil
		}
		return project, nil
	}
	watched, watchErr := registry.RolesHeldBy(session)
	for _, role := range watched {
		if project, err := read(role); project != "" || err != nil {
			return project, err
		}
	}
	row, readable, err := registry.InterestFromLeader(ctx, session)
	if errors.Is(err, bus.ErrInvalidKey) && watchErr == nil {
		// A role grant cannot write an interest row for a key the store refuses.
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !readable {
		return "", watchErr
	}
	for _, topic := range row.Topics {
		lane, roleTopic := strings.CutPrefix(topic, contracts.RoleTopicPrefix)
		if !roleTopic {
			continue
		}
		name, err := contracts.RoleClaimOf(lane)
		if err != nil || slices.Contains(watched, name.Key) {
			continue
		}
		if project, err := read(name.Key); project != "" || err != nil {
			return project, err
		}
	}
	if row.Stopped {
		// The interest reaper removes role markers from stopped rows, even if the claim stands.
		return "", watchErr
	}
	// Completed controller grants leave a marker in this row. When the watch is unavailable,
	// the readable leader row and the checked markers are enough to settle the question.
	return "", nil
}

func controllerAgentSubject(session, topic string) bool {
	name, found := strings.CutPrefix(topic, contracts.AgentTopicPrefix)
	if !found {
		return false
	}
	if name == session {
		return true
	}
	project, target, found := strings.Cut(name, ".")
	return found && project != "" && (project == "*" || !strings.ContainsAny(project, "*>")) && target == session
}

// The daemon gives the controller its configured topics at launch. Registrations carry the topics,
// not that configuration, so the listener can restrict the mention shape but cannot attest the
// channel list. In particular neither a channel wildcard nor ordinary Slack message traffic passes.
func controllerSlackMention(topic string) bool {
	rest, ok := strings.CutPrefix(topic, "notifications.slack.")
	if !ok {
		return false
	}
	team, rest, ok := strings.Cut(rest, ".")
	if !ok || team == "" || team != "*" && strings.ContainsAny(team, "*>") {
		return false
	}
	channel, kind, ok := strings.Cut(rest, ".")
	return ok && kind == "mention" && len(channel) > 1 && (channel[0] == 'C' || channel[0] == 'G') &&
		strings.Trim(channel[1:], "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") == ""
}

func controllerDeliverySubject(session, topic string) bool {
	return controllerAgentSubject(session, topic) || controllerSlackMention(topic)
}

func controllerHumanMention(subject, source, topic, payload string) bool {
	if source != "slack" || subject != topic || !controllerSlackMention(subject) {
		return false
	}
	var mention struct {
		Event string `json:"event_type"`
		User  string `json:"user_id"`
		Bot   string `json:"bot_id"`
	}
	return json.Unmarshal([]byte(payload), &mention) == nil && mention.Event == "app_mention" &&
		strings.TrimSpace(mention.User) != "" && mention.Bot == ""
}

func controllerFrameIsHumanMention(msg bus.SessionMessage) bool {
	if !controllerSlackMention(msg.Subject) {
		return false
	}
	var envelope struct {
		Source  string `json:"source"`
		Topic   string `json:"topic"`
		Payload string `json:"payload"`
	}
	return json.Unmarshal(msg.Data, &envelope) == nil &&
		controllerHumanMention(msg.Subject, envelope.Source, envelope.Topic, envelope.Payload)
}

func controllerTopicAllowed(ctx context.Context, registry *store.Registry, session, project, topic string) (bool, error) {
	if controllerDeliverySubject(session, topic) {
		return true, nil
	}
	lane, ok := strings.CutPrefix(topic, contracts.RoleTopicPrefix)
	if !ok {
		return false, nil
	}
	name, err := contracts.RoleClaimOf(lane)
	if err != nil {
		return false, nil
	}
	laneProject, controller := controllerProject(name.Key)
	if !controller {
		return false, nil
	}
	if laneProject == project {
		return true, nil
	}
	claim, err := registry.RoleClaimFromLeader(ctx, name.Key)
	return claim.HolderSessionID == session, err
}

func (d *listenerDeps) controllerSubscriptionPolicy(ctx context.Context, session string, topics []string) (muted []string, refusal *edgeRefusal, err error) {
	if !slices.ContainsFunc(topics, func(topic string) bool { return !controllerDeliverySubject(session, topic) }) {
		return nil, nil, nil
	}
	project, err := controllerClaimProject(ctx, d.registry, session)
	if err != nil || project == "" {
		return nil, nil, err
	}
	var refused []string
	var saved []string
	for _, topic := range topics {
		allowed, err := controllerTopicAllowed(ctx, d.registry, session, project, topic)
		if err != nil {
			return nil, nil, err
		}
		if allowed || slices.Contains(refused, topic) || slices.Contains(muted, topic) {
			continue
		}
		if _, legacy := bus.ControllerNoticeRole(topic); !legacy {
			if saved == nil {
				plan, err := d.registry.PlanInterestAfterConflict(ctx, session, nil)
				if err != nil {
					return nil, nil, err
				}
				saved = plan.Topics
				if saved == nil {
					saved = []string{}
				}
			}
			if slices.Contains(saved, topic) {
				muted = append(muted, topic)
				continue
			}
		}
		refused = append(refused, topic)
	}
	if len(refused) == 0 {
		return muted, nil, nil
	}
	answer := refuseEdge(http.StatusForbidden, edgeTopicNotInProject,
		fmt.Sprintf("%s not followed: a controller receives its own agent messages, its role messages and Slack app mentions", strings.Join(refused, ", ")), "topics")
	answer.body.Refused = refused
	return muted, answer, nil
}

func controllerConsumerTopics(ctx context.Context, registry *store.Registry, session string, topics []string) ([]string, error) {
	// Role lane topics are never consumer filters. The role forwarder stores accepted role
	// messages on the holder's agent subject.
	ambient := func(topic string) bool { return !bus.RoleLane(topic) && !controllerDeliverySubject(session, topic) }
	if !slices.ContainsFunc(topics, ambient) {
		return topics, nil
	}
	project, err := controllerClaimProject(ctx, registry, session)
	if err != nil || project == "" {
		return topics, err
	}
	return slices.DeleteFunc(slices.Clone(topics), ambient), nil
}

func controllerMatchingTopics(ctx context.Context, registry *store.Registry, row store.Interest, subject string) ([]string, error) {
	if _, legacy := bus.ControllerNoticeRole(subject); legacy {
		return []string{}, nil
	}
	matching := store.MatchingTopics(row.Topics, subject)
	if !slices.ContainsFunc(matching, func(topic string) bool { return !controllerDeliverySubject(row.SessionID, topic) }) {
		return matching, nil
	}
	project, err := controllerClaimProject(ctx, registry, row.SessionID)
	if err != nil || project == "" {
		return matching, err
	}
	kept := matching[:0]
	for _, topic := range matching {
		allowed, err := controllerTopicAllowed(ctx, registry, row.SessionID, project, topic)
		if err != nil {
			return nil, err
		}
		if allowed {
			kept = append(kept, topic)
		}
	}
	return kept, nil
}

var errControllerFrameRefused = errors.New("the controller does not receive this topic")

func controllerFramePermission(ctx context.Context, registry *store.Registry, session, subject string, humanMention bool) error {
	// The notice lane is retired even when a stale consumer still belongs to its former holder.
	if _, legacy := bus.ControllerNoticeRole(subject); legacy {
		return errControllerFrameRefused
	}
	project, err := controllerClaimProject(ctx, registry, session)
	if err != nil {
		return err
	}
	if project == "" {
		return nil
	}
	if humanMention {
		plan, err := registry.PlanInterestAfterConflict(ctx, session, nil)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(store.MatchingTopics(plan.Topics, subject), controllerSlackMention) {
			return nil
		}
	}
	return errControllerFrameRefused
}

func controllerMessageRefusal(target string) string {
	return "the controller does not receive this message at " + target +
		". Publish a board request to your project's controller role, set a priority you may set, or contact the issue's architect."
}

type controllerDispatchAddress struct {
	Target  string `json:"target"`
	Session string `json:"session_id"`
}

type controllerDispatchEvent struct {
	Type    string `json:"type"`
	Project string `json:"project"`
	Contact bool   `json:"controller_contact"`
	Actor   struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
		Act  *struct {
			Session string `json:"session"`
		} `json:"act"`
	} `json:"actor"`
	Payload struct {
		Target       string                      `json:"target"`
		NamedTargets []string                    `json:"named_targets"`
		Mentions     []controllerDispatchAddress `json:"mentions"`
	} `json:"payload"`
}

func (e controllerDispatchEvent) person() bool {
	return e.Actor.Kind == "user" && (e.Actor.Act == nil || e.Actor.Act.Session == "")
}

func controllerDispatchContact(item contracts.Envelope) bool {
	if item.Source != "dispatch" {
		return false
	}
	// HTTP ingress authenticates Dispatch's principal before it reads this wrapper. An
	// agent can choose payload fields but cannot send them under source "dispatch".
	var frame struct {
		Event controllerDispatchEvent `json:"event"`
	}
	if json.Unmarshal([]byte(item.Payload), &frame) != nil || !frame.Event.person() {
		return false
	}
	switch frame.Event.Type {
	case "message.created", "comment.created", "comment.replied":
		return true
	default:
		return false
	}
}

// Raw Dispatch events need a separate check. The same outbox also stored older automatic
// copies, so a person's authorship alone does not admit every raw event.
func controllerDispatchCopy(item contracts.Envelope, project, role, session string) bool {
	if controllerDispatchContact(item) {
		return true
	}
	if item.Source != "dispatch" {
		return false
	}
	var event controllerDispatchEvent
	if json.Unmarshal([]byte(item.Payload), &event) != nil {
		return false
	}
	if event.Type == "controller.feed" {
		return event.Project == project && event.Actor.Kind == "system" && event.Actor.ID == "controller-feed"
	}
	if !event.person() {
		return false
	}
	if event.Contact {
		return true
	}
	addressed := func(target string) bool {
		if roleName, ok := strings.CutPrefix(target, "role:"); ok {
			return role != "" && store.RoleClaimKeyOf(roleName) == role
		}
		return session != "" && target == "session:"+session
	}
	switch event.Type {
	case "comment.created":
		return slices.ContainsFunc(event.Payload.Mentions, func(mention controllerDispatchAddress) bool {
			return addressed(mention.Target) || session != "" && mention.Session == session
		})
	case "message.created", "message.answered":
		return addressed(event.Payload.Target)
	case "ask.answered":
		return slices.ContainsFunc(event.Payload.NamedTargets, addressed)
	default:
		return false
	}
}

func controllerQuietTreePayload(payload string) bool {
	var notice struct {
		Kind string `json:"kind"`
	}
	return json.Unmarshal([]byte(payload), &notice) == nil && notice.Kind == "tree-stalled"
}

func controllerQuietTree(project, role string, item contracts.Envelope, provedDaemon bool) bool {
	if !provedDaemon || item.SourceSession != ciphertoken.LegionDaemonSessionPrefix+project {
		return false
	}
	topicRole, ok := roleOfLaneTopic(item.Topic)
	return ok && topicRole == role && controllerQuietTreePayload(item.Payload)
}

const controllerBoardPublishPrefix = "envoy-controller-board."

func admitControllerPublish(r *http.Request, item *contracts.Envelope, project string) bool {
	role := contracts.ControllerRoleToken(strings.ToLower(project))
	caller, proved := brokerCaller(r)
	ownProject := proved && slices.Contains(caller.Projects, project)
	if item.SourceSession == "" && ownProject && daemonCaller(r) && controllerQuietTreePayload(item.Payload) {
		// An older daemon does not name a sender. Only the verified daemon
		// credential can supply its name for the quiet-tree notice.
		item.SourceSession = caller.Session
	}
	if controllerBoardRequest(project, role, *item, ownProject && caller.Session == item.SourceSession && !caller.Delegated) {
		// Older keepers copy the envelope but rebuild its transport headers.
		// The agent publish API does not take a caller's source event ID.
		item.SourceEventID = controllerBoardPublishPrefix + item.SourceEventID
		return true
	}
	return controllerDispatchContact(*item) || controllerQuietTree(project, role, *item, daemonSendsAsItself(r, *item))
}

// controllerBoardRequest is the only agent exception. The route supplies the authenticated
// project, and the kept lane supplies the project the listener stamped when it accepted it.
func controllerBoardRequest(project, role string, item contracts.Envelope, provedProject bool) bool {
	if !provedProject || item.Source != "agent" || item.SourceSession == "" ||
		strings.HasPrefix(item.SourceSession, ciphertoken.LegionDaemonSessionPrefix) {
		return false
	}
	topicRole, ok := roleOfLaneTopic(item.Topic)
	if !ok || role != topicRole {
		return false
	}
	var kind, title, parent, issue string
	var fields uint8
	const (
		requestField = 1 << iota
		titleField
		parentField
		issueField
	)
	valid := true
	err := eachTopLevelField([]byte(item.Payload), func(key, value []byte) {
		var field uint8
		var into *string
		switch {
		case keyNames(key, "board_request"):
			field, into = requestField, &kind
		case keyNames(key, "title"):
			field, into = titleField, &title
		case keyNames(key, "parent"):
			field, into = parentField, &parent
		case keyNames(key, "issue"):
			field, into = issueField, &issue
		}
		if field == 0 || fields&field != 0 || json.Unmarshal(value, into) != nil {
			valid = false
		}
		fields |= field
	})
	if err != nil || !valid {
		return false
	}
	switch kind {
	case "file":
		return fields == requestField|titleField|parentField && strings.TrimSpace(title) != "" && text.IsIssueKey(parent)
	case "triage", "rank", "backlog":
		return fields == requestField|issueField && strings.HasPrefix(issue, project+"-") && text.IsIssueKey(issue)
	default:
		return false
	}
}

func controllerStoredCopyAllowed(project, role, session string, item contracts.Envelope, keep bus.Keep) bool {
	if controllerDispatchCopy(item, project, role, session) {
		return true
	}
	controllerRole := contracts.ControllerRoleToken(strings.ToLower(project))
	return role == controllerRole && (controllerQuietTree(project, role, item, keep.Receipts) ||
		controllerBoardRequest(project, role, item, strings.HasPrefix(item.SourceEventID, controllerBoardPublishPrefix)))
}

func controllerSessionFramePermission(ctx context.Context, registry *store.Registry, session string, msg bus.SessionMessage) error {
	if !controllerAgentSubject(session, msg.Subject) {
		return controllerFramePermission(ctx, registry, session, msg.Subject, controllerFrameIsHumanMention(msg))
	}
	project, err := controllerClaimProject(ctx, registry, session)
	if err != nil || project == "" {
		return err
	}
	frame, err := readRoleFrame(msg.Data)
	if err != nil || !controllerStoredCopyAllowed(project, frame.role, session, frame.envelope(), bus.KeepOf(msg.Header)) {
		return errControllerFrameRefused
	}
	return nil
}
