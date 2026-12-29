package access

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestOnlyARunStartedAtAPersonsSignInReadsAsThatPerson(t *testing.T) {
	t.Parallel()
	signIn := func() *model.Credential { return &model.Credential{Scopes: model.Scopes} }
	run := func(change func(*model.Actor)) model.Actor {
		actor := model.Actor{Kind: "user", ID: "alice", Proven: true, Credential: signIn(),
			Act: &model.ActorAct{Agent: model.ActAgentCommandBar, Run: "a-run"}}
		if change != nil {
			change(&actor)
		}
		return actor
	}
	person := model.Actor{Kind: "user", ID: "alice", Proven: true, Credential: signIn()}
	token := run(func(a *model.Actor) { a.Credential.TokenID, a.Act.TokenID = "a-token", "a-token" })
	for _, of := range []struct {
		name  string
		actor model.Actor
		agent bool
	}{
		{"the person at a browser", person, false},
		{"their run from the command bar", run(nil), false},
		{"a run on a personal token", token, true},
		{"a run whose act alone names a token", run(func(a *model.Actor) { a.Act.TokenID = "a-token" }), true},
		{"a run whose credential alone names a token", run(func(a *model.Actor) { a.Credential.TokenID = "a-token" }), true},
		{"a run on a broker's session", run(func(a *model.Actor) { a.Credential.Session = "ses_1" }), true},
		{"a run whose act names a session", run(func(a *model.Actor) { a.Act.Session = "ses_1" }), true},
		{"a run whose credential lists a project", run(func(a *model.Actor) { a.Credential.Projects = []string{"PRIV"} }), true},
		{"a run with no credential", run(func(a *model.Actor) { a.Credential = nil }), true},
		{"another agent on the person's sign-in", run(func(a *model.Actor) { a.Act.Agent = "" }), true},
		{"a session", model.Actor{Kind: "session", ID: "ses_1", Credential: signIn()}, true},
		{"a session with the command bar's act", run(func(a *model.Actor) { a.Kind = "session" }), true},
	} {
		if got := readsAsAgent(of.actor); got != of.agent {
			t.Errorf("%s reads as an agent: %t, want %t", of.name, got, of.agent)
		}
	}
	personal := model.Actor{Kind: "user", ID: "alice", Proven: true, Credential: signIn(), Act: &model.ActorAct{Scopes: model.Scopes}}
	for _, pair := range []struct {
		name  string
		a, b  model.Actor
		alike bool
	}{
		{"the person and their run", person, run(nil), true},
		{"the run and an agent that acts for the person with no list", run(nil), personal, false},
		{"the person and that agent", person, personal, false},
		{"two such agents", personal, personal, true},
	} {
		if got := ResolvesAlike(pair.a, pair.b); got != pair.alike {
			t.Errorf("%s resolve alike: %t, want %t", pair.name, got, pair.alike)
		}
	}
}
