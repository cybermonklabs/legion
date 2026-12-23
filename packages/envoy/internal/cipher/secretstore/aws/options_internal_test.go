package aws

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	sdkconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/endpointcreds"
)

// TestTheEndpointCredentialRetryerIsTheSDKsOwnUnlessSet: the load options of loadClients, which
// sets no retryer (sdkLoadOptions with none), give the SDK neither options for its
// container-credentials endpoint client nor a retryer, so that client keeps the SDK's own retryer
// and every other client keeps AWS_MAX_ATTEMPTS. Beside TestTheZeroOptionsReachTheSDKsOwnLoading,
// which holds that the zero Options reach loadClients, this holds that loadClients keeps the SDK's
// retryer. Control: with a retryer set, the options give that client, and it alone, the one the
// retryer answers.
// If this test fails because it is brittle, delete it.
func TestTheEndpointCredentialRetryerIsTheSDKsOwnUnlessSet(t *testing.T) {
	t.Parallel()
	const region = "us-east-1"
	loaded := func(endpointRetryer func() aws.Retryer) sdkconfig.LoadOptions {
		var o sdkconfig.LoadOptions
		for _, option := range sdkLoadOptions(region, endpointRetryer) {
			if err := option(&o); err != nil {
				t.Fatal(err)
			}
		}
		if o.Region != region {
			t.Fatalf("the load options pin region %q, want %q: the reading applied none of them", o.Region, region)
		}
		return o
	}
	own := loaded(nil)
	if own.EndpointCredentialOptions != nil {
		t.Error("with no retryer, the load options set the container-credentials endpoint client's options, which may replace the SDK's own retryer")
	}
	if own.Retryer != nil {
		t.Error("with no retryer, the load options set a retryer for every client, which drops AWS_MAX_ATTEMPTS")
	}
	sentinel := retry.NewStandard()
	armed := loaded(func() aws.Retryer { return sentinel })
	if armed.Retryer != nil {
		t.Error("with a retryer, the load options set it for every client, which drops AWS_MAX_ATTEMPTS")
	}
	if armed.EndpointCredentialOptions == nil {
		t.Fatal("control: with a retryer, the load options leave the container-credentials endpoint client's options unset")
	}
	var endpoint endpointcreds.Options
	armed.EndpointCredentialOptions(&endpoint)
	if endpoint.Retryer != sentinel {
		t.Errorf("control: the container-credentials endpoint client's retryer is %T %p, want the one the retryer answers", endpoint.Retryer, endpoint.Retryer)
	}
}
