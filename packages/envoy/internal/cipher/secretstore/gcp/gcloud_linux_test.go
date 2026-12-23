//go:build linux && (amd64 || arm64)

package gcp_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/shellword"
)

const gcloudHeldDeadline = time.Hour

const runWaitDelay = 100 * time.Millisecond

type firedDeadline struct {
	done chan struct{}
	once sync.Once
}

func newFiredDeadline(t *testing.T) *firedDeadline {
	d := &firedDeadline{done: make(chan struct{})}
	t.Cleanup(d.fire)
	return d
}

func (d *firedDeadline) Deadline() (time.Time, bool) { return time.Time{}, false }
func (d *firedDeadline) Done() <-chan struct{}       { return d.done }
func (d *firedDeadline) Value(any) any               { return nil }
func (d *firedDeadline) fire()                       { d.once.Do(func() { close(d.done) }) }

func (d *firedDeadline) Err() error {
	select {
	case <-d.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.GcloudStubIn's t.Setenv); it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (gcptest.GcloudChild.CallEnds).
func TestGcloudTokenRefreshAtItsDeadlineKillsGcloudsChild(t *testing.T) {
	gcloud, child := gcptest.GcloudStubIn(t, t.TempDir(), "wait")
	deadline := newFiredDeadline(t)
	expired := &oauth2.Token{AccessToken: "old", TokenType: "Bearer", Expiry: time.Now().Add(-time.Minute)}
	source := oauth2.ReuseTokenSource(expired, gcp.GcloudTokenForTest(deadline, gcloud, gcptest.Run, secretstore.CallDeadline(gcloudHeldDeadline), "ada@example.com"))
	err := child.CallEnds(t, "the refresh of an expired token", 0, deadline.fire, func() error {
		_, err := source.Token()
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "ada@example.com") || !strings.Contains(err.Error(), "did not answer within 3600s") {
		t.Fatalf("Token() = %v; want a failure naming the account and the deadline", err)
	}
	child.RequireGone(t)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.GcloudStubIn's t.Setenv); it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (gcptest.GcloudChild.CallEnds).
func TestGcloudLoginListAtItsDeadlineKillsGcloudsChild(t *testing.T) {
	gcloud, child := gcptest.GcloudStubIn(t, t.TempDir(), "wait")
	deadline := newFiredDeadline(t)
	err := child.CallEnds(t, "`gcloud auth list`", 0, deadline.fire, func() error {
		return gcp.GcloudLoginsForTest(deadline, gcloud, gcptest.Run, secretstore.CallDeadline(gcloudHeldDeadline))
	})
	if err == nil || !strings.Contains(err.Error(), "`gcloud auth list` did not answer within 3600s") {
		t.Fatalf("gcloudLogins() = %v; want a failure naming the deadline", err)
	}
	child.RequireGone(t)
}

// TestGcloudThatExitsLeavingAChildTakesTheChildWithIt: a gcloud that exits by itself and leaves
// a child holding its output, which the runner's bounded wait for output (runWaitDelay, set on the
// row's runner, which gcptest.Run keeps) stops the wait for but does not kill, has that child
// killed once the runner has waited for gcloud, whatever the call's outcome. The stub exits once
// the test, having seen the child running, writes its go-ahead file (CallEnds).
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.GcloudStubIn's t.Setenv); it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (gcptest.GcloudChild.CallEnds).
func TestGcloudThatExitsLeavingAChildTakesTheChildWithIt(t *testing.T) {
	dir := t.TempDir()
	goAhead := filepath.Join(dir, "go")
	wait := "while [ ! -e " + shellword.Word(goAhead) + " ]; do kill -0 " + strconv.Itoa(os.Getpid()) + " 2>/dev/null || exit 1; sleep 0.01; done\nexit 0"
	gcloud, child := gcptest.GcloudStubIn(t, dir, wait)
	release := func() {
		if err := os.WriteFile(goAhead, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(cmd *exec.Cmd) error {
		cmd.WaitDelay = runWaitDelay
		return gcptest.Run(cmd)
	}
	_ = child.CallEnds(t, "a gcloud that exited leaving its child", runWaitDelay, release, func() error {
		return gcp.RunGcloudForTest(context.Background(), gcloud, run, "auth", "list", "--format=json")
	})
	child.RequireGone(t)
}

// TestGcloudSettingsReadAtItsDeadlineKillsGcloudsChild: `gcloud config list`
// (readGcloudSettings) runs under its own deadline (gcp.Options.GcloudSettingsDeadline), so a gcloud that never answers ends
// at that deadline as a failed read, and the child that held gcloud's output is gone with it, not
// left running. The test fires the deadline once it has seen the child running (CallEnds); the
// timer's own expiry is TestGcloudSettingsReadIsBestEffort's.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.GcloudStubIn's t.Setenv); it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (gcptest.GcloudChild.CallEnds).
func TestGcloudSettingsReadAtItsDeadlineKillsGcloudsChild(t *testing.T) {
	gcloud, child := gcptest.GcloudStubIn(t, t.TempDir(), "wait")
	deadline := newFiredDeadline(t)
	err := child.CallEnds(t, "`gcloud config list`", 0, deadline.fire, func() error {
		return gcp.GcloudSettingsForTest(deadline, gcloud, gcptest.Run, gcloudHeldDeadline)
	})
	if err == nil || !strings.Contains(err.Error(), "`gcloud config list` failed") {
		t.Fatalf("readGcloudSettings() = %v; want the read failed", err)
	}
	child.RequireGone(t)
}
