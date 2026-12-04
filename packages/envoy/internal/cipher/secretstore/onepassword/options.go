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
	// Read, when set, is what every value read of the writer goes through: it is handed the read
	// and answers in its place, so a test can count value reads or refuse them. A 1Password item's
	// value comes with the item's read, so a value read is no call of its own. It has no
	// production default: unset, a read goes straight to the store.
	Read func(ctx context.Context, source string, read func(ctx context.Context, source string) (string, error)) (string, error)
}

// StoreID is the 1Password store's ID, Backend.ID.
func (Options) StoreID() string { return Backend{}.ID() }

// WithDefaults is o with every unset collaborator its production default, the one main passes no
// options for. Read has no default and stays nil.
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
