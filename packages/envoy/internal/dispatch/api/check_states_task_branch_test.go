package api

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCheckStatesFollowATaskBranchWithoutAPullRequest(t *testing.T) {
	const jobPage = "https://github.com/acme/widgets/actions/runs/71/job/92"
	r := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
	r.runIntake(t)
	// The intake's durable starts at new deliveries. Its initial ack floor
	// can advance past an event sent before the subscription was installed.
	testwait.Until(t, "the GitHub delivery consumer is bound", func() (bool, bool) {
		info, err := r.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return true, err == nil && info.PushBound
	})
	branch := "legion/" + r.issue + ".implementation"
	now := time.Now().UTC()
	push := func(id, before, head string, at time.Time) {
		t.Helper()
		items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "push", Delivery: id, EventID: id,
			TraceID: id, Body: map[string]any{"ref": "refs/heads/" + branch, "before": before, "after": head,
				"repository": map[string]any{"name": ciSettlementName, "full_name": ciJobRepository,
					"owner": map[string]any{"login": ciSettlementOwner}, "pushed_at": at.Format(time.RFC3339)}}}, "@legion")
		if len(items) != 1 {
			t.Fatalf("GitHub push normalizes to %d events, want one", len(items))
		}
		ack, err := r.publisher.PublishAckWithin(testwait.Context(t), items[0])
		if err != nil {
			t.Fatalf("publish branch push: %v", err)
		}
		r.awaitAcked(t, ack.Sequence, "Dispatch acknowledges the task branch push")
	}
	checkRun := func(head string, id int, conclusion string) {
		t.Helper()
		body := map[string]any{"action": "completed", "repository": map[string]any{"name": ciSettlementName,
			"owner": map[string]any{"login": ciSettlementOwner}},
			"check_run": map[string]any{"id": strconv.Itoa(id), "name": checkStatesJob, "status": "completed",
				"conclusion": conclusion, "completed_at": ciRunCompletedAt, "head_sha": head, "pull_requests": []any{},
				"html_url":    jobPage,
				"check_suite": map[string]any{"id": "9001", "head_branch": branch}}}
		observations := contracts.GithubCIObservations("check_run", body, "")
		if len(observations) != 1 || observations[0].Number != contracts.BranchCIRecord {
			t.Fatalf("the task branch's check run produced %+v, want exactly one branch CI record", observations)
		}
		for _, observation := range observations {
			if err := r.ci.store.Record(testwait.Context(t), observation); err != nil {
				t.Fatalf("keep the job at %s: %v", observation.SHA, err)
			}
		}
	}
	push("task-head-one", "", eachHeadH1, now)
	if heads, err := delivery.TaskCIHeads(t.Context(), r.database.Pool, r.issue); err != nil ||
		len(heads) != 1 || heads[0].SHA != eachHeadH1 || heads[0].Branch != branch {
		t.Fatalf("the acknowledged push left branch heads %+v (error: %v)", heads, err)
	}
	checkRun(eachHeadH1, 701, "failure")
	want := func(head, answer, ciCase string) {
		t.Helper()
		got, ok := computedState(t, r.settler, r.issue, ciJobRepository, head, "k3")
		if !ok || got.state != answer || got.ciCase != ciCase {
			t.Fatalf("check at task branch head %s = %+v, found %t; want %s/%s", head, got, ok, answer, ciCase)
		}
	}
	want(eachHeadH1, "no", "failure")
	published := settleOwed(t, r.checkStatesRig)
	if !slices.ContainsFunc(published, func(e checkStatesEvent) bool {
		return e.Payload.Head == eachHeadH1 && e.check() == "k3" && e.state() == "no"
	}) {
		t.Fatalf("the failed branch job published no check.state_changed event: %v", eventLines(published))
	}
	reader, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: r.database, ciRecords: r.ci.reader})
	results := readResultsAt(t, reader, r.issue, eachHeadH1)
	check := checkOf(t, results, "k3")
	if check.CI == nil || check.CI.Run != checkStatesJob || check.CI.Commit != eachHeadH1 || check.CI.State != "fail" {
		t.Fatalf("read the branch job at %s: %+v", eachHeadH1, check.CI)
	}
	if check.CI.URL != jobPage {
		t.Fatalf("job page at %s = %q, want %q", eachHeadH1, check.CI.URL, jobPage)
	}
	if result := resultRead(t, results, "k3", "ci-run:701"); !strings.Contains(result.Observed, jobPage) {
		t.Fatalf("the derived branch result omits the job page: %+v", result)
	}
	checkRun(eachHeadH1, 702, "success")
	r.awaitDueMark(t, r.issue)
	want(eachHeadH1, "yes", "success")
	push("task-head-two", eachHeadH1, eachHeadH2, now.Add(time.Second))
	push("older-delivery", "", eachHeadH1, now)
	checkRun(eachHeadH2, 703, "failure")
	want(eachHeadH2, "no", "failure")
	if old, ok := computedState(t, r.settler, r.issue, ciJobRepository, eachHeadH1, "k3"); ok {
		t.Fatalf("the task branch's former head still selects a fresh check: %+v", old)
	}
	push("delete-branch", eachHeadH2, strings.Repeat("0", len(eachHeadH2)), now.Add(2*time.Second))
	push("replay-after-deletion", eachHeadH1, eachHeadH2, now.Add(time.Second))
	if deleted, ok := computedState(t, r.settler, r.issue, ciJobRepository, eachHeadH2, "k3"); ok {
		t.Fatalf("replaying a push brought back a deleted branch: %+v", deleted)
	}
}
