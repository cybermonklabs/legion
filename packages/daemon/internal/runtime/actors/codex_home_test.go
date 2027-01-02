package actors

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// withCodex gives the rig's roles the Responses gateway and the model-token route a Codex start
// names.
func withCodex(o *Options) {
	o.Start.Codex = actorstart.Codex{BaseURL: "https://models.legion.example/v1", Model: "openai/gpt-5.5"}
	o.Start.ModelToken = actorstart.ModelToken{Route: "https://model-token.egress.legion.example", CAFile: "/etc/legion/egress/ca.pem"}
}

// A Codex start that continues its session home, a resume from a session file or a start whose
// home an earlier generation made, is refused in an actor whose record was just created, with the
// error the Agent Sandbox runtime gives a Codex resume into a pod on a new volume: the actor never
// ran, so its volume holds no Codex home. The refusal resumes no actor and sends no start. Once the
// actor has run, the same start goes. The control is an actor relaunch with no such guard: the
// start into the new actor then resumes it and sends its frame, and the test fails there.
func TestACodexResumeIntoANewActorIsRefusedAsOnANewVolume(t *testing.T) {
	t.Parallel()
	g := newRig(t, withCodex)
	home := g.spec(testIssue, claim.RoleImplementer, 2)
	home.Backend, home.CodexHomeGeneration = runtime.BackendCodex, 1
	resume := g.spec(testIssue, claim.RoleImplementer, 3)
	resume.Backend = runtime.BackendCodex
	resume.ResumeSessionFile = launcher.RoleStateHome("implementer") + "/codex/" + string(resume.Claim) +
		"/1/sessions/2026/12/31/rollout-2026-12-31T10-00-00-1fb92f99-dfff-49ec-ac68-fec98eb307eb.jsonl"
	resume.ResumeSessionID = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
	for name, start := range map[string]func() error{
		"a start whose Codex home generation 1 made": func() error { _, err := g.r.Spawn(g.ctx, home); return err },
		"a resume from a Codex session file":         func() error { _, err := g.r.Resume(g.ctx, nil, resume); return err },
	} {
		err := start()
		if err == nil || !strings.Contains(err.Error(), "keep the Codex session home: its issue volume cannot be reused: ") {
			t.Fatalf("%s into a new actor = %v, want the Codex session home refused", name, err)
		}
		if !errors.Is(err, runtime.ErrNoProcessStarted) {
			t.Errorf("%s into a new actor = %v, want runtime.ErrNoProcessStarted", name, err)
		}
	}
	if resumes := g.resumes.Load(); resumes != 0 {
		t.Errorf("the refused Codex starts resumed the new actor %d times, want none", resumes)
	}
	for _, spec := range []runtime.SpawnSpec{home, resume} {
		if _, started := g.launcherStart(spec.Claim, spec.Generation); started {
			t.Errorf("the refused Codex start of generation %d sent a start frame", spec.Generation)
		}
	}

	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleArchitect, 1)); err != nil {
		t.Fatalf("an Oh My Pi start in the new actor = %v, want it started", err)
	}
	if owner := g.owner(testIssue); len(owner.Volumes) == 0 {
		t.Fatalf("the actor's record names no volume after it ran: %+v", owner)
	}
	if _, err := g.r.Spawn(g.ctx, home); err != nil {
		t.Fatalf("the Codex start into the actor that ran = %v, want it started", err)
	}
	testwait.Until(t, "the Codex start's frame in the actor that ran", func() (shimwire.LauncherStart, bool) {
		return g.launcherStart(home.Claim, home.Generation)
	})
}
