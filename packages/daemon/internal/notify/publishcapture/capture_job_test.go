package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertest"
)

// TestCaptureKeptPublishFixtures runs only in the named capture Job, not the unit suite.
func TestCaptureKeptPublishFixtures(t *testing.T) {
	pin := os.Getenv("LEGION_CAPTURE_LISTENER_REVISION")
	if pin == "" {
		t.Skip("set LEGION_CAPTURE_LISTENER_REVISION in the off-box capture Job")
	}
	if !regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(pin) {
		t.Fatal("LEGION_CAPTURE_LISTENER_REVISION must be the full tested listener commit")
	}
	artifacts := os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	if artifacts == "" || os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		t.Fatal("the capture needs the Job's artifact directory and scratch broker database")
	}
	// This Job starts from a shallow checkout. Fetch the exact listener object, not a moving ref.
	fetch := exec.CommandContext(t.Context(), "git", "fetch", "--depth=1", "--no-tags", "origin", pin)
	if output, err := fetch.CombinedOutput(); err != nil {
		t.Fatalf("fetch the listener pin %s: %v\n%s", pin, err, output)
	}
	rig := ciphertest.NewRig(t, ciphertest.WithAccessLifetime(2*time.Minute))
	secrets := t.TempDir()
	daemon := filepath.Join(secrets, "daemon-account")
	listener := filepath.Join(secrets, "listener-account")
	if err := os.WriteFile(daemon, []byte(rig.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, "capture-daemon-pod")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(listener, []byte(rig.ListenerToken), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", "../testdata/publish/capture.sh", "--kept", pin)
	cmd.Env = append(os.Environ(),
		"CAPTURE_RUN=job/kept-publish-capture",
		"CAPTURE_OUT="+filepath.Join(artifacts, "publish-kept"),
		"CAPTURE_WORK="+filepath.Join(t.TempDir(), "capture"),
		"CAPTURE_BROKER_URL="+rig.URL,
		"CAPTURE_DAEMON_TOKEN_FILE="+daemon,
		"CAPTURE_LISTENER_TOKEN_FILE="+listener,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("capture with the pinned listener: %v\n%s", err, output)
	} else {
		t.Logf("%s", output)
	}
}
