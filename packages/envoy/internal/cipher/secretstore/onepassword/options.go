package onepassword

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

type Options struct {
	SDKClient func(ctx context.Context, token, vault string) (Client, error)
	OpClient  func(vault string, run secretstore.RunChild) Client
	Whoami    func(ctx context.Context, run secretstore.RunChild, deadline secretstore.CallDeadline) (OpAccount, error)
}

func (Options) StoreID() string { return Backend{}.ID() }

func (o Options) WithDefaults() Options {
	if o.SDKClient == nil {
		o.SDKClient = NewSDKClient
	}
	if o.OpClient == nil {
		o.OpClient = NewOpClient
	}
	if o.Whoami == nil {
		o.Whoami = opWhoami
	}
	return o
}
