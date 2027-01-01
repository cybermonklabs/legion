package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The launch a pause owes the root architect a project release stopped carries the generation the release stopped,
// so the restart the resume queues binds that stopped process. A root architect a daemon end queued binds none.
func TestTheLaunchAPauseOwesAReleasedRootArchitectCarriesItsReleaseGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		released bool
		want     uint64
	}{
		{name: "the root architect a project release stopped", released: true, want: 4},
		{name: "control: the root architect a daemon end queued", want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
				('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1)`)
			token, err := claim.NewToken("legion", "LEGION-208", claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			architect := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleArchitect,
				Generation: 4, State: supervise.StateQueued, Session: "ses-root", ProjectReleaseStopped: tc.released}
			if _, err := st.PutClaim(ctx, architect); err != nil {
				t.Fatal(err)
			}
			stored, found, err := st.ReadClaim(ctx, token)
			if err != nil || !found || stored.ProjectReleased() != tc.released || stored.ReleaseGeneration() != tc.want {
				t.Fatalf("fixture: the stored architect is %+v (found %t, %v), want released %t with release generation %d",
					stored, found, err, tc.released, tc.want)
			}
			pause, _ := pauseLegion(t, st, pausedAt)
			inTx(t, st, func(tx pgx.Tx) error {
				owed, err := OwePauseLaunchTx(ctx, tx, pause, PauseStopClaim{Claim: token, Tree: "LEGION-208", Issue: "LEGION-208",
					Role: claim.RoleArchitect, Generation: architect.Generation}, pausedAt.Add(time.Minute))
				if err == nil && !owed {
					t.Error("fixture: the pause records no launch it owes the architect")
				}
				return err
			})
			var built []PauseLaunch
			resumed, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator}, At: pausedAt.Add(time.Hour),
				OwedStart: func(ended Pause, owed PauseLaunch) (PauseRow, error) {
					built = append(built, owed)
					row, err := record.NewOutboxRow(owed.Issue, record.ReleaseRestart(owed.Issue, owed.Tree, owed.Role, "", owed.Generation,
						owed.ReleaseGeneration), ended.EndedAt)
					if err != nil {
						return PauseRow{}, err
					}
					return PauseRow{Issue: row.Issue, Kind: string(row.Kind), Payload: row.Payload}, nil
				}})
			if err != nil {
				t.Fatalf("resume LEGION: %v", err)
			}
			if len(built) != 1 || built[0].Claim != token || !built[0].Recorded || built[0].ClaimGeneration != architect.Generation ||
				built[0].ReleaseGeneration != tc.want {
				t.Fatalf("the resume built the starts of %+v, want the one recorded launch of %s at claim generation %d with release generation %d",
					built, token, architect.Generation, tc.want)
			}
			if len(resumed.Launches) != 1 || resumed.Launches[0].ReleaseGeneration != tc.want {
				t.Fatalf("the resume reports the launches %+v, want the architect's one launch with release generation %d", resumed.Launches, tc.want)
			}
		})
	}
}
