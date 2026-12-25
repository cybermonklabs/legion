package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testrollback"
)

const (
	stepRecordsHead   = "5e7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f90"
	stepRecordsBase   = "4e6f10c5a1b2c3d4e5f60718293a4b5c6d7e8f90"
	stepRecordsPerson = "a-person"
	stepRecordsModel  = "stand-in/model"
	stepRecordsWait   = 2 * time.Minute
)

var stepRecordsTen = []stepWant{
	{kind: "step", step: 1, attempt: 1, role: "planner", typ: "planning", result: "passed"},
	{kind: "step", step: 2, attempt: 1, role: "implementer", typ: "implementation", result: "passed"},
	{kind: "step", step: 2, attempt: 2, role: "implementer", typ: "implementation", result: "passed"},
	{kind: "step", step: 3, attempt: 1, role: "tester", typ: "testing", result: "passed"},
	{kind: "step", step: 3, attempt: 2, role: "tester", typ: "testing", result: "passed"},
	{kind: "step", step: 4, attempt: 1, role: "reviewer", typ: "review", result: "failed", returnedTo: new(2)},
	{kind: "step", step: 4, attempt: 2, role: "reviewer", typ: "review", result: "passed"},
	{kind: "step", step: 5, attempt: 1, role: "acceptance", typ: "review", result: "passed"},
	{kind: "merge", step: 0, attempt: 1, role: "merger", result: "passed"},
	{kind: "retro", step: 0, attempt: 1, role: "implementer", result: "passed"},
}

var stepRecordsRating = record.PlanRating{Rating: 4, Reason: "The plan fit the work."}

func besideTheMerge(read stepRecordsRead, rating record.PlanRating) error {
	acceptance, merge, retro := read.find("step", 5, 1), read.find("merge", 0, 1), read.find("retro", 0, 1)
	for _, got := range []stepRecordRead{acceptance, merge, retro} {
		if got.StartedAt == nil || got.EndedAt == nil {
			return fmt.Errorf("the %s record of step %d started %v and ended %v, want both", got.Kind, got.Step, got.StartedAt, got.EndedAt)
		}
	}
	signedOff := acceptance.EndedAt.Truncate(time.Microsecond)
	switch {
	case !retro.EndedAt.After(*merge.StartedAt):
		return fmt.Errorf("the retro ended at %s, before the merge started at %s: the merge waited for the retro", retro.EndedAt, merge.StartedAt)
	case merge.StartedAt.Before(signedOff) || retro.StartedAt.Before(signedOff):
		return fmt.Errorf("the merge started at %s and the retro at %s, before the acceptance ended at %s", merge.StartedAt, retro.StartedAt, acceptance.EndedAt)
	case !retro.StartedAt.Before(*merge.EndedAt):
		return fmt.Errorf("the retro started at %s, once the merge had ended at %s, want it started beside the merge", retro.StartedAt, merge.EndedAt)
	case retro.Rating == nil || retro.RatingReason == nil || *retro.Rating != rating.Rating || *retro.RatingReason != rating.Reason:
		return fmt.Errorf("the retro's record names the rating %v with the reason %v, want %d %q", retro.Rating, retro.RatingReason, rating.Rating, rating.Reason)
	}
	return nil
}

var stepRecordsSeven = []stepWant{
	{kind: "step", step: 1, attempt: 1, role: "planner", typ: "planning", result: "passed"},
	{kind: "step", step: 2, attempt: 1, role: "implementer", typ: "implementation", result: "passed"},
	{kind: "step", step: 3, attempt: 1, role: "tester", typ: "testing", result: "passed"},
	{kind: "step", step: 4, attempt: 1, role: "reviewer", typ: "review", result: "passed"},
	{kind: "step", step: 5, attempt: 1, role: "acceptance", typ: "review", result: "passed"},
	{kind: "merge", step: 0, attempt: 1, role: "merger", result: "passed"},
	{kind: "retro", step: 0, attempt: 1, role: "implementer", result: "passed"},
}

const (
	stepRecordsOutboxRows   = `select row_to_json(o)::text from outbox o order by id`
	stepRecordsStartRows    = `select row_to_json(s)::text from step_starts s order by issue, task, kind, place, starts`
	stepRecordsStartColumns = `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'step_starts' order by column_name`
)

func stepStartRows(t *testing.T, rows []string) []map[string]any {
	t.Helper()
	starts := make([]map[string]any, len(rows))
	for i, row := range rows {
		decoder := json.NewDecoder(strings.NewReader(row))
		decoder.UseNumber()
		if err := decoder.Decode(&starts[i]); err != nil {
			t.Fatalf("decode step_starts row %d: %v", i, err)
		}
	}
	return starts
}

func (r *stepRecordsRig) storeRows(query string) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), query)
	if err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	return all
}

func (r *stepRecordsRig) exec(statement string, args ...any) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(context.Background(), statement, args...); err != nil {
		r.t.Fatalf("%s: %v", statement, err)
	}
}

func (r *stepRecordsRig) phaseOf(role claim.Role) record.PhaseRow {
	r.t.Helper()
	ctx := context.Background()
	var rows []record.PhaseRow
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = r.records.Phases(ctx, tx, r.key)
		return err
	}); err != nil {
		r.t.Fatalf("read the phases of %s: %v", r.key, err)
	}
	for _, row := range rows {
		if row.Role == role {
			return row
		}
	}
	r.t.Fatalf("%s has no phases row of %s", r.key, role)
	return record.PhaseRow{}
}

func (r *stepRecordsRig) rollBackStepRecords() {
	r.t.Helper()
	block, err := migrations.WayBack(migrations.StepRecordsRollForward)
	if err != nil {
		r.t.Fatalf("read the way back of the roll forward: %v", err)
	}
	r.exec(block)
}

func (r *stepRecordsRig) rollBackHandoffReport() {
	r.t.Helper()
	r.exec(headerWayBack(r.t, handoffReportMigration))
}

func (r *stepRecordsRig) rollBackPlanRoles() {
	r.t.Helper()
	r.exec(wayBackOf(r.t, planRolesMigration))
}

func (r *stepRecordsRig) rollBackAboveTheStepKey(starts []string) []string {
	r.t.Helper()
	stepKey := r.migrationEnding(phaseStepKeyMigration)
	commits, runs := wayBackOf(r.t, "_step_commits.up.sql"), wayBackOf(r.t, "_step_runs.up.sql")
	columns := r.storeRows(stepRecordsStartColumns)
	apply := func(block string) error {
		before := starts
		var withoutCommits []map[string]any
		if block == commits {
			withoutCommits = stepStartRows(r.t, before)
			for i, row := range withoutCommits {
				for _, key := range []string{"start_commit", "end_commit"} {
					if _, present := row[key]; !present {
						r.t.Fatalf("start %d lacks %s before the step-commits way back: %s", i, key, before[i])
					}
					delete(row, key)
				}
				start, ok := row["record"].(map[string]any)
				if !ok {
					r.t.Fatalf("start %d holds no kept record: %s", i, before[i])
				}
				if _, present := start["startCommit"]; !present {
					r.t.Fatalf("start %d lacks record.startCommit before its way back: %s", i, before[i])
				}
				delete(start, "startCommit")
				delete(start, "endCommit")
			}
		}
		if block == runs {
			if got, want := r.storeRows(`select version::text from schema_version
				where version in (20261210084214, 20261209072212, 20261208231848, 20261207052831, 20261208143936)
				order by version`), []string{"20261207052831"}; !slices.Equal(got, want) {
				r.t.Fatalf("before folding runs the selected versions are %v, want %v: the fresh fixture applied step commits after step runs, so commits are already undone", got, want)
			}
		}
		if _, err := r.st.Pool().Exec(context.Background(), block); err != nil {
			return err
		}
		afterColumns, after := r.storeRows(stepRecordsStartColumns), r.storeRows(stepRecordsStartRows)
		if block == commits && !reflect.DeepEqual(stepStartRows(r.t, after), withoutCommits) {
			r.t.Fatalf("the step-commits way back changed more than its four commit fields:\nwant %+v\nafter %q", withoutCommits, after)
		}
		if block == runs && (len(after) == 0 || len(after) >= len(before)) {
			r.t.Fatalf("the step runs' way back left step_starts %q of %q, want one row per place, fewer than the runs", after, before)
		}
		if !slices.Equal(afterColumns, columns) {
			columns, starts = afterColumns, after
			return nil
		}
		if !slices.Equal(after, starts) {
			return fmt.Errorf("the block changed step_starts and none of its columns:\n%s\nbefore %q\nafter  %q", block, starts, after)
		}
		return nil
	}
	roles, handoffReport := wayBackOf(r.t, planRolesMigration), headerWayBack(r.t, handoffReportMigration)
	testrollback.Run(r.t, stepKey.Version, 0, []string{r.cfg.Project}, func(block string) error {
		if block == roles || block == handoffReport {
			return nil
		}
		return apply(block)
	})
	return starts
}

func (r *stepRecordsRig) rollBackStepKey() {
	r.t.Helper()
	r.exec(wayBackOf(r.t, phaseStepKeyMigration))
}

func (r *stepRecordsRig) rollBackOwnersPlans() {
	r.t.Helper()
	for _, suffix := range []string{"_plan_step_together.up.sql", "_outbox_kinds.up.sql", "_task_copies.up.sql", "_plan_step_agent.up.sql", "_plan_earlier_givers.up.sql", inFlightPlanMigration} {
		r.exec(strings.ReplaceAll(wayBackOf(r.t, suffix), "<PROJECT>", r.cfg.Project))
	}
}

func (r *stepRecordsRig) migrationEnding(suffix string) migrations.Migration {
	r.t.Helper()
	all, err := migrations.All()
	if err != nil {
		r.t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return strings.HasSuffix(migration.Name, suffix) })
	if at < 0 {
		r.t.Fatalf("no embedded migration ends %s", suffix)
	}
	return all[at]
}

const phaseStepKeyMigration = "_phase_step_key.up.sql"

func (r *stepRecordsRig) heldRequest(c *stepClaimant, model, path string, body any) (int, []byte) {
	t := r.t
	t.Helper()
	held := &heldAnswer{token: c.token, model: model, reached: make(chan struct{}), release: make(chan struct{})}
	r.held.Store(held)
	release := sync.OnceFunc(func() {
		r.held.Store(nil)
		close(held.release)
	})
	t.Cleanup(release)
	c.model = model
	c.answer()
	select {
	case <-held.reached:
	case <-time.After(stepRecordsWait):
		t.Fatalf("the feed of %s never came to the answer of %s within %s", c.token, model, stepRecordsWait)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	replies, cancel := replyContext(t)
	t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(replies, http.MethodPost, r.d.base+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	for len(r.waits) > 0 {
		<-r.waits
	}
	type answer struct {
		status int
		body   []byte
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		defer cancel()
		response, err := r.d.client.Do(request)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer response.Body.Close()
		read, err := io.ReadAll(response.Body)
		answered <- answer{status: response.StatusCode, body: read, err: err}
	}()
	r.waited = false
	deadline := time.After(stepRecordsWait)
	for {
		select {
		case token := <-r.waits:
			if token == c.token {
				r.waited = true
				release()
			}
		case got := <-answered:
			release()
			if got.err != nil {
				t.Fatalf("POST %s: %v", path, got.err)
			}
			return got.status, got.body
		case <-deadline:
			t.Fatalf("POST %s for %s neither began its wait nor answered within %s", path, c.token, stepRecordsWait)
		}
	}
}

func (r *stepRecordsRig) seedChildInReviewing() (string, int) {
	r.t.Helper()
	number := r.number + 1
	return r.seedChildOn(number, "A child in the walk's tree"), number
}

func (r *stepRecordsRig) seedChildOn(number int, title string) string {
	t := r.t
	t.Helper()
	var created createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title}, http.StatusCreated, &created)
	parent := r.key
	ctx := context.Background()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: created.Key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.key, Parent: &parent, Project: r.cfg.Project,
			Title: title, Phase: phase.Reviewing, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review",
			Rank: created.Rank, LastDispatchSeq: created.LastSeq, HandedOver: true,
		}, phase.Reviewing); err != nil {
			return err
		}
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: created.Key, Role: claim.RoleReviewer, Claim: "seeded-reviewer",
			HandoffCommit: stepRecordsHead, HandoffRecord: "review-1", HandoffVersion: 1, Summary: "reviewed"}); err != nil {
			return err
		}
		return r.records.PutPullRequest(ctx, tx, stepRecordsPullRequest(created.Key, number))
	}); err != nil {
		t.Fatalf("seed %s: %v", created.Key, err)
	}
	return created.Key
}
