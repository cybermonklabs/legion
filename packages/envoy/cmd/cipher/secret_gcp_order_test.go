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
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestGCPSecretMetadataSourceIsPresentWhenItYieldsAToken: with no other source, a metadata server
// that yields a token, though it never answers the email read, signs the command in: it exits 0,
// and its using line names the machine's identity generically (R2). A Google metadata server that
// answers the token read with an error stops the command, which exits 1. The email read the server
// holds ends at the one bound the metadata client arms for it on a fake clock
// (gcptest.UseMetadataServerOn), which the row moves there only once the bound is armed and the
// command has not returned.
func TestGCPSecretMetadataSourceIsPresentWhenItYieldsAToken(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at secret_gcp_order_test.go:55); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
	const (
		// probeWait is the bound of the email read, written here and never read from the code
		// under test, so a changed bound fails the row.
		probeWait = 1500 * time.Millisecond
	)
	start := time.Date(2026, time.November, 28, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name         string
		token, email gcptest.MetadataAnswer
		held         string        // the path of the read the server holds, "" where it holds none
		endsAfter    time.Duration // the bound the code arms for the read the server holds
		code         int
		says         string
	}{
		{"mints a token, never answers the email read", gcptest.AnswerGoogle, gcptest.AnswerHeld, gcptest.MetadataEmailPath, probeWait, 0,
			"using the metadata server: this machine's or this pod's identity\n"},
		{"answers the token read with an error", gcptest.AnswerGoogleFault, gcptest.AnswerGoogle, "", 0, 1, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			stores := newTestStores(t)
			clk := clocktest.New(start)
			gcptest.UseMetadataServerOn(&stores.gcp, clk)
			gcptest.UseFake(t, &stores.gcp, fake)
			gcptest.HoldScratchTest(fake)
			gcptest.UseGcloudConfigurations(t, &stores.gcp, "", nil)
			t.Setenv("PATH", t.TempDir())
			_, holding, release := gcptest.StartPartialMetadataServer(t, row.token, row.email)
			startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
			var stderr string
			var code int
			done := make(chan struct{})
			go func() {
				_, stderr, code = runSecretOn(t, stores, "show", "SCRATCH_TEST")
				close(done)
			}()
			// A row that ends before the command returned lets every held read go, so the command
			// returns before the server, the broker and the settings it reads are taken back.
			t.Cleanup(func() {
				release()
				testwait.Receive(t, "the command to return once the metadata server let its reads go", done)
			})
			if row.held != "" {
				if path := testwait.Receive(t, "the metadata server to hold a read of the command", holding); path != row.held {
					t.Fatalf("the metadata server holds a read of %s, want %s", path, row.held)
				}
				// The code arms a read's bound before it sends the read, so the bound is armed now.
				if armed, want := clk.Armed(), start.Add(row.endsAfter); len(armed) != 1 || !armed[0].Equal(want) {
					t.Fatalf("while the server holds %s the metadata client has armed %v on its clock, want only %s (%s after %s)", row.held, armed, want, row.endsAfter, start)
				}
				select {
				case <-done:
					t.Fatalf("the command returned (exit %d, stderr %q) while the server held %s, before its clock reached the read's bound", code, stderr, row.held)
				default:
				}
				clk.Advance(row.endsAfter)
			}
			testwait.Receive(t, "the command against this metadata server to return", done)
			if code != row.code || !strings.Contains(stderr, row.says) {
				t.Fatalf("exit %d, stderr %q; want %d saying %q", code, stderr, row.code, row.says)
			}
			if armed := clk.Armed(); len(armed) != 0 {
				t.Fatalf("the metadata client left %v armed on its clock after the command returned, want none", armed)
			}
		})
	}
}
