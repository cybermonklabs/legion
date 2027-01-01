package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// stoppedArchitectRig runs a child's own architect beside a live tester of the child with an open task.
func stoppedArchitectRig(t *testing.T) (*childArchitectRig, *supervise.Machine) {
	t.Helper()
	rig := newTaskNativeChildArchitectRig(t)
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	rig.drain()
	machine := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	tester := supervise.Claim{Token: mustClaimToken(t, doorChild, claim.RoleTester), Project: "legion", Tree: doorRoot, Issue: doorChild,
		Role: claim.RoleTester, State: supervise.StateIdle, Generation: 1, Session: "ses-child-tester", SessionFile: "/sessions/child-tester.jsonl"}
	if _, err := rig.st.PutClaim(rig.ctx, tester); err != nil {
		t.Fatalf("seed the child's tester: %v", err)
	}
	if _, err := rig.pool.Exec(rig.ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, doorChild); err != nil {
		t.Fatalf("seed the child's custody: %v", err)
	}
	if _, err := rig.pool.Exec(rig.ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run, session, process_generation)
		select issue, 'tests', gen_random_uuid(), 1, $2, team_run, $3, 1 from task_issue_custody where issue = $1`, doorChild, string(tester.Token), tester.Session); err != nil {
		t.Fatalf("seed the tester's task: %v", err)
	}
	return rig, machine
}

func (r *childArchitectRig) messagesToTheTester() []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select payload->>'body' from outbox where kind = 'role_message' and payload->>'role' = $1 order by id`,
		string(mustClaimToken(r.t, doorChild, claim.RoleTester)))
	if err != nil {
		r.t.Fatalf("read the messages to the tester: %v", err)
	}
	defer rows.Close()
	var bodies []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			r.t.Fatalf("scan a message to the tester: %v", err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the messages to the tester: %v", err)
	}
	return bodies
}

func (r *childArchitectRig) bootReplay(machine *supervise.Machine) {
	r.t.Helper()
	restarted := &workflowRuntime{pool: r.pool, handlers: r.handlers, log: quietLogger()}
	if err := restarted.replayTerminal(r.ctx, []supervise.Claim{machine.Claim()}, bootTimeout); err != nil {
		r.t.Fatalf("replay the stored claims' facts at the next boot: %v", err)
	}
}

func childArchitectStoppedMessage(t *testing.T) []string {
	t.Helper()
	return []string{doorChild + "'s own architect was stopped. Until it runs again, send what you would ask it to " + architectTopic(t, doorRoot) + "."}
}

func TestAStopOfAChildArchitectTellsItsWorkerOnce(t *testing.T) {
	t.Parallel()
	for _, by := range []supervise.Asker{supervise.AskedByOperator, supervise.AskedByController} {
		t.Run(string(by), func(t *testing.T) {
			t.Parallel()
			rig, machine := stoppedArchitectRig(t)
			if err := machine.Handle(rig.ctx, supervise.RequestStop{Claim: machine.Claim().Token, By: by, Asked: true}); err != nil {
				t.Fatalf("stop the child's architect: %v", err)
			}
			if got, want := rig.messagesToTheTester(), childArchitectStoppedMessage(t); !slices.Equal(got, want) {
				t.Fatalf("the messages to the tester after the stop = %q, want %q", got, want)
			}
			rig.bootReplay(machine)
			if got := rig.messagesToTheTester(); len(got) != 1 {
				t.Fatalf("the messages to the tester after the next boot = %q, want the one of the stop alone", got)
			}
		})
	}
}

func TestAStopThatNoDaemonAppliedReachesTheWorkerAtTheNextBoot(t *testing.T) {
	t.Parallel()
	rig, machine := stoppedArchitectRig(t)
	machine.OnDurableState(func(supervise.Claim, supervise.ClaimState) {})
	if err := machine.Handle(rig.ctx, supervise.RequestStop{Claim: machine.Claim().Token, By: supervise.AskedByOperator, Asked: true}); err != nil {
		t.Fatalf("stop the child's architect: %v", err)
	}
	if got := rig.messagesToTheTester(); len(got) != 0 {
		t.Fatalf("the messages to the tester with the daemon gone after the stop = %q, want none yet", got)
	}
	rig.bootReplay(machine)
	if got, want := rig.messagesToTheTester(), childArchitectStoppedMessage(t); !slices.Equal(got, want) {
		t.Fatalf("the messages to the tester after the next boot = %q, want %q", got, want)
	}
}

func TestAChildArchitectThatNobodyStoppedTellsItsWorkerNothing(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(supervise.Claim) supervise.Event{
		"the daemon's own stop, which a start follows": func(c supervise.Claim) supervise.Event {
			return supervise.RequestStop{Claim: c.Token, By: supervise.AskedByDaemon}
		},
		"a death that is started again": func(c supervise.Claim) supervise.Event {
			return supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: time.Now()}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, machine := stoppedArchitectRig(t)
			if err := machine.Handle(rig.ctx, end(machine.Claim())); err != nil {
				t.Fatalf("end the child's architect: %v", err)
			}
			if c := machine.Claim(); c.StopHolds() || c.State == supervise.StateReady {
				t.Fatalf("the child's architect = %s with a stop that holds = %t, want its session ended and no asked stop", c.State, c.StopHolds())
			}
			rig.bootReplay(machine)
			if got := rig.messagesToTheTester(); len(got) != 0 {
				t.Fatalf("the messages to the tester = %q, want none: the daemon starts the architect again", got)
			}
		})
	}
}
