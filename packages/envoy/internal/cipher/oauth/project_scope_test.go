package oauth

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"authelia.com/provider/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

// If this test fails because it is brittle, delete it.
func TestEveryProjectScopeIsWrittenAsItsOwnWordAndNoOtherIsWritten(t *testing.T) {
	t.Parallel()
	const project, stale, person = "ACME", "STALE", "ada@example.com"
	run := oauthwire.CIRun{
		Repository: "example-org/example-repo", WorkflowRef: "example-org/example-repo/.github/workflows/ci-results.yaml@refs/heads/main",
		JobWorkflowSHA: "89abcdef0123456789abcdef0123456789abcdef", Ref: "refs/heads/topic", SHA: "0123456789abcdef0123456789abcdef01234567", EventName: "push",
		RunID: "7", RunAttempt: "1", RunnerEnvironment: "github-hosted", CheckRunID: "97",
	}
	for _, c := range []struct {
		name           string
		scope          exchange.ProjectScope
		legionStatus   bool
		read           bool
		person         string
		projects       []string
		word           string
		stored, legacy string
		run            *oauthwire.CIRun
		granted        []string
	}{
		{name: "named", scope: exchange.ProjectScopeNamed, person: person, projects: []string{project}, word: oauthwire.ProjectScopeNamed, stored: project, legacy: project},
		{name: "named, with LegionStatus", scope: exchange.ProjectScopeNamed, legionStatus: true, person: person, projects: []string{project}, word: oauthwire.ProjectScopeNamed,
			stored: project, legacy: project, granted: []string{oauthwire.ScopeLegionStatus}},
		{name: "person", scope: exchange.ProjectScopePerson, person: person, word: oauthwire.ProjectScopePerson},
		{name: "none", scope: exchange.ProjectScopeNone, word: oauthwire.ProjectScopeNone, granted: []string{oauthwire.ScopeRead}},
		{name: "results", scope: exchange.ProjectScopeResults, projects: []string{project}, word: oauthwire.ProjectScopeResults, stored: project, run: &run,
			granted: []string{oauthwire.ScopeResults}},
		{name: "public", scope: exchange.ProjectScopePublic, projects: []string{"PRIVA", "PRIVB"}, word: oauthwire.ProjectScopePublic, stored: "PRIVA PRIVB"},
		{name: "deploys", scope: exchange.ProjectScopeDeploys, word: oauthwire.ProjectScopeDeploys, granted: []string{oauthwire.ScopeDeploys}},
		{name: "read-named", scope: exchange.ProjectScopeNamed, read: true, person: person, projects: []string{project}, word: oauthwire.ProjectScopeReadNamed, stored: project, granted: []string{oauthwire.ScopeRead}},
		{name: "read-named, with LegionStatus", scope: exchange.ProjectScopeNamed, legionStatus: true, read: true, person: person, projects: []string{project},
			word: oauthwire.ProjectScopeReadNamed, stored: project, granted: []string{oauthwire.ScopeRead}},
		{name: "read-person naming its person", scope: exchange.ProjectScopePerson, read: true, person: person, word: oauthwire.ProjectScopeReadPerson,
			granted: []string{oauthwire.ScopeRead, oauthwire.ScopePerson}},
		{name: "read-person naming a service", scope: exchange.ProjectScopePerson, read: true, word: oauthwire.ProjectScopeReadPerson, granted: []string{oauthwire.ScopeRead}},
		{name: "read-none", scope: exchange.ProjectScopeNone, read: true, word: oauthwire.ProjectScopeReadNone, granted: []string{oauthwire.ScopeRead}},
	} {
		t.Run(c.name, func(t *testing.T) {
			written := oauthwire.Claims{Projects: []string{stale}, LegacyProject: stale, CI: &run}
			session := oauthstore.NewExchangeSession()
			request := &oauth2.Request{Session: session}
			claims := exchange.Claims{Scope: c.scope, Person: c.person, Projects: c.projects, LegionStatus: c.legionStatus, CI: c.run}
			if err := writeProjectScope(request, &written, claims, c.read); err != nil {
				t.Fatalf("writeProjectScope(%v, read %t) = %v, want it written", c.scope, c.read, err)
			}
			if written.ProjectScope != c.word {
				t.Errorf("the project scope = %q, want %q", written.ProjectScope, c.word)
			}
			if written.Projects == nil || oauthwire.JoinProjects(written.Projects) != c.stored {
				t.Errorf("the projects = %#v, want held and stored as %q", written.Projects, c.stored)
			}
			if c.legacy == "" && written.LegacyProject != "" {
				t.Errorf("the legacy project = %q, want it absent: only a named token that is not narrowed stores its one project there, and a %s token is not one", written.LegacyProject, c.word)
			}
			if c.legacy != "" && written.LegacyProject != c.legacy {
				t.Errorf("the legacy project = %q, want %q", written.LegacyProject, c.legacy)
			}
			if c.run == nil && written.CI != nil {
				t.Errorf("the run = %+v, want it absent: the %s scope carries no run", *written.CI, c.word)
			}
			if c.run != nil && (written.CI == nil || *written.CI != *c.run) {
				t.Errorf("the run = %+v, want the run %+v", written.CI, *c.run)
			}
			if granted := []string(request.GetGrantedScopes()); !slices.Equal(granted, c.granted) {
				t.Errorf("granted scopes = %q, want %q: read is granted to the read entry and to a narrowed trade, person beside it only to a narrowed token that acts for its person, and results to the result entry's decision alone", granted, c.granted)
			}
		})
	}
	for _, c := range []struct {
		name   string
		claims exchange.Claims
		read   bool
		refuse *oauth2.RFC6749Error
		says   string
	}{
		{name: "a run beside the named scope", claims: exchange.Claims{Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Person: person, CI: &run},
			refuse: oauth2.ErrServerError, says: fmt.Sprintf("project scope %d (%s) with a run (true)", int(exchange.ProjectScopeNamed), exchange.ProjectScopeNamed)},
		{name: "the results scope with no run", claims: exchange.Claims{Scope: exchange.ProjectScopeResults, Projects: []string{project}},
			refuse: oauth2.ErrServerError, says: fmt.Sprintf("project scope %d (%s) with a run (false)", int(exchange.ProjectScopeResults), exchange.ProjectScopeResults)},
		{name: "the results scope narrowed to reading", claims: exchange.Claims{Scope: exchange.ProjectScopeResults, Projects: []string{project}, CI: &run}, read: true,
			refuse: oauth2.ErrInvalidScope, says: "may not ask for the scope read"},
		{name: "the deploys scope narrowed to reading", claims: exchange.Claims{Scope: exchange.ProjectScopeDeploys, Service: "example-org/example-repo/.github/workflows/deploy.yaml@refs/heads/main"}, read: true,
			refuse: oauth2.ErrInvalidScope, says: "may not ask for the scope read"},
		{name: "the deploys scope naming a project", claims: exchange.Claims{Scope: exchange.ProjectScopeDeploys, Projects: []string{project}},
			refuse: oauth2.ErrServerError, says: "names no project"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var written oauthwire.Claims
			request := &oauth2.Request{Session: oauthstore.NewExchangeSession()}
			err := writeProjectScope(request, &written, c.claims, c.read)
			if !errors.Is(err, c.refuse) {
				t.Fatalf("writeProjectScope(%s) = %v, want %s", c.name, err, c.refuse.ErrorField)
			}
			var refusal *oauth2.RFC6749Error
			if !errors.As(err, &refusal) || !strings.Contains(refusal.Debug()+" "+refusal.GetDescription(), c.says) {
				t.Errorf("writeProjectScope(%s) refused with %v, whose text does not say %q", c.name, err, c.says)
			}
			if written.ProjectScope != "" || written.Projects != nil || written.LegacyProject != "" || written.CI != nil {
				t.Errorf("the claims = %+v after the refusal, want nothing written", written)
			}
			if granted := request.GetGrantedScopes(); len(granted) != 0 {
				t.Errorf("granted scopes = %q after the refusal, want none", granted)
			}
		})
	}
	for _, c := range []struct {
		name  string
		scope exchange.ProjectScope
		read  bool
		debug string
	}{
		{"unknown 0", exchange.ProjectScopeUnset, false, "project scope 0"},
		{"unknown 0, read", exchange.ProjectScopeUnset, true, "project scope 0"},
		{"unknown 99", exchange.ProjectScope(99), false, "project scope 99"},
		{"unknown 99, read", exchange.ProjectScope(99), true, "project scope 99"},
		{"public, read", exchange.ProjectScopePublic, true, "which has no narrowed word"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var written oauthwire.Claims
			request := &oauth2.Request{Session: oauthstore.NewExchangeSession()}
			err := writeProjectScope(request, &written, exchange.Claims{Scope: c.scope, Projects: []string{project}, Person: person}, c.read)
			if !errors.Is(err, oauth2.ErrServerError) {
				t.Fatalf("writeProjectScope(%d, read %t) = %v, want a server error", int(c.scope), c.read, err)
			}
			var refusal *oauth2.RFC6749Error
			if !errors.As(err, &refusal) || !strings.Contains(refusal.Debug(), c.debug) {
				t.Errorf("writeProjectScope(%d, read %t) refused with %v, whose debug text does not say %q", int(c.scope), c.read, err, c.debug)
			}
			if written.ProjectScope != "" || written.Projects != nil || written.LegacyProject != "" {
				t.Errorf("the claims = %+v after the refusal, want nothing written", written)
			}
			if granted := request.GetGrantedScopes(); len(granted) != 0 {
				t.Errorf("granted scopes = %q after the refusal, want none", granted)
			}
		})
	}
	for _, scope := range []exchange.ProjectScope{exchange.ProjectScopePerson, exchange.ProjectScopeNone, exchange.ProjectScopePublic, exchange.ProjectScopeDeploys, exchange.ProjectScopeUnset} {
		for _, read := range []bool{false, true} {
			t.Run(fmt.Sprintf("LegionStatus beside %d, read %t", int(scope), read), func(t *testing.T) {
				var written oauthwire.Claims
				request := &oauth2.Request{Session: oauthstore.NewExchangeSession()}
				err := writeProjectScope(request, &written, exchange.Claims{Scope: scope, LegionStatus: true, Projects: []string{project}, Person: person}, read)
				if !errors.Is(err, oauth2.ErrServerError) {
					t.Fatalf("writeProjectScope(%d, LegionStatus) = %v, want a server error", int(scope), err)
				}
				var refusal *oauth2.RFC6749Error
				if !errors.As(err, &refusal) {
					t.Fatalf("writeProjectScope(%d, LegionStatus) refused with %v, which is no OAuth error", int(scope), err)
				}
				for _, name := range []string{oauthwire.ScopeLegionStatus, fmt.Sprintf("project scope %d", int(scope))} {
					if !strings.Contains(refusal.Debug(), name) {
						t.Errorf("writeProjectScope(%d, LegionStatus) refused with %q, whose debug text does not name %q", int(scope), refusal.Debug(), name)
					}
				}
				if written.ProjectScope != "" || written.Projects != nil || written.LegacyProject != "" || written.CI != nil {
					t.Errorf("the claims = %+v after the refusal, want nothing written", written)
				}
				if granted := request.GetGrantedScopes(); len(granted) != 0 {
					t.Errorf("granted scopes = %q after the refusal, want none", granted)
				}
			})
		}
	}
}
