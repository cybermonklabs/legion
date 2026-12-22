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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
)

func controllerProject(role string) (string, bool) {
	lane, ok := bus.ControllerNoticeLane(role)
	if !ok {
		return "", false
	}
	token := strings.TrimSuffix(strings.TrimPrefix(lane, contracts.LegionNoticeTopicPrefix), contracts.ControllerNoticeSuffix)
	project := contracts.RoleProject(role)
	return project, project != contracts.NoProject && strings.ToLower(project) == token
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
