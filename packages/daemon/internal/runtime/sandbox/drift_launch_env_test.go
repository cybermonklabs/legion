package sandbox

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

func TestAKeptPodWithoutTheEnrollmentTellsItsRoleOfNoBroker(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	loc := g.spawn(spec)
	broker := AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
	r2 := secondRuntime(t, g, func(o *Options) { o.AgentSecrets = &broker })()
	g.connectRunning(workerToken, loc.Sandbox.Generation)
	g.eventually("the tester's launcher to report its child to the restarted daemon", func() bool {
		state, connected := r2.launchers.State(workerToken, loc.Sandbox.PodUID)
		return connected && state.Child != nil
	})
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	kept, err := r2.Resume(g.ctx, &loc, spec)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("Resume replaced the drifted pod; this test is about the pod a launch keeps")
	}
	start := lastStart(t, g, workerToken)
	if slices.Contains(start.Argv, "--agent-secrets-key-dir") {
		t.Fatalf("the start carries the agent-secrets flags, so this pod does carry the enrollment and the case proves nothing")
	}
	env := startEnv(start)
	for _, name := range []string{"AGENT_SECRETS_URL", "AGENT_SECRETS_KEY_DIR"} {
		if value, named := env[name]; named && value != "" {
			t.Errorf("the role's generation is told %s=%q while its start enrols it with nothing and its pod mounts no %s; an agent reads those two to decide it holds a broker",
				name, value, roleVolume(claim.SlotVolumeAgentSecretsKey, claim.RoleTester))
		}
	}
}

const (
	keptBrokerURL  = "https://secrets.internal.example"
	movedBrokerURL = "https://secrets-next.internal.example"
)

func enrolledWith(url string) func(*Options) {
	return func(o *Options) {
		o.AgentSecrets = &AgentSecrets{URL: url, Audience: "agent-secrets", TokenExpiry: time.Hour}
	}
}

func TestAKeptPodWithoutTheEnrollmentRecordsNoBrokerForItsGeneration(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, enrolledWith(keptBrokerURL))
	kept := resumeTester(t, g, r2, loc)
	if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("Resume replaced the drifted pod; this test is about the pod a launch keeps")
	}
	s := g.sandbox(loc.Sandbox.Name)
	if s == nil {
		t.Fatalf("the issue sandbox %s is absent", loc.Sandbox.Name)
	}
	var record addressRecord
	if err := json.Unmarshal([]byte(s.Annotations[addressesAnnotation(claim.RoleTester)]), &record); err != nil {
		t.Fatalf("read the tester's address record %q: %v", s.Annotations[addressesAnnotation(claim.RoleTester)], err)
	}
	if record.Generation != kept.Sandbox.Generation {
		t.Fatalf("the record is of generation %d, want the generation %d this launch started", record.Generation, kept.Sandbox.Generation)
	}
	i := slices.IndexFunc(record.Addresses, func(a recordedAddress) bool { return a.Variable == "AGENT_SECRETS_URL" })
	if i < 0 {
		t.Fatalf("the record %+v names no AGENT_SECRETS_URL at all, which reads as (unrecorded) and so as moved", record.Addresses)
	}
	if held := record.Addresses[i]; held.Name != "(unset)" || held.SHA256 != addressDigest("") {
		t.Errorf("the record holds AGENT_SECRETS_URL %+v, want it unset: the generation it records was started with no broker and its pod mounts no %s",
			held, roleVolume(claim.SlotVolumeAgentSecretsKey, claim.RoleTester))
	}
}

func TestAKeptPodsGenerationIsNotStaleWhenTheBrokerItNeverHeldMoves(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, enrolledWith(keptBrokerURL))
	kept := resumeTester(t, g, r2, loc)
	if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("Resume replaced the drifted pod; this test is about the pod a launch keeps")
	}
	r3 := restartedOver(t, g, kept, enrolledWith(movedBrokerURL))
	if obs := readopt(t, g.ctx, r3, kept)[0]; obs.Kind != runtime.Alive {
		t.Errorf("%s (%s), want Alive: the operator moved the broker from %s to %s, and the tester's generation was handed neither",
			obs.Kind, obs.Detail, keptBrokerURL, movedBrokerURL)
	}
}
