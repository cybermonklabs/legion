package access

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func commandBarRun(change func(*model.Actor)) model.Actor {
	run := cookie(alice)
	run.Act = &model.ActorAct{Agent: model.ActAgentCommandBar, Run: "a-run"}
	change(&run)
	return run
}

func TestOnlyARunAtItsPersonsOwnSignInReadsAsThatPerson(t *testing.T) {
	t.Parallel()
	for _, of := range []struct {
		name   string
		change func(*model.Actor)
		agent  bool
	}{
		{"a run at its person's own sign-in", func(*model.Actor) {}, false},
		{"a run whose act names a token", func(a *model.Actor) { a.Act.TokenID = "a-token" }, true},
		{"a run whose act names a session", func(a *model.Actor) { a.Act.Session = "ses_1" }, true},
		{"a run whose credential is a token", func(a *model.Actor) { a.Credential.TokenID = "a-token" }, true},
		{"a run whose credential is a broker's session", func(a *model.Actor) { a.Credential.Session = "ses_1" }, true},
		{"a run whose credential lists a project", func(a *model.Actor) { a.Credential.Projects = []string{"PRIV"} }, true},
		{"an act of another agent", func(a *model.Actor) { a.Act.Agent = "" }, true},
		{"a session with the command bar's act", func(a *model.Actor) { a.Kind = "session" }, true},
	} {
		credential, err := visibilityCredentialOf(commandBarRun(of.change))
		if err != nil {
			t.Fatalf("%s: %v", of.name, err)
		}
		if credential.Agent != of.agent {
			t.Errorf("%s reads as an agent: %t, want %t", of.name, credential.Agent, of.agent)
		}
	}
}

func TestARunResolvesAlikeWithWhatItReadsAs(t *testing.T) {
	t.Parallel()
	run := commandBarRun(func(*model.Actor) {})
	onToken := commandBarRun(func(a *model.Actor) { a.Act.TokenID, a.Credential.TokenID = "a-token", "a-token" })
	token := commandBarRun(func(a *model.Actor) {
		a.Act, a.Credential.TokenID = &model.ActorAct{TokenID: "a-token", Scopes: model.Scopes}, "a-token"
	})
	lost := commandBarRun(func(a *model.Actor) {
		a.Act, a.Credential.TokenID = &model.ActorAct{TokenID: "a-token", Scopes: model.Scopes}, "a-token"
		a.Credential.LostProjects = []string{"PRIV"}
	})
	daemon, unscoped := daemonToken("legion-daemon:PRIV", alice, "PRIV"), daemonToken("legion-daemon:PRIV", alice, "PRIV")
	unscoped.Credential.Scopes = nil
	for _, pair := range []struct {
		name  string
		a, b  model.Actor
		alike bool
	}{
		{"a run and its person", run, cookie(alice), true},
		{"a run and a personal token without a list", run, token, false},
		{"a run on a personal token and that token", onToken, token, true},
		{"a token that lost its list and one that never had any", lost, token, false},
		{"a daemon's token and the same token without the daemon's scope", daemon, unscoped, false},
		{"a daemon's token and itself", daemon, daemonToken("legion-daemon:PRIV", alice, "PRIV"), true},
		{"a run and the run with no credential", run, commandBarRun(func(a *model.Actor) { a.Credential = nil }), false},
	} {
		if got := ResolvesAlike(pair.a, pair.b); got != pair.alike {
			t.Errorf("%s resolve alike: %t, want %t", pair.name, got, pair.alike)
		}
	}
}
