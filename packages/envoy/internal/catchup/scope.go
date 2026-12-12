package catchup

import (
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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

// permits reports whether the context may see a copy or a stored subject of originProject ("" for
// none) on originSubject: the contracts' one scope predicate (native.ScopePermits), which fan-out
// and the libraries call too, so the merged view and the stored read keep no rule of their own. A
// context record holds no approve-only flag, because the context id does not hash one, so the
// predicate is asked as for a token that is not approve-only. No reader supplies a project's
// visibility yet, so it is asked as unknown, which permits nothing beyond the context's projects and
// project-less mail.
func (c contextScope) permits(originProject, originSubject string) bool {
	return native.ScopePermits(c.scope, c.readOnly, false, c.projects, originProject, originSubject, native.ProjectVisibilityUnknown)
}
