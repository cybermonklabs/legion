package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A run, full or --statuses-only, starts only more than 10 minutes after the CI lane's latest
// activation by the database's clock: before any activation, while the lane
// is suspended, and within 10 minutes of an activation it exits 2, names why and reads nothing; 11
// minutes after the activation it runs.
func TestTheBackfillStartsOnlyMoreThanTenMinutesAfterTheActivation(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.github.installation("acme", 7, 15000)
	rig.openPR(1, backfillSHA(1))
	refused := func(when, want string) {
		t.Helper()
		for _, args := range [][]string{nil, {"--statuses-only"}} {
			code, out := rig.run(args...)
			if code != 2 || !strings.Contains(out, want) {
				t.Errorf("%s, `ci-backfill %s` exited %d, want 2 naming %q:\n%s", when, strings.Join(args, " "), code, want, out)
			}
		}
		if requests := rig.github.seen(); len(requests) != 0 {
			t.Errorf("%s, the refused runs sent %d requests to GitHub, want none", when, len(requests))
		}
	}
	rig.exec(`delete from ci_lane_controls`)
	refused("before any activation", "no activation of the CI lane is recorded")
	rig.exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (1, 'activate', 'a1', 'd1', clock_timestamp() - interval '1 hour', 0, 1, 'lane-control:1:a1', '{}'),
			(2, 'suspend', 's2', 'd2', clock_timestamp() - interval '30 minutes', 0, 2, 'lane-control:2:s2', '{}')`)
	refused("while the lane is suspended", "the CI lane is suspended")
	rig.exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (3, 'activate', 'a3', 'd3', clock_timestamp() - interval '9 minutes', 0, 3, 'lane-control:3:a3', '{}')`)
	refused("9 minutes after the activation", "a run starts more than 10m0s after the activation")
	rig.exec(`update ci_lane_controls set recorded_at = clock_timestamp() - interval '11 minutes' where generation = 3`)
	if code, out := rig.run(); code == 2 {
		t.Errorf("11 minutes after the activation the run exited 2:\n%s", out)
	}
}

func (r *backfillRig) storeReceipt(sha string) {
	r.t.Helper()
	body := map[string]any{
		"id": 1, "sha": sha, "context": "ci/receipt", "state": "success",
		"repository": map[string]any{"id": 1, "name": "widgets", "full_name": backfillRepo, "owner": map[string]any{"login": "acme"}},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	delivery := "receipt-" + sha
	input := contracts.GithubEnvelopeInput{Event: "status", Delivery: delivery, Body: body, EventID: delivery, TraceID: delivery}
	copied, carried := contracts.GithubCICopy(input, raw)
	if !carried {
		r.t.Fatalf("the status at %s has no copy on the CI lane", sha)
	}
	copied.Topic = contracts.GitHubCICopyReferenceStreamSubject(copied.Topic)
	copies, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		r.t.Fatal(err)
	}
	receipt, err := contracts.GitHubCIReceiptForCopy(input, copies.State.LastSeq+1, bus.StreamEpoch(copies.Created))
	if err != nil {
		r.t.Fatal(err)
	}
	receipt = contracts.GitHubCIReceiptForDispatch(copied, receipt)
	data, err := json.Marshal(receipt)
	if err != nil {
		r.t.Fatal(err)
	}
	ack, err := r.js.Publish(receipt.Topic, data)
	if err != nil || ack.Stream != cievidence.ReceiptsStream {
		r.t.Fatalf("publish the receipt of %s on %s: ack=%+v, err=%v", delivery, cievidence.ReceiptsStream, ack, err)
	}
	r.awaitCIAck(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, ack.Sequence)
	testwait.Until(r.t, "the receipt intake's position to reach the stored receipt", func() (int64, bool) {
		var applied int64
		err := r.db.Pool.QueryRow(context.Background(), `select last_applied_seq from ci_event_positions where durable = $1 and worker = 0`,
			cievidence.ReceiptsDurable).Scan(&applied)
		return applied, err == nil && applied >= int64(ack.Sequence)
	})
}

func (r *backfillRig) proveReceiptCoverage() {
	r.t.Helper()
	// An activation the rig inserted directly (activateLongAgo) has no published_at, which
	// 20270101091000 added with no default; it counts as published when it was recorded.
	r.exec(`update ci_lane_controls set published_at = recorded_at where published_at is null`)
	r.exec(`update schema_migrations set applied_at = least(applied_at,
			coalesce((select min(published_at) from ci_lane_controls), applied_at)) - interval '1 hour'
		where version = 20270101091000`)
	r.storeReceipt(backfillSHA(999))
}

func TestOnlyAFullBackfillOfTheCurrentActivationPermitsCIServing(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.proveReceiptCoverage()
	rig.suspend(2, "cutover-prepare")
	rig.activate(3, "cutover-tested")
	activation := rig.moveLaneControl(3, time.Hour)
	serve := func(generation int, want int) {
		t.Helper()
		var out bytes.Buffer
		code := runCILane(t.Context(), []string{"serve", "--generation", strconv.Itoa(generation)}, envGetter(rig.env), nil, &out, &out, ciLaneHooks{}, rig.natsLog)
		if code != want || (code != 0 && !strings.Contains(out.String(), "backfill") && !strings.Contains(out.String(), "activation")) {
			t.Errorf("ci-lane serve generation %d exited %d, want %d with a reason for refusal:\n%s", generation, code, want, out.String())
		}
	}
	run := func(args ...string) {
		t.Helper()
		if code, out := rig.run(args...); code != 0 {
			t.Fatalf("ci-backfill %v exited %d: %s", args, code, out)
		}
	}
	run()
	serve(3, 2)

	rig.github.installation("acme", 7, 15000)
	head := backfillSHA(1)
	rig.openPR(1, head)
	rig.storeRunAt(head, 101, 11, "build", activation.Add(10*time.Minute))
	if !rig.whole(head) {
		t.Fatal("fixture must contain one whole open head, not empty backfill scope")
	}
	run("--statuses-only")
	serve(3, 2)
	run()
	rig.exec(`update ci_event_positions set copy_first_at = null where durable = $1 and worker = 0`, cievidence.ReceiptsDurable)
	serve(3, 0)

	rig.suspend(4, "cutover-suspended")
	rig.activate(5, "cutover-new-generation")
	serve(3, 2)
	serve(5, 2)
}

// ci-lane serve switches to event evidence only once a lane gap under the activation can clear
// (cievents.SetServing): after the activation's full backfill it refuses, naming why, an activation
// published within 5 minutes of the migration that stores receipts before copies, a ledger of
// committed receipts that starts at or after the first receipt the stream retains, a receipt
// durable whose floor passed a receipt the intake never committed, and an activation under which a
// listener stored a copy before its receipt; with each of them proved it serves.
// TestTheReceiptLedgerRefusesUntilItCanProveCoverage holds the rest of the ledger's rule.
// Mutants: the migration's margin not read (the first serve exits 0; fails); the ledger's start not
// read (fails); the unproved floor not read (fails); the copy-first receipt not read (fails).
func TestCIServeWaitsForAReceiptLedgerThatCanProveCoverage(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.suspend(2, "serve-prepare")
	rig.activate(3, "serve-activation")
	activation := rig.moveLaneControl(3, time.Hour)
	rig.github.installation("acme", 7, 15000)
	head := backfillSHA(1)
	rig.openPR(1, head)
	rig.storeRunAt(head, 101, 11, "build", activation.Add(10*time.Minute))
	if code, out := rig.run(); code != 0 {
		t.Fatalf("the full backfill exited %d:\n%s", code, out)
	}
	serve := func(when, refusal string) {
		t.Helper()
		var out bytes.Buffer
		code := runCILane(t.Context(), []string{"serve", "--generation", "3"}, envGetter(rig.env), nil, &out, &out, ciLaneHooks{}, rig.natsLog)
		switch {
		case refusal == "" && code != 0:
			t.Errorf("%s, ci-lane serve exited %d, want 0:\n%s", when, code, out.String())
		case refusal != "" && (code != 2 || !strings.Contains(out.String(), refusal)):
			t.Errorf("%s, ci-lane serve exited %d, want 2 naming %q:\n%s", when, code, refusal, out.String())
		}
	}
	serving := func() bool {
		t.Helper()
		var on bool
		if err := rig.db.Pool.QueryRow(context.Background(), `select serving from ci_lane_serving`).Scan(&on); err != nil {
			t.Fatal(err)
		}
		return on
	}
	// The test database comes from a shared template, whose migrations ran at a time of their own, so
	// the migration is placed one minute before the activation's publication.
	rig.exec(`update schema_migrations set applied_at = (select published_at from ci_lane_controls where generation = 3) - interval '1 minute'
		where version = 20270101091000`)
	serve("with the activation published just after the migration", "more than 5 minutes after the migration")
	rig.exec(`update schema_migrations set applied_at = applied_at - interval '1 hour' where version = 20270101091000`)
	serve("without any stored receipt", "UNKNOWN: ENVOY_CI_RECEIPTS retains no receipt")
	if serving() {
		t.Fatal("an empty receipt stream selected event evidence")
	}
	rig.storeReceipt(backfillSHA(999))
	rig.exec(`update ci_event_positions set copy_first_at = null where durable = $1 and worker = 0`, cievidence.ReceiptsDurable)
	receipts := func(set string) {
		t.Helper()
		rig.exec(`update ci_event_positions set `+set+` where durable = $1 and worker = 0`, cievidence.ReceiptsDurable)
	}
	receipts(`ledger_from = 1`)
	serve("with the ledger of committed receipts starting at the first receipt retained", "the ledger of committed receipts starts at sequence 1")
	receipts(`ledger_from = 0, ack_unproved_at = clock_timestamp()`)
	serve("with the receipt durable's floor past an uncommitted receipt", "passed a receipt the intake never committed")
	receipts(`ack_unproved_at = null`)
	rig.exec(`update ci_event_positions set copy_first_at = clock_timestamp() where durable = $1 and worker = 0`, cievidence.ReceiptsDurable)
	serve("with a copy-first receipt under the activation", "stores copies before their receipts")
	if serving() {
		t.Fatal("a refused serve selected event evidence")
	}
	rig.exec(`update ci_event_positions set copy_first_at = null where durable = $1 and worker = 0`, cievidence.ReceiptsDurable)
	serve("with every proof", "")
	if !serving() {
		t.Error("the served activation does not select event evidence")
	}
	var legacy bytes.Buffer
	if code := runCILane(t.Context(), []string{"legacy"}, envGetter(rig.env), nil, &legacy, &legacy, ciLaneHooks{}, rig.natsLog); code != 0 {
		t.Fatalf("roll back to legacy: exit %d\n%s", code, legacy.String())
	}
	rejected := contracts.Envelope{
		Source: "envoy", SourceEventID: "refused-receipt",
		Topic: cievidence.ReceiptsSubjectPrefix + "acme.widgets.status.success", Payload: `{}`,
	}
	data, err := json.Marshal(rejected)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := rig.js.Publish(rejected.Topic, data)
	if err != nil || ack.Stream != cievidence.ReceiptsStream {
		t.Fatalf("publish the malformed receipt: ack=%+v, err=%v", ack, err)
	}
	rig.awaitCIAck(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, ack.Sequence)
	testwait.Until(t, "the receipt intake to record the acknowledgement", func() (int64, bool) {
		var applied int64
		err := rig.db.Pool.QueryRow(t.Context(), `select last_applied_seq from ci_event_positions where durable = $1 and worker = 0`,
			cievidence.ReceiptsDurable).Scan(&applied)
		return applied, err == nil && applied >= int64(ack.Sequence)
	})
	serve("after the intake acknowledged a refused receipt", "passed a receipt the intake never committed")
	if serving() {
		t.Error("an acknowledged but refused receipt selected event evidence")
	}
}

func TestTheFullRunPermitsServingOnceTheOpenHeadsAreRead(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.activatedElevenMinutesAgo()
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	open, owed, newer, older, former, gone := backfillSHA(1), backfillSHA(2), backfillSHA(3), backfillSHA(4), backfillSHA(5), backfillSHA(6)
	missing, refused, earlier, linked, long := backfillSHA(7), backfillSHA(8), backfillSHA(9), backfillSHA(10), backfillSHA(11)
	rig.openIssues(3)
	rig.openPR(1, open)
	rig.formerHead(1, former)
	rig.mergedPR(2, older, backfillStart.Add(-48*time.Hour))
	rig.mergedPR(3, newer, backfillStart.Add(-24*time.Hour))
	rig.mergedPR(4, owed, backfillStart.Add(-72*time.Hour))
	rig.mergedPR(8, earlier, backfillStart.Add(-96*time.Hour))
	rig.exec(`update pull_request_heads set issue_key = 'ACME-1' where number in (4, 8)`)
	rig.mergedPR(9, linked, backfillStart.Add(-100*time.Hour))
	rig.exec(`update pull_request_heads set repo = 'acme/gadgets' where number = 9`)
	rig.exec(`insert into issue_external_links (issue_key, url, kind) values ('ACME-2', 'https://github.com/acme/gadgets/pull/9', 'pull_request')`)
	rig.mergedPR(10, long, backfillStart.Add(-41*24*time.Hour))
	rig.exec(`update pull_request_heads set issue_key = 'ACME-3' where number = 10`)
	rig.mergedPR(5, gone, backfillStart.Add(-72*time.Hour))
	rig.exec(`update pull_request_heads set repo = 'gone/tools' where number = 5`)
	rig.openPR(6, missing)
	rig.github.head(missing, &fakeHead{refusal: "No commit found for SHA: " + missing})
	rig.github.head(open, &fakeHead{runs: []map[string]any{fakeCheckRun(101, 11, open, "build", "completed", "success")},
		suites: []map[string]any{fakeCheckSuite(11, open, 1)}, workflowRuns: []map[string]any{fakeWorkflowRun(901, 11, open)}})
	rig.github.onRequest = func(request backfillRequest) {
		var recorded, applied bool
		for _, needed := range []string{owed, linked, long} {
			if strings.Contains(request.path, needed) {
				if err := rig.db.Pool.QueryRow(context.Background(), `select backfill_completed_at is not null from ci_lane_controls`).Scan(&recorded); err != nil || recorded {
					t.Errorf("when the run asked for %s, which an open issue needs, the full backfill was recorded: %t (%v)", needed, recorded, err)
				}
			}
		}
		if !strings.Contains(request.path, earlier) {
			return
		}
		if err := testwait.InHelper(t.Name(), "the full backfill to be recorded before the first merged commit that no open issue needs is answered", func() bool {
			if err := rig.db.Pool.QueryRow(context.Background(), `select backfill_completed_at is not null,
					exists (select 1 from ci_check_runs where head_sha = $1) from ci_lane_controls`, open).Scan(&recorded, &applied); err != nil {
				t.Errorf("read whether the full backfill is recorded: %v", err)
				return true
			}
			return recorded
		}); err != nil {
			t.Error(err)
		}
		if recorded && !applied {
			t.Error("the full backfill was recorded before the open head's answer was applied")
		}
	}

	code, out := rig.run()

	if code != 0 {
		t.Errorf("the backfill exited %d, want 0", code)
	}
	var order []string
	for _, request := range tokenCalls(rig.github.seen(), "acme") {
		for _, sha := range []string{open, owed, linked, long, earlier, newer, older, former} {
			if strings.Contains(request.path+request.query, sha) && !slices.Contains(order, sha) {
				order = append(order, sha)
			}
		}
	}
	if want := []string{open, owed, linked, long, earlier, newer, older, former}; !slices.Equal(order, want) {
		t.Errorf("the run asked GitHub in the order %v, want %v", order, want)
	}
	for _, want := range []string{
		"ci-backfill: GitHub answers not found: gone/tools " + gone, "ci-backfill: GitHub answers not found: acme/widgets " + missing,
		"ci-backfill: open heads: 2 read, 1 not whole, 0 with a suite running now",
		"ci-backfill: needed by open issues: 3 merged commits, 0 not whole, 0 with a suite running now",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the run did not write %q", want)
		}
	}
	rig.proveReceiptCoverage()
	rig.exec(`update ci_event_positions set copy_first_at = null where durable = $1 and worker = 0`, cievidence.ReceiptsDurable)
	var served bytes.Buffer
	if code := runCILane(t.Context(), []string{"serve", "--generation", "1"}, envGetter(rig.env), nil, &served, &served, ciLaneHooks{}, nil); code != 0 {
		t.Errorf("ci-lane serve exited %d after the run, want 0:\n%s", code, served.String())
	}
	var status bytes.Buffer
	if code := runCILane(t.Context(), []string{"status"}, envGetter(rig.env), nil, &status, &status, ciLaneHooks{}, nil); code != 0 ||
		!strings.Contains(status.String(), "\nci-lane: serving stored CI evidence from activation 1\nci-lane: active since generation 1\n") {
		t.Errorf("ci-lane status exited %d after serve, want 0 and the stored evidence of activation 1:\n%s", code, status.String())
	}

	rig.github.onRequest = nil
	rig.openPR(7, refused)
	rig.github.head(refused, &fakeHead{refusal: "Validation Failed"})
	code, again := rig.run()
	if code != 1 || strings.Contains(again, "ci-backfill: complete:") ||
		!strings.Contains(again, "ci-backfill: not complete: 1 heads of open pull requests were not read, 0 merged commits that open issues need were not read") {
		t.Errorf("with a head that GitHub refuses for another reason the run exited %d, want 1 and no full backfill:\n%s", code, again)
	}
	if t.Failed() {
		t.Logf("the backfill wrote:\n%s", out)
	}
}

// Production starts its full backfill right after the activation, so nothing that a commit's record
// holds yet proves it whole.
func (r *backfillRig) activatedElevenMinutesAgo() {
	r.t.Helper()
	r.exec(`update ci_lane_controls set recorded_at = clock_timestamp() - interval '11 minutes'`)
}

func (r *backfillRig) openIssues(n int) {
	r.t.Helper()
	r.exec(`insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice')`)
	r.exec(`insert into issues (key, project_key, number, title, created_by, rank)
		select 'ACME-' || n, 'ACME', n, 'Not done', '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1, $1::int) n`, n)
}

// GitHub's list of a commit's workflow runs gives a run that was started again at its newest attempt
// alone. With that list alone the suite stays short and its first attempt missing, so a job that failed
// and then passed would prove nothing for good.
func TestARunThatWasStartedAgainIsReadWhole(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.activatedElevenMinutesAgo()
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	sha := backfillSHA(1)
	rig.openPR(1, sha)
	rig.github.head(sha, startedAgainHead(sha))

	code, out := rig.run()

	if head := rig.record(sha); code != 0 || !head.Whole() {
		t.Errorf("the backfill exited %d, and the head's gaps are %+v, want 0 and none:\n%s", code, head.Missing, out)
	}
	answers, _ := checkkit.CiSelect(rig.record(sha), cievents.DispatchChecks{}, cichecks.Map{}, []string{"build"}, true,
		delivery.NewestHead{Repo: backfillRepo, Number: 1, HeadSHA: sha})
	if got := answers["build"]; got.Conclusion != "success" {
		t.Errorf("build, which failed and then passed, reads %+v, want success", got)
	}
}

// startedAgainHead is a commit whose one run failed at its first attempt and passed at its second.
func startedAgainHead(sha string) *fakeHead {
	failed := fakeCheckRun(101, 11, sha, "build", "completed", "failure")
	passed := fakeCheckRun(102, 11, sha, "build", "completed", "success")
	passed["started_at"], passed["completed_at"] = "2026-12-19T09:30:00Z", "2026-12-19T09:40:00Z"
	first, newest := fakeWorkflowRun(901, 11, sha), fakeWorkflowRun(901, 11, sha)
	first["conclusion"] = "failure"
	newest["run_attempt"], newest["run_started_at"], newest["updated_at"] = 2, "2026-12-19T09:29:00Z", "2026-12-19T09:41:00Z"
	suite := fakeCheckSuite(11, sha, 1)
	suite["updated_at"] = newest["updated_at"]
	return &fakeHead{
		runs: []map[string]any{passed, failed}, suites: []map[string]any{suite}, workflowRuns: []map[string]any{newest},
		earlierAttempts: []map[string]any{first}, newestRuns: map[int64][]map[string]any{11: {passed}},
	}
}

func TestARefusedReadOfAnEarlierAttemptLeavesTheFullRunIncomplete(t *testing.T) {
	for what, refuse := range map[string]func(*fakeHead){
		"the attempt":             func(head *fakeHead) { head.attemptStatus = http.StatusBadGateway },
		"the suite's newest runs": func(head *fakeHead) { head.suiteStatus = http.StatusBadGateway },
	} {
		t.Run(what, func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			rig.activatedElevenMinutesAgo()
			rig.startIntake()
			rig.github.installation("acme", 7, 15000)
			sha, head := backfillSHA(1), startedAgainHead(backfillSHA(1))
			refuse(head)
			rig.github.head(sha, head)
			rig.openIssues(1)
			rig.mergedPR(1, sha, backfillStart.Add(-72*time.Hour))
			rig.exec(`update pull_request_heads set issue_key = 'ACME-1' where number = 1`)

			code, out := rig.run()

			if code != 1 || !strings.Contains(out, "ci-backfill: not complete: 0 heads of open pull requests were not read, 1 merged commits that open issues need were not read") {
				t.Errorf("the run exited %d, want 1 and the commit named as not read:\n%s", code, out)
			}
			if covered := lastLine(t, out).covered; covered != 0 {
				t.Errorf("the run covered %d commits, want none", covered)
			}
			var served bytes.Buffer
			if code := runCILane(t.Context(), []string{"serve", "--generation", "1"}, envGetter(rig.env), nil, &served, &served, ciLaneHooks{}, nil); code != 2 {
				t.Errorf("ci-lane serve exited %d after the run, want 2:\n%s", code, served.String())
			}
		})
	}
}

func TestAFullRunMakesACommitWholeWhoseRecordWasEmpty(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.activatedElevenMinutesAgo()
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	sha := backfillSHA(1)
	rig.openPR(1, sha)
	rig.github.head(sha, &fakeHead{
		runs: []map[string]any{fakeCheckRun(101, 11, sha, "build", "completed", "success")}, suites: []map[string]any{fakeCheckSuite(11, sha, 1)},
		workflowRuns: []map[string]any{fakeWorkflowRun(901, 11, sha)}, statuses: []map[string]any{fakeStatus(13, "ci/a", "success", 1, "legion-bot[bot]", 77)},
	})

	code, out := rig.run()

	if head := rig.record(sha); code != 0 || !head.Whole() {
		t.Errorf("the backfill exited %d, and the head's gaps are %+v, want 0 and none:\n%s", code, head.Missing, out)
	}
}

func TestTheRunNamesEachIssueWhoseCommitIsNotWhole(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.activatedElevenMinutesAgo()
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	gone, short, running := backfillSHA(1), backfillSHA(2), backfillSHA(3)
	rig.openIssues(3)
	for number, sha := range map[int]string{1: gone, 2: short, 3: running} {
		rig.mergedPR(number, sha, backfillStart.Add(-time.Duration(number)*time.Hour))
		rig.exec(`update pull_request_heads set issue_key = 'ACME-' || number where number = $1`, number)
	}
	rig.exec(`update pull_request_heads set repo = 'gone/tools' where number = 1`)
	run := func(id, suite int64, sha string) []map[string]any {
		return []map[string]any{fakeCheckRun(id, suite, sha, "build", "completed", "success")}
	}
	rig.github.head(short, &fakeHead{runs: run(201, 21, short), suites: []map[string]any{fakeCheckSuite(21, short, 2)},
		workflowRuns: []map[string]any{fakeWorkflowRun(902, 21, short)}})
	suite, goesOn := fakeCheckSuite(31, running, 1), fakeWorkflowRun(903, 31, running)
	for _, object := range []map[string]any{suite, goesOn} {
		object["status"], object["conclusion"] = "in_progress", nil
	}
	rig.github.head(running, &fakeHead{runs: run(301, 31, running), suites: []map[string]any{suite}, workflowRuns: []map[string]any{goesOn}})

	code, out := rig.run()

	for _, want := range []string{
		"ci-backfill: complete: every head of an open pull request is read",
		"ci-backfill: needed by open issues: 3 merged commits, 2 not whole, 1 with a suite running now",
		"ci-backfill: head still not whole: gone/tools " + gone + ": GitHub answers not found (needed by ACME-1)",
		"ci-backfill: head still not whole: acme/widgets " + short + ": suite_short at check suite 21 (needed by ACME-2)",
	} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("the run exited %d, want 0 and the line %q:\n%s", code, want, out)
		}
	}
}

func TestOneCommitIsReadByHand(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.activatedElevenMinutesAgo()
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	named, open, long := backfillSHA(1), backfillSHA(2), fmt.Sprintf("%064x", 3)
	rig.mergedPR(1, named, backfillStart.Add(-41*24*time.Hour))
	rig.mergedPR(3, long, backfillStart.Add(-41*24*time.Hour))
	rig.openPR(2, open)
	for sha, id := range map[string]int64{named: 101, open: 201, long: 301} {
		rig.github.head(sha, &fakeHead{runs: []map[string]any{fakeCheckRun(id, id, sha, "build", "completed", "success")},
			suites: []map[string]any{fakeCheckSuite(id, sha, 1)}, workflowRuns: []map[string]any{fakeWorkflowRun(id, id, sha)}})
	}

	for _, sha := range []string{named, long} {
		code, out := rig.run("--head", backfillRepo+"@"+sha)
		if code != 0 || !rig.whole(sha) || strings.Contains(out, "ci-backfill: complete:") {
			t.Errorf("the run for %s exited %d and the commit reads whole %t, want 0, true and no full backfill:\n%s", sha, code, rig.whole(sha), out)
		}
	}
	if requests := headRequests(rig.github.seen(), open); len(requests) != 0 {
		t.Errorf("the run with --head also asked for the head of an open pull request: %v", requests)
	}
	var served bytes.Buffer
	if code := runCILane(t.Context(), []string{"serve", "--generation", "1"}, envGetter(rig.env), nil, &served, &served, ciLaneHooks{}, nil); code != 2 {
		t.Errorf("ci-lane serve exited %d after a run with --head, want 2:\n%s", code, served.String())
	}
	for _, args := range [][]string{{"--head", ""}, {"--head", named}, {"--head", backfillRepo + "@abc"}, {"--head", backfillRepo + "@" + named + "0"}, {"--head", backfillRepo + "@" + named, "--statuses-only"}, {"--needed", "--statuses-only"}} {
		if code, out := rig.run(args...); code != 2 || !strings.Contains(out, "OWNER/REPO@SHA") {
			t.Errorf("ci-backfill %v exited %d, want 2 with the form it takes:\n%s", args, code, out)
		}
	}
}
