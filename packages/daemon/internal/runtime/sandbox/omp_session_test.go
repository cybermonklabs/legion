package sandbox

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const recordedSessionID = "019a2b3c-4d5e-7f60-8a71-92b3c4d5e6f7"

const unnamedSession = ompSessionsDir + "/--legion-workspaces-sjawhar-legion-smoke-legion-208--/recorded.jsonl"

func sessionOf(file string) string {
	return ompSessionOf(runtime.SpawnSpec{ResumeSessionFile: file}).session
}

func resumeAt(spec runtime.SpawnSpec, file, id string) runtime.SpawnSpec {
	spec.Generation, spec.BootToken, spec.ResumeSessionFile, spec.ResumeSessionID = 2, "boot-"+string(spec.Claim)+"-g2", file, id
	return spec
}

func TestAFreshOhMyPiRoleLeavesItsSessionToItsAgent(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, exchangeKeyed())
	loc := g.spawn(workerSpec(t))
	if got := lastStart(t, g, workerToken).Agent.Conversation; got != "" {
		t.Errorf("a fresh launch is ordered to go on with %q, want no conversation", got)
	}
	if chosen, named := g.r.LaunchSession(loc); named {
		t.Errorf("LaunchSession(%s) = %q before the agent told its session, want none", loc.Incarnation, chosen)
	}

	resumed, err := g.r.Resume(g.ctx, &loc, resumeAt(workerSpec(t), resumeSession, recordedSessionID))
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	start := lastStart(t, g, workerToken)
	if got := start.Agent.Conversation; got != recordedSessionID {
		t.Errorf("the resumed launch is ordered to go on with %q, want %q", got, recordedSessionID)
	}
	if words := fmt.Sprint(start.Argv, start.Agent); strings.Contains(words, resumeSession) {
		t.Errorf("the resumed launch names the recorded path in %s, want the session's id alone", words)
	}
	if session, named := g.r.LaunchSession(resumed); !named || session != recordedSessionID {
		t.Errorf("LaunchSession of the resumed launch = %q, %t; want the id it resumes, %s", session, named, recordedSessionID)
	}
}

func TestATradingLaunchResumesASessionRecordedWithNoFileByItsID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		options []rigOption
		byAgent bool
	}{
		{"through a launcher that looks the id up", []rigOption{exchangeKeyed(), withResumesBySession()}, false},
		{"through the agent's own lookup", []rigOption{exchangeKeyed()}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, tc.options...)
			first := g.spawn(workerSpec(t))
			spec := byIDSpec(t)
			spec.ResumeByAgent = tc.byAgent
			resumed, err := g.r.Resume(g.ctx, &first, spec)
			if err != nil {
				t.Fatalf("Resume of session %s by its id: %v", resumeSessionID, err)
			}
			start := lastStart(t, g, workerToken)
			if got, want := start.Agent.Conversation, resumeSessionID; got != want {
				t.Errorf("the agent command names its session as %q, want %q alone", got, want)
			}
			if err := start.Validate(); err != nil {
				t.Errorf("the launcher refuses the start command: %v", err)
			}
			if session, named := g.r.LaunchSession(resumed); !named || session != resumeSessionID {
				t.Errorf("LaunchSession of the resumed launch = %q, %t; want the recorded session %s", session, named, resumeSessionID)
			}
		})
	}
}

func TestATradingResumeOfARecordedSessionIDIsNeverRefusedForAFileItHasNot(t *testing.T) {
	t.Parallel()
	const id = "-" + resumeSessionID
	untraded := newRig(t, nil, withResumesBySession())
	first := untraded.spawn(workerSpec(t))
	spec := byIDSpec(t)
	spec.ResumeSession = id
	if _, err := untraded.r.Resume(untraded.ctx, &first, spec); err != nil {
		t.Fatalf("the control: a pod that trades nothing refuses the resume of session %q: %v", id, err)
	}
	if got, want := lastStart(t, untraded, workerToken).Agent.Conversation, id; got != want {
		t.Fatalf("the control: a pod that trades nothing names its session as %q, want %q", got, want)
	}

	g := newRig(t, nil, exchangeKeyed(), withResumesBySession())
	first = g.spawn(workerSpec(t))
	resumed, err := g.r.Resume(g.ctx, &first, spec)
	if err != nil {
		t.Fatalf("a pod that trades refuses the resume of the recorded session %q, which it must start as `--resume=%s`: %v", id, id, err)
	}
	if got, want := lastStart(t, g, workerToken).Agent.Conversation, id; got != want {
		t.Errorf("a pod that trades names its session as %q, want %q", got, want)
	}
	if session, named := g.r.LaunchSession(resumed); !named || session != id {
		t.Errorf("LaunchSession of the resumed launch = %q, %t; want the recorded session %s", session, named, id)
	}
}

func TestAnOldClaimResumesByTheIdInItsFileName(t *testing.T) {
	t.Parallel()
	const id = "0198f3a2-6b7c-7d8e-9f01-23456789abcd"
	file := ompSessionsDir + "/--legion-workspaces-sjawhar-legion-smoke-legion-208--/2026-09-23T12-00-00-000Z_" + id + ".jsonl"
	g := newRig(t, nil, exchangeKeyed())
	spec := workerSpec(t)
	loc := g.spawn(spec)
	resumed, err := g.r.Resume(g.ctx, &loc, resumeAt(spec, file, ""))
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	start := lastStart(t, g, workerToken)
	if got, want := start.Agent.Conversation, id; got != want {
		t.Errorf("the resumed launch's agent command names its session as %q, want %q", got, want)
	}
	if session, named := g.r.LaunchSession(resumed); !named || session != id {
		t.Errorf("LaunchSession of the resumed launch = %q, %t; want the id its file's name gives, %s", session, named, id)
	}

	for _, unnamed := range []string{
		unnamedSession,
		ompSessionsDir + "/--legion-workspaces-sjawhar-legion-smoke-legion-208--/2026-09-23T12-00-00-000Z_.jsonl",
	} {
		next := resumeAt(spec, unnamed, "")
		next.Generation, next.BootToken = 3, "boot-tester-g3"
		if _, err := g.r.Resume(g.ctx, &resumed, next); err == nil || !strings.Contains(err.Error(), unnamed) {
			t.Errorf("Resume from %s, whose name gives no id = %v, want a refusal naming the file", unnamed, err)
		}
		if start := lastStart(t, g, workerToken); start.Generation != 2 {
			t.Errorf("the refused resume from %s sent generation %d's start command, want none sent", unnamed, start.Generation)
		}
	}
}

func TestAResumedIdNoParserCanMisreadIsTheOnlyOnePassed(t *testing.T) {
	t.Parallel()
	dir := ompSessionsDir + "/--legion-workspaces-sjawhar-legion-smoke-legion-208--/"
	g := newRig(t, nil, exchangeKeyed())
	spec := workerSpec(t)
	loc := g.spawn(spec)
	for _, tc := range []struct{ name, file, id, fault string }{
		{"a recorded id that is a flag", resumeSession, "--help", "begins with -"},
		{"a recorded id of a lone dash", resumeSession, "-", "begins with -"},
		{"a recorded id holding a space", resumeSession, "ses tester", "holds white space"},
		{"a recorded id holding a tab", resumeSession, "ses\ttester", "holds white space"},
		{"a recorded id holding a line separator", resumeSession, "ses\u2028tester", "holds white space"},
		{"a recorded id holding an escape", resumeSession, "ses\x1b[2Jtester", "holds a control character"},
		{"a recorded id holding a NUL", resumeSession, "ses\x00tester", "holds a control character"},
		{"the id of a file's name that is a flag", dir + "2026-09-23T12-00-00-000Z_--version.jsonl", "", "begins with -"},
	} {
		_, err := g.r.Resume(g.ctx, &loc, resumeAt(spec, tc.file, tc.id))
		if err == nil || !strings.Contains(err.Error(), string(workerToken)) || !strings.Contains(err.Error(), tc.fault) {
			t.Errorf("%s: Resume = %v, want a refusal naming %s and that the id %s", tc.name, err, workerToken, tc.fault)
		}
		if start := lastStart(t, g, workerToken); start.Generation != 1 {
			t.Errorf("%s: the refused resume sent generation %d's start command, want none sent", tc.name, start.Generation)
		}
	}
	if _, err := g.r.Resume(g.ctx, &loc, resumeAt(spec, resumeSession, recordedSessionID)); err != nil {
		t.Fatalf("Resume by the id %s, of a session id's shape: %v", recordedSessionID, err)
	}
	if got, want := lastStart(t, g, workerToken).Agent.Conversation, recordedSessionID; got != want {
		t.Errorf("the resume by a well-formed id names its session as %q, want %q", got, want)
	}
}

func TestNothingChangesWithoutTheKey(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range manifestCases(t) {
		if tc.agentSecrets != nil && tc.agentSecrets.ExchangeAudience != "" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			tc.apply(r)
			checkGolden(t, name, manifestOf(t, r, tc.spec))
		})
	}
	for name, option := range map[string]rigOption{
		"no agent_secrets block":         withOptions(func(*Options) {}),
		"a block that names no audience": withOptions(enrolledWith(keptBrokerURL)),
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, option)
			spec := workerSpec(t)
			loc := g.spawn(spec)
			if words := lastStart(t, g, workerToken).Agent.Conversation; words != "" {
				t.Errorf("the fresh launch's agent command names its session as %q, want no session word", words)
			}
			if session, named := g.r.LaunchSession(loc); named {
				t.Errorf("LaunchSession(%s) = %q, want none", loc.Incarnation, session)
			}
			for _, resume := range []struct{ file, id, refusal string }{{unnamedSession, "", unnamedSession}, {resumeSession, "--help", "begins with -"}} {
				if _, err := g.r.Resume(g.ctx, &loc, resumeAt(spec, resume.file, resume.id)); err == nil || !strings.Contains(err.Error(), resume.refusal) {
					t.Errorf("Resume from %s with the recorded id %q = %v, want a refusal that says %q", resume.file, resume.id, err, resume.refusal)
				}
			}
			if recorded := launchSessions(g.r); len(recorded) != 0 {
				t.Errorf("the runtime recorded %+v, want nothing", recorded)
			}
		})
	}
}

func TestAKeptPodWithoutTheExchangeIdentityResumesByTheRecordedID(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(enrolledWith(keptBrokerURL)))
	spec := workerSpec(t)
	loc := g.spawn(spec)
	r2 := secondRuntime(t, g, func(o *Options) {
		o.AgentSecrets = &AgentSecrets{URL: keptBrokerURL, Audience: "agent-secrets", TokenExpiry: time.Hour, ExchangeAudience: testExchangeAudience}
	})()
	g.connectRunning(workerToken, loc.Sandbox.Generation)
	g.eventually("the tester's launcher to report its child to the restarted daemon", func() bool {
		state, connected := r2.launchers.State(workerToken, loc.Sandbox.PodUID)
		return connected && state.Child != nil
	})
	kept, err := r2.Resume(g.ctx, &loc, resumeAt(spec, resumeSession, recordedSessionID))
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("Resume replaced the pod; this test is about the pod a launch keeps")
	}
	if found := exchangeTokenVolumes(g.pod(loc.Sandbox.Name).Spec, testExchangeAudience); len(found) > 0 {
		t.Fatalf("the kept pod projects %+v, so it does carry the identity and the case proves nothing", found)
	}
	start := lastStart(t, g, workerToken)
	if got := start.Agent.Conversation; got != recordedSessionID {
		t.Errorf("the resumed role in the kept pod is ordered to go on with %q, want %q", got, recordedSessionID)
	}
	if session, named := r2.LaunchSession(kept); !named || session != recordedSessionID {
		t.Errorf("LaunchSession of the resumed role in the kept pod = %q, %t; want %q", session, named, recordedSessionID)
	}
	for _, tc := range []struct{ name, file, id, refusal string }{
		{"a claim that recorded no id, whose file's name gives none", unnamedSession, "", unnamedSession},
		{"a claim whose recorded id reads as a flag", resumeSession, "--help", "begins with -"},
	} {
		next := resumeAt(spec, tc.file, tc.id)
		next.Generation, next.BootToken = 3, "boot-tester-g3"
		if _, err := r2.Resume(g.ctx, &kept, next); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("%s: Resume into the kept pod = %v, want a refusal that says %q", tc.name, err, tc.refusal)
		}
	}
}
