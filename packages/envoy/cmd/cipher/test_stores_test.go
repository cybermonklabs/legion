package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	awsstore "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
)

type testStores struct {
	aws          awsstore.Options
	gcp          gcp.Options
	memory       memory.Options
	onepassword  onepassword.Options
	callDeadline secretstore.CallDeadline
}

func newTestStores(t *testing.T) *testStores {
	return &testStores{aws: awstest.Failing(t), gcp: gcptest.Failing(t), onepassword: onepasswordtest.Failing(t)}
}

func (s *testStores) env() secretstore.WriterOptions {
	return secretstore.WriterOptions{Run: runChild, CallDeadline: s.callDeadline, Stores: []secretstore.StoreOptions{s.aws, s.gcp, s.memory, s.onepassword}}
}
