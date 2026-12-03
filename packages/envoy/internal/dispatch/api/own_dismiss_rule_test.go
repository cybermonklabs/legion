package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnOwnAnswerOrReplyDismissesOnlyWhereAllFourConditionsHold(t *testing.T) {
	person := model.Actor{Kind: "user", ID: "Alice"}
	onBehalf := model.Actor{Kind: "user", ID: person.ID, Act: &model.ActorAct{}}
	session := model.Actor{Kind: "session", ID: "s1"}
	for _, row := range []struct {
		name          string
		actor         model.Actor
		own           bool
		answerOrReply bool
		want          string
	}{
		{"a person's own reply", person, true, true, "alice"},
		{"a person's own answer", person, true, true, "alice"},
		{"a reply the handler did not mark as the writer's own", person, false, true, ""},
		{"a carried answer is not the person's own", person, false, true, ""},
		{"a session's reply", session, true, true, ""},
		{"a system reply", model.Actor{Kind: "system", ID: "dispatch"}, true, true, ""},
		{"an agent replies for a person", onBehalf, true, true, ""},
		{"an agent answers for a person", onBehalf, true, true, ""},
		{"a comment that starts a thread", person, true, false, ""},
		{"a direct message that starts a thread", person, true, false, ""},
		{"a decline is not an answer", person, true, false, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := ownAnswerOrReplyLogin(row.actor, row.own, row.answerOrReply); got != row.want {
				t.Errorf("ownAnswerOrReplyLogin = %q, want %q", got, row.want)
			}
		})
	}
}
