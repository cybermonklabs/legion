package store

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// unusedHoldOf is the one hold PausePodHoldsSince reads for the root issue's pod, read at an hour
// past pausedAt, with the idle view of the same pod (idleViewOf): the round clock's and the
// unowned release's reading of unusedPausePod.
func unusedHoldOf(t *testing.T, st *Store) (PausePodHold, pods.IdleView) {
	t.Helper()
	holds, err := st.PausePodHoldsSince(context.Background(), "LEGION", pausedAt, pausedAt.Add(time.Hour))
	if err != nil || len(holds) != 1 {
		t.Fatalf("holds = %+v, %v, want the one hold of %s", holds, err, rootIssue)
	}
	return holds[0], idleViewOf(t, st, rootIssue)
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
	if err := st.Pool().QueryRow(ctx, `insert into pod_resumes (release_id, project, issue, role, kind, at, clock_at, pause_id)
		values (0, 'legion', $1, 'architect', $2, $3, $3, $4) returning id`, rootIssue, pods.WakePause, pausedAt.Add(3*time.Minute), later.ID).Scan(&resume); err != nil {
		t.Fatal(err)
	}
	check := func(wantUnused bool) {
		t.Helper()
		holds, err := st.PausePodHoldsSince(ctx, "LEGION", pausedAt, pausedAt.Add(time.Hour))
		if err != nil || len(holds) != 1 {
			t.Fatalf("holds = %+v, %v, want the original hold", holds, err)
		}
		h := holds[0]
		if h.Pause != first.ID || h.End != "" || !h.EndedAt.IsZero() || (!h.UnusedSince.IsZero()) != wantUnused {
			t.Fatalf("original hold = %+v, want unused=%t without a fabricated durable end", h, wantUnused)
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

func TestAReplacementEndsOnlyThePauseHoldItRecordedDespiteClockSkew(t *testing.T) {
	t.Parallel()
	for _, later := range []bool{false, true} {
		t.Run(map[bool]string{false: "the original hold has a later daemon clock", true: "a new hold has an earlier daemon clock"}[later], func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			at := time.Now().UTC().Add(time.Hour)
			pause, _ := pauseLegion(t, st, at.Add(-2*time.Hour))
			if _, err := holdPod(st, pause, rootIssue, at); err != nil {
				t.Fatal(err)
			}
			r := PodReplacement{Operation: "clock-skew", Issue: rootIssue, PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: []byte(`{}`)}
			if err := st.RecordPodReplacement(ctx, "legion", r); err != nil {
				t.Fatal(err)
			}
			if later {
				if _, err := st.EndPausePodHold(ctx, "LEGION", rootIssue, PausePodHoldReady, at.Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
				if _, err := holdPod(st, pause, rootIssue, at.Add(-2*time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := st.FinishPodReplacement(ctx, "legion", rootIssue, r.Operation, nil, nil); err != nil {
				t.Fatal(err)
			}
			if _, found, err := st.PausePodHoldOf(ctx, "LEGION", rootIssue); err != nil || found != later {
				t.Fatalf("pause hold stands=%t, %v, want %t: completion must compare hold identity, not independent clocks", found, err, later)
			}
		})
	}
}

func TestACombinedOrYieldedReplacementKeepsThePauseHoldOfItsPodAct(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"finish the launch", "yield without a new record", "yield with a new record"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			launch := PodReplacement{Operation: "launch", Issue: rootIssue, PodUID: "pod-a", Act: runtime.VolumeAct("uid-sandbox"), WithPod: true, Record: []byte(`{}`)}
			if err := st.RecordPodReplacement(ctx, "legion", launch); err != nil {
				t.Fatal(err)
			}
			pause, _ := pauseLegion(t, st, pausedAt)
			if _, err := holdPod(st, pause, rootIssue, pausedAt); err != nil {
				t.Fatal(err)
			}
			round := PodReplacement{Operation: "round", Issue: rootIssue, PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: []byte(`{}`)}
			if err := st.RecordPodReplacement(ctx, "legion", round); err != nil {
				t.Fatal(err)
			}
			if mode != "finish the launch" {
				_, err := st.FinishPodReplacement(ctx, "legion", rootIssue, round.Operation,
					func(PodReplacement, []PodReplacement) ([]byte, error) {
						if mode == "yield with a new record" {
							return []byte(`{"yielded":true}`), nil
						}
						return nil, nil
					}, nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := st.FinishPodReplacement(ctx, "legion", rootIssue, launch.Operation, nil, nil); err != nil {
				t.Fatal(err)
			}
			if h, found, err := st.PausePodHoldOf(ctx, "LEGION", rootIssue); err != nil || found {
				t.Fatalf("hold after %s = %+v, found=%t, %v, want its taken pod's hold ended", mode, h, found, err)
			}
		})
	}
}

func TestRecordingAReplacementDoesNotWaitForTheReleasesIssueLock(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	other, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Rollback(ctx) }()
	// A release can hold this lock while waiting for the runtime's pod turn.
	// The runtime already holds that turn when its launch records a replacement.
	if err := LockIssueForPause(ctx, other, rootIssue); err != nil {
		t.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err = st.RecordPodReplacement(limited, "legion", PodReplacement{Operation: "under-runtime-turn", Issue: rootIssue,
		PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: []byte(`{}`)})
	if err != nil {
		t.Fatalf("record under the runtime pod turn waited for the release's issue lock: %v", err)
	}
}
