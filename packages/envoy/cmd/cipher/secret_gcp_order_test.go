// packages/envoy/cmd/cipher/secret_gcp_order_test.go
//
// A store command signed in by the metadata server through Google's own token and email reads
// (gcptest.StartPartialMetadataServer), with no other source present: the line the command prints
// and its exit code. Which source of R1's order signs a call, and the words of each source's
// refusal, are the GCP writer's, and its own package tests them
// (internal/cipher/secretstore/gcp/signin_sources_test.go).
package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
)

// TestGCPSecretMetadataSourceIsPresentWhenItYieldsAToken: with no other source, a metadata server
// that yields a token, though it never answers the email read, signs the command in: it exits 0,
// and its using line names the machine's identity generically (R2). A Google metadata server that
// answers the token read with an error stops the command, which exits 1.
func TestGCPSecretMetadataSourceIsPresentWhenItYieldsAToken(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at secret_gcp_order_test.go:40); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	for _, row := range []struct {
		name         string
		token, email gcptest.MetadataAnswer
		code         int
		says         string
	}{
		{"mints a token, never answers the email read", gcptest.AnswerGoogle, gcptest.AnswerHeld, 0,
			"using the metadata server: this machine's or this pod's identity\n"},
		{"answers the token read with an error", gcptest.AnswerGoogleFault, gcptest.AnswerGoogle, 1, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			stores := newTestStores(t)
			gcptest.UseMetadataServer(&stores.gcp)
			gcptest.UseFake(t, &stores.gcp, fake)
			gcptest.HoldScratchTest(fake)
			gcptest.UseGcloudConfigurations(t, &stores.gcp, "", nil)
			t.Setenv("PATH", t.TempDir())
			gcptest.StartPartialMetadataServer(t, row.token, row.email)
			startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
			_, stderr, code := runSecretOn(t, stores, "show", "SCRATCH_TEST")
			if code != row.code || !strings.Contains(stderr, row.says) {
				t.Fatalf("exit %d, stderr %q; want %d saying %q", code, stderr, row.code, row.says)
			}
		})
	}
}
