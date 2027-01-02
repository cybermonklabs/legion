package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAPodCloseIsRefusedWhileAProjectReleaseNoBootEndedRuns(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	token := claim.Token("legion-legion-legion-208-implementer")
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateIdle}); err != nil {
		t.Fatal(err)
	}
	closeRows := func(pods.IdleView) IdleReleaseMark {
		return IdleReleaseMark{Rows: []IdleReleaseRow{
			{Kind: "issue_suspend", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1}`)},
		}}
	}
	written := func() (rows int) {
		t.Helper()
		if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1`, rootIssue).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}

	if _, _, err := st.StartProjectRelease(ctx, "OTHER", atReleaseStart, releaseLength); err != nil {
		t.Fatalf("start another project's release: %v", err)
	}
	release, _, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
	if err != nil {
		t.Fatalf("start the project release: %v", err)
	}

	t.Run("the close of a left pod is refused while the project release runs", func(t *testing.T) {
		asks := 0
		marked, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, time.Now(), func(view pods.IdleView) (IdleReleaseMark, error) {
			asks++
			return closeRows(view), nil
		}, nil)
		if !errors.Is(err, errProjectReleaseRunning) || marked {
			t.Fatalf("ReleaseIdleIssue under a running project release = %t, %v; want it refused with errProjectReleaseRunning", marked, err)
		}
		if asks != 1 {
			t.Fatalf("the refused close asked its rule %d times, want once, on the snapshot alone", asks)
		}
		if rows := written(); rows != 0 {
			t.Fatalf("the refused close wrote %d outbox rows, want none", rows)
		}
	})

	t.Run("the boot that ends the project release lets the close start", func(t *testing.T) {
		if err := st.FinishProjectRelease(ctx, release.ID, []byte(`{}`), releaseBound); err != nil {
			t.Fatalf("finish the project release: %v", err)
		}
		if _, err := st.EndProjectReleasesAtBoot(ctx, "legion", releaseBound.Add(time.Hour)); err != nil {
			t.Fatalf("end the project release at the boot: %v", err)
		}
		marked, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, time.Now(), func(view pods.IdleView) (IdleReleaseMark, error) {
			return closeRows(view), nil
		}, nil)
		if err != nil || !marked {
			t.Fatalf("ReleaseIdleIssue once the boot ended the project release = %t, %v; want the close queued", marked, err)
		}
		if rows := written(); rows != 1 {
			t.Fatalf("the close wrote %d outbox rows, want its one row", rows)
		}
	})
}
