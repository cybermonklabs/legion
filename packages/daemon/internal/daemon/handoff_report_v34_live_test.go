//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	legacyReportTag           = "legion-v34.1.0"
	legacyReportCommit        = "6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865"
	legacyReportTree          = "60d69bceeb87b719c7974917acf60bf62518b3a8"
	legacyReportArchiveSHA256 = "8ab62d389e1a72ecf4a7b48fcf01135f1720f0a94967669be9e75e3d27f39474"
	legacyReportPublisher     = "https://github.com/cybermonklabs/legion/.github/workflows/release.yaml@refs/heads/main"
)

//nolint:paralleltest // the two-tree harness needs fixtureenv.Live's process environment.
func TestV34LegacyHandoffWorksAgainstNewDispatchLive(t *testing.T) {
	const setup = "scripts/e2e/docs/handoff-report-v34.md"
	const inputEnv = "LEGION_E2E_TWO_TREE_INPUT"
	if os.Getenv(inputEnv) == "" && os.Getenv(liveDaemonLogEnv) == "" {
		t.Skipf("%s supplies the two-tree input and signed release archive", setup)
	}
	fixtureenv.Live(t)
	requireHandoffReportInputs(t, setup, inputEnv, liveOmpPathEnv, liveNATSURLEnv, "LEGION_TEST_PG_DSN")
	input := loadTwoTreeInputs(t)
	if input.Server.Ref != legacyReportTag || input.Server.Commit != legacyReportCommit || input.Server.Tree != legacyReportTree ||
		input.Client.Commit == legacyReportCommit || input.Old != nil || input.ViaSupport || input.Backend != "omp" ||
		input.Controls["twoTree"] != "" || input.Controls["rollback"] != "" || os.Getenv("LEGION_E2E_TWO_TREE_MODE") != "" {
		t.Fatal("need the declared v34.1.0 release server, a different current checkout, and no pairing substitution or rollback")
	}
	dir := filepath.Dir(os.Getenv(inputEnv))
	released := verifiedV34HandoffBuild(t, input.Server, dir)
	input.Old = &released
	r := newLateCompletionLive(t, runtime.BackendOmp, input, "v34-direct-to-new-dispatch", "")
	implementer, tester := r.token(claim.RoleImplementer), r.token(claim.RoleTester)
	r.heldTurn(claim.RoleImplementer, phase.Implementing, r.implementerCall)
	before := r.twoTree.pane(implementer)
	if r.twoTree.currentServer.Commit != legacyReportCommit || r.twoTree.bootCount != 1 || before.PluginCommit != legacyReportCommit ||
		before.Claim.PluginContract != released.Contract || before.ShimDigest != released.Digests["legion"] ||
		slices.ContainsFunc(r.d.claims(), func(c api.OperatorClaim) bool { return c.Token == tester }) || len(r.dispatch.handoffs(r.key)) != 0 {
		t.Fatal("need the released daemon, its released implementer pane, and no tester or handoff before releasing the turn")
	}

	const reportRoute = "/api/v2/issues/{key}/runs/{run}/report"
	control := "/api/v2/issues/" + r.key + "/runs/00000000-0000-4000-8000-000000001234/report"
	status, body, err := dispatchExchange(r.dispatch.client, r.dispatch.base, http.MethodPut, control, map[string]any{}, func(req *http.Request) {
		req.Header.Set("Authorization", "Bearer "+r.dispatch.token)
	})
	if err != nil || status/100 != 4 {
		t.Fatalf("access-log control: unbound report PUT = %d %s (%v), want a refusal from the new Dispatch", status, body, err)
	}
	var controlLine string
	r.await("new Dispatch to log the refused control report PUT", time.Minute, func() bool {
		puts := legacyReportPuts(r.dispatch.output.String(), r.key)
		if len(puts) != 1 {
			return false
		}
		path, _ := puts[0].Field("path")
		route, _ := puts[0].Field("route")
		controlLine = puts[0].Raw
		return path == control && route == reportRoute
	})

	implementation := legacyImplementationBefore(r)

	r.implementerCompletes()
	r.heldTurn(claim.RoleTester, phase.Testing, r.testerCall)
	r.await("the real v34 tester to confirm the next step", time.Minute, func() bool {
		pending := r.claim(tester).Pending
		return pending != nil && pending.Phase == phase.Testing && pending.ConfirmedAt != nil
	})
	r.rollbackDelivered(claim.RoleTester, phase.Testing)
	after, next := r.twoTree.pane(implementer), r.twoTree.pane(tester)
	if !sameRollbackPane(before, after) || next.Session == before.Session || next.PluginCommit != legacyReportCommit ||
		next.Claim.PluginContract != released.Contract || next.ShimDigest != released.Digests["legion"] || r.twoTree.bootCount != 1 {
		t.Fatal("the original released implementer did not finish in place, or its next tester did not use the released pairing")
	}

	var listed stepRecordsRead
	r.await("new Dispatch to project the completed implementation and its next testing run", time.Minute, func() bool {
		r.dispatch.user(http.MethodGet, "/api/v1/issues/"+r.key+"/steps", nil, http.StatusOK, &listed)
		var completed bool
		var tests int
		for _, step := range listed.records() {
			if step.Kind != "step" || step.StartedAt == nil {
				continue
			}
			switch step.Role {
			case string(claim.RoleImplementer):
				if _, alreadyStarted := implementation[step.ID]; !alreadyStarted {
					t.Fatalf("a new implementation run %s started after the original implementer reported", step.ID)
				}
				if implementation[step.ID] {
					completed = step.EndedAt != nil && step.Result == "passed"
				} else if step.EndedAt == nil {
					t.Fatalf("a historical implementation run %s reopened after the handoff", step.ID)
				}
			case string(claim.RoleTester):
				tests++
			}
		}
		if tests > 1 {
			t.Fatalf("Dispatch shows %d testing starts; want one", tests)
		}
		return completed && tests == 1
	})
	handoffs := r.dispatch.handoffs(r.key)
	if len(handoffs) != 1 || handoffs[0].ID != r.implementRecord.ID || handoffs[0].StepSession != before.Session || handoffs[0].Version != 1 {
		t.Fatalf("Dispatch handoffs = %+v, want one legacy handoff %s version 1 for %s", handoffs, r.implementRecord.ID, before.Session)
	}
	puts := legacyReportPuts(r.dispatch.output.String(), r.key)
	if len(puts) != 1 || puts[0].Raw != controlLine {
		t.Fatalf("new Dispatch logged report PUTs other than the refused access-log control: %+v", puts)
	}
	for _, row := range daemonMessages(t, r.twoTree.logs.String(), "workflow: a relaunch on another role profile ends its agent's run and starts the step again") {
		if row["agent"] == string(implementer) {
			t.Fatalf("the first implementer launch was recorded as a role-profile change: %v", row)
		}
	}
	launches := map[string]int{}
	for _, row := range daemonMessages(t, r.twoTree.logs.String(), "supervise: launched") {
		if worker, ok := row["claim"].(string); ok {
			launches[worker]++
		}
	}
	for _, worker := range []claim.Token{implementer, tester} {
		if count := launches[string(worker)]; count != 1 {
			t.Fatalf("the released daemon launched %s %d times; want one", worker, count)
		}
	}
	r.twoTree.captureServerObservations()
	result, err := json.MarshalIndent(map[string]any{
		"release": legacyReportTag, "commit": legacyReportCommit, "tree": legacyReportTree,
		"archiveSHA256": legacyReportArchiveSHA256, "publisher": legacyReportPublisher,
		"observations": r.twoTree.observations, "handoff": r.implementRecord, "steps": listed,
		"implementationBefore": implementation,
		"controlRequest":       controlLine, "directReportPUTs": len(puts) - 1,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(dir, "legacy-handoff-compatibility.json"), string(result)+"\n")
}

func legacyImplementationBefore(r *lateCompletionLive) map[string]bool {
	r.t.Helper()
	var listed stepRecordsRead
	started := make(map[string]bool)
	r.await("new Dispatch to project the released implementer's open run", time.Minute, func() bool {
		clear(started)
		r.dispatch.user(http.MethodGet, "/api/v1/issues/"+r.key+"/steps", nil, http.StatusOK, &listed)
		open := 0
		for _, step := range listed.records() {
			if step.Kind != "step" || step.StartedAt == nil {
				continue
			}
			switch step.Role {
			case string(claim.RoleImplementer):
				started[step.ID] = step.EndedAt == nil
				if step.EndedAt == nil {
					open++
				}
			case string(claim.RoleTester):
				r.t.Fatalf("the testing run %s started before the implementation report", step.ID)
			}
		}
		if open > 1 {
			r.t.Fatalf("Dispatch shows %d simultaneous implementation runs before the handoff; want one", open)
		}
		return open == 1
	})
	return started
}

func verifiedV34HandoffBuild(t *testing.T, build twoTreeBuild, dir string) twoTreeBuild {
	t.Helper()
	const member = "legion-linux-amd64/legion"
	archive := filepath.Join(dir, "legion-linux-amd64.tar.gz")
	if digest := twoTreeDigest(t, archive); digest != legacyReportArchiveSHA256 {
		t.Fatalf("published %s archive digest = %s, want %s", legacyReportTag, digest, legacyReportArchiveSHA256)
	}
	verify := exec.CommandContext(testwait.Context(t), "gh", "attestation", "verify", archive,
		"--repo", "cybermonklabs/legion", "--cert-identity", legacyReportPublisher,
		"--source-ref", "refs/heads/main", "--source-digest", legacyReportCommit, "--deny-self-hosted-runners",
		"--bundle", filepath.Join(dir, "sha256:"+legacyReportArchiveSHA256+".jsonl"),
		"--custom-trusted-root", filepath.Join(dir, "trusted_root.jsonl"), "--format", "json")
	var stderr bytes.Buffer
	verify.Stderr = &stderr
	output, err := verify.Output()
	if err != nil {
		t.Fatalf("verify the published archive's production certificate: %v\n%s", err, &stderr)
	}
	var verified []json.RawMessage
	if err := json.Unmarshal(output, &verified); err != nil || len(verified) == 0 {
		t.Fatalf("archive provenance did not contain a verified attestation: %v", err)
	}
	writeProofFile(t, filepath.Join(dir, "release-provenance.json"), string(output))

	work := t.TempDir()
	if out, err := exec.CommandContext(testwait.Context(t), "tar", "-xzf", archive, "-C", work, "--", member).CombinedOutput(); err != nil {
		t.Fatalf("extract the signed legion executable: %v\n%s", err, out)
	}
	build.Legion = filepath.Join(work, member)
	build.Version = twoTreeCommandOutput(t, build.Legion, "version")
	first, _, _ := strings.Cut(build.Version, "\n")
	if first != "legion v34.1.0 commit "+legacyReportCommit || twoTreeCommandOutput(t, build.Legion, "version", "--contracts") != build.Entries {
		t.Fatalf("published executable does not match the release's exact source and API contract: %s", build.Version)
	}
	build.Digests = maps.Clone(build.Digests)
	build.Digests["legion"] = twoTreeDigest(t, build.Legion)
	t.Logf("verified %s at %s against %s; archive %s, executable %s", legacyReportTag, legacyReportCommit, legacyReportPublisher, legacyReportArchiveSHA256, build.Digests["legion"])
	return build
}

func legacyReportPuts(output, issue string) []dispatchlog.Line {
	prefix := "/api/v2/issues/" + issue + "/runs/"
	var puts []dispatchlog.Line
	for _, line := range dispatchlog.ServerLines(output) {
		method, _ := line.Field("method")
		path, _ := line.Field("path")
		if line.Message == "dispatch: request" && method == http.MethodPut &&
			strings.HasPrefix(path, prefix) && strings.HasSuffix(path, "/report") {
			puts = append(puts, line)
		}
	}
	return puts
}

func TestTheV34ProofReadsEveryReportPut(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "scratch-dispatch-lines", "json.stderr"))
	if err != nil {
		t.Fatal(err)
	}
	const report = "/api/v2/issues/LEGION-1/runs/00000000-0000-4000-8000-000000001234/report"
	first := strings.NewReplacer(`"method":"GET"`, `"method":"PUT"`, `"path":"/api/v1/whoami"`, `"path":"`+report+`"`,
		`"route":"/api/v1/whoami"`, `"route":"/api/v2/issues/{key}/runs/{run}/report"`).Replace(string(raw))
	second := strings.Replace(first, "000000001234/report", "000000005678/report", 1)
	puts := legacyReportPuts(string(raw)+first+second, "LEGION-1")
	if len(puts) != 2 || !strings.Contains(first, puts[0].Raw+"\n") || !strings.Contains(second, puts[1].Raw+"\n") {
		t.Fatalf("read %+v, want the two report PUTs of\n%s%s", puts, first, second)
	}
	if path, _ := puts[0].Field("path"); path != report {
		t.Errorf("the first PUT's path reads %q, want %s", path, report)
	}
	for _, change := range [][2]string{
		{`"message":"dispatch: request"`, `"message":"dispatch: requested"`},
		{`"method":"PUT"`, `"method":"GET"`},
		{`issues/LEGION-1/`, `issues/LEGION-11/`},
		{`000000001234/report"`, `000000001234"`},
		{`"message":"dispatch: request"`, `"msg":"dispatch: request"`},
	} {
		other := strings.Replace(first, change[0], change[1], 1)
		if other == first {
			t.Fatalf("the captured lines hold no %s", change[0])
		}
		if got := legacyReportPuts(other, "LEGION-1"); len(got) != 0 {
			t.Errorf("read %+v from a line that is no report PUT of the issue (%s -> %s)", got, change[0], change[1])
		}
	}
}
