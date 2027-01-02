package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const unsubscribeAllOffline = "Envoy does not answer, and only Envoy knows every topic of the session: name the topics, and the change is saved"

// Follow stores named topics before sending the changed registration to the listener.
func (r *Registrar) Follow(ctx context.Context, topics []string) (abi.FollowAnswer, error) {
	if err := r.lock(ctx); err != nil {
		return abi.FollowAnswer{}, err
	}
	defer r.unlock()
	if !r.active() {
		return abi.FollowAnswer{}, noSession()
	}
	if len(topics) == 0 {
		return abi.FollowAnswer{}, invalid("name at least one topic")
	}
	named, err := topicNames(topics)
	if err != nil {
		return abi.FollowAnswer{}, err
	}
	for _, topic := range named {
		if strings.HasPrefix(topic, contracts.RoleTopicPrefix) {
			return abi.FollowAnswer{}, invalid(topic + " is a role's topic: its mail goes to who has the role, so take the role")
		}
		if strings.HasPrefix(topic, contracts.AgentTopicPrefix) && native.FollowRefusal(r.registration.SessionID, topic).Kind != native.Direct {
			return abi.FollowAnswer{}, invalid(topic + " is another agent's inbox: its mail goes to that agent only")
		}
	}
	answer := abi.FollowAnswer{Added: []string{}, Already: []string{}, Refused: []abi.TopicRefusal{}, Warnings: []string{}}
	if err := r.changeAsked(func(next *asked) {
		for _, topic := range named {
			if slices.Contains(next.Topics, topic) || slices.Contains(r.last.Topics, topic) {
				answer.Already = append(answer.Already, topic)
			} else {
				answer.Added = append(answer.Added, topic)
			}
			if !slices.Contains(next.Topics, topic) {
				next.Topics = append(next.Topics, topic)
			}
		}
		next.Leaving = without(next.Leaving, named)
		next.Refused = clearRefusals(next.Refused, named)
	}); err != nil {
		return abi.FollowAnswer{}, err
	}
	registered, err := r.register(ctx, false)
	if err != nil {
		answer.RegistrationError = err.Error()
	}
	answer.Warnings = append(answer.Warnings, registered.Warnings...)
	for _, topic := range r.asked.Refused {
		if slices.Contains(named, topic.Topic) {
			answer.Refused = append(answer.Refused, topic)
			answer.Added = without(answer.Added, []string{topic.Topic})
			answer.Already = without(answer.Already, []string{topic.Topic})
		}
	}
	return answer, nil
}

// Unfollow saves named removals while offline. Removing all needs the live registry list.
func (r *Registrar) Unfollow(ctx context.Context, topics []string) (abi.FollowAnswer, error) {
	if err := r.lock(ctx); err != nil {
		return abi.FollowAnswer{}, err
	}
	defer r.unlock()
	if !r.active() {
		return abi.FollowAnswer{}, noSession()
	}
	named, err := topicNames(topics)
	if err != nil {
		return abi.FollowAnswer{}, err
	}
	connected := r.config.Inbound.Connected()
	listed := r.last.Topics
	if len(named) == 0 {
		if !connected {
			return abi.FollowAnswer{}, unavailable(unsubscribeAllOffline)
		}
		result, err := r.config.Caller.Interest(ctx, r.registration.SessionID)
		if err != nil {
			return abi.FollowAnswer{}, unavailable(unsubscribeAllOffline)
		}
		listed = result.Value.Topics
		named = unique(slices.Concat(r.asked.Topics, listed))
		for _, refusal := range r.asked.Refused {
			named = append(named, refusal.Topic)
		}
	}
	known := slices.Concat(r.asked.Topics, listed)
	answer := abi.FollowAnswer{Removed: []string{}, Kept: []string{}}
	var leaving []string
	for _, topic := range unique(named) {
		if strings.HasPrefix(topic, contracts.AgentTopicPrefix) || strings.HasPrefix(topic, contracts.RoleTopicPrefix) {
			answer.Kept = append(answer.Kept, topic)
			continue
		}
		leaving = append(leaving, topic)
		if !connected || listedAs(topic, known) {
			answer.Removed = append(answer.Removed, topic)
		}
	}
	if err := r.changeAsked(func(next *asked) {
		removed := slices.DeleteFunc(slices.Clone(next.Topics), func(topic string) bool { return listedAs(topic, leaving) })
		next.Leaving = unique(slices.Concat(next.Leaving, leaving, without(next.Topics, removed)))
		next.Topics = removed
		next.Refused = clearRefusals(next.Refused, leaving)
	}); err != nil {
		return abi.FollowAnswer{}, err
	}
	if _, err := r.register(ctx, false); err != nil {
		answer.RegistrationError = err.Error()
	}
	return answer, nil
}

func (r *Registrar) leaveTopics(ctx context.Context) error {
	if len(r.asked.Leaving) == 0 {
		return nil
	}
	ending := without(topicForms(r.asked.Leaving), topicForms(r.asked.Topics))
	if len(ending) != 0 {
		if _, err := r.config.Caller.Unsubscribe(ctx, listenerwire.UnsubscribeRequest{SessionID: r.registration.SessionID,
			Topics: ending, ClientInstanceID: r.registration.ClientInstanceID}); err != nil {
			return err
		}
		r.last.Topics = without(r.last.Topics, ending)
	}
	return r.changeAsked(func(next *asked) { next.Leaving = nil })
}

func (r *Registrar) recordRefused(err error) (bool, error) {
	var refused *listenerclient.Refusal
	var edge listenerwire.EdgeRefusal
	if !errors.As(err, &refused) || refused.Status != http.StatusForbidden || json.Unmarshal(refused.Body, &edge) != nil {
		return false, nil
	}
	var denied []abi.TopicRefusal
	for _, topic := range r.asked.Topics {
		if listedAs(topic, edge.Refused) {
			reason := edge.Reason
			if reason == "" {
				reason = edge.Error
			}
			denied = append(denied, abi.TopicRefusal{Topic: topic, Reason: reason})
		}
	}
	if len(denied) == 0 {
		return false, nil
	}
	return true, r.recordTopicRefusals(denied, false)
}

func (r *Registrar) recordMissing(answer listenerwire.SubscribeResponse) error {
	var denied []abi.TopicRefusal
	for _, topic := range r.asked.Topics {
		if slices.Contains(answer.Topics, topic) {
			continue
		}
		canonical, _ := contracts.CanonicalTopic(topic)
		if slices.Contains(answer.Topics, canonical) {
			continue
		}
		reason := "not registered"
		for _, warning := range answer.Warnings {
			if detail, ok := strings.CutPrefix(warning, topic+" was "); ok {
				reason = detail
				break
			}
		}
		denied = append(denied, abi.TopicRefusal{Topic: topic, Reason: reason})
	}
	if len(denied) == 0 {
		return nil
	}
	return r.recordTopicRefusals(denied, true)
}

func (r *Registrar) recordTopicRefusals(refused []abi.TopicRefusal, removePartial bool) error {
	return r.changeAsked(func(next *asked) {
		for _, item := range refused {
			next.Topics = without(next.Topics, []string{item.Topic})
			next.Refused = append(clearRefusals(next.Refused, []string{item.Topic}), item)
			if removePartial && listedAs(item.Topic, r.last.Topics) {
				next.Leaving = append(next.Leaving, item.Topic)
			}
		}
	})
}

func clearRefusals(refused []abi.TopicRefusal, topics []string) []abi.TopicRefusal {
	return slices.DeleteFunc(refused, func(item abi.TopicRefusal) bool { return listedAs(item.Topic, topics) })
}

func topicNames(topics []string) ([]string, error) {
	named := make([]string, 0, len(topics))
	for _, topic := range topics {
		if first, _, _ := strings.Cut(topic, "."); slices.Contains(contracts.ShortTopicNamespaces, first) {
			topic = "notifications." + topic
		}
		if !native.ValidFollowedSubject(topic) {
			return nil, invalid(fmt.Sprintf("%q is not a topic name", topic))
		}
		named = append(named, topic)
	}
	return unique(named), nil
}

func topicForms(topics []string) []string {
	forms := []string{}
	for _, topic := range topics {
		if base, tail := strings.CutSuffix(topic, ".>"); tail && !strings.ContainsAny(base, "*>") {
			forms = append(forms, base)
		}
		forms = append(forms, topic)
	}
	return unique(forms)
}

func listedAs(topic string, listed []string) bool {
	return slices.ContainsFunc(topicForms([]string{topic}), func(form string) bool { return slices.Contains(listed, form) })
}

func without(from, drop []string) []string {
	return slices.DeleteFunc(slices.Clone(from), func(each string) bool { return slices.Contains(drop, each) })
}

func unique(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if !seen[item] {
			out = append(out, item)
			seen[item] = true
		}
	}
	return out
}

func invalid(detail string) error { return &agentsocket.Error{Code: "invalid", Detail: detail} }

func unavailable(detail string) error {
	return &agentsocket.Error{Code: "not_connected", Detail: detail}
}
