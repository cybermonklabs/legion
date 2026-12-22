package store

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The launch gate's read (AdmitTry) holds a workflow start's launch to the role its start fence
// names, as it holds it to the start's phase, run, plan task and entry: one claim can hold runs of
// several roles at one entry (record.Store.RunOfEntry), and an open run of another role is other
// work. Here a claim's start of task a at entry 2 names the role editor, whose run has ended, and
// the claim holds an open run of the role writer at the same phase (step, the phase of every role a
// deployment defines), task and entry: the start no longer stands, and the gate refuses its launch.
// The control opens editor's run again: the start then stands on it, and the writer's run beside it
// does not make the read ambiguous.
//
// The negative control is admitTrySQL's scope without its role (deep review's plant
// admit-role-off): the writer's run then stands for editor's start, and once editor's run is open
// again the two runs make the read ambiguous, so both cases fail.
func TestTheLaunchGateRefusesAStartWhoseRolesRunEndedBesideAnotherRolesOpenRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	const (
		issue                     = "LEGION-212"
		editor, writer claim.Role = "editor", "writer"
	)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	token := claim.Token("legion-legion-legion-212-" + string(editor))
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'legion', 'a claim that runs two roles', 'step', 1, 'in_progress', 'A', 1)`, issue)
	c := tmuxClaim(token)
	c.Tree, c.Issue, c.Role, c.Generation = issue, issue, editor, 1
	c.State, c.Locator, c.LaunchFrom = supervise.StateLaunching, nil, supervise.WorkflowLaunch(7)
	c.Start = supervise.StartWork{Phase: phase.Step, Generation: 1, PlanTask: "a",
		Fence: supervise.StartFence{Role: editor, Entry: 2}}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("record the start's launch: %v", err)
	}
	exec(`insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, branch, role) values
		($1, 1, 'a', 'step', 1, 1, $2, 'ended', 2, 'legion/LEGION-212', $3),
		($1, 1, 'a', 'step', 2, 1, $2, 'open', 2, 'legion/LEGION-212', $4)`, issue, string(token), string(editor), string(writer))

	stands := func(when string, want bool) {
		t.Helper()
		facts, err := st.AdmitTry(ctx, token)
		if err != nil || facts.LaunchFrom != c.LaunchFrom || facts.Start != c.Start {
			t.Fatalf("read %s %s: launch %+v of %+v, error %v; want launch %+v of %+v", token, when, facts.LaunchFrom, facts.Start, err,
				c.LaunchFrom, c.Start)
		}
		if facts.StartStands != want {
			t.Fatalf("%s, the gate reads editor's start standing %t, want %t", when, facts.StartStands, want)
		}
	}
	stands("with editor's run ended beside writer's open run", false)

	exec(`update step_starts set run = 'open' where issue = $1 and role = $2`, issue, string(editor))
	stands("the control: with editor's run open beside writer's", true)
}
