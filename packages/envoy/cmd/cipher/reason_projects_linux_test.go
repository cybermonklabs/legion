// packages/envoy/cmd/cipher/reason_projects_linux_test.go
//go:build linux

// Round 4's B9 on cybermonklabs/legion#4135 through the CLI: the real agent-secrets, a real helper
// and a real broker (ciphertest.NewRig), as machine_linux_test.go drives them. Linux-only for the
// real helper's pidfd pinning.
package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARequestWhoseReasonNamesMoreThanSixteenProjectsIsRefusedAtTheCLI: on a broker that holds a
// project-access client, `agent-secrets request` with a reason naming the issue keys of 17
// projects exits 1 with the broker's refusal, which names the bound, and writes nothing; the same
// request naming 16 is granted at once. A broker with no such client takes either
// (requests.TestABrokerWithNoProjectAccessTakesAReasonNamingAnyNumberOfProjects).
func TestARequestWhoseReasonNamesMoreThanSixteenProjectsIsRefusedAtTheCLI(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewServer(t, nil, nil)
	// The helper writes an operator file of its own (serveRealHelperWith), so the rig's operator
	// file, approval page and listener token go unused.
	rig := ciphertest.NewRig(t, ciphertest.WithDispatchAccess(dispatch.URL, dispatch.Account, nil), ciphertest.WithAPIOnly())
	binary := buildAgentSecrets(t)
	h := serveLoginHelper(t, rig.URL, rig.Operator, 5*time.Second, nil)
	if code, exit, stderr := machineLoginAround(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("machine login (code %s): exit %d, stderr %q", code, exit, stderr)
	}
	boxKey, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&boxKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	enrolled, err := helper.CallContext(testwait.Context(t), h.sock, helper.Request{Op: "enroll-session-key", RuntimeID: "reason-box-" + t.Name(), Thumbprint: thumbprint})
	if err != nil || !enrolled.OK {
		t.Fatalf("enroll-session-key: %+v %v", enrolled, err)
	}
	keyDir := writeKeyDir(t, boxKey, enrolled.EnrollmentID)
	reason := func(projects int) string {
		keys := make([]string, projects)
		for i := range keys {
			keys[i] = fmt.Sprintf("P%02d-1", i)
		}
		return strings.Join(keys, " ")
	}

	stdout, stderr, exit := runAgentSecrets(t, binary, rig.URL, keyDir, nil, "request", "TEST_AUTO_SECRET", "--json", "--reason", reason(record.MaxReasonProjects+1))
	if want := fmt.Sprintf("a request may name at most %d (REQUEST_INVALID)", record.MaxReasonProjects); exit != 1 || !strings.Contains(stderr, want) {
		t.Fatalf("request with a reason naming %d projects: exit %d, stdout %q, stderr %q; want exit 1 and %q", record.MaxReasonProjects+1, exit, stdout, stderr, want)
	}
	t.Logf("the refusal: %s", strings.TrimSpace(stderr))

	stdout, stderr, exit = runAgentSecrets(t, binary, rig.URL, keyDir, nil, "request", "TEST_AUTO_SECRET", "--json", "--reason", reason(record.MaxReasonProjects))
	var granted RequestResult
	if err := json.Unmarshal([]byte(stdout), &granted); exit != 0 || err != nil || granted.State != "granted" {
		t.Fatalf("request with a reason naming %d projects: exit %d, stdout %q, stderr %q; want it granted at once", record.MaxReasonProjects, exit, stdout, stderr)
	}
}
