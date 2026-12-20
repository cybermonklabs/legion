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
	// unset, loadClients, the AWS SDK's own loading, or loadClientsWith CredentialsEndpointRetryer
	// where that is set.
	Clients func(ctx context.Context, region string) (WriterAPI, STSAPI, []aws.CredentialSource, error)

	// CredentialsEndpointRetryer answers the retryer of the AWS SDK's container-credentials
	// endpoint client, the one that asks the address AWS_CONTAINER_CREDENTIALS_FULL_URI or
	// AWS_CONTAINER_CREDENTIALS_RELATIVE_URI names for the sign-in, a profile's
	// credential_source = EcsContainer among them (sdkLoadOptions). It reaches no other client, and
	// it is read only where Clients is unset. Unset, that client keeps the SDK's own retryer: 3
	// attempts, a jittered backoff between them, and a 429 answer retried.
	CredentialsEndpointRetryer func() aws.Retryer
}

// StoreID is the AWS store's ID (Backend.ID).
func (Options) StoreID() string { return Backend{}.ID() }

// WithDefaults is o with each unset field its production default: the zero Options, main's, reach
// the AWS SDK's own loading (loadClients). Where o sets CredentialsEndpointRetryer and no Clients,
// Clients is that loading with that retryer (loadClientsWith).
func (o Options) WithDefaults() Options {
	if o.Clients == nil {
		if r := o.CredentialsEndpointRetryer; r != nil {
			o.Clients = func(ctx context.Context, region string) (WriterAPI, STSAPI, []aws.CredentialSource, error) {
				return loadClientsWith(ctx, region, r)
			}
		} else {
			o.Clients = loadClients
		}
	}
	return o
}
