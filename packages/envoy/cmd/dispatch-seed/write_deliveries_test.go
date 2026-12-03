package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestDeliveryEventPayloadJSON compares each delivery's JSON with the model value it used to marshal directly.
func TestDeliveryEventPayloadJSON(t *testing.T) {
	t.Parallel()
	comment := model.CommentEventPayload{Comment: model.Comment{ID: "comment-1", Body: "<comment>"}}
	message := model.MessageEventPayload{Message: model.Message{ID: "message-1", Body: "<message>"}}
	answered := model.AskAnsweredEventPayload{AskEventPayload: model.AskEventPayload{
		Ask: model.Ask{ID: "ask-1", State: "answered", Answer: &model.AskAnswer{Selected: []string{"yes"}}},
	}}
	declined := model.AskEventPayload{Ask: model.Ask{ID: "ask-2", State: "resolved", Resolution: &model.AskResolution{
		Kind: model.AskResolutionDeclined, Reason: "<declined>",
	}}}
	for _, test := range []struct {
		kind    string
		payload deliveryEventPayload
		model   any
	}{
		{"comment.created", deliveryEventPayload{comment: &comment}, comment},
		{"message.created", deliveryEventPayload{message: &message}, message},
		{"ask.answered", deliveryEventPayload{ask: &askTransitionPayload{answered: &answered}}, answered},
		{"ask.resolved", deliveryEventPayload{ask: &askTransitionPayload{declined: &declined}}, declined},
	} {
		t.Run(test.kind, func(t *testing.T) {
			t.Parallel()
			want, err := json.Marshal(test.model)
			if err != nil {
				t.Fatal(err)
			}
			got, err := test.payload.MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("delivery payload JSON = %s, want %s", got, want)
			}
		})
	}
}
