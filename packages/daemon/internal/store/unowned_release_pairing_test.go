package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

func TestAReleaseThatSuspendsNoRoleEndsNoWake(t *testing.T) {
	t.Parallel()
	t.Run("a wake pairs with the release that suspended its role", func(t *testing.T) {
		st := migratedStore(t)
		ctx := context.Background()
		at := time.Now().UTC().Truncate(time.Millisecond)
		idle, _, err := st.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue,
			Generation: 1, Roles: []string{"architect"}, At: at.Add(-time.Hour)})
		if err != nil {
			t.Fatalf("record the idle release: %v", err)
		}
		unowned, _, err := st.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue,
			Generation: 1, At: at.Add(-30 * time.Minute)})
		if err != nil {
			t.Fatalf("record the release of the pod no claim owns: %v", err)
		}

		records := podRecords(t, st)
		inTx(t, st, func(tx pgx.Tx) error {
			taken, err := records.TakePodWake(ctx, tx, rootIssue, "legion-legion-legion-208-architect", claim.RoleArchitect, pods.WakeDelivery, at, 0)
			if err != nil || !taken {
				t.Fatalf("TakePodWake = %t, %v; want the architect's wake taken", taken, err)
			}
			return nil
		})

		written, err := st.PodReleaseRecords(ctx, "legion", at.Add(-2*time.Hour))
		if err != nil {
			t.Fatalf("read the release records: %v", err)
		}
		if len(written.Resumes) != 1 || written.Resumes[0].Release != idle {
			t.Fatalf("resumes = %+v, want the one wake paired with the idle release %d rather than the release %d, which suspended no role",
				written.Resumes, idle, unowned)
		}
	})

	t.Run("the stranded read keeps a resume a release of no role came after", func(t *testing.T) {
		st := migratedStore(t)
		ctx := context.Background()
		at := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
		idle, _, err := st.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue,
			Generation: 1, Roles: []string{"architect"}, At: at})
		if err != nil {
			t.Fatalf("record the idle release: %v", err)
		}
		if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := RecordPodWakeTx(ctx, tx, PodResume{Release: idle, Project: "legion", Issue: rootIssue,
				Role: "architect", Claim: "legion-legion-legion-208-architect", Kind: pods.WakeDelivery, At: at.Add(time.Minute)})
			return err
		}); err != nil {
			t.Fatalf("record the wake of the architect: %v", err)
		}

		if _, _, err := st.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue,
			Generation: 1, At: at.Add(30 * time.Minute)}); err != nil {
			t.Fatalf("record the release of the pod no claim owns: %v", err)
		}
		unfinished, err := unfinishedResumes(ctx, st, "legion", time.Now().UTC())
		if err != nil || len(unfinished) != 1 || unfinished[0].Release != idle {
			t.Fatalf("unfinished wakes = %+v, %v; want the architect's wake of release %d, which no later release ended",
				unfinished, err, idle)
		}
	})
}
