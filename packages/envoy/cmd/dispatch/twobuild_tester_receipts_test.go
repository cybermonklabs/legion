//go:build testerreceiptupgrade && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/webhooktest"
)

const (
	testerReceiptPreview = "1b35ef761d5b4e0cefc4d55b3bbbae9b18baecf8"
	testerReceiptMain    = "378f70814524dc307c79d453b6d9f8e5797b6242"
	testerReceiptLaunch  = apitest.TaskWorkflowHead
	testerReceiptFirst   = apitest.LifecycleNextHead
	testerReceiptLater   = "2222222222222222222222222222222222222222"
	testerReceiptUnknown = "3333333333333333333333333333333333333333"
	testerReceiptRepo    = apitest.SettlementRepo
	testerReceiptAlias   = "acme/widgets-upgrade-renamed"
	testerReceiptCheck   = "upgrade-proof"
	testerReceiptWorker  = "session-upgrade-tester"
	testerReceiptOwner   = "session-upgrade-architect"
)

type receiptUpgradeCase struct {
	name                                 string
	missing, multiple, unproved, settled bool
	preColumn, formerFallback, apply     bool
}

func TestWaitingTesterReceiptsAcrossBuilds(t *testing.T) {
	t.Parallel()
	selected := os.Getenv("DISPATCH_TESTER_RECEIPT_CASE")
	found := false
	for _, writer := range []struct {
		name, variable, pin string
		missing             []receiptUpgradeCase
	}{
		{"preview", "DISPATCH_TESTER_PREVIEW_WRITER", testerReceiptPreview, []receiptUpgradeCase{
			{name: "recover_singleton", missing: true, apply: true},
			{name: "recover_earliest", missing: true, multiple: true},
			{name: "wait_without_proof", missing: true, unproved: true},
		}},
		{"main", "DISPATCH_TESTER_MAIN_WRITER", testerReceiptMain, []receiptUpgradeCase{
			{name: "notify_for_unproved_launch", missing: true, formerFallback: true},
		}},
	} {
		if selected != "" && !strings.HasPrefix(selected, writer.name+"/") {
			continue
		}
		t.Run(writer.name, func(t *testing.T) {
			old := openPinnedBuild(t, writer.variable, writer.pin, writer.name, writer.variable)
			current := unstampedTwoBuildExecutable(t, "tester-receipt-upgrade")
			cases := append(writer.missing, receiptUpgradeCase{name: "waiting_known"},
				receiptUpgradeCase{name: "settled", settled: true}, receiptUpgradeCase{name: "pre_column_waiting", preColumn: true})
			for _, test := range cases {
				if selected != "" && selected != writer.name+"/"+test.name {
					continue
				}
				found = true
				t.Run(test.name, func(t *testing.T) { runTesterReceiptUpgrade(t, old, current, test) })
			}
		})
	}
	if selected != "" && !found {
		t.Fatalf("unknown tester receipt case %q", selected)
	}
}

type testerReceiptUpgrade struct {
	db             *store.Store
	writer         *dispatchProcess
	signed         http.Handler
	daemons        projectDaemons
	project, issue string
	pull           int
	repoID, pullID int64
	receipt        report.Receipt
	submission     report.Submission
	key            string
}

func runTesterReceiptUpgrade(t *testing.T, old previousBuild, current twoBuildExecutable, test receiptUpgradeCase) {
	t.Helper()
	dsn := storetest.Empty(t)
	db, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Pool.Close)
	_, natsURL := multiprocessNATS(t)
	publisher, err := envoybustest.ConnectOwningStream([]string{natsURL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	u := testerReceiptUpgrade{db: db, daemons: newProjectDaemons(t), project: uniqueProjectKey(t, "UPG"), pull: apitest.SettlementPull}
	u.repoID, u.pullID = apitest.TestPullIDs(testerReceiptRepo, u.pull)
	u.signed = webhooktest.GitHubHandler(testerReceiptWebhookSecret, "@legion", "", publisher, nil)
	env := u.daemons.env(t)
	listener := startIntentListener(t)
	env["ENVOY_URL"] = listener.url
	u.githubEnv(t, env)
	env[createStagedSetting] = "1"
	dispatchSlots.reserve(t, 1)
	start := func(binary twoBuildExecutable) *dispatchProcess {
		process := startDispatchProcessWith(t, dsn, dispatchOptions{
			Binary: binary.path, Env: env, NATSURL: natsURL, SkipProvision: true,
			SigningKey: multiprocessSigningKey, ListedSettingsOnly: true,
		})
		logOutputOnFailure(t, binary.path, process)
		process.waitHealthy(t)
		return process
	}
	u.writer = start(old.executable())
	var health struct{ Commit string }
	getJSON(t, u.writer, "/healthz", &health)
	if health.Commit != old.commit {
		t.Fatalf("writer announced commit %q, want %s", health.Commit, old.commit)
	}
	u.accept(t, test)
	wantDisposition := report.Accepted
	if test.apply {
		var applied report.Receipt
		path := "/runs/" + u.receipt.Run + "/report-applications/" + u.receipt.ID
		readTesterReceiptJSON(t, u.daemon(t, u.writer, http.MethodPut, path, nil), &applied)
		if applied.ID != u.receipt.ID || applied.Status != report.Applied ||
			!applied.ForLaunch(u.issue, u.receipt.Run, u.receipt.Launch, testerReceiptWorker) ||
			!reflect.DeepEqual(applied.Facts, u.receipt.Facts) {
			t.Fatalf("old writer applied %+v, want original accepted receipt %+v with disposition applied", applied, u.receipt)
		}
		wantDisposition = report.Applied
		t.Logf("writer applied original receipt %s before the signed head arrived", applied.ID)
	}
	baseline := u.attempt(t, u.writer)
	if baseline.Report.Status != wantDisposition {
		t.Fatalf("old writer returned disposition %s for receipt %s, want %s", baseline.Report.Status, u.receipt.ID, wantDisposition)
	}
	wantCommit, wantDecision := testerReceiptLaunch, report.TaskWaiting
	if test.missing && !test.formerFallback {
		wantCommit = ""
	}
	if test.settled {
		wantDecision = report.TaskPass
	}
	if baseline.TestedCommit != wantCommit || baseline.Decision != wantDecision {
		t.Fatalf("writer %s accepted receipt %s with %s at %q, want %s at %q", old.commit, u.receipt.ID, baseline.Decision, baseline.TestedCommit, wantDecision, wantCommit)
	}
	if test.missing && baseline.CheckSerial != 0 {
		t.Fatalf("old writer recorded check serial %d without a head for receipt %s", baseline.CheckSerial, u.receipt.ID)
	}
	if test.preColumn {
		tag, err := db.Pool.Exec(t.Context(), `
			with tested_column_added as (
				update schema_migrations m set applied_at = e.created_at + interval '1 microsecond'
				from events e
				where m.version = 20261231045220 and e.issue_key = $1
				  and e.type = 'workflow.report.accepted' and e.payload->>'receipt' = $2::text
				returning m.applied_at
			)
			update workflow_run_reports r set tested_commit = null,
				received_at = greatest(r.received_at, m.applied_at + interval '1 microsecond')
			from tested_column_added m where r.issue_key = $1 and r.id = $2::uuid
		`, u.issue, u.receipt.ID)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("model the pre-column lineage of receipt %s: changed %d rows: %v", u.receipt.ID, tag.RowsAffected(), err)
		}
		baseline = u.attempt(t, u.writer)
		if baseline.TestedCommit != "" || baseline.Decision != report.TaskWaiting {
			t.Fatalf("the pre-column receipt is %s at %q, want waiting without a tested commit", baseline.Decision, baseline.TestedCommit)
		}
	}
	if test.formerFallback {
		apitest.SeedExec(t, db, "make the accepted receipt old enough for the main writer's generic wait notice",
			`update workflow_run_reports set received_at = clock_timestamp() - interval '11 minutes' where id = $1`, u.receipt.ID)
		stop(t, u.writer)
		u.writer = start(old.executable())
		testwait.Until(t, "the main writer to store its generic wait notice after restarting", func() ([]testerReceiptNotice, bool) {
			notices := u.notices(t)
			return notices, len(notices) > 0
		})
	}
	mainKnownHead := old.commit == testerReceiptMain && !test.missing && !test.preColumn && !test.settled
	movedHead := test.missing || test.preColumn || mainKnownHead
	secondMove := test.multiple || test.unproved || mainKnownHead
	if movedHead {
		prior := testerReceiptLaunch
		if test.formerFallback {
			prior = testerReceiptUnknown
		}
		at := baseline.Report.ReceivedAt.UTC().Truncate(time.Second).Add(time.Second)
		testwait.Eventually(t, "the clock to reach the first signed observation", func() bool { return !time.Now().Before(at) })
		u.observe(t, at, testerReceiptRepo, "synchronize", prior, testerReceiptFirst)
		if secondMove {
			repo := testerReceiptRepo
			if test.multiple {
				repo = testerReceiptAlias
			}
			later := at.Add(time.Second)
			testwait.Eventually(t, "the clock to reach the later signed observation", func() bool { return !time.Now().Before(later) })
			u.observe(t, later, repo, "synchronize", testerReceiptFirst, testerReceiptLater)
		}
	}
	if test.missing && !test.formerFallback {
		retained := apitest.CountRows(t, db, `select count(*) from pull_request_heads h join applied_deliveries d on d.xmin = h.xmin
			where h.pull_repository_id = $1 and h.pull_request_id = $2 and h.head_sha = $3 and h.issue_key = $4
			  and d.effect in ('pull_request_head', 'pull_request_event') and d.applied_at > $5`,
			u.repoID, u.pullID, testerReceiptFirst, u.issue, *baseline.Report.ReceivedAt)
		if test.unproved && retained != 0 || !test.unproved && retained != 1 {
			t.Fatalf("fixture retained %d signed transactions proving its first usable head (overwritten=%t)", retained, test.unproved)
		}
	}
	if test.formerFallback && apitest.CountRows(t, db, `select count(*) from pull_request_former_heads where lower(repo) = $1 and number = $2 and head_sha = $3`, testerReceiptRepo, u.pull, testerReceiptLaunch) != 0 {
		t.Fatal("fixture retained the fallback launch revision as a former head")
	}
	oldNotices := u.notices(t)
	if test.missing && len(oldNotices) != 1 {
		t.Fatalf("old writer stored %d notices for receipt %s, want one to preserve", len(oldNotices), u.receipt.ID)
	}
	if test.formerFallback && !strings.Contains(oldNotices[0].Body, "still has no decision ten minutes after Dispatch received it") {
		t.Fatalf("main writer's original notice is not its generic wait notice: %s", oldNotices[0].Body)
	}
	for _, notice := range oldNotices {
		notice.awaitSend(t, listener)
	}
	t.Logf("writer %s stored receipt %s at %q with decision %s and serial %d on database %s", old.commit, u.receipt.ID, baseline.TestedCommit, baseline.Decision, baseline.CheckSerial, db.Pool.Config().ConnConfig.Database)
	stop(t, u.writer)

	reader := start(current)
	initial := u.attempt(t, reader)
	if initial.Decision != baseline.Decision || initial.CheckSerial != baseline.CheckSerial || initial.Report.Status != wantDisposition {
		t.Fatalf("upgrade changed the original receipt's disposition, decision or serial before a check passed: %+v", initial)
	}
	if movedHead {
		repo, newer := testerReceiptRepo, testerReceiptFirst
		if secondMove {
			newer = testerReceiptLater
		}
		if test.multiple {
			repo = testerReceiptAlias
		}
		u.pass(t, reader, repo, newer)
	}
	if test.unproved || test.formerFallback {
		got := u.attempt(t, reader)
		if got.Decision != report.TaskWaiting || got.TestedCommit != baseline.TestedCommit || got.CheckSerial != baseline.CheckSerial || got.PassStands {
			t.Fatalf("unproved pull head changed the original waiting receipt: %+v", got)
		}
		u.requireNotice(t, test, oldNotices)
	} else {
		tested := testerReceiptLaunch
		if test.missing {
			tested = testerReceiptFirst
		}
		if test.multiple || !test.missing && !test.settled {
			if before := u.attempt(t, reader); before.Decision != report.TaskWaiting || before.PassStands {
				t.Fatalf("a different revision decided the waiting tester: %+v", before)
			}
			u.pass(t, reader, testerReceiptRepo, tested)
		}
		got := u.attempt(t, reader)
		if got.Decision != report.TaskPass || got.TestedCommit != tested || !got.PassStands {
			t.Fatalf("upgrade did not settle the original receipt at its proved tester head: got %s at %q with standing pass %t, want pass at %s", got.Decision, got.TestedCommit, got.PassStands, tested)
		}
		if test.settled && got.CheckSerial != baseline.CheckSerial || !test.settled && got.CheckSerial <= baseline.CheckSerial {
			t.Fatalf("the original receipt's serial moved from %d to %d unexpectedly", baseline.CheckSerial, got.CheckSerial)
		}
	}

	finished := u.attempt(t, reader)
	notices := u.notices(t)
	if test.missing && !test.formerFallback && !reflect.DeepEqual(oldNotices, notices) {
		t.Fatalf("upgrade changed the preview writer's notice: before %+v, after %+v", oldNotices, notices)
	}
	for _, notice := range notices {
		notice.awaitSend(t, listener)
	}
	stop(t, reader)
	reader = start(current)
	defer stop(t, reader)
	if replayed := u.submit(t, reader); !reflect.DeepEqual(replayed, u.receipt) {
		t.Fatalf("replaying the accepted report returned %+v, want %+v", replayed, u.receipt)
	}
	got := u.attempt(t, reader)
	if got.Decision != finished.Decision || got.TestedCommit != finished.TestedCommit || got.CheckSerial != finished.CheckSerial || got.PassStands != finished.PassStands ||
		got.Report.Status != wantDisposition || !reflect.DeepEqual(u.notices(t), notices) {
		t.Fatalf("replay or restart changed decision, tested commit, check serial, or notices for receipt %s", u.receipt.ID)
	}
	for _, notice := range notices {
		sends := notice.sends(listener)
		if len(sends) != 1 || sends[0].recipient != testerReceiptOwner {
			t.Fatalf("architect notice %s was stored for %+v, want one delivery to %s", notice.ID, sends, testerReceiptOwner)
		}
	}
	if n := apitest.CountRows(t, db, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`, u.issue, u.receipt.Run); n != 1 {
		t.Fatalf("tester attempt has %d receipts after restart, want one", n)
	}
	t.Logf("reader kept receipt %s with %s at %q and serial %d across restart", u.receipt.ID, got.Decision, got.TestedCommit, got.CheckSerial)
}

func (u *testerReceiptUpgrade) accept(t *testing.T, test receiptUpgradeCase) {
	t.Helper()
	p := u.writer
	p.createProject(t, u.project, "Tester receipt upgrade")
	p.call(t, http.MethodPatch, "/api/v2/projects/"+u.project, jsonBody(t, map[string]string{"default_repository": testerReceiptRepo}), http.StatusOK)
	var issue struct{ Key string }
	readTesterReceiptJSON(t, p.call(t, http.MethodPost, "/api/v2/issues", jsonBody(t, map[string]string{"project": u.project, "title": "Tester receipt upgrade", "spec": "Verify the bound tester."}), http.StatusCreated), &issue)
	u.issue = issue.Key
	if test.missing {
		apitest.WriteHead(t, u.db, testerReceiptRepo, u.pull, testerReceiptLaunch, "open", u.issue)
		apitest.VerifyFixturePullRepository(t, u.db, testerReceiptRepo, u.pull)
	} else {
		u.observe(t, time.Now().UTC().Add(-time.Minute), testerReceiptRepo, "opened", "", testerReceiptLaunch)
	}
	u.daemon(t, p, http.MethodPut, "/plans/"+uuid.NewString(), map[string]any{
		"source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "test", "role": "tester", "repository": testerReceiptRepo, "pull_request": u.pull},
			{"id": "next", "role": "reviewer", "needs": []string{"test"}},
		},
	})
	u.daemon(t, p, http.MethodPut, "/role-holder-session-set", map[string]any{"holders": []map[string]string{{"role": "architect", "session": testerReceiptOwner}}})
	team := uuid.NewString()
	var slot workflowstore.TaskSlot
	testwait.Eventually(t, "the tester to become available from the saved plan", func() bool {
		slot = apitest.TaskSlotIn(t, u.workflow(t, p), "test")
		return slot.Ready
	})
	var grant report.TaskGrant
	readTesterReceiptJSON(t, u.daemon(t, p, http.MethodPost, "/tasks/test/take",
		apitest.TakeTaskBody(team, uuid.NewString(), slot.ReadinessRevision)), &grant)
	binding := uuid.NewString()
	slot = apitest.TaskSlotIn(t, u.workflow(t, p), "test")
	var confirmed report.Confirmation
	readTesterReceiptJSON(t, u.daemon(t, p, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, report.Binding{
		TeamRun: team, Session: testerReceiptWorker, BindingID: binding, AgentKey: testerReceiptWorker,
		Repository: testerReceiptRepo, PullRequest: u.pull, Revision: testerReceiptLaunch, ReadinessRevision: slot.ReadinessRevision,
	}), &confirmed)
	place := confirmed.Placement
	if place == nil || place.RepositoryID != u.repoID || place.PullID != u.pullID || place.Revision != testerReceiptLaunch {
		t.Fatalf("old build confirmed %+v, want the exact pull IDs at the checkout revision", place)
	}
	if test.missing {
		apitest.SeedExec(t, u.db, "remove the temporary launch observation before accepting the report", `delete from pull_request_heads where repo = $1 and number = $2`, testerReceiptRepo, u.pull)
		testwait.Eventually(t, "the old writer to drop check states for the absent pull head", func() bool {
			return apitest.CountRows(t, u.db, `select count(*) from check_state_sets where issue_key = $1 and repo = $2 and head_sha = $3`,
				u.issue, testerReceiptRepo, testerReceiptLaunch) == 0
		})
	}
	p.call(t, http.MethodPost, "/api/v1/issues/"+u.issue+"/artifacts",
		jsonBody(t, map[string]string{"name": "verification.md", "content": apitest.CheckStatesBlock(testerReceiptCheck, apitest.CiCheckOrdinary, "Verify the tested pull.")}), http.StatusCreated)
	if test.settled {
		u.pass(t, p, testerReceiptRepo, testerReceiptLaunch)
	}
	u.receipt.Run = grant.Attempt
	u.key = uuid.NewString()
	u.submission = report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Tested the bound pull", Body: "{}"}}
	u.receipt = u.submit(t, p)
	if u.receipt.ID == "" || u.receipt.Run != grant.Attempt || u.receipt.Status != report.Accepted || u.receipt.Commit != "" {
		t.Fatalf("old build did not accept an omitted-commit report: %+v", u.receipt)
	}
}

func (u *testerReceiptUpgrade) path(suffix string) string {
	return "/api/v2/issues/" + u.issue + suffix
}

func (u *testerReceiptUpgrade) daemon(t *testing.T, p *dispatchProcess, method, suffix string, body any) []byte {
	t.Helper()
	path := u.path(suffix)
	header := u.daemons.signs(t, u.project, method, path)
	header.Set(report.TaskReturnModeHeader, report.GroupedTaskReturnMode)
	return sendTesterReceipt(t, p, method, path, body, header)
}

func (u *testerReceiptUpgrade) submit(t *testing.T, p *dispatchProcess) report.Receipt {
	t.Helper()
	path := u.path("/runs/" + u.receipt.Run + "/reports")
	answer := apitest.LiveNamedToken(u.daemons.caller.JKT())
	answer.Projects, answer.Session = []string{u.project}, testerReceiptWorker
	u.daemons.broker.Says(testerReceiptWorker, answer)
	header := u.daemons.caller.Signed(t, http.MethodPut, daemonOrigin+path, testerReceiptWorker).Header
	header.Set(contracts.IdempotencyKeyHeader, u.key)
	header.Set(report.TaskReturnModeHeader, report.GroupedTaskReturnMode)
	var receipt report.Receipt
	readTesterReceiptJSON(t, sendTesterReceipt(t, p, http.MethodPut, path, u.submission, header), &receipt)
	return receipt
}

func sendTesterReceipt(t *testing.T, p *dispatchProcess, method, path string, body any, header http.Header) []byte {
	t.Helper()
	encoded := ""
	if body != nil {
		encoded = jsonBody(t, body)
	}
	answer := p.send(t, method, path, encoded, header)
	if answer.status != http.StatusOK {
		t.Fatalf("%s %s returned %s, want 200", method, path, answer)
	}
	return answer.body
}

func readTesterReceiptJSON(t *testing.T, raw []byte, target any) {
	t.Helper()
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
}

func (u *testerReceiptUpgrade) workflow(t *testing.T, p *dispatchProcess) workflowstore.TaskWorkflow {
	t.Helper()
	var workflow workflowstore.TaskWorkflow
	readTesterReceiptJSON(t, p.call(t, http.MethodGet, u.path("/workflow"), "", http.StatusOK), &workflow)
	return workflow
}

func (u *testerReceiptUpgrade) attempt(t *testing.T, p *dispatchProcess) workflowstore.TaskAttempt {
	t.Helper()
	view := u.workflow(t, p)
	got := apitest.TaskAttemptIn(t, view, u.receipt.Run)
	next := apitest.TaskSlotIn(t, view, "next")
	if got.Report == nil || got.Report.ID != u.receipt.ID || got.Report.ReceivedAt == nil || !got.Current || next.Ready != got.PassStands ||
		next.Attempt != "" || len(view.Attempts) != 1 || len(view.FailureRounds) != 0 {
		t.Fatalf("tester or dependent changed the original workflow for receipt %s: tester %+v; dependent %+v", u.receipt.ID, got, next)
	}
	return got
}

func (u *testerReceiptUpgrade) pass(t *testing.T, p *dispatchProcess, repo, head string) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/issues/"+u.issue+"/results", jsonBody(t, apitest.ResultBody(testerReceiptCheck, "pass", head, nil)), http.StatusCreated)
	testwait.Eventually(t, "the ordinary check to publish a pass at "+head, func() bool {
		var passed bool
		err := u.db.Pool.QueryRow(t.Context(), `select exists (select from check_states where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4 and state = 'yes')`,
			u.issue, repo, head, testerReceiptCheck).Scan(&passed)
		if err != nil {
			t.Fatalf("read the published check state for %s at %s: %v", repo, head, err)
		}
		return passed
	})
}

type testerReceiptNotice struct{ ID, Body, Key string }

func (n testerReceiptNotice) sends(listener *intentListener) []intentSend {
	var found []intentSend
	for _, send := range listener.sends() {
		if send.key == n.Key && !send.duplicate {
			found = append(found, send)
		}
	}
	return found
}

func (n testerReceiptNotice) awaitSend(t *testing.T, listener *intentListener) {
	t.Helper()
	testwait.Until(t, "the architect's notice "+n.ID+" to reach Envoy", func() ([]intentSend, bool) {
		sends := n.sends(listener)
		return sends, len(sends) > 0
	})
}

func (u *testerReceiptUpgrade) notices(t *testing.T) []testerReceiptNotice {
	t.Helper()
	rows, err := u.db.Pool.Query(t.Context(), `select distinct c.id::text, c.body, i.dedupe_id from delivery_intents i join comments c on c.id = i.post_id
		where c.issue_key = $1 and i.target = $2 and c.body like '%' || $3 || '%' order by c.id::text`, u.issue, "session:"+testerReceiptOwner, u.receipt.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var notices []testerReceiptNotice
	for rows.Next() {
		var notice testerReceiptNotice
		if err := rows.Scan(&notice.ID, &notice.Body, &notice.Key); err != nil {
			t.Fatal(err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return notices
}

func (u *testerReceiptUpgrade) requireNotice(t *testing.T, test receiptUpgradeCase, old []testerReceiptNotice) {
	t.Helper()
	notices := u.notices(t)
	if !test.formerFallback {
		if !reflect.DeepEqual(old, notices) {
			t.Fatalf("upgrade changed the existing architect notice: before %+v, after %+v", old, notices)
		}
		return
	}
	if len(notices) != 2 || !slices.Contains(notices, old[0]) {
		t.Fatalf("upgrade did not preserve the generic architect notice and add one rerun notice: before %+v, after %+v", old, notices)
	}
	for _, notice := range notices {
		if notice == old[0] {
			continue
		}
		body := strings.ToLower(notice.Body)
		for _, expected := range []string{"task `test`", fmt.Sprintf("%s#%d", testerReceiptRepo, u.pull), testerReceiptLaunch, "rerun"} {
			if !strings.Contains(body, expected) {
				t.Fatalf("architect's rerun notice did not name %q: %s", expected, notice.Body)
			}
		}
	}
}

const testerReceiptWebhookSecret = "tester-receipt-upgrade-webhook"

func (u *testerReceiptUpgrade) observe(t *testing.T, at time.Time, repo, action, before, head string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	repository := map[string]any{"id": u.repoID, "full_name": repo, "name": name, "owner": map[string]any{"login": owner}}
	pull := map[string]any{
		"id": u.pullID, "number": u.pull, "state": "open", "title": "Test the bound pull", "body": "Dispatch: " + u.issue,
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, u.pull),
		"user":     map[string]any{"login": "example-author"}, "updated_at": at.UTC().Format(time.RFC3339),
		"head": map[string]any{"sha": head, "ref": "legion/work", "repo": repository},
		"base": map[string]any{"sha": testerReceiptUnknown, "ref": "main", "repo": repository},
	}
	payload := jsonBody(t, map[string]any{"action": action, "number": u.pull, "repository": repository, "pull_request": pull, "before": before})
	apitest.PostSignedDelivery(t, u.signed, testerReceiptWebhookSecret, "pull_request", uuid.NewString(), []byte(payload), nil)
	testwait.Until(t, "the old writer to store signed head "+head, func() (string, bool) {
		got, err := workflowstore.ReadTaskPullHead(t.Context(), u.db.Pool, repo, u.pull)
		return fmt.Sprintf("%+v (%v)", got, err), err == nil && got.Head == head && got.RepositoryID == u.repoID && got.PullRequestID == u.pullID
	})
	t.Logf("old writer acknowledged signed %s for %s#%d from %s to %s at %s", action, repo, u.pull, before, head, at.UTC().Format(time.RFC3339))
}

func (u *testerReceiptUpgrade) githubEnv(t *testing.T, env map[string]string) {
	t.Helper()
	repository := func(repo string) map[string]any {
		owner, name, _ := strings.Cut(repo, "/")
		return map[string]any{"id": u.repoID, "full_name": repo, "name": name, "owner": map[string]any{"login": owner}, "default_branch": "main"}
	}
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var answer any
		switch r.URL.Path {
		case "/repos/" + testerReceiptRepo + "/installation", "/repos/" + testerReceiptAlias + "/installation":
			answer = map[string]any{"id": apitest.TourInstallation, "app_slug": "upgrade-fixture", "permissions": map[string]string{"pull_requests": "read", "metadata": "read"}}
		case fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation):
			w.WriteHeader(http.StatusCreated)
			answer = map[string]any{"token": "ghs_upgrade_fixture", "expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}
		case "/repos/" + testerReceiptRepo, "/repos/" + testerReceiptAlias:
			answer = repository(strings.TrimPrefix(r.URL.Path, "/repos/"))
		default:
			w.WriteHeader(http.StatusNotFound)
			answer = map[string]string{"message": "fixture has no provider observation"}
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}})
	_, pem := githubtest.Key(t)
	env["DISPATCH_GITHUB_API_BASE"] = github
	env["DISPATCH_APP_CLIENT_ID"] = "Iv1.tester-receipt-upgrade"
	env["DISPATCH_APP_PEM_B64"] = pem
}
