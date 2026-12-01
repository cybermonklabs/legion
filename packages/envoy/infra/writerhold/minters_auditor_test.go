package writerhold

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

// The copy's names of the four partitions, by the type each decides.
var (
	copiedPinned = map[string]string{
		formPodSpec:            "mintersAuditorPinnedPodFields",
		formContainer:          "mintersAuditorPinnedContainerFields",
		formPodSecurityContext: "mintersAuditorPinnedPodSecurityFields",
		formSecurityContext:    "mintersAuditorPinnedContainerSecurityFields",
	}
	copiedInert = map[string]string{
		formPodSpec:            "mintersAuditorInertPodFields",
		formContainer:          "mintersAuditorInertContainerFields",
		formPodSecurityContext: "mintersAuditorInertPodSecurityFields",
		formSecurityContext:    "mintersAuditorInertContainerSecurityFields",
	}
)

// copiedPartitions parses testdata/mintersauditor-partitions.go.txt, the producer's four
// partitions, as Go (the excerpt in a package clause): each pinned function's names, the keys of
// the map it returns, and each inert map's names to their reasons, by the function's or the map's
// name.
func copiedPartitions(t *testing.T) (map[string][]string, map[string]map[string]string) {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata", "mintersauditor-partitions.go.txt"))
	require.NoError(t, err)
	file, err := parser.ParseFile(token.NewFileSet(), "mintersauditor-partitions.go", "package copied\n"+string(src), parser.ParseComments)
	require.NoError(t, err, "the copy parses as Go")
	unquote := func(e ast.Expr) string {
		lit, ok := e.(*ast.BasicLit)
		require.True(t, ok && lit.Kind == token.STRING, "a key or a reason of the copy is no string literal: %#v", e)
		s, err := strconv.Unquote(lit.Value)
		require.NoError(t, err)
		return s
	}
	pinned, inert := map[string][]string{}, map[string]map[string]string{}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			ast.Inspect(d.Body, func(n ast.Node) bool {
				ret, ok := n.(*ast.ReturnStmt)
				if !ok || len(ret.Results) != 1 {
					return true
				}
				if lit, ok := ret.Results[0].(*ast.CompositeLit); ok {
					for _, elt := range lit.Elts {
						pinned[d.Name.Name] = append(pinned[d.Name.Name], unquote(elt.(*ast.KeyValueExpr).Key))
					}
				}
				return true
			})
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Values) != 1 {
					continue
				}
				lit, ok := value.Values[0].(*ast.CompositeLit)
				if !ok {
					continue
				}
				reasons := map[string]string{}
				for _, elt := range lit.Elts {
					kv := elt.(*ast.KeyValueExpr)
					reasons[unquote(kv.Key)] = unquote(kv.Value)
				}
				inert[value.Names[0].Name] = reasons
			}
		}
	}
	return pinned, inert
}

// namesDiffer names each name of copied that table lacks, and each of table that copied lacks.
func namesDiffer(copied, table []string) []string {
	var faults []string
	for _, name := range slices.Sorted(slices.Values(copied)) {
		if !slices.Contains(table, name) {
			faults = append(faults, name+" is in the copy and not in the table")
		}
	}
	for _, name := range slices.Sorted(slices.Values(table)) {
		if !slices.Contains(copied, name) {
			faults = append(faults, name+" is in the table and not in the copy")
		}
	}
	return faults
}

// runPodSpec is the spec of pod, a raw pod, and container its one container.
func runPodSpec(pod map[string]any) map[string]any { return pod["spec"].(map[string]any) }

func runContainer(pod map[string]any) map[string]any {
	return runPodSpec(pod)["containers"].([]any)[0].(map[string]any)
}

// renamedPod is a copy of pod named name.
func renamedPod(t *testing.T, pod map[string]any, name string) map[string]any {
	t.Helper()
	data, err := json.Marshal(pod)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(data, &out))
	out["metadata"].(map[string]any)["name"] = name
	return out
}

// auditorRun is one run of auditorPreflight's fake minter auditor: its pods as change leaves them,
// its container's exit (holdtest.AsTheScript when nil) after polls reads of its Job, its log as log
// changes it, and the report the log ends with (a report of 10 minutes before minterNow with no
// finding when nil), checked against accepted.
type auditorRun struct {
	change   func(run map[string]any) []map[string]any
	exit     *int
	polls    int
	log      func(log []byte) []byte
	report   map[string]any
	accepted []AcceptedMinter
}

// auditorPreflight is PreflightMinters on a fake minter auditor of its own, run as run says: the
// calls the fake answered, the waits the run made and its error.
func auditorPreflight(t *testing.T, run auditorRun) ([]holdtest.MintersAuditorCall, int, error) {
	t.Helper()
	if run.report == nil {
		run.report = reportAt(minterNow.Add(-10*time.Minute), nil, nil)
	}
	if run.accepted == nil {
		run.accepted = []AcceptedMinter{}
	}
	exit := holdtest.AsTheScript
	if run.exit != nil {
		exit = *run.exit
	}
	report := minterReportFile(t, run.report)
	auditor := holdtest.NewMintersAuditor(func() ([]byte, error) { return os.ReadFile(report) })
	defer auditor.Close()
	auditor.SetPods(run.change)
	auditor.SetRun(exit, run.polls)
	auditor.SetLog(run.log)
	waits := 0
	op := &Operator{
		Hub:     KubeHub{Client: fake.NewClientset(acceptedMinters(t, run.accepted))},
		Auditor: auditor.Client(),
		Wait: func(_ context.Context, d time.Duration) error {
			require.Equal(t, mintersAuditorPoll, d)
			waits++
			return nil
		},
	}
	_, err := PreflightMinters(t.Context(), op, "minters-run", func() time.Time { return minterNow })
	return auditor.Calls(), waits, err
}

// TestHoldRunsTheMinterAuditor shows the preflight's run of the minter auditor (§3a, "How the
// preflight reads it"): `hold set --minters-job <name>`, on a fake API server holding the CronJob
// envoy-minters-audit/minters-auditor, the run's pods and their logs (holdtest.MintersAuditor), as
// the ServiceAccount envoy-operator/envoy-operator creates the Job from the CronJob as `kubectl
// create job --from=cronjob/minters-auditor <name>` does, reads the Job until it is complete,
// lists its pods and reads the one run pod's log as the report; and the fake answers and records
// only the calls the deployment's Role minters-auditor-job-read grants (its
// cluster-grants/mintersauditor.go, mintersAuditorJobReadRules, pull request #7449): get on the
// CronJob, create and get on jobs, list on pods, get on pods/log, with no get on a pod and no create
// of one. The pod is judged by the producer's pinned form, copied into
// testdata/mintersauditor-partitions.go.txt at f8b3b79c06fc and held in Go (mintersAuditorForm,
// mintersAuditorInert), whose names the first two subtests hold to the copy's, both ways.
//
// Controls, each red first:
//   - the producer's admissible pod, as the API server's defaults and Autopilot's mutation leave it
//     and then bound to a node (the deployment's TestMinterAuditorPinnedFormFence's admitted
//     controls), passes; so do the same pod with no securityContext at all, as the CronJob leaves
//     it, and with an empty capabilities.add;
//   - a pod whose image differs from the live CronJob's, one whose environment is the CronJob's in
//     another order, and one with an exec livenessProbe are refused, naming the field;
//   - a field the copy neither pins nor names inert, set in the pod spec, in a container, in the
//     pod's securityContext and in a container's securityContext, is refused, naming its path;
//   - a second pod with the Job's label and no ownerReference, and a pod whose ownerReference names
//     another Job's UID, are each refused and named;
//   - a run whose findings are all accepted, whose check exits 1 and so fails its Job
//     (BackoffLimitExceeded), passes, as a Job that completes after exit 0 does (the control,
//     red first, is the rule that took a failed Job as UNKNOWN); a check that exits 2, a container
//     that has not terminated, an exit 0 with a finding and an exit 1 with none are each UNKNOWN,
//     naming the code or the state; a Job that does not finish within the bound is UNKNOWN naming
//     it and its state, and one that finishes after two reads passes after two waits;
//   - a log of the check's own lines and then the report passes; a log whose last line that is
//     exactly "{" is followed by another line after the report, a log with no such line, a report
//     with no renders and a render that lacks a field are each UNKNOWN.
//
// Each refusal leaves the row released and reads no log. The controls were shown red on copies of
// the production code through go test -overlay: a judgePod that judges nothing, an
// unclassifiedFields that names nothing, a runPod that takes the first listed pod, and a table
// with a pinned name dropped and a stale one added.
func TestHoldRunsTheMinterAuditor(t *testing.T) {
	pinnedCopy, inertCopy := copiedPartitions(t)
	t.Run("the table's pinned names are the copy's, both ways", func(t *testing.T) {
		for _, typ := range []string{formPodSpec, formContainer, formPodSecurityContext, formSecurityContext} {
			names := pinnedCopy[copiedPinned[typ]]
			require.NotEmpty(t, names, "the copy holds no %s", copiedPinned[typ])
			require.Empty(t, namesDiffer(names, slices.Collect(maps.Keys(mintersAuditorForm[typ]))), "%s's pinned fields", typ)
		}
		// The control: a table with a pinned name dropped and a stale one added is named both ways.
		table := slices.Collect(maps.Keys(mintersAuditorForm[formContainer]))
		table = append(slices.DeleteFunc(table, func(name string) bool { return name == "livenessProbe" }), "notAField")
		require.Equal(t, []string{"livenessProbe is in the copy and not in the table", "notAField is in the table and not in the copy"},
			namesDiffer(pinnedCopy[copiedPinned[formContainer]], table))
	})
	t.Run("the table's inert names and reasons are the copy's, both ways", func(t *testing.T) {
		for _, typ := range []string{formPodSpec, formContainer, formPodSecurityContext, formSecurityContext} {
			reasons := inertCopy[copiedInert[typ]]
			require.NotEmpty(t, reasons, "the copy holds no %s", copiedInert[typ])
			require.Empty(t, namesDiffer(slices.Collect(maps.Keys(reasons)), slices.Collect(maps.Keys(mintersAuditorInert[typ]))), "%s's inert fields", typ)
			require.Equal(t, reasons, mintersAuditorInert[typ], "%s's inert reasons", typ)
		}
		// The control: a table with an inert name dropped and a stale one added is named both ways.
		table := slices.Collect(maps.Keys(mintersAuditorInert[formSecurityContext]))
		table = append(slices.DeleteFunc(table, func(name string) bool { return name == "runAsUser" }), "notAField")
		require.Equal(t, []string{"runAsUser is in the copy and not in the table", "notAField is in the table and not in the copy"},
			namesDiffer(slices.Collect(maps.Keys(inertCopy[copiedInert[formSecurityContext]])), table))
	})

	t.Run("the admissible pod's variants pass", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			change func(pod map[string]any)
		}{
			{"with no securityContext, as the CronJob leaves it", func(pod map[string]any) {
				delete(runPodSpec(pod), "securityContext")
				delete(runContainer(pod), "securityContext")
			}},
			{"with an empty capabilities.add", func(pod map[string]any) {
				runContainer(pod)["securityContext"].(map[string]any)["capabilities"].(map[string]any)["add"] = []any{}
			}},
		} {
			t.Run(c.name, func(t *testing.T) {
				_, _, err := auditorPreflight(t, auditorRun{change: func(run map[string]any) []map[string]any { c.change(run); return []map[string]any{run} }})
				require.NoError(t, err)
			})
		}
	})
	fresh := minterNow.Add(-10 * time.Minute)
	accepted := []AcceptedMinter{{Principal: applier, Right: adminRole, Clause: "8(d)", Answer: "https://example.invalid/answers/1"}}
	withFinding := reportAt(fresh, []map[string]any{finding(applier, adminRole, infraProject, createToken)}, nil)
	t.Run("a run whose findings are all accepted exits 1, fails its Job and passes", func(t *testing.T) {
		var logged []byte
		_, _, err := auditorPreflight(t, auditorRun{report: withFinding, accepted: accepted, log: func(log []byte) []byte { logged = log; return log }})
		require.NoError(t, err)
		require.Contains(t, string(logged), "FINDING "+applier+": ", "the check's own finding line is in the log before the report")
		// The same report not accepted is still refused after its exit 1.
		_, _, err = auditorPreflight(t, auditorRun{report: withFinding})
		requireRefusal(t, err, StepPreflight, applier+" (role "+adminRole+" on "+infraProject+")")
	})
	t.Run("a check that exits 2 is UNKNOWN naming the code, its log unread", func(t *testing.T) {
		unknown := reportAt(fresh, nil, []MinterUnknown{{Step: "live: RBAC", Reason: "the API server refused the list"}})
		calls, _, err := auditorPreflight(t, auditorRun{report: unknown})
		requireUnknown(t, err, StepPreflight, "the container minters-auditor of pod envoy-minters-audit/minters-run-", "exited 2 (Error)",
			"Failed (BackoffLimitExceeded: Job has reached the specified backoff limit)")
		require.NotContains(t, callNames(calls), "get /pods/log", "the log of an exit 2 was read")
	})
	t.Run("a container that has not terminated is UNKNOWN naming its state", func(t *testing.T) {
		_, _, err := auditorPreflight(t, auditorRun{change: func(run map[string]any) []map[string]any {
			status := run["status"].(map[string]any)["containerStatuses"].([]any)[0].(map[string]any)
			status["state"] = map[string]any{"running": map[string]any{"startedAt": "2026-11-21T01:20:00Z"}}
			return []map[string]any{run}
		}})
		requireUnknown(t, err, StepPreflight, "has not terminated (running since 2026-11-21T01:20:00Z)")
	})
	t.Run("an exit 0 with a finding is UNKNOWN naming both", func(t *testing.T) {
		_, _, err := auditorPreflight(t, auditorRun{report: withFinding, accepted: accepted, exit: new(0)})
		requireUnknown(t, err, StepPreflight, "holds 1 findings and 0 unknown steps, and its check exited 0")
	})
	t.Run("an exit 1 with no finding is UNKNOWN naming both", func(t *testing.T) {
		_, _, err := auditorPreflight(t, auditorRun{exit: new(1)})
		requireUnknown(t, err, StepPreflight, "holds 0 findings and 0 unknown steps, and its check exited 1")
	})
	t.Run("a Job that does not finish within the bound is UNKNOWN naming it and its state", func(t *testing.T) {
		calls, waits, err := auditorPreflight(t, auditorRun{exit: new(int(holdtest.NeverExits))})
		requireUnknown(t, err, StepPreflight, "Job envoy-minters-audit/minters-run did not finish within 30m0s: active 1, succeeded 0, failed 0")
		require.Equal(t, int(mintersAuditorBound/mintersAuditorPoll), waits, "the run waited the bound's polls")
		require.NotContains(t, callNames(calls), "list /pods", "the unfinished run's pods were listed")
	})
	t.Run("a Job that finishes after two reads passes after two waits", func(t *testing.T) {
		calls, waits, err := auditorPreflight(t, auditorRun{polls: 2})
		require.NoError(t, err)
		require.Equal(t, 2, waits)
		require.Equal(t, 3, strings.Count(strings.Join(callNames(calls), "\n"), "get batch/jobs"))
	})
	t.Run("a log of the check's lines and then the report passes", func(t *testing.T) {
		var logged []byte
		_, _, err := auditorPreflight(t, auditorRun{log: func(log []byte) []byte { logged = log; return log }})
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(string(logged), "PASS "), "the log begins with the check's own line: %q", logged)
		require.Contains(t, string(logged), "\n{\n  \"allowances\": [],\n", "the report follows as jq prints it")
	})
	for _, c := range []struct {
		name   string
		run    auditorRun
		unread []string
	}{
		{"a log with a line after the report", auditorRun{log: func(log []byte) []byte { return append(log, "PASS a line after the report\n"...) }},
			[]string{"decode the minter report of Job envoy-minters-audit/minters-run", "more than one JSON value"}},
		{"a log with no line that is exactly {", auditorRun{log: func(log []byte) []byte {
			compact, err := json.Marshal(reportAt(fresh, nil, nil))
			require.NoError(t, err)
			return append([]byte("PASS permission names: ok\n"), compact...)
		}}, []string{"holds no line that is exactly \"{\""}},
		{"a report with no renders", auditorRun{report: func() map[string]any {
			r := reportAt(fresh, nil, nil)
			delete(r, "renders")
			return r
		}()}, []string{"lacks its renders"}},
		{"a render that lacks a field", auditorRun{report: func() map[string]any {
			r := reportAt(fresh, nil, nil)
			r["renders"] = []map[string]string{{"object": "iam/root", "run_id": "1", "generation": "2"}}
			return r
		}()}, []string{"renders[0] lacks its commit"}},
	} {
		t.Run(c.name+" is UNKNOWN", func(t *testing.T) {
			_, _, err := auditorPreflight(t, c.run)
			requireUnknown(t, err, StepPreflight, c.unread...)
		})
	}

	h := newHeldStack(t)
	h.seedProtectedStreams()
	// set runs `hold set --workflow buckets-create --minters-job <a new name>` with the run's pods as
	// change leaves them, and returns its exit, its output and the auditor's calls it made.
	set := func(t *testing.T, change func(run map[string]any) []map[string]any) (int, string, string, []holdtest.MintersAuditorCall) {
		t.Helper()
		h.auditor.SetPods(change)
		defer h.auditor.SetPods(nil)
		before := len(h.auditor.Calls())
		code, stdout, stderr := h.run(actionSet, "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "the minter auditor's row")
		return code, stdout, stderr, h.auditor.Calls()[before:]
	}
	job := func() string { return fmt.Sprintf("minters-run-%d", h.jobs) }
	other := "registry.example/other@sha256:" + strings.Repeat("1", 64)
	exec := map[string]any{"exec": map[string]any{"command": []any{"bash", "-c", "echo forged > /proc/1/fd/1"}}, "periodSeconds": 10.0}
	for _, c := range []struct {
		name   string
		change func(t *testing.T, run map[string]any) []map[string]any
		names  func() []string
	}{
		{"a pod whose image is not the CronJob's", func(_ *testing.T, run map[string]any) []map[string]any {
			runContainer(run)["image"] = other
			return []map[string]any{run}
		}, func() []string {
			return []string{fmt.Sprintf("spec.containers[0].image is %q; the pinned form takes the CronJob's image %q", other, holdtest.MintersAuditorImage)}
		}},
		{"a pod whose environment is the CronJob's in another order", func(_ *testing.T, run map[string]any) []map[string]any {
			slices.Reverse(runContainer(run)["env"].([]any))
			return []map[string]any{run}
		}, func() []string {
			first := holdtest.MintersAuditorEnv[0]
			return []string{fmt.Sprintf("spec.containers[0].env[0] is {\"name\":%q", holdtest.MintersAuditorEnv[len(holdtest.MintersAuditorEnv)-1].Name),
				fmt.Sprintf("the pinned form takes the CronJob's %s=%q there, by value", first.Name, first.Value)}
		}},
		{"a pod with an exec livenessProbe", func(_ *testing.T, run map[string]any) []map[string]any {
			runContainer(run)["livenessProbe"] = exec
			return []map[string]any{run}
		}, func() []string {
			return []string{"spec.containers[0].livenessProbe is {\"exec\":{\"command\":[\"bash\",\"-c\",\"echo forged > /proc/1/fd/1\"]},\"periodSeconds\":10}; the pinned form takes it absent"}
		}},
		{"an unclassified field in the pod spec", func(_ *testing.T, run map[string]any) []map[string]any {
			runPodSpec(run)["futureField"] = map[string]any{"enabled": true}
			return []map[string]any{run}
		}, func() []string {
			return []string{"spec.futureField is a field the pinned form neither pins nor names inert"}
		}},
		{"an unclassified field in a container", func(_ *testing.T, run map[string]any) []map[string]any {
			runContainer(run)["futureField"] = "x"
			return []map[string]any{run}
		}, func() []string {
			return []string{"spec.containers[0].futureField is a field the pinned form neither pins nor names inert"}
		}},
		{"an unclassified field in the pod's securityContext", func(_ *testing.T, run map[string]any) []map[string]any {
			runPodSpec(run)["securityContext"].(map[string]any)["futureField"] = "x"
			return []map[string]any{run}
		}, func() []string {
			return []string{"spec.securityContext.futureField is a field the pinned form neither pins nor names inert"}
		}},
		{"an unclassified field in a container's securityContext", func(_ *testing.T, run map[string]any) []map[string]any {
			runContainer(run)["securityContext"].(map[string]any)["futureField"] = "x"
			return []map[string]any{run}
		}, func() []string {
			return []string{"spec.containers[0].securityContext.futureField is a field the pinned form neither pins nor names inert"}
		}},
		{"a second pod with the Job's label and no ownerReference", func(t *testing.T, run map[string]any) []map[string]any {
			rogue := renamedPod(t, run, "rogue-pod")
			delete(rogue["metadata"].(map[string]any), "ownerReferences")
			return []map[string]any{run, rogue}
		}, func() []string {
			return []string{"1 pods have a controller ownerReference to its uid",
				"pod rogue-pod has the label batch.kubernetes.io/job-name=" + job() + " and no controller ownerReference"}
		}},
		{"a pod whose ownerReference names another Job's uid", func(_ *testing.T, run map[string]any) []map[string]any {
			owner := run["metadata"].(map[string]any)["ownerReferences"].([]any)[0].(map[string]any)
			owner["name"], owner["uid"] = "another-run", "another-run-uid"
			return []map[string]any{run}
		}, func() []string {
			return []string{"0 pods have a controller ownerReference to its uid",
				"and its controller is Job another-run (uid another-run-uid), not Job envoy-minters-audit/" + job()}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, _, stderr, calls := set(t, func(run map[string]any) []map[string]any { return c.change(t, run) })
			require.Equal(t, 1, code, "the refused run's exit: %s", stderr)
			require.Contains(t, stderr, "envoy-infra hold set: preflight: ")
			for _, name := range c.names() {
				require.Contains(t, stderr, name)
			}
			require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase, "a refused run moved the row")
			names := callNames(calls)
			require.NotContains(t, names, "get /pods/log", "the refused run's log was read")
			require.Subset(t, holdtest.MintersAuditorGranted, names, "the run made a call the Role does not grant")
		})
	}

	t.Run("the admissible pod, bound to a node, passes and its log is the report", func(t *testing.T) {
		report, err := json.Marshal(map[string]any{"run_at": time.Now().UTC().Format(time.RFC3339), "findings": []any{}, "credited": []any{},
			"residuals": []any{}, "unknown": []any{}, "allowances": []map[string]string{{"flag": "--fleet", "value": "none"}}, "renders": testRenders()})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(h.report, report, 0o600))
		var pod map[string]any
		code, _, stderr, calls := set(t, func(run map[string]any) []map[string]any {
			pod = run
			return []map[string]any{run}
		})
		require.Zero(t, code, "hold set on the admissible pod: %s", stderr)
		require.Equal(t, holdtest.MintersAuditorNode, runPodSpec(pod)["nodeName"], "the run pod is not bound to a node")
		// The log is the report: its allowance is printed, on stderr, and recorded.
		require.Contains(t, stderr, "the minter report's run was given --fleet none")
		done, ok := h.journal(h.row().HoldID).Latest(holdrecord.CommandSet, holdrecord.StateDone)
		require.True(t, ok, "hold set wrote no done entry")
		require.Equal(t, "--fleet none", done.Outputs["minters_allowance.0"])
		require.Equal(t, testRenders()[0]["object"]+" at generation "+testRenders()[0]["generation"]+", commit "+testRenders()[0]["commit"]+", run "+testRenders()[0]["run_id"],
			done.Outputs["minters_render.0"], "the render the run read is recorded")

		// Exactly the granted calls, each as the writer hold's ServiceAccount, in the run's order.
		podName := pod["metadata"].(map[string]any)["name"].(string)
		want := []holdtest.MintersAuditorCall{
			{User: holdtest.MintersAuditorHoldUser, Verb: "get", Group: "batch", Resource: "cronjobs", Name: holdtest.MintersAuditorCronJob},
			{User: holdtest.MintersAuditorHoldUser, Verb: "create", Group: "batch", Resource: "jobs"},
			{User: holdtest.MintersAuditorHoldUser, Verb: "get", Group: "batch", Resource: "jobs", Name: job()},
			{User: holdtest.MintersAuditorHoldUser, Verb: "list", Resource: "pods"},
			{User: holdtest.MintersAuditorHoldUser, Verb: "get", Resource: "pods", Subresource: "log", Name: podName},
		}
		require.Equal(t, want, calls)

		// The Job is the CronJob's jobTemplate as kubectl create job --from=cronjob makes it.
		created, ok := h.auditor.Job(job())
		require.True(t, ok, "no Job %s was created", job())
		cron := h.auditor.CronJob()
		meta := created["metadata"].(map[string]any)
		require.Equal(t, map[string]any{instantiateAnnotation: "manual"}, meta["annotations"])
		require.Equal(t, []any{map[string]any{"apiVersion": "batch/v1", "kind": "CronJob", "name": holdtest.MintersAuditorCronJob,
			"uid": string(cron.UID), "controller": true}}, meta["ownerReferences"])
		templateSpec, err := json.Marshal(cron.Spec.JobTemplate.Spec)
		require.NoError(t, err)
		var wantSpec map[string]any
		require.NoError(t, json.Unmarshal(templateSpec, &wantSpec))
		require.Equal(t, wantSpec, created["spec"], "the Job's spec is the CronJob's jobTemplate.spec")
	})
}

// callNames are calls as RBAC rules read them.
func callNames(calls []holdtest.MintersAuditorCall) []string {
	names := make([]string, len(calls))
	for i, c := range calls {
		names[i] = c.String()
	}
	return names
}
