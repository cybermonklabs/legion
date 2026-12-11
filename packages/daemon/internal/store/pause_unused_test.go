package store

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// unusedHoldOf is the one hold PausePodHoldsSince reads for the root issue's pod, read at an hour
// past pausedAt, with the idle view of the same pod (idleViewOf): the round clock's and the
// unowned release's reading of unusedPausePod. It holds the third reading, the standing hold as
// PausePodHoldOf reads it, to the round clock's UnusedSince, so every test that reads the rule
// through it reads all three readings. The control is PausePodHoldOf leaving UnusedSince zero.
func unusedHoldOf(t *testing.T, st *Store) (PausePodHold, pods.IdleView) {
	t.Helper()
	ctx := context.Background()
	holds, err := st.PausePodHoldsSince(ctx, "LEGION", pausedAt, pausedAt.Add(time.Hour), nil, nil)
	if err != nil || len(holds) != 1 {
		t.Fatalf("holds = %+v, %v, want the one hold of %s", holds, err, rootIssue)
	}
	view := idleViewOf(t, st, rootIssue)
	if of, stands, err := st.PausePodHoldOf(ctx, "LEGION", rootIssue); err != nil || !stands || of.ID != holds[0].ID ||
		!of.UnusedSince.Equal(holds[0].UnusedSince) || !of.RolesOnlySince.Equal(holds[0].RolesOnlySince) ||
		!slices.Equal(of.RolesOnly, holds[0].RolesOnly) || !slices.Equal(view.PauseRolesOnly, holds[0].RolesOnly) {
		t.Fatalf("PausePodHoldOf = %+v, %t, %v (view.PauseRolesOnly=%v); want hold %d standing, unused since %s, rolesOnly %v since %s as PausePodHoldsSince reads it",
			of, stands, err, view.PauseRolesOnly, holds[0].ID, holds[0].UnusedSince, holds[0].RolesOnly, holds[0].RolesOnlySince)
	}
	return holds[0], view
}

// heldAndResumedPod is the root issue's pod as a pause left it once it ended: the pause held the
// pod at pausedAt and ended a minute later, which it answers. The pod has no claim.
func heldAndResumedPod(t *testing.T, st *Store) time.Time {
	t.Helper()
	openRunningTree(t, st)
	pause, _ := pauseLegion(t, st, pausedAt)
	if _, err := holdPod(st, pause, rootIssue, pausedAt); err != nil {
		t.Fatal(err)
	}
	ended := pausedAt.Add(time.Minute)
	endPause(t, st, pause.ID, ended)
	return ended
}

// A row a pause held keeps the pod by one rule alone (unusedPausePod), whatever the row's kind,
// and the rows that wait for a role (idleWaitingRow) do not restate it. A start queued for news
// alone, a worker start that waits for an admission slot its issue does not hold, a phase-ended
// message to a role with no claim on the issue, and a role message are each a row no waiting rule
// counts. Each of them, held by the pause, keeps the pod used after the pause ended, for both
// readers of the rule. With no such row, the same pod reads unused from the pause's end.
func TestAHeldRowKeepsItsPodUsedThoughNoWaitingRuleCountsIt(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	ended := heldAndResumedPod(t, st)
	servingReleasedClaim(t, st, claim.RoleArchitect)
	if hold, view := unusedHoldOf(t, st); !view.PauseUnused || !hold.UnusedSince.Equal(ended) {
		t.Fatalf("control: with no held row, unused = %t since %s, want unused since the pause's end %s",
			view.PauseUnused, hold.UnusedSince, ended)
	}
	var pause int64
	if err := st.Pool().QueryRow(ctx, `select id from project_pauses where project = 'LEGION'`).Scan(&pause); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, payload string }{
		{"supervise", `{"op":"start","news":true,"role":"implementer"}`},
		{"supervise", `{"op":"start","needsSlot":true,"role":"implementer"}`},
		{"phase_ended", `{"role":"tester"}`},
		{"role_message", `{"role":"legion-legion-legion-208-architect","body":"held work"}`},
	} {
		var id int64
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, held_by_pause)
			values ($1, $2, $3::jsonb, 0, now(), '', '', $4) returning id`, tc.kind, rootIssue, tc.payload, pause).Scan(&id); err != nil {
			t.Fatal(err)
		}
		hold, view := unusedHoldOf(t, st)
		if view.Waiting {
			t.Errorf("held %s %s waits for a role; the waiting rows must leave held rows to unusedPausePod", tc.kind, tc.payload)
		}
		if view.PauseUnused || !hold.UnusedSince.IsZero() {
			t.Errorf("held %s %s: unused = %t since %s, want the held row to keep its pod used", tc.kind, tc.payload,
				view.PauseUnused, hold.UnusedSince)
		}
		if _, err := st.Pool().Exec(ctx, `delete from outbox where id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPauseHoldCountsOnlyTheWaitingReviewersOwnMessagesAsClaims(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	ended := heldAndResumedPod(t, st)
	for _, c := range []supervise.Claim{
		{Token: "legion-legion-legion-208-reviewer", Project: "legion", Tree: rootIssue, Issue: rootIssue,
			Role: claim.RoleReviewer, TreeEpoch: 1, Generation: 1, State: supervise.StateLaunching},
		{Token: "legion-legion-legion-208-tester", Project: "legion", Tree: rootIssue, Issue: rootIssue,
			Role: claim.RoleTester, TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended},
		{Token: "legion-legion-legion-209-reviewer", Project: "legion", Tree: rootIssue, Issue: "LEGION-209",
			Role: claim.RoleReviewer, TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended},
	} {
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	var pause int64
	if err := st.Pool().QueryRow(ctx, `select id from project_pauses where project = 'LEGION'`).Scan(&pause); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, kind, payload, waiting string
		wantClaimsOnly               bool
	}{
		{"reviewer's conflict or other role message", "role_message", `{"role":"legion-legion-legion-208-reviewer","body":"held work"}`, rootIssue, true},
		{"reviewer's merge-forward row", "merge_forward", `{"role":"reviewer","step":"hold"}`, rootIssue, true},
		{"tester's merge-forward row", "merge_forward", `{"role":"tester","step":"hold"}`, rootIssue, false},
		{"message to this issue's tester", "role_message", `{"role":"legion-legion-legion-208-tester","body":"held work"}`, rootIssue, false},
		{"message to another issue's reviewer", "role_message", `{"role":"legion-legion-legion-209-reviewer","body":"held work"}`, rootIssue, false},
		{"only another issue is waiting", "role_message", `{"role":"legion-legion-legion-208-reviewer","body":"held work"}`, "LEGION-209", false},
		{"held launch", "supervise", `{"op":"start","role":"reviewer"}`, rootIssue, false},
		{"missing recipient", "role_message", `{"body":"held work"}`, rootIssue, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var id int64
			if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, held_by_pause)
				values ($1, $2, $3::jsonb, 0, now(), '', '', $4) returning id`, tc.kind, rootIssue, tc.payload, pause).Scan(&id); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := st.Pool().Exec(ctx, `delete from outbox where id = $1`, id); err != nil {
					t.Error(err)
				}
			})
			holds, err := st.PausePodHoldsSince(ctx, "LEGION", pausedAt, pausedAt.Add(time.Hour), []string{tc.waiting}, nil)
			if err != nil || len(holds) != 1 {
				t.Fatalf("read the ended pause's one standing hold: %+v, %v", holds, err)
			}
			hold := holds[0]
			want := time.Time{}
			if tc.wantClaimsOnly {
				want = ended
			}
			if !hold.ClaimsOnlySince.Equal(want) {
				t.Errorf("hold reads claims only since %s, want %s", hold.ClaimsOnlySince, want)
			}
		})
	}
}

// unusedPausePod reads a claim that may still run in the pod by claimMayRun, the store's one
// statement of such a claim, so the held pod of an ended pause reads unused exactly where
// StoredClaimMayRun reads that the pod's one claim may not run: for every claim state, with a
// locator recorded and with none.
func TestTheUnusedPodReadsAClaimThatMayRunAsClaimMayRunDoes(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	ended := heldAndResumedPod(t, st)
	token := claim.Token("legion-legion-legion-208-implementer")
	locator := &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "31001:900001",
		Tmux: &runtime.TmuxLocator{Window: "@3", Pane: "%41"}}
	seen := map[bool]int{}
	for _, state := range supervise.States() {
		for _, at := range []*runtime.Locator{nil, locator} {
			c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
				Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: state, Locator: at}
			if state == supervise.StateSuspended {
				c.SuspendedBy = supervise.SuspendedByReleased
			}
			if err := st.PutClaim(ctx, c); err != nil {
				t.Fatalf("put the %s claim with locator %t: %v", state, at != nil, err)
			}
			may, err := st.StoredClaimMayRun(ctx, token, math.MaxInt64)
			if err != nil {
				t.Fatal(err)
			}
			seen[may]++
			hold, view := unusedHoldOf(t, st)
			if view.PauseUnused == may || hold.UnusedSince.IsZero() != may || (!may && !hold.UnusedSince.Equal(ended)) {
				t.Errorf("a %s claim with locator %t: claimMayRun = %t, but unused = %t since %s", state, at != nil, may,
					view.PauseUnused, hold.UnusedSince)
			}
		}
	}
	if seen[true] == 0 || seen[false] == 0 {
		t.Fatalf("claims read as may run / may not run = %d / %d, want both kinds read", seen[true], seen[false])
	}
}

// A held pod of an ended pause that only claims of its issue still need, a claim that may run or a
// role a pause still owes a launch, is read with those claims (PausePodHold.ClaimsOnly) from the
// pause's end (ClaimsOnlySince), each once. That is what lets a round tell a pod that only its own
// waiting launch keeps (internal/daemon's podHolds.awaited). Anything else that needs the pod
// leaves both unset: a row a pause held, or a launch owed to a role with no claim. A pod nothing
// needs reads unused, with neither set.
func TestAHeldPodThatOnlyClaimsNeedIsReadWithThoseClaims(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	ended := heldAndResumedPod(t, st)
	var pause int64
	if err := st.Pool().QueryRow(ctx, `select id from project_pauses where project = 'LEGION'`).Scan(&pause); err != nil {
		t.Fatal(err)
	}
	token := claim.Token("legion-legion-legion-208-implementer")
	put := func(state supervise.ClaimState) {
		t.Helper()
		c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
			Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: state}
		if state == supervise.StateSuspended {
			c.SuspendedBy = supervise.SuspendedByReleased
		}
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("put the %s implementer: %v", state, err)
		}
	}
	owe := func(role claim.Role) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, clock_at, pause_id)
			values (0, 'legion', $1, $2, $6, $3, $4, $4, $5)`, rootIssue, string(role), pods.WakePause, ended, pause, "legion-legion-"+strings.ToLower(rootIssue)+"-"+string(role)); err != nil {
			t.Fatalf("owe the %s a launch: %v", role, err)
		}
	}
	want := func(when string, unused bool, only []claim.Token) {
		t.Helper()
		h, _ := unusedHoldOf(t, st)
		wantSince := time.Time{}
		if only != nil {
			wantSince = ended
		}
		if h.UnusedSince.IsZero() == unused || !h.ClaimsOnlySince.Equal(wantSince) || !slices.Equal(h.ClaimsOnly, only) {
			t.Errorf("%s: unused since %s, claims only %v since %s; want unused %t and claims only %v since %s",
				when, h.UnusedSince, h.ClaimsOnly, h.ClaimsOnlySince, unused, only, wantSince)
		}
	}

	put(supervise.StateSuspended)
	want("with a released implementer", true, nil)
	put(supervise.StateLaunching)
	want("with a launching implementer", false, []claim.Token{token})
	var row int64
	if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, held_by_pause)
		values ('role_message', $1, '{"role":"legion-legion-legion-208-implementer","body":"held"}'::jsonb, 0, now(), '', '', $2) returning id`,
		rootIssue, pause).Scan(&row); err != nil {
		t.Fatal(err)
	}
	want("with a row the pause held", false, nil)
	if _, err := st.Pool().Exec(ctx, `delete from outbox where id = $1`, row); err != nil {
		t.Fatal(err)
	}
	put(supervise.StateSuspended)
	owe(claim.RoleImplementer)
	want("with a launch owed to the released implementer", false, []claim.Token{token})
	put(supervise.StateLaunching)
	want("with a launch owed to the launching implementer", false, []claim.Token{token})
	owe(claim.RoleTester)
	want("with a launch owed to a tester with no claim", false, nil)
}

// The update round's keep of a held pod that a launch waits on is the controller's decline
// (claim.RoleController), and whether the controller was told of the pod is read apart from whether
// the architect was (recordDecline). Each step records a Kept decline of one pod in turn and reads
// whether it queued its message: a silent keep tells nobody and keeps no notice back; the
// controller is told once for each result of the pod, and again where the result changes; the
// architect's notice of the pod and the controller's keep each other back in neither order.
func TestTheControllersKeepNoticeIsToldApartFromTheArchitects(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	at := pausedAt
	for _, step := range []struct {
		name    string
		role    claim.Role
		reason  string
		commits int
		tells   bool
		silent  bool
	}{
		{name: "a silent keep", role: claim.RoleArchitect, reason: pods.DeclineUnpushedWork, commits: 1, silent: true},
		{name: "the controller's first notice of the pod", role: claim.RoleController, reason: pods.DeclineUnpushedWork, commits: 1, tells: true},
		{name: "the controller, the same result again", role: claim.RoleController, reason: pods.DeclineUnpushedWork, commits: 1},
		{name: "the architect's notice of the same pod", role: claim.RoleArchitect, reason: pods.DeclineUnpushedWork, commits: 1, tells: true},
		{name: "the architect's notice again", role: claim.RoleArchitect, reason: pods.DeclineUnpushedWork, commits: 1},
		{name: "the controller after the architect's notice", role: claim.RoleController, reason: pods.DeclineUnpushedWork, commits: 1, tells: true},
		{name: "the controller, a failed read", role: claim.RoleController, reason: pods.DeclineWorkspaceUnread, tells: true},
		{name: "the controller, a failed read again", role: claim.RoleController, reason: pods.DeclineWorkspaceUnread},
		{name: "the controller, work found after it", role: claim.RoleController, reason: pods.DeclineUnpushedWork, commits: 2, tells: true},
	} {
		at = at.Add(time.Minute)
		decline := IdleReleaseDecline{At: at, Role: step.role, Reason: step.reason, Head: "head", Commits: step.commits,
			PodUID: "pod-a", Kept: true}
		if !step.silent {
			decline.Message = &IdleReleaseRow{Kind: "role_message",
				Payload: []byte(`{"role":"legion-legion-legion-208-architect","body":"` + step.name + `"}`)}
		}
		queued, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, decline)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if queued != step.tells {
			t.Errorf("%s: queued its message = %t, want %t", step.name, queued, step.tells)
		}
	}
}

// A silent Kept decline (Kept, with no message), the keep a launch writes over its read of every
// head of a pod a stop of a project's pause covers (internal/daemon's recordPauseStopKept), or the
// idle release's read of every head, tells nobody. Over a role worker's row of the same pod and
// the same work it is therefore a read that role was already told of (recordDecline's same): the
// row stays the implementer's, and the implementer's next read of that work queues it no message.
// A role worker is told only of work, since a read through a role that fails tells nobody, so over
// its row the work and the pod alone decide, and the row's reason, the result of the last read, is
// no part of it. Each case holds this: the silent keep straight after the implementer's decline,
// and a silent keep whose read of the same pod failed (pods.DeclineWorkspaceUnread) between them,
// which moves the row's reason to the failed read and keeps the implementer's row and its work.
//
// Two wrong copies fail it. One compares told_reason on every row: the implementer's row holds
// none, so in each case the silent keep of the work replaces the row whole as the architect's, and
// the implementer's next read of the same work tells it again. The other compares the row's reason
// on a row of any role but the controller: after the failed read the row's reason is the failed
// read's, so the silent keep of the work replaces the row as the architect's, and the implementer
// is told again.
func TestASilentKeepOverARoleWorkersDeclineOfTheSameWorkKeepsTheRowAndTellsTheRoleNothingMore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// failedRead is a silent keep of pod-a whose read failed, between the implementer's
		// decline and the silent keep of the work.
		failedRead bool
	}{
		{name: "the silent keep straight after the implementer's decline"},
		{name: "a silent keep of a failed read between the implementer's decline and the keep of the work", failedRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			message := IdleReleaseRow{Kind: "role_message", Payload: []byte(`{"role":"legion-legion-legion-208-implementer","body":"push your work"}`)}
			work := IdleReleaseDecline{At: pausedAt, Role: claim.RoleImplementer, Reason: pods.DeclineUnpushedWork, Head: "head", Commits: 1,
				PodUID: "pod-a", Message: &message}
			// read is the role and pod the decline row names, and the messages queued for the issue.
			read := func(when string) (role, pod string, messages int) {
				t.Helper()
				if err := st.Pool().QueryRow(ctx, `select role, pod_uid, (select count(*) from outbox where issue = $1 and kind = 'role_message')
					from idle_release_declines where issue = $1`, rootIssue).Scan(&role, &pod, &messages); err != nil {
					t.Fatalf("read the decline of %s %s: %v", rootIssue, when, err)
				}
				return role, pod, messages
			}

			told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, work)
			if err != nil {
				t.Fatalf("the implementer's decline of the work in pod-a: %v", err)
			}
			if role, pod, messages := read("after the implementer's decline"); !told || role != "implementer" || pod != "pod-a" || messages != 1 {
				t.Fatalf("after the implementer's decline: told %t, the row the %s's of %q, %d messages; want the implementer told, its row of pod-a, one message",
					told, role, pod, messages)
			}

			at := pausedAt
			if tc.failedRead {
				at = at.Add(time.Minute)
				failed := IdleReleaseDecline{At: at, Role: claim.RoleArchitect, Reason: pods.DeclineWorkspaceUnread, PodUID: "pod-a", Kept: true}
				if told, err = st.DeclinePodReplacement(ctx, "legion", rootIssue, failed); err != nil {
					t.Fatalf("the silent keep of a failed read of pod-a: %v", err)
				}
				if role, pod, messages := read("after the silent keep of a failed read"); told || role != "implementer" || pod != "pod-a" || messages != 1 {
					t.Fatalf("after the silent keep of a failed read: told %t, the row the %s's of %q, %d messages; want nobody told and still the implementer's row of pod-a, one message",
						told, role, pod, messages)
				}
			}

			keep := work
			at = at.Add(time.Minute)
			keep.At, keep.Role, keep.Message, keep.Kept = at, claim.RoleArchitect, nil, true
			if told, err = st.DeclinePodReplacement(ctx, "legion", rootIssue, keep); err != nil {
				t.Fatalf("the silent keep of the same work in pod-a: %v", err)
			}
			if role, pod, messages := read("after the silent keep"); told || role != "implementer" || pod != "pod-a" || messages != 1 {
				t.Errorf("after the silent keep: told %t, the row the %s's of %q, %d messages; want nobody told and still the implementer's row of pod-a, one message",
					told, role, pod, messages)
			}

			again := work
			again.At = at.Add(time.Minute)
			if told, err = st.DeclineLeftPodClose(ctx, "legion", rootIssue, again); err != nil {
				t.Fatalf("the implementer's next decline of the same work in pod-a: %v", err)
			}
			if _, _, messages := read("after the implementer's next decline"); told || messages != 1 {
				t.Fatalf("the implementer's next decline of the same work: told %t, %d messages; want nobody told and no second message", told, messages)
			}
		})
	}
}

// A later pause opens no second hold over a hold that stands, so what the later pause does to the
// pod is the standing hold's to read: the launch it owes the architect keeps the pod used, is named
// among the hold's owed roles with its let-out, and keeps the claims-only read of the pod to the
// architect; and the hold counts on to the later pause's end, from which the pod reads unused once
// the architect is ready, not from the earlier pause's.
func TestAnEarlierPauseHoldProtectsALaunchOwedByALaterPause(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	openRunningTree(t, st)
	servingReleasedClaim(t, st, claim.RoleArchitect)
	first, _ := pauseLegion(t, st, pausedAt)
	if _, err := holdPod(st, first, rootIssue, pausedAt); err != nil {
		t.Fatal(err)
	}
	endPause(t, st, first.ID, pausedAt.Add(time.Minute))
	later, _ := pauseLegion(t, st, pausedAt.Add(2*time.Minute))
	if _, err := holdPod(st, later, rootIssue, pausedAt.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	endPause(t, st, later.ID, pausedAt.Add(3*time.Minute))
	ctx := context.Background()
	var resume int64
	if err := st.Pool().QueryRow(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, clock_at, pause_id)
		values (0, 'legion', $1, 'architect', $5, $2, $3, $3, $4) returning id`, rootIssue, pods.WakePause, pausedAt.Add(3*time.Minute), later.ID, "legion-legion-"+strings.ToLower(rootIssue)+"-architect").Scan(&resume); err != nil {
		t.Fatal(err)
	}
	laterEnded := pausedAt.Add(3 * time.Minute)
	check := func(wantUnused bool) {
		t.Helper()
		holds, err := st.PausePodHoldsSince(ctx, "LEGION", pausedAt, pausedAt.Add(time.Hour), nil, nil)
		if err != nil || len(holds) != 1 {
			t.Fatalf("holds = %+v, %v, want the original hold", holds, err)
		}
		h := holds[0]
		if h.Pause != first.ID || h.End != "" || !h.EndedAt.IsZero() || (!h.UnusedSince.IsZero()) != wantUnused {
			t.Fatalf("original hold = %+v, want unused=%t without a fabricated durable end", h, wantUnused)
		}
		if wantUnused && !h.UnusedSince.Equal(laterEnded) {
			t.Errorf("the hold reads unused since %s, want the later pause's end %s", h.UnusedSince, laterEnded)
		}
		wantOwed, wantOnly := []claim.Role{claim.RoleArchitect}, []claim.Token{"legion-legion-legion-208-architect"}
		if wantUnused {
			wantOwed, wantOnly = nil, nil
		}
		if !slices.Equal(h.Owed, wantOwed) || !slices.Equal(h.ClaimsOnly, wantOnly) ||
			(wantOnly != nil && !h.ClaimsOnlySince.Equal(laterEnded)) {
			t.Errorf("the hold owes %v and only claims %v since %s, want owed %v and claims only %v since %s",
				h.Owed, h.ClaimsOnly, h.ClaimsOnlySince, wantOwed, wantOnly, laterEnded)
		}
		if view := idleViewOf(t, st, rootIssue); view.PauseUnused != wantUnused || !view.PauseHeld {
			t.Fatalf("idle view unused=%t held=%t, want unused=%t held=true", view.PauseUnused, view.PauseHeld, wantUnused)
		}
	}
	check(false)
	if err := st.MarkPodResumeReady(ctx, resume, pausedAt.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	check(true)
}
