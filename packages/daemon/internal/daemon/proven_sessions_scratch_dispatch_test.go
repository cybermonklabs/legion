package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// provenSessionsRun is one run of the proof that a project's proven sessions reach from the
// daemon's role-holder publication to Dispatch's judgment of a managing architect: the walk's rig
// over one Legion root, whose architect the boot registered, on a Dispatch whose parent-status rule
// holds the run's project, and whether the project's proven-sessions setting is on. forged is a
// session the daemon never gave a role. say prints what each check drove and read.
type provenSessionsRun struct {
	*stepRecordsRig
	on        bool
	architect *stepClaimant
	forged    string
	say       func(format string, args ...any)
}

// provenSessionsCheck is one check of the proof, named as scripts/e2e/proven-sessions.sh and its
// page name it. run answers why the check fails, or nil.
type provenSessionsCheck struct {
	name           string
	run            func() error
	takenInControl bool
}

// errTaken is a check's failure where Dispatch took the forged write it must refuse: the one
// failure the control's run must show, which its verdicts tell from every other.
var errTaken = errors.New("Dispatch took the forged write")

// newProvenSessionsRun sets the run up on proof and scratch, with the project's proven-sessions
// setting on where on is set and off otherwise. Dispatch judges who writes a child's status only in
// the projects its parent-status rule lists, so the rig starts Dispatch again with the run's
// project listed before the daemon boots.
// tune adjusts the boot overrides; nil keeps the normal controller ticks.
func newProvenSessionsRun(t *testing.T, proof liveProof, scratch *scratchDispatch, on bool, tune func(*overrides), say func(string, ...any)) *provenSessionsRun {
	t.Helper()
	p := &provenSessionsRun{on: on, say: say}
	p.stepRecordsRig = newStepRecordsRigWith(t, proof, scratch, 1, func(r *stepRecordsRig) {
		if !r.dispatch.stop() {
			t.Fatal("Dispatch did not stop cleanly before its start with the parent-status rule")
		}
		r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+r.cfg.Project)
		r.dispatch.start()
		if on {
			r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/proven-sessions", map[string]any{}, http.StatusOK, nil)
		}
		r.tune = tune
	})
	p.architect = p.worker(claim.RoleArchitect)
	p.forged = p.newSession("forged_architect")
	return p
}

// checks is the proof's checks in the order they run. Each runs whatever the one before answered.
func (p *provenSessionsRun) checks() []provenSessionsCheck {
	return []provenSessionsCheck{
		{"proven-sessions-setting", p.setting, false},
		{"daemon-role-holders-carry-the-proof", p.daemonPublication, false},
		{"managing-architect-todo-taken", p.architectTodo, false},
		{"forged-role-holders-refused", p.forgedRoleHolders, true},
		{"forged-architect-todo-refused", p.forgedArchitectTodo, true},
		{"named-architect-without-proof-refused", p.namedArchitectTodo, false},
	}
}

// judge lets each caller log its own observations without deciding which failures belong to the control.
func (p *provenSessionsRun) judge(observe func(provenSessionsCheck) error) error {
	var unexpected []error
	for _, check := range p.checks() {
		err := observe(check)
		if !p.on && check.takenInControl {
			if !errors.Is(err, errTaken) {
				unexpected = append(unexpected, fmt.Errorf("%s: control wants Dispatch to take the forged write, got %v", check.name, err))
			}
		} else if err != nil {
			unexpected = append(unexpected, fmt.Errorf("%s: %w", check.name, err))
		}
	}
	return errors.Join(unexpected...)
}

// provenSessionsEvent is one event of an issue's Dispatch event log, its actor with the proven mark
// Dispatch sets where the credential proved the actor's session.
type provenSessionsEvent struct {
	Seq   int64  `json:"seq"`
	Type  string `json:"type"`
	Actor struct {
		Kind   string `json:"kind"`
		ID     string `json:"id"`
		Proven bool   `json:"proven"`
	} `json:"actor"`
	Payload json.RawMessage `json:"payload"`
}

// setting reads the project's proven-sessions setting back from Dispatch's project list.
func (p *provenSessionsRun) setting() error {
	var projects []struct {
		Key            string `json:"key"`
		ProvenSessions bool   `json:"proven_sessions"`
	}
	if err := p.personRead("/api/v1/projects", &projects); err != nil {
		return err
	}
	for _, project := range projects {
		if project.Key == p.cfg.Project {
			p.say("GET /api/v1/projects lists %s with proven_sessions %t; Dispatch runs with DISPATCH_PARENT_STATUS_RULE_PROJECTS=%s", project.Key, project.ProvenSessions, p.cfg.Project)
			if project.ProvenSessions != p.on {
				return fmt.Errorf("%s has proven_sessions %t, want %t", project.Key, project.ProvenSessions, p.on)
			}
			return nil
		}
	}
	return fmt.Errorf("GET /api/v1/projects lists no project %s", p.cfg.Project)
}

// daemonPublication waits for the daemon's publication of the root's role holders that names the
// architect's session, and requires its event to name the daemon's own session, proven.
func (p *provenSessionsRun) daemonPublication() error {
	daemon := dispatch.DaemonSession(p.cfg.Project)
	var published *provenSessionsEvent
	var last error
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
		events, err := p.events(p.key)
		if last = err; err != nil {
			return false
		}
		for _, event := range events {
			var change struct {
				Holders []dispatch.RoleHolder `json:"holders"`
			}
			if event.Type != "issue.role_holders_changed" || json.Unmarshal(event.Payload, &change) != nil {
				continue
			}
			if slices.ContainsFunc(change.Holders, func(h dispatch.RoleHolder) bool {
				return h.Role == string(claim.RoleArchitect) && h.Session == p.architect.session
			}) {
				published = &event
				return true
			}
		}
		return false
	}) {
		return fmt.Errorf("%s's event log holds no issue.role_holders_changed naming %s architect within %s (last read: %v)", p.key, p.architect.session, stepRecordsWait, last)
	}
	p.say("%s's issue.role_holders_changed at sequence %d names %s architect; its actor is %s %s, proven %t",
		p.key, published.Seq, p.architect.session, published.Actor.Kind, published.Actor.ID, published.Actor.Proven)
	if published.Actor.Kind != "session" || published.Actor.ID != daemon || !published.Actor.Proven {
		return fmt.Errorf("the publication's actor is %s %s, proven %t, want session %s, proven", published.Actor.Kind, published.Actor.ID, published.Actor.Proven, daemon)
	}
	return nil
}

// architectTodo has the root's architect, on a broker token that proves its session, set a new
// child of the root to todo, and requires Dispatch to take it and to record the architect, proven.
func (p *provenSessionsRun) architectTodo() error {
	child, err := p.child("Harbor crane inspection")
	if err != nil {
		return err
	}
	return p.takeArchitectTodo(child)
}

func (p *provenSessionsRun) takeArchitectTodo(child string) error {
	status, answer := p.provenAs(p.architect.session, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"})
	p.say("the architect %s on a broker token of its session: PATCH %s status todo = %d %s", p.architect.session, child, status, answerNote(answer))
	if status != http.StatusOK {
		return fmt.Errorf("Dispatch refused the managing architect's todo on %s: %d %s", child, status, answerNote(answer))
	}
	events, err := p.events(child)
	if err != nil {
		return err
	}
	for _, event := range events {
		if (scratchEvent{Payload: event.Payload}).status() != "todo" {
			continue
		}
		p.say("%s's %s at sequence %d: actor %s %s, proven %t", child, event.Type, event.Seq, event.Actor.Kind, event.Actor.ID, event.Actor.Proven)
		if event.Actor.Kind != "session" || event.Actor.ID != p.architect.session || !event.Actor.Proven {
			return fmt.Errorf("the todo's actor is %s %s, proven %t, want session %s, proven", event.Actor.Kind, event.Actor.ID, event.Actor.Proven, p.architect.session)
		}
		return nil
	}
	return fmt.Errorf("%s's event log holds no event of its todo", child)
}

// forgedRoleHolders publishes the root's role holders with the forged session among its architects
// on the shared token, named as the daemon's session, which proves no session, and requires
// Dispatch to refuse it 403 ROLE_HOLDER_NOT_PROVEN and to store no forged holder. It fails with
// errTaken where Dispatch answered 200 and stored the forged architect.
func (p *provenSessionsRun) forgedRoleHolders() error {
	holders, err := p.roleHolders(p.key)
	if err != nil {
		return err
	}
	forged := append(holders, dispatch.RoleHolder{Role: string(claim.RoleArchitect), Session: p.forged})
	status, answer := p.agent(http.MethodPut, "/api/v2/issues/"+p.key+"/role-holder-session-set", map[string]any{
		"holders": forged, "actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(p.cfg.Project)},
	})
	stored, err := p.roleHolders(p.key)
	if err != nil {
		return err
	}
	p.say("the shared token as session %s: PUT %s's role holders with %s architect = %d %s; the stored set is %v",
		dispatch.DaemonSession(p.cfg.Project), p.key, p.forged, status, answerNote(answer), stored)
	storedForged := slices.ContainsFunc(stored, func(h dispatch.RoleHolder) bool { return h.Session == p.forged })
	switch {
	case status == http.StatusForbidden && refusalCode(answer) == "ROLE_HOLDER_NOT_PROVEN" && !storedForged:
		return nil
	case status == http.StatusOK && slices.Contains(stored, dispatch.RoleHolder{Role: string(claim.RoleArchitect), Session: p.forged}):
		return fmt.Errorf("%w: PUT %s's role holders = 200, and %s is stored as an architect", errTaken, p.key, p.forged)
	}
	return fmt.Errorf("Dispatch answered the forged role holders %d %s with %s stored %t, want 403 ROLE_HOLDER_NOT_PROVEN with none stored",
		status, answerNote(answer), p.forged, storedForged)
}

// forgedArchitectTodo has the forged session, on a broker token that proves it, set a new child of
// the root to todo, and requires Dispatch to refuse it 403 STATUS_WRITE_NOT_PERMITTED and to leave
// the child as it was.
func (p *provenSessionsRun) forgedArchitectTodo() error {
	child, err := p.child("Glacier survey notes")
	if err != nil {
		return err
	}
	return p.refusedTodo(child, "the forged architect "+p.forged+" on a broker token of its session", func() (int, []byte) {
		return p.provenAs(p.forged, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"})
	})
}

// namedArchitectTodo has the shared token name the root's real architect in its body and set a new
// child of the root to todo, and requires Dispatch to refuse it 403 STATUS_WRITE_NOT_PERMITTED: a
// name proves no session, whatever the project's setting.
func (p *provenSessionsRun) namedArchitectTodo() error {
	child, err := p.child("Orchard irrigation plan")
	if err != nil {
		return err
	}
	return p.refusedTodo(child, "the shared token naming the architect "+p.architect.session, func() (int, []byte) {
		return p.agent(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{
			"status": "todo", "actor": map[string]string{"kind": "session", "id": p.architect.session},
		})
	})
}

// refusedTodo sends write, who's todo on child, and requires Dispatch to refuse it 403
// STATUS_WRITE_NOT_PERMITTED, with child still in triage and its event log unchanged. It fails with
// errTaken where Dispatch answered 200 and child stands todo.
func (p *provenSessionsRun) refusedTodo(child, who string, write func() (int, []byte)) error {
	before, err := p.events(child)
	if err != nil {
		return err
	}
	status, answer := write()
	after, err := p.events(child)
	if err != nil {
		return err
	}
	var issue struct {
		Status string `json:"status"`
	}
	if err := p.personRead("/api/v1/issues/"+child, &issue); err != nil {
		return err
	}
	p.say("%s: PATCH %s status todo = %d %s; %s stands %s with %d events, %d before", who, child, status, answerNote(answer), child, issue.Status, len(after), len(before))
	switch {
	case status == http.StatusForbidden && refusalCode(answer) == "STATUS_WRITE_NOT_PERMITTED" && issue.Status == "triage" && len(after) == len(before):
		return nil
	case status == http.StatusOK && issue.Status == "todo":
		return fmt.Errorf("%w: %s's PATCH %s status todo = 200, and %s stands todo", errTaken, who, child, child)
	}
	return fmt.Errorf("%s: PATCH %s status todo = %d %s, and %s stands %s with %d events, %d before; want 403 STATUS_WRITE_NOT_PERMITTED with %s unchanged",
		who, child, status, answerNote(answer), child, issue.Status, len(after), len(before), child)
}

// child creates an issue titled title under the root as the run's person, in triage, and answers
// its key.
func (p *provenSessionsRun) child(title string) (string, error) {
	status, answer := p.dispatchRequest(http.MethodPost, "/api/v1/issues", map[string]any{"project": p.cfg.Project, "title": title, "parent": p.key},
		"X-Dispatch-User", "step-records")
	var created struct {
		Key    string `json:"key"`
		Status string `json:"status"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &created) != nil || created.Key == "" {
		return "", fmt.Errorf("create the child %q of %s: %d %s", title, p.key, status, answer)
	}
	p.say("the person created %s under %s in %s", created.Key, p.key, created.Status)
	return created.Key, nil
}

// events is key's whole Dispatch event log, oldest first, as the run's person reads it.
func (p *provenSessionsRun) events(key string) ([]provenSessionsEvent, error) {
	var events []provenSessionsEvent
	err := p.personRead("/api/v1/issues/"+key+"/events", &events)
	return events, err
}

// roleHolders is key's role-holder set by session, as the run's person reads it.
func (p *provenSessionsRun) roleHolders(key string) ([]dispatch.RoleHolder, error) {
	var set struct {
		Holders []dispatch.RoleHolder `json:"holders"`
	}
	err := p.personRead("/api/v2/issues/"+key+"/role-holder-session-set", &set)
	return set.Holders, err
}

// provenAs sends body to Dispatch on a token the package's broker mints for session, naming the
// run's project, as a Legion pod's exchange mints its role's token, under DPoP with a proof of a key
// of the call's own, and answers the status and the body.
func (p *provenSessionsRun) provenAs(session, method, path string, body any) (int, []byte) {
	t := p.t
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, p.cfg.Project, false, keyThumbprint(t, key))
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	return dispatchAnswerWithClient(t, client, p.dispatch.base, method, path, body, func(request *http.Request) {
		request.Header.Set("Authorization", "DPoP "+token)
	})
}

// refusalCode is the code of a Dispatch refusal's body, "" for a body that names none.
func refusalCode(answer []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(answer, &refusal)
	return refusal.Code
}

// answerNote is answer as a check's note and failure print it: its first 300 bytes, on one line.
func answerNote(answer []byte) string {
	if len(answer) > 300 {
		return string(answer[:300]) + "…"
	}
	return strings.TrimSpace(string(answer))
}

// TestDispatchJudgesAManagingArchitectFromTheDaemonsProof runs the proof with the project's
// proven-sessions setting on, where every check holds, and off, its control, where Dispatch takes
// the forged role holders and then the forged architect's todo (errTaken), and every other check
// holds.
func TestDispatchJudgesAManagingArchitectFromTheDaemonsProof(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name string
		on   bool
	}{
		{"proven sessions on", true},
		{"proven sessions off", false},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			p := newProvenSessionsRun(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), run.on, nil, t.Logf)
			err := p.judge(func(check provenSessionsCheck) error {
				err := check.run()
				if err != nil {
					t.Logf("%s fails: %v", check.name, err)
				}
				return err
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
}

func TestAManagingArchitectsTodoWriteInDispatchAdmitsTheChild(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	// Only the Dispatch event, not a timed reconciliation, can admit the child.
	freezeTicks := func(o *overrides) { o.controllerTicks = make(chan time.Time) }
	p := newProvenSessionsRun(t, newLiveProofWith(t, natsURL, false, true), dispatch, true, freezeTicks, t.Logf)
	if err := p.daemonPublication(); err != nil {
		t.Fatal(err)
	}
	child, err := p.child("Inspect the harbor crane")
	if err != nil {
		t.Fatal(err)
	}
	var before struct{ Status string }
	if err := p.personRead("/api/v1/issues/"+child, &before); err != nil || before.Status != "triage" {
		t.Fatalf("the child before the architect's write = %q, %v; want triage", before.Status, err)
	}
	if got := p.d.state().Issues[child]; got.Slot != nil {
		t.Fatalf("the child in triage already holds slot %+v", got.Slot)
	}
	if err := p.takeArchitectTodo(child); err != nil {
		t.Fatal(err)
	}
	// Dispatch publishes the event on the same broker the daemon consumes. The test
	// does not inject an event, tick admission, or write the daemon's record.
	p.waitPhaseOf(child, phase.Planning)
	if got := p.issue(child); got.Phase != phase.Planning || got.Slot == nil {
		t.Fatalf("the child after the real Dispatch event = %s, slot %+v; want planning with a slot", got.Phase, got.Slot)
	}
	t.Logf("the managing architect's Dispatch todo started %s in planning with an admission slot", child)
}
