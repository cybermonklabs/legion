package onepassword

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// Options are the collaborators the 1Password writer reaches 1Password through, a
// secretstore.StoreOptions keyed by this store's ID. Each field left unset is the production
// default, which is what main passes: the SDK signed in with the service account token, the
// person's own op, and op's own account. A test fills the fields with its fakes
// (onepasswordtest.Use), and a test that arms none opens a writer whose every collaborator fails
// its test on first use (onepasswordtest.Failing), rather than reaching 1Password.
type Options struct {
	// SDKClient starts the SDK signed in with a service account token; unset, NewSDKClient.
	SDKClient func(ctx context.Context, token, vault string) (Client, error)
	// OpClient is the client that runs op; unset, NewOpClient.
	OpClient func(vault string, run secretstore.RunChild) Client
	// Whoami reads whom op is signed in as; unset, opWhoami.
	Whoami func(ctx context.Context, run secretstore.RunChild, deadline secretstore.CallDeadline) (OpAccount, error)
}

// StoreID is the 1Password store's ID, Backend.ID.
func (Options) StoreID() string { return Backend{}.ID() }

// WithDefaults is o with every unset collaborator its production default, the one main passes no
// options for.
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
