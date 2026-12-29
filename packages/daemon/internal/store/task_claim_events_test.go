package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

const taskClaimIssue = "LEGION-301"

type workerQueue struct {
	mu     sync.Mutex
	events []string
}

func publishWorkers(s *Store) *workerQueue {
	q := &workerQueue{}
	s.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, item workerevent.Event) error {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.events = append(q.events, fmt.Sprintf("%s %s %s %s", item.Kind, item.Role, item.Session, item.Start))
		return nil
	})
	return q
}

func (q *workerQueue) sent() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	sent := q.events
	q.events = nil
	slices.Sort(sent)
	return sent
}

func launchTask(t *testing.T, s *Store, c supervise.Claim) {
	t.Helper()
	ctx := t.Context()
	task := "work-" + string(c.Role)
	take, err := s.ReserveTaskTake(ctx, c.Issue, task, 1)
	if err != nil {
		t.Fatalf("take %s's task: %v", c.Token, err)
	}
	attempt := uuid.NewString()
	if err := s.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatalf("record the take of %s's task: %v", c.Token, err)
	}
	if _, err := s.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: c.Issue, Task: task, Attempt: attempt, Launch: 1}, take.TeamRun, c.Token); err != nil {
		t.Fatalf("reserve the launch of %s: %v", c.Token, err)
	}
}

func launched(c supervise.Claim, generation uint64) supervise.Claim {
	c.State, c.Generation = supervise.StateLaunching, generation
	c.SessionRun.WorkerRelease = "v1"
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: fmt.Sprintf("12:%d", generation),
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	return c
}

func registered(c supervise.Claim, session string) supervise.Claim {
	c.State, c.Session = supervise.StateRegistered, session
	return c
}

func inState(c supervise.Claim, state supervise.ClaimState) supervise.Claim {
	c.State = state
	return c
}

func ended(c supervise.Claim, state supervise.ClaimState) supervise.Claim {
	c.State, c.Locator = state, nil
	return c
}

func TestAClaimATaskLaunchHoldsQueuesWhatEveryOtherClaimQueues(t *testing.T) {
	t.Parallel()
	for _, held := range []struct {
		name  string
		admit func(*testing.T, *Store, supervise.Claim) error
	}{
		{"a claim no task launch holds", func(t *testing.T, s *Store, c supervise.Claim) error {
			_, err := s.AdmitClaim(t.Context(), c)
			return err
		}},
		{"a claim a task launch holds", func(t *testing.T, s *Store, c supervise.Claim) error {
			launchTask(t, s, c)
			return s.AdmitTaskClaim(t.Context(), c)
		}},
	} {
		t.Run(held.name, func(t *testing.T) {
			ctx := t.Context()
			s, told := releasingStore(t)
			s.PublishRoleHolders(nil)
			wakes, workers := publishStates(t, s), publishWorkers(s)
			recordIssue(t, s, taskClaimIssue, stateProject)
			openTree(t, s, taskClaimIssue)
			const role = claim.RoleImplementer
			last := stateClaim(t, taskClaimIssue, role, "")
			step := func(name string, next supervise.Claim, write func(supervise.Claim) error, holders bool, left string, worker ...string) {
				t.Helper()
				wakes.visible, *told = nil, nil
				if err := write(next); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				wantHolders, wantLeft := []string{}, []leftRelease{}
				if holders {
					wantHolders = []string{taskClaimIssue}
				}
				if left != "" {
					wantLeft = []leftRelease{{issue: taskClaimIssue, session: left}}
				}
				changes := sentStates(t, s)
				if len(changes) != 1 || changes[0].Issue != taskClaimIssue ||
					!slices.Equal(moved(changes[0].Changes), []string{claimMoved(role, last.State, next.State)}) {
					t.Errorf("%s queued the state changes %+v, want the one from %q to %q", name, changes, last.State, next.State)
				}
				if !slices.Equal(wakes.visible, []int{1}) {
					t.Errorf("%s told the state wake with %v rows visible, want once, with its row", name, wakes.visible)
				}
				if got := queuedRoleHolders(t, s); !slices.Equal(got, wantHolders) {
					t.Errorf("%s queued the role holders of %v, want %v", name, got, wantHolders)
				}
				if got := workers.sent(); !slices.Equal(got, worker) {
					t.Errorf("%s queued the worker events %q, want %q", name, got, worker)
				}
				if got := queuedLeftReleases(t, s); !slices.Equal(got, wantLeft) || len(*told) != len(wantLeft) {
					t.Errorf("%s queued the releases %+v and told %+v, want %+v", name, got, *told, wantLeft)
				}
				sentRoleHolders(t, s)
				sentLeftReleases(t, s)

				wakes.visible, *told = nil, nil
				if _, err := s.PutClaim(ctx, next); err != nil {
					t.Fatalf("%s, written again: %v", name, err)
				}
				again, holdersAgain, workersAgain, leftAgain := sentStates(t, s), queuedRoleHolders(t, s), workers.sent(), queuedLeftReleases(t, s)
				if len(again)+len(holdersAgain)+len(workersAgain)+len(leftAgain)+len(wakes.visible)+len(*told) != 0 {
					t.Errorf("%s, written again, queued the state changes %+v, the role holders of %v, the worker events %q and the releases %+v, want nothing",
						name, again, holdersAgain, workersAgain, leftAgain)
				}
				last = next
			}
			admit := func(c supervise.Claim) error { return held.admit(t, s, c) }
			put := func(c supervise.Claim) error { return claimWritten(s.PutClaim(ctx, c)) }
			confirm := func(c supervise.Claim) error { return claimWritten(s.PutClaimAndDelivery(ctx, c, stateTask)) }
			retire := func(c supervise.Claim) error { return claimWritten(s.RetireDelivery(ctx, c, stateTask.ID)) }

			step("the first admission", inState(last, supervise.StateQueued), admit, false, "")
			step("the launch", launched(last, 1), put, false, "")
			step("the registration", registered(last, "ses-1"), put, true, "", "launch implementer ses-1 fresh")
			step("the ready", inState(last, supervise.StateReady), put, false, "")
			step("the turn's start", inState(last, supervise.StateWorking), confirm, false, "")
			step("the turn's end", inState(last, supervise.StateIdle), retire, false, "")
			step("the end that leaves its session behind", forgotten(ended(last, supervise.StateQueued)), put, true, "ses-1", "end implementer ses-1 ")
			step("the second launch", launched(last, 2), put, false, "")
			step("the registration of a fresh session", registered(last, "ses-2"), put, true, "", "launch implementer ses-2 fresh")
			step("the end that keeps its session", ended(last, supervise.StateQueued), put, false, "", "end implementer ses-2 ")
			step("the third launch", launched(last, 3), put, false, "")
			step("the registration of the kept session", registered(last, "ses-2"), put, false, "", "launch implementer ses-2 resume")
			step("the failure", ended(last, supervise.StateFailed), put, true, "", "end implementer ses-2 ")
		})
	}
}

func shownStates(t *testing.T, s *Store) map[claim.Role]string {
	t.Helper()
	claims, err := s.IssueClaims(t.Context(), "legion", taskClaimIssue)
	if err != nil {
		t.Fatalf("read the claims of %s: %v", taskClaimIssue, err)
	}
	states := map[claim.Role]string{}
	for _, c := range claims {
		states[c.Role] = strconv.Quote(string(c.State))
	}
	return states
}

func TestTwoTaskClaimsOfOneIssueThatChangeTogetherAreBothStillShown(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := migratedStore(t)
	s.PublishRoleHolders(nil)
	workers := publishWorkers(s)
	publishStates(t, s)
	recordIssue(t, s, taskClaimIssue, stateProject)
	openTree(t, s, taskClaimIssue)
	both := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	claims, shown := map[claim.Role]supervise.Claim{}, map[claim.Role]string{}
	for _, role := range both {
		claims[role] = stateClaim(t, taskClaimIssue, role, "")
		launchTask(t, s, claims[role])
	}
	holders, none := []string{taskClaimIssue}, []string{}
	for _, step := range []struct {
		name    string
		roles   []claim.Role
		next    func(supervise.Claim) supervise.Claim
		holders []string
		worker  string
	}{
		{"both admissions", both, func(c supervise.Claim) supervise.Claim { return inState(c, supervise.StateQueued) }, none, ""},
		{"both launches", both, func(c supervise.Claim) supervise.Claim { return launched(c, 1) }, none, ""},
		{"both registrations", both, func(c supervise.Claim) supervise.Claim { return registered(c, "ses-"+string(c.Role)) }, holders, "launch %[1]s ses-%[1]s fresh"},
		{"both turns' starts", both, func(c supervise.Claim) supervise.Claim { return inState(c, supervise.StateWorking) }, none, ""},
		{"the implementer's end", both[:1], func(c supervise.Claim) supervise.Claim { return ended(c, supervise.StateFailed) }, holders, "end %[1]s ses-%[1]s "},
		{"the tester's end", both[1:], func(c supervise.Claim) supervise.Claim { return ended(c, supervise.StateFailed) }, holders, "end %[1]s ses-%[1]s "},
	} {
		wantStates, wantWorkers := []string{}, []string(nil)
		written := make(chan error, len(step.roles))
		for _, role := range step.roles {
			next := step.next(claims[role])
			wantStates = append(wantStates, claimMoved(role, claims[role].State, next.State))
			if step.worker != "" {
				wantWorkers = append(wantWorkers, fmt.Sprintf(step.worker, role))
			}
			go func() { written <- claimWritten(s.PutClaim(ctx, next)) }()
			claims[role] = next
		}
		for range step.roles {
			if err := <-written; err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
		}
		states := []string{}
		for _, change := range sentStates(t, s) {
			states = append(states, moved(change.Changes)...)
			for _, field := range change.Changes {
				shown[field.Role] = string(field.New)
			}
		}
		slices.Sort(states)
		if !slices.Equal(states, wantStates) {
			t.Errorf("%s queued the state changes %q, want %q", step.name, states, wantStates)
		}
		if read := shownStates(t, s); !maps.Equal(shown, read) || len(read) != len(both) {
			t.Errorf("after %s a reader of the changes shows %v and a whole read %v, want both agents and the same states", step.name, shown, read)
		}
		if got := queuedRoleHolders(t, s); !slices.Equal(got, step.holders) {
			t.Errorf("%s queued the role holders of %v, want %v", step.name, got, step.holders)
		}
		sentRoleHolders(t, s)
		if got := workers.sent(); !slices.Equal(got, wantWorkers) {
			t.Errorf("%s queued the worker events %q, want %q", step.name, got, wantWorkers)
		}
	}
}
