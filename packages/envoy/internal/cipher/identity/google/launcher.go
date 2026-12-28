package google

import (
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

func machineHost(identity Identity) string {
	if identity.Compute.Whole() {
		return identity.Compute.Project + "/" + identity.Compute.Zone + "/" + identity.Compute.Instance
	}
	return identity.Account
}
