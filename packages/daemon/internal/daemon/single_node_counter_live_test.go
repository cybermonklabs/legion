//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

type singleNodeCounterWrite struct{ ID, Kind, Ref, Actor string }

type singleNodeCounterResult struct {
	Verdict, Summary   string
	Count, ObservedOps int
	Why                []string
	DaemonWrites       []struct {
		Row    int64
		Kind   string
		GitHub []singleNodeCounterWrite
	}
	Unconfirmed  []struct{ Kind string }
	Unattributed []singleNodeCounterWrite
}

func TestSingleNodeCounterControlLive(t *testing.T) {
	unknown := singleNodeVerdict(t, "counter-control")
	inputs := singleNodeTestInputs(t, "counter-control")
	r, _ := singleNodeRig(t, false, deliveryRigOptions{Instructions: singleNodeCounterInstructions, AdmissionCap: inputs.AdmissionCap})
	// Give the counter a readable but different repository so a missing write has one cause.
	const blind = "other/counter-blind"
	r.hub.Repository("other", "counter-blind", "main")
	if r.modelUnavailable != "" {
		storeDSN := testdb.PlainDatabase(t, "single_node_unobserved")
		store, err := testpg.OpenStore(t.Context(), storeDSN)
		if err != nil {
			t.Fatalf("prepare the counter's fixture database without a daemon: %v", err)
		}
		t.Cleanup(store.Close)
		singleNodeUnobserved(r, singleNodeCounterInstall(r, storeDSN))
	}
	r.requireModel()
	dsn := singleNodeCounterInstall(r, r.daemonDSN)
	conn := singleNodePostgres(t, r.daemonDSN)
	var hasReviews bool
	if err := conn.QueryRow(t.Context(), `select to_regclass('submitted_reviews') is not null`).Scan(&hasReviews); err != nil {
		t.Fatalf("read whether this source has submitted_reviews: %v", err)
	}
	tool, toolErr := os.ReadFile(filepath.Join(r.source, "packages", "pi-legion", "src", "tools.ts"))
	reviewControl := hasReviews && toolErr == nil && bytes.Contains(tool, []byte(`"submit_review"`))
	idle := newSingleNodeRun(r, "counter-idle", "# Idle counter control\n\nDo not register a plan or write to GitHub.\n", "", "")
	var review singleNodeRun
	if reviewControl {
		review = newSingleNodeRun(r, "counter-control", "# Review counter control\n\nOpen one scratch pull request for a one-line file, with no merge. Use it to compare a role's own GitHub write with a review submitted through Legion.\n", singleNodeCounterPlan, "")
	}
	singleNodeUnobserved(r, dsn)

	admissionStart := time.Now().UTC().Truncate(time.Second)
	idle.must("start")
	idle.must("watch", "--until-role", "architect", "--timeout", "600")
	if !hasReviews {
		t.Log("== control-legacy")
		branch := "legion/" + idle.issue
		if err := singleNodeAwait(t.Context(), 5*time.Minute, func(ctx context.Context) error {
			var activity []struct {
				ID   int64
				Kind string `json:"activity_type"`
			}
			if err := singleNodeGitHub(ctx, r, http.MethodGet, "/activity?ref="+url.QueryEscape("refs/heads/"+branch)+"&per_page=100", nil, &activity); err != nil {
				return err
			}
			for _, row := range activity {
				if row.ID > 0 && row.Kind == "branch_creation" {
					return nil
				}
			}
			return errors.New("Hub did not record legacy branch creation")
		}); err != nil {
			t.Fatal(err)
		}
		ended := time.Now().UTC()
		verdict := singleNodeMustCount(r, dsn, "legacy", r.repository, idle.issue, admissionStart, ended)
		if verdict.Summary != "daemon writes: COUNT 1" || len(verdict.DaemonWrites) != 1 {
			t.Fatalf("control-legacy did not count exactly one daemon write: %+v", verdict)
		}
		write := verdict.DaemonWrites[0]
		if len(write.GitHub) != 1 || write.GitHub[0].Kind != "branch_creation" || write.GitHub[0].Ref != branch {
			t.Fatalf("control-legacy did not identify the branch GitHub recorded: %+v", write)
		}
		t.Log("ok: control-legacy")
		singleNodeBlind(r, dsn, blind, idle.issue, write.Kind, admissionStart, ended)
	}

	t.Log("== control-observed-zero")
	zeroStart := singleNodeCounterWindow(t)
	if err := singleNodeIssuePatch(t.Context(), r, idle.issue, map[string]any{"status": "backlog"}, nil); err != nil {
		t.Fatalf("park idle issue: %v", err)
	}
	if err := singleNodeAwait(t.Context(), 5*time.Minute, func(ctx context.Context) error {
		var parked bool
		if err := conn.QueryRow(ctx, `select exists (select from single_node_outbox_audit
		  where op = 'INSERT' and row->>'issue' = $1 and row->>'kind' = 'supervise'
		  and row->'payload'->>'op' in ('end_session', 'suspend') and at >= $2)`, idle.issue, zeroStart).Scan(&parked); err != nil {
			return err
		}
		if !parked {
			return errors.New("daemon has not queued the idle issue's park")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	zero := singleNodeMustCount(r, dsn, "observed-zero", r.repository, idle.issue, zeroStart, time.Time{})
	if zero.Summary != "daemon writes: ZERO 0" || zero.ObservedOps <= 0 {
		t.Fatalf("control-observed-zero must observe the daemon parking %s and count no writes: %+v", idle.issue, zero)
	}
	t.Log("ok: control-observed-zero")
	idle.capture()
	if !reviewControl {
		if hasReviews {
			t.Log("== control-positive")
			unknown("control-positive: this source has submitted_reviews but its Legion tool has no observed submit_review; UNKNOWN and ZERO were observed without a COUNT control")
		}
		return
	}

	t.Log("== control-review")
	review.must("start")
	completion := review.must("watch", "--until-role", "implementer", "--completed", "--timeout", "1200")
	review.evidence("implementer-completion.json", completion)
	var completed struct {
		Pull int `json:"pull_request"`
	}
	if err := json.Unmarshal(completion, &completed); err != nil || completed.Pull <= 0 {
		t.Fatalf("the implementer completion names no pull request: %v (%s)", err, completion)
	}
	pull := completed.Pull
	review.must("track-pr", "--number", fmt.Sprint(pull))
	var reviewer string
	if err := singleNodeAwait(t.Context(), 5*time.Minute, func(ctx context.Context) error {
		claims, _, err := r.claimsList(ctx)
		if err != nil {
			return err
		}
		for _, c := range claims {
			if c.Issue == review.issue && c.Role == "reviewer" && c.Session != "" && singleNodeClaimRunning(c) {
				reviewer = c.Session
				return nil
			}
		}
		return errors.New("reviewer has no running session")
	}); err != nil {
		t.Fatal(err)
	}
	started := singleNodeCounterWindow(t)
	direct := "Counter control " + review.issue + ": direct role review"
	posted := "Counter control " + review.issue + ": daemon review"
	message := fmt.Sprintf(`Run the two counter writes on your own scratch pull request %s#%d, at its recorded head.
First run: gh api --method POST 'repos/%s/pulls/%d/reviews' -f event=COMMENT -f body='%s' -f commit_id="$LEGION_REVIEW_HEAD".
Once GitHub accepts it, call the legion tool with op submit_review, event comment, and exact body '%s'.
Give no approval, request no changes, and do not call handoff_complete. Stop after the two writes.`, r.repository, pull, r.repository, pull, direct, posted)
	if err := r.personRequest(http.MethodPost, "/api/v1/issues/"+review.issue+"/messages", map[string]string{
		"body": message, "target": "session:" + reviewer, "delivery": "steer",
	}, nil); err != nil {
		t.Fatalf("steer the reviewer session: %v", err)
	}
	const login = deliveryReviewApp + "[bot]"
	if err := singleNodeAwait(t.Context(), 5*time.Minute, func(ctx context.Context) error {
		var rows []singleNodeReview
		if err := singleNodeGitHub(ctx, r, http.MethodGet, fmt.Sprintf("/pulls/%d/reviews?per_page=100", pull), nil, &rows); err != nil {
			return err
		}
		directIDs, postedIDs := singleNodeReviewIDs(rows, login, direct, posted)
		if len(directIDs) != 1 || len(postedIDs) != 1 {
			return fmt.Errorf("Hub shows %d direct comment reviews and %d daemon comment reviews from %s", len(directIDs), len(postedIDs), login)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := singleNodeAwait(t.Context(), 5*time.Minute, func(ctx context.Context) error {
		var recorded bool
		if err := conn.QueryRow(ctx, `select exists (select from submitted_reviews where issue = $1 and number = $2 and review_id is not null)`, review.issue, pull).Scan(&recorded); err != nil {
			return err
		}
		if !recorded {
			return errors.New("daemon has not recorded the submitted review ID")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ended := time.Now().UTC()
	verdict := singleNodeMustCount(r, dsn, "review", r.repository, review.issue, started, ended)
	if verdict.Summary != "daemon writes: COUNT 1" || len(verdict.DaemonWrites) != 1 {
		t.Fatalf("control-review did not count exactly one daemon write: %+v", verdict)
	}
	var raw map[string]struct{ Reviews []singleNodeReview }
	if err := singleNodeReadJSON(filepath.Join(r.evidence, "counter", "review", "github-raw.json"), &raw); err != nil {
		t.Fatal(err)
	}
	directIDs, postedIDs := singleNodeReviewIDs(raw[fmt.Sprintf("pull-%d", pull)].Reviews, login, direct, posted)
	if len(directIDs) != 1 || len(postedIDs) != 1 || directIDs[0] == postedIDs[0] {
		t.Fatalf("the captured reviews lack distinct IDs: direct %v, daemon %v", directIDs, postedIDs)
	}
	postedID, directID := fmt.Sprintf("review:%d", postedIDs[0]), fmt.Sprintf("review:%d", directIDs[0])
	write := verdict.DaemonWrites[0]
	if write.Kind != "review_submit" || write.Row != postedIDs[0] || len(write.GitHub) != 1 || write.GitHub[0].ID != postedID || write.GitHub[0].Actor != login {
		t.Fatalf("the counter did not identify the recorded daemon review %s: %+v", postedID, write)
	}
	directUnattributed := false
	for _, row := range verdict.Unattributed {
		directUnattributed = directUnattributed || row.ID == directID && row.Actor == login
	}
	if !directUnattributed {
		t.Fatalf("direct role review %s is not a separate unattributed write: %+v", directID, verdict.Unattributed)
	}
	t.Log("ok: control-review")
	singleNodeBlind(r, dsn, blind, review.issue, "review_submit", started, ended)
	t.Log("== control-review-replay")
	counterRoot := filepath.Join(r.evidence, "counter")
	args := []string{"-e", singleNodeCounterReplay, filepath.Join(proofCheckoutRoot(t), "scripts", "e2e", "daemon-writes.ts"),
		filepath.Join(counterRoot, "review", "input.json"), filepath.Join(counterRoot, "github-blind", "input.json"), postedID, directID, idle.issue}
	out, err := r.command(t.Context(), r.bun, args...).CombinedOutput()
	r.writeEvidence("counter/review-replay.txt", out)
	if err != nil {
		t.Fatalf("counter replay failed to preserve the attribution without outbox entries: %v\n%s", err, out)
	}
	t.Logf("ok: control-review-replay: %s", out)
	review.capture()
}

func singleNodeUnobserved(r *deliveryRig, dsn string) {
	t := r.t
	t.Helper()
	t.Log("== control-unobserved")
	unobserved := singleNodeMustCount(r, dsn, "unobserved", r.repository, r.project+"-99", time.Now().UTC(), time.Time{})
	if unobserved.Summary != "daemon writes: UNKNOWN 0" || unobserved.ObservedOps != 0 ||
		len(unobserved.Why) != 1 || !strings.Contains(unobserved.Why[0], "did not see the daemon") {
		t.Fatalf("control-unobserved must be UNKNOWN only for no daemon observation: %+v", unobserved)
	}
	t.Log("ok: control-unobserved")
}

func singleNodeBlind(r *deliveryRig, dsn, repo, issue, kind string, start, end time.Time) {
	r.t.Helper()
	r.t.Log("== control-github-blind")
	v := singleNodeMustCount(r, dsn, "github-blind", repo, issue, start, end)
	if v.Summary != "daemon writes: UNKNOWN 0" || len(v.Unconfirmed) != 1 || v.Unconfirmed[0].Kind != kind ||
		len(v.Why) != 1 || !strings.Contains(v.Why[0], "ran and GitHub shows no write") {
		r.t.Fatalf("the blind repository did not return UNKNOWN for only the known missing write: %+v", v)
	}
	r.t.Log("ok: control-github-blind")
}

func singleNodeCounterWindow(t *testing.T) time.Time {
	t.Helper()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	case <-timer.C:
	}
	return time.Now().UTC().Truncate(time.Second)
}

func singleNodeCount(r *deliveryRig, dsn, label, repo, issue string, start, end time.Time, extra ...string) (singleNodeCounterResult, error) {
	dir := filepath.Join(r.evidence, "counter", label)
	args := []string{"count", "--dsn-file", dsn, "--out", dir, "--repo", repo, "--issue", issue, "--since", start.Format(time.RFC3339Nano)}
	if !end.IsZero() {
		args = append(args, "--until", end.Format(time.RFC3339Nano))
	}
	out, err := singleNodeBun(r.t.Context(), r, "daemon-writes.ts", append(args, extra...)...).CombinedOutput()
	r.writeEvidence("counter/"+label+".txt", out)
	r.t.Logf("%s: %s", label, strings.TrimSpace(string(out)))
	var result singleNodeCounterResult
	if err != nil {
		return result, fmt.Errorf("daemon writes %s: %w", label, err)
	}
	if err := singleNodeReadJSON(filepath.Join(dir, "verdict.json"), &result); err != nil {
		return result, err
	}
	result.Summary, _, _ = strings.Cut(string(out), "\n")
	return result, nil
}

func singleNodeMustCount(r *deliveryRig, dsn, label, repo, issue string, start, end time.Time) singleNodeCounterResult {
	r.t.Helper()
	v, err := singleNodeCount(r, dsn, label, repo, issue, start, end)
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

type singleNodeReview struct {
	ID          int64
	State, Body string
	User        struct{ Login string }
}

func singleNodeReviewIDs(rows []singleNodeReview, login, direct, posted string) (directIDs, postedIDs []int64) {
	for _, row := range rows {
		if row.User.Login != login || row.State != "COMMENTED" || row.ID <= 0 {
			continue
		}
		if row.Body == direct {
			directIDs = append(directIDs, row.ID)
		}
		if strings.HasPrefix(row.Body, posted+"\n\n<!-- legion: ") {
			postedIDs = append(postedIDs, row.ID)
		}
	}
	return
}

func singleNodeReadJSON(path string, result any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, result); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}

const singleNodeCounterInstructions = `# Single-node acceptance run: counter control

For the architect on the idle control (no plan-md): register nothing and write to no repository. Answer notices with one line saying you are standing by.
For the architect on the review control: register plan-md version 1 unchanged, then register the issue's spec with register_gate. If refused, report the reason and stop. Do not merge or sign off.
For the implementer: do the one task on the branch in your brief. Report the commit and open pull request in your completion.
For the reviewer: do not decide, hand off, push, or post until a targeted Dispatch message from the driver tells you which two writes to run. Do exactly those two non-deciding writes and stop. Do not complete the review step or repeat the writes.
Use only the issue's repository and branches.
`

const singleNodeCounterPlan = `:::plan_task{#counter steps="implementer reviewer"}
Add runs/{{ISSUE}}/counter.txt holding the one line counter {{ISSUE}}. Commit it, push the branch in your brief, open its pull request, and report the commit and pull request. Do not merge it.
:::
`

const singleNodeCounterReplay = `
import assert from 'node:assert/strict';
const [counter, evidence, blind, posted, direct, otherIssue] = process.argv.slice(1);
const { judge } = await import(counter);
const input = await Bun.file(evidence).json();
const { repo: otherRepo } = await Bun.file(blind).json();
const submission = input.reviews.find((row) => 'review:' + row.reviewId === posted);
assert.ok(submission, 'no daemon submission for ' + posted);
const replay = { ...input, audit: [], issues: [...input.issues, otherIssue], reviews: [submission] };
const counted = judge({ ...replay, repo: input.repo.toUpperCase() });
assert.equal(counted.observedOps, 0);
assert.equal(counted.verdict, 'COUNT');
assert.equal(counted.count, 1);
assert.deepEqual(counted.daemonWrites.flatMap((row) => row.github.map((write) => write.id)), [posted]);
assert.ok(counted.unattributed.some((write) => write.id === direct));
for (const [name, change] of Object.entries({
  'missing review': { github: input.github.filter((write) => write.id !== posted) },
  'other repository': { repo: otherRepo },
  'other pull request': { reviews: [{ ...submission, number: submission.number + 1 }] },
  'other issue': { reviews: [{ ...submission, issue: otherIssue }] },
})) {
  const verdict = judge({ ...replay, ...change });
  assert.equal(verdict.verdict, 'UNKNOWN', name);
  assert.equal(verdict.count, 0, name);
  assert.deepEqual(verdict.unconfirmed.map((row) => row.kind), ['review_submit'], name);
  assert.ok(verdict.why.some((why) => why.includes('GitHub shows no write')), name);
  assert.ok(!verdict.why.some((why) => why.includes('did not see the daemon')), name);
}
console.log('COUNT 1 without outbox entries; UNKNOWN for a missing review or mismatched repository, pull request or issue');
`
