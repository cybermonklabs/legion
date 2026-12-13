package store

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheReachMigrationsPreserveAnEarlierReleasesClaimsAndOutbox(t *testing.T) {
	t.Parallel()
	upgradeFrom(t, releaseDatabase{
		name: "the release before reach records", newest: 20261212180706,
		seed: func(t *testing.T, st *Store) {
			_, err := st.Pool().Exec(context.Background(), `insert into claims
				(token, project, tree, issue, role, generation, session, session_file, state,
				launch_failures, prompt_failures, prompt_retires, uncertain_streak,
				completed_phase_session, completed_phase_generation, completed_phase_name,
				completed_phase_task, completed_phase_entry, work_revision, completed_phase_revision)
				values ('legion-LEGION-209-implementer', 'legion', 'LEGION-209', 'LEGION-209', 'implementer',
				4, 'ses_implementer', '/sessions/implementer.jsonl', 'idle', 1, 2, 3, 0,
				'ses_implementer', 4, 'implementing', 'task-a', 7, 9, 9)`)
			if err != nil {
				t.Fatal(err)
			}
			if err := queueRowOfKind(st, "role_message"); err != nil {
				t.Fatal(err)
			}
		},
		check: func(t *testing.T, st *Store) {
			c, found, err := st.ReadClaim(context.Background(), "legion-LEGION-209-implementer")
			if err != nil || !found {
				t.Fatalf("read migrated claim: found %t, %v", found, err)
			}
			if c.Generation != 4 || c.Session != "ses_implementer" || c.Budgets.LaunchFailures != 1 ||
				c.Budgets.PromptFailures != 2 || c.Budgets.PromptRetires != 3 || c.WorkRevision != 9 ||
				c.CompletedPhase.Session != "ses_implementer" || c.CompletedPhase.Generation != 4 ||
				c.CompletedPhase.PlanTask != "task-a" || c.CompletedPhase.Entry != 7 || c.CompletedPhase.Revision != 9 {
				t.Fatalf("migration changed existing claim facts: %+v", c)
			}
			if c.Reach != (supervise.Reach{}) || !c.LastRelaunch.IsZero() || c.LastRelaunchGeneration != 0 {
				t.Fatalf("migration invented reach facts: %+v", c)
			}
			var heldAt, sentAt *time.Time
			var heldSession, storedFor string
			var step []byte
			var storedGeneration int64
			if err := st.Pool().QueryRow(context.Background(), `select held_at, held_session, held_step,
				stored_for, stored_generation from outbox where kind = 'role_message'`).Scan(
				&heldAt, &heldSession, &step, &storedFor, &storedGeneration); err != nil {
				t.Fatal(err)
			}
			if heldAt != nil || heldSession != "" || len(step) != 0 || storedFor != "" || storedGeneration != 0 {
				t.Fatalf("legacy row acquired a binding: %v, %q, %s, %q, %d", heldAt, heldSession, step, storedFor, storedGeneration)
			}
			var sentGeneration *int64
			if err := st.Pool().QueryRow(context.Background(), `select activity_sent_at, activity_sent_generation
				from claims where token = $1`, string(c.Token)).Scan(&sentAt, &sentGeneration); err != nil {
				t.Fatal(err)
			}
			if sentAt != nil || sentGeneration != nil {
				t.Fatal("legacy claim acquired an activity ordering fence")
			}
		},
	})
}

func TestTheActivityWayBackRestoresOnlyTheCurrentLaunchsSessionDate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	current := tmuxClaim("legion-LEGION-209-implementer")
	other := tmuxClaim("legion-LEGION-210-implementer")
	for _, c := range []supervise.Claim{current, other} {
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation,
			claim.SessionActivity{At: at(5)}, at(30)); err != nil || !known {
			t.Fatalf("write report = %t, %v", known, err)
		}
	}
	if _, err := st.Pool().Exec(ctx, `update claims set generation = generation + 1 where token = $1`, string(other.Token)); err != nil {
		t.Fatal(err)
	}
	wayBack, err := migrations.WayBack(20261213214850)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, wayBack); err != nil {
		t.Fatalf("run the migration's actual way back: %v", err)
	}
	if got, _, _, _ := storedActivity(t, st, current.Token); !got.Equal(at(5)) {
		t.Fatalf("current launch date = %s, want session date %s", got, at(5))
	}
	if got, _, _, _ := storedActivity(t, st, other.Token); !got.Equal(at(30)) {
		t.Fatalf("another launch date = %s, want unchanged receipt %s", got, at(30))
	}
}
