package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	awsstore "github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
)

// testStores are the writer options a test arms its fakes in, one field for each store's own
// options, which the forms it runs open their store with (runSecretOn). Each cloud store's starts
// as its failing options (awstest.Failing, gcptest.Failing), so a store the test armed no fake for
// fails the test on first use instead of reaching its production default, a real cloud.
type testStores struct {
	aws awsstore.Options
	gcp gcp.Options
	// memory is what the memory store's writers show a test; it reaches no network, so its zero
	// value, none, is its default.
	memory memory.Options
	// onepassword is what the 1Password writer reaches 1Password through; a test that opens one
	// without arming it fails on the collaborator the writer reached (onepasswordtest.Failing).
	onepassword onepassword.Options
	// callDeadline bounds each store call of a form run with these options; unset, the default
	// (secretstore.DefaultCallDeadline).
	callDeadline secretstore.CallDeadline
}

// newTestStores are testStores whose every collaborator fails t until the test arms it.
func newTestStores(t *testing.T) *testStores {
	return &testStores{aws: awstest.Failing(t), gcp: gcptest.Failing(t), onepassword: onepasswordtest.Failing(t)}
}

// env is the writer options a form opens its store with: every store's options, the call deadline,
// and runChild, which runs every child a form starts, as main's do.
func (s *testStores) env() secretstore.WriterOptions {
	return secretstore.WriterOptions{Run: runChild, CallDeadline: s.callDeadline, Stores: []secretstore.StoreOptions{s.aws, s.gcp, s.memory, s.onepassword}}
}
