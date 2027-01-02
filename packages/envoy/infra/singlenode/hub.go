package singlenode

import (
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

// hubKeys are the public keys that the hub's file names.
type hubKeys struct{ login, issuer, xkey, stores string }

// authorization is the hub's file of a setup with a sign-in: the login program answers for everybody
// but itself and the step that makes the stores, and no connection gets in without a credential.
func (k hubKeys) authorization() (string, error) {
	level, stores := natslevel.Newest(), natsgrant.Topology()
	return core.Authorization{
		Users: []core.User{
			{
				Name: loginService, NKey: k.login, Kind: core.KindPermissions,
				Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
			},
			{
				Name: storesService, NKey: k.stores, Kind: core.KindPermissions,
				Publish:   &core.Rules{Allow: stores.Publish, Deny: stores.PublishDeny},
				Subscribe: &core.Rules{Allow: stores.Subscribe, Deny: stores.SubscribeDeny},
			},
		},
		Callout:    &core.AuthCallout{Issuer: k.issuer, XKey: k.xkey, ServiceUser: loginService},
		LoginLevel: &level,
	}.Render([]string{"envoy-infra single-node init writes this file at each start of the setup"})
}

// text is ENVOY_LOGIN_HUB_KEYS, with which the login program checks that its seeds are the hub's.
func (k hubKeys) text() string {
	return "user=" + k.login + ",issuer=" + k.issuer + ",xkey=" + k.xkey + "\n"
}
