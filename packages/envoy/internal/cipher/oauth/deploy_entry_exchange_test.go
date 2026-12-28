package oauth_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

const (
	deployRecordsWorkflow = ".github/workflows/deploy-records.yaml"
	deployRecordsRecorder = ".github/workflows/dispatch-record.yaml"
	deployRecordsRepoID   = "4" // The repository_id in actionsRun.
	deployRecordsSession  = "example-deploy-records"
	deployRecordsCaller   = repository + "/" + deployRecordsWorkflow + "@" + ref
	deployRecordsJob      = repository + "/" + deployRecordsRecorder + "@" + ref
)

// newDeployEntryFixture is an exchange fixture that lists the deploy entry beside the fixture's
// own entries.
func newDeployEntryFixture(t *testing.T) *exchangeFixture {
	t.Helper()
	return newExchangeFixture(t, func(*oauth.Config) {}, func(id *identities) {
		id.deploys = []github.DeployEntry{{
			Repository: repository, RepositoryID: deployRecordsRepoID, Workflow: deployRecordsWorkflow,
			Ref: ref, Recorder: deployRecordsRecorder, Session: deployRecordsSession,
		}}
	})
}

// deployRun signs the pinned GitHub claims, after applying any change requested by a control.
func (f *exchangeFixture) deployRun(t *testing.T, run string, change func(map[string]any)) url.Values {
	t.Helper()
	token := f.workflowToken(t, run, func(claims map[string]any) {
		actionsRun(deployRecordsWorkflow)(claims)
		claims["jti"] = "run-" + run
		claims["job_workflow_ref"] = deployRecordsJob
		if change != nil {
			change(claims)
		}
	})
	return exchangeForm(token, oauthwire.SubjectTokenTypeGitHub, "")
}

// The reusable recorder gets only the deploy scope. Its token still names the caller's service
// and session, and no person or project.
func TestADeployEntryMintsATokenThatRecordsDeploysAlone(t *testing.T) {
	t.Parallel()
	f := newDeployEntryFixture(t)
	key := newKey(t)
	answer := f.introspected(t, f.exchanged(t, f.deployRun(t, "31", nil), key))
	want := oauthwire.Introspection{
		Active: true, Session: deployRecordsSession, Service: deployRecordsCaller,
		ProjectScope: oauthwire.ProjectScopeDeploys, Scope: oauthwire.ScopeDeploys,
		ClientID: oauthwire.ExchangeClientID, Thumbprint: thumbprint(t, key), ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor,
	}
	if answer.Active != want.Active || answer.Session != want.Session || answer.Service != want.Service || answer.Person != "" ||
		answer.ProjectScope != want.ProjectScope || answer.Scope != want.Scope || len(answer.Projects) != 0 ||
		answer.ClientID != want.ClientID || answer.Thumbprint != want.Thumbprint {
		t.Fatalf("Introspect = %+v, want %+v: a deploy entry's token names its workflow, no person and no project, and holds the scope deploys alone", answer, want)
	}
}

// An identity mismatch or forbidden scope request must not mint a token. The same fixture
// accepts the pinned recorder with no scope request.
func TestADeployEntryRefusesEveryOtherTrade(t *testing.T) {
	t.Parallel()
	f := newDeployEntryFixture(t)
	key := newKey(t)
	asking := func(form url.Values, scope string) url.Values {
		form.Set("scope", scope)
		return form
	}
	withClaim := func(name string, value any) func(map[string]any) {
		return func(claims map[string]any) {
			if value == nil {
				delete(claims, name)
			} else {
				claims[name] = value
			}
		}
	}
	for _, c := range []struct {
		name, code, says string
		form             url.Values
	}{
		{name: "a direct job", form: f.deployRun(t, "32", withClaim("job_workflow_ref", deployRecordsCaller)), code: "invalid_request",
			says: "the deploy entry of " + deployRecordsCaller + " requires job_workflow_ref " + deployRecordsJob},
		{name: "no reusable workflow claim", form: f.deployRun(t, "33", withClaim("job_workflow_ref", nil)), code: "invalid_request", says: "carries no job_workflow_ref claim"},
		{name: "the recorder at a different ref", form: f.deployRun(t, "38", withClaim("job_workflow_ref", repository+"/"+deployRecordsRecorder+"@refs/heads/topic")), code: "invalid_request", says: deployRecordsJob},
		{name: "the recorder called from preview", form: f.deployRun(t, "39", withClaim("workflow_ref", repository+"/.github/workflows/preview.yaml@"+ref)), code: "invalid_request", says: "preview.yaml"},
		{name: "the same repository name with a different ID", form: f.deployRun(t, "40", withClaim("repository_id", "5")), code: "invalid_request", says: "repository_id does not match"},
		{name: "no repository ID", form: f.deployRun(t, "41", withClaim("repository_id", nil)), code: "invalid_request", says: "carries no repository_id claim"},
		{name: "the repository ID signed as a number", form: f.deployRun(t, "42", withClaim("repository_id", 4)), code: "invalid_request", says: "repository_id claim is not a non-empty string"},
		{name: "a noncanonical repository ID", form: f.deployRun(t, "43", withClaim("repository_id", "04")), code: "invalid_request", says: "repository_id claim is not a canonical positive decimal string"},
		{name: "the entry's job asking for read", form: asking(f.deployRun(t, "34", nil), oauthwire.ScopeRead), code: "invalid_scope",
			says: "may not ask for the scope " + oauthwire.ScopeRead},
		{name: "the entry's job naming the scope deploys", form: asking(f.deployRun(t, "35", nil), oauthwire.ScopeDeploys), code: "invalid_scope"},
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
	if answer := f.introspected(t, f.exchanged(t, f.deployRun(t, "37", nil), key)); answer.ProjectScope != oauthwire.ProjectScopeDeploys {
		t.Fatalf("the control trade introspects as project scope %q, want %q", answer.ProjectScope, oauthwire.ProjectScopeDeploys)
	}
}
