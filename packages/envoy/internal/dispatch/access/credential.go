package access

import "slices"

// Credential is Dispatch's rule over a person already resolved: PersonSees is what the
// credential's person sees (Resolve of that person at a browser). Every check of a write in
// internal/dispatch/api builds its Credential with core.CredentialOf from the request's viewer and
// asks Sees. There PersonSees is what the viewer sees, which its list has narrowed already, so Sees
// answers the same, and Person is set while the viewer is one a read withholds rows from
// (SeesEveryRow). A credential that names no person keeps its rights under it, since its viewer
// sees every public project and the private ones it lists. Listed is the credential's list of
// projects, Person whether PersonSees limits it, Browser whether it is the person at their own
// sign-in, a run of the command bar started there included, and Restricted whether its list narrows
// every project it reaches or only the private ones (CredentialCovers): a restricted member's list
// narrows every one, which core.CredentialOf reads from the viewer. The project check of a write
// (api's withinProjectScope) sets it as well for a results token, whose one project is the project
// of the CI run it was minted for, for a delegated write, and for a route that takes a write of the
// caller's own project alone.
type Credential struct {
	Listed, PersonSees          []string
	Person, Browser, Restricted bool
}

// CredentialCovers is the one statement of what a credential's list decides (R3): whether cred's
// list lets it reach project, which is private or not, before its person's own limit, which Sees
// adds.
//
// A full member's credential, and a credential that names no person, are covered for every
// project that is not private, whatever they list, and for a private project only when they list
// it: a list decides only which private projects they reach. A restricted member's credential that
// lists projects is covered for those alone, private or public: its list narrows what its person
// sees further. One that lists none is covered as a full member's is, for the projects that are
// not private. A results token's credential is covered for its one project alone, as a restricted
// member's that lists that project is. A browser lists nothing and is its person, so it is covered
// everywhere.
//
// It decides projects only. A write of the whole deployment is no project's, and a later slice
// decides what a credential that lists projects may write of it: a list decides which private
// projects a full member's credential reads, and a write of the whole deployment stays a person's or
// an unlisted credential's.
//
// VisibleProjectsSQL is its SQL twin for reads, which TestTheListRuleIsOneInGoAndSQL holds equal to
// it over every combination. It decides no write: Sees does, which asks it.
func CredentialCovers(cred Credential, project string, private bool) bool {
	if cred.Browser {
		return true
	}
	listed := slices.Contains(cred.Listed, project)
	if cred.Restricted && len(cred.Listed) > 0 {
		return listed
	}
	return !private || listed
}

// Sees reports whether the credential sees project, which is private or not: the projects its list
// covers (CredentialCovers) that its person sees. A browser sees what its person sees. A credential
// of no person has no person's limit: it sees what its list covers, every public project and the
// private projects it lists (R3).
//
// It is the one rule of a write too. Each check in internal/dispatch/api asks it of the project that
// the write names, in its path or its body, with that project's visibility, which the check reads in
// the statement or the transaction that reads the project, before the write: a project that turns
// private after the request's viewer was read is then judged by the list. A project it does not see
// gets the answer of a project or an issue that does not exist. The project check of a retraction
// asks it once more, for the check's issue, before any other layer reads the request (api's
// secondProjectResolverFor), and a status change asks it once more for the issue it names, under its
// planner's owner locks (api's planStatusChangeUnderLocks). An answer leaves out each issue it does
// not see: the issues of a 409 PARENT_STATUS_CONFLICT (api's seenConflictIssues) and the children of
// a 409 FOREIGN_CHILD_OPEN.
func (c Credential) Sees(project string, private bool) bool {
	if c.Person && !slices.Contains(c.PersonSees, project) {
		return false
	}
	return CredentialCovers(c, project, private)
}
