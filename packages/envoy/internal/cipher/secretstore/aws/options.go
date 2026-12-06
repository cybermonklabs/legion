package aws

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// Options are the collaborators the AWS writer reaches AWS through, a secretstore.StoreOptions
// keyed "aws". Each field left unset is the production default.
type Options struct {
	// Clients loads the sign-in the command's environment gives, pinned to region, and answers the
	// Secrets Manager and STS clients over it and the credential sources the SDK resolved it from;
	// unset, loadClients, the AWS SDK's own loading.
	Clients func(ctx context.Context, region string) (WriterAPI, STSAPI, []aws.CredentialSource, error)
}

// StoreID is the AWS store's ID (Backend.ID).
func (Options) StoreID() string { return Backend{}.ID() }

// WithDefaults is o with each unset field its production default: the zero Options, main's, reach
// the AWS SDK's own loading (loadClients).
func (o Options) WithDefaults() Options {
	if o.Clients == nil {
		o.Clients = loadClients
	}
	return o
}
