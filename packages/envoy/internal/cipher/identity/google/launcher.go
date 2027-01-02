package google

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
)

func (p *Provider) LauncherSubject(trade identity.Trade, claims exchange.Claims, thumbprint string) (subject, host string) {
	switch trade.TokenType {
	case SubjectTokenType:
		machine := ReadIdentity(trade.Subject)
		return MachineSubject(machine, thumbprint), machineHost(machine)
	case PersonTokenType:
		return PersonSubject(claims.Person, claims.Actor, thumbprint), machineHost(ReadIdentity(trade.Actor))
	}
	return "", ""
}

// machineHost is the host a launcher credential of this provider records: a VM's
// <project>/<zone>/<instance>, which CloudProject reads back, and the Google account of a
// credential that proves no VM.
func machineHost(identity Identity) string {
	if identity.Compute.Whole() {
		return identity.Compute.Project + "/" + identity.Compute.Zone + "/" + identity.Compute.Instance
	}
	return identity.Account
}

// CloudProject is the project of the VM that LauncherSubject wrote subject and host for. It is empty
// for a host that names no VM, and for a machine whose subject names another project or zone than
// its host. A sign-in's subject names no VM, so there the host alone says which.
func (p *Provider) CloudProject(subject, host string) string {
	parts := strings.Split(host, "/")
	if len(parts) != 3 || slices.Contains(parts, "") {
		return ""
	}
	if !strings.HasPrefix(subject, signInSubjectPrefix) {
		machine, _, _ := strings.Cut(subject, "#")
		if !strings.HasPrefix(machine[strings.LastIndex(machine, "@")+1:], parts[0]+"/"+parts[1]+"/") {
			return ""
		}
	}
	return parts[0]
}
