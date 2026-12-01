package onepasswordtest

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
)

// Use fills o with client as every sign-in's client and account as whom op is signed in as, and
// clears the two variables that choose a sign-in, so the test decides which arm runs: with
// OP_SERVICE_ACCOUNT_TOKEN set the writer takes the SDK's, and without it op's. It answers
// started, which counts the SDK sign-ins, so a test can show a form started no SDK.
func Use(t *testing.T, o *onepassword.Options, client onepassword.Client, account onepassword.OpAccount) (started *int) {
	t.Helper()
	t.Setenv("OP_SERVICE_ACCOUNT_TOKEN", "")
	t.Setenv("OP_ACCOUNT", "")
	count := 0
	o.SDKClient = func(context.Context, string, string) (onepassword.Client, error) {
		count++
		return client, nil
	}
	o.OpClient = func(string, secretstore.RunChild) onepassword.Client { return client }
	o.Whoami = func(context.Context, secretstore.RunChild, secretstore.CallDeadline) (onepassword.OpAccount, error) {
		return account, nil
	}
	return &count
}

// Failing are options whose every collaborator fails tb on first use, as a test's defaults: a
// writer a test opens without arming a fake reaches no 1Password, and the test says which
// collaborator was reached.
func Failing(tb testing.TB) onepassword.Options {
	fail := func(what string) error {
		tb.Errorf("a 1Password writer used %s from options the test did not arm (onepasswordtest.Failing): no fake arrived", what)
		return errUnarmed
	}
	return onepassword.Options{
		SDKClient: func(context.Context, string, string) (onepassword.Client, error) { return nil, fail("SDKClient") },
		OpClient: func(string, secretstore.RunChild) onepassword.Client {
			_ = fail("OpClient")
			return failingClient{tb}
		},
		Whoami: func(context.Context, secretstore.RunChild, secretstore.CallDeadline) (onepassword.OpAccount, error) {
			return onepassword.OpAccount{}, fail("Whoami")
		},
	}
}

// errUnarmed is the failure of a collaborator Failing stands in for.
var errUnarmed = errors.New("the test armed no fake for this 1Password collaborator")

// failingClient is the client Failing's OpClient answers: every call fails the test, since a
// writer opened with no fake must reach no vault.
type failingClient struct{ tb testing.TB }

func (c failingClient) fail(call string) error {
	c.tb.Errorf("a 1Password writer called %s on a client the test did not arm (onepasswordtest.Failing)", call)
	return errUnarmed
}

func (c failingClient) List(context.Context) ([]onepassword.Overview, error) {
	return nil, c.fail("List")
}

func (c failingClient) Get(ctx context.Context, ids ...string) ([]onepassword.Item, error) {
	return nil, c.fail("Get")
}

func (c failingClient) Create(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	return onepassword.Item{}, c.fail("Create")
}

func (c failingClient) Put(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	return onepassword.Item{}, c.fail("Put")
}

func (c failingClient) PutTags(context.Context, onepassword.Item, map[string]string, []string) (onepassword.Item, error) {
	return onepassword.Item{}, c.fail("PutTags")
}

func (c failingClient) Archive(ctx context.Context, id string) error { return c.fail("Archive") }
