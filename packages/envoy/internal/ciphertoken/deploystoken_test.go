// deploystoken_test.go drives the verifier with the token a deploy entry of the broker mints (a
// deploys token): which verifier serves one, the caller it answers, and each other shape of the
// token it refuses. The signer and the rig are brokertoken_test.go's.
package ciphertoken_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// deploysSession and deploysService are the session a deploy entry fixes and the workflow it
// lists, as its token names them.
const (
	deploysSession = "example-deploys"
	deploysService = "example-org/example-repo/.github/workflows/deploy.yaml@refs/heads/main"
)

// deploysToken is the answer a token the broker minted for a deploy entry's run gets
// (BROKER_EXCHANGE_DEPLOY_WORKFLOWS): the one scope deploys, the project scope deploys, the
// entry's workflow as its service, its session, and no person, project, cut or run.
func deploysToken(jkt string, life time.Duration) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      deploysSession,
		Service:      deploysService,
		ProjectScope: ciphertoken.ProjectScopeDeploys,
		Scope:        ciphertoken.ScopeDeploys,
		ExpiresAt:    time.Now().Add(life).Unix(),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

// A verifier without the deploy opt-in refuses the token even when it accepts other limited tokens.
func TestADeploysTokenIsRefusedWhereNotServed(t *testing.T) {
	caller := newSigner(t)
	if decided, err := ciphertoken.SessionCaller(deploysToken(caller.jkt, time.Hour)); !errors.Is(err, ciphertoken.ErrNotASession) || !reflect.DeepEqual(decided, ciphertoken.Caller{}) {
		t.Fatalf("SessionCaller admitted a deploys token: %+v, %v", decided, err)
	}
	rig := newRig(t, func(options *ciphertoken.Options) {
		options.ServesReadOnly, options.ServesResults, options.ServesApproveOnly = true, true, true
		options.ServesDelegation = true
	})
	const token = "a-deploys-token-where-none-is-served"
	rig.broker.Says(token, deploysToken(caller.jkt, time.Hour))
	if decided, err := decides(t, rig, caller, token); !errors.Is(err, ciphertoken.ErrNotASession) || !reflect.DeepEqual(decided, ciphertoken.Caller{}) {
		t.Errorf("a verifier serving every other limited token and no deploys token decided %+v, %v; want ErrNotASession and no caller", decided, err)
	}
}

// TestADeploysTokenIsServedAsDeploysOnly: a verifier whose service asked for deploys tokens
// (Options.ServesDeploys) answers one as a Caller marked deploys-only, naming the session, the
// workflow as its service, the project scope deploys, and no person and no project.
func TestADeploysTokenIsServedAsDeploysOnly(t *testing.T) {
	rig := newRig(t, func(options *ciphertoken.Options) { options.ServesDeploys = true })
	caller := newSigner(t)
	const token = "a-deploys-token-where-one-is-served"
	rig.broker.Says(token, deploysToken(caller.jkt, time.Hour))
	decided, err := decides(t, rig, caller, token)
	want := ciphertoken.Caller{Session: deploysSession, Service: deploysService, ProjectScope: ciphertoken.ProjectScopeDeploys, DeploysOnly: true}
	if err != nil || !sameCaller(decided, want) {
		t.Fatalf("Verify = %+v, %v; want %+v", decided, err, want)
	}
}

// TestEveryOtherShapeOfTheDeploysScopeIsRefused: the scope deploys goes beside the project scope
// deploys alone, and the project scope deploys beside the scope deploys alone, a service and no
// person, project, cut or run, so every other mix is no session's credential to every verifier,
// the switch or not: deploys beside named, person, public or none, and the project scope deploys
// with no scope, with read, with a second word, with a person, with no service, with a project,
// with a cut or with a run. A token meant to record deploys would otherwise write wherever its
// other scope lets it. The negative control is the whole deploys token, which the deploys switch
// accepts.
func TestEveryOtherShapeOfTheDeploysScopeIsRefused(t *testing.T) {
	caller := newSigner(t)
	spoiled := func(change func(*ciphertoken.Introspection)) ciphertoken.Introspection {
		answer := deploysToken(caller.jkt, time.Hour)
		change(&answer)
		return answer
	}
	namedDeploys := liveToken(caller.jkt, time.Hour)
	namedDeploys.Person, namedDeploys.Scope = "ada@example.com", ciphertoken.ScopeDeploys
	personDeploys := liveToken(caller.jkt, time.Hour)
	personDeploys.Person, personDeploys.ProjectScope, personDeploys.Projects, personDeploys.Scope = "ada@example.com", ciphertoken.ProjectScopePerson, nil, "person deploys"
	publicDeploys := jobToken(caller.jkt, time.Hour, ciphertoken.ProjectScopePublic)
	publicDeploys.Scope = ciphertoken.ScopeDeploys
	noneDeploys := readOnlyToken(caller.jkt, time.Hour)
	noneDeploys.Scope = "read deploys"
	resultsDeploys := resultsToken(caller.jkt, time.Hour)
	resultsDeploys.Scope = "results deploys"
	readNamedDeploys := liveToken(caller.jkt, time.Hour)
	readNamedDeploys.Person, readNamedDeploys.ProjectScope, readNamedDeploys.Scope = "ada@example.com", "read-named", "read deploys"
	readPersonDeploys := liveToken(caller.jkt, time.Hour)
	readPersonDeploys.Person, readPersonDeploys.ProjectScope, readPersonDeploys.Projects, readPersonDeploys.Scope = "ada@example.com", "read-person", nil, "read person deploys"
	consentedDeploys := liveToken(caller.jkt, time.Hour)
	consentedDeploys.Person, consentedDeploys.ProjectScope, consentedDeploys.Projects, consentedDeploys.SignIn, consentedDeploys.Scope = "ada@example.com", "consented", nil, "sign-in-1", ciphertoken.ScopeDeploys
	rows := []struct {
		name   string
		answer ciphertoken.Introspection
		want   ciphertoken.Caller
	}{
		{name: "deploys beside the named scope", answer: namedDeploys},
		{name: "deploys beside the person scope", answer: personDeploys},
		{name: "deploys beside the public scope", answer: publicDeploys},
		{name: "deploys beside the project scope none", answer: noneDeploys},
		{name: "deploys beside a results token's scope", answer: resultsDeploys},
		{name: "deploys beside a read-named token's scope", answer: readNamedDeploys},
		{name: "deploys beside a read-person token's scope", answer: readPersonDeploys},
		{name: "deploys as a Dispatch sign-in's scope", answer: consentedDeploys},
		{name: "the deploys project scope naming no service", answer: spoiled(func(a *ciphertoken.Introspection) { a.Service = "" })},
		{name: "the deploys project scope with no scope", answer: spoiled(func(a *ciphertoken.Introspection) { a.Scope = "" })},
		{name: "the deploys project scope with the scope read", answer: spoiled(func(a *ciphertoken.Introspection) { a.Scope = ciphertoken.ScopeRead })},
		{name: "the deploys project scope with a second scope", answer: spoiled(func(a *ciphertoken.Introspection) { a.Scope = "deploys results" })},
		{name: "the deploys scope named twice", answer: spoiled(func(a *ciphertoken.Introspection) { a.Scope = "deploys deploys" })},
		{name: "the deploys project scope naming a person", answer: spoiled(func(a *ciphertoken.Introspection) { a.Person = "ada@example.com" })},
		{name: "the deploys project scope naming a person and no service", answer: spoiled(func(a *ciphertoken.Introspection) { a.Person, a.Service = "ada@example.com", "" })},
		{name: "the deploys project scope naming a project", answer: spoiled(func(a *ciphertoken.Introspection) { a.Projects = []string{"ACME"} })},
		{name: "the deploys project scope with a cut", answer: spoiled(func(a *ciphertoken.Introspection) { a.AsOf = "2026-12-01T00:00:00Z" })},
		{name: "the deploys project scope with a run", answer: spoiled(func(a *ciphertoken.Introspection) { a.CI = resultsRun() })},
		{name: "the deploys project scope naming a delegated subject", answer: spoiled(func(a *ciphertoken.Introspection) { a.Subject = deploysSession })},
		{name: "the deploys project scope with a delegated actor", answer: spoiled(func(a *ciphertoken.Introspection) { a.Act = &oauthwire.Actor{} })},
		{name: "the whole deploys token", answer: deploysToken(caller.jkt, time.Hour),
			want: ciphertoken.Caller{Session: deploysSession, Service: deploysService, ProjectScope: ciphertoken.ProjectScopeDeploys, DeploysOnly: true}},
	}
	for _, switches := range []struct {
		name          string
		servesDeploys bool
		others        bool
	}{{"no switch", false, false}, {"every other switch", false, true}, {"the deploys switch", true, false}, {"every switch", true, true}} {
		rig := newRig(t, func(options *ciphertoken.Options) {
			options.ServesDeploys = switches.servesDeploys
			options.ServesReadOnly, options.ServesResults, options.ServesApproveOnly = switches.others, switches.others, switches.others
			options.ServesDelegation = switches.others
		})
		for _, row := range rows {
			t.Run(switches.name+"/"+row.name, func(t *testing.T) {
				token := "a-token-of-" + strings.ReplaceAll(switches.name+"-"+row.name, " ", "-")
				rig.broker.Says(token, row.answer)
				want := row.want
				if !switches.servesDeploys {
					want = ciphertoken.Caller{}
				}
				var wantErr error
				if reflect.DeepEqual(want, ciphertoken.Caller{}) {
					wantErr = ciphertoken.ErrNotASession
				}
				if decided, err := decides(t, rig, caller, token); !errors.Is(err, wantErr) || !sameCaller(decided, want) {
					t.Fatalf("Verify = %+v, %v; want %+v, %v", decided, err, want, wantErr)
				}
			})
		}
	}
}
