package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	nextChangeDiagnosisForeignPull   = 43
	nextChangeDiagnosisForeignBranch = "docs/bootstrap-apply-record-links"
	nextChangeDiagnosisForeignHead   = "d0c5d0c5d0c5d0c5d0c5d0c5d0c5d0c5d0c5d0c5"
	nextChangeDiagnosisForeignMerged = "3e46e00000000000000000000000000000000043"
	nextChangeDiagnosisForeignPass   = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
	nextChangeDiagnosisOwnPull       = 44
	nextChangeDiagnosisOwnHead       = "a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4"
	nextChangeDiagnosisTaskText      = "Split the guides into documents of their own."
)

type nextChangeDiagnosisPlan int

const (
	nextChangeDiagnosisNoPlanRows nextChangeDiagnosisPlan = iota
	nextChangeDiagnosisStoppedTask
	nextChangeDiagnosisRestartedTask
)

func cLiveFails(read doneByChecksRead) error {
	block, found := read.check("c-live")
	if !found || block.PassStands.Answer != dispatch.PassStandsNo || block.PassStands.Reason != dispatch.PassStandsReasonFail {
		return fmt.Errorf("c-live = %+v, want a deciding failure", block.PassStands)
	}
	return nil
}

func nextChangeDiagnosisEnds(r *doneByChecksRig, stage string, passed time.Time, opened record.Issue) {
	r.t.Helper()
	r.awaitCloseRead(r.key, stage, passed, eachPasses("c-unit", "c-preview", "c-live"))
	state := nextChangeDiagnosisSnapshot(r)
	if state.issue.NextChange != 0 {
		r.t.Fatalf("after %s change %d stays open in %s, want it ended: %+v", stage, state.issue.NextChange, state.issue.Phase, state)
	}
	nextChangeDiagnosisIdentity(r.t, opened, state.issue)
}

func nextChangeDiagnosisMergedSubject(number int) func(doneByChecksAnswer) error {
	return func(answer doneByChecksAnswer) error {
		for _, subject := range answer.PassStands.Subjects {
			if subject.Basis.PullRequest != nil && *subject.Basis.PullRequest == number && subject.Basis.Merged {
				return nil
			}
		}
		return fmt.Errorf("pass_stands names no merged subject of #%d: %+v", number, answer.PassStands.Subjects)
	}
}

func nextChangeDiagnosisAttribution(key, repo string, number int, added bool) func(doneByChecksEvent) bool {
	return func(event doneByChecksEvent) bool {
		var payload struct {
			Repo   string  `json:"repo"`
			Number int     `json:"number"`
			From   *string `json:"from"`
			To     *string `json:"to"`
		}
		if event.Type != "issue.pull_request_attribution_changed" || json.Unmarshal(event.Payload, &payload) != nil ||
			payload.Repo != repo || payload.Number != number {
			return false
		}
		if added {
			return payload.To != nil && *payload.To == key
		}
		return payload.From != nil && *payload.From == key && payload.To == nil
	}
}

func nextChangeDiagnosisAllPass(r *doneByChecksRig, stage string) {
	r.t.Helper()
	for _, check := range []string{"c-unit", "c-preview", "c-live"} {
		r.awaitAnswerOf(check, stage, func(answer doneByChecksAnswer) error {
			if answer.PassStands.Answer != dispatch.PassStandsYes {
				return fmt.Errorf("%s is not a standing pass: %s", check, answer)
			}
			return nil
		})
	}
	if r.t.Failed() {
		r.t.FailNow()
	}
}

func nextChangeDiagnosisHoldReads(r *doneByChecksRig) {
	r.t.Helper()
	r.heldOutbox.hold(r.key, record.OutboxKindCloseRead)
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, "earlier close reads to finish before changing attribution or results", func() bool {
		var idle bool
		if err := r.st.Pool().QueryRow(context.Background(), `select not exists (
			select 1 from outbox where issue = $1 and kind = $2 and coalesce(lease_token, '') <> '')`,
			r.key, string(record.OutboxKindCloseRead)).Scan(&idle); err != nil {
			r.t.Fatal(err)
		}
		return idle
	})
}

type nextChangeDiagnosisState struct {
	issue   record.Issue
	wait    record.StoredWait
	pull    *record.PullRequest
	defects []record.Defect
	plan    *record.StoredPlan
	pulls   []string
}

func nextChangeDiagnosisSnapshot(r *doneByChecksRig) nextChangeDiagnosisState {
	t := r.t
	t.Helper()
	var state nextChangeDiagnosisState
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, r.key)
		if err != nil || issue == nil {
			return fmt.Errorf("read the issue: %v", err)
		}
		state.issue = *issue
		if err := json.Unmarshal(issue.CloseWait, &state.wait); err != nil {
			return err
		}
		if state.pull, err = r.records.MergePullRequestRow(ctx, tx, r.key); err != nil {
			return err
		}
		if state.plan, err = r.records.Plan(ctx, tx, r.key, issue.Generation); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "select repo, number, branch, state from pull_requests where issue = $1 order by number", r.key)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var repo, branch, prState string
			var number int
			if err := rows.Scan(&repo, &number, &branch, &prState); err != nil {
				return err
			}
			state.pulls = append(state.pulls, fmt.Sprintf("%s#%d from %s, %s", repo, number, branch, prState))
		}
		if err := rows.Err(); err != nil {
			return err
		}
		state.defects, err = r.records.OpenDefects(ctx, tx, r.key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return state
}

func nextChangeDiagnosisIdentity(t *testing.T, before, after record.Issue) {
	t.Helper()
	if after.Generation != before.Generation || after.NextChanges != before.NextChanges || after.Merge != before.Merge {
		t.Fatalf("the change's generation, count of changes or merge moved: before generation=%d count=%d merge=%+v; after generation=%d count=%d merge=%+v",
			before.Generation, before.NextChanges, before.Merge, after.Generation, after.NextChanges, after.Merge)
	}
}
