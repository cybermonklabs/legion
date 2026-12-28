package launcher

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/memoryguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

const (
	ctlAdopted = 1600 + iota
	ctlAdoptedHelper
	ctlAdoptedSecretsCopy
	ctlAdoptedSecretsRun
	ctlAdoptedSecretsRenew
)

func TestAReapingControllerShimsAdoptedOrphansAreNotSpared(t *testing.T) {
	t.Parallel()
	pod := controllerTree(t, nil)
	pod.add(
		guardProcess{pid: ctlAdopted, ppid: ctlShim, exe: "/usr/bin/node", args: []string{"node", "dev-server.js"}},
		guardProcess{pid: ctlAdoptedHelper, ppid: ctlShim, exe: controllerOmp, args: []string{controllerOmp, "__omp_worker_lsp_mux"}},
		guardProcess{pid: ctlAdoptedSecretsCopy, ppid: ctlShim, exe: "/tmp/agent-secrets", args: []string{"agent-secrets", shimwire.AgentSecretsRenew}},
		guardProcess{pid: ctlAdoptedSecretsRun, ppid: ctlShim, exe: controllerSecrets, args: []string{"agent-secrets", "run", "--", "make"}},
		guardProcess{pid: ctlAdoptedSecretsRenew, ppid: ctlShim, exe: controllerSecrets, args: []string{"agent-secrets", shimwire.AgentSecretsRenew}},
	)
	m, _ := controllerManager()
	classes := newControllerClassifier(m, &pidGuard{pids: map[int]bool{ctlHeld: true}}, guardSelf).classify(scanTable(t, pod))
	for _, tc := range []struct {
		pid             int
		spared, session bool
		what            string
	}{
		{ctlShim, true, true, "the shim"},
		{ctlOmp, true, true, "Oh My Pi, the shim's oldest child"},
		{ctlRenewer, true, true, "the secrets renewer"},
		{ctlKeygen, true, true, "the secrets keygen"},
		{ctlBroker, true, false, "the daemon broker, a helper under Oh My Pi"},
		{ctlAdopted, false, false, "an adopted orphan, a dev server"},
		{ctlAdoptedHelper, false, false, "an adopted Oh My Pi helper whose parent died"},
		{ctlAdoptedSecretsCopy, false, false, "an adopted copy of the secrets binary's name and arguments"},
		{ctlAdoptedSecretsRun, false, false, "the real secrets binary, adopted, run as something else"},
		{ctlAdoptedSecretsRenew, true, true, "the real secrets binary, adopted, run as renew: the rule's cost"},
	} {
		want := memoryguard.Class{Role: "controller", Protected: tc.spared, Session: tc.session}
		if got := classes[tc.pid]; got != want {
			t.Errorf("%s (pid %d): %+v, want %+v", tc.what, tc.pid, got, want)
		}
	}
}
