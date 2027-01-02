package singlenode

import (
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

type hubKeys struct{ login, issuer, xkey, stores string }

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

func (k hubKeys) text() string {
	return "user=" + k.login + ",issuer=" + k.issuer + ",xkey=" + k.xkey + "\n"
}
