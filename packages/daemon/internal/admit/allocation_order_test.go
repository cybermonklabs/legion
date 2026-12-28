package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAdmissionGrantUsesObservedOrderRatherThanDisplayDates(t *testing.T) {
	const first, second = "LEGION-10", "LEGION-20"
	keys := []string{first, second}
	for _, tc := range []struct {
		name         string
		createdFirst string
		movedFirst   string
		rankedFirst  string
		committed    []string
		uncommitted  bool
		noRankRoute  bool
		checkNext    bool
		want         string
	}{
		{name: "committed order with matching display dates", createdFirst: first, movedFirst: first, rankedFirst: first, want: first},
		{name: "changing only movement dates leaves the existing grant order intact", createdFirst: first, movedFirst: second, rankedFirst: first, want: first},
		{name: "creation decides without a rank decision", createdFirst: first, movedFirst: first, want: first},
		{name: "reversing creation reverses the unranked grant", createdFirst: second, movedFirst: first, want: second},
		{name: "an older Dispatch without a rank route still uses its observed creation order", createdFirst: second, movedFirst: first, noRankRoute: true, want: second},
		{name: "an uncommitted rank cannot override creation", createdFirst: second, movedFirst: first, rankedFirst: first, uncommitted: true, want: second},
		{name: "a committed rank overrides creation", createdFirst: first, movedFirst: first, rankedFirst: second, want: second},
		{name: "the projected next recipient is the committed grant recipient", createdFirst: second, movedFirst: second, rankedFirst: first, checkNext: true, want: first},
		{name: "Dispatch's committed project order overrides creation", createdFirst: second, movedFirst: second, committed: []string{first, second}, want: first},
		{name: "what the committed project order does not place waits in creation order", createdFirst: second, movedFirst: first, committed: []string{"LEGION-5"}, want: second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			ctx := t.Context()
			records := record.NewStore()
			for _, key := range keys {
				issue := record.Issue{
					Key: key, Tree: key, Title: key, Project: testProject, Generation: 1,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Phase: phase.Admitted, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true,
				}
				putIssue(t, pool, issue)
				seedLifecycle(t, pool, key)
				created := fixedNow.Add(-3 * time.Hour)
				if key == tc.createdFirst {
					created = created.Add(-time.Hour)
				}
				applyUnsettled(t, pool, "dispatch", "observed-creation-"+key, intake.DispatchIssue{
					Key: key, CreatedAt: created, Seq: 1, Type: "issue.updated", Status: "in_progress",
					HandedOver: true, Rank: "A", Title: key, ResolvedRepo: "acme/widgets", Labels: []string{"legion"},
				}, blockers.NewMirror(records, testProject))
			}
			var next string
			inTx(t, pool, func(tx pgx.Tx) {
				for _, key := range keys {
					moved := fixedNow.Add(-time.Hour)
					if key == tc.movedFirst {
						moved = moved.Add(-time.Hour)
					}
					if tag, err := tx.Exec(ctx, `update issues set moved_at = $2 where key = $1`, key, moved); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("seed movement date for %s: %v (%v)", key, tag, err)
					}
					// While the design gate stands, the waiting line dates a root's first phase by its gate's approval.
					approved := 1
					if err := records.PutGate(ctx, tx, record.DesignGate{Issue: key, ArtifactID: "artifact-" + key, LatestVersion: 1,
						ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 1, At: moved}, EverOpened: true}); err != nil {
						t.Fatalf("seed the approved gate of %s: %v", key, err)
					}
				}
				state := record.RankState{}
				if tc.noRankRoute {
					state.Unread = &record.RankUnread{Reason: record.RankReasonNoRoute, Since: fixedNow}
				}
				if tc.rankedFirst != "" {
					order := []string{tc.rankedFirst, first}
					if tc.rankedFirst == first {
						order[1] = second
					}
					state.Decision = &record.RankDecision{
						Project: testProject, Setting: record.BoardRankAlone, First: tc.rankedFirst,
						Bands:   []record.RankBand{{Band: record.BandAll, Returned: order}},
						Waiting: keys, ReadAt: fixedNow, RequestedAt: fixedNow,
					}
					if tc.uncommitted {
						state.Unread = &record.RankUnread{Reason: record.RankReasonLineChanged, Since: fixedNow}
					}
				}
				if tc.committed != nil {
					state.Decision = &record.RankDecision{Project: testProject, Setting: record.BoardRankAlone,
						Committed: &record.CommittedOrder{Revision: 1, Keys: tc.committed}}
				}
				if err := records.PutRankState(ctx, tx, testProject, state); err != nil {
					t.Fatal(err)
				}
				if tc.checkNext {
					view, err := projection.Project(ctx, projection.Inputs{Tx: tx, Store: records, Project: testProject, Cap: 1, Now: fixedNow})
					if err != nil {
						t.Fatal(err)
					}
					if view.Admission.Slots != nil && view.Admission.Slots.BelowFirstWaiting != nil {
						next = view.Admission.Slots.BelowFirstWaiting.First
					}
					if len(view.Admission.Waiting) != 2 || view.Admission.Waiting[0] != tc.want {
						t.Errorf("projected waiting order = %v, want %s next among two eligible roots", view.Admission.Waiting, tc.want)
					}
				}
			})

			assertSlots(t, pool, nil)
			applyUnsettled(t, pool, "controller", "one-free-slot", intake.ControllerTick{}, admission)
			grants := slots(t, pool)
			if len(grants) != 1 {
				t.Fatalf("committed slots = %+v, want one slot for %s", grants, tc.want)
			}
			granted := grants[0].Issue
			t.Logf("creation first=%s movement first=%s rank first=%s uncommitted=%t display next=%s grant=%s",
				tc.createdFirst, tc.movedFirst, tc.rankedFirst, tc.uncommitted, next, granted)
			if granted != tc.want || grants[0].Index != 0 {
				t.Errorf("slot 0 went to %s, want %s", granted, tc.want)
			}
			if tc.checkNext && next != granted {
				t.Errorf("displayed next recipient = %q, committed grant = %s", next, granted)
			}
		})
	}
}
