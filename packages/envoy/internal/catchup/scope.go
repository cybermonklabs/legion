package catchup

import (
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/listenerwire"
)

// projectVisibility is what the service knows of whether a copy's origin project is public: the
// project record that owns that fact says public or private, and a project no reader has read is
// unknown. No reader supplies it yet, so every caller passes visibilityUnknown.
type projectVisibility int

const (
	visibilityUnknown projectVisibility = iota
	visibilityPublic
	visibilityPrivate
)

// approveOnlyScope is the one OAuth scope of the approve-only token (oauthwire.ScopeApprove),
// whose project scope is person: a scope that names it holds no session's context.
const approveOnlyScope = oauthwire.ScopeApprove

// scopePermits reports whether a context whose token answer gave scope, readOnly and projects may
// see a copy, or a stored subject, of originProject ("" for none) on originSubject, the one rule the
// merged view and the stored read share. A token that never holds a session's context permits
// nothing, a copy of no project included: a read-only token (read-none, read-named, read-person),
// none, results and the approve-only token. Every other scope permits a copy of no project and a
// copy of a project its projects name, so person and consented alike, and named with no project
// permits project-less copies alone. A public scope also permits a copy of a project whose
// visibility is public; a private project, or one whose visibility is unknown, it permits only
// when its projects name it. A scope word this build does not know takes the person rule. No rule
// reads originSubject yet: it is the copy's origin subject, which the predicate the contracts will
// declare for every reader takes beside the rest.
func scopePermits(scope string, readOnly bool, projects []string, originProject, originSubject string, visibility projectVisibility) bool {
	if readOnly {
		return false
	}
	switch scope {
	case oauthwire.ProjectScopeNone, oauthwire.ProjectScopeResults,
		oauthwire.ProjectScopeReadNone, oauthwire.ProjectScopeReadNamed, oauthwire.ProjectScopeReadPerson,
		approveOnlyScope:
		return false
	}
	if originProject == "" || slices.Contains(projects, originProject) {
		return true
	}
	return scope == oauthwire.ProjectScopePublic && visibility == visibilityPublic
}

// contextScope is a context's scope as each of its records holds it: the token answer's scope,
// read_only and projects, which the context id hashes, so every record of one context names the
// same.
type contextScope struct {
	scope    string
	readOnly bool
	projects []string
}

func scopeOfRecord(record listenerwire.CatchupContextRecord) contextScope {
	return contextScope{scope: record.Scope, readOnly: record.ReadOnly, projects: record.Projects}
}

// permits reports whether the context may see a copy or a stored subject of originProject on
// originSubject (scopePermits), whose project's visibility no reader supplies yet.
func (c contextScope) permits(originProject, originSubject string) bool {
	return scopePermits(c.scope, c.readOnly, c.projects, originProject, originSubject, visibilityUnknown)
}
