package aws

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
)

type Options struct {
	Clients func(ctx context.Context, region string) (WriterAPI, STSAPI, []aws.CredentialSource, error)

	CredentialsEndpointRetryer func() aws.Retryer
}

func (Options) StoreID() string { return Backend{}.ID() }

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
