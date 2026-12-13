package oauth

import (
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// ownProject is the one project whose own identity the token on extra is (R1), "" for every other
// token, and it writes that project onto extra under oauthwire.ClaimOwnProject, or takes the claim
// off, so the stored row says which project its token is no outside token of
// (store.Store.LiveOutsideTokens) and the gate passes it whatever that project's state
// (projectAccess). It reads the claims decide wrote, extra's project scope and projects, under
// their base word for a token narrowed to reading, beside principal, the listed identity that
// asked. A daemon is recognized by its Kubernetes account's fixed session and project, the same
// rule DaemonListed reads. decide, projectAccess and MintGrantToken call it, so each mint and
// gate writes the claim by the same rule.
//
// A token is a project's own when it lists that project and no other, it is named
// (oauthwire.ProjectScopeNamed), and its entry fixes oauthwire.LegionDaemonSessionPrefix + the
// project. Every other token is outside every project it lists.
func (p *Provider) ownProject(extra map[string]any, principal string) string {
	own := p.ownProjectOf(extra, principal)
	if own == "" {
		delete(extra, oauthwire.ClaimOwnProject)
	} else {
		extra[oauthwire.ClaimOwnProject] = own
	}
	return own
}

// ownProjectOf is ownProject's answer, written nowhere.
func (p *Provider) ownProjectOf(extra map[string]any, principal string) string {
	stored, _ := extra[ClaimProjects].(string)
	projects, err := oauthwire.ParseProjects(stored)
	if err != nil || len(projects) != 1 {
		return ""
	}
	project := projects[0]
	word, _ := extra[ClaimProjectScope].(string)
	switch oauthwire.BaseProjectScope(word) {
	case oauthwire.ProjectScopeNamed:
		if p.reservations[oauthwire.LegionDaemonSessionPrefix+project] == principal && p.DaemonListed(project) {
			return project
		}
	}
	return ""
}

// podNamespace is the namespace of the Kubernetes service account whose pod principal is principal,
// as the pod provider spells it (identity.Registry.PodPrincipal), and false for every other
// principal: a workflow's, a Google account's, a person's and a Dispatch sign-in's.
func (p *Provider) podNamespace(principal string) (string, bool) {
	at := strings.Index(principal, oauthwire.AccountSubjectPrefix)
	if at < 0 {
		return "", false
	}
	subject := principal[at:]
	if !oauthwire.AccountSubject.MatchString(subject) || p.exchange.Registry.PodPrincipal(subject) != principal {
		return "", false
	}
	namespace, _, _ := strings.Cut(strings.TrimPrefix(subject, oauthwire.AccountSubjectPrefix), ":")
	return namespace, true
}

// DaemonListed reports whether this broker's listed identities hold project's Legion daemon: an
// account entry that names project and fixes the session oauthwire.LegionDaemonSessionPrefix +
// project, the one a daemon logs in with and the broker knows it by. The count and the fence
// Dispatch reads before a switch to private answer it (daemon_listed), and a project whose daemon
// no entry lists needs no daemon's confirmation. A nil provider, a broker with no token exchange,
// lists none.
func (p *Provider) DaemonListed(project string) bool {
	if p == nil {
		return false
	}
	principal, fixed := p.reservations[oauthwire.LegionDaemonSessionPrefix+project]
	if !fixed {
		return false
	}
	listing, listed := p.exchange.Registry.Policy().Listed(principal)
	_, pod := p.podNamespace(principal)
	return listed && pod && listing.Project == project
}

// ReadsProjectState reports whether this broker reads a project's state from Dispatch
// (ExchangeConfig.Projects, BROKER_PROJECT_ACCESS_URL). One that reads none knows no closing
// project, so it holds no outside mint for one, and the fence Dispatch asks for before a switch to
// private refuses (409 PROJECT_STATE_UNREAD). A nil provider reads none.
func (p *Provider) ReadsProjectState() bool {
	return p != nil && p.exchange.Projects != nil
}
