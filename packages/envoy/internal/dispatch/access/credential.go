package access

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Credential is what CredentialCovers reads of a caller, who may be a person or none: it holds no
// person's own limit. ProjectTie.Credential builds it, for every check of internal/dispatch/api, from
// what the request's viewer reads and its member kind; withinProjectScope takes a results token's
// reader as restricted before it. Listed is the credential's list of projects, and Restricted whether its list
// narrows every project it reaches or only the private ones (CredentialCovers): a restricted
// member's list narrows every one, and so does a results token's one project, the project of the CI
// run it was minted for (api's withinProjectScope). Lost is whether it listed projects and may reach
// none of them any more.
//
// Unseen is whether the credential's reader does not see the project it lists, so its list lets it
// reach no private project. It is false for a credential of no person, and for a results token, which
// writes for the project it lists whoever its entry's person is. A Legion daemon's own token sees the
// project it lists (DaemonProject).
type Credential struct {
	Listed     []string
	Restricted bool
	Unseen     bool
	Lost       bool
}

// DaemonProject is the project of a Legion daemon's own token, and whether token is one: the
// secrets broker proved its session, model.ScopeLegionStatus is its only scope, and it lists one
// project. The token acts for that project and not for the person its entry names, so the project
// counts as seen in every read and every write (VisibleProjectsSQL), and no other private one does.
func DaemonProject(token *model.Credential) (string, bool) {
	if token == nil || token.Session == "" || len(token.Projects) != 1 || !slices.Equal(token.Scopes, []string{model.ScopeLegionStatus}) {
		return "", false
	}
	return token.Projects[0], true
}

// CredentialOf is the credential of token, which lists the one project listed, for a person who
// reads what viewer does.
func CredentialOf(token *model.Credential, viewer model.Viewer, listed string) Credential {
	return Credential{
		Listed:     []string{listed},
		Restricted: viewer.Restricted,
		Unseen:     (token == nil || !token.ResultsOnly) && !viewer.Reads(listed),
	}
}

// CredentialCovers is the one statement of what a credential's list decides (R3): whether cred's
// list lets it reach project, which is private or not, whatever its person's own limit is.
//
// A full member's credential, and a credential that names no person, are covered for every
// project that is not private, whatever they list, and for a private project only when they list
// it and their person sees it (Unseen): a list decides only which private projects they reach. A
// restricted member's credential that lists projects is covered for those alone, private or public:
// its list narrows what its person sees further. One that lists none is covered as a full member's
// is, for the projects that are not private, but one that lost its whole list is covered for none.
// A results token's credential is covered for its one project alone, as a restricted member's that
// lists that project is. A browser lists nothing and is its person, so this rule is not asked of it.
//
// It decides projects only. A write of the whole deployment is no project's, and a later slice
// decides what a credential that lists projects may write of it: a list decides which private
// projects a full member's credential reads, and a write of the whole deployment stays a person's or
// an unlisted credential's.
//
// VisibleProjectsSQL has its SQL twin for reads, which TestTheListRuleIsOneInGoAndSQL holds equal
// to it over every combination. Each check in internal/dispatch/api builds the credential with its
// list and Restricted, its person's member kind from the request's read of what it sees (api's
// listedCredential; withinProjectScope also reads a results token as restricted), and asks it of
// the project each write names with that project's visibility, which each check reads in the
// statement or the transaction that reads the project, before the write. The project check of a
// retraction asks it once more, for the check's issue, before any other layer reads the request
// (api's secondProjectResolverFor), and a status change asks it once more for the issue it names,
// under its planner's owner locks (api's planStatusChangeUnderLocks). seenBy calls it the same way
// to leave out of an answer each issue that the caller cannot see: the issues of a 409
// PARENT_STATUS_CONFLICT (seenConflictIssues) and the children of a 409 FOREIGN_CHILD_OPEN.
// seesAnswerProject calls it, through listedCredential, for the checks a result's check value
// matches (resolveCheck) and for a result's check when the server retries or writes it.
func CredentialCovers(cred Credential, project string, private bool) bool {
	listed := slices.Contains(cred.Listed, project) && !(private && cred.Unseen)
	if cred.Restricted && (cred.Lost || len(cred.Listed) > 0) {
		return listed
	}
	return !private || listed
}

// Sees is CredentialCovers of c.
func (c Credential) Sees(project string, private bool) bool {
	return CredentialCovers(c, project, private)
}

// TokenMark is the WriterMark of a personal token, and nil for every other caller. Each personal token of a person
// writes as the same author, so model.Actor.SameCredential takes them all for one.
func TokenMark(caller model.Actor) *string {
	if caller.Credential == nil || caller.Credential.Session != "" || caller.Credential.TokenID == "" {
		return nil
	}
	return new(WriterMark(caller))
}
