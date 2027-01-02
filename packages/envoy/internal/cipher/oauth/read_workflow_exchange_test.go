package oauth_test

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

const (
	readRunbook        = ".github/workflows/runbook.yaml"
	readRunbookRepoID  = "4" // The repository_id in actionsRun.
	readRunbookService = "example-runbook-reader"
	readRunbookSession = "example-runbook-read"
)

// newReadWorkflowFixture is an exchange fixture that lists a read entry for the runbook workflow
// beside the fixture's own entries.
func newReadWorkflowFixture(t *testing.T) *exchangeFixture {
	t.Helper()
	return newExchangeFixture(t, func(*oauth.Config) {}, func(id *identities) {
		id.readWorkflows = []github.ReadEntry{{
			Repository: repository, RepositoryID: readRunbookRepoID, Workflow: readRunbook, Ref: ref, Event: "workflow_dispatch",
			Service: readRunbookService, Session: readRunbookSession,
		}}
	})
}

// readRun signs the claims GitHub gives a workflow_dispatch run of the runbook on the branch, after
// any change a case asks for.
func (f *exchangeFixture) readRun(t *testing.T, run string, change func(map[string]any)) url.Values {
	t.Helper()
	token := f.workflowToken(t, run, func(claims map[string]any) {
		actionsRun(readRunbook)(claims)
		claims["jti"] = "run-" + run
		claims["event_name"] = "workflow_dispatch"
		if change != nil {
			change(claims)
		}
	})
	return exchangeForm(token, oauthwire.SubjectTokenTypeGitHub, "")
}

// The runbook's run gets a DPoP-bound token that holds the OAuth scope read and nothing else, names
// the entry's reader and session and no person or project, and that a resource server taking only
// tokens that write refuses.
func TestAReadEntrysRunMintsATokenThatOnlyReads(t *testing.T) {
	t.Parallel()
	f := newReadWorkflowFixture(t)
	key := newKey(t)
	for _, c := range []struct {
		name, scope, projectScope string
	}{
		{name: "a trade asking no scope", projectScope: oauthwire.ProjectScopeNone},
		{name: "a trade asking the scope read", scope: "read", projectScope: "read-none"},
		{name: "a trade asking the whole scope", scope: oauthwire.Scope, projectScope: "none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			form := f.readRun(t, strings.ReplaceAll(c.name, " ", "-"), nil)
			if c.scope != "" {
				form.Set("scope", c.scope)
			}
			status, body := f.exchange(t, form, key)
			token := accessTokenOf(t, status, body)
			if body["token_type"] != "DPoP" {
				t.Errorf("exchange answered token_type %v, want DPoP", body["token_type"])
			}
			answer := f.introspected(t, token)
			// The wire's own words, not the constants that mint them: "read" is the one OAuth scope
			// Dispatch serves a reader.
			if !answer.Active || answer.Scope != "read" || answer.ProjectScope != c.projectScope {
				t.Fatalf("Introspect = %+v: want a live token of the OAuth scope %q alone and the project scope %q", answer, "read", c.projectScope)
			}
			if answer.Person != "" || len(answer.Projects) != 0 || answer.CI != nil {
				t.Fatalf("Introspect = %+v: want no person, no project and no run", answer)
			}
			if answer.Service != readRunbookService || answer.Session != readRunbookSession || answer.Thumbprint != thumbprint(t, key) {
				t.Fatalf("Introspect = service %q, session %q, thumbprint %q; want the entry's reader %q and session %q, bound to the proof's key %q",
					answer.Service, answer.Session, answer.Thumbprint, readRunbookService, readRunbookSession, thumbprint(t, key))
			}
			if caller, err := ciphertoken.SessionCaller(answer); !errors.Is(err, ciphertoken.ErrNotASession) {
				t.Fatalf("ciphertoken.SessionCaller, the check of a resource server that takes only tokens that write = %+v, %v; want ErrNotASession", caller, err)
			}
		})
	}
}

// Every run but the entry's own is refused and leaves no token behind; a trade asking for a
// placeholder or naming a project is refused too. The control trade of the same fixture mints.
func TestAReadEntryRefusesEveryOtherRun(t *testing.T) {
	t.Parallel()
	f := newReadWorkflowFixture(t)
	key := newKey(t)
	set := func(pairs ...string) func(map[string]any) {
		return func(claims map[string]any) {
			for i := 0; i+1 < len(pairs); i += 2 {
				claims[pairs[i]] = pairs[i+1]
			}
		}
	}
	at := func(gitRef string) string { return repository + "/" + readRunbook + "@" + gitRef }
	for _, c := range []struct {
		name, says string
		form       url.Values
	}{
		{name: "another workflow of the repository", says: "no entry lists", form: f.readRun(t, "51",
			set("workflow_ref", repository+"/.github/workflows/other.yaml@"+ref, "job_workflow_ref", repository+"/.github/workflows/other.yaml@"+ref))},
		{name: "the workflow on another branch", says: "no entry lists the workflow " + readRunbook, form: f.readRun(t, "52",
			set("ref", "refs/heads/topic", "workflow_ref", at("refs/heads/topic"), "job_workflow_ref", at("refs/heads/topic")))},
		{name: "a pull request's run", says: "no entry lists the workflow " + readRunbook, form: f.readRun(t, "53",
			set("ref", "refs/pull/7/merge", "event_name", "pull_request", "workflow_ref", at("refs/pull/7/merge"), "job_workflow_ref", at("refs/pull/7/merge")))},
		{name: "a pull_request_target run on the branch", says: "this run's event_name is 'pull_request_target'", form: f.readRun(t, "54", set("event_name", "pull_request_target"))},
		{name: "a push run on the branch", says: "this run's event_name is 'push'", form: f.readRun(t, "55", set("event_name", "push"))},
		{name: "a repository no entry lists", says: "no entry lists", form: f.readRun(t, "56",
			set("repository", "other-org/other-repo", "workflow_ref", "other-org/other-repo/"+readRunbook+"@"+ref, "job_workflow_ref", "other-org/other-repo/"+readRunbook+"@"+ref))},
		{name: "the same repository name with a different ID", says: "repository_id does not match", form: f.readRun(t, "61", set("repository_id", "5"))},
		{name: "no repository ID", says: "carries no repository_id claim", form: f.readRun(t, "62", func(claims map[string]any) { delete(claims, "repository_id") })},
		{name: "a job written in a reusable workflow", says: "job is written in", form: f.readRun(t, "57", set("job_workflow_ref", repository+"/.github/workflows/reused.yaml@"+ref))},
		{name: "a run naming a project", says: "names no project", form: func() url.Values {
			form := f.readRun(t, "58", nil)
			form.Set("projects", project)
			return form
		}()},
		{name: "a run asking for a placeholder", form: func() url.Values {
			form := f.readRun(t, "59", nil)
			form.Set("requested_token_type", oauthwire.TokenTypeProxyPlaceholder)
			return form
		}()},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := f.count(t, "oauth_access_tokens")
			status, body := f.exchange(t, c.form, key)
			refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", c.says)
			if after := f.count(t, "oauth_access_tokens"); after != before {
				t.Fatalf("access tokens after the refused trade = %d, want the %d there were", after, before)
			}
		})
	}
	if answer := f.introspected(t, f.exchanged(t, f.readRun(t, "60", nil), key)); answer.Scope != oauthwire.ScopeRead {
		t.Fatalf("the control trade introspects as scope %q, want %q", answer.Scope, oauthwire.ScopeRead)
	}
}
