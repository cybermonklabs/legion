package daemon

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestComposedWorkflowsOutsideJob(t *testing.T) {
	t.Parallel()
	pick := os.Getenv("LEGION_E2E_COMPOSED_JOB")
	if pick == "" {
		t.Skip("the cluster Job selects the composed workflow cases")
	}
	artifacts, nats := os.Getenv("LEGION_GO_JOB_ARTIFACTS"), os.Getenv("JOB_NATS_SERVER")
	if artifacts == "" || nats == "" || os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("the composed Job requires the runner's artifacts, PostgreSQL and staged NATS executable")
	}
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts/e2e/composed-workflows.sh")); err != nil {
		t.Fatal(err)
	}
	install := exec.CommandContext(t.Context(), "bun", "install", "--frozen-lockfile", "--ignore-scripts")
	install.Dir = root
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install the checkout's Bun dependencies: %v\n%s", err, out)
	}
	evidence := filepath.Join(artifacts, "composed-workflows-"+pick)
	var command *exec.Cmd
	var probe string
	tags := "e2e"
	switch pick {
	case "red":
		probe = "TestComposedWorkflowsOutsideRed"
	case "child-wait-open":
		probe = "TestComposedWorkflowOpenChildLive"
	case "native-joined-tester-first":
		probe = "TestNativeJoinedOutageTesterFirst"
		tags = "e2e,testhooks"
	case "native-joined-reviewer-first":
		probe = "TestNativeJoinedOutageReviewerFirst"
		tags = "e2e,testhooks"
	case "native-joined-j-only":
		probe = "TestNativeJoinedOutageRejectsUnattestedTarget"
		tags = "e2e,testhooks"
	}
	if probe != "" {
		natsURL := os.Getenv("LEGION_TEST_NATS_URL")
		if natsURL == "" {
			t.Fatal("the Job did not start its NATS server for the tagged probes")
		}
		if err := os.MkdirAll(evidence, 0o755); err != nil {
			t.Fatal(err)
		}
		command = exec.CommandContext(t.Context(), "go", "-C", "packages/daemon", "test", "-tags", tags, "-v", "-count=1",
			"-run", "^"+probe+"$", "./internal/daemon")
		command.Env = append(os.Environ(), "LEGION_E2E_REPO_ROOT="+root, "LEGION_E2E_NATS_URL="+natsURL, "LEGION_E2E_COMPOSED_EVIDENCE="+evidence)
	} else {
		args := []string{"scripts/e2e/composed-workflows.sh", "--cases", pick, "--evidence-dir", evidence}
		if control := os.Getenv("LEGION_E2E_COMPOSED_JOB_CONTROL"); control != "" {
			args = append(args, "--control", control)
		}
		command = exec.CommandContext(t.Context(), "bash", args...)
		command.Env = append(os.Environ(), "LEGION_E2E_NATS_BIN="+nats)
	}
	command.Dir = root
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("composed workflow %s: %v\n%s", pick, err, out)
	} else {
		if probe != "" && !bytes.Contains(out, []byte("\n--- PASS: "+probe+" (")) {
			t.Fatalf("composed workflow %s reported no pass for %s\n%s", pick, probe, out)
		}
		t.Logf("%s", out)
	}
}
