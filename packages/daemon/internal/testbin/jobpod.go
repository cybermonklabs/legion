package testbin

import (
	"os"
	"path/filepath"
	"testing"
)

// JobPodPath is the PATH of the environment RequireJobPod returns.
const JobPodPath = "/usr/bin:/bin"

// RequireJobPod fails the test unless it runs in a build Job's pod, and returns the from-scratch
// environment for a child the test starts there: a fresh HOME and TMPDIR under t.TempDir() and
// PATH=/usr/bin:/bin. It reads the parent's environment first and then builds the child's, which
// carries nothing of the parent's, so assign the returned list to the child (exec.Cmd.Env) whole.
//
// A build Job's pod has KUBERNETES_SERVICE_HOST, which Kubernetes sets in every container, and no
// OMP_SESSION_ID, which an agent's session sets: an installed executable runs here only in a Job.
func RequireJobPod(t testing.TB) []string {
	t.Helper()
	if os.Getenv("KUBERNETES_SERVICE_HOST") == "" {
		t.Fatal("KUBERNETES_SERVICE_HOST is unset or empty, so this is no build Job's pod: an installed executable runs only there")
	}
	if session, ok := os.LookupEnv("OMP_SESSION_ID"); ok {
		t.Fatalf("OMP_SESSION_ID is set (%q), so this runs in an agent's session: an installed executable runs only in a build Job's pod", session)
	}
	home := filepath.Join(t.TempDir(), "home")
	tmp := filepath.Join(t.TempDir(), "tmp")
	for _, dir := range []string{home, tmp} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("make the child's own directory %s: %v", dir, err)
		}
	}
	return []string{"HOME=" + home, "TMPDIR=" + tmp, "PATH=" + JobPodPath}
}
