package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func pauseIdleView(t *testing.T, st *Store) pods.IdleView {
	t.Helper()
	var view pods.IdleView
	if err := Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = readIdleView(ctx, tx, "legion", rootIssue, st.idleRecordsOf())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return view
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
		if view := pauseIdleView(t, st); view.PauseUnused != wantUnused || !view.PauseHeld {
			t.Fatalf("idle view unused=%t held=%t, want unused=%t held=true", view.PauseUnused, view.PauseHeld, wantUnused)
		}
	}
	check(false)
	if err := st.MarkPodResumeReady(ctx, resume, pausedAt.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	check(true)
}

func TestAPauseHeldRowDoesNotOverrideIdleDeliveryExclusions(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	openRunningTree(t, st)
	pause, _ := pauseLegion(t, st, pausedAt)
	for _, tc := range []struct {
		kind, payload string
		waits         bool
	}{
		{"supervise", `{"op":"start","news":true,"role":"implementer"}`, false},
		{"supervise", `{"op":"start","needsSlot":true,"role":"implementer"}`, false},
		{"phase_ended", `{"role":"tester"}`, false},
		{"role_message", `{"role":"LEGION-1-architect","body":"held work"}`, true},
	} {
		var id int64
		if err := st.Pool().QueryRow(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, held_by_pause)
			values ($1, $2, $3::jsonb, 0, now(), '', '', $4) returning id`, tc.kind, rootIssue, tc.payload, pause.ID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if view := pauseIdleView(t, st); view.Waiting != tc.waits {
			t.Errorf("held %s %s waits=%t, want %t", tc.kind, tc.payload, view.Waiting, tc.waits)
		}
		if _, err := st.Pool().Exec(context.Background(), `delete from outbox where id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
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
