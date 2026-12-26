//go:build e2e

// PHASE 1 MEASUREMENT, not the proof. These two tests answer the two questions the transition
// turns on, by running rather than by reading:
//
//   - What exactly does a retained v35.2.2 caller receive at the retired routes: the status, the
//     whole body and every header, and does any byte of it name or lead to the replacement?
//   - Has the released client any call left that starts or restarts a child?
//
// Run them with:
//
//	LEGION_TEST_PG_DSN=... go test -tags e2e -v \
//	  -run 'TestWhatARetainedCallerIsToldAtTheRetiredRoutes|TestWhetherTheReleasedClientCanStartAChildAfterTheRetirement' \
//	  ./internal/api/

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// pointerWords are the words an answer would have to carry for its reader to get anywhere: the
// name of the system that now holds the write, the command that makes it, or any onward
// reference. The scan runs over the whole response, the status line and every header included.
var pointerWords = []string{
	"dispatch", "issue-update", "issue_update", "instead", "removed", "retired", "replaced",
	"legion claims", "escalate", "stop_task", "http://", "https://", "docs/", "see ",
}

func pointersIn(whole string) []string {
	lowered := strings.ToLower(whole)
	var found []string
	for _, word := range pointerWords {
		if strings.Contains(lowered, word) {
			found = append(found, word)
		}
	}
	return found
}

func TestWhatARetainedCallerIsToldAtTheRetiredRoutes(t *testing.T) {
	t.Parallel()
	candidate := httptest.NewServer(NewServer("127.0.0.1", 0, Options{}).Handler)
	t.Cleanup(candidate.Close)

	for _, probe := range []struct {
		name, path, body string
		// leads says whether this route's answer is expected to lead its reader somewhere. The
		// two routes retired before this change answer with a pointer, so they are the control:
		// a scan that finds nothing everywhere proves nothing.
		leads bool
	}{
		{"waves/release, retired by this change", "/legion/v1/waves/release", `{"grantId":"g","issues":["LEGION-209"]}`, false},
		{"children/rerun, retired by this change", "/legion/v1/children/rerun", `{"grantId":"g","issue":"LEGION-209"}`, false},
		{"issues/status, retired by this change", "/legion/v1/issues/status", `{"grantId":"g","issue":"LEGION-209","status":"todo","expectedSequence":4}`, false},
		{"control: children/park, retired earlier", "/legion/v1/children/park", `{"grantId":"g","issue":"LEGION-209"}`, true},
		{"control: phase/retry, retired earlier", "/legion/v1/phase/retry", `{"grantId":"g","issue":"LEGION-209"}`, true},
	} {
		t.Run(probe.name, func(t *testing.T) {
			// The request a released v35.2.2 client sends: its post() sets the plugin contract
			// header and, because it carries a body, the JSON content type, and nothing else.
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost,
				candidate.URL+probe.path, strings.NewReader(probe.body))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(DaemonAPIVersion()))
			request.Header.Set("Content-Type", "application/json")
			response, err := candidate.Client().Do(request)
			if err != nil {
				t.Fatalf("POST %s: %v", probe.path, err)
			}
			defer func() { _ = response.Body.Close() }()
			whole, err := httputil.DumpResponse(response, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("POST %s answers, whole and unabridged:\n%s", probe.path, whole)
			found := pointersIn(string(whole))
			switch {
			case probe.leads && len(found) == 0:
				t.Errorf("control: the answer at %s leads its reader nowhere, so the scan cannot see a pointer where one exists", probe.path)
			case probe.leads:
				t.Logf("control: the answer at %s carries %v, so the scan can see a pointer", probe.path, found)
			case len(found) != 0:
				t.Logf("the answer at %s carries %v", probe.path, found)
			default:
				t.Logf("the answer at %s carries none of the %d words a reader could follow: %v", probe.path, len(pointerWords), pointerWords)
			}
		})
	}
}

func TestWhetherTheReleasedClientCanStartAChildAfterTheRetirement(t *testing.T) {
	t.Parallel()
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("the released client is TypeScript and runs under bun: %v", err)
	}
	tree := releasedClientTree(t, bun)

	const root, started, unstarted = "LEGION-208", "LEGION-209", "LEGION-210"
	// The architect harness, not the plain one: it wires a Dispatch stand-in, so plan_register
	// gets a real answer rather than this daemon's "Dispatch is unavailable".
	h, _, statuses := newArchitectHarness(t, nil, nil)
	statuses.issues[unstarted] = dispatch.Issue{Key: unstarted, Status: "backlog", LastSeq: 1}
	seedTree(t, h, root, started, unstarted)
	architect := newLiveClaim(t, h, root, claim.RoleArchitect)
	startedWorker := newLiveClaimIn(t, h, root, started, claim.RoleImplementer)
	unstartedToken, err := claim.NewToken(testProject, unstarted, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, supervised := h.supervisor.Machine(unstartedToken); supervised {
		t.Fatalf("%s already runs a claim, so this test cannot ask whether anything starts it", unstarted)
	}

	controllerGrants := make([]string, 0, 4)
	for range 4 {
		controllerGrants = append(controllerGrants, controllerGrant(t, h).GrantID)
	}

	candidate := httptest.NewServer(h.handler)
	t.Cleanup(candidate.Close)
	t.Logf("the retirement candidate serves at %s, daemon API contract %d; the released client is %s at %s",
		candidate.URL, DaemonAPIVersion(), releasedClientTag, releasedClientCommit)
	t.Logf("%s runs the claim %s; %s has never run, and its implementer's token would be %s",
		started, startedWorker.token, unstarted, unstartedToken)

	request, err := json.Marshal(map[string]any{
		"tree": tree, "daemon": candidate.URL, "pluginContract": DaemonAPIVersion(),
		"claim": map[string]any{
			"sessionID": architect.session, "secret": architect.secret,
			"tree": architect.tree, "issue": architect.issue,
		},
		"controllerGrants":    controllerGrants,
		"startedChildClaim":   string(startedWorker.token),
		"unstartedChildClaim": string(unstartedToken),
		"unstartedChild":      unstarted,
		"planArtifactId":      uuid.NewString(),
		"planVersion":         1,
	})
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(testwait.Context(t), bun, "testdata/transition-child-path-probe.ts")
	command.Env = append(os.Environ(), "CHILD_PATH_PROBE_REQUEST="+string(request))
	var stderr strings.Builder
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("run the released client's child-path probe: %v\nstdout %s\nstderr %s", err, out, stderr.String())
	}
	var last string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "{") {
			last = strings.TrimSpace(line)
		}
	}
	var run releasedRun
	if err := json.Unmarshal([]byte(last), &run); err != nil {
		t.Fatalf("read what the probe printed, %q: %v\nstderr %s", out, err, stderr.String())
	}

	type probeStep struct {
		releasedStep
		Reached bool `json:"reached"`
	}
	var probe struct {
		Methods int         `json:"methods"`
		Steps   []probeStep `json:"steps"`
	}
	if err := json.Unmarshal([]byte(last), &probe); err != nil {
		t.Fatal(err)
	}
	for _, step := range probe.Steps {
		reached := "the call never left the client"
		if step.Reached {
			reached = "the call reached the daemon"
		}
		t.Logf("%s: %s (%s)", step.Step, step.releasedStep, reached)
	}

	if _, supervised := h.supervisor.Machine(unstartedToken); supervised {
		t.Errorf("after the whole probe, %s runs a claim: one of those calls started it", unstarted)
	} else {
		t.Logf("after all %d calls, %s still runs no claim", len(probe.Steps), unstarted)
	}

	// The control for the line above: the started child does run a claim, so "runs no claim" is
	// a reading that can come out the other way on this same harness at this same moment.
	if _, supervised := h.supervisor.Machine(startedWorker.token); !supervised {
		t.Errorf("control: %s runs no claim either, so the reading above cannot tell a started child from an unstarted one", started)
	} else {
		t.Logf("control: at the same moment %s does run a claim, so the reading can come out either way", started)
	}

	named := routesNamedBy(t, tree)
	served := servedPaths()
	gone, kept := unservedRoutes(named, served)
	t.Logf("census: the released client names %d routes; %d are still served and %d are gone (%v)",
		len(named), len(kept), len(gone), gone)
	for _, path := range kept {
		if slices.Contains([]string{"/legion/v1/agents/retry", "/legion/v1/agents/resume",
			"/legion/v1/claims/fresh-session", "/legion/v1/tasks/stop", "/legion/v1/plans/register"}, path) {
			t.Logf("census: %s survives, and the probe above drove it", path)
		}
	}
	if len(gone) == 0 {
		t.Fatal("census: the candidate serves every route the released client names, so this run measured no retirement")
	}
}
