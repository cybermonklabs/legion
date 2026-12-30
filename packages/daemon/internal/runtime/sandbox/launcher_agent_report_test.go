package sandbox

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type savedReportRuns struct {
	AgentRuns
	send func(token claim.Token, file string) (int, string, error)
}

func (r savedReportRuns) SendReport(_ context.Context, token claim.Token, file json.RawMessage) (int, string, error) {
	return r.send(token, string(file))
}

func serveSavedReports(t *testing.T, runs AgentRuns) *launcherPeer {
	t.Helper()
	launchers := testLaunchers()
	launchers.agentRuns = runs
	session := launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	if err := peer.SetDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
		t.Fatal(err)
	}
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	return &launcherPeer{write: shimwire.NewWriter(peer), read: shimwire.NewReader(peer)}
}

func (p *launcherPeer) savedReport(t *testing.T, ask shimwire.LauncherSavedReport) shimwire.LauncherSavedReportAnswer {
	t.Helper()
	if err := p.write.WriteFrame(ask); err != nil {
		t.Fatalf("the connection did not take a saved report: %v", err)
	}
	return answerOf[shimwire.LauncherSavedReportAnswer](t, p)
}

func TestASavedReportGetsItsAnswerUnderItsID(t *testing.T) {
	t.Parallel()
	const file = `{"kind":"report","body":"<b>"}`
	receipt := "{\"id\": \"r1\"}\n"
	peer := serveSavedReports(t, savedReportRuns{send: func(token claim.Token, got string) (int, string, error) {
		if token != workerToken || got != file {
			return 0, "", errors.New("the daemon got the report " + got + " of " + string(token))
		}
		return 200, receipt, nil
	}})
	answer := peer.savedReport(t, shimwire.LauncherSavedReport{ID: "report-1", Generation: 7, Request: json.RawMessage(file)})
	if want := (shimwire.LauncherSavedReportAnswer{ID: "report-1", Status: 200, Body: receipt}); answer != want {
		t.Fatalf("the answer is %+v, want %+v", answer, want)
	}
}

func TestASavedReportWithoutAFinalAnswerSaysWhy(t *testing.T) {
	t.Parallel()
	away := savedReportRuns{send: func(claim.Token, string) (int, string, error) { return 0, "", errors.New("Dispatch is away") }}
	whole := shimwire.LauncherSavedReport{ID: "report-1", Generation: 7, Request: json.RawMessage("{}")}
	for name, tc := range map[string]struct {
		runs AgentRuns
		ask  shimwire.LauncherSavedReport
		says string
	}{
		"the daemon has none":           {away, whole, "Dispatch is away"},
		"the line lacks its generation": {away, shimwire.LauncherSavedReport{ID: "report-1", Request: json.RawMessage("{}")}, "generation"},
		"the daemon sends no reports":   {nil, whole, errReportsNotSent.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			peer := serveSavedReports(t, tc.runs)
			for range 2 {
				answer := peer.savedReport(t, tc.ask)
				if answer.ID != "report-1" || answer.Status != 0 || answer.Body != "" || !strings.Contains(answer.Error, tc.says) {
					t.Fatalf("the answer is %+v, want an error that says %q and nothing that looks final", answer, tc.says)
				}
			}
		})
	}
}

func TestAReceiptThatFitsNoLineComesWithoutTheReport(t *testing.T) {
	t.Parallel()
	receipt := report.Receipt{ID: "r1", Issue: "LEGION-209", Run: "a1", Launch: 3, Session: "ses-1", Status: "historical", Reason: "retired",
		Facts: report.Facts{Summary: "Done.", Body: strings.Repeat("<", shimwire.MaxFrameBytes/7)}}
	whole, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	peer := serveSavedReports(t, savedReportRuns{send: func(claim.Token, string) (int, string, error) { return 200, string(whole), nil }})
	for range 2 {
		answer := peer.savedReport(t, shimwire.LauncherSavedReport{ID: "report-1", Generation: 7, Request: json.RawMessage("{}")})
		var got report.Receipt
		if err := json.Unmarshal([]byte(answer.Body), &got); err != nil || answer.Status != 200 || answer.Error != "" {
			t.Fatalf("the answer has the status %d, the error %q and the body %.80q (%v), want the receipt", answer.Status, answer.Error, answer.Body, err)
		}
		want := receipt
		want.Facts = report.Facts{}
		if got.ID != want.ID || got.Launch != want.Launch || got.Status != want.Status || got.Reason != want.Reason || got.Body != "" {
			t.Fatalf("the receipt is %+v, want %+v", got, want)
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(answer.Body), &fields); err != nil {
			t.Fatal(err)
		}
		if _, summary := fields["summary"]; summary {
			t.Errorf("the answer %s has an empty summary, and the agent reads that Dispatch took a report without one", answer.Body)
		}
		if where, _ := fields["facts_left_out"].(string); !strings.Contains(where, "/api/v2/issues/LEGION-209/runs/a1/reports/r1") {
			t.Errorf("the answer %s does not say where the facts of the report are", answer.Body)
		}
	}
}

func TestAPodTellsOfTheReportsThatEndWithItsDisk(t *testing.T) {
	t.Parallel()
	takesReports := withOptions(func(o *Options) { o.AgentRuns = savedReportRuns{} })
	g := newRig(t, nil, takesReports)
	pod := g.spawn(workerSpec(t)).Sandbox
	roles := templateRoles(g.sandbox(pod.Name))
	if !slices.Contains(roles, claim.RoleTester) || !slices.Contains(roles, claim.RoleImplementer) {
		t.Fatalf("the pod of the issue has the roles %v, want a tester and an implementer among them", roles)
	}
	runs := shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1}}
	for name, tc := range map[string]struct {
		told    map[claim.Role]shimwire.LauncherState
		gone    []claim.Role
		pod     string
		count   int
		unknown []claim.Role
	}{
		"no report waits": {told: map[claim.Role]shimwire.LauncherState{claim.RoleTester: runs}},
		"with a runner and without one": {told: map[claim.Role]shimwire.LauncherState{
			claim.RoleTester: {UnsentReports: 2}, claim.RoleImplementer: {Child: runs.Child, UnsentReports: 1}}, count: 3},
		"a launcher cannot list them": {told: map[claim.Role]shimwire.LauncherState{
			claim.RoleTester: {UnsentReports: 2}, claim.RoleImplementer: {UnsentReportsUnknown: true}}, count: 2, unknown: []claim.Role{claim.RoleImplementer}},
		"one launcher of the pod is not connected": {gone: []claim.Role{claim.RoleTester}, unknown: []claim.Role{claim.RoleTester}},
		"no launcher of the pod is connected":      {gone: roles, unknown: roles},
	} {
		t.Run(name, func(t *testing.T) {
			for _, role := range roles {
				token := mustToken(t, testProject, testTree, role)
				g.reportLauncher(token, tc.told[role])
				if slices.Contains(tc.gone, role) {
					dropLauncher(t, g, token)
				}
			}
			held := g.r.UnsentReports(testTree, pod.PodUID)
			if held.Count != tc.count || len(held.Unknown) != len(tc.unknown) {
				t.Fatalf("the pod holds %+v, want %d reports and a reason for each of %v", held, tc.count, tc.unknown)
			}
			for _, role := range tc.unknown {
				if !slices.ContainsFunc(held.Unknown, func(why string) bool { return strings.Contains(why, " "+string(role)+" ") }) {
					t.Errorf("nothing of %q names the %s", held.Unknown, role)
				}
			}
		})
	}
	if held := g.r.UnsentReports(testTree, "another-pod"); held.Count != 0 || len(held.Unknown) != 1 {
		t.Errorf("a pod that is not there holds %+v, want one reason why nobody knows", held)
	}

	for _, role := range roles {
		g.reportLauncher(mustToken(t, testProject, testTree, role), shimwire.LauncherState{})
	}
	g.reportLauncher(workerToken, shimwire.LauncherState{UnsentReports: 2})
	forgetPodContainers(t, g, g.r, pod.Name)
	if held := g.r.UnsentReports(testTree, pod.PodUID); held.Count != 2 || len(held.Unknown) != 0 {
		t.Errorf("a pod whose stored template lost its roles holds %+v, want the 2 reports of the tester, which the pod itself names", held)
	}
	forgetRoleFlags(t, g, g.r, pod.Name)
	if held := g.r.UnsentReports(testTree, pod.PodUID); held.Count != 0 || len(held.Unknown) != 1 {
		t.Errorf("neither the pod nor its stored template names a role, and the pod holds %+v, want one reason why nobody knows", held)
	}

	kept := newRig(t, nil, takesReports, withOptions(keptVolumes(SandboxMicroVM)))
	spec := workerSpec(t)
	pod = kept.spawn(spec).Sandbox
	kept.reportLauncher(spec.Claim, shimwire.LauncherState{UnsentReports: 1})
	if held := kept.r.UnsentReports(testTree, pod.PodUID); held.Count != 0 || len(held.Unknown) != 0 {
		t.Errorf("the volume outlives the pod, and the pod holds %+v, want nothing", held)
	}
}

func TestALaunchReplacesNoLivePodWhoseDiskHoldsReports(t *testing.T) {
	t.Parallel()
	takesReports := func(o *Options) { o.AgentRuns = savedReportRuns{} }
	unbound := func(t *testing.T) (*rig, runtime.Locator, runtime.SpawnSpec) {
		g := newRig(t, nil, withOptions(takesReports))
		old := g.spawn(workerSpec(t))
		editSecret(g, roleSecretName(old.Sandbox.Name, claim.RoleReviewer), func(s *corev1.Secret) {
			s.Annotations[launcherPodUIDAnnotation] = "uid-another-pod"
		})
		return g, old, testSpec(t, otherToken, claim.RoleReviewer, testTree)
	}
	moved := func(t *testing.T) (*rig, runtime.Locator, runtime.SpawnSpec) {
		g := newRig(t, nil, withOptions(takesReports))
		old := g.spawn(workerSpec(t))
		restartedOver(t, g, old, func(o *Options) { takesReports(o); moveStream(o) })
		return g, old, testSpec(t, otherToken, claim.RoleReviewer, testTree)
	}
	for name, tc := range map[string]struct {
		pod    func(*testing.T) (*rig, runtime.Locator, runtime.SpawnSpec)
		tester shimwire.LauncherState
		gone   bool
		says   string
		stays  bool
	}{
		"an unbound launcher, and a report waits":      {pod: unbound, tester: shimwire.LauncherState{UnsentReports: 1}, says: "1 unsent report", stays: true},
		"an address that moved, and a report waits":    {pod: moved, tester: shimwire.LauncherState{UnsentReports: 1}, says: "1 unsent report", stays: true},
		"an unbound launcher, and a launcher is away":  {pod: unbound, gone: true, says: "the launcher of the tester is not connected"},
		"an address that moved, and nobody lists them": {pod: moved, tester: shimwire.LauncherState{UnsentReportsUnknown: true}, says: "the launcher of the tester cannot list its reports"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, old, spec := tc.pod(t)
			g.launcher(spec.Claim)
			roles := templateRoles(g.sandbox(old.Sandbox.Name))
			tell := func(tester shimwire.LauncherState) {
				for _, role := range roles {
					state := shimwire.LauncherState{}
					if role == claim.RoleTester {
						state = tester
					}
					g.reportLauncher(mustToken(t, testProject, testTree, role), state)
				}
			}
			tell(tc.tester)
			if tc.gone {
				dropLauncher(t, g, workerToken)
			}
			waits := func() {
				t.Helper()
				_, err := g.r.Spawn(g.ctx, spec)
				var held *runtime.AwaitingPodRound
				if !errors.As(err, &held) || !strings.Contains(held.Reason, old.Sandbox.PodUID) || !strings.Contains(held.Reason, tc.says) {
					t.Fatalf("the launch ended with %v, want it to wait for the pod %s because of %q", err, old.Sandbox.PodUID, tc.says)
				}
				if pod := g.pod(old.Sandbox.Name); pod == nil || string(pod.UID) != old.Sandbox.PodUID {
					t.Fatal("the launch waits, and its pod is gone")
				}
			}
			waits()
			g.advance(unknownReportsBound - time.Second)
			waits()
			g.advance(time.Hour)
			if tc.stays {
				waits()
				tell(shimwire.LauncherState{})
			}
			next, err := g.r.Spawn(g.ctx, spec)
			if err != nil || next.Sandbox.PodUID == old.Sandbox.PodUID {
				t.Fatalf("nothing holds the pod any more, and the launch ended with %+v, %v; want a new pod", next, err)
			}
		})
	}
}
