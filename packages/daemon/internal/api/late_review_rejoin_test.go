package api

import (
	"context"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestALateReviewWhoseStepStartsItsTaskAgainTellsTheReportTheStepCarried(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	for _, tc := range []struct {
		name                string
		passedAgain, merged bool
	}{
		{name: "a passed again: c starts its step again", passedAgain: true},
		{name: "control: a not passed again, c keeps waiting", passedAgain: false},
		{name: "c's own pull request merged, a passed again: c starts its step again", passedAgain: true, merged: true},
		{name: "c's own pull request merged, a not passed again: c keeps waiting", passedAgain: false, merged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var adjust func(*Options)
			if tc.passedAgain {
				endpoint := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet {
						githubtest.Unexpected(t, w, r)
						return
					}
					switch r.URL.Path {
					case "/repos/acme/widgets/compare/source-a2..." + attesterJoinedHead:
						_, _ = io.WriteString(w, `{"status":"behind","ahead_by":0,"behind_by":1}`)
					case "/repos/acme/widgets/compare/source-b..." + attesterJoinedHead:
						_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1,"behind_by":0}`)
					default:
						githubtest.Unexpected(t, w, r)
					}
				}})
				adjust = func(o *Options) { o.GitHubAPI = endpoint }
			}
			h, _, reviewer, req := attestationHandoffFixture(t, claim.RoleReviewer, adjust)
			lateReviewOfReturnedInput(t, h, key, tc.passedAgain)
			if tc.merged {
				mergeAttesterPullRequest(t, h, key)
			}
			req.FailedTasks, req.GrantID = []string{"a"}, reviewer.grant(t)
			completion(t, h.complete(req))
			if keys := completionKeys(t, h, key); len(keys) != 1 || strings.Contains(keys[0], ":rejected:") != tc.merged {
				t.Fatalf("the reviewer's completion keys = %v, want the one completion, naming the rejecting review only of merged work (%t)", keys, tc.merged)
			}

			told := capPrompts(t, h, key)
			if len(told) != 1 || told[0].Claim != "legion-legion-legion-211-implementer-a" || told[0].Role != claim.RoleImplementer {
				t.Fatalf("the prompts queued = %+v, want one, to a's implementer", told)
			}
			for _, mark := range []string{req.Report, "fix a", attesterJoinedHead, "A failed; B passed"} {
				if !strings.Contains(told[0].Body, mark) {
					t.Errorf("a's implementer is told %q, want %q in it unchanged", told[0].Body, mark)
				}
			}
			if strings.Count(told[0].Body, reviewer.session) < 2 {
				t.Errorf("a's implementer is told %q, want the reviewer's session %q in it twice", told[0].Body, reviewer.session)
			}

			c, row := lateReviewedTask(t, h, key)
			if row.CompletedAt.IsZero() || c.State != record.TaskRunning || c.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
				t.Fatalf("c = %+v with its reviewer's row %+v, want c running at its step and the row completed", c, row)
			}
			switch {
			case tc.passedAgain:
				if c.StepWait != record.StepWaitNone || c.JoinAttempt != 2 ||
					!maps.Equal(c.JoinedInputs, map[string]string{"a": "source-a2", "b": "source-b"}) ||
					row.HandoffRecord != "" || row.HandoffCommit != "" || row.Decision != nil {
					t.Fatalf("c = %+v with its reviewer's row %+v, want c joined again at attempt 2 on a's new head, with the row cleared to its completion", c, row)
				}
				_, start := queuedStart(t, h, key, claim.RoleReviewer)
				token, err := start.ClaimOf(testProject, key)
				if err != nil || token != reviewer.token || start.PlanTask != "c" || start.Generation != 1 ||
					start.Phase != phase.Reviewing || start.Entry != 2 {
					t.Fatalf("the rejoined review's queued start = %+v, claim %s (%v), want c's review entry 2 of run 1 for %s",
						start, token, err, reviewer.token)
				}
				served, found, err := h.store.ReadClaim(t.Context(), reviewer.token)
				if err != nil || !found || served.ServingRun() != start.Generation || served.ServingEntry(claim.RoleReviewer) != 1 {
					t.Fatalf("the reviewer after the rejoin serves %+v (found %t, error %v), want run 1 entry 1 until it takes the new start", served, found, err)
				}
			case !tc.passedAgain && (c.StepWait != record.StepWaitAttestation || c.JoinAttempt != 1 || row.HandoffRecord != "handoff-LEGION-211-review-v1" ||
				row.HandoffCommit != attesterJoinedHead || row.Decision == nil || row.Decision.State != "changes_requested"):
				t.Fatalf("c = %+v with its reviewer's row %+v, want c waiting for attestation at attempt 1 and the row holding the report", c, row)
			}

			req.GrantID = reviewer.grant(t)
			retry := h.complete(req)
			if tc.passedAgain {
				says := refused(t, retry, http.StatusConflict, "ATTESTATION_WAITING")
				if !strings.Contains(says, "stands") || !strings.Contains(says, "recorded nothing") || strings.Contains(says, "nothing was recorded") {
					t.Fatalf("the retry after the restart is told %q, want the run's earlier completion standing and this call recording nothing", says)
				}
				after, reported := lateReviewedTask(t, h, key)
				if !reported.CompletedAt.Equal(row.CompletedAt) || reported.HandoffRecord != "" ||
					reported.HandoffCommit != "" || reported.Decision != nil || after.JoinAttempt != c.JoinAttempt ||
					!maps.Equal(after.JoinedInputs, c.JoinedInputs) {
					t.Fatalf("the retry left c = %+v and its reviewer's row %+v, want the original completion and queued rejoin unchanged", after, reported)
				}
			} else {
				refused(t, retry, http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
			}
			if keys := completionKeys(t, h, key); len(keys) != 1 {
				t.Fatalf("the completion keys after the retry = %v, want the first alone", keys)
			}
			if again := capPrompts(t, h, key); len(again) != 1 {
				t.Fatalf("the prompts after the retry = %+v, want the first alone", again)
			}
		})
	}

	t.Run("a recorded completion still stands during a legacy join wait", func(t *testing.T) {
		h, _, reviewer, req := attestationHandoffFixture(t, claim.RoleReviewer, nil)
		first := entryRunOf(t, h, key, claim.RoleReviewer)
		if first.Claim != reviewer.token || first.Entry.Entry != 1 || first.Ref.Generation() != 1 ||
			first.Ref.Place() != (record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: 1}) {
			t.Fatalf("the served review run = %+v, want c's step 1, entry 1 of run 1 for %s", first, reviewer.token)
		}
		if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			now := time.Now()
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: reviewer.token,
				StepTask: "c", StepPlace: 1, CompletedAt: now}); err != nil {
				return err
			}
			_, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, 1, "c", now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		req.FailedTasks, req.GrantID = []string{"a"}, reviewer.grant(t)
		refusedSaying(t, h.complete(req), http.StatusConflict, "ATTESTATION_WAITING",
			"this step waits for the join of its inputs and accepts no completion now; a completion this step's run already sent stands; this call recorded nothing")
		if keys := completionKeys(t, h, key); len(keys) != 0 {
			t.Fatalf("a refused completion spent the completion keys %v", keys)
		}
	})
}

func TestANewReportFromTheEntryBeforeTheRestartIsNotToldTheEarlierOneStands(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	const newHead = "fedcba9876543210fedcba9876543210fedcba98"
	endpoint := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/compare/source-a2..."+newHead && r.URL.Path != "/repos/acme/widgets/compare/source-b..."+newHead {
			githubtest.Unexpected(t, w, r)
			return
		}
		_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1,"behind_by":0}`)
	}})
	h, _, reviewer, req := attestationHandoffFixture(t, claim.RoleReviewer, func(o *Options) { o.GitHubAPI = endpoint })
	lateReviewOfReturnedInput(t, h, key, true)
	req.FailedTasks, req.GrantID = []string{"a"}, reviewer.grant(t)
	completion(t, h.complete(req))
	req.Commit, req.GrantID = newHead, reviewer.grant(t)
	if says := refused(t, h.complete(req), http.StatusConflict, "HANDOFF_STALE_ENTRY"); strings.Contains(says, "stands") {
		t.Fatalf("a report at a new head from the entry before the restart is told %q: it is no retry of the report the daemon took", says)
	}
}

func TestACompletionOfAStepWaitingForItsGateIsRefusedInTheWaitingWords(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	h, _, reviewer, req := attestationHandoffFixture(t, claim.RoleReviewer, nil)
	lateReviewOfReturnedInput(t, h, key, false)
	req.Commit, req.FailedTasks, req.GrantID = "another-head", []string{"a"}, reviewer.grant(t)
	refusedSaying(t, h.complete(req), http.StatusConflict, "ATTESTATION_WAITING",
		"this step waits for its inputs or its gate and accepts no completion; nothing was recorded")
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("a refused completion spent the completion keys %v", keys)
	}
}

func TestAFirstCompletionAfterAMidRunRejoinIsNotToldItStands(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	h, _, tester, req := attestationHandoffFixture(t, claim.RoleTester, nil)
	records := record.NewStore()
	now := time.Now()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, 1, "c", now); err != nil {
			return err
		}
		if err := records.SetStepWait(ctx, tx, key, 1, "c", record.StepWaitNone, nil); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, key, 1, "a", "source-a2"); err != nil {
			return err
		}
		attempt, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, 1, "c", now)
		if err == nil && attempt != 2 {
			t.Fatalf("setup: the rejoin's attempt = %d, want 2", attempt)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("setup: completion keys %v, want none: the tester never completed", keys)
	}
	req.FailedTasks, req.GrantID = []string{"a"}, tester.grant(t)
	says := refused(t, h.complete(req), http.StatusConflict, "ATTESTATION_WAITING")
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("the refused completion spent the completion keys %v", keys)
	}
	if strings.Contains(says, "stands") {
		t.Fatalf("a run with no completion recorded is told %q: no completion of its run stands", says)
	}
}

func lateReviewOfReturnedInput(t *testing.T, h *harness, key string, passedAgain bool) {
	t.Helper()
	records := record.NewStore()
	now := time.Now()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "c", StepPlace: 1,
			Decision: &record.ReviewDecision{State: "changes_requested", Head: attesterJoinedHead, Body: "fix a"}}); err != nil {
			return err
		}
		if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: "a", Attester: "c", Position: 1, Entry: 1,
			Attempt: 1, SourceHead: "source-a", ReadHead: attesterJoinedHead, Verdict: "fail"}); err != nil {
			return err
		}
		if _, err := records.AdvanceJoinAttempt(ctx, tx, key, 1, "c"); err != nil {
			return err
		}
		if err := records.SetStepWait(ctx, tx, key, 1, "c", record.StepWaitAttestation, &now); err != nil {
			return err
		}
		if passedAgain {
			return records.SetPassedHead(ctx, tx, key, 1, "a", "source-a2")
		}
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
}

func mergeAttesterPullRequest(t *testing.T, h *harness, key string) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update step_starts set branch = $2 where issue = $1 and task = 'c'`, key, branch); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 50,
			Branch: branch, Base: "main", HeadSHA: attesterJoinedHead, State: record.PullRequestMerged, Failing: []string{}})
	}); err != nil {
		t.Fatal(err)
	}
}

func capPrompts(t *testing.T, h *harness, key string) []record.CapPrompt {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select payload->>'claim', payload->>'role', payload->>'body' from outbox
		where issue = $1 and kind = $2 order by id`, key, string(record.OutboxKindCapPrompt))
	if err != nil {
		t.Fatalf("read the prompts of %s: %v", key, err)
	}
	prompts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.CapPrompt, error) {
		var p record.CapPrompt
		err := row.Scan(&p.Claim, &p.Role, &p.Body)
		return p, err
	})
	if err != nil {
		t.Fatalf("read the prompts of %s: %v", key, err)
	}
	return prompts
}

func lateReviewedTask(t *testing.T, h *harness, key string) (record.PlanTask, record.PhaseRow) {
	t.Helper()
	var c record.PlanTask
	var row record.PhaseRow
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		var ok bool
		if c, ok = stored.TaskOf("c"); !ok {
			t.Fatalf("the plan of %s holds no task c", key)
		}
		rows, err := records.Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.Role == claim.RoleReviewer && r.StepTask == "c" && r.StepPlace == 1 {
				row = r
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return c, row
}
