package access

import "slices"

type Credential struct {
	Listed, PersonSees          []string
	Person, Browser, Restricted bool
}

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

func (c Credential) Sees(project string, private bool) bool {
	if c.Person && !slices.Contains(c.PersonSees, project) {
		return false
	}
	return CredentialCovers(c, project, private)
}
