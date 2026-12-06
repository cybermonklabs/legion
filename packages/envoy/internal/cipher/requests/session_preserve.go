// packages/envoy/internal/cipher/requests/session_preserve.go
// The session preservation service's limit (BROKER_SESSION_PRESERVE_SERVICES): which sessions are
// such a service (preservationOf), and the one predicate every release of a grant to one runs
// before it reads or mints anything (readRelease, release.go) and every call the airlock proxy
// starts with a value it holds for one runs before it is carried (AirlockUse): a GitHub profile
// served from a github-app secret, a target of exactly one repository, and that repository listed
// by Dispatch's admitted repositories of the service's project, read afresh each time.
package requests

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/fold"
)

// ErrSessionPreserveScope is the refusal of a release to a session preservation service that its
// limit does not allow: a name that is no GitHub profile, a profile served from a source that is
// no github-app secret or whose value is the App's own token, a grant with no target, an owner
// target or more than one repository, a repository Dispatch's admitted repositories of the
// service's project do not list, and a service whose name gives no single project. It ends
// nothing: a repository admitted later, or a profile set right, releases the same grant. The
// session's release answers it 403 SESSION_PRESERVE_SCOPE, and the proxy, which reads it through
// IsRefusal, 403 GRANT_REFUSED.
var ErrSessionPreserveScope = errors.New("the session preservation service is released only a GitHub token of one repository its project admits")

// SessionPreserveReleaseError marks only a failure of readRelease's preservation preflight.
// Unwrap retains its scope-refusal or unavailable-answer classification at a new release or
// request. A carried call can reach that same preflight on a value-cache miss; this failure
// authorizes no new value but must not cut the operation authorized before it. Other grant,
// policy and slot failures are not marked and keep their existing carried-call behavior.
type SessionPreserveReleaseError struct {
	cause error
}

func (e *SessionPreserveReleaseError) Error() string { return e.cause.Error() }
func (e *SessionPreserveReleaseError) Unwrap() error { return e.cause }

// AdmittedRepositories reads Dispatch's admitted repositories of a project (GET
// /api/v1/access/projects/{key}/admitted-repositories, projectrepos.Client.AdmittedRepositories), fresh
// on every call: each as "owner/name", sorted byte-wise, each once, an empty list and never nil for
// none, and an error, with no list, whenever Dispatch gave no whole answer.
type AdmittedRepositories interface {
	AdmittedRepositories(ctx context.Context, project string) ([]string, error)
}

// preservation is what BROKER_SESSION_PRESERVE_SERVICES says of one enrollment: whether it is a
// session preservation service (restricted), and the one project it preserves, "" where its
// services give none or more than one. The zero value is every other session.
type preservation struct {
	restricted bool
	project    string
}

// preservationOf is what the setting says of enrollment e, read from its trusted rows: the service
// it asks as (serviceOf, the one the policy decides under), its launcher credential's service, and
// for a pod the service BROKER_SERVICES binds its verified account to. A match of any of the three
// makes it a session preservation service, so no one of them that differs from the others takes it
// out of the limit, and they must agree on its project: one whose matches give no project, or two,
// is restricted with none, which releases nothing. A setting left unset reads nothing.
func (m *Machine) preservationOf(e enrollmentRow) preservation {
	if m.SessionPreserve.Empty() {
		return preservation{}
	}
	var p preservation
	ambiguous := false
	note := func(service string) {
		if service == "" {
			return
		}
		project, matched := m.SessionPreserve.Match(service)
		if !matched {
			return
		}
		p.restricted = true
		if project == "" {
			ambiguous = true
			return
		}
		if p.project != "" && p.project != project {
			ambiguous = true
		} else {
			p.project = project
		}
	}
	note(m.serviceOf(e))
	if e.Service != nil {
		note(*e.Service)
	}
	if e.Kind == "pod" && e.Subject != nil {
		note(m.ServicesByAccount[*e.Subject])
	}
	if ambiguous {
		p.project = ""
	}
	return p
}

// preserved is the limit on one release or use of granted, a grant of a session preservation
// service p, each name released in the form as answers: nil for every session that is no such
// service, at once and reading nothing. For such a service
// every granted name must be a GitHub profile served from a github-app secret, whose value is no
// App token, with a target of one repository; then Dispatch's admitted repositories of p's
// project are read, once and afresh, and each name's repository must be one of them, compared as
// GitHub compares names, without regard to ASCII case (fold.ASCII). The form is checked first, so
// a grant no answer could allow asks Dispatch nothing. Any refusal is ErrSessionPreserveScope; a
// read that gives no whole answer, or a broker with no reader of that route, is
// ErrProjectAccessUnavailable, which releases nothing and ends nothing, and is never a scope
// refusal: the next release reads again.
func (m *Machine) preserved(ctx context.Context, p preservation, granted []requestedSecret, as func(requestedSecret) policy.Secret) error {
	if !p.restricted {
		return nil
	}
	if p.project == "" {
		return fmt.Errorf("%w: this session's services match BROKER_SESSION_PRESERVE_SERVICES with no single project key in {key}'s place", ErrSessionPreserveScope)
	}
	for _, g := range granted {
		if err := preservedForm(g, as(g)); err != nil {
			return err
		}
	}
	admitted, err := m.admittedOf(ctx, p.project)
	if err != nil {
		return err
	}
	for _, g := range granted {
		repository := githubname.Entry(g.target.Account, g.target.Repositories[0])
		folded := fold.ASCII(repository)
		if !slices.ContainsFunc(admitted, func(listed string) bool { return fold.ASCII(listed) == folded }) {
			return fmt.Errorf("%w: %s targets %s, which Dispatch does not list among %s's admitted repositories", ErrSessionPreserveScope, g.name, repository, p.project)
		}
	}
	return nil
}

// preservedForm is the limit's refusal of granted name g, released as served, by its form alone:
// nil for a GitHub profile served from a github-app secret, whose value is an installation's and
// not the App's own token, granted with a target of one repository. An owner target is refused
// whatever its profile narrows it to, since only a repository target names the one repository the
// token reaches.
func preservedForm(g requestedSecret, served policy.Secret) error {
	refused := func(why string) error { return fmt.Errorf("%w: %s %s", ErrSessionPreserveScope, g.name, why) }
	switch {
	case served.Profile == nil || served.Profile.GitHub == nil:
		return refused("is no GitHub profile")
	case served.Type() != policy.TypeGitHubApp:
		return refused("is served from a " + cmp.Or(served.Type(), "stored") + " secret, and only a github-app secret mints a token for one repository")
	case served.Profile.GitHub.Value == githubname.ValueApp:
		return refused("is the App's own token, which no repository bounds")
	case g.target.Account == "":
		return refused("was granted with no target; ask with --target naming the one repository")
	case len(g.target.Repositories) == 0:
		return refused("was granted for the account " + g.target.Account + " whole; ask with --target naming the one repository")
	case len(g.target.Repositories) > 1:
		return refused("was granted for " + g.target.String() + "; ask with --target naming one repository")
	}
	return nil
}

// admittedOf is Dispatch's admitted repositories of project, read now, or an
// ErrProjectAccessUnavailable naming why there is none: no reader (a broker with no
// BROKER_PROJECT_ACCESS_URL) or a read that gave no whole answer. No answer is kept.
func (m *Machine) admittedOf(ctx context.Context, project string) ([]string, error) {
	if m.Admitted == nil {
		return nil, fmt.Errorf("%w: this broker reads no admitted repositories (BROKER_PROJECT_ACCESS_URL is unset), so it releases nothing to %s's session preservation service", ErrProjectAccessUnavailable, project)
	}
	admitted, err := m.Admitted.AdmittedRepositories(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("%w: %s's admitted repositories: %v", ErrProjectAccessUnavailable, project, err)
	}
	return admitted, nil
}

// AirlockUse authorizes one call the airlock proxy is about to start with values it already holds
// for grant conn, as AirlockConnection answered conn for that request: nil for every grant but a
// session preservation service's, at once and reading nothing. A held value is a value and not a
// permission, so for such a service each call runs the release's limit again (preserved) over the
// grant's names as its request recorded them and as the live policy serves them, with a fresh read
// of Dispatch's admitted repositories, and the proxy carries the held value only once it answers
// nil. A refusal is ErrSessionPreserveScope and a read that gave no answer
// ErrProjectAccessUnavailable; neither ends the grant or drops the held value, which the next call
// spends once Dispatch admits its repository again. A call on a value the proxy does not hold
// needs none of this: AirlockValues reads it, and its release runs the limit itself.
func (m *Machine) AirlockUse(ctx context.Context, conn AirlockConnection) error {
	if !conn.preserve.restricted {
		return nil
	}
	granted, err := requestedSecrets(ctx, m.Store.Pool, conn.RequestID)
	if err != nil {
		return err
	}
	set := m.Policy.Get()
	return m.preserved(ctx, conn.preserve, granted, func(g requestedSecret) policy.Secret { return set.Secrets[g.name] })
}
