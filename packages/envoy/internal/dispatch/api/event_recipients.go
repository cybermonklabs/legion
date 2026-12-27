package api

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const messageAccepted = "message.accepted"

var sessionIDMember = []byte(`session_id"`)

// eventRecipients is what the payload of one event tells by id alone about the sessions that a post went to or
// that follow its owner. The identities of a post are those of the REST reads (hideDeliverySessions), so an event
// and a read of the post agree. omitted is the member that a hidden session leaves out instead of emptying.
type eventRecipients struct {
	identities []deliveryIdentity
	fields     map[string]any
	omitted    string
}

func eventRecipientsOf(kind string, payload json.RawMessage) (eventRecipients, error) {
	switch {
	case kind == "message.delivery":
		var receipt model.MessageDeliveryEventPayload
		if err := json.Unmarshal(payload, &receipt); err != nil {
			return eventRecipients{}, err
		}
		failure := &receipt.Error
		return eventRecipients{
			identities: []deliveryIdentity{{
				target: receipt.Target, session: receipt.SessionID, title: &receipt.Title, failures: []**string{&failure},
				clear: func() { receipt.SessionID = "" },
			}},
			fields: map[string]any{"session_id": &receipt.SessionID, "title": &receipt.Title, "error": &failure},
		}, nil
	case kind == "comment.delivery":
		var receipt model.CommentDeliveryEventPayload
		if err := json.Unmarshal(payload, &receipt); err != nil {
			return eventRecipients{}, err
		}
		failure := &receipt.Error
		return eventRecipients{
			identities: []deliveryIdentity{{
				target: receipt.Target, session: deref(receipt.SessionID), failures: []**string{&failure},
				clear: func() { receipt.SessionID = nil },
			}},
			fields: map[string]any{"session_id": &receipt.SessionID, "error": &failure},
		}, nil
	case kind == messageAccepted || kind == "message.withdrawn":
		var receipt struct {
			Target    string `json:"target"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(payload, &receipt); err != nil {
			return eventRecipients{}, err
		}
		return eventRecipients{
			identities: []deliveryIdentity{{
				target: receipt.Target, session: receipt.SessionID, clear: func() { receipt.SessionID = "" },
			}},
			fields: map[string]any{"session_id": &receipt.SessionID},
		}, nil
	case kind == "subscription.remove_requested" || kind == "subscription.removed":
		var removal struct {
			SessionID *string `json:"session_id"`
		}
		if err := json.Unmarshal(payload, &removal); err != nil {
			return eventRecipients{}, err
		}
		return eventRecipients{
			identities: []deliveryIdentity{{session: deref(removal.SessionID), clear: func() { removal.SessionID = nil }}},
			fields:     map[string]any{"session_id": &removal.SessionID},
			omitted:    "session_id",
		}, nil
	case !bytes.Contains(payload, sessionIDMember):
		return eventRecipients{}, nil
	case strings.HasPrefix(kind, "comment.") || strings.HasPrefix(kind, "suggestion."):
		return commentEventRecipients(payload)
	case strings.HasPrefix(kind, "message."):
		return messageEventRecipients(payload)
	}
	return eventRecipients{}, nil
}

func commentEventRecipients(payload json.RawMessage) (eventRecipients, error) {
	var post struct {
		Mentions                 []model.Mention         `json:"mentions"`
		Deliveries               []model.CommentDelivery `json:"deliveries"`
		SuppressedRouteSessionID *string                 `json:"suppressed_route_session_id"`
	}
	if err := json.Unmarshal(payload, &post); err != nil {
		return eventRecipients{}, err
	}
	recipients := eventRecipients{omitted: "suppressed_route_session_id", fields: map[string]any{
		"mentions": &post.Mentions, "deliveries": &post.Deliveries, "suppressed_route_session_id": &post.SuppressedRouteSessionID,
	}}
	for index := range post.Deliveries {
		recipients.identities = append(recipients.identities, commentDeliveryIdentity(&post.Deliveries[index]))
	}
	for index := range post.Mentions {
		mention := &post.Mentions[index]
		if strings.HasPrefix(mention.Target, "role:") {
			recipients.identities = append(recipients.identities, deliveryIdentity{
				target: mention.Target, session: deref(mention.SessionID), clear: func() { mention.SessionID = nil },
			})
		}
	}
	recipients.identities = append(recipients.identities, deliveryIdentity{
		session: deref(post.SuppressedRouteSessionID), clear: func() { post.SuppressedRouteSessionID = nil },
	})
	return recipients, nil
}

func messageEventRecipients(payload json.RawMessage) (eventRecipients, error) {
	var post struct {
		Target     *string                 `json:"target"`
		Deliveries []model.MessageDelivery `json:"deliveries"`
	}
	if err := json.Unmarshal(payload, &post); err != nil {
		return eventRecipients{}, err
	}
	recipients := eventRecipients{fields: map[string]any{"deliveries": &post.Deliveries}}
	for index := range post.Deliveries {
		recipients.identities = append(recipients.identities, messageDeliveryIdentity(messageTarget(post.Target), &post.Deliveries[index]))
	}
	return recipients, nil
}

func (recipients eventRecipients) sessions() []string {
	var named []string
	for _, identity := range recipients.identities {
		named = append(named, identity.sessions()...)
	}
	return named
}

// titled are the sessions whose title the payload tells.
func (recipients eventRecipients) titled() []string {
	var named []string
	for _, identity := range recipients.identities {
		named = append(named, identity.titled()...)
	}
	return named
}

// hideIn takes from fields what the reader may not see of the sessions that they name, and reports whether it took any.
// Where it took nothing the payload must go out as it is stored: writing it again puts its members in another order,
// and that order alone would tell the reader that the session is hidden and not missing.
func (recipients eventRecipients) hideIn(fields map[string]json.RawMessage, reader eventReader) (bool, error) {
	hides := false
	for _, identity := range recipients.identities {
		hides = identity.hide(func(session string) bool { return !reader.sessions[session] }) || hides
		hides = identity.retitle(reader.titleOf) || hides
	}
	if !hides {
		return false, nil
	}
	for name, value := range recipients.fields {
		if _, held := fields[name]; !held {
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return false, err
		}
		if name == recipients.omitted && string(encoded) == "null" {
			delete(fields, name)
			continue
		}
		fields[name] = encoded
	}
	return true, nil
}
