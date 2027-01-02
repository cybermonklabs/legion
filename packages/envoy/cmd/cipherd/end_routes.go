package main

import (
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
)

func endRoutes(cfg config.NATSCallout, identities identityboot.Settings, login *natslogin.Database) api.NATSEnds {
	return api.NATSEnds{
		Store: ends.Store{Pool: login.Pool, Schema: login.Schema}, On: cfg.ServerNames != nil,
		Account: func(text string) (identity.Account, bool, error) {
			account, err := identities.ParseNATSAccount("account", text, text)
			return account, identityboot.IsPodKind(account.Kind), err
		},
	}
}
