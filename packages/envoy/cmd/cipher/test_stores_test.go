package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	awsstore "github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
)

// testStores are the writer options a test arms its fakes in, one field for each store's own
// options, which the forms it runs open their store with (runSecretOn). Each starts as the store's
// failing options (awstest.Failing, gcptest.Failing), so a store the test armed no fake for fails the test on first
// use instead of reaching its production default, a real cloud.
type testStores struct {
	aws awsstore.Options
	gcp gcp.Options
}

// newTestStores are testStores whose every collaborator fails t until the test arms it.
func newTestStores(t *testing.T) *testStores {
	return &testStores{aws: awstest.Failing(t), gcp: gcptest.Failing(t)}
}

// unarmedStores are testStores whose every collaborator panics, for a form run with no test to
// fail (runSecret).
func unarmedStores() *testStores {
	return &testStores{aws: awstest.Unreachable(), gcp: gcptest.Unreachable()}
}

// env is the secretEnv a form opens its store with: every store's options.
func (s *testStores) env() secretEnv {
	return secretEnv{writers: secretstore.WriterOptions{Stores: []secretstore.StoreOptions{s.aws, s.gcp}}}
}
