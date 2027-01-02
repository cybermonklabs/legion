package google

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
)

func MachineSubject(identity Identity, thumbprint string) string {
	name := identity.Account
	if identity.Compute.Whole() {
		name += "@" + identity.Compute.Project + "/" + identity.Compute.Zone + "/" + identity.Compute.InstanceID
	}
	return name + "#" + thumbprint
}

const signInSubjectPrefix = "signin:"

func PersonSubject(person, account, thumbprint string) string {
	return signInSubjectPrefix + person + "|" + account + "#" + thumbprint
}

func (p *Provider) ReadSubject(subject string) (identity.Subject, bool) {
	if rest, signIn := strings.CutPrefix(subject, signInSubjectPrefix); signIn {
		person, box, split := strings.Cut(rest, "|")
		if !split {
			return identity.Subject{}, false
		}
		account, _, keyed := strings.Cut(box, "#")
		if !keyed || person == "" || account == "" {
			return identity.Subject{}, false
		}
		return subjectOf(identity.SubjectSignIn, account), true
	}
	machine, _, keyed := strings.Cut(subject, "#")
	if !keyed {
		return identity.Subject{}, false
	}
	if at := strings.LastIndex(machine, "@"); at > 0 && strings.Contains(machine[at+1:], "/") {
		return subjectOf(identity.SubjectMachine, machine[:at]), true
	}
	if machine == "" {
		return identity.Subject{}, false
	}
	return subjectOf(identity.SubjectMachine, machine), true
}

func subjectOf(kind identity.SubjectKind, account string) identity.Subject {
	return identity.Subject{Kind: kind, Account: identity.Account{Kind: Kind, Address: account}, Principal: Principal(account)}
}
