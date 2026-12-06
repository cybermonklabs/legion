package aws

import (
	"context"
	"reflect"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// TestTheZeroOptionsReachTheSDKsOwnLoading: main passes no options, and its writer must load its
// clients through the AWS SDK's own loading (loadClients), so the zero Options' defaults are that
// function itself. Control: options a test arms keep what it set.
func TestTheZeroOptionsReachTheSDKsOwnLoading(t *testing.T) {
	t.Parallel()
	if got, want := reflect.ValueOf(Options{}.WithDefaults().Clients).Pointer(), reflect.ValueOf(loadClients).Pointer(); got != want {
		t.Fatal("the zero Options' Clients is not loadClients, the SDK's own loading")
	}
	armed := Options{Clients: fakeClients}
	if reflect.ValueOf(armed.WithDefaults().Clients).Pointer() != reflect.ValueOf(fakeClients).Pointer() {
		t.Fatal("control: WithDefaults replaced the Clients a test armed")
	}
}

// fakeClients stands for a test's fake.
func fakeClients(context.Context, string) (WriterAPI, STSAPI, []aws.CredentialSource, error) {
	return nil, nil, nil, nil
}
