//go:build testerreceiptupgrade && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"maps"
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
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/webhooktest"
)

const (
	testerReceiptMain    = "378f70814524dc307c79d453b6d9f8e5797b6242"
	testerReceiptLaunch  = apitest.TaskWorkflowHead
	testerReceiptFirst   = apitest.LifecycleNextHead
	testerReceiptLater   = "2222222222222222222222222222222222222222"
	testerReceiptUnknown = "3333333333333333333333333333333333333333"
	testerReceiptRepo    = apitest.SettlementRepo
	testerReceiptCheck   = "upgrade-proof"
	testerReceiptWorker  = "session-upgrade-tester"
	testerReceiptOwner   = "session-upgrade-architect"
)

type receiptUpgradeCase struct {
	name                                                                               string
	missingHead, settled, preColumn, priorNotice, roll, candidateIntake, signedInitial bool
}

func TestWaitingTesterReceiptsAcrossBuilds(t *testing.T) {
	t.Parallel()
	selected := os.Getenv("DISPATCH_TESTER_RECEIPT_CASE")
	t.Run("main", func(t *testing.T) {
		const writer = "DISPATCH_TESTER_MAIN_WRITER"
		old := openPinnedBuild(t, writer, testerReceiptMain, "main", writer)
		current := unstampedTwoBuildExecutable(t, "tester-receipt-upgrade")
		for _, tc := range []receiptUpgradeCase{
			{name: "waiting_missing", missingHead: true},
			{name: "waiting_known", roll: true, candidateIntake: true, signedInitial: true},
			{name: "settled", settled: true, signedInitial: true},
			{name: "pre_column_waiting", preColumn: true, signedInitial: true},
			{name: "notify_for_unproved_launch", missingHead: true, priorNotice: true},
			{name: "rolling_old_writer", missingHead: true, roll: true},
			{name: "late_signed_replacement", missingHead: true, signedInitial: true},
			{name: "late_signed_replacement_after_edit", missingHead: true, signedInitial: true},
			{name: "closed_without_merge", roll: true, candidateIntake: true, signedInitial: true},
			{name: "reopened_after_stale", roll: true, candidateIntake: true, signedInitial: true},
			{name: "force_push_to_launch_revision", missingHead: true, roll: true, candidateIntake: true, signedInitial: true},
		} {
			if selected == "" || selected == "main/"+tc.name {
				t.Run(tc.name, func(t *testing.T) { runTesterReceiptUpgrade(t, old, current, tc) })
				if selected != "" {
					return
				}
			}
		}
		if selected != "" {
			t.Fatalf("unknown tester receipt case %q", selected)
		}
	})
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
	if test.name == "late_signed_replacement" || test.name == "late_signed_replacement_after_edit" {
		env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "1h"
		env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "1h"
	}
	slots := 1
	if test.candidateIntake {
		slots = 2
	}
	dispatchSlots.reserve(t, slots)
	start := func(binary twoBuildExecutable, roles string) *dispatchProcess {
		processEnv := maps.Clone(env)
		if roles != "" {
			processEnv["DISPATCH_ROLES"] = roles
		}
		process := startDispatchProcessWith(t, dsn, dispatchOptions{
			Binary: binary.path, Env: processEnv, NATSURL: natsURL, SkipProvision: true,
			SigningKey: multiprocessSigningKey, ListedSettingsOnly: true,
		})
		logOutputOnFailure(t, binary.path, process)
		process.waitHealthy(t)
		return process
	}
	var oldRoles string
	if test.candidateIntake {
		oldRoles = "api"
	}
	u.writer = start(old.executable(), oldRoles)
	var health struct{ Commit string }
	getJSON(t, u.writer, "/healthz", &health)
	if health.Commit != old.commit {
		t.Fatalf("writer announced commit %q, want %s", health.Commit, old.commit)
	}
	if test.roll {
		page := lanePage(t)
		requireLaneMigrate(t, db, page, startLaneMigrate(t, current, dsn, page, nil))
	}
	var reader *dispatchProcess
	if test.candidateIntake {
		reader = start(current, "")
	}
	releaseChecks := u.accept(t, test)
	acceptedAt := u.acceptedAt(t, test.roll)
	if test.name == "rolling_old_writer" {
		u.requireUnmarkedReceipt(t)
	}
	baseline := u.attempt(t, u.writer)
	wantCommit, wantDecision := testerReceiptLaunch, report.TaskWaiting
	if test.settled {
		wantDecision = report.TaskPass
	}
	if baseline.TestedCommit != wantCommit || baseline.Decision != wantDecision {
		t.Fatalf("writer %s accepted receipt %s with %s at %q, want %s at %q", old.commit, u.receipt.ID, baseline.Decision, baseline.TestedCommit, wantDecision, wantCommit)
	}
	if !test.settled && baseline.CheckSerial != 0 {
		t.Fatalf("old writer accepted the waiting receipt %s with check serial %d, want 0", u.receipt.ID, baseline.CheckSerial)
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
	if test.priorNotice {
		apitest.SeedExec(t, db, "make the accepted receipt old enough for the main writer's generic wait notice",
			`update workflow_run_reports set received_at = clock_timestamp() - interval '11 minutes' where id = $1`, u.receipt.ID)
		stop(t, u.writer)
		u.writer = start(old.executable(), oldRoles)
		testwait.Until(t, "the main writer to store its generic wait notice after restarting", func() ([]testerReceiptNotice, bool) {
			notices := u.notices(t)
			return notices, len(notices) > 0
		})
	}
	if test.name == "late_signed_replacement" || test.name == "late_signed_replacement_after_edit" {
		pushAt := u.observe(t, acceptedAt.Add(-20*time.Second), "synchronize", testerReceiptLaunch, testerReceiptFirst)
		if !pushAt.Before(acceptedAt) {
			t.Fatalf("signed replacement was at %s, want GitHub time before receipt acceptance at %s", pushAt, acceptedAt)
		}
		u.requireFormerHeadTransaction(t, pushAt, true)
		if test.name == "late_signed_replacement_after_edit" {
			u.observe(t, pushAt.Add(time.Second), "edited", "", testerReceiptFirst)
			u.requireFormerHeadTransaction(t, pushAt, false)
		}
	}
	oldNotices := u.notices(t)
	if test.priorNotice && (len(oldNotices) != 1 || !strings.Contains(oldNotices[0].Body, "still has no decision ten minutes after Dispatch received it")) {
		t.Fatalf("main writer's original generic wait notice is missing or duplicated: %+v", oldNotices)
	}
	for _, notice := range oldNotices {
		notice.awaitSend(t, listener)
	}
	t.Logf("writer %s stored receipt %s at %q with decision %s and serial %d on database %s", old.commit, u.receipt.ID, baseline.TestedCommit, baseline.Decision, baseline.CheckSerial, db.Pool.Config().ConnConfig.Database)
	stop(t, u.writer)

	if reader == nil {
		reader = start(current, "")
	}
	initial := u.attempt(t, reader)
	if initial.Decision != baseline.Decision || initial.TestedCommit != baseline.TestedCommit ||
		initial.CheckSerial != baseline.CheckSerial || initial.Report.Status != report.Accepted {
		t.Fatalf("upgrade changed the original receipt's disposition, decision or serial before a check passed: %+v", initial)
	}
	if !test.settled {
		u.addVerification(t, reader)
	}
	if test.name == "closed_without_merge" || test.name == "reopened_after_stale" {
		next := acceptedAt.Truncate(time.Second).Add(time.Second)
		u.observe(t, next, "synchronize", testerReceiptLaunch, testerReceiptFirst)
		u.observe(t, next.Add(time.Second), "closed", "", testerReceiptFirst)
	}
	if releaseChecks != nil {
		releaseChecks()
	}
	u.checkUpgrade(t, reader, test, acceptedAt, baseline, oldNotices)

	finished := u.attempt(t, reader)
	notices := u.notices(t)
	for _, notice := range notices {
		notice.awaitSend(t, listener)
	}
	stop(t, reader)
	reader = start(current, "")
	defer stop(t, reader)
	if replayed := u.submit(t, reader); !reflect.DeepEqual(replayed, u.receipt) {
		t.Fatalf("replaying the accepted report returned %+v, want %+v", replayed, u.receipt)
	}
	if finished.Decision == report.TaskWaiting {
		apitest.SeedExec(t, db, "revisit the original receipt after replay", `select check_scope_owe_issue($1)`, u.issue)
		u.awaitPullScope(t)
	}
	if test.name == "rolling_old_writer" {
		u.requireUnmarkedReceipt(t)
	}
	got := u.attempt(t, reader)
	replayedNotices := u.notices(t)
	if got.Decision != finished.Decision || got.TestedCommit != finished.TestedCommit || got.CheckSerial != finished.CheckSerial || got.PassStands != finished.PassStands ||
		got.Report.Status != report.Accepted || !reflect.DeepEqual(replayedNotices, notices) {
		t.Fatalf("replay or restart changed receipt %s: before %s at %q, serial %d, stands=%t, disposition %s, notices %+v; after %s at %q, serial %d, stands=%t, disposition %s, notices %+v",
			u.receipt.ID, finished.Decision, finished.TestedCommit, finished.CheckSerial, finished.PassStands, finished.Report.Status, notices,
			got.Decision, got.TestedCommit, got.CheckSerial, got.PassStands, got.Report.Status, replayedNotices)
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

func (u *testerReceiptUpgrade) acceptedAt(t *testing.T, afterMigration bool) time.Time {
	t.Helper()
	var acceptedAt time.Time
	var migratedAt *time.Time
	var storedCommit string
	err := u.db.Pool.QueryRow(t.Context(), `
		select e.created_at, m.applied_at, coalesce(r.tested_commit, '')
		from workflow_run_reports r
		join events e on e.issue_key = r.issue_key and e.type = 'workflow.report.accepted'
			and e.payload->>'receipt' = r.id::text and e.payload->>'run' = r.run_id::text
		left join schema_migrations m on m.version = 20270102081024
		where r.id = $1`, u.receipt.ID).Scan(&acceptedAt, &migratedAt, &storedCommit)
	if err != nil {
		t.Fatalf("read the old writer's stored acceptance of %s: %v", u.receipt.ID, err)
	}
	if storedCommit != testerReceiptLaunch {
		t.Fatalf("old writer stored tested commit %q, want %q", storedCommit, testerReceiptLaunch)
	}
	if afterMigration && (migratedAt == nil || !acceptedAt.After(*migratedAt)) || !afterMigration && migratedAt != nil {
		t.Fatalf("old writer accepted at %s, migration applied at %v, want acceptance after migration=%t", acceptedAt, migratedAt, afterMigration)
	}
	t.Logf("stored receipt %s was accepted at %s", u.receipt.ID, acceptedAt.UTC().Format(time.RFC3339Nano))
	return acceptedAt.UTC()
}

func (u *testerReceiptUpgrade) requireUnmarkedReceipt(t *testing.T) {
	t.Helper()
	var unmarked bool
	err := u.db.Pool.QueryRow(t.Context(),
		`select awaiting_tested_pull_head is null from workflow_run_reports where id = $1`, u.receipt.ID).Scan(&unmarked)
	if err != nil || !unmarked {
		t.Fatalf("old receipt %s must keep its null tested-head marker: unmarked=%t, %v", u.receipt.ID, unmarked, err)
	}
}

func (u *testerReceiptUpgrade) requireFormerHeadTransaction(t *testing.T, at time.Time, sameTransaction bool) {
	t.Helper()
	var storedAt time.Time
	var same bool
	err := u.db.Pool.QueryRow(t.Context(), `
		select f.event_at, (f.xmin = h.xmin and h.head_before_sha = f.head_sha)
		from pull_request_former_heads f join pull_request_heads h using (repo, number)
		where h.pull_repository_id = $1 and h.pull_request_id = $2 and f.head_sha = $3`,
		u.repoID, u.pullID, testerReceiptLaunch).Scan(&storedAt, &same)
	if err != nil || !storedAt.Equal(at) || same != sameTransaction {
		t.Fatalf("signed push evidence has time %s and shares the live row transaction=%t, want %s and %t: %v",
			storedAt, same, at, sameTransaction, err)
	}
}

func (u *testerReceiptUpgrade) checkUpgrade(t *testing.T, p *dispatchProcess, tc receiptUpgradeCase, acceptedAt time.Time, baseline workflowstore.TaskAttempt, oldNotices []testerReceiptNotice) {
	t.Helper()
	next := acceptedAt.Truncate(time.Second).Add(time.Second)
	switch tc.name {
	case "waiting_known":
		u.observe(t, next, "synchronize", testerReceiptLaunch, testerReceiptFirst)
		u.observe(t, next.Add(time.Second), "synchronize", testerReceiptFirst, testerReceiptLater)
		u.observe(t, next.Add(2*time.Second), "edited", "", testerReceiptLater)
		u.pass(t, p, testerReceiptRepo, testerReceiptLater)
		u.requireWaiting(t, p, baseline, "a different revision decided the waiting tester")
		u.pass(t, p, testerReceiptRepo, testerReceiptLaunch)
		u.requireWaiting(t, p, baseline, "signed pull observations let the earlier-build receipt pass at the launch revision")
		u.requireRerun(t, oldNotices)
		return
	case "pre_column_waiting":
		u.observe(t, next, "synchronize", testerReceiptLaunch, testerReceiptFirst)
		u.pass(t, p, testerReceiptRepo, testerReceiptFirst)
		u.requireWaiting(t, p, baseline, "a different revision decided the waiting tester")
		if notices := u.notices(t); len(notices) != 0 {
			t.Fatalf("a tester with a pre-column receipt got a receipt notice: %+v", notices)
		}
		u.pass(t, p, testerReceiptRepo, testerReceiptLaunch)
	case "closed_without_merge", "reopened_after_stale":
		u.awaitPullScope(t)
		got := u.attempt(t, p)
		if got.Decision != report.TaskStale || got.TestedCommit != testerReceiptLaunch || got.CheckSerial != baseline.CheckSerial || got.PassStands {
			t.Fatalf("closing the tested pull without a merge did not end the waiting receipt: %+v", got)
		}
		notices := u.notices(t)
		if len(notices) != 1 || !strings.Contains(notices[0].Body, "closed without a merge") ||
			strings.Contains(notices[0].Body, "Rerun the test") {
			t.Fatalf("closed pull should produce one closure notice: %+v", notices)
		}
		if tc.name == "reopened_after_stale" {
			u.observe(t, next.Add(2*time.Second), "reopened", "", testerReceiptLaunch)
			u.pass(t, p, testerReceiptRepo, testerReceiptLaunch)
			u.awaitPullScope(t)
			reopened := u.attempt(t, p)
			if reopened.Decision != report.TaskStale || reopened.TestedCommit != got.TestedCommit ||
				reopened.CheckSerial != got.CheckSerial || reopened.PassStands {
				t.Fatalf("passing checks after reopen changed the stale earlier-build receipt: %+v", reopened)
			}
			if after := u.notices(t); !reflect.DeepEqual(notices, after) {
				t.Fatalf("reopening the pull changed the architect notices: before %+v, after %+v", notices, after)
			}
			if !strings.Contains(notices[0].Body, "The report stays stale if the pull request reopens.") ||
				!strings.Contains(notices[0].Body, "Run the test again on a confirmed head.") {
				t.Fatalf("the closure notice did not tell the architect that reopening leaves the report stale: %s", notices[0].Body)
			}
		}
		return
	case "waiting_missing", "notify_for_unproved_launch":
		u.observe(t, next, "synchronize", testerReceiptUnknown, testerReceiptFirst)
		u.pass(t, p, testerReceiptRepo, testerReceiptFirst)
		u.requireWaiting(t, p, baseline, "an unproved pull head decided the waiting tester")
		u.requireRerun(t, oldNotices)
		return
	case "rolling_old_writer":
		u.observe(t, next, "opened", "", testerReceiptLaunch)
		u.pass(t, p, testerReceiptRepo, testerReceiptLaunch)
		u.requireWaiting(t, p, baseline, "a report accepted by the old writer after migration passed at an unproved launch revision")
		u.requireRerun(t, oldNotices)
		return
	case "late_signed_replacement", "late_signed_replacement_after_edit":
		u.requireFormerHeadTransaction(t, acceptedAt.Truncate(time.Second).Add(-20*time.Second), tc.name == "late_signed_replacement")
		u.pass(t, p, testerReceiptRepo, testerReceiptLaunch)
		u.requireWaiting(t, p, baseline, "a late signed replacement let the receipt pass at the launch revision")
		u.requireRerun(t, oldNotices)
		return
	case "force_push_to_launch_revision":
		replacedAt := u.observe(t, acceptedAt.Add(-20*time.Second), "synchronize", testerReceiptLaunch, testerReceiptFirst)
		restoredAt := u.observe(t, next, "synchronize", testerReceiptFirst, testerReceiptLaunch)
		if !replacedAt.Before(acceptedAt) || !restoredAt.After(acceptedAt) {
			t.Fatalf("signed push to %s at %s, receipt acceptance at %s, and restoration to %s at %s are out of order",
				testerReceiptFirst, replacedAt, acceptedAt, testerReceiptLaunch, restoredAt)
		}
		u.pass(t, p, testerReceiptRepo, testerReceiptLaunch)
		u.requireWaiting(t, p, baseline, "a force-push back to the launch revision decided the receipt")
		notices := u.requireRerun(t, oldNotices)
		u.observe(t, next.Add(time.Second), "synchronize", testerReceiptLaunch, testerReceiptLater)
		u.awaitPullScope(t)
		u.requireWaiting(t, p, baseline, "a later push made the restored launch revision decide the receipt")
		if after := u.notices(t); !reflect.DeepEqual(notices, after) {
			t.Fatalf("later push changed the notice for the restored revision: before %+v, after %+v", notices, after)
		}
		return
	}

	got := u.attempt(t, p)
	if got.Decision != report.TaskPass || got.TestedCommit != testerReceiptLaunch || !got.PassStands {
		t.Fatalf("upgrade did not settle the original receipt at its proved tester head: %+v", got)
	}
	if tc.settled && got.CheckSerial != baseline.CheckSerial || !tc.settled && got.CheckSerial <= baseline.CheckSerial {
		t.Fatalf("the original receipt's serial moved from %d to %d unexpectedly", baseline.CheckSerial, got.CheckSerial)
	}
	if notices := u.notices(t); len(notices) != 0 {
		t.Fatalf("passing tester receipt unexpectedly got an architect notice: %+v", notices)
	}
}

func (u *testerReceiptUpgrade) requireWaiting(t *testing.T, p *dispatchProcess, baseline workflowstore.TaskAttempt, failure string) {
	t.Helper()
	got := u.attempt(t, p)
	if got.Decision != report.TaskWaiting || got.TestedCommit != baseline.TestedCommit ||
		got.CheckSerial != baseline.CheckSerial || got.PassStands {
		t.Fatalf("%s: %+v", failure, got)
	}
}

func (u *testerReceiptUpgrade) awaitPullScope(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the new build to settle pull applicability for the receipt", func() bool {
		return apitest.CountRows(t, u.db, `select count(*) from check_state_pull_scope_owed where issue_key = $1`, u.issue) == 0
	})
}

func (u *testerReceiptUpgrade) addVerification(t *testing.T, p *dispatchProcess) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/issues/"+u.issue+"/artifacts",
		jsonBody(t, map[string]string{"name": "verification.md", "content": apitest.CheckStatesBlock(testerReceiptCheck, apitest.CiCheckOrdinary, "Verify the tested pull.")}), http.StatusCreated)
}

func (u *testerReceiptUpgrade) accept(t *testing.T, test receiptUpgradeCase) (releaseChecks func()) {
	t.Helper()
	p := u.writer
	p.createProject(t, u.project, "Tester receipt upgrade")
	p.call(t, http.MethodPatch, "/api/v2/projects/"+u.project, jsonBody(t, map[string]string{"default_repository": testerReceiptRepo}), http.StatusOK)
	var issue struct{ Key string }
	readTesterReceiptJSON(t, p.call(t, http.MethodPost, "/api/v2/issues", jsonBody(t, map[string]string{"project": u.project, "title": "Tester receipt upgrade", "spec": "Verify the bound tester."}), http.StatusCreated), &issue)
	u.issue = issue.Key
	if !test.settled {
		releaseChecks = holdWorkerLeases(t, "hold publication until the tester waits and Verification names the check", u.db,
			[]string{apidelivery.CheckStatesLeasePrefixForTest + u.issue}, p)
	}
	if test.signedInitial {
		u.observe(t, time.Now().Add(-time.Minute), "opened", "", testerReceiptLaunch)
	} else {
		apitest.WriteHead(t, u.db, testerReceiptRepo, u.pull, testerReceiptLaunch, "open", u.issue)
		apitest.VerifyFixturePullRepository(t, u.db, testerReceiptRepo, u.pull)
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
	if test.missingHead {
		apitest.SeedExec(t, u.db, "remove the launch observation before accepting the report",
			`delete from pull_request_heads where pull_repository_id = $1 and pull_request_id = $2`, u.repoID, u.pullID)
		testwait.Eventually(t, "check states for the absent pull head to disappear", func() bool {
			return apitest.CountRows(t, u.db, `select count(*) from check_state_sets where issue_key = $1 and repo = $2 and head_sha = $3`,
				u.issue, testerReceiptRepo, testerReceiptLaunch) == 0
		})
	}
	if test.settled {
		u.addVerification(t, p)
		u.pass(t, p, testerReceiptRepo, testerReceiptLaunch)
	}
	u.receipt.Run = grant.Attempt
	u.key = uuid.NewString()
	u.submission = report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Tested the bound pull", Body: "{}"}}
	u.receipt = u.submit(t, p)
	if u.receipt.ID == "" || u.receipt.Run != grant.Attempt || u.receipt.Status != report.Accepted || u.receipt.Commit != "" {
		t.Fatalf("old build did not accept an omitted-commit report: %+v", u.receipt)
	}
	return releaseChecks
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

func (u *testerReceiptUpgrade) requireRerun(t *testing.T, old []testerReceiptNotice) []testerReceiptNotice {
	t.Helper()
	notices := testwait.Until(t, "the architect's notice that the tester needs to rerun", func() ([]testerReceiptNotice, bool) {
		got := u.notices(t)
		return got, len(got) > len(old)
	})
	if len(notices) != len(old)+1 {
		t.Fatalf("upgrade did not add one rerun notice: before %+v, after %+v", old, notices)
	}
	for _, notice := range old {
		if !slices.Contains(notices, notice) {
			t.Fatalf("upgrade lost the original architect notice: before %+v, after %+v", old, notices)
		}
	}
	for _, notice := range notices {
		if slices.Contains(old, notice) {
			continue
		}
		for _, expected := range []string{
			"task `test`", fmt.Sprintf("%s#%d", testerReceiptRepo, u.pull),
			fmt.Sprintf("Dispatch cannot show that `%s` was the head of that pull request when the report arrived.", testerReceiptLaunch),
			"Rerun the test",
		} {
			if !strings.Contains(notice.Body, expected) {
				t.Fatalf("architect's rerun notice did not include %q: %s", expected, notice.Body)
			}
		}
	}
	return notices
}

const testerReceiptWebhookSecret = "tester-receipt-upgrade-webhook"

func (u *testerReceiptUpgrade) observe(t *testing.T, at time.Time, action, before, head string) time.Time {
	t.Helper()
	at = at.UTC().Truncate(time.Second)
	testwait.Eventually(t, "the clock to reach the signed pull event", func() bool { return !time.Now().Before(at) })
	const repo = testerReceiptRepo
	state := "open"
	if action == "closed" {
		state = "closed"
	}
	owner, name, _ := strings.Cut(repo, "/")
	repository := map[string]any{"id": u.repoID, "full_name": repo, "name": name, "owner": map[string]any{"login": owner}}
	pull := map[string]any{
		"id": u.pullID, "number": u.pull, "state": state, "title": "Test the bound pull", "body": "Dispatch: " + u.issue,
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, u.pull),
		"user":     map[string]any{"login": "example-author"}, "updated_at": at.UTC().Format(time.RFC3339),
		"head": map[string]any{"sha": head, "ref": "legion/work", "repo": repository},
		"base": map[string]any{"sha": testerReceiptUnknown, "ref": "main", "repo": repository},
	}
	if action == "edited" {
		pull["title"] = "Updated pull request title"
	}
	if state == "closed" {
		pull["closed_at"] = at.Format(time.RFC3339)
		pull["merged"] = false
	}
	payload := jsonBody(t, map[string]any{"action": action, "number": u.pull, "repository": repository, "pull_request": pull, "before": before})
	apitest.PostSignedDelivery(t, u.signed, testerReceiptWebhookSecret, "pull_request", uuid.NewString(), []byte(payload), nil)
	testwait.Until(t, "Dispatch to store the signed "+action+" event at "+head, func() (string, bool) {
		got, err := workflowstore.ReadTaskPullHead(t.Context(), u.db.Pool, repo, u.pull)
		return fmt.Sprintf("%+v (%v)", got, err), err == nil && got.Head == head && got.State == state &&
			got.EventAt != nil && got.EventAt.Equal(at) && got.RepositoryID == u.repoID && got.PullRequestID == u.pullID
	})
	t.Logf("Dispatch recorded signed %s for %s#%d from %s to %s at %s", action, repo, u.pull, before, head, at.Format(time.RFC3339))
	return at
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
		case "/repos/" + testerReceiptRepo + "/installation":
			answer = map[string]any{"id": apitest.TourInstallation, "app_slug": "upgrade-fixture", "permissions": map[string]string{"pull_requests": "read", "metadata": "read"}}
		case fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation):
			w.WriteHeader(http.StatusCreated)
			answer = map[string]any{"token": "ghs_upgrade_fixture", "expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}
		case "/repos/" + testerReceiptRepo:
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
