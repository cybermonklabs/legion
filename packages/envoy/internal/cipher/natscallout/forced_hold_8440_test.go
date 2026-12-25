//go:build unix

package natscallout

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// forcedHoldPast is how far past testwait's give-up forcedHoldAfterClusterStart holds the test.
const forcedHoldPast = 500 * time.Millisecond

// forcedHoldAfterClusterStart is INFRA-8440's forcing of found-rows-2-md line 251, never merged: for
// TestThePrepareOperatorReadsEveryProtectedStream alone, it holds the test once its callout cluster has
// started until forcedHoldPast after testwait's give-up, so the rest of the test runs after the binary's
// time is used, as the cluster start used it in run 20261224T142147Z-3df16c01e422-03b9.
func forcedHoldAfterClusterStart(t *testing.T) {
	if t.Name() != "TestThePrepareOperatorReadsEveryProtectedStream" {
		return
	}
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		_, _ = fmt.Fprintf(os.Stderr, "forced hold 8440: %s: no deadline, so no hold\n", t.Name())
		return
	}
	until := end.Add(forcedHoldPast)
	_, _ = fmt.Fprintf(os.Stderr, "forced hold 8440: %s: the cluster started at %s; holding until %s, %s past the give-up at %s\n",
		t.Name(), time.Now().UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano), forcedHoldPast, end.UTC().Format(time.RFC3339Nano))
	time.Sleep(time.Until(until))
	_, _ = fmt.Fprintf(os.Stderr, "forced hold 8440: %s: released at %s\n", t.Name(), time.Now().UTC().Format(time.RFC3339Nano))
}
