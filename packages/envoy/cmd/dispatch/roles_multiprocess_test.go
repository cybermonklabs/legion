//go:build multiprocess && testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/push/webpush/webpushtest"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

//carry:part roles_boot_multiprocess_test.go

//carry:part roles_serving_multiprocess_test.go

//carry:part roles_boot_multiprocess_test.go

//carry:part worker_takeover_rig_multiprocess_test.go

//carry:part roles_serving_multiprocess_test.go

//carry:part worker_takeover_rig_multiprocess_test.go

//carry:part worker_fills_multiprocess_test.go

type workerTakeover struct {
	name      string
	doneSQL   string
	fill      string
	wake      string
	durable   string
	pull      string
	unitTest  string
	otherTest string
	fenced    bool
}

const (
	takeoverCompactionDoc = `(select id from artifacts where issue_key = 'TAKE-1' and is_primary)`
	takeoverSettlementDoc = `(select id from artifacts where issue_key = 'TAKE-2' and is_primary)`
	takeoverNoticeDoc     = `(select id from artifacts where issue_key = 'TAKE-4' and is_primary)`
	takeoverExcerptDoc    = `(select id from artifacts where issue_key = 'TAKE-5' and is_primary)`
	takeoverBlockDoc      = `(select id from artifacts where issue_key = 'TAKE-6' and is_primary)`
	takeoverFormsDoc      = `(select id from artifacts where issue_key = 'TAKE-7' and is_primary)`
	takeoverNodelessDoc   = `'TAKE-1/nodeless'`
	takeoverArchitecture  = "2222222222222222222222222222222222222222"
	takeoverOutboxTitle   = "Worker takeover marker"
	takeoverWorkerC       = "takeover-c"
	takeoverWorkerD       = "takeover-d"
	takeoverPushHold      = "push-sender"
	ciRecordWatchHold     = "dispatch-ci-record-watch"
)

const bootRepairTakeoverTest = "TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled"

const (
	pullTakeoverTest   = "TestAWorkerTakesOverThePullRequestIntakeWithoutGitHub"
	pullTakeoverNumber = 91
)

var pullTakeoverDone = fmt.Sprintf(`select exists (select from pull_request_heads
	where repo = 'acme/deploy' and number = %d and pull_request_id = %d and state = 'merged')`,
	pullTakeoverNumber, pullTakeoverNumber)

var workerTakeovers = []workerTakeover{
	{name: textversions.HoldName, otherTest: "TestAWorkerTakesEachFillOfAKilledWorker/keyword"},
	{name: search.BM25CountsFillLease, otherTest: "TestAWorkerTakesEachFillOfAKilledWorker/BM25 counts"},
	{name: embedqueue.HoldName, otherTest: "TestATakeoverWhileABatchIsOutstandingStoresEachResultOnce"},
	{name: upkeep.HoldName, otherTest: "TestAStoppedWorkerResumesWithoutLossOrDouble"},
	{name: outboxPublisherHold, doneSQL: `select exists (select from event_delivery where issue_key = 'TAKE-1' and payload->>'title' = '` + takeoverOutboxTitle + `' and published_at is not null)`},
	{name: search.SearchWordCountsFillLease, fill: "search_word_projects",
		doneSQL: `select exists (select from search_word_projects where project_key = 'TAKE' and not listed)
			and exists (select from search_word_counts c where c.project_key = 'TAKE' and c.word = 'test' and c.items = (
				select count(*) from search_items s where s.project_key = 'TAKE' and s.search @@ 'test'::tsquery))`},
	{name: "key-fill", fill: "key_fills", doneSQL: `select count(*) filter (where done_at > started_at) > 0 and bool_and(done_at is not null) from key_fills`},
	{name: "meaning-vectors-fill", fill: "meaning_vectors_fill", doneSQL: `select done from meaning_vectors_fill`},
	{name: "anchor-artifact-spelling-fill", fill: "anchor_artifact_spelling_fill", doneSQL: `select done from anchor_artifact_spelling_fill`},
	{name: "settlement-resumption", doneSQL: `select not exists (select from doc_settlements_pending where artifact_id = ` + takeoverSettlementDoc + `)`},
	{name: "search-term-stats", doneSQL: `select exists (select from search_term_stats where project_key = 'TAKE' and lexeme = 'zqxpl')`},
	{name: docs.ReferenceExcerptLease, wake: docs.ExcerptsOwedChannel,
		doneSQL: `select exists (select from refs where from_kind = 'artifact' and from_id = ` + takeoverExcerptDoc + `::text and to_kind = 'issue' and to_id = 'TAKE-1' and excerpt_version is not null)`},
	{name: "document-compaction", doneSQL: `select count(*) = 1 from doc_updates where artifact_id = ` + takeoverCompactionDoc},
	{name: docs.BlockTextCompactionLease, fill: "document_block_text_compaction", fenced: true, doneSQL: pastBlockTextShortened},
	{name: "text-tree-fill", fill: "text_tree_rebuild", doneSQL: fmt.Sprintf(`select done from text_tree_rebuild where version = %d`, pmdoc.DisplayTreeVersion)},
	{name: hnswfreeze.Lease},
	{name: embedqueue.ReportLease},
	{name: "edit-notices", wake: docs.EditNoticesChannel,
		doneSQL: `select not exists (select from document_edit_notices where artifact_id = ` + takeoverNoticeDoc + `) and exists (select from events where issue_key = 'TAKE-4' and type = 'artifact.human_edited' and payload->>'artifact_id' = (` + takeoverNoticeDoc + `)::text)`},
	{name: docs.BlockIndexLease, doneSQL: `select exists (select from document_block_versions where artifact_id = ` + takeoverBlockDoc + ` and version is not null and store_owed_at is null)`},
	{name: docs.MovedPostsLease},
	{name: docs.ObjectNodesLease, doneSQL: `select exists (select from graph_nodes where kind = 'artifact' and id = ` + takeoverNodelessDoc + `)`},
	{name: docs.RefsFormsLease, doneSQL: `select not exists (select from refs_forms_owed where kind = 'artifact' and id = ` + takeoverFormsDoc + `)`},
	{name: "issue-ask-repair", doneSQL: `select exists (select from asks where issue_key = 'TAKE-3' and state = 'resolved')`},
	{name: "webhook-redelivery"},
	{name: cireconcile.Lease, fenced: true},
	{name: cireconcile.VerifyLease},
	{name: mergeStateHold, otherTest: "TestMergeStateHoldHasOneHolder"},
	{name: "merge-window-reconcile", unitTest: "TestARunOfAHolderThatLostItsLeaseKeepsItsSuccessorsQueue"},
	{name: "merge-window-github-readiness-repair", unitTest: "TestAReadinessRepairASiblingHoldsRunsOnceTheLeaseIsFree"},
	{name: "merge-window-github-readiness-sweep", unitTest: "TestAReadinessSweepASiblingHoldsRunsOnceTheLeaseIsFree"},
	{name: "merge-window", unitTest: "TestALostPublicationLeaseCannotOverwriteItsSuccessor"},
	{name: "delivery-reconcile", fenced: true, doneSQL: `select exists (select from delivery_settings where last_reconcile_at is not null and last_error is null)`},
	{name: "delivery-pull-replay", otherTest: pullTakeoverTest},
	{name: "delivery-consumer-" + consumernames.DispatchDeliveryDurable},
	{name: "delivery-intake-" + consumernames.DispatchDeliveryDurable, fenced: true, durable: consumernames.DispatchDeliveryDurable,
		doneSQL: `select exists (select from pull_request_heads where repo = 'acme/deploy' and number = 9 and state = 'merged')`},
	{name: "delivery-consumer-" + bus.DispatchPullRequestDurable, otherTest: pullTakeoverTest},
	{name: "delivery-intake-" + bus.DispatchPullRequestDurable, otherTest: pullTakeoverTest, doneSQL: pullTakeoverDone},
	{name: ciRecordWatchHold, otherTest: "TestAWorkerWithNoAppKeyTakesTheCIRecordWatchOfAKilledOne"},
	{name: "delivery-intake-" + envoybustest.DispatchCICopiesPosition, pull: envoybustest.DispatchCICopiesPosition,
		doneSQL: `select exists (select from ci_event_positions where durable = '` + envoybustest.DispatchCICopiesPosition + `' and last_applied_seq > 0)`},
	{name: "delivery-intake-" + cievidence.ReceiptsDurable, otherTest: "TestAChangeOfHolderBindsTheReceiptsDurableAndNeverDeletesIt"},
	{name: "delivery-intake-" + cievidence.NotificationsDurable, otherTest: "TestAChangeOfHolderBindsTheNotificationsDurableAndNeverDeletesIt"},
	{name: takeoverPushHold, doneSQL: duePushSent},
	{name: "delivery-consumer-" + envoybustest.DispatchLegionStateDurable},
	{name: "delivery-intake-" + envoybustest.DispatchLegionStateDurable, fenced: true, durable: envoybustest.DispatchLegionStateDurable,
		doneSQL: `select exists (select from legion_observations where project = 'TAKE' and issue_key = 'TAKE-1' and field = 'phase' and value = '"implementing"')`},
	{name: "check-states:", doneSQL: `select not exists (select from check_states_owed where issue_key in ('TAKE-2', 'TAKE-5'))`},
	{name: "suggestion-outcomes", doneSQL: `select not exists (select from request_keys where idempotency_key = 'takeover-expired') and not exists (select from dpop_proofs where jti = 'takeover-expired')`},
	{name: conversations.DeliveryResumeLease, doneSQL: `select exists (select from comment_deliveries d join comments c on c.id = d.comment_id where c.body = 'Owed at takeover' and d.state = 'failed')`},
	{name: "server-processes", doneSQL: `select not exists (select from server_processes where commit = 'takeover-stale')`},
	{name: "search-items-worker", otherTest: "TestTheSearchQueueDrainsWithinItsBoundAfterTheProcessHoldingItsBatchStops"},
	{name: "version-words:", otherTest: "TestAVersionWhoseBuilderStoppedGetsItsWordsFromAnotherOne"},
	{name: "search-index-compaction", otherTest: "TestAStepFrozenBeforeItsCommitLosesItsSessionAndTheLease"},
	{name: "search-index-compaction-end", otherTest: "TestAStepThatSeveralProcessesFindWaitedForGetsOneCancel"},
	{name: "search-index-write-out", otherTest: "TestAStepFrozenBeforeItsCommitLosesItsSessionAndTheLease"},
	{name: "search-item-lengths", otherTest: "TestOneSessionAtATimeCountsTheLengthsAndNoneSoonAfterAnother"},
	{name: "search-pages-warm", otherTest: "TestAPassOverTheSearchPagesCutShortIsLeftToTheNext"},
	{name: "parent-status-repair-once-ready", otherTest: bootRepairTakeoverTest},
	{name: "retire-plain-refresh-tokens", otherTest: bootRepairTakeoverTest},
	{name: "rewrite-links", otherTest: bootRepairTakeoverTest},
}

func (row workerTakeover) passRan() lineWant {
	return logLine(leaseRan).where("lease beginning "+strconv.Quote(row.name), func(line dispatchlog.Line) bool {
		lease, _ := line.Field("lease")
		return strings.HasPrefix(lease, row.name)
	})
}

func TestEveryLeaseAndHoldOfTheWorkerHasATakeoverRow(t *testing.T) {
	t.Parallel()
	found := make(map[string]int)
	for _, row := range workerTakeovers {
		found[row.name]++
	}
	for _, job := range jobs {
		if job.roles&workerRole == 0 {
			continue
		}
		if len(job.callers) != 0 && len(job.duties) == 0 {
			t.Errorf("worker job %q reserves lease callers but declares no lease or hold", job.name)
		}
		for _, name := range job.duties {
			if found[name] != 1 {
				t.Errorf("worker job %q: %d takeover rows for %q, want one", job.name, found[name], name)
			}
			delete(found, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		t.Errorf("takeover row %q has no worker lease or hold", name)
	}
}

//carry:part worker_takeover_rig_multiprocess_test.go

const resumingSettleDelay = 500 * time.Millisecond

//carry:part worker_takeover_rig_multiprocess_test.go

// TestASurvivingWorkerTakesEveryLeaseAndHoldOfAKilledOne freezes C before the work that it has to leave
// undone is committed, and kills it once that work is in place. A frozen process renews no hold, so the
// test renews C's in its place just before the kill. D then meets what a worker killed at its work
// leaves, however long the steps between the two signals take.
//
//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestASurvivingWorkerTakesEveryLeaseAndHoldOfAKilledOne(t *testing.T) {
	dispatchSlots.reserve(t, 3)
	database := storetest.Open(t)
	natsServer, natsURL := multiprocessNATS(t)
	makeCIStateBucket(t, natsURL)
	nc := testnats.Connect(t, natsURL)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	push := webpushtest.New(t)
	rig := workerTakeoverRig{
		t: t, database: database, js: js, ci: ciStateBucket(t, natsURL),
		bindingRig: &dispatchPair{database: database, natsServer: natsServer},
		bindings:   make(map[string]durableBinding),
		pulls:      make(map[string]durableHold),
		pushDevice: push.Subscribe(t),
	}
	listener := startFakeListener(t, resumeSession)
	architecture := startArchitectureGitHub(t, takeoverArchitecture, map[string]map[string]string{
		takeoverArchitecture: {"queue.md": "---\ntitle: Queue\n---\nThe queue.\n"},
	})
	github, webhook := takeoverGitHub(t, architecture.server.URL)
	options := dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey, SettleDelay: time.Hour}
	a := startTaggedRole(t, database, "takeover-a", "api,rooms", options)
	a.waitHealthy(t)
	roleProcessID(t, a)
	rig.seed(a)
	a.Terminate(t)
	a.WaitExit(t, "seeding the worker takeover fixtures")
	gate := rig.holdFillCursors()

	options.Env = github
	maps.Copy(options.Env, listener.processEnv())
	maps.Copy(options.Env, pushSenderEnv(t, push))
	for _, name := range []string{
		"DISPATCH_TEST_LEASE_INTERVAL", "DISPATCH_TEST_CI_RECONCILE_INTERVAL",
		"DISPATCH_TEST_REDELIVERY_INTERVAL", "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL",
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL", "DISPATCH_TEST_PROCESS_HEARTBEAT", "DISPATCH_TEST_HNSW_FREEZE_INTERVAL",
	} {
		options.Env[name] = "2s"
	}
	options.Env["DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	options.Env["DISPATCH_MEANING_FILL_DUTY"] = "1"
	options.Env["DISPATCH_TEXT_FILL_PAUSE_BACKENDS"] = "100"
	options.SettleDelay = resumingSettleDelay
	options.OwnProcessGroup = true
	c := startTaggedRole(t, database, takeoverWorkerC, "worker", options)
	c.waitHealthy(t)
	roleProcessID(t, c)
	rig.outboxC = roleLogFields(t, c, "dispatch outbox: took the publisher hold")["instance"]

	firstRevision := rig.requestVerify()
	for _, row := range workerTakeovers {
		t.Run("C/"+row.name, func(t *testing.T) {
			rig := rig
			rig.t = t
			switch {
			case row.unitTest != "":
				requireMergeWindowOff(t, c)
				t.Logf("no merge-window GraphQL fixture; covered by %s", row.unitTest)
			case row.otherTest != "":
				t.Logf("covered by %s", row.otherTest)
			case row.pull != "":
				rig.pulls[row.pull] = rig.awaitPullHold(c, row.pull)
			case row.fill != "":
				rig.waitForFillLock(row, c, takeoverWorkerC)
			case row.durable != "":
				reading := testwait.ReadingContext(t)
				rig.bindings[row.durable] = testwait.Until(t, "C to bind "+row.durable, func() (durableBinding, bool) {
					bind := readDurableBinding(reading, rig.bindingRig, js, row.durable)
					failOnAnswer(t, bind.err)
					return bind, bind.bound() && len(deliveryOutcomeFor(c, row.durable).bound) > 0
				})
			case row.name == outboxPublisherHold:
				testwait.Eventually(t, "C's live outbox hold", func() bool {
					return workerHoldIs(t, database, row.name, rig.outboxC)
				})
			case row.wake != "":
				rig.wakeAfterPass(c, row)
			case row.name == takeoverPushHold:
				testwait.Eventually(t, "C's live push sender hold", func() bool { return rig.holder(takeoverPushHold) != "" })
			default:
				testwait.Eventually(t, "C to log a completed pass", func() bool {
					return c.loggedLine(row.passRan())
				})
				switch row.name {
				case cireconcile.Lease:
					awaitCIReconcileHeadRecord(t, rig.ci, cirecord.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA))
				case cireconcile.VerifyLease:
					testwait.Eventually(t, "C to answer the first verify request", func() bool { return rig.verified(firstRevision) })
				}
			}
		})
	}
	if t.Failed() {
		t.FailNow()
	}
	if rig.pushC = rig.holder(takeoverPushHold); rig.pushC == "" {
		t.Fatal("C, the one worker, holds no live push sender hold")
	}
	testwait.Eventually(t, "C's Legion intake to have read the starting state", func() bool {
		return rig.sqlBool(`select exists (select from legion_reads where project = 'TAKE' and ok)`)
	})

	seed := rig.stageOwedWork()
	frozenAt := rig.freeze(c)
	rig.cancelStagedWaiters(testwait.Context(t), seed, c, takeoverWorkerC)
	if err := seed.Commit(testwait.Context(t)); err != nil {
		t.Fatalf("commit the work C leaves behind: %v", err)
	}
	ciKey := cirecord.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
	if err := rig.ci.Purge(ciKey); err != nil {
		t.Fatalf("purge C's CI reconcile record before SIGKILL: %v", err)
	}
	fail := webhook.Record(githubtest.Attempt{GUID: "takeover-redelivery", Event: "push", Payload: []byte(`{}`)},
		"", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Minute))
	revision := rig.requestVerify()
	rig.publishIntakes()
	held := make(map[string]string)
	for _, row := range workerTakeovers {
		switch {
		case row.fill != "":
			if !rig.fillHeld(row, c, takeoverWorkerC) || !rig.fillPending(row) {
				t.Fatalf("%s: C no longer holds the lock over an unfinished fill", row.name)
			}
		case row.durable != "":
			info := testwait.Until(t, row.name+"'s durable to count a pending message", func() (*natsgo.ConsumerInfo, bool) {
				info := rig.consumer(row.durable)
				return info, info.NumPending+uint64(info.NumAckPending) > 0
			})
			before := rig.bindings[row.durable]
			if info.Config.DeliverSubject != before.subject {
				t.Fatalf("%s: the durable with a pending message is no longer bound to C's subject: %+v", row.name, info)
			}
			held[row.name] = before.hold.holder
		case row.pull != "":
			testwait.Until(t, row.name+"'s durable to count an undelivered message", func() (*natsgo.ConsumerInfo, bool) {
				info := rig.ciCopyConsumer()
				return info, info.NumPending > 0
			})
			held[row.name] = rig.pulls[row.pull].holder
		case row.name == outboxPublisherHold:
			held[row.name] = rig.outboxC
		case row.name == takeoverPushHold:
			if owed, sent := rig.sqlBool(duePushOwed), len(push.Requests()); !owed || sent != 0 {
				t.Fatalf("%s: before SIGKILL the due delivery is owed: %t, and %d pushes were sent, want it owed and none sent", row.name, owed, sent)
			}
			held[row.name] = rig.pushC
		}
		if row.doneSQL != "" && rig.sqlBool(row.doneSQL) {
			t.Fatalf("%s: its work was already done before SIGKILL", row.name)
		}
	}
	if _, err := rig.ci.Get(ciKey); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("ci-reconcile record %s was not absent before SIGKILL: %v", ciKey, err)
	}
	if rig.verified(revision) || len(webhook.Requests()) != 0 {
		t.Fatal("the verify or redelivery work was already done before SIGKILL")
	}
	rig.renewInPlaceOfC(frozenAt, held)

	d := startTaggedRole(t, database, takeoverWorkerD, "worker", options)
	killed := c.signal(t, syscall.SIGKILL)
	c.WaitExit(t, "SIGKILL")
	rig.requireHoldsAfterKill(d, killed)
	d.waitHealthy(t)
	roleProcessID(t, d)
	dInstance := roleRegistryInstance(t, database, d)
	rig.appendClose()
	for _, row := range workerTakeovers {
		if row.fill != "" {
			rig.waitForFillLock(row, d, takeoverWorkerD)
		}
	}
	if err := gate.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("release the fills' progress rows: %v", err)
	}
	for _, row := range workerTakeovers {
		if row.wake != "" {
			rig.wakeAfterPass(d, row)
		}
	}
	for _, row := range workerTakeovers {
		t.Run("D/"+row.name, func(t *testing.T) {
			rig := rig
			rig.t = t
			switch {
			case row.unitTest != "":
				requireMergeWindowOff(t, d)
				return
			case row.otherTest != "":
				return
			case row.name == takeoverPushHold:
				testwait.Eventually(t, "D to send the due push delivery", func() bool { return rig.sqlBool(row.doneSQL) })
				requireOneDuePush(t, push, rig.pushDevice)
				if holder := rig.holder(takeoverPushHold); holder == "" || holder == rig.pushC {
					t.Fatalf("the live push sender hold after the send is %q, want D's and not C's %q", holder, rig.pushC)
				}
				return
			case row.name == cireconcile.Lease:
				awaitCIReconcileHeadRecord(t, rig.ci, ciKey)
				testwait.Eventually(t, "D to record a completed CI reconcile pass", func() bool {
					return rig.sqlBool(`select exists (select from ci_reconcile_passes where instance = $1 and outcome = 'complete' and heads >= 1)`, dInstance)
				})
			case row.name == "webhook-redelivery":
				testwait.Eventually(t, "D to request exactly the failed delivery", func() bool {
					return slices.Equal(webhook.Requests(), []int64{fail.ID})
				})
			case row.name == cireconcile.VerifyLease:
				testwait.Eventually(t, "D to answer the waiting verify request", func() bool {
					return rig.verified(revision)
				})
				next := rig.requestVerify()
				testwait.Eventually(t, "D to answer the next verify request", func() bool {
					return rig.verified(next)
				})
			case row.durable != "" || row.pull != "":
				testwait.Eventually(t, "D to acknowledge the durable's pending message", func() bool {
					info := rig.ciCopyConsumer()
					if row.durable != "" {
						info = rig.consumer(row.durable)
					}
					return info.NumPending == 0 && info.NumAckPending == 0
				})
			}
			if row.doneSQL != "" {
				testwait.Eventually(t, "D to finish the pending work", func() bool {
					return rig.sqlBool(row.doneSQL)
				})
			}
			if row.name == "document-compaction" {
				if !rig.sqlBool(`select max(version) = $1 from doc_updates where artifact_id = `+takeoverCompactionDoc, rig.compactionHead) {
					t.Fatalf("compaction did not retain head version %d", rig.compactionHead)
				}
			}
			if row.durable == "" && row.pull == "" && row.name != outboxPublisherHold {
				want := 1
				if row.fill == "" && row.wake == "" && row.name != cireconcile.VerifyLease && !strings.HasPrefix(row.name, "delivery-consumer-") {
					want = 2
				}
				testwait.Eventually(t, fmt.Sprintf("D to complete %d %s passes after the kill", want, row.name), func() bool {
					var completed int
					for _, line := range d.linesMatching(row.passRan()) {
						if !lineTime(t, line).Before(killed.Truncate(time.Millisecond)) {
							completed++
						}
					}
					return completed >= want
				})
			}
			if row.fenced {
				testwait.Eventually(t, "D to move the generation past C's", func() bool {
					return rig.sqlBool(`select coalesce((select generation >= 2 from duty_lease_generations where name = $1), false)`, row.name)
				})
			}
		})
	}
}

//carry:part worker_takeover_rig_multiprocess_test.go

type workerTakeoverRig struct {
	t              *testing.T
	database       *store.Store
	js             natsgo.JetStreamContext
	ci             natsgo.KeyValue
	bindingRig     *dispatchPair
	bindings       map[string]durableBinding
	pulls          map[string]durableHold
	outboxC        string
	pushDevice     webpushtest.Subscription
	pushC          string
	compactionHead int64
}

//carry:part worker_takeover_rig_multiprocess_test.go

type workerAloneRow struct {
	job       jobID
	wait      time.Duration
	seed      func(*workerAloneRig)
	after     func(*workerAloneRig)
	check     func(*workerAloneRig)
	unitTests []string
}

var workerAloneWork = []workerAloneRow{
	{job: jobKeywordFill, seed: (*workerAloneRig).seedKeywordFill, check: workerAloneSQL(`select
		(select event_id from search_text_versions_fill where id = 1) >=
		(select max(id) from events where type = 'comment.created' and issue_key = 'ACME-1')
		and exists (select from search_text_versions where issue_key = 'ACME-1')`)},
	{job: jobOutboxPublisher, wait: 6 * time.Second, seed: (*workerAloneRig).seedOutbox, check: (*workerAloneRig).checkOutbox},
	{job: jobNATSAccess, unitTests: []string{"TestReadyzNamesARefusedRoleReply"}},
	{job: jobEmbeddingQueue, wait: 5 * time.Second, check: workerAloneSQL(`select exists (
		select from embeddings where kind = 'issue' and id = 'ACME-1' and embedding is not null and model <> '' and embedded_at is not null)`)},
	{job: jobKeyFill, wait: 5 * time.Second, seed: (*workerAloneRig).seedKeyFill, check: workerAloneSQL(
		`select count(*) filter (where done_at > started_at) > 0 and bool_and(done_at is not null) from key_fills`)},
	{job: jobSessionTuples, wait: 5 * time.Second, seed: (*workerAloneRig).seedSessionTuples, check: workerAloneSQL(
		`select not exists (select from session_tuple_marks)`)},
	{job: jobItemClaimMarks, seed: (*workerAloneRig).seedItemClaimMarks, check: workerAloneSQL(`select
		exists (select from pull_request_heads where repo = 'acme/alone' and number = 41 and item_claims_unread is false)
		and not exists (select from pull_request_item_claim_marks where repo = 'acme/alone' and number = 41)`)},
	{job: jobMeaningVectorsFill, seed: (*workerAloneRig).seedMeaningVectorsFill, check: workerAloneSQL(`select done from meaning_vectors_fill`)},
	{job: jobMeaningVectorIndexBuild, unitTests: []string{
		"TestMeaningVectorIndexPassBuildsAfterPartitionListFailure",
		"TestMeaningVectorIndexesWaitForFillAndRepairLeftovers",
	}},
	{job: jobMeaningVectorPrewarm, unitTests: []string{
		"TestThePrewarmStartsOnceTheFillIsDoneWithTheArmsOff",
		"TestAPrewarmReadsTheRowsAWalkReads",
	}},
	{job: jobSearchItemsWorker, wait: time.Second, after: (*workerAloneRig).seedLiveSearch, check: (*workerAloneRig).checkLiveSearch},
	{job: jobFileTextExtractor, seed: (*workerAloneRig).seedFileText, check: workerAloneSQL(`select exists (
		select from file_text f join artifacts a on a.id = f.artifact_id
		where a.slug = 'alone.txt' and f.number = 1 and f.state = 'text' and f.text = 'A file the worker reads.')`)},
	{job: jobSearchCounts, seed: (*workerAloneRig).seedSearchCounts, check: workerAloneSQL(`select
		(select done from search_items_bm25_terms_fill)
		and exists (select from search_items_bm25_terms where kind = 'comment' and id = '` + bm25OwedItem + `')
		and exists (select from search_word_projects where project_key = 'ACME' and not listed)
		and exists (select from search_word_counts where project_key = 'ACME' and word = 'zqxpl')`)},
	{job: jobAnchorArtifactSpellingFill, seed: (*workerAloneRig).seedAnchorArtifactSpellingFill, check: workerAloneSQL(`select done from anchor_artifact_spelling_fill`)},
	{job: jobSearchIndexBuild, unitTests: []string{"TestABootOnALargeSearchTableBuildsTheSearchIndexesWhileItServes"}},
	{job: jobIndexRetirement, seed: (*workerAloneRig).seedRetiredIndexes, check: workerAloneSQL(
		`select to_regclass('public.embeddings_cosine') is null`)},
	{job: jobSearchIndexCompaction, wait: 5 * time.Second, seed: (*workerAloneRig).seedSearchSegments, check: workerAloneSQL(
		`select (bm25_level_counts('search_items_bm25_ask'))[1] < 9`)},
	{job: jobSearchIndexWriteOut, wait: 5 * time.Second, seed: (*workerAloneRig).seedSearchNotes, check: workerAloneSQL(
		`select not exists (select from search_items_unwritten where id like 'noted-%')`)},
	{job: jobSearchPagesWarm, unitTests: []string{
		"TestAProcessWithTheOneKeywordListReadsTheSearchPages",
		"TestTheSearchPagesAreReadOnceForEachStartOfTheDatabase",
	}},
	{job: jobSearchIndexReport, check: (*workerAloneRig).checkSearchIndexReport},
	{job: jobMergeWindowJournalPrune, seed: (*workerAloneRig).seedMergeWindowJournal, check: workerAloneSQL(`select
		not exists (select from merge_window_events where repo = 'acme/alone')
		and not exists (select from merge_window_dispatch_changes where issue = 'ACME-1' and source_id = 'alone')`)},
	{job: jobSettlementResumption, seed: (*workerAloneRig).seedSettlement, check: (*workerAloneRig).checkSettlement},
	{job: jobTermStatisticsRefresh, check: workerAloneSQL(`select
		exists (select from search_term_totals where project_key = 'ACME' and items > 0)
		and exists (select from search_term_stats where project_key = 'ACME' and lexeme = 'zqxpl' and ndoc = 1)`)},
	{job: jobSearchItemLengths, check: workerAloneSQL(`select exists (select from search_item_lengths where kind = 'comment' and items > 0 and words > 0)`)},
	{job: jobTaskProgressReconciliation, check: workerAloneSQL(`select exists (
		select from issues where key = 'ACME-2' and tasks_done = 1 and tasks_total = 2 and tasks_version = 1)`)},
	{job: jobReferenceExcerptReconciliation, seed: (*workerAloneRig).seedExcerpt, check: (*workerAloneRig).checkExcerpt},
	{job: jobCompactionSweep, seed: (*workerAloneRig).seedCompaction, check: (*workerAloneRig).checkCompaction},
	{job: jobBlockTextCompaction, seed: func(r *workerAloneRig) { seedPastBlockText(r.exec, "ACME-1") }, check: workerAloneSQL(pastBlockTextShortened)},
	{job: jobSearchCoverageReport, check: (*workerAloneRig).checkCoverageReport},
	{job: jobSearchUpkeep, check: workerAloneSQL(`select activated_at is not null from search_upkeep_state where id`)},
	{job: jobSearchUpkeepRecount, unitTests: []string{"TestTheHeadRecountRepairsCountsAndWindowAges"}},
	{job: jobDisplayTreeFill, seed: (*workerAloneRig).seedDisplayTrees, check: (*workerAloneRig).checkDisplayTrees},
	{job: jobVersionPass, wait: 2 * time.Second, seed: (*workerAloneRig).seedVersionPass, check: workerAloneSQL(`select exists (
		select from artifact_versions v join artifacts a on a.id = v.artifact_id join artifact_version_forms f on f.version_id = v.id
		where a.slug = 'version-pass' and v.number = 1 and v.markdown is null and f.text_form = 2
			and artifact_version_text(v.artifact_id, v.number) = 'The older version.')`)},
	{job: jobGraphCopy, seed: (*workerAloneRig).seedGraphCopy, check: workerAloneSQL(`select exists (
		select from table_copies where copy = 'graph_stores' and proved_at is not null)
		and exists (select from graph_nodes where kind = 'priority' and id = 'of-before-the-copy')`)},
	{job: jobVersionWords, wait: time.Second, seed: (*workerAloneRig).seedVersionWords, check: workerAloneSQL(`select
		not exists (select from artifact_versions where search is null and mime is null)
		and exists (select from document_search d join artifacts a on a.id = d.artifact_id
			where a.slug = 'version-words' and d.search = document_version_words('A text that waits for its words.'))`)},
	{job: jobHNSWFreeze, check: (*workerAloneRig).checkHNSWFreeze, unitTests: []string{
		"TestHNSWFreezeRunsOneVacuumAcrossTwoServerProcesses",
		"TestTheFirstFreezePassNamesEveryHNSWTableAndItsAge",
	}},
	{job: jobEditNotices, seed: (*workerAloneRig).seedEditNotice, check: (*workerAloneRig).checkEditNotice},
	{job: jobBlockIndexReconciliation, seed: (*workerAloneRig).seedBlockIndex, check: (*workerAloneRig).checkBlockIndex},
	{job: jobObjectNodes, check: workerAloneSQL(`select exists (select from block_index_event_cursors where object_nodes_finished_at is not null)`)},
	{job: jobRefsFormsReconciliation, seed: (*workerAloneRig).seedRefsForms, check: (*workerAloneRig).checkRefsForms},
	{job: jobTextLinksCopy, check: workerAloneSQL(`select copied_at is not null and compared_at is not null from table_copies where copy = 'text_links'`)},
	{job: jobTextEditionsCopy, check: workerAloneSQL(`select copied_at is not null and compared_at is not null from table_copies where copy = 'text_editions'`)},
	{job: jobKeptCounts, seed: (*workerAloneRig).seedKeptCount, check: (*workerAloneRig).checkKeptCount},
	{job: jobTableSizes, check: (*workerAloneRig).checkTableSizes},
	{job: jobAccessLosses, seed: (*workerAloneRig).seedAccessLoss, check: (*workerAloneRig).checkAccessLoss},
	{job: jobIssueAskRepair, wait: 2 * time.Second, after: (*workerAloneRig).seedAsk, check: workerAloneSQL(`select exists (
		select from asks where issue_key = 'ACME-3' and state = 'resolved' and resolution->>'kind' = 'withdrawn')`)},
	{job: jobGitHubReadsCopy, seed: (*workerAloneRig).seedGitHubReads, check: (*workerAloneRig).checkGitHubReads},
	{job: jobWebhookRedelivery, wait: 2 * time.Second, seed: (*workerAloneRig).seedRedelivery, check: (*workerAloneRig).checkRedelivery},
	{job: jobCIReconcile, wait: 2 * time.Second, seed: (*workerAloneRig).seedCI, check: (*workerAloneRig).checkCI},
	{job: jobCIVerify, unitTests: []string{
		"TestAReadyHeadIsPublishedByTheFirstVerifyPassAfterItsRequest",
		"TestTheVerifyLoopTakesItsLeaseAtEveryPassToListTheReadRequests",
	}},
	{job: jobMergeStateReads, seed: (*workerAloneRig).seedMergeState, check: (*workerAloneRig).checkMergeState},
	{job: jobMergeWindowReconcile, unitTests: []string{
		"TestWindowReconcileReadsGitHubsCapturedAnswers",
		"TestAPullRequestNoEventReachedGetsItsHeadRow",
		"TestGitHubReadinessRepair",
		"TestGitHubReadinessSweepScheduleKeepsOnlyCompleteCoverage",
	}},
	{job: jobMergeWindow, unitTests: []string{
		"TestEventsRecomputeTouchedVerdicts",
		"TestReconcileFindsALostEvent",
	}},
	{job: jobMergeBot, unitTests: []string{"TestMergeBotStagingRuntime"}},
	{job: jobMergeGroupCancel, unitTests: []string{"TestMergeGroupCancelInTwoDispatchProcesses"}},
	{job: jobPushSender, seed: (*workerAloneRig).seedPush, check: (*workerAloneRig).checkPush},
	{job: jobArchitectureImport, seed: (*workerAloneRig).seedArchitecture, check: (*workerAloneRig).checkArchitecture},
	{job: jobGitHubRateReading, check: (*workerAloneRig).checkRateReading},
	{job: jobHorizonObserver, check: (*workerAloneRig).checkHorizonObserver, unitTests: []string{"TestHorizonLagRisesWhileAnOlderWriterHoldsAndClears"}},
	{job: jobDeliveryReconcile, seed: (*workerAloneRig).seedDeliverySettings, check: (*workerAloneRig).checkDeliveryReconcile},
	{job: jobDeployFanOut, seed: (*workerAloneRig).seedDeployFanOut, check: workerAloneSQL(`select
		(select count(*) from events where type = 'deploy.recorded' and issue_key = 'ACME-9'
			and payload->>'repo' = 'acme/fan-out' and payload->>'program' = 'worker-alone') = 1
		and exists (select from deploys where repo = 'acme/fan-out' and program = 'worker-alone'
			and fanned_out_at is not null and fan_out_cursor is null)`)},
	{job: jobDeliveryIntakes, wait: 5 * time.Second,
		after: (*workerAloneRig).publishDelivery, check: (*workerAloneRig).checkDeliveryIntakes},
	{job: jobLegionIntake, wait: 5 * time.Second, seed: (*workerAloneRig).seedLegionIntake,
		after: (*workerAloneRig).publishLegion, check: (*workerAloneRig).checkLegionIntake},
	{job: jobSuggestionOutcomeSweep, wait: time.Minute, seed: (*workerAloneRig).seedSuggestion, check: (*workerAloneRig).checkSuggestion},
	{job: jobCheckStates, seed: (*workerAloneRig).seedCheckStates, check: workerAloneSQL(`select not exists (
		select from check_states_owed where issue_key = 'ACME-2')`), unitTests: []string{
		"TestAMarkWrittenBeforeTheSettlerStartsIsSettledByItsPassAtStart",
		"TestTwoWritersAndTheSettlerEndWithThePublishedStateDispatchComputes",
	}},
	{job: jobMaintenanceSweep, wait: 2 * time.Second, seed: (*workerAloneRig).seedMaintenance, check: workerAloneSQL(`select
		not exists (select from request_keys where idempotency_key = 'worker-alone-expired')
		and not exists (select from dpop_proofs where jti = 'worker-alone-expired')`)},
	{job: jobDeliveryResume, wait: 2 * time.Second, seed: (*workerAloneRig).seedResume, check: (*workerAloneRig).checkResume},
	{job: jobRegistryPrune, wait: 2 * time.Second, seed: (*workerAloneRig).seedRegistry, check: (*workerAloneRig).checkRegistry},
	{job: jobEventStoreMigrations, unitTests: []string{
		"TestDispatchAppliesTheEventStoreAtBoot",
		"TestRunTriesAgainUntilARunAppliesEveryMigration",
		"TestAStoreWithNoSnapshotWaitsForTheMigrations",
	}},
	{job: jobOwedIndexBuild, seed: (*workerAloneRig).seedOwedIndex, check: workerAloneSQL(`select
		exists (select from schema_migrations where version = 20261231110458)
		and exists (select from pg_index where indexrelid = to_regclass('public.graph_tuples_person_nodes_in')
			and indisvalid and indisready and indislive)`)},
	{job: jobBootRepairs, seed: (*workerAloneRig).seedPlainRefreshToken, check: (*workerAloneRig).checkTokenRepair,
		unitTests: []string{"TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled"}},
	{job: jobCIIntake, after: (*workerAloneRig).publishCICopy, check: (*workerAloneRig).checkCIIntake},
	{job: jobTesterWaitNotices, seed: (*workerAloneRig).seedTesterWait, check: (*workerAloneRig).checkTesterWait, unitTests: []string{
		"TestATesterReportStillWaitingAtTenMinutesTellsTheArchitectOnce",
		"TestATesterReportWithNoCheckSetToldTheArchitectNoneNamesItsChecks",
		"TestATesterWaitPassLeavesABusyIssueAfterItsBound",
		"TestATesterReportDecidedEarlyOrNoLongerLiveGetsNoWaitNotice",
	}},
}

func TestEveryWorkerJobHasAWorkerAloneRow(t *testing.T) {
	t.Parallel()
	found := make(map[string]int)
	for _, row := range workerAloneWork {
		if row.check == nil && len(row.unitTests) == 0 {
			t.Errorf("worker-alone row %q: want a result check, named unit tests or both", jobs[row.job].name)
		}
		found[jobs[row.job].name]++
	}
	for _, job := range jobs {
		if job.roles == roles.All || job.roles&workerRole == 0 {
			continue
		}
		if found[job.name] != 1 {
			t.Errorf("worker job %q: %d worker-alone rows, want one", job.name, found[job.name])
		}
		delete(found, job.name)
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		t.Errorf("worker-alone row %q has no worker job", name)
	}
}

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestAWorkerAloneDoesTheWorkOfEachLoop(t *testing.T) {
	dispatchSlots.reserve(t, 1)
	binary := cmdtest.BuildStamped(t, "envoy-dispatch-worker-alone", workerAloneBuild, serverTag)
	db := storetest.Open(t)
	natsServer, natsURL := multiprocessNATS(t)
	makeCIStateBucket(t, natsURL)
	conn := testnats.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	listener := startFakeListener(t, resumeSession)
	architecture := startArchitectureGitHub(t, takeoverArchitecture, map[string]map[string]string{
		takeoverArchitecture: {"queue.md": "---\ntitle: Queue\n---\nThe queue.\n"},
	})
	architecture.holdBlobs(takeoverArchitecture)
	pulls := newMergedPullRequestFake()
	rate := &serverRateGitHub{graphQLReset: time.Now().Add(time.Hour).Unix(), coreResetReady: make(chan struct{})}
	env, webhook := workerGitHub(t, architecture.server.URL, pulls, rate)
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
	defer cancel()
	r := workerAloneRig{
		t: t, ctx: ctx, db: db, listener: listener, conn: conn, js: js, ci: ciStateBucket(t, natsURL),
		natsServer: natsServer, webhook: webhook, pulls: pulls, push: webpushtest.New(t),
		told: new(atomic.Pointer[cipherwire.AccessLosses]),
	}
	r.seedIssues()
	for _, row := range workerAloneWork {
		if row.seed != nil {
			row.seed(&r)
		}
	}
	maps.Copy(env, devEmbedderOptions.Env)
	maps.Copy(env, listener.quickSweepEnv())
	maps.Copy(env, pushSenderEnv(t, r.push))
	maps.Copy(env, r.serveAccessLosses())
	for _, name := range []string{
		"DISPATCH_TEST_LEASE_INTERVAL", "DISPATCH_TEST_CI_RECONCILE_INTERVAL", "DISPATCH_TEST_REDELIVERY_INTERVAL",
		"DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD", "DISPATCH_TEST_INDEX_BUILD_RETRY", "DISPATCH_TEST_VERSION_PASS_INTERVAL",
		"DISPATCH_TEST_TABLE_COPY_INTERVAL",
	} {
		env[name] = "2s"
	}
	env["DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	env["DISPATCH_MEANING_FILL_DUTY"] = "1"
	env["DISPATCH_SEARCH_KEYWORD_MEAN"] = "live"
	env["DISPATCH_TEXT_FILL_PAUSE_BACKENDS"] = "100"
	for _, name := range []string{"DISPATCH_TEST_RECONCILE_AT_START", "DISPATCH_TEST_CI_RECONCILE_AT_START"} {
		env[name] = "1"
	}
	r.p = startTaggedRole(t, db, "worker-alone", "worker", dispatchOptions{Binary: binary, NATSURL: natsURL, Env: env, SettleDelay: resumingSettleDelay})
	r.p.waitHealthy(t)
	if fields := roleLogFields(t, r.p, roleBootLog); fields["roles"] != "worker" {
		t.Fatalf("started roles %q, want worker alone", fields["roles"])
	}
	r.instance = roleRegistryInstance(t, db, r.p)
	t.Run(jobs[jobGitHubReadsCopy].name, func(t *testing.T) {
		r := r.forRow(t, 0)
		defer r.cancel()
		defer architecture.releaseHeld()
		r.checkGitHubReads()
	})
	for _, row := range workerAloneWork {
		if row.after != nil {
			t.Run(jobs[row.job].name+" seed after boot", func(t *testing.T) {
				r := r.forRow(t, row.wait)
				defer r.cancel()
				row.after(&r)
			})
		}
	}
	check := func(t *testing.T, row workerAloneRow) {
		if len(row.unitTests) != 0 {
			t.Logf("what this rig cannot run is covered by %s", strings.Join(row.unitTests, ", "))
		}
		if row.check == nil {
			return
		}
		r := r.forRow(t, row.wait)
		defer r.cancel()
		row.check(&r)
	}
	usesEventGap := func(job jobID) bool { return job == jobSuggestionOutcomeSweep }
	t.Run("startup and live work", func(t *testing.T) {
		for _, row := range workerAloneWork {
			if row.job == jobGitHubReadsCopy || usesEventGap(row.job) {
				continue
			}
			t.Run(jobs[row.job].name, func(t *testing.T) {
				check(t, row)
			})
		}
	})
	t.Run("event cursor fence", func(t *testing.T) {
		fence := r.forRow(t, 2*time.Minute)
		defer fence.cancel()
		fence.waitSQL(`select event_id > 0 from suggestion_outcome_cursor`)
		fence.openEventGap()
		fence.checkHeldCursors()
		if err := fence.lowTx.Commit(fence.ctx); err != nil {
			t.Fatalf("commit the lower event %d: %v", fence.low, err)
		}
		r.high = fence.high
		for _, row := range workerAloneWork {
			if usesEventGap(row.job) {
				t.Run(jobs[row.job].name, func(t *testing.T) {
					check(t, row)
				})
			}
		}
	})
}

type workerAloneRig struct {
	t          *testing.T
	ctx        context.Context
	cancel     context.CancelFunc
	db         *store.Store
	p          *dispatchProcess
	instance   string
	listener   *fakeListener
	conn       *natsgo.Conn
	natsServer *testnats.Server
	js         natsgo.JetStreamContext
	ci         natsgo.KeyValue
	webhook    *githubtest.Webhook
	pulls      *mergedPullRequestFake
	push       *webpushtest.Service
	pushDevice webpushtest.Subscription
	told       *atomic.Pointer[cipherwire.AccessLosses]

	settlement, compaction, excerpt, editNotice, blockIndex, refsForms string
	compactionHead                                                     int64
	lowTx                                                              pgx.Tx
	low, high                                                          int64
	outboxIDs                                                          []int64
	subs                                                               []*natsgo.Subscription
	redelivery                                                         int64
	owed                                                               deliveryUnderTest
	unsendable                                                         string
	keptAsk                                                            string
}

//carry:part worker_alone_rig_multiprocess_test.go

//carry:part worker_alone_documents_multiprocess_test.go

//carry:part worker_alone_deliveries_multiprocess_test.go

//carry:part worker_alone_documents_multiprocess_test.go

//carry:part worker_alone_deliveries_multiprocess_test.go

//carry:part worker_alone_documents_multiprocess_test.go

//carry:part worker_alone_deliveries_multiprocess_test.go

//carry:part worker_alone_documents_multiprocess_test.go

//carry:part worker_alone_deliveries_multiprocess_test.go

//carry:part roles_rooms_multiprocess_test.go

//carry:part roles_serving_multiprocess_test.go

//carry:part role_sweeps_multiprocess_test.go

//carry:part worker_fills_multiprocess_test.go
