package store

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/pods"
)

// A pod release and a left-pod close may reach their write transaction after the project
// release commits. Both are refused before deciding a second time and write nothing, even
// after the project release's acts finish. Once a boot ends that release, either may start
// despite another project's release still running.
func TestAnIdleReleaseIsRefusedWhileAProjectReleaseNoBootEndedRuns(t *testing.T) {
	t.Parallel()
	for _, rule := range []struct {
		name  string
		mark  func(pods.IdleView) IdleReleaseMark
		marks int
	}{
		{"unowned pod release", func(view pods.IdleView) IdleReleaseMark {
			return IdleReleaseMark{Generation: view.Generation, Rows: []IdleReleaseRow{
				{Kind: "issue_release", Lane: "lifecycle", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1}`), Boundary: true},
			}}
		}, 1},
		{"left-pod close", func(view pods.IdleView) IdleReleaseMark {
			return IdleReleaseMark{Generation: view.Generation, Close: true, Rows: []IdleReleaseRow{
				{Kind: "issue_bundle", Lane: "lifecycle", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1,"role":"architect","launcher":true,"close":true}`)},
			}}
		}, 0},
	} {
		t.Run(rule.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := t.Context()
			openRunningTree(t, st)
			if _, _, _, err := st.StartProjectRelease(ctx, "OTHER", atReleaseStart, releaseLength); err != nil {
				t.Fatalf("start another project's release: %v", err)
			}
			release, _, _, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
			if err != nil {
				t.Fatalf("start the project release: %v", err)
			}
			assertRefused := func(stage string) {
				t.Helper()
				asks := 0
				marked, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, func(view pods.IdleView) (IdleReleaseMark, error) {
					asks++
					return rule.mark(view), nil
				}, nil)
				if !errors.Is(err, errProjectReleaseRunning) || marked {
					t.Fatalf("%s: ReleaseIdleIssue = %t, %v; want refusal with errProjectReleaseRunning", stage, marked, err)
				}
				// The read-only decision runs; the write transaction refuses before a second decision.
				if asks != 1 {
					t.Fatalf("%s: the refused release asked its rule %d times, want once", stage, asks)
				}
				if rows, marks := releaseCounts(t, st); rows != 0 || marks != 0 {
					t.Fatalf("%s: the refused release wrote %d outbox rows and %d marks, want none", stage, rows, marks)
				}
			}
			assertRefused("while the project release runs")
			if err := st.FinishProjectRelease(ctx, release.ID, []byte(`{}`), releaseBound); err != nil {
				t.Fatalf("finish the project release: %v", err)
			}
			assertRefused("after the project release finishes but before boot")
			if _, err := st.EndProjectReleasesAtBoot(ctx, "legion", releaseBound.Add(time.Hour)); err != nil {
				t.Fatalf("end the project release at boot: %v", err)
			}

			marked, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, func(view pods.IdleView) (IdleReleaseMark, error) {
				return rule.mark(view), nil
			}, nil)
			if err != nil || !marked {
				t.Fatalf("ReleaseIdleIssue after boot = %t, %v; want its row written", marked, err)
			}
			if rows, marks := releaseCounts(t, st); rows != 1 || marks != rule.marks {
				t.Fatalf("the release wrote %d outbox rows and %d marks, want one row and %d marks", rows, marks, rule.marks)
			}
		})
	}
}

func releaseCounts(t *testing.T, st *Store) (rows, marks int) {
	t.Helper()
	if err := st.Pool().QueryRow(t.Context(), `select count(*) from outbox where issue = $1`, rootIssue).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(t.Context(), `select count(*) from issue_releases where project = 'legion'`).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	return rows, marks
}
