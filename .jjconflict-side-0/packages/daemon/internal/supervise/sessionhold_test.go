package supervise

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestARefusedSessionIsNeverEnrolled(t *testing.T) {
	t.Parallel()
	t.Run("a registration of another claim's session", func(t *testing.T) {
		h := newHarness(t)
		broker := h.withSecrets()
		h.store.setHold(sessionID(session), "legion-legion-LEGION-209-tester")
		h.launch()
		h.helloWithIdentity()
		err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
			CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
		var refusal claim.Refusal
		if !errors.As(err, &refusal) || refusal != claim.SessionHeldRefusal(session) {
			t.Fatalf("registering the tester's session = %v, want %v", err, claim.SessionHeldRefusal(session))
		}
		if enrolled := broker.enrolled(); len(enrolled) != 0 {
			t.Fatalf("the refused registration enrolled %+v, the session of legion-legion-LEGION-209-tester", enrolled)
		}
		if c := h.claim(); c.Session != "" || c.SessionFile != "" || c.CapabilityHash != nil || c.State != StateShimConnected {
			t.Fatalf("the refused registration left the claim %s recording %q, %q and capability %x", c.State, c.Session, c.SessionFile, c.CapabilityHash)
		}

		h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: "ses_fresh", SessionFile: "/state/sessions/fresh.jsonl",
			CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
		if enrolled := broker.enrolled(); len(enrolled) != 1 || enrolled[0].Session != "ses_fresh" {
			t.Fatalf("the admitted registration enrolled %+v, want one enrollment of ses_fresh", enrolled)
		}
		if holder, _ := h.store.holdOf(sessionID("ses_fresh")); holder != h.token {
			t.Fatalf("ses_fresh is held for %q, want %s", holder, h.token)
		}
	})

	t.Run("a registration of another claim's session with no secrets broker", func(t *testing.T) {
		h := newHarness(t)
		if h.deps.Secrets != nil {
			t.Fatal("the harness has a secrets broker; this row needs none")
		}
		h.store.setHold(sessionID(session), "legion-legion-LEGION-209-tester")
		h.launch()
		h.helloWithIdentity()
		err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
			CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
		var refusal claim.Refusal
		if !errors.As(err, &refusal) || refusal != claim.SessionHeldRefusal(session) {
			t.Fatalf("registering the tester's session with no broker = %v, want %v", err, claim.SessionHeldRefusal(session))
		}
		if c := h.claim(); c.Session != "" || c.SessionFile != "" || c.CapabilityHash != nil {
			t.Fatalf("the refused registration left the claim recording %q, %q and capability %x", c.Session, c.SessionFile, c.CapabilityHash)
		}
	})

	t.Run("a re-registration of a session another claim holds", func(t *testing.T) {
		h := newHarness(t)
		broker := h.withSecrets()
		h.reach(StateReady)
		h.store.setHold(sessionID(session), "legion-legion-LEGION-209-tester")
		h.restart()
		before := h.claim()
		err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
			SessionFile: "/state/sessions/again.jsonl", CapabilityHash: []byte("again"), PluginContract: h.deps.PluginContract})
		var refusal claim.Refusal
		if !errors.As(err, &refusal) || refusal != claim.SessionHeldRefusal(session) {
			t.Fatalf("re-registering the tester's session = %v, want %v", err, claim.SessionHeldRefusal(session))
		}
		if c := h.claim(); c.State != before.State || c.SessionFile != before.SessionFile || !bytes.Equal(c.CapabilityHash, before.CapabilityHash) {
			t.Fatalf("the refused re-registration left the claim %s recording %q and capability %q; want it %s recording %q and %q, as before",
				c.State, c.SessionFile, c.CapabilityHash, before.State, before.SessionFile, before.CapabilityHash)
		}
		if enrolled := broker.enrolled(); len(enrolled) != 0 {
			t.Fatalf("the refused re-registration reached the broker: %+v", enrolled)
		}
	})

	t.Run("a re-adopted claim's session held for no claim", func(t *testing.T) {
		h := newHarness(t)
		broker := h.withSecrets()
		h.reach(StateReady)
		h.store.setHold(sessionID(session), "")
		h.restart()
		h.helloWithIdentity()
		if enrolled := broker.enrolled(); len(enrolled) != 0 {
			t.Fatalf("enrollments %+v, want none: the re-adopted claim's session is held for no claim", enrolled)
		}
		if c := h.claim(); c.Enrollment != nil {
			t.Fatalf("the re-adopted claim records enrollment %+v", c.Enrollment)
		}
	})

	t.Run("a relaunch of a claim whose session is held for no claim", func(t *testing.T) {
		h := newHarness(t)
		broker := h.withSecrets()
		h.launch()
		h.helloWithIdentity()
		h.register()
		h.ready()
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
		h.store.setHold(sessionID(session), "")
		h.deps.Limits.LaunchFailures = 1
		h.restart()
		resumes := len(h.calls("Resume"))
		err := h.handle(RequestResume{Claim: h.token, By: SuspendedByOperator})
		var refusal claim.Refusal
		if !errors.As(err, &refusal) || refusal != claim.SessionHeldRefusal(session) {
			t.Fatalf("resuming a claim whose session is held for no claim = %v, want %v", err, claim.SessionHeldRefusal(session))
		}
		if calls := h.calls("Resume")[resumes:]; len(calls) != 0 {
			t.Fatalf("the runtime was asked to resume the session held for no claim: %+v", calls)
		}
		if enrolled := broker.enrolled(); len(enrolled) != 1 {
			t.Fatalf("enrollments %+v, want only the first process's", enrolled)
		}
		wantRefusedResume(t, h, err)
	})

	t.Run("a live claim whose session another claim holds is sent nothing", func(t *testing.T) {
		h := newHarness(t)
		broker := h.withSecrets()
		h.launch()
		h.helloWithIdentity()
		h.register()
		h.ready()
		if enrolled := broker.enrolled(); len(enrolled) != 1 {
			t.Fatalf("enrollments %+v, want the first process's one", enrolled)
		}
		enrollment := h.claim().Enrollment
		if enrollment == nil {
			t.Fatal("the first process's claim records no enrollment")
		}
		handed := len(h.conn.Enrollments())
		h.store.setHold(sessionID(session), claim.Token("legion-legion-LEGION-209-tester"))
		h.restart()
		h.helloWithIdentity()
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if got := h.conn.Enrollments(); len(got) != handed {
			t.Fatalf("the new connection was handed enrollments %v, want none beyond the %d before: the claim does not hold %s", got[handed:], handed, session)
		}
		if revoked := broker.revocations(); !slices.Equal(revoked, []string{enrollment.ID}) {
			t.Fatalf("revoked %v, want the enrollment the process still holds, %s: the claim does not hold %s", revoked, enrollment.ID, session)
		}
		if c := h.claim(); c.Enrollment != nil {
			t.Fatalf("the claim still records enrollment %+v after its revocation", *c.Enrollment)
		}
		base := len(h.prompts())
		h.must(RequestDeliver{Claim: h.token, Task: "the task"})
		h.observe(runtime.Alive)
		h.wantPrompts(base)
		if p := h.pending(); p.Task != "the task" || !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending %+v, want the task held back unsent", p)
		}
		if err := h.m.Compact(h.ctx, testCompactInstructions); !errors.Is(err, ErrCompactNotTaken) {
			t.Fatalf("a compaction of the claim's session answered %v, want ErrCompactNotTaken: the claim does not hold %s", err, session)
		}
		if got := h.conn.Compactions(); len(got) != 0 {
			t.Fatalf("compactions %+v were asked of %s, which the claim does not hold", got, session)
		}
		for range 3 {
			h.observe(runtime.Alive)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if enrolled := broker.enrolled(); len(enrolled) != 1 {
			t.Fatalf("enrollments %+v, want no new one", enrolled)
		}
		if lines := h.logs.lines("refused a session another claim recorded first", string(h.token)); len(lines) != 1 {
			t.Fatalf("the refusal was written at Warn %d times over the sweeps, want once:\n%s", len(lines), strings.Join(lines, "\n"))
		}
	})

	revokeLater := func(t *testing.T, restart bool) {
		h := newHarness(t)
		broker := h.withSecrets()
		h.launch()
		h.helloWithIdentity()
		h.register()
		h.ready()
		enrollment := h.claim().Enrollment
		if enrollment == nil {
			t.Fatal("the first process's claim records no enrollment")
		}
		handed := len(h.conn.Enrollments())
		h.store.setHold(sessionID(session), claim.Token("legion-legion-LEGION-209-tester"))
		broker.mu.Lock()
		broker.revokeFails = revokeAttempts
		broker.mu.Unlock()
		h.restart()
		h.helloWithIdentity()
		for attempt := 1; attempt <= revokeAttempts; attempt++ {
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if revoked := broker.revocations(); len(revoked) != 0 {
				t.Fatalf("revoked %v while the broker failed every revocation", revoked)
			}
			if c := h.claim(); c.Enrollment == nil || c.Enrollment.ID != enrollment.ID {
				t.Fatalf("after %d failed revocations the claim records enrollment %+v, want %s kept for the next try", attempt, c.Enrollment, enrollment.ID)
			}
			if got := h.conn.Enrollments(); len(got) != handed {
				t.Fatalf("the new connection was handed enrollments %v while the revocation waits", got[handed:])
			}
			if attempt < revokeAttempts {
				h.observe(runtime.Alive)
			}
		}
		if restart {
			h.restart()
			h.helloWithIdentity()
		} else {
			h.observe(runtime.Alive)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if revoked := broker.revocations(); !slices.Equal(revoked, []string{enrollment.ID}) {
			t.Fatalf("revoked %v once the broker answered, want %s", revoked, enrollment.ID)
		}
		if c := h.claim(); c.Enrollment != nil {
			t.Fatalf("the claim still records enrollment %+v after its revocation", *c.Enrollment)
		}
	}
	t.Run("a revocation the broker fails three times is tried again", func(t *testing.T) { revokeLater(t, false) })
	t.Run("a revocation the broker fails is tried again after a restart", func(t *testing.T) { revokeLater(t, true) })

	t.Run("an id held for no claim, once an operator records this claim as its holder", func(t *testing.T) {
		h := newHarness(t)
		broker := h.withSecrets()
		h.store.setHold(sessionID(session), "")
		h.launch()
		h.helloWithIdentity()
		registration := RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
			CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract}
		var refusal claim.Refusal
		if err := h.handle(registration); !errors.As(err, &refusal) {
			t.Fatalf("registering a session held for no claim = %v, want the refusal", err)
		}
		h.store.setHold(sessionID(session), h.token)
		h.must(registration)
		if enrolled := broker.enrolled(); len(enrolled) != 1 || enrolled[0].Session != session {
			t.Fatalf("the settled registration enrolled %+v, want one enrollment of %s", enrolled, session)
		}
	})
}

type sessionRecorder struct {
	mu          sync.Mutex
	sessions    []string
	releaseErrs []error
	releases    [][]string
}

func (r *sessionRecorder) KeepPodSession(_ context.Context, s PodSession) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions = append(r.sessions, s.Session)
	return func() {}, nil
}

func (r *sessionRecorder) ReleasePodSessions(_ context.Context, names []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releases = append(r.releases, slices.Clone(names))
	if len(r.releaseErrs) == 0 {
		return nil
	}
	err := r.releaseErrs[0]
	r.releaseErrs = r.releaseErrs[1:]
	return err
}

func (r *sessionRecorder) registered() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sessions)
}

func (r *sessionRecorder) released() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.releases)
}

func TestARefusedSessionIsNeverRegistered(t *testing.T) {
	t.Parallel()
	const pod, other = "pod-uid-54", claim.Token("legion-legion-LEGION-209-tester")
	rig := func(t *testing.T) (*harness, *sessionRecorder, func()) {
		t.Helper()
		h := newHarness(t)
		h.withSecrets()
		recorder := &sessionRecorder{}
		h.deps.Registrar = recorder
		h.start(h.store.load(h.token))
		h.rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
			Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: runtime.SandboxIncarnation(pod, 1),
			Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: pod, Container: "roles", Generation: 1},
		}})
		hello := func() {
			t.Helper()
			h.conns.Register(h.token, h.conn)
			h.must(StreamHello{Claim: h.token, Generation: h.generation(), AgentSecrets: &AgentSecretsIdentity{Thumbprint: testIdentity.Thumbprint, PodToken: testIdentity.PodToken}})
		}
		return h, recorder, hello
	}

	t.Run("a launch's chosen session another claim holds", func(t *testing.T) {
		h, recorder, hello := rig(t)
		h.rt.ScriptLaunchSession(h.token, "ses_chosen")
		h.store.setHold(sessionID("ses_chosen"), other)
		h.launch()
		hello()
		h.observe(runtime.Alive)
		if got := recorder.registered(); len(got) != 0 {
			t.Fatalf("registered %v for the pod to trade, want nothing: ses_chosen is held for %s", got, other)
		}
		if holder, _ := h.store.holdOf(sessionID("ses_chosen")); holder != other {
			t.Fatalf("ses_chosen is held for %q, want it still %s's", holder, other)
		}
	})

	t.Run("a re-adopted claim's recorded session another claim holds", func(t *testing.T) {
		h, recorder, hello := rig(t)
		h.launch()
		hello()
		h.register()
		h.ready()
		if got := recorder.registered(); !slices.Equal(got, []string{session}) {
			t.Fatalf("the first process registered %v, want %s once", got, session)
		}
		h.store.setHold(sessionID(session), other)
		h.restart()
		hello()
		h.observe(runtime.Alive)
		if got := recorder.registered(); !slices.Equal(got, []string{session}) {
			t.Fatalf("registered %v, want only the first process's %s: after the restart it is held for %s", got, session, other)
		}
	})

	t.Run("a refused registration asked again at each observation is written once", func(t *testing.T) {
		h, recorder, hello := rig(t)
		h.launch()
		hello()
		h.register()
		h.ready()
		h.store.setHold(sessionID(session), other)
		h.restart()
		hello()
		for range 4 {
			h.observe(runtime.Alive)
		}
		if got := recorder.registered(); !slices.Equal(got, []string{session}) {
			t.Fatalf("registered %v, want only the first process's %s", got, session)
		}
		if lines := h.logs.lines("not registering a session this claim may not take"); len(lines) != 1 {
			t.Fatalf("the refused registration was written at Error %d times over the observations, want once:\n%s", len(lines), strings.Join(lines, "\n"))
		}
	})

	t.Run("a launch's chosen session no claim holds", func(t *testing.T) {
		h, recorder, hello := rig(t)
		h.rt.ScriptLaunchSession(h.token, "ses_chosen")
		h.launch()
		hello()
		h.observe(runtime.Alive)
		if got := recorder.registered(); !slices.Equal(got, []string{"ses_chosen"}) {
			t.Fatalf("registered %v, want ses_chosen once", got)
		}
		if holder, _ := h.store.holdOf(sessionID("ses_chosen")); holder != h.token {
			t.Fatalf("ses_chosen is held for %q, want %s", holder, h.token)
		}
	})

	t.Run("an agent's fresh registration", func(t *testing.T) {
		h, recorder, hello := rig(t)
		h.launch()
		hello()
		if got := recorder.registered(); len(got) != 0 {
			t.Fatalf("registered %v before the agent registered a session", got)
		}
		h.register()
		h.ready()
		h.observe(runtime.Alive)
		if got := recorder.registered(); !slices.Equal(got, []string{session}) {
			t.Fatalf("registered %v, want %s once", got, session)
		}
		if holder, _ := h.store.holdOf(sessionID(session)); holder != h.token {
			t.Fatalf("%s is held for %q, want %s", session, holder, h.token)
		}
	})
}

func TestAClaudeLaunchIsHeldToItsClaim(t *testing.T) {
	t.Parallel()
	const holder = claim.Token("legion-legion-LEGION-209-tester")
	const stolen = "11111111-2222-4333-8444-555555555555"
	transcript := "/legion/state/implementer/claude/projects/-legion-workspaces-acme-widgets-legion-209/" + stolen + ".jsonl"

	t.Run("a registration whose transcript names another claim's Claude session", func(t *testing.T) {
		h := newHarness(t)
		broker := h.withSecrets()
		h.store.setHold(sessionID(stolen), holder)
		h.launch()
		h.helloWithIdentity()
		err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: "22222222-3333-4444-8555-666666666666",
			SessionFile: transcript, CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
		var refusal claim.Refusal
		if !errors.As(err, &refusal) || refusal != claim.SessionHeldRefusal(stolen) {
			t.Fatalf("registering a transcript of %s's Claude session = %v, want %v", holder, err, claim.SessionHeldRefusal(stolen))
		}
		if c := h.claim(); c.Session != "" || c.SessionFile != "" || c.CapabilityHash != nil {
			t.Fatalf("the refused registration left the claim recording %q, %q and capability %x", c.Session, c.SessionFile, c.CapabilityHash)
		}
		if enrolled := broker.enrolled(); len(enrolled) != 0 {
			t.Fatalf("the refused registration enrolled %+v", enrolled)
		}
	})

	t.Run("a relaunch resuming another claim's Claude session", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
		stored := h.store.load(h.token)
		stored.SessionFile = transcript
		if err := h.store.PutClaim(h.ctx, stored); err != nil {
			t.Fatal(err)
		}
		h.store.setHold(sessionID(stolen), holder)
		h.deps.Limits.LaunchFailures = 1
		h.restart()
		resumes := len(h.calls("Resume"))

		err := h.handle(RequestResume{Claim: h.token, By: SuspendedByOperator})
		var refusal claim.Refusal
		if !errors.As(err, &refusal) || refusal != claim.SessionHeldRefusal(stolen) {
			t.Fatalf("resuming a transcript of %s's Claude session = %v, want %v", holder, err, claim.SessionHeldRefusal(stolen))
		}
		if calls := h.calls("Resume")[resumes:]; len(calls) != 0 {
			t.Fatalf("the runtime was asked to resume %s's Claude session: %+v", holder, calls)
		}
		wantRefusedResume(t, h, err)
	})
}

func TestATmuxResumeByNameIsHeldToItsClaim(t *testing.T) {
	t.Parallel()
	const holder = claim.Token("legion-legion-LEGION-209-tester")
	const named = "/legion/state/sessions/--legion-workspaces-legion-209--/holder-session.jsonl"
	const stamped = "/legion/state/sessions/--legion-workspaces-legion-209--/2026-11-16T10-00-00-000Z_ses-stamped.jsonl"
	holdFor := func(h *harness, session, file string) {
		h.t.Helper()
		if holders, err := h.store.HoldSessions(h.ctx, "legion", holder, RecordedHolds(session, file)); err != nil || slices.ContainsFunc(holders, func(c claim.Token) bool { return c != holder }) {
			h.t.Fatalf("hold the tester's session: %v, %v", holders, err)
		}
	}

	for _, tc := range []struct {
		name, holderSession, holderFile, file string
		refused                               Hold
	}{
		{
			name:          "another claim's file under another folder",
			holderSession: "ses_named", holderFile: named,
			file:    "/legion/state/home/.omp/agent/sessions/--pod-workspace--/holder-session.jsonl",
			refused: Hold{Kind: HoldFileName, Name: "holder-session.jsonl"},
		},
		{
			name:          "another timestamp of another claim's session id",
			holderSession: "ses_stamped", holderFile: stamped,
			file:    "/legion/state/sessions/--legion-workspaces-legion-209--/2026-11-16T11-00-00-000Z_ses-stamped.jsonl",
			refused: Hold{Kind: HoldFileID, Name: "ses-stamped"},
		},
	} {
		t.Run("a registration of "+tc.name, func(t *testing.T) {
			h := newHarness(t)
			broker := h.withSecrets()
			holdFor(h, tc.holderSession, tc.holderFile)
			h.launch()
			h.helloWithIdentity()
			err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: "ses_fresh",
				SessionFile: tc.file, CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
			var refusal claim.Refusal
			if !errors.As(err, &refusal) || refusal != claim.SessionHeldRefusal(tc.refused.Name) {
				t.Fatalf("registering %s = %v, want %v", tc.file, err, claim.SessionHeldRefusal(tc.refused.Name))
			}
			if c := h.claim(); c.Session != "" || c.SessionFile != "" || c.CapabilityHash != nil {
				t.Fatalf("the refused registration left the claim recording %q, %q and capability %x", c.Session, c.SessionFile, c.CapabilityHash)
			}
			if enrolled := broker.enrolled(); len(enrolled) != 0 {
				t.Fatalf("the refused registration enrolled %+v", enrolled)
			}
			for _, h2 := range RecordedHolds("ses_fresh", tc.file) {
				if got, held := h.store.holdOf(h2); held && got == h.token {
					t.Fatalf("the refused registration left %s %s held for the claim: a call records all of its names or none", h2.Kind, h2.Name)
				}
			}
		})
	}

	t.Run("a relaunch resuming another claim's file by its name", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
		stored := h.store.load(h.token)
		stored.SessionFile = "/legion/state/home/.omp/agent/sessions/--pod-workspace--/holder-session.jsonl"
		if err := h.store.PutClaim(h.ctx, stored); err != nil {
			t.Fatal(err)
		}
		holdFor(h, "ses_named", named)
		h.deps.Limits.LaunchFailures = 1
		h.restart()
		resumes := len(h.calls("Resume"))

		err := h.handle(RequestResume{Claim: h.token, By: SuspendedByOperator})
		var refusal claim.Refusal
		if !errors.As(err, &refusal) || refusal != claim.SessionHeldRefusal("holder-session.jsonl") {
			t.Fatalf("resuming a file of the tester's name = %v, want the refusal of its name", err)
		}
		if calls := h.calls("Resume")[resumes:]; len(calls) != 0 {
			t.Fatalf("the runtime was asked to resume the tester's session: %+v", calls)
		}
		wantRefusedResume(t, h, err)
	})

	t.Run("this claim's own file, carried to another folder", func(t *testing.T) {
		h := newHarness(t)
		h.launch()
		h.connect()
		h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: "ses_own",
			SessionFile:    "/pod/home/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_own.jsonl",
			CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
		h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: "ses_own"})
		h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: "ses_own",
			SessionFile:    "/legion/state/sessions/--w--/2026-11-16T10-00-00-000Z_ses_own.jsonl",
			CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
		if c := h.claim(); c.SessionFile != "/legion/state/sessions/--w--/2026-11-16T10-00-00-000Z_ses_own.jsonl" {
			t.Fatalf("the claim records %q, want its carried file", c.SessionFile)
		}
	})
}

func TestAnUnansweredHoldAtAResumeChargesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	h.deps.Limits.LaunchFailures = 1
	h.restart()
	h.store.fail("HoldSessions", errors.New("connection refused"))
	resumes := len(h.calls("Resume"))

	if err := h.handle(RequestResume{Claim: h.token, By: SuspendedByOperator}); !errors.Is(err, errHoldUnanswered) {
		t.Fatalf("resuming with the store not answering the hold = %v, want errHoldUnanswered", err)
	}
	if c := h.claim(); c.State != StateLaunching || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the claim is %s with %d launch failures charged, want it launching with none", c.State, c.Budgets.LaunchFailures)
	}
	if calls := h.calls("Resume")[resumes:]; len(calls) != 0 {
		t.Fatalf("the runtime was asked to resume before the session was held: %+v", calls)
	}

	h.store.fail("HoldSessions", nil)
	h.advance(testProbe)
	if calls := h.calls("Resume")[resumes:]; len(calls) != 1 || calls[0].Spec.ResumeSessionFile != sessionFile {
		t.Fatalf("the retry at the probe interval resumed %+v, want the claim's own session once", calls)
	}
	if c := h.claim(); c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the claim has %d launch failures charged after the retry, want none", c.Budgets.LaunchFailures)
	}
}

func TestAClaimAtTheCapOfHeldNamesIsRefusedANewSession(t *testing.T) {
	t.Parallel()
	register := func(h *harness) error {
		return h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
			CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
	}
	names := len(RecordedHolds(session, sessionFile))

	t.Run("a registration one name past the cap", func(t *testing.T) {
		h := newHarness(t)
		broker := h.withSecrets()
		h.store.fillHolds(h.token, MaxHeldNamesPerClaim-names+1)
		h.launch()
		h.helloWithIdentity()
		err := register(h)
		var refusal claim.Refusal
		if !errors.As(err, &refusal) || refusal != claim.HeldNamesCapRefusal(MaxHeldNamesPerClaim) || refusal.Status != http.StatusConflict {
			t.Fatalf("registering a session past the cap = %v, want %v", err, claim.HeldNamesCapRefusal(MaxHeldNamesPerClaim))
		}
		if c := h.claim(); c.Session != "" || c.SessionFile != "" || c.CapabilityHash != nil {
			t.Fatalf("the refused registration left the claim recording %q, %q and capability %x", c.Session, c.SessionFile, c.CapabilityHash)
		}
		if enrolled := broker.enrolled(); len(enrolled) != 0 {
			t.Fatalf("the refused registration enrolled %+v", enrolled)
		}
		if got, want := h.store.heldBy(h.token), MaxHeldNamesPerClaim-names+1; got != want {
			t.Fatalf("the claim holds %d names after the refusal, want the %d it held before", got, want)
		}
		lines := h.records.of(heldNamesCapLine)
		if len(lines) != 1 {
			t.Fatalf("the refusal was logged %d times, want once", len(lines))
		}
		want := "legion claims release-names --claim " + string(h.token) + " --operator-token-file <the daemon's operator_token_file>"
		if release, ok := lines[0].attr("release"); !ok || release.String() != want {
			t.Fatalf("the refusal's line gives the release %v, want %q", release, want)
		}
	})

	t.Run("a registration that fills the cap exactly", func(t *testing.T) {
		h := newHarness(t)
		h.store.fillHolds(h.token, MaxHeldNamesPerClaim-names)
		h.launch()
		h.connect()
		if err := register(h); err != nil {
			t.Fatalf("registering a session that fills the cap = %v, want it admitted", err)
		}
		if got := h.store.heldBy(h.token); got != MaxHeldNamesPerClaim {
			t.Fatalf("the claim holds %d names, want %d", got, MaxHeldNamesPerClaim)
		}
	})

	t.Run("a claim at the cap resumes its own session", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.store.fillHolds(h.token, MaxHeldNamesPerClaim-h.store.heldBy(h.token))
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
		h.restart()
		resumes := len(h.calls("Resume"))
		h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
		if calls := h.calls("Resume")[resumes:]; len(calls) != 1 || calls[0].Spec.ResumeSessionFile != sessionFile {
			t.Fatalf("the claim at the cap resumed %+v, want its own session once", calls)
		}
		h.connect()
		if err := register(h); err != nil {
			t.Fatalf("the claim at the cap registering its own session again = %v, want it admitted", err)
		}
		if got := h.store.heldBy(h.token); got != MaxHeldNamesPerClaim {
			t.Fatalf("the claim holds %d names, want %d: resuming its own session adds none", got, MaxHeldNamesPerClaim)
		}
	})
}

func TestAForgottenSessionIsAskedOfTheStoreAgain(t *testing.T) {
	t.Parallel()
	const taker = claim.Token("legion-legion-LEGION-209-tester")
	h := newHarness(t)
	broker := h.withSecrets()
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	h.must(RequestForgetSession{Claim: h.token, Session: session, By: SuspendedByOperator})
	for _, name := range RecordedHolds(session, sessionFile) {
		h.store.setHold(name, taker)
	}
	enrolled := len(broker.enrolled())
	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	h.helloWithIdentity()

	err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
	var refusal claim.Refusal
	if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict {
		t.Fatalf("registering the forgotten session, which %s now holds, = %v, want a 409 refusal", taker, err)
	}
	if c := h.claim(); c.Session != "" || c.SessionFile != "" {
		t.Fatalf("the refused registration left the claim recording %q and %q", c.Session, c.SessionFile)
	}
	if got := broker.enrolled(); len(got) != enrolled {
		t.Fatalf("the refused registration enrolled %+v", got[enrolled:])
	}
}

func TestASessionNamePastTheBoundIsRefused(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("s", claim.MaxSessionNameBytes+1)
	const dotdot, dot = "/state/sessions/2026-11-16T00-00-00-000Z_ses_mine.jsonl/..", "/state/sessions/2026-11-16T00-00-00-000Z_ses_mine.jsonl/."
	for _, tc := range []struct {
		name, session, file string
		want                claim.Refusal
	}{
		{"a session id past the bound", long, sessionFile, claim.SessionNameTooLong("session id", len(long))},
		{"a session file's name past the bound", session, "/state/sessions/" + long, claim.SessionNameTooLong("session file's name", len(long))},
		{"a session file ending in /..", session, dotdot, claim.SessionFileNotClean(dotdot)},
		{"a session file ending in /.", session, dot, claim.SessionFileNotClean(dot)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			broker := h.withSecrets()
			h.launch()
			h.helloWithIdentity()
			err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: tc.session, SessionFile: tc.file,
				CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
			var refusal claim.Refusal
			if !errors.As(err, &refusal) || refusal != tc.want || refusal.Status != http.StatusBadRequest {
				t.Fatalf("registering %s = %v, want %v", tc.name, err, tc.want)
			}
			if c := h.claim(); c.Session != "" || c.SessionFile != "" {
				t.Fatalf("the refused registration left the claim recording %q and %q", c.Session, c.SessionFile)
			}
			if enrolled := broker.enrolled(); len(enrolled) != 0 {
				t.Fatalf("the refused registration enrolled %+v", enrolled)
			}
		})
	}

	t.Run("a session id and a file name at the bound", func(t *testing.T) {
		h := newHarness(t)
		h.launch()
		h.connect()
		atBound := strings.Repeat("s", claim.MaxSessionNameBytes)
		h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: atBound,
			SessionFile: "/state/sessions/" + atBound, CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
		if c := h.claim(); c.Session != atBound {
			t.Fatalf("the claim records %q, want the session at the bound", c.Session)
		}
	})
}

func TestARecordedNameNoHoldCoversIsTakenByNoClaim(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("s", claim.MaxSessionNameBytes+45)
	const unclean = "/state/sessions/2026-11-16T00-00-00-000Z_ses_mine.jsonl/.."
	record := func(h *harness, session, file string) {
		h.t.Helper()
		stored := h.store.load(h.token)
		stored.Session, stored.SessionFile = session, file
		if err := h.store.PutClaim(h.ctx, stored); err != nil {
			h.t.Fatal(err)
		}
	}

	t.Run("a re-adopted claim recording a session id past the bound", func(t *testing.T) {
		h := newHarness(t)
		broker := h.withSecrets()
		h.reach(StateReady)
		record(h, long, sessionFile)
		h.restart()
		h.helloWithIdentity()
		if enrolled := broker.enrolled(); len(enrolled) != 0 {
			t.Fatalf("enrollments %+v, want none: the re-adopted claim records a session id no row can hold", enrolled)
		}
	})

	for _, tc := range []struct {
		name, session, file, what string
	}{
		{"a relaunch of a claim recording a session id past the bound", long, sessionFile, "session id"},
		{"a relaunch of a claim recording a session file that is not a clean path", session, unclean, "session file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
			record(h, tc.session, tc.file)
			h.deps.Limits.LaunchFailures = 1
			h.restart()
			resumes := len(h.calls("Resume"))
			err := h.handle(RequestResume{Claim: h.token, By: SuspendedByOperator})
			var refusal claim.Refusal
			if want := claim.SessionNameUnheldRefusal(tc.what); !errors.As(err, &refusal) || refusal != want {
				t.Fatalf("resuming the claim = %v, want %v", err, want)
			}
			if calls := h.calls("Resume")[resumes:]; len(calls) != 0 {
				t.Fatalf("the runtime was asked to resume a session no row holds: %+v", calls)
			}
			wantRefusedResume(t, h, err)
		})
	}
}

func TestACompactionWhoseHoldTheStoreDoesNotAnswerSaysSo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.store.fail("HoldSessions", errors.New("the store is down"))
	h.restart()
	h.helloWithIdentity()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	err := h.m.Compact(h.ctx, testCompactInstructions)

	if !errors.Is(err, ErrCompactNotTaken) || !errors.Is(err, errHoldUnanswered) {
		t.Fatalf("a compaction whose hold the store did not answer answered %v, want ErrCompactNotTaken carrying errHoldUnanswered", err)
	}
	if want := "the store did not answer whether the claim holds its session"; !strings.Contains(err.Error(), want) {
		t.Fatalf("the answer %q does not say %q", err, want)
	}
	if strings.Contains(err.Error(), "is not held to it") {
		t.Fatalf("the answer %q says the claim does not hold its session, which the store did not say", err)
	}
	if got := len(h.conn.Compactions()); got != 0 {
		t.Fatalf("Oh My Pi was asked for %d compactions, want none", got)
	}
}

func TestAHoldsLinesNameTheClaimOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.store.setHold(sessionID(session), "legion-legion-LEGION-209-tester")
	h.launch()
	h.helloWithIdentity()
	if err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract}); err == nil {
		t.Fatal("the registration of another claim's session was admitted")
	}
	lines := h.logs.lines("refused a session another claim recorded first")
	if len(lines) != 1 {
		t.Fatalf("the refusal wrote %d lines, want one: %v", len(lines), lines)
	}
	if n := strings.Count(lines[0], " claim="); n != 1 {
		t.Fatalf("the line %q names the claim %d times, want once", lines[0], n)
	}
}

func TestAResumeOfASessionTheClaimDoesNotHoldIsRefused(t *testing.T) {
	t.Parallel()
	const other = claim.Token("legion-legion-LEGION-209-tester")
	h := newHarness(t)
	h.reach(StateReady)
	h.store.setHold(sessionID(session), other)
	h.restart()
	h.must(RequestSuspend{Claim: h.token, Reason: "the boot contains it", By: SuspendedByOperator})
	h.wantState(StateSuspended)
	resumes := len(h.calls("Resume"))

	err := h.handle(RequestResume{Claim: h.token, By: SuspendedByOperator})
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("the operator's resume of a claim recording %s, which %s holds = %v, want a refusal", session, other, err)
	}
	for _, want := range []string{"legion claims forget-session --claim " + string(h.token), freshSessionTool} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal %q does not name %q", err, want)
		}
	}
	h.must(RequestRuleResume{Claim: h.token, Reason: "the outbox starts the claim's phase"})
	h.wantState(StateSuspended)
	if c := h.claim(); c.Budgets.LaunchFailures != 0 || c.Session != session {
		t.Fatalf("the refused resumes left the claim with %d launch failures recording %q, want none and %s", c.Budgets.LaunchFailures, c.Session, session)
	}
	if calls := h.calls("Resume")[resumes:]; len(calls) != 0 {
		t.Fatalf("the runtime was asked to resume %d times, want none", len(calls))
	}

	h.store.setHold(sessionID(session), h.token)
	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	if calls := h.calls("Resume")[resumes:]; len(calls) != 1 {
		t.Fatalf("the resume of a claim holding its session asked the runtime %d times, want once", len(calls))
	}
}

func TestAControllersResumeOfASessionTheClaimDoesNotHoldIsRefused(t *testing.T) {
	t.Parallel()
	const other = claim.Token("legion-legion-LEGION-209-tester")
	h := newHarness(t)
	h.reach(StateReady)
	h.store.setHold(sessionID(session), other)
	h.restart()
	h.must(RequestSuspend{Claim: h.token, Reason: "the controller holds the agent", By: SuspendedByController})
	h.wantState(StateSuspended)
	resumes := len(h.calls("Resume"))

	err := h.handle(RequestResume{Claim: h.token, By: SuspendedByController})
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("the controller's resume of an agent whose claim records %s, which %s holds = %v, want a refusal", session, other, err)
	}
	for _, want := range []string{"legion claims forget-session --claim " + string(h.token), freshSessionTool} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal %q does not name %q", err, want)
		}
	}
	if c := h.claim(); c.State != StateSuspended || c.SuspendedBy != SuspendedByController || c.Budgets.LaunchFailures != 0 || c.Session != session {
		t.Fatalf("after the refused resume the claim is %s by %q with %d launch failures recording %q, want it suspended by the controller with none and %s",
			c.State, c.SuspendedBy, c.Budgets.LaunchFailures, c.Session, session)
	}
	if calls := h.calls("Resume")[resumes:]; len(calls) != 0 {
		t.Fatalf("the runtime was asked to resume %d times, want none", len(calls))
	}

	h.store.setHold(sessionID(session), h.token)
	h.must(RequestResume{Claim: h.token, By: SuspendedByController})
	if calls := h.calls("Resume")[resumes:]; len(calls) != 1 {
		t.Fatalf("the controller's resume of an agent whose claim holds its session asked the runtime %d times, want once", len(calls))
	}
}

func TestAReleaseReportsNoAbandonedSessionTheClaimRecordsAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	h.must(RequestForgetSession{Claim: h.token, Session: session, By: SuspendedByOperator})
	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	h.connect()
	h.register()
	if c := h.claim(); c.Session != session || c.Abandoned.Session != session {
		t.Fatalf("the claim records %q and abandoned %q, want %s both", c.Session, c.Abandoned.Session, session)
	}
	released, err := h.m.ReleaseNames(h.ctx)
	if err != nil || released.Abandoned != "" {
		t.Fatalf("the release = %+v, %v; want no abandoned session", released, err)
	}
	if a := h.m.View().Claim.Abandoned; !a.Released.IsZero() {
		t.Fatalf("the claim marks its abandoned session released, %+v, though the release freed none of its names", a)
	}
}

const freshSessionTool = "the `fresh_session` of the controller's `legion` tool"

func wantRefusedResume(t *testing.T, h *harness, err error) {
	t.Helper()
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("the resume answered %v, want a refusal the operator's route answers 409", err)
	}
	if c := h.claim(); c.State != StateSuspended || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the claim is %s with %d launch failures charged, want it suspended with none rather than relaunched under a session it does not hold", c.State, c.Budgets.LaunchFailures)
	}
}

func TestARetryOrDeliveryOfASessionTheClaimDoesNotHoldIsRefused(t *testing.T) {
	t.Parallel()
	const other = claim.Token("legion-legion-LEGION-209-tester")
	for _, tc := range []struct {
		name     string
		recorded plan.AgentID
		park     func(h *harness)
		state    ClaimState
		ask      func(h *harness) Event
	}{
		{name: "an operator's retry of a stopped claim", park: func(h *harness) { h.must(RequestStop{Claim: h.token, By: SuspendedByOperator}) }, state: StateRetired,
			ask: func(h *harness) Event { return RequestAskedRetry{Claim: h.token, By: SuspendedByOperator} }},
		{name: "an operator's delivery to a suspended claim", park: func(h *harness) { h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator}) }, state: StateSuspended,
			ask: func(h *harness) Event { return RequestDeliver{Claim: h.token, Task: "the next task"} }},
		{name: "a retry for another step's agent", recorded: stepAgentA, park: func(h *harness) { h.must(RequestStop{Claim: h.token, By: SuspendedByOperator}) }, state: StateRetired,
			ask: func(h *harness) Event { return RequestRetry{Claim: h.token, Start: StartWork{Agent: keyAgentB}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := queuedClaim()
			c.SessionAgent = tc.recorded
			h := newHarnessOf(t, c)
			h.reach(StateReady)
			tc.park(h)
			h.wantState(tc.state)
			h.store.setHold(sessionID(session), other)
			h.restart()
			resumes, spawns := h.startsSoFar()

			err := h.handle(tc.ask(h))
			if tc.recorded != "" {
				if err != nil {
					t.Fatalf("the retry for %s of a claim whose session is %s's, held by %s, = %v; want it admitted, not refused", keyAgentB, tc.recorded, other, err)
				}
				if gotSpawns, gotResumes := len(h.calls("Spawn"))-spawns, len(h.calls("Resume"))-resumes; gotSpawns != 1 || gotResumes != 0 || h.claim().Session != "" {
					t.Fatalf("the retry for %s made %d spawns and %d resumes, the claim recording session %q; want one spawn of a session of its own and no resume of %s's",
						keyAgentB, gotSpawns, gotResumes, h.claim().Session, tc.recorded)
				}
				return
			}
			var refused *RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("%s recording %s, which %s holds = %v, want a refusal", tc.name, session, other, err)
			}
			for _, want := range []string{"legion claims forget-session --claim " + string(h.token), freshSessionTool} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("the refusal %q does not name %q", err, want)
				}
			}
			if calls := h.calls("Resume")[resumes:]; len(calls) != 0 {
				t.Fatalf("the runtime was asked to resume %d times, want none", len(calls))
			}
			if c := h.claim(); c.State != tc.state || c.Budgets.LaunchFailures != 0 {
				t.Fatalf("the claim is %s with %d launch failures, want %s with none", c.State, c.Budgets.LaunchFailures, tc.state)
			}
			if _, ok := h.store.delivery(h.token); ok {
				t.Fatal("the refused request left a task queued on the claim")
			}
		})
	}
}

func TestADeathsRelaunchIntoAHeldSessionIsChargedToTheLaunchBudget(t *testing.T) {
	t.Parallel()
	const other = claim.Token("legion-legion-LEGION-209-tester")
	h := newHarness(t)
	h.reach(StateReady)
	h.store.setHold(sessionID(session), other)
	h.deps.Limits.LaunchFailures = 2
	h.restart()
	resumes := len(h.calls("Resume"))

	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err != nil {
		var refusal claim.Refusal
		if !errors.As(err, &refusal) || refusal != claim.SessionHeldRefusal(session) {
			t.Fatalf("the death's relaunch = %v, want nil or %v", err, claim.SessionHeldRefusal(session))
		}
	}
	if calls := h.calls("Resume")[resumes:]; len(calls) != 0 {
		t.Fatalf("the runtime was asked to resume %s's session: %+v", other, calls)
	}
	if c := h.claim(); c.State != StateFailed || !strings.Contains(c.Failure, "recorded for another claim") {
		t.Fatalf("the claim is %s (%q), want it failed at its launch budget by the hold's refusal rather than relaunching under %s", c.State, c.Failure, session)
	}
}

func TestARuleResumeOfASessionTheClaimDoesNotHoldLeavesItSuspended(t *testing.T) {
	t.Parallel()
	const other = claim.Token("legion-legion-LEGION-209-tester")
	for _, tc := range []struct {
		name     string
		recorded plan.AgentID
		start    plan.AgentID
	}{
		{name: "a resume that names no agent"},
		{name: "a resume for another step's agent", recorded: stepAgentA, start: keyAgentB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := queuedClaim()
			c.SessionAgent = tc.recorded
			h := newHarnessOf(t, c)
			h.reach(StateReady)
			h.must(RequestSuspend{Claim: h.token, Reason: "the boot contains it", By: SuspendedByDaemon})
			h.wantState(StateSuspended)
			h.store.setHold(sessionID(session), other)
			h.restart()
			resumes, spawns := h.startsSoFar()

			h.must(RequestRuleResume{Claim: h.token, Reason: "the outbox starts the claim's phase", Start: StartWork{Agent: tc.start}})
			if tc.recorded != "" {
				if gotSpawns, gotResumes := len(h.calls("Spawn"))-spawns, len(h.calls("Resume"))-resumes; gotSpawns != 1 || gotResumes != 0 || h.claim().Session != "" {
					t.Fatalf("the rule's resume for %s made %d spawns and %d resumes, the claim recording session %q; want one spawn of a session of its own and no resume of %s's",
						keyAgentB, gotSpawns, gotResumes, h.claim().Session, tc.recorded)
				}
				return
			}
			if c := h.claim(); c.State != StateSuspended || c.Budgets.LaunchFailures != 0 {
				t.Fatalf("the claim is %s with %d launch failures, want it suspended with none", c.State, c.Budgets.LaunchFailures)
			}
			if calls := h.calls("Resume")[resumes:]; len(calls) != 0 {
				t.Fatalf("the runtime was asked to resume %d times, want none", len(calls))
			}
			if lines := h.logs.lines("not resumed by rule: the claim records a session it does not hold"); len(lines) != 1 {
				t.Fatalf("the rule's refusal wrote %d lines, want one: %v", len(lines), lines)
			}
		})
	}
}

func TestIsSessionHeldElsewhereMatchesTheHeldRefusalAlone(t *testing.T) {
	t.Parallel()
	const other = claim.Token("legion-legion-LEGION-209-tester")
	for _, tc := range []struct {
		name          string
		hold          func(*harness)
		session, file string
		refusal       claim.Refusal
		held          bool
	}{
		{"the session id held for another claim", func(h *harness) { h.store.setHold(sessionID("ses_held"), other) },
			"ses_held", "/state/sessions/held.jsonl", claim.SessionHeldRefusal("ses_held"), true},
		{"the session file's name held for no claim", func(h *harness) { h.store.setHold(Hold{Kind: HoldFileName, Name: "taken.jsonl"}, "") },
			"ses_mine", "/state/sessions/taken.jsonl", claim.SessionHeldRefusal("taken.jsonl"), true},
		{"a session file no hold can cover", func(*harness) {},
			"ses_mine", "/state/sessions//mine.jsonl", claim.SessionNameUnheldRefusal("session file"), false},
		{"a claim at the cap of held names", func(h *harness) { h.store.fillHolds(h.token, MaxHeldNamesPerClaim) },
			"ses_new", "/state/sessions/new.jsonl", claim.HeldNamesCapRefusal(MaxHeldNamesPerClaim), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			tc.hold(h)
			h.m.mu.Lock()
			h.m.claim.Session, h.m.claim.SessionFile = tc.session, tc.file
			err := h.m.resumeRefusal(h.ctx, "retry", StartWork{})
			h.m.mu.Unlock()

			var refused *RefusedError
			var refusal claim.Refusal
			if !errors.As(err, &refused) || !errors.As(err, &refusal) || refusal != tc.refusal {
				t.Fatalf("the resume's refusal = %v, want a RefusedError carrying %v", err, tc.refusal)
			}
			if got := IsSessionHeldElsewhere(err); got != tc.held {
				t.Fatalf("IsSessionHeldElsewhere(%v) = %t, want %t", err, got, tc.held)
			}
		})
	}
	if IsSessionHeldElsewhere(nil) {
		t.Fatal("IsSessionHeldElsewhere(nil) = true, want false")
	}
}

func TestASessionHoldTheStoreDidNotAnswerSaysWhy(t *testing.T) {
	hello := func(h *harness) {
		_ = h.m.Handle(h.ctx, StreamHello{Claim: h.token, Generation: h.generation(),
			AgentSecrets: &AgentSecretsIdentity{Thumbprint: testIdentity.Thumbprint, PodToken: testIdentity.PodToken}})
	}
	for _, path := range []struct {
		name     string
		rig, ask func(t *testing.T, h *harness)
		lines    storeFailureLines
	}{
		{
			name: "a send's hold",
			rig: func(t *testing.T, h *harness) {
				h.reach(StateReady)
				h.restart()
				h.helloWithIdentity()
			},
			ask: func(t *testing.T, h *harness) {
				_ = h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "the task"})
			},
			lines: sendHoldUnanswered,
		},
		{
			name: "a hello's enrollment of a claim not enrolled",
			rig: func(t *testing.T, h *harness) {
				broker := h.withSecrets()
				broker.enrollErr = errors.New("the broker is down")
				h.launch()
				h.helloWithIdentity()
				h.register()
				h.ready()
				if h.claim().Enrollment != nil {
					t.Fatal("premise: the claim enrolled, want no enrollment while the broker is down")
				}
				h.restart()
			},
			ask:   func(t *testing.T, h *harness) { hello(h) },
			lines: enrollHoldUnanswered,
		},
		{
			name: "a hello's hand-over of a claim enrolled",
			rig: func(t *testing.T, h *harness) {
				h.withSecrets()
				h.launch()
				h.helloWithIdentity()
				h.register()
				h.ready()
				if h.claim().Enrollment == nil {
					t.Fatal("premise: the claim did not enroll")
				}
				h.restart()
			},
			ask:   func(t *testing.T, h *harness) { hello(h) },
			lines: handOverHoldUnanswered,
		},
		{
			name: "a hello's registration for the pod to trade",
			rig: func(t *testing.T, h *harness) {
				const pod = "pod-uid-54"
				h.withSecrets()
				h.deps.Registrar = &sessionRecorder{}
				h.start(h.store.load(h.token))
				h.rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
					Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: runtime.SandboxIncarnation(pod, 1),
					Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: pod, Container: "roles", Generation: 1},
				}})
				h.launch()
				h.helloWithIdentity()
				h.register()
				h.ready()
				h.restart()
			},
			ask:   func(t *testing.T, h *harness) { hello(h) },
			lines: registerHoldUnanswered,
		},
	} {
		for _, stopped := range []bool{false, true} {
			name := path.name + ", the store down"
			if stopped {
				name = path.name + ", the daemon's stop"
			}
			t.Run(name, func(t *testing.T) {
				h := newHarness(t)
				path.rig(t, h)
				h.m.Wait()
				if stopped {
					h.stopIn("HoldSessions")
				} else {
					h.store.fail("HoldSessions", errBoom)
				}
				path.ask(t, h)
				h.m.Wait()
				wantStoreFailureLine(t, h, path.lines, slog.LevelWarn, stopped)
			})
		}
	}
}
