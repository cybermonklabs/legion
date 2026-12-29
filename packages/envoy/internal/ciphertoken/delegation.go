package ciphertoken

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func delegatedToken(answer Introspection) bool {
	if answer.Subject != answer.Session || !exchange.ValidSession(answer.Session) ||
		answer.Scope != "" || answer.AsOf != "" || answer.CI != nil || answer.SignIn != "" ||
		(answer.Person == "") == (answer.Service == "") || len(answer.Projects) != 1 ||
		answer.Act == nil || answer.Act.ClientID != "" || answer.Act.Act != nil {
		return false
	}
	project, daemon := strings.CutPrefix(answer.Act.Subject, oauthwire.LegionDaemonSessionPrefix)
	return daemon && project == answer.Projects[0]
}
