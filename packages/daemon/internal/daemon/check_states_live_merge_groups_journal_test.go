//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The case group approval-foreign-writes: each `Dispatch verification` run Dispatch writes has a
// journal row. For now it holds the journal row of a group commit's write alone. Its document is
// scripts/e2e/docs/check-states/approval-foreign-writes.md.
const statesForeignWritesGroup = "approval-foreign-writes"

const statesJournalSettle = 30 * time.Second

func init() {
	registerStatesCase(statesCase{
		Name: statesForeignWritesGroup, Order: 31, Bound: 15 * time.Minute, Project: "ACME", Repo: statesGroupRepo,
		Stack: []string{statesMergeWindowStack, statesWriterStack, statesMergeQueueStack},
		Run:   (*statesProof).approvalForeignWrites,
	})
}

func (r *statesProof) approvalForeignWrites() {
	started := time.Now()
	fmt.Printf("== %s\n", statesForeignWritesGroup)
	g := newStatesGroupRun(r)
	failed := len(r.failed)
	r.row("journal", g.journal)
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesForeignWritesGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesForeignWritesGroup, int(time.Since(started).Seconds()))
}

type statesJournalRow struct {
	id                int64
	conclusion, title string
	revision, app     int64
	posted            time.Time
	confirmed         bool
}

func (row statesJournalRow) String() string {
	return fmt.Sprintf("check_run_id %d, %s %q, decision_revision %d, app_id %d, posted_at %s, confirmed %t",
		row.id, row.conclusion, row.title, row.revision, row.app, row.posted.UTC().Format(time.RFC3339Nano), row.confirmed)
}

// journalRow reads the journal row of the group commit's `Dispatch verification` run.
func (g *statesGroupRun) journalRow(group string) (statesJournalRow, bool, error) {
	var row statesJournalRow
	err := g.dispatchDB.QueryRow(context.Background(), `select check_run_id, conclusion, title, decision_revision, app_id, posted_at, confirmed
		from check_run_verdicts where lower(repo) = lower($1) and head_sha = $2 and check_name = $3`,
		statesGroupRepo, group, statesVerificationCheck).Scan(&row.id, &row.conclusion, &row.title, &row.revision, &row.app, &row.posted, &row.confirmed)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, false, nil
	}
	return row, err == nil, err
}

// verificationRunsAt is every `Dispatch verification` run GitHub's stand-in holds at head.
func (g *statesGroupRun) verificationRunsAt(head string) []rankCheckRun {
	stand := g.w.github
	stand.mu.Lock()
	defer stand.mu.Unlock()
	var runs []rankCheckRun
	for _, run := range stand.verificationRuns {
		if run.Head == head {
			runs = append(runs, run)
		}
	}
	return runs
}

// journal: the stand-in takes Dispatch's create of the group commit's run and loses its answer
// once; after a restart Dispatch's journal holds one row for that run, and GitHub one run.
func (g *statesGroupRun) journal() {
	manual := statesManualCheck()
	j1 := g.member("J1", manual, map[string]string{"k1": "pass"}, true)
	j2 := g.member("J2", manual, map[string]string{"k1": "pass"}, true)
	gj1, gj2 := g.groupCommit("journal-1", j1), g.groupCommit("journal-2", j1, j2)
	g.w.github.armLostCreate(gj2)
	g.w.github.setQueue(statesQueueEntry(1, j1, gj1), statesQueueEntry(2, j2, gj2))
	for _, m := range []*statesGroupMember{j1, j2} {
		g.appPullEvent("enqueued", m.p, false)
	}
	g.mergeGroupEvent("checks_requested", gj1, j1.number(), "")
	g.mergeGroupEvent("checks_requested", gj2, j2.number(), "")
	g.note("queued #%d and #%d with the group commits %.12s and %.12s; the stand-in loses its answer to the first create at %.12s",
		j1.number(), j2.number(), gj1, gj2, gj2)

	taken := g.awaitGroupRun("group-create-taken", gj2, statesWait)
	g.note("the stand-in took run %d at %.12s (%s %q, external_id %q) and answered its create 502", taken.ID, gj2, taken.Conclusion, taken.Title, taken.ExternalID)
	g.dispatch.stop()
	restarted := time.Now()
	g.dispatch.start()
	g.note("restarted Dispatch at %s", restarted.Format(time.RFC3339))

	var row statesJournalRow
	if !testwait.Holds(2*statesWait, 200*time.Millisecond, func() bool {
		var held bool
		row, held, _ = g.journalRow(gj2)
		return held
	}) {
		_, _, err := g.journalRow(gj2)
		g.fail("journal-row", "Dispatch's journal (check_run_verdicts) holds no %s row at %.12s within %s of the restart (%v); %s",
			statesVerificationCheck, gj2, 2*statesWait, err, g.writeWords(gj2))
	}
	time.Sleep(statesJournalSettle)
	runs := g.verificationRunsAt(gj2)
	row, _, _ = g.journalRow(gj2)
	if len(runs) == 0 || row.id != runs[0].ID || row.conclusion != runs[0].Conclusion {
		g.fail("journal-row", "the journal row at %.12s is %s; GitHub holds %d runs there, want the row to name run %d and its conclusion", gj2, row, len(runs), taken.ID)
	}
	g.note("read back: the journal row at %.12s is %s", gj2, row)

	posts := 0
	for _, write := range g.verificationWrites(statesGroupRepo, gj2) {
		if write.Method == http.MethodPost {
			posts++
		}
	}
	if len(runs) != 1 || posts != 1 {
		g.fail("one-run", "%s after the journal row GitHub holds %d %s runs at %.12s from %d creates, want one from one: %s",
			statesJournalSettle, len(runs), statesVerificationCheck, gj2, posts, g.writeWords(gj2))
	}
	g.note("read back: %s after the journal row GitHub holds one run at %.12s from one create: %s", statesJournalSettle, gj2, g.writeWords(gj2))
}
