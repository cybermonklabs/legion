package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// startWaitsForPod queues a start of role on the rig's issue as a try of the outbox leaves it when
// the issue's pod was built before role (the outbox's roleWaitsForItsPod): its awaits_pod_since is
// the moment that try ended (record.Store.RetryOutbox), its last error begins with
// pods.StartWaitsForPodPrefix, and it is due again in an hour.
func (r *idleRig) startWaitsForPod(t *testing.T, role claim.Role) {
	t.Helper()
	r.startWaitsForPodClaim(t, role, "")
}

// startWaitsForPodClaim is startWaitsForPod for a start whose row names the claim named, "" for
// none. A named claim runs in its own slot (claim.Token.Slot), which can be no role's
// (`implementer-2`).
func (r *idleRig) startWaitsForPodClaim(t *testing.T, role claim.Role, named claim.Token) {
	t.Helper()
	r.startWaitsForPodOn(t, role, named, "", false)
}

// startWaitsForPodOn is startWaitsForPodClaim for a start whose row also names branch, a task's
// own branch (record.SuperviseRequest.Branch), "" for the issue's own, and, where startAt is set, a
// start at the issue's branch (record.SuperviseRequest.StartAt), as the outbox's
// workingCopyWaitsForItsPod leaves a start whose role runs `legion working-copy` in a pod whose
// `legion` lacks it.
func (r *idleRig) startWaitsForPodOn(t *testing.T, role claim.Role, named claim.Token, branch string, startAt bool) {
	t.Helper()
	if _, err := r.pool.Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, awaits_pod_since)
		values ('supervise', $1, jsonb_strip_nulls(jsonb_build_object('op', 'start', 'tree', $2::text, 'role', $3::text, 'generation', 1,
			'claim', nullif($5::text, ''), 'branch', nullif($6::text, ''),
			'startAt', case when $7::boolean then jsonb_build_object('bookmark', 'legion/' || $1::text, 'base', 'main') end)), 1,
			now() + interval '1 hour', $4, now())`,
		r.issue.Key, r.issue.Tree, string(role),
		pods.StartWaitsForPodPrefix+string(role)+" of "+r.issue.Key+", in the pod pod-1", string(named), branch, startAt); err != nil {
		t.Fatalf("queue the waiting start of %s (branch %q, start at the branch %t): %v", role, branch, startAt, err)
	}
}

// podWaitHeldNotices are the reasons of the pod-wait-held controller notices queued for issue.
func podWaitHeldNotices(t *testing.T, r *idleRig) []string {
	t.Helper()
	rows, err := r.pool.Query(context.Background(), `select coalesce(payload->>'reason', '') from outbox
		where issue = $1 and kind = $2 and payload->>'kind' = $3 order by id`,
		r.issue.Key, string(record.OutboxKindControllerNotice), string(record.PodWaitHeldNotice))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var reasons []string
	for rows.Next() {
		var reason string
		if err := rows.Scan(&reason); err != nil {
			t.Fatal(err)
		}
		reasons = append(reasons, reason)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return reasons
}

// A suspension the operator or the controller holds over a pod a role's start waits for is a
// wait nothing ends until the one who suspended the claim acts: the idle release of a pod no
// claim holds (releaseUnownedPod) keeps the pod for the suspension. The controller is told once
// for each streak of that hold, with what holds the pod and who suspended the claim, and told
// again only when a later streak begins.
func TestAnOperatorsSuspensionThatHoldsAWaitingPodIsToldOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("a start waits for the pod", func(t *testing.T) {
		rig := newIdleRig(t)
		rig.w.records = rig.issues
		rig.suspendedByOperator(t)
		rig.startWaitsForPod(t, "checker")

		rig.w.releaseUnownedPods(ctx)
		notices := podWaitHeldNotices(t, rig)
		if len(notices) != 1 {
			t.Fatalf("the first pass queued %d pod-wait-held notices, want one", len(notices))
		}
		for _, want := range []string{"checker", rig.issue.Key, "The operator suspended implementer (suspended)."} {
			if !strings.Contains(notices[0], want) {
				t.Errorf("the notice's reason %q does not name %q", notices[0], want)
			}
		}
		if strings.Contains(notices[0], "The controller suspended") {
			t.Errorf("the notice's reason %q names the controller, want the operator alone", notices[0])
		}
		if holds := rig.records(t).Holds; len(holds) != 1 {
			t.Errorf("holds recorded = %+v, want the pass's one hold", holds)
		}

		rig.w.releaseUnownedPods(ctx)
		if notices := podWaitHeldNotices(t, rig); len(notices) != 1 {
			t.Errorf("after a second pass the outbox holds %d pod-wait-held notices, want the first alone", len(notices))
		}

		if err := rig.st.EndPodHoldStreaks(ctx, "legion", rig.issue.Key); err != nil {
			t.Fatal(err)
		}
		rig.w.releaseUnownedPods(ctx)
		if notices := podWaitHeldNotices(t, rig); len(notices) != 2 {
			t.Errorf("after the streak ended and the hold read again the outbox holds %d pod-wait-held notices, want two", len(notices))
		}
	})
	t.Run("the controller's suspension holds the pod", func(t *testing.T) {
		rig := newIdleRig(t)
		rig.w.records = rig.issues
		rig.suspendedAs(t, supervise.SuspendedByController)
		rig.startWaitsForPod(t, "checker")

		rig.w.releaseUnownedPods(ctx)
		notices := podWaitHeldNotices(t, rig)
		if len(notices) != 1 {
			t.Fatalf("the pass queued %d pod-wait-held notices, want one", len(notices))
		}
		if !strings.Contains(notices[0], "The controller suspended implementer (suspended).") || strings.Contains(notices[0], "The operator suspended") {
			t.Errorf("the notice's reason %q, want it to name the controller's suspension of the implementer and no operator", notices[0])
		}
	})
	t.Run("no start waits", func(t *testing.T) {
		rig := newIdleRig(t)
		rig.w.records = rig.issues
		rig.suspendedByOperator(t)
		rig.w.releaseUnownedPods(ctx)
		if notices := podWaitHeldNotices(t, rig); len(notices) != 0 {
			t.Errorf("a pass over a pod no start waits for queued %d pod-wait-held notices, want none", len(notices))
		}
	})
}

// The notice of a held suspension that keeps a waiting pod says what the pod was made without or
// before, as the notice of a held update round says it (podMadeList), from what the runtime reads
// the pod the issue's Sandbox holds as lacking (startPodLack): a start in a slot the pod lacks, the
// second implementer's `implementer-2`, by that slot; a start whose role the pod lacks by its role,
// in the words the notice has always had; and both where both wait. The control is the notice
// saying of every wait that the pod was made before the deployment defined its roles, which says
// the pod lacks the role implementer, which it holds.
func TestAnUnownedPodWaitNoticeNamesWhetherThePodLacksARoleOrASlot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const pod = "pod-1"
	const slot = "implementer-2, the slot of the claim's agent"
	for _, tc := range []struct {
		name string
		// lacks is what the rig's runtime reads the pod as lacking.
		lacks   map[claim.Role]string
		second  bool
		checker bool
		want    []string
		not     string
	}{
		{name: "the pod lacks the slot of a claim's agent", lacks: map[claim.Role]string{"implementer-2": pod}, second: true,
			want: []string{"implementer of LEGION-208 cannot start.", "was made without " + slot + ", and no role runs in it."},
			not:  "before the deployment defined"},
		{name: "the pod lacks a role", lacks: map[claim.Role]string{checkerRole: pod}, checker: true,
			want: []string{"checker of LEGION-208 cannot start.", "was made before the deployment defined checker, and no role runs in it."},
			not:  "the slot of the claim's agent"},
		{name: "the pod lacks a slot and a role", lacks: map[claim.Role]string{"implementer-2": pod, checkerRole: pod}, second: true, checker: true,
			want: []string{"implementer, checker of LEGION-208 cannot start.",
				"was made without " + slot + ", and before the deployment defined checker, and no role runs in it."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIdleRig(t)
			rig.w.records = rig.issues
			rig.suspendedByOperator(t)
			rig.rt.mu.Lock()
			rig.rt.lacks = tc.lacks
			rig.rt.mu.Unlock()
			rig.rt.ScriptIssuePod(rig.issue.Key, pod)
			if tc.second {
				rig.startWaitsForPodClaim(t, claim.RoleImplementer, agentClaimToken(t, rig.issue.Key, "implementer-2"))
			}
			if tc.checker {
				rig.startWaitsForPod(t, "checker")
			}

			rig.w.releaseUnownedPods(ctx)
			notices := podWaitHeldNotices(t, rig)
			if len(notices) != 1 {
				t.Fatalf("the pass queued %d pod-wait-held notices, want one", len(notices))
			}
			for _, want := range tc.want {
				if !strings.Contains(notices[0], want) {
					t.Errorf("the notice's reason %q does not say %q", notices[0], want)
				}
			}
			if tc.not != "" && strings.Contains(notices[0], tc.not) {
				t.Errorf("the notice's reason %q says %q, want it not to", notices[0], tc.not)
			}
		})
	}
}

// The notice of a held suspension that keeps a waiting pod names no cause of a start's wait that
// the runtime does not read (startPodLack): where the runtime names no pod the issue's Sandbox
// holds, or reads no lack of a start in the pod it names, the notice says the pod was made without
// a slot, a role or a command the start needs, and not which; beside a start whose slot the
// runtime reads the pod as lacking, it names that slot, then those words. A start's own slot, role
// and branch cannot say which the pod lacks: the outbox fences a start on its slot and its role
// before `legion working-copy`, so a start of the checker on a task's own branch can wait on its
// role. The control is unownedPodWaiters as it stood, which read a start the runtime read nothing
// of from the start itself, its slot where that is not its role's own, else its task branch, else
// its role: the checker's start on the task branch was told as waiting on that branch.
func TestAnUnownedPodWaitNoticeNamesNoUnreadCause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const pod, branch = "pod-1", "legion/LEGION-208.b"
	const unread = "without a slot, a role or a command this start needs"
	for _, tc := range []struct {
		name string
		// pod is the pod the rig's runtime says the issue's Sandbox holds, "" for none it names, and
		// lacks what it reads that pod as lacking. It reads no pod that lacks `legion working-copy`.
		pod   string
		lacks map[claim.Role]string
		// second queues a start of the second implementer, `implementer-2`, before the checker's.
		second    bool
		want, not []string
	}{
		{name: "the runtime names no pod",
			want: []string{"checker of LEGION-208 cannot start.", "was made " + unread + ", and no role runs in it."},
			not:  []string{"without `legion working-copy`", "before the deployment defined", "the slot of the claim's agent"}},
		{name: "the runtime reads no lack of the start", pod: pod,
			want: []string{"checker of LEGION-208 cannot start.", "was made " + unread + ", and no role runs in it."},
			not:  []string{"without `legion working-copy`", "before the deployment defined", "the slot of the claim's agent"}},
		{name: "beside a start whose slot the runtime reads the pod as lacking", pod: pod, lacks: map[claim.Role]string{"implementer-2": pod}, second: true,
			want: []string{"implementer, checker of LEGION-208 cannot start.",
				"was made without implementer-2, the slot of the claim's agent, and " + unread + ", and no role runs in it."},
			not: []string{"without `legion working-copy`", "before the deployment defined"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIdleRig(t)
			rig.w.records = rig.issues
			rig.suspendedByOperator(t)
			rig.rt.mu.Lock()
			rig.rt.lacks = tc.lacks
			rig.rt.mu.Unlock()
			if tc.pod != "" {
				rig.rt.ScriptIssuePod(rig.issue.Key, tc.pod)
			}
			if tc.second {
				rig.startWaitsForPodClaim(t, claim.RoleImplementer, agentClaimToken(t, rig.issue.Key, "implementer-2"))
			}
			rig.startWaitsForPodOn(t, checkerRole, "", branch, false)

			rig.w.releaseUnownedPods(ctx)
			notices := podWaitHeldNotices(t, rig)
			if len(notices) != 1 {
				t.Fatalf("the pass queued %d pod-wait-held notices, want one", len(notices))
			}
			for _, want := range tc.want {
				if !strings.Contains(notices[0], want) {
					t.Errorf("the notice's reason %q does not say %q", notices[0], want)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(notices[0], not) {
					t.Errorf("the notice's reason %q says %q, want it not to", notices[0], not)
				}
			}
		})
	}
}

// The notice of a held suspension that keeps a waiting pod words each start's wait as the runtime
// reads the pod the issue's Sandbox holds (startPodLack, the walk's one rule of what a pod lacks of
// a start), not from the start's slot's name: a start whose role runs `legion working-copy` where
// the pod's `legion` lacks it waits on that command — one on a task's own branch, one of the second
// implementer, `implementer-2`, whose slot the pod has, and a next change's start that names a
// start at the issue's branch and no branch of its own — a start of `implementer-2` waits on its
// slot where the pod lacks it, and a start of the checker on its role. Where they wait together,
// the notice names the slot, then the role, then the command. The control is the notice as it
// stood, which read the slot and the role alone, and read a start the runtime found no such lack
// of as one that lacks its slot where that is not its role's own and its role otherwise: a start on
// the branch read as a lacked role or slot.
func TestAnUnownedPodWaitNoticeWordsEachWaitAsTheRuntimeReadsThePod(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const pod, branch = "pod-1", "legion/LEGION-208.b"
	const slot = "implementer-2, the slot of the claim's agent"
	const command = "without `legion working-copy`"
	type start struct {
		agent   claim.Agent
		role    claim.Role
		branch  string
		startAt bool
	}
	for _, tc := range []struct {
		name string
		// lacks and lacksWorkingCopy are what the rig's runtime reads the pod as lacking.
		lacks            map[claim.Role]string
		lacksWorkingCopy string
		// starts wait in this order; an empty agent is the role's own.
		starts    []start
		want, not []string
	}{
		{name: "a start on a task branch, in a pod that lacks the command", lacksWorkingCopy: pod,
			starts: []start{{role: claim.RoleImplementer, branch: branch}},
			want:   []string{"implementer of LEGION-208 cannot start.", "was made " + command + ", and no role runs in it."},
			not:    []string{"before the deployment defined", "the slot of the claim's agent"}},
		{name: "a start on a task branch of an agent whose slot the pod has, in a pod that lacks the command", lacksWorkingCopy: pod,
			starts: []start{{agent: "implementer-2", role: claim.RoleImplementer, branch: branch}},
			want:   []string{"implementer of LEGION-208 cannot start.", "was made " + command + ", and no role runs in it."},
			not:    []string{"before the deployment defined", "the slot of the claim's agent"}},
		{name: "a next change's start at the issue's branch, in a pod that lacks the command", lacksWorkingCopy: pod,
			starts: []start{{role: claim.RoleImplementer, startAt: true}},
			want:   []string{"implementer of LEGION-208 cannot start.", "was made " + command + ", and no role runs in it."},
			not:    []string{"before the deployment defined", "the slot of the claim's agent", "a slot, a role or a command"}},
		{name: "a slot the pod lacks", lacks: map[claim.Role]string{"implementer-2": pod},
			starts: []start{{agent: "implementer-2", role: claim.RoleImplementer}},
			want:   []string{"implementer of LEGION-208 cannot start.", "was made without " + slot + ", and no role runs in it."},
			not:    []string{"before the deployment defined", command}},
		{name: "a role the pod lacks", lacks: map[claim.Role]string{checkerRole: pod},
			starts: []start{{role: checkerRole}},
			want:   []string{"checker of LEGION-208 cannot start.", "was made before the deployment defined checker, and no role runs in it."},
			not:    []string{"the slot of the claim's agent", command}},
		{name: "a slot, a role and the command the pod lacks", lacks: map[claim.Role]string{"implementer-2": pod, checkerRole: pod}, lacksWorkingCopy: pod,
			starts: []start{{agent: "implementer-2", role: claim.RoleImplementer}, {role: checkerRole}, {role: claim.RoleTester, branch: branch}},
			want: []string{"implementer, checker, tester of LEGION-208 cannot start.",
				"was made without " + slot + ", and before the deployment defined checker, and " + command + ", and no role runs in it."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIdleRig(t)
			rig.w.records = rig.issues
			rig.suspendedByOperator(t)
			rig.rt.mu.Lock()
			rig.rt.lacks, rig.rt.lacksWorkingCopy = tc.lacks, tc.lacksWorkingCopy
			rig.rt.mu.Unlock()
			rig.rt.ScriptIssuePod(rig.issue.Key, pod)
			for _, s := range tc.starts {
				var named claim.Token
				if s.agent != "" {
					named = agentClaimToken(t, rig.issue.Key, s.agent)
				}
				rig.startWaitsForPodOn(t, s.role, named, s.branch, s.startAt)
			}

			rig.w.releaseUnownedPods(ctx)
			notices := podWaitHeldNotices(t, rig)
			if len(notices) != 1 {
				t.Fatalf("the pass queued %d pod-wait-held notices, want one", len(notices))
			}
			for _, want := range tc.want {
				if !strings.Contains(notices[0], want) {
					t.Errorf("the notice's reason %q does not say %q", notices[0], want)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(notices[0], not) {
					t.Errorf("the notice's reason %q says %q, want it not to", notices[0], not)
				}
			}
		})
	}
}

// refusePodHolds has pool's database refuse every new hold streak (pod_holds), as a store that
// fails the write does, until the func it answers lifts the refusal. pool must be a database of the
// test's own (isolatedOutboxPool), since the trigger stays on it.
func refusePodHolds(t *testing.T, pool *store.Pool) (lift func()) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`create function refuse_pod_holds() returns trigger language plpgsql as $$
		begin raise exception 'the store refuses the hold record'; end $$`,
		`create trigger refuse_pod_holds before insert on pod_holds for each row execute function refuse_pod_holds()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("make the store refuse the hold record: %v", err)
		}
	}
	return func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `drop trigger refuse_pod_holds on pod_holds`); err != nil {
			t.Fatalf("lift the store's refusal of the hold record: %v", err)
		}
	}
}

// The notice of a held suspension that keeps a waiting pod and the streak it is told once for are
// one write: the pass queues the notice in the transaction that records its hold
// (store.RecordPodHoldTx), so a store that refuses either write keeps neither. A refused notice
// leaves no streak, and a refused hold record leaves no notice; once the store takes both, the next
// pass opens the streak and tells it, and the pass after it tells nothing. The control is the
// notice queued in a transaction of its own before the hold is recorded, which recorded the streak
// of a refused notice, so no later pass told it, and kept the notice of a refused record, so the
// next pass told the streak again.
func TestASuspensionsNoticeAndItsStreakAreWrittenTogether(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		refuse func(*testing.T, *store.Pool) func()
	}{
		{name: "the store refuses the notice", refuse: refusePodWaitHeld},
		{name: "the store refuses the hold record", refuse: refusePodHolds},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIdleRig(t)
			rig.w.records = rig.issues
			rig.suspendedByOperator(t)
			rig.startWaitsForPod(t, "checker")
			lift := tc.refuse(t, rig.pool)

			rig.w.releaseUnownedPods(ctx)
			if notices := podWaitHeldNotices(t, rig); len(notices) != 0 {
				t.Errorf("the pass whose write the store refused queued %d pod-wait-held notices, want none: the pass recorded no streak", len(notices))
			}
			if holds := rig.records(t).Holds; len(holds) != 0 {
				t.Errorf("the pass whose write the store refused recorded the holds %+v, want none: the pass queued no notice", holds)
			}

			lift()
			rig.w.releaseUnownedPods(ctx)
			rig.w.releaseUnownedPods(ctx)
			if notices := podWaitHeldNotices(t, rig); len(notices) != 1 {
				t.Errorf("after the store took both writes, two passes queued %d pod-wait-held notices in all, want one", len(notices))
			}
			if holds := rig.records(t).Holds; len(holds) != 1 {
				t.Errorf("after the store took both writes, two passes recorded the holds %+v, want one streak", holds)
			}
		})
	}
}
