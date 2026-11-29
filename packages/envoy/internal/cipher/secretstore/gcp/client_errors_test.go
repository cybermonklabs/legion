package gcp_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
)

// cliStore is the store over client as the GCP writer builds it, worded for the agent-secrets CLI.
func cliStore(client gcp.Store) gcp.Store {
	client.Words = secretstore.ClientWords{}
	return client
}

// TestClientWordsAnswerTheClientsFailure: a store with the CLI's words (secretstore.ClientWords)
// answers each failure of its client as the client returned it, never reduced to the status code,
// and a not-found one still matches ErrNotFound printing as the client did; the broker's store
// keeps the code alone (the control).
func TestClientWordsAnswerTheClientsFailure(t *testing.T) {
	ctx := context.Background()
	fake := gcptest.NewFake(nil)
	fake.FailList = status.Error(codes.PermissionDenied, "the fake refuses ListSecrets")
	client := gcptest.Start(t, fake)
	broker := gcp.New(client, fakeKey)
	worded := cliStore(broker)

	_, err := worded.List(ctx, fakePrefix, secretstore.ReadOptions{})
	if err == nil || status.Code(err) != codes.PermissionDenied || err.Error() == codes.PermissionDenied.String() {
		t.Errorf("List with the CLI's words = %v, want the client's PermissionDenied as it returned it", err)
	}
	if _, err := broker.List(ctx, fakePrefix, secretstore.ReadOptions{}); err == nil || err.Error() != "list secrets under "+fakePrefix+": "+codes.PermissionDenied.String() {
		t.Errorf("List with the broker's words = %v, want the store's prefix and the code alone", err)
	}

	missing := fakePrefix + "no-such-key"
	_, err = worded.Describe(ctx, missing, secretstore.ReadOptions{})
	if !errors.Is(err, secretstore.ErrNotFound) || status.Code(errors.Unwrap(err)) != codes.NotFound {
		t.Errorf("Describe of a missing secret with the CLI's words = %v, want ErrNotFound printing the client's NotFound", err)
	}
	if _, err := broker.Describe(ctx, missing, secretstore.ReadOptions{}); err != secretstore.ErrNotFound {
		t.Errorf("Describe of a missing secret with the broker's words = %v, want ErrNotFound itself", err)
	}
	if _, err := worded.Read(ctx, missing, secretstore.ReadOptions{}); !errors.Is(err, secretstore.ErrNotFound) || status.Code(errors.Unwrap(err)) != codes.NotFound {
		t.Errorf("Read of a missing secret with the CLI's words = %v, want ErrNotFound printing the client's NotFound", err)
	}
}

// TestTheCLIsWordsChangeNoAnswerOfRead: the broker's store and the CLI's read by one path, so for
// every kind of secret Read answers the same with either wording - the value, ErrNotFound or
// ErrValueNotText - a secret scheduled for deletion and a latest version disabled or destroyed
// among them, and the CLI's words differ only in how a failure prints: a listing's failure on one
// secret names it (SecretFailure), and a value that is not UTF-8 reads in the CLI's words.
func TestTheCLIsWordsChangeNoAnswerOfRead(t *testing.T) {
	ctx := context.Background()
	enabled := secretmanagerpb.SecretVersion_ENABLED
	secrets := map[string]gcptest.Stored{
		fakePrefix + "live-key":      {State: enabled, Value: []byte("v1")},
		fakePrefix + "deleted-key":   {Expires: time.Now().Add(time.Hour), State: enabled, Value: []byte("v1")},
		fakePrefix + "disabled-key":  {State: secretmanagerpb.SecretVersion_DISABLED, Value: []byte("v1")},
		fakePrefix + "destroyed-key": {State: secretmanagerpb.SecretVersion_DESTROYED},
		fakePrefix + "empty-key":     {NoVersion: true},
		fakePrefix + "binary-key":    {State: enabled, Value: []byte{0xff, 0xfe}},
	}
	fake := gcptest.NewFake(secrets)
	client := gcptest.Start(t, fake)
	broker := gcp.New(client, fakeKey)
	worded := cliStore(gcp.New(client, fakeKey))
	answer := func(value string, err error) string {
		switch {
		case err == nil:
			return "value " + value
		case errors.Is(err, secretstore.ErrNotFound):
			return "not found"
		case errors.Is(err, secretstore.ErrValueNotText):
			return "not text"
		default:
			return "failed"
		}
	}
	for _, id := range append(slices.Sorted(maps.Keys(secrets)), fakePrefix+"no-such-key") {
		brokerAnswer, cliAnswer := answer(broker.Read(ctx, id, secretstore.ReadOptions{})), answer(worded.Read(ctx, id, secretstore.ReadOptions{}))
		if brokerAnswer != cliAnswer {
			t.Errorf("Read %s: the broker's store answers %s and the CLI's %s, want the same", id, brokerAnswer, cliAnswer)
		}
	}
	if got := answer(broker.Read(ctx, fakePrefix+"deleted-key", secretstore.ReadOptions{})); got != "not found" {
		t.Errorf("control: Read of a secret scheduled for deletion = %s, want not found", got)
	}
	// A read that asks for a secret scheduled for deletion (the CLI's retag; the broker never
	// does) answers its value, with either wording, and leaves the broker's next read refusing it.
	for _, store := range []gcp.Store{broker, worded} {
		if got := answer(store.Read(ctx, fakePrefix+"deleted-key", secretstore.ReadOptions{IncludeDeleted: true})); got != "value v1" {
			t.Errorf("Read with IncludeDeleted of a secret scheduled for deletion = %s, want its value", got)
		}
	}
	if got := answer(broker.Read(ctx, fakePrefix+"deleted-key", secretstore.ReadOptions{})); got != "not found" {
		t.Errorf("Read of a secret scheduled for deletion after an IncludeDeleted read = %s, want not found still", got)
	}

	held := fakePrefix + "held-key"
	denied := gcptest.NewFake(map[string]gcptest.Stored{held: {DenyVersion: true, State: enabled, Value: []byte("v1")}})
	deniedBroker := gcp.New(gcptest.Start(t, denied), fakeKey)
	var one secretstore.SecretFailure
	if _, err := cliStore(deniedBroker).List(ctx, fakePrefix+"held", secretstore.ReadOptions{}); !errors.As(err, &one) || one.ID != held || status.Code(err) != codes.PermissionDenied {
		t.Errorf("List with the CLI's words = %v, want a SecretFailure naming %s with the client's PermissionDenied", err, held)
	}
	if _, err := deniedBroker.List(ctx, fakePrefix+"held", secretstore.ReadOptions{}); errors.As(err, &one) {
		t.Errorf("List with the broker's words = %v, want no SecretFailure", err)
	}
	if _, err := worded.Read(ctx, fakePrefix+"binary-key", secretstore.ReadOptions{}); err == nil || err.Error() != "its value is not a non-empty UTF-8 string" {
		t.Errorf("Read of a value that is not UTF-8 with the CLI's words = %v, want the CLI's words", err)
	}
}
