package store

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// An automatic launch whose stored start names a phase and no plan task (a delivery an older daemon
// stored, which the reopened tree's admission carried over) is fenced by the launch gate's read
// (AdmitTry) at the task its claim's history binds it to (runfence.BoundTaskSQL), as the outbox and
// admission bind such a start. Here the claim ran task a, whose run has ended, and has an open run
// of task b at the same phase: the start is provably neither task's, so it stands for none, though
// b's run is the claim's only open one. The control is the claim that ran only b: the start stands
// on b's run.
//
// The negative control is admitTrySQL fencing the automatic launch at its blank stored task (the
// plant before this rule): the blank task adds no restriction, so b's open run stands for the start
// and the first case fails.
func TestTheLaunchGateBindsAnAutomaticLaunchOfNoPlanTaskByItsClaimsHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	const (
		issue                = "LEGION-213"
		editor    claim.Role = "editor"
		tokenText            = "legion-legion-legion-213-editor"
	)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	token := claim.Token(tokenText)
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'legion', 'a claim that ran two tasks', 'step', 1, 'in_progress', 'A', 1)`, issue)
	c := tmuxClaim(token)
	c.Tree, c.Issue, c.Role, c.Generation = issue, issue, editor, 1
	c.State, c.Locator, c.LaunchFrom = supervise.StateLaunching, nil, supervise.AutomaticLaunch()
	c.Start = supervise.StartWork{Phase: phase.Step, Generation: 1}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("record the automatic launch: %v", err)
	}
	exec(`insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, branch, role) values
		($1, 1, 'a', 'step', 1, 1, $2, 'ended', 0, 'legion/LEGION-213', $3),
		($1, 1, 'b', 'step', 1, 1, $2, 'open', 0, 'legion/LEGION-213', $3)`, issue, tokenText, string(editor))

	stands := func(when string, want bool) {
		t.Helper()
		facts, err := st.AdmitTry(ctx, token)
		if err != nil || facts.LaunchFrom != c.LaunchFrom || facts.Start.PlanTask != "" {
			t.Fatalf("read %s %s: launch %+v of %+v, error %v; want the automatic launch of no plan task", token, when,
				facts.LaunchFrom, facts.Start, err)
		}
		if facts.StartStands != want {
			t.Errorf("%s, the gate reads the automatic launch of no plan task standing %t, want %t", when, facts.StartStands, want)
		}
	}
	stands("with the claim's run of a ended beside its open run of b", false)

	exec(`delete from step_starts where issue = $1 and task = 'a'`, issue)
	stands("the control: with the claim's runs all of b", true)
}
