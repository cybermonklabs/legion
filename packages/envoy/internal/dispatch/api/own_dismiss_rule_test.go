package api

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestDirectPersonLoginAcceptsOnlyUsersActingForThemselves(t *testing.T) {
	t.Parallel()
	person := model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "Alice"}}
	for _, row := range []struct {
		name  string
		actor model.Actor
		want  string
	}{
		{"person", person, "alice"},
		{"session", model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "session", ID: "s1"}}, ""},
		{"system", model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "system", ID: "dispatch"}}, ""},
		{"agent acting for a person", model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: person.ID, Act: &dispatchwire.ActorAct{}}}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := directPersonLogin(row.actor); got != row.want {
				t.Errorf("directPersonLogin = %q, want %q", got, row.want)
			}
		})
	}
}
