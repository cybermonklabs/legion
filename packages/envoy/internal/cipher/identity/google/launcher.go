package google

import (
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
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
// <project>/<zone>/<instance>, which MachineHostProject reads back, and the Google account of a
// credential that proves no VM.
func machineHost(identity Identity) string {
	if identity.Compute.Whole() {
		return identity.Compute.Project + "/" + identity.Compute.Zone + "/" + identity.Compute.Instance
	}
	return identity.Account
}

// MachineHostProject is the Cloud project of a host machineHost wrote for a VM, and false for
// every other host: an account, a host of another shape, and one whose project, zone or instance
// is empty. The broker names a VM's Google account slug after that project
// (secrets.GoogleSessionVMAccountPrefix), so a host this cannot read is a session the Google
// session policy serves nothing.
func MachineHostProject(host string) (project string, ok bool) {
	parts := strings.Split(host, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", false
	}
	return parts[0], true
}
