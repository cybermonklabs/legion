package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAdmissionGrantUsesObservedOrderRatherThanDisplayDates(t *testing.T) {
	const first, second, priority = "LEGION-10", "LEGION-20", "LEGION-30"
	keys := []string{first, second}
	for _, tc := range []struct {
		name         string
		createdFirst string
		movedFirst   string
		rankedFirst  string
		uncommitted  bool
		omit         string
		capacity     int
		existing     string
		p0           string
		blocked      string
		cleanup      string
		returning    string
		wantSecond   string
		noRankRoute  bool
		nullCreated  bool
		queued       bool
		missing      string
		relist       bool
		checkNext    bool
		want         string
	}{
		{name: "committed order with matching display dates", createdFirst: first, movedFirst: first, rankedFirst: first, want: first},
		{name: "changing only movement dates leaves the existing grant order intact", createdFirst: first, movedFirst: second, rankedFirst: first, want: first},
		{name: "creation decides without a rank decision", createdFirst: first, movedFirst: first, want: first},
		{name: "reversing creation reverses the unranked grant", createdFirst: second, movedFirst: first, want: second},
		{name: "an older Dispatch without a rank route still uses its observed creation order", createdFirst: second, movedFirst: first, noRankRoute: true, want: second},
		{name: "a contested no route grant waits for unknown creation times", movedFirst: first, noRankRoute: true, nullCreated: true, relist: true},
		{name: "reversing movement dates does not release the contested grant", movedFirst: second, noRankRoute: true, nullCreated: true, relist: true},
		{name: "two undated queued roots cannot spend one free slot", queued: true, noRankRoute: true, nullCreated: true, relist: true},
		{name: "an uncontested grant needs no creation time", omit: first, noRankRoute: true, nullCreated: true, want: second},
		{name: "two free slots admit both undated candidates", capacity: 2, noRankRoute: true, nullCreated: true, want: first, wantSecond: second},
		{name: "a blocked undated issue does not contest the slot", blocked: first, noRankRoute: true, nullCreated: true, want: second},
		{name: "reserved cleanup prevents an undated queued root from contesting", cleanup: first, missing: first, noRankRoute: true, want: second},
		{name: "existing grants keep their slot and admit the only contender", capacity: 2, existing: first, noRankRoute: true, nullCreated: true, want: first, wantSecond: second},
		{name: "an independent priority lane can admit while the regular slots are contested", p0: priority, noRankRoute: true, nullCreated: true, want: priority, relist: true},
		{name: "an undated priority issue does not hold a contest with known creation times", p0: priority, missing: priority, createdFirst: second, noRankRoute: true, want: second, wantSecond: priority},
		{name: "the guaranteed recipient takes one slot while the other waits for creation order", capacity: 2, missing: priority, createdFirst: second, movedFirst: first, noRankRoute: true, want: second, relist: true},
		{name: "a later wait return leaves the earlier guaranteed grant in place", capacity: 2, returning: second, missing: priority, createdFirst: first, noRankRoute: true, want: first, wantSecond: second, relist: true},
		{name: "an earlier wait return leaves one contested slot", capacity: 2, returning: first, missing: priority, createdFirst: first, noRankRoute: true, want: first, relist: true},
		{name: "an undated wait return can contest an ordinary grant but still gets its own slot back", returning: second, missing: second, noRankRoute: true, want: second, relist: true},
		{name: "a committed rank settles a contest with unknown creation times", rankedFirst: second, nullCreated: true, want: second},
		{name: "an uncommitted rank cannot override creation", createdFirst: second, movedFirst: first, rankedFirst: first, uncommitted: true, want: second},
		{name: "a committed rank overrides creation", createdFirst: first, movedFirst: first, rankedFirst: second, want: second},
		{name: "the projected next recipient is the committed grant recipient", createdFirst: second, movedFirst: second, rankedFirst: first, checkNext: true, want: first},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			capacity := tc.capacity
			if capacity == 0 {
				capacity = 1
			}
			admission := quiet(t, capacity)
			var relists int
			admission.UseCreationRelist(func() { relists++ })
			ctx := t.Context()
			records := record.NewStore()
			candidates := keys
			if tc.omit != "" {
				candidates = []string{second}
			}
			if tc.p0 != "" || tc.missing == priority {
				candidates = []string{first, second, priority}
			}
			for _, key := range candidates {
				status := "in_progress"
				if tc.queued || key == tc.blocked || key == tc.cleanup {
					status = "todo"
				}
				issue := record.Issue{
					Key: key, Tree: key, Title: key, Project: testProject, Generation: 1,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Phase: phase.Admitted, Status: status, DispatchStatus: status, Rank: "A", HandedOver: true,
				}
				if key == tc.p0 {
					issue.Priority = record.P0
				}
				switch {
				case key == tc.returning:
					seedEndedWaitReturn(t, pool, key)
				case key == tc.cleanup:
					putIssue(t, pool, issue)
					inTx(t, pool, func(tx pgx.Tx) {
						seedLifecycleTx(t, tx, key)
						project, err := claim.ProjectToken(testProject)
						if err != nil {
							t.Fatal(err)
						}
						if _, err := treelifecycle.ReserveCleanup(testpg.Held(t, ctx), tx, project, key, treelifecycle.AuthorityWorkflow); err != nil {
							t.Fatal(err)
						}
					})
				default:
					putIssue(t, pool, issue)
				}
				if status != "todo" && key != tc.returning {
					seedLifecycle(t, pool, key)
				}
				var blockedBy []string
				if key == tc.blocked {
					blockedBy = []string{"EXTERNAL-1"}
				}
				var created time.Time
				if !tc.nullCreated && key != tc.missing {
					created = fixedNow.Add(-3 * time.Hour)
					if key == tc.createdFirst {
						created = created.Add(-time.Hour)
					}
				}
				applyUnsettled(t, pool, "dispatch", "observed-creation-"+key, intake.DispatchIssue{
					Key: key, CreatedAt: created, Seq: 1, Type: "issue.updated", Status: status,
					HandedOver: true, Rank: "A", Title: key, ResolvedRepo: "acme/widgets", Labels: []string{"legion"}, Blockers: blockedBy,
				}, blockers.NewMirror(records, testProject))
				if key == tc.existing {
					inTx(t, pool, func(tx pgx.Tx) {
						if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: 0, AdmittedAt: fixedNow.Add(-time.Hour)}); err != nil {
							t.Fatal(err)
						}
					})
				}
			}
			var next string
			inTx(t, pool, func(tx pgx.Tx) {
				if tc.nullCreated || tc.missing != "" {
					copies, err := records.DispatchIssuesOf(ctx, tx, candidates)
					if err != nil {
						t.Fatal(err)
					}
					if len(copies) != len(candidates) {
						t.Fatalf("found %d Dispatch issue copies, want %d", len(copies), len(candidates))
					}
					for _, copy := range copies {
						wantNull := tc.nullCreated || copy.Key == tc.missing
						if (copy.CreatedAt == nil) != wantNull {
							t.Fatalf("Dispatch issue %s has creation time %v, want NULL=%t", copy.Key, copy.CreatedAt, wantNull)
						}
					}
				}
				for _, key := range candidates {
					moved := fixedNow.Add(-time.Hour)
					if key == tc.movedFirst {
						moved = moved.Add(-time.Hour)
					}
					if tag, err := tx.Exec(ctx, `update issues set moved_at = $2 where key = $1`, key, moved); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("seed movement date for %s: %v (%v)", key, tag, err)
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
				} else if tc.relist {
					view, err := projection.Project(ctx, projection.Inputs{Tx: tx, Store: records, Project: testProject, Cap: capacity, Now: fixedNow})
					if err != nil {
						t.Fatal(err)
					}
					if view.Admission.Slots == nil || view.Admission.Slots.BelowFirstWaiting != nil {
						t.Errorf("slot reading with an unsettled contest = %+v, want no next recipient", view.Admission.Slots)
					}
				}
			})

			prior := slots(t, pool)
			if len(prior) > 1 || len(prior) == 1 && prior[0].Issue != tc.existing || len(prior) == 0 && tc.existing != "" {
				t.Fatalf("unexpected slots before the pass: %+v", prior)
			}
			applyUnsettled(t, pool, "controller", "one-free-slot", intake.ControllerTick{}, admission)
			wantRelists := 0
			if tc.relist {
				wantRelists = 1
			}
			if relists != wantRelists {
				t.Errorf("relist after the pass = %d, want %d", relists, wantRelists)
			}
			grants := slots(t, pool)
			count := 0
			if tc.want != "" {
				count++
			}
			if tc.wantSecond != "" {
				count++
			}
			if len(grants) != count {
				t.Fatalf("committed slots = %+v, want %d (%s %s)", grants, count, tc.want, tc.wantSecond)
			}
			if len(prior) != 0 && !grants[0].AdmittedAt.Equal(prior[0].AdmittedAt) {
				t.Errorf("the existing grant changed from %+v to %+v", prior[0], grants[0])
			}
			if tc.wantSecond != "" && (grants[1].Issue != tc.wantSecond || grants[1].Index != 1) {
				t.Errorf("slot 1 went to %+v, want %s", grants[1], tc.wantSecond)
			}
			if count == 0 {
				t.Log("no slot granted with incomplete creation order")
				return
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

func seedEndedWaitReturn(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	ctx := t.Context()
	seedStarted(t, pool, key, phase.Implementing, nil)
	token := putWorkerClaim(t, pool, key, key, claim.RoleImplementer, 1, supervise.StateIdle)
	startRoleStep(t, pool, key, claim.RoleImplementer, token, 1)
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		run, found, err := records.RunOfClaim(ctx, tx, key, 1, token)
		if err != nil || !found {
			t.Fatalf("read %s's run before ending its wait: found=%t, %v", key, found, err)
		}
		released := fixedNow.Add(-time.Minute)
		if err := records.PutRunWait(ctx, tx, run.Ref, token, record.RunWait{
			ID: "creation-order-wait", WaitingOn: ciWait, Session: "ses_worker", TakenEntry: run.Entry.Entry,
			WakeAt: fixedNow, DeclaredAt: released, EndedAt: &fixedNow, EndCause: "test", EndedBy: "test",
		}); err != nil {
			t.Fatal(err)
		}
		if err := records.ReleaseSlotForWait(ctx, tx, key, released); err != nil {
			t.Fatal(err)
		}
	})
}
