//go:build natslive

package catchup

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// The one scope rule the merged view and the stored read share (scopePermits), case by case: the
// tokens that never hold a session's context permit nothing, a copy of no project included; person
// and consented permit a copy of no project and of a project their projects name; named with no
// project permits project-less copies alone; public permits a public project's copy, a private
// project's only when its projects name it, and nothing beyond its projects for a project whose
// visibility is unknown; and a scope word this build does not know takes the person rule.
func TestScopePermitsEachScopeAndVisibility(t *testing.T) {
	const (
		listed   = "INFRA"
		unlisted = "OPS"
		subject  = "notifications.agent.INFRA.ses_scope"
	)
	type row struct {
		name       string
		scope      string
		readOnly   bool
		projects   []string
		origin     string
		visibility projectVisibility
		want       bool
	}
	var rows []row
	for _, scope := range []string{
		oauthwire.ProjectScopeNone, oauthwire.ProjectScopeResults,
		oauthwire.ProjectScopeReadNone, oauthwire.ProjectScopeReadNamed, oauthwire.ProjectScopeReadPerson,
		approveOnlyScope,
	} {
		rows = append(rows,
			row{scope + ": a copy of no project", scope, false, []string{listed}, "", visibilityUnknown, false},
			row{scope + ": a copy of a listed project", scope, false, []string{listed}, listed, visibilityUnknown, false},
			row{scope + ": a copy of a public project", scope, false, []string{listed}, unlisted, visibilityPublic, false},
		)
	}
	for _, scope := range []string{oauthwire.ProjectScopePerson, oauthwire.ProjectScopeConsented, oauthwire.ProjectScopeNamed, oauthwire.ProjectScopePublic} {
		rows = append(rows,
			row{scope + " read-only: a copy of no project", scope, true, []string{listed}, "", visibilityUnknown, false},
			row{scope + " read-only: a copy of a listed project", scope, true, []string{listed}, listed, visibilityUnknown, false},
		)
	}
	for _, scope := range []string{oauthwire.ProjectScopePerson, oauthwire.ProjectScopeConsented, oauthwire.ProjectScopeNamed, "a-scope-word-this-build-does-not-know"} {
		rows = append(rows,
			row{scope + ": a copy of no project", scope, false, []string{listed}, "", visibilityUnknown, true},
			row{scope + ": a copy of a listed project", scope, false, []string{listed}, listed, visibilityUnknown, true},
			row{scope + ": a copy of an unlisted project", scope, false, []string{listed}, unlisted, visibilityUnknown, false},
			row{scope + ": a copy of an unlisted public project", scope, false, []string{listed}, unlisted, visibilityPublic, false},
		)
	}
	rows = append(rows,
		row{"named with no project: a copy of no project", oauthwire.ProjectScopeNamed, false, nil, "", visibilityUnknown, true},
		row{"named with no project: a copy of a project", oauthwire.ProjectScopeNamed, false, nil, listed, visibilityUnknown, false},
		row{"public: a copy of no project", oauthwire.ProjectScopePublic, false, []string{listed}, "", visibilityUnknown, true},
		row{"public: an unlisted public project", oauthwire.ProjectScopePublic, false, []string{listed}, unlisted, visibilityPublic, true},
		row{"public: an unlisted private project", oauthwire.ProjectScopePublic, false, []string{listed}, unlisted, visibilityPrivate, false},
		row{"public: an unlisted project of unknown visibility", oauthwire.ProjectScopePublic, false, []string{listed}, unlisted, visibilityUnknown, false},
		row{"public: a listed private project", oauthwire.ProjectScopePublic, false, []string{listed}, listed, visibilityPrivate, true},
		row{"public: a listed project of unknown visibility", oauthwire.ProjectScopePublic, false, []string{listed}, listed, visibilityUnknown, true},
		row{"public with no project: a public project", oauthwire.ProjectScopePublic, false, nil, unlisted, visibilityPublic, true},
		row{"public with no project: a project of unknown visibility", oauthwire.ProjectScopePublic, false, nil, unlisted, visibilityUnknown, false},
	)
	for _, r := range rows {
		if got := scopePermits(r.scope, r.readOnly, r.projects, r.origin, subject, r.visibility); got != r.want {
			t.Errorf("%s (scope %q, read-only %v, projects %v, origin %q, visibility %d): permits %v, want %v",
				r.name, r.scope, r.readOnly, r.projects, r.origin, r.visibility, got, r.want)
		}
	}
}
