package oauth_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// The deploy entry the deploy tests list (BROKER_EXCHANGE_DEPLOY_WORKFLOWS): the workflow
// deployRecordsWorkflow of repository on ref, whose jobs in the GitHub environment
// deployRecordsEnvironment record deploys under deployRecordsSession.
const (
	deployRecordsWorkflow    = ".github/workflows/deploy-records.yaml"
	deployRecordsSession     = "example-deploy-records"
	deployRecordsEnvironment = "production"
)

// newDeployEntryFixture is an exchange fixture that lists the deploy entry beside the fixture's
// own entries.
func newDeployEntryFixture(t *testing.T) *exchangeFixture {
	t.Helper()
	return newExchangeFixture(t, func(*oauth.Config) {}, func(id *identities) {
		id.deploys = []github.DeployEntry{{
			Repository: repository, Workflow: deployRecordsWorkflow, Ref: ref,
			Environments: []string{deployRecordsEnvironment}, Session: deployRecordsSession,
		}}
	})
}

// deployRun is the trade of a job of the deploy entry's workflow on ref, run, in the GitHub
// environment environment; an empty one is a job that names none, whose token carries no
// environment claim.
func (f *exchangeFixture) deployRun(t *testing.T, run, environment string) url.Values {
	t.Helper()
	token := f.workflowToken(t, run, func(claims map[string]any) {
		actionsRun(deployRecordsWorkflow)(claims)
		claims["jti"] = "run-" + run
		if environment != "" {
			claims["environment"] = environment
		}
	})
	return exchangeForm(token, oauthwire.SubjectTokenTypeGitHub, "")
}

// TestADeployEntryMintsATokenThatRecordsDeploysAlone: a job of the deploy entry's workflow in the
// entry's environment is answered a token that introspects as the entry's session, the workflow
// as its service, no person and no project, the project scope deploys and the scope deploys and
// nothing else.
func TestADeployEntryMintsATokenThatRecordsDeploysAlone(t *testing.T) {
	t.Parallel()
	f := newDeployEntryFixture(t)
	key := newKey(t)
	answer := f.introspected(t, f.exchanged(t, f.deployRun(t, "31", deployRecordsEnvironment), key))
	want := oauthwire.Introspection{
		Active: true, Session: deployRecordsSession, Service: repository + "/" + deployRecordsWorkflow + "@" + ref,
		ProjectScope: oauthwire.ProjectScopeDeploys, Scope: oauthwire.ScopeDeploys,
		ClientID: oauthwire.ExchangeClientID, Thumbprint: thumbprint(t, key), ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor,
	}
	if answer.Active != want.Active || answer.Session != want.Session || answer.Service != want.Service || answer.Person != "" ||
		answer.ProjectScope != want.ProjectScope || answer.Scope != want.Scope || len(answer.Projects) != 0 ||
		answer.ClientID != want.ClientID || answer.Thumbprint != want.Thumbprint {
		t.Fatalf("Introspect = %+v, want %+v: a deploy entry's token names its workflow, no person and no project, and holds the scope deploys alone", answer, want)
	}
}

// TestADeployEntryRefusesEveryOtherTrade: a job of the entry's workflow in another environment, or
// in none, is refused at the exchange, and so is the entry's job asking for the scope read, since
// no deploy token is narrowed, and any trade naming the scope deploys, which the entry grants and
// no request may ask for. No token is minted for any of them. Control: the same job in the
// entry's environment is answered its token, so each refusal was its trade's own.
func TestADeployEntryRefusesEveryOtherTrade(t *testing.T) {
	t.Parallel()
	f := newDeployEntryFixture(t)
	key := newKey(t)
	asking := func(form url.Values, scope string) url.Values {
		form.Set("scope", scope)
		return form
	}
	for _, c := range []struct {
		name, code, says string
		form             url.Values
	}{
		{name: "a job in another environment", form: f.deployRun(t, "32", "unlisted-environment"), code: "invalid_request",
			says: "a job of " + repository + "/" + deployRecordsWorkflow + "@" + ref + " in the GitHub environment unlisted-environment is none of its deploy entry's"},
		{name: "a job in no environment", form: f.deployRun(t, "33", ""), code: "invalid_request", says: "names no GitHub environment"},
		{name: "the entry's job asking for read", form: asking(f.deployRun(t, "34", deployRecordsEnvironment), oauthwire.ScopeRead), code: "invalid_scope",
			says: "may not ask for the scope " + oauthwire.ScopeRead},
		{name: "the entry's job naming the scope deploys", form: asking(f.deployRun(t, "35", deployRecordsEnvironment), oauthwire.ScopeDeploys), code: "invalid_scope"},
		{name: "another entry's run naming the scope deploys", form: asking(exchangeForm(f.workflowToken(t, "36", nil), oauthwire.SubjectTokenTypeGitHub, "a-run-36"), oauthwire.ScopeDeploys), code: "invalid_scope"},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := f.count(t, "oauth_access_tokens")
			status, body := f.exchange(t, c.form, key)
			refusedSaying(t, status, body, http.StatusBadRequest, c.code, c.says)
			if after := f.count(t, "oauth_access_tokens"); after != before {
				t.Fatalf("access tokens after the refused trade = %d, want the %d there were", after, before)
			}
		})
	}
	if answer := f.introspected(t, f.exchanged(t, f.deployRun(t, "37", deployRecordsEnvironment), key)); answer.ProjectScope != oauthwire.ProjectScopeDeploys {
		t.Fatalf("the control trade introspects as project scope %q, want %q", answer.ProjectScope, oauthwire.ProjectScopeDeploys)
	}
}
