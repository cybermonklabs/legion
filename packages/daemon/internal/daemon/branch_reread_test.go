package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const replacedDraft = 301

func (r *stepRecordsRig) seedReplaced(draft int, created createdIssue, spec string) {
	r.t.Helper()
	ctx := context.Background()
	approved := 1
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: r.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.key, Project: r.cfg.Project,
			Title: r.title, Phase: phase.Reviewing, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review",
			Rank: created.Rank, LastDispatchSeq: created.LastSeq, HandedOver: true,
		}, phase.Reviewing); err != nil {
			return err
		}
		if err := r.records.PutGate(ctx, tx, record.DesignGate{
			Issue: r.key, ArtifactID: spec, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, verdict, entry) values ($1, 'implementer', $2, $3, '', 1)`,
			r.key, string(r.token(claim.RoleImplementer)), stepRecordsHead); err != nil {
			return err
		}
		pr := stepRecordsPullRequest(r.key, draft)
		pr.Base = claim.IssueBranch(r.key) + "-ci-base"
		return r.records.PutPullRequest(ctx, tx, pr)
	}); err != nil {
		r.t.Fatalf("record %s as an earlier daemon left it: %v", r.key, err)
	}
}

func (r *stepRecordsRig) closeUnmerged(number int, base string) {
	r.t.Helper()
	r.github.closedUnmerged(number)
	payload, err := json.Marshal(map[string]string{"action": "closed", "kind": "pr", "repo": liveRepo, "number": fmt.Sprint(number), "merged": "false",
		"head_sha": stepRecordsHead, "base_ref": base, "head_ref": claim.IssueBranch(r.key), "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		r.t.Fatal(err)
	}
	r.publish(fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), number), "github", fmt.Sprintf("pr-%d-closed", number), string(payload))
}

func TestTheCloseOfTheLastRecordedPullRequestReadsTheBranchAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		ownOpen bool
	}{
		{name: "case 1: GitHub holds the replaced pull request open on the branch", ownOpen: true},
		{name: "case 2: GitHub holds no other open pull request on the branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var draft int
			r := newStepRecordsRigSeeded(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1,
				func(r *stepRecordsRig, created createdIssue, spec string) bool {
					draft = r.number + replacedDraft
					r.github.openOnto(claim.IssueBranch(r.key), draft, claim.IssueBranch(r.key)+"-ci-base")
					if !tc.ownOpen {
						r.github.closedUnmerged(r.number)
					}
					r.seedReplaced(draft, created, spec)
					r.seedArchitect()
					return true
				})
			own, drafted := fmt.Sprintf("%s#%d", liveRepo, r.number), fmt.Sprintf("%s#%d", liveRepo, draft)
			r.stands("the boot", phase.Reviewing)
			if got := r.pullRequestSet(); !slices.Equal(got, []string{drafted + " open"}) {
				t.Fatalf("the record of %s after the boot holds %v, want the draft %s alone, open, as the earlier daemon left it", r.key, got, drafted)
			}

			r.closeUnmerged(draft, claim.IssueBranch(r.key)+"-ci-base")
			testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the close of "+drafted+" to be told to the architect", func() bool {
				return len(r.architectNotices(r.key, "pr-closed-others-open")) > 0 || len(r.architectNotices(r.key, "pr-closed-unmerged")) > 0
			})
			pool := r.st.Pool()
			pool.UseProject(r.cfg.Project)
			ctx := testwait.Context(t)
			read := func() closeQueueRead {
				got, err := readCloseQueue(ctx, pool, r.records, r.cfg.Project, r.key, draft)
				if err != nil {
					t.Fatalf("read the close-related queue of %s: %v", r.key, err)
				}
				return got
			}
			finished := testwait.Until(t, "the close-related queue of "+r.key+" to finish with only its inactive goal timer", func() (closeQueueRead, bool) {
				got := read()
				return got, got.complete(r.cfg.Project, r.key, time.Now().Add(liveSettle))
			})
			if deadline, bounded := t.Deadline(); !bounded || !finished.Goal.DueAt.After(deadline) {
				defer func() {
					ended := time.Now()
					got := read()
					if !got.complete(r.cfg.Project, r.key, ended) || got.Rows[0].ID != finished.Rows[0].ID || got.Goal.Opening != finished.Goal.Opening {
						t.Fatalf("the close-related queue of %s changed across the duplicate-notice watch: before %+v, after %+v", r.key, finished, got)
					}
				}()
			}
			testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
				return len(r.architectNotices(r.key, "pr-closed-others-open"))+len(r.architectNotices(r.key, "pr-closed-unmerged")) > 1
			})
			others, unmerged := r.architectNotices(r.key, "pr-closed-others-open"), r.architectNotices(r.key, "pr-closed-unmerged")
			if tc.ownOpen {
				if len(unmerged) != 0 || r.pullState(liveRepo, r.number) != string(record.PullRequestOpen) {
					t.Fatalf("the close of %s sent pr-closed-unmerged %v and the record holds %s as %q, want no such notice and %s recorded open: GitHub holds it open on the branch",
						drafted, unmerged, own, r.pullState(liveRepo, r.number), own)
				}
				if len(others) != 1 || !strings.Contains(others[0].Payload, own) || !strings.Contains(others[0].Payload, drafted) {
					t.Fatalf("the close of %s sent pr-closed-others-open %v, want one that names %s closed and %s still open", drafted, others, drafted, own)
				}
				if got, want := r.pullRequestSet(), []string{own + " open", drafted + " closed"}; !slices.Equal(got, want) {
					t.Fatalf("the record of %s after the read holds %v, want %v", r.key, got, want)
				}
			} else {
				if len(unmerged) != 1 || !strings.Contains(unmerged[0].Payload, drafted) || len(others) != 0 {
					t.Fatalf("the close of %s sent pr-closed-unmerged %v and pr-closed-others-open %v, want one pr-closed-unmerged that names %s, and no other: GitHub holds nothing open on the branch",
						drafted, unmerged, others, drafted)
				}
				if got := r.pullState(liveRepo, r.number); got != "" {
					t.Fatalf("the record holds %s as %q after the read, want no row of it: GitHub shows it closed", own, got)
				}
			}
			r.stands("the close of "+drafted, phase.Reviewing)
		})
	}
}

type closeQueueRow struct {
	record.OutboxRow
	Project string
	Publish json.RawMessage
}

func (row closeQueueRow) String() string {
	fields := row.OutboxRow
	fields.Payload = nil
	return fmt.Sprintf("{row:%+v project:%q payload:%s firstPublish:%s}", fields, row.Project, row.Payload, row.Publish)
}

type closeQueueRead struct {
	Processed   bool
	Issue       *record.Issue
	SpecOpened  bool
	Draft       *record.PullRequest
	Goal        *record.GoalCheck
	GoalProject string
	Rows        []closeQueueRow
}

func (got closeQueueRead) String() string {
	return fmt.Sprintf("goal=%+v goalProject=%q rows=%v processed=%t specOpened=%t draft=%+v issue=%+v",
		got.Goal, got.GoalProject, got.Rows, got.Processed, got.SpecOpened, got.Draft, got.Issue)
}

func readCloseQueue(ctx context.Context, pool *store.Pool, records record.Store, project, issue string, draft int) (closeQueueRead, error) {
	var got closeQueueRead
	err := store.ReadScoped(ctx, pool, "read the close-related queue of "+issue, treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if got.Processed, err = records.Processed(ctx, tx, "github", fmt.Sprintf("%s-pr-%d-closed", project, draft)); err != nil {
			return err
		}
		if got.Issue, err = records.Issue(ctx, tx, issue); err != nil {
			return err
		}
		gates, err := records.GatesOf(ctx, tx, issue)
		if err != nil {
			return err
		}
		got.SpecOpened = gates[record.DesignStepSpec].EverOpened
		if got.Draft, err = records.PullRequestRowByNumber(ctx, tx, liveRepo, draft); err != nil {
			return err
		}
		if got.Goal, err = records.GoalCheckOf(ctx, tx, issue); err != nil {
			return err
		}
		if got.Goal != nil {
			if err := tx.QueryRow(ctx, "select project from goal_checks where issue = $1", issue).Scan(&got.GoalProject); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `select id, kind, issue, project, payload, attempts, next_at, last_error, lease_token, lease_until,
			coalesce(held_by_pause, 0), awaits_pod_since, first_publish from outbox where issue = $1 order by id`, issue)
		if err != nil {
			return err
		}
		got.Rows, err = pgx.CollectRows(rows, func(scanned pgx.CollectableRow) (closeQueueRow, error) {
			var row closeQueueRow
			err := scanned.Scan(&row.ID, &row.Kind, &row.Issue, &row.Project, &row.Payload, &row.Attempts, &row.NextAt,
				&row.LastError, &row.LeaseToken, &row.LeaseUntil, &row.HeldByPause, &row.AwaitsPodSince, &row.Publish)
			return row, err
		})
		return err
	})
	return got, err
}

func (got closeQueueRead) complete(project, issue string, through time.Time) bool {
	root, draft, goal := got.Issue, got.Draft, got.Goal
	if !got.Processed || root == nil || root.Key != issue || root.Project != project || !claim.IsTreeRoot(root.Key, root.Tree) ||
		root.Generation != 1 || !root.HandedOver || !record.InWorkflow(*root) || !got.SpecOpened {
		return false
	}
	if draft == nil || draft.Issue != issue || draft.State != record.PullRequestClosed || !draft.HeadUpdatedAt.After(stepRecordsPullUpdated) {
		return false
	}
	if goal == nil || got.GoalProject != project || goal.Issue != issue || goal.Generation != 1 || goal.OpenedAt.IsZero() ||
		goal.Opening != fmt.Sprintf("%s:%d:%d", issue, goal.Generation, goal.OpenedAt.UnixMicro()) ||
		!goal.OpenedAt.Equal(goal.OpenedAt.Truncate(time.Microsecond)) || !goal.DueAt.Equal(goal.DueAt.Truncate(time.Microsecond)) ||
		!goal.DueAt.Equal(goal.OpenedAt.Add(config.DefaultGoalCheckInterval)) || !goal.DueAt.After(through) {
		return false
	}
	if len(got.Rows) != 1 {
		return false
	}
	row := got.Rows[0]
	if row.Kind != record.OutboxKindGoalCheckDue || row.Issue != issue || row.Project != project || !row.NextAt.Equal(goal.DueAt) ||
		row.Attempts != 0 || row.LastError != "" || row.LeaseToken != "" || row.LeaseUntil != nil ||
		row.HeldByPause != 0 || row.AwaitsPodSince != nil || len(row.Publish) != 0 {
		return false
	}
	payload, err := record.DecodeOutboxPayload(row.OutboxRow)
	timer, ok := payload.(record.GoalCheckDue)
	return err == nil && ok && timer.Opening == goal.Opening && timer.DueAt.Equal(goal.DueAt)
}

func TestTheCloseQueueCompletionRefusesInvalidTimers(t *testing.T) {
	t.Parallel()
	const project, issue = "LEGION", "LEGION-208"
	opened := time.Date(2026, 12, 26, 9, 0, 0, 123456000, time.UTC)
	due := time.Date(2026, 12, 26, 10, 0, 0, 123456000, time.UTC)
	opening := fmt.Sprintf("%s:1:%d", issue, opened.UnixMicro())
	payload := func(opening string, at time.Time) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"opening":%q,"dueAt":%q}`, opening, at.Format(time.RFC3339Nano)))
	}
	valid := func() closeQueueRead {
		return closeQueueRead{
			Processed:   true,
			Issue:       &record.Issue{Key: issue, Tree: issue, Project: project, Generation: 1, HandedOver: true, Phase: phase.Reviewing},
			SpecOpened:  true,
			Draft:       &record.PullRequest{Issue: issue, State: record.PullRequestClosed, HeadUpdatedAt: opened},
			Goal:        &record.GoalCheck{Issue: issue, Opening: opening, Generation: 1, OpenedAt: opened, DueAt: due},
			GoalProject: project,
			Rows: []closeQueueRow{{OutboxRow: record.OutboxRow{ID: 17, Issue: issue, Kind: record.OutboxKindGoalCheckDue,
				Payload: payload(opening, due), NextAt: due}, Project: project}},
		}
	}
	before := opened.Add(liveSettle)
	if got := valid(); !got.complete(project, issue, before) {
		t.Fatalf("the pristine future timer did not complete the close queue: %v", got)
	}
	if got := valid(); got.complete(project, issue, due) {
		t.Fatalf("a timer due when the watch ends completed the close queue: %v", got)
	}
	for _, tc := range []struct {
		name   string
		change func(*closeQueueRead)
	}{
		{"missing goal", func(got *closeQueueRead) { got.Goal = nil }},
		{"goal of another project", func(got *closeQueueRead) { got.GoalProject = "OTHER" }},
		{"goal of another generation", func(got *closeQueueRead) { got.Goal.Generation = 2 }},
		{"goal opened at another time", func(got *closeQueueRead) { got.Goal.OpenedAt = opened.Add(time.Microsecond) }},
		{"goal off its initial cadence", func(got *closeQueueRead) {
			got.Goal.DueAt = due.Add(time.Minute)
			got.Rows[0].NextAt = got.Goal.DueAt
			got.Rows[0].Payload = payload(opening, got.Goal.DueAt)
		}},
		{"no timer", func(got *closeQueueRead) { got.Rows = nil }},
		{"duplicate timer", func(got *closeQueueRead) {
			duplicate := got.Rows[0]
			duplicate.ID++
			got.Rows = append(got.Rows, duplicate)
		}},
		{"malformed payload", func(got *closeQueueRead) { got.Rows[0].Payload = json.RawMessage(`{`) }},
		{"unknown payload field", func(got *closeQueueRead) {
			got.Rows[0].Payload = json.RawMessage(fmt.Sprintf(`{"opening":%q,"dueAt":%q,"generation":1}`, opening, due.Format(time.RFC3339Nano)))
		}},
		{"trailing payload", func(got *closeQueueRead) { got.Rows[0].Payload = append(got.Rows[0].Payload, ` {}`...) }},
		{"mismatched opening", func(got *closeQueueRead) { got.Rows[0].Payload = payload("another-opening", due) }},
		{"mismatched payload due", func(got *closeQueueRead) { got.Rows[0].Payload = payload(opening, due.Add(time.Microsecond)) }},
		{"mismatched next time", func(got *closeQueueRead) { got.Rows[0].NextAt = due.Add(time.Microsecond) }},
		{"timer of another project", func(got *closeQueueRead) { got.Rows[0].Project = "OTHER" }},
		{"attempted timer", func(got *closeQueueRead) { got.Rows[0].Attempts = 1 }},
		{"failed timer", func(got *closeQueueRead) { got.Rows[0].LastError = "failed" }},
		{"lease token", func(got *closeQueueRead) { got.Rows[0].LeaseToken = "leased" }},
		{"expired lease deadline", func(got *closeQueueRead) { got.Rows[0].LeaseUntil = &opened }},
		{"pause hold", func(got *closeQueueRead) { got.Rows[0].HeldByPause = 1 }},
		{"pod wait", func(got *closeQueueRead) { got.Rows[0].AwaitsPodSince = &opened }},
		{"publish metadata", func(got *closeQueueRead) { got.Rows[0].Publish = json.RawMessage(`{}`) }},
		{"future failed leased close notice beside the timer", func(got *closeQueueRead) {
			at := due.Add(time.Hour)
			got.Rows = append(got.Rows, closeQueueRow{OutboxRow: record.OutboxRow{ID: 18, Kind: record.OutboxKindNotice,
				Issue: issue, NextAt: at, Attempts: 1, LastError: "finish failed", LeaseToken: "retained", LeaseUntil: &at}, Project: project})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := valid()
			tc.change(&got)
			if got.complete(project, issue, before) {
				t.Fatalf("an unfinished close queue read as complete: %v", got)
			}
		})
	}
}

func TestTheCloseQueueWaitsForAnAcceptedNoticeToFinish(t *testing.T) {
	t.Parallel()
	const project, draft = "LEGION", 301
	root := ownerRoot(phase.Reviewing, "needs_review")
	root.HandedOver = true
	c := newOwnerBase(t, root)
	c.pool.UseProject(project)
	goal := record.GoalCheck{Issue: root.Key, Generation: 1, OpenedAt: c.at,
		Opening: fmt.Sprintf("%s:1:%d", root.Key, c.at.UnixMicro()), DueAt: c.at.Add(config.DefaultGoalCheckInterval)}
	if err := store.Transact(c.ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := c.records.PutGate(ctx, tx, record.DesignGate{Issue: root.Key, ArtifactID: "spec", LatestVersion: 1, EverOpened: true}); err != nil {
			return err
		}
		pr := stepRecordsPullRequest(root.Key, draft)
		pr.State, pr.HeadUpdatedAt = record.PullRequestClosed, c.at
		if err := c.records.PutPullRequest(ctx, tx, pr); err != nil {
			return err
		}
		if _, err := c.records.MarkProcessed(ctx, tx, "github", fmt.Sprintf("%s-pr-%d-closed", project, draft)); err != nil {
			return err
		}
		if err := c.records.PutGoalCheck(ctx, tx, goal); err != nil {
			return err
		}
		return c.records.Enqueue(ctx, tx, mustOutboxRow(t, root.Key, record.GoalCheckDue{Opening: goal.Opening, DueAt: goal.DueAt}, goal.DueAt))
	}); err != nil {
		t.Fatalf("seed the close queue: %v", err)
	}
	read := func() closeQueueRead {
		t.Helper()
		got, err := readCloseQueue(c.ctx, c.pool, c.records, project, root.Key, draft)
		if err != nil {
			t.Fatalf("read the close queue: %v", err)
		}
		return got
	}
	through := c.at.Add(liveSettle)
	if got := read(); !got.complete(project, root.Key, through) {
		t.Fatalf("the seeded queue is not complete before the notice: %v", got)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architect := mustClaimToken(t, root.Key, claim.RoleArchitect)
	if _, _, err := createPinnedForTest(t, sup, c.ctx, supervise.Claim{Token: architect, Project: "legion",
		Tree: root.Key, Issue: root.Key, Generation: 1, Role: claim.RoleArchitect, State: supervise.StateIdle, Session: "ses-close"}); err != nil {
		t.Fatalf("supervise the close notice's architect: %v", err)
	}
	listener := newNoticeListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	runner := ownerRunner(c.pool, c.records, notify.New(server.URL, ""), sup, func() time.Time { return c.at })
	lost := errors.New("the close notice was accepted but its finish was lost")
	runner.failFinish = func(record.OutboxRow) error { return lost }
	notice := record.Notice{Kind: "pr-closed-unmerged", Role: claim.RoleArchitect, Phase: phase.Reviewing,
		Reason: fmt.Sprintf("%s#%d closed unmerged.", liveRepo, draft)}
	var id int64
	if err := store.Transact(c.ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = c.records.EnqueueID(ctx, tx, mustOutboxRow(t, root.Key, notice, c.at))
		return err
	}); err != nil {
		t.Fatalf("enqueue the close notice: %v", err)
	}
	row := claimedRow(t, runner, id)
	if err := runner.execute(c.ctx, row); err != nil {
		t.Fatalf("publish the close notice: %v", err)
	}
	sent := listener.acceptedOn(notify.RoleTopicPrefix + string(architect))
	if len(sent) != 1 {
		t.Fatalf("the local listener accepted %v, want one close notice", sent)
	}
	if kind, reason := decodeNotice(t, sent[0].Payload); kind != "pr-closed-unmerged" || reason != notice.Reason {
		t.Fatalf("the listener accepted %s %q, want the close notice %q", kind, reason, notice.Reason)
	}
	if err := runner.finish(c.ctx, row); !errors.Is(err, lost) {
		t.Fatalf("finish the close notice: %v, want %v", err, lost)
	}
	got := read()
	held := slices.IndexFunc(got.Rows, func(queued closeQueueRow) bool { return queued.ID == id })
	if held < 0 || got.Rows[held].LeaseToken != row.LeaseToken || len(got.Rows[held].Publish) == 0 || got.complete(project, root.Key, through) {
		t.Fatalf("the accepted notice whose finish failed did not hold the close queue incomplete: %v", got)
	}
	runner.failFinish = nil
	if err := runner.finish(c.ctx, row); err != nil {
		t.Fatalf("commit the close notice's finish: %v", err)
	}
	if got := read(); !got.complete(project, root.Key, through) {
		t.Fatalf("the close queue did not complete after the notice's finish committed: %v", got)
	}
}
