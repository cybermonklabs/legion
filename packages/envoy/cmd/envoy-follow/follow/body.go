package follow

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/nativeclient"
)

type messageBody struct {
	Kind string `json:"kind"`
	listenerwire.Envelope
	Payload string `json:"payload"`
}

type gapBody struct {
	Kind    string `json:"kind"`
	EventID string `json:"event_id"`
	Since   uint64 `json:"since,omitempty"`
}

func bodyOf(i *nativeclient.SessionItem) (topic, eventID string, body []byte) {
	var content any
	switch {
	case i.Message != nil && i.Message.CIEvent != nil:
		topic, eventID = i.Message.Mail.OriginSubject, i.Message.Envelope.EventID
		content = gapBody{"gap", eventID, i.Message.Mail.FirstAt}
	case i.Message != nil:
		envelope := i.Message.Envelope
		topic, eventID = envelope.Topic, envelope.EventID
		content = messageBody{Kind: "message", Envelope: envelope, Payload: envelope.Payload}
	case i.Unreadable != nil:
		topic, eventID = i.Unreadable.Mail.OriginSubject, i.Unreadable.MessageID
		content = gapBody{"gap", eventID, i.Unreadable.Mail.FirstAt}
	default:
		eventID = i.Gap.Gap.GapID
		gap := gapBody{"gap", eventID, i.Gap.Gap.Since}
		if i.Gap.Gap.OpenStart {
			gap.Since = 0
		}
		content = gap
	}
	body, err := json.Marshal(content)
	if err != nil {
		panic(fmt.Sprintf("a body of texts and numbers cannot be written: %v", err))
	}
	return topic, eventID, body
}

func gapLine(i *nativeclient.SessionItem) string {
	what := "earlier messages may be missing"
	if m := i.Message; m != nil {
		if m.CIEvent == nil {
			return ""
		}
		what = "the text of a message of " + m.Mail.OriginSubject + " cannot be had"
	} else if u := i.Unreadable; u != nil {
		what = "a message"
		if topic := u.Mail.OriginSubject; topic != "" {
			what += " of " + topic
		}
		what += " cannot be read"
		if u.NewerFormat {
			what += ", since a newer Envoy wrote it"
		}
	} else if gap := i.Gap.Gap; !gap.OpenStart && gap.Since != 0 {
		what = "messages may be missing since " + time.UnixMilli(int64(gap.Since)).UTC().Format(time.RFC3339)
	}
	_, eventID, _ := bodyOf(i)
	return what + ": the program gets the gap " + eventID
}
