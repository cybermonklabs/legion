// packages/envoy/internal/cipher/requests/project_repositories.go
// What a GitHub profile in the project form (policy.RepositoriesProject) holds a request's target
// to: the repositories the issues of each project the requesting credential names resolve to, as
// Dispatch answers it now. Create, an approval and every release read it on the pool, before any
// transaction and before any mint (readProjectRepositories), and gitHubScope, the one place the
// scope rule is written, decides on it. Nothing here keeps an answer: every call reads Dispatch
// again.
package requests

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

// ProjectRepositoriesReader reads Dispatch's answer to which repositories a project's issues
// resolve to, fresh on every call (projectrepos.Client): each as "owner/name", an empty list and
// never nil for none, and an error, with no list, whenever Dispatch gave no whole answer.
type ProjectRepositoriesReader interface {
	Repositories(ctx context.Context, project string) ([]string, error)
}

// projectRepositories is what Dispatch answered for one call: the projects the requesting
// credential names (namedProjects) and the union of the repositories their issues resolve to.
type projectRepositories struct {
	projects     []string
	repositories []string
}

// readProjectRepositories reads, for e asking for names under set, the repositories the issues of
// each project e's credential names resolve to, on the pool and with no transaction open. It
// answers nil, reading nothing, when no name is a GitHub profile in the project form; the
// credential's projects and no repository, reading nothing, when it names none, which gitHubScope
// refuses; and ErrProjectAccessUnavailable when the broker holds no reader or Dispatch gave no
// whole answer about one of the projects, so no decision and no mint rests on a part of the union.
func (m *Machine) readProjectRepositories(ctx context.Context, e enrollmentRow, set *policy.Set, names []string) (*projectRepositories, error) {
	if !slices.ContainsFunc(names, func(name string) bool { return projectForm(set.Secrets[name]) }) {
		return nil, nil
	}
	read := &projectRepositories{projects: m.namedProjects(e)}
	if len(read.projects) == 0 {
		return read, nil
	}
	if m.ProjectRepositories == nil {
		return nil, fmt.Errorf("%w: this broker reads no project's repositories (BROKER_PROJECT_REPOSITORIES_URL is unset)", ErrProjectAccessUnavailable)
	}
	for _, project := range read.projects {
		repositories, err := m.ProjectRepositories.Repositories(ctx, project)
		if err != nil {
			return nil, fmt.Errorf("%w: the repositories of %s: %v", ErrProjectAccessUnavailable, project, err)
		}
		read.repositories = append(read.repositories, repositories...)
	}
	return read, nil
}

// projectForm reports whether served is a GitHub profile whose repositories are the project form.
func projectForm(served policy.Secret) bool {
	return served.Profile != nil && served.Profile.GitHub != nil && served.Profile.GitHub.ProjectRepositories()
}

// holds is nil where each of entries, account/name repositories of name's target, is one p's
// projects' issues resolve to, compared without regard to case as GitHub compares repository
// names; and otherwise the refusal: ErrProjectAccessUnavailable for no answer (a nil p),
// ErrTargetRefused for a credential that names no project and for an entry outside the union,
// naming the entries outside it and the projects.
func (p *projectRepositories) holds(name string, entries []string) error {
	if p == nil {
		return fmt.Errorf("%w: %s: the repositories of the requesting credential's projects were not read", ErrProjectAccessUnavailable, name)
	}
	if len(p.projects) == 0 {
		return fmt.Errorf("%w: %s takes only repositories the issues of the requesting credential's projects resolve to, and this credential names no project", ErrTargetRefused, name)
	}
	var outside []string
	for _, entry := range entries {
		if !slices.ContainsFunc(p.repositories, func(r string) bool { return strings.EqualFold(r, entry) }) {
			outside = append(outside, entry)
		}
	}
	if len(outside) > 0 {
		return fmt.Errorf("%w: %s: no issue of %s resolves to %s, so the target may not name it", ErrTargetRefused, name, strings.Join(p.projects, ", "), strings.Join(outside, ", "))
	}
	return nil
}
