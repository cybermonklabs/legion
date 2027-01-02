package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

// TestTheNextChangesStartInstructionsNameNoUnprovableUnmergedHead states the rule the removal of the
// daemon's GitHub reads (INFRA-3570 DEL-4 part 3) owes the rows that removal strands. A live
// unmerged_head reason can no longer be proved by the next change: since outbox_close_read.go is
// deleted, only an agent's done that brings Dispatch's delivery of the head proves it
// (record.ProveCarriedUnmergedHeads). The owning architect withdraws it only once Dispatch shows each
// pull request of its commit closed without a merge (workflow/defects.go,
// unmergedHeadWithdrawal); otherwise the withdrawal refuses
// DEFECT_HEAD_NOT_MERGED and tells the architect to merge the commit. So its text must not reach
// the next change's start instructions, where it would tell the work to merge a commit that is
// already merged. An ordinary reported defect must still reach them: that is the control.
func TestTheNextChangesStartInstructionsNameNoUnprovableUnmergedHead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const key = "LEGION-802"
	const generation = 4
	seedIssue(t, pool, record.Issue{
		Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key,
		Project: "LEGION", Title: "a change that carries a reason nothing can end", Phase: phase.Admitted,
		Generation: generation, NextChange: generation, Status: "in_progress", Rank: "U",
	})
	seedTreeLifecycle(t, pool, key)
	engine := testEngine(config.DesignGateOff, nil)
	reported := time.Date(2026, 12, 25, 17, 20, 8, 0, time.UTC)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if _, err := engine.store.PutDefect(t.Context(), tx, record.Defect{
			Issue: key, Generation: generation, Kind: record.DefectKindUnmergedHead, CarriedBy: generation,
			Head:         "8f0ecfb8a1ee42b3e6378561532842befd2946a3",
			UnmergedTask: "default",
			Text: "task default passed at 8f0ecfb8a1ee42b3e6378561532842befd2946a3, which no merged head holds: " +
				"this change carries that head as its input, so its work is not lost.",
			ReportedAt: reported,
		}); err != nil {
			return err
		}
		_, err := engine.store.PutDefect(t.Context(), tx, record.Defect{
			Issue: key, Generation: generation, Kind: record.DefectKindDefect, CarriedBy: generation,
			Role: "reviewer", Head: "d093ac43495aed0f012614d6bc6462a6df7a01fc",
			Text: "the control reader drops the second page", ReportedAt: reported,
		})
		return err
	})

	issue := storedIssue(t, pool, key)
	if !record.OnNextChange(issue) {
		t.Fatalf("%s is not on its next change (NextChange %d, generation %d): the case is not reached",
			key, issue.NextChange, issue.Generation)
	}
	var carried []record.Defect
	tx, err := testpg.ForProject(pool).BeginTx(pg.InClass(t.Context(), pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the read of %s's carried reasons: %v", key, err)
	}
	defer tx.Rollback(t.Context())
	if carried, err = engine.carriedByChange(t.Context(), tx, TriggerGateOpened, issue); err != nil {
		t.Fatalf("read the reasons the next change of %s carries: %v", key, err)
	}

	instructions := withChangeReasons("", carried)
	if !strings.Contains(instructions, "the control reader drops the second page") {
		t.Fatalf("the start instructions of %s's next change are %q, want the ordinary reported defect named: "+
			"the control shows the instrument can see a carried reason", key, instructions)
	}
	open, err := engine.store.OpenDefects(t.Context(), tx, key)
	if err != nil {
		t.Fatalf("read the open defects of %s: %v", key, err)
	}
	kept := slices.ContainsFunc(open, func(defect record.Defect) bool {
		return defect.Kind == record.DefectKindUnmergedHead &&
			defect.Head == "8f0ecfb8a1ee42b3e6378561532842befd2946a3" && defect.Open()
	})
	if !kept || len(open) != 2 {
		t.Fatalf("the open defects of %s are %+v, want both rows kept with the unmerged_head row open: "+
			"the record keeps and reports the reason; only the start instructions stop naming it", key, open)
	}
	if strings.Contains(instructions, string(record.DefectKindUnmergedHead)) ||
		strings.Contains(instructions, "8f0ecfb8a1ee42b3e6378561532842befd2946a3") {
		t.Fatalf("the start instructions of %s's next change are %q, want no unmerged_head reason in them: "+
			"nothing left in the daemon can prove that reason, so its text instructs the next "+
			"change's work to merge a commit that is already merged", key, instructions)
	}
}

// TestAnAgentsOwnDoneOfAVerifyingIssueEndsTheRunOnlyWhereDispatchShowsItsCarriedHeadsDelivered: an
// agent's done of a verifying issue whose change carries an unmerged head ends the run only where the
// Dispatch workflow read at the done shows that head delivered, and that proof is recorded on the head.
// A head the read does not show delivered keeps the issue in verifying, as before. Of two carried
// heads, one shown delivered keeps it in verifying too, and only that head is proved. No carried head,
// and a close Dispatch ended as folded, end the run whatever the read shows.
func TestAnAgentsOwnDoneOfAVerifyingIssueEndsTheRunOnlyWhereDispatchShowsItsCarriedHeadsDelivered(t *testing.T) {
	t.Parallel()
	const head, second = "9999999999999999999999999999999999999999", "8888888888888888888888888888888888888888"
	for _, tc := range []struct {
		name      string
		carried   bool
		second    bool
		delivered []string
		folded    bool
		ends      bool
	}{
		{name: "a carried head Dispatch shows delivered", carried: true, delivered: []string{"1111111111111111111111111111111111111111", head}, ends: true},
		{name: "a carried head Dispatch shows no delivery of", carried: true, delivered: []string{"1111111111111111111111111111111111111111"}},
		{name: "a carried head and no Dispatch read", carried: true},
		{name: "two carried heads, one of them Dispatch shows delivered", carried: true, second: true, delivered: []string{head}},
		{name: "no carried head", ends: true},
		{name: "a folded close of a carried head", carried: true, folded: true, ends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			const key = "LEGION-803"
			const generation = 2
			seedAt(t, pool, record.Issue{
				Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key,
				Project: "LEGION", Title: "a verifying change", Phase: phase.Verifying, Generation: generation,
				Status: "testing", DispatchStatus: "testing", Rank: "U", HandedOver: true, LastDispatchSeq: 4,
			}, phase.Verifying)
			seedTreeLifecycle(t, pool, key)
			if seeded := storedIssue(t, pool, key); seeded.Phase != phase.Verifying {
				t.Fatalf("premise: %s stands at %s before the done, want verifying", key, seeded.Phase)
			}
			engine := testEngine(config.DesignGateOff, nil)
			if tc.carried {
				reported := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
				heads := []string{head}
				if tc.second {
					heads = append(heads, second)
				}
				for _, carried := range heads {
					seedRecord(t, pool, func(tx pgx.Tx) error {
						_, err := tx.Exec(t.Context(), `insert into defects (issue, generation, kind, text, head, reported_at, carried_by, merged_at)
							values ($1, $2, 'unmerged_head', $3, $4, $5, $2, $5)`, key, int64(generation), "task t passed at "+carried, carried, reported)
						return err
					})
				}
			}
			done := intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: 5, Type: "issue.closed", Status: record.DoneStatus,
				Title: "a verifying change", Rank: "U", HandedOver: true, ActorSession: "ses-architect", StatusChanged: true, DeliveredCommits: tc.delivered}
			if tc.folded {
				done.FoldedCloseSeq = done.Seq
			}

			applyMirrored(t, pool, engine, "own-done", done)

			got := storedIssue(t, pool, key)
			if tc.ends && (got.Status != record.DoneStatus || got.Phase == phase.Verifying) {
				t.Fatalf("%s with %s after an agent's own done = %s/%s, Dispatch's %s; want it done here, out of verifying",
					key, tc.name, got.Phase, got.Status, got.DispatchStatus)
			}
			if !tc.ends && (got.Phase != phase.Verifying || got.Status != "testing") {
				t.Fatalf("%s with %s after an agent's own done = %s/%s, Dispatch's %s; want it kept in verifying at testing",
					key, tc.name, got.Phase, got.Status, got.DispatchStatus)
			}
			if !tc.carried {
				return
			}
			for _, carried := range []string{head, second} {
				var proved bool
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return tx.QueryRow(t.Context(), `select coalesce(bool_or(unmerged_head_proved_at is not null), false) from defects where issue = $1 and head = $2`,
						key, carried).Scan(&proved)
				})
				if want := slices.Contains(tc.delivered, carried); proved != want {
					t.Fatalf("the carried head %s of %s with %s is proved delivered = %t, want %t", carried, key, tc.name, proved, want)
				}
			}
		})
	}
}
