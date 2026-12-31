//go:build testhooks

package testserver

import (
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func (rig *PrivateDocumentRig) SayToken(token, person string, projects ...string) string {
	return rig.SayTokenValidFor(0, token, person, projects...)
}

func (rig *PrivateDocumentRig) SayTokenValidFor(validFor time.Duration, token, person string, projects ...string) string {
	answer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	if len(projects) > 0 {
		answer = apitest.LiveNamedToken(rig.Caller.Jkt)
		answer.Projects = projects
	}
	if validFor != 0 {
		answer.ValidFor = new(int64(validFor / time.Second))
	}
	answer.Session, answer.Person = "ses_"+strings.ReplaceAll(token, "-", ""), person
	rig.Broker.Says(token, answer)
	return token
}
