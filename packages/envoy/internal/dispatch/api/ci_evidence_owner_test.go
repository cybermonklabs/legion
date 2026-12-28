package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestCloseChecksNeedEachNarrowCIEvidenceRule(t *testing.T) {
	t.Parallel()
	options, github := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.ciRecord = newCIRecordRig(t)
	handler, database, _, served := newRegisteredTestServer(t, options)
	probeGitHubOf(t, served, closeCheckRepo)
	issue := issueInRepository(t, handler, "CLOSECI", closeCheckRepo, "Close with canonical CI evidence").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
	head := closeCheckStoredMerge(t, database, issue)
	deliverCIRuns(t, options.ciRecord, closeCheckRepo, head, []map[string]any{completedRun(10022, ciCheckRun, "success")})
	operationalFalsePolicies(t, database, "ci_lane_covers", "ci_lane_head_holds", "ci_receipt_debts")
	for _, relation := range []string{"ci_lane_covers", "ci_lane_head_holds", "ci_receipt_debts"} {
		operationalInvokerSeesNothing(t, served.deps.Store, relation)
	}
	var before string
	if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(i)::text from issues i where key = $1`, issue).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, rule := range []store.OwnerRule{store.OwnerReadsCILaneEvidence, store.OwnerReadsCIReceiptGaps} {
		closeCheckRefusal(t, closeCheckPatch(t, operationalWithoutRule(t, served, rule), issue, "done"),
			http.StatusServiceUnavailable, closeCheckUnreadable, "k1 (unknown, read_failed)")
		var after string
		if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(i)::text from issues i where key = $1`, issue).Scan(&after); err != nil || after != before {
			t.Fatalf("close without %s changed the issue: before=%s after=%s error=%v", rule, before, after, err)
		}
		closeCheckStatus(t, database, issue, "triage", false)
	}
	seedExec(t, database, "hold the merged head until its activation is covered", `insert into ci_lane_head_holds
		(generation, repo, head_sha, held_at, cause_kind, cause_delivery)
		select max(generation), $1, $2, now(), 'check_run', 'close-hidden-hold' from ci_lane_controls where op = 'activate'`, closeCheckRepo, head)
	closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusServiceUnavailable, closeCheckUnreadable,
		"k1 (unknown, read_failed)")
	closeCheckStatus(t, database, issue, "triage", false)
	seedExec(t, database, "cover the merged head's activation", `insert into ci_lane_covers
		(generation, repo, head_sha, covered_at, covered_delivery)
		select max(generation), $1, $2, now(), 'close-hidden-cover' from ci_lane_controls where op = 'activate'`, closeCheckRepo, head)
	otherHead := fmt.Sprintf("%040d", 99)
	seedExec(t, database, "record uncovered dedicated-copy receipts for the merged head and another head", `insert into ci_receipt_debts
		(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at, raw_stream)
		values ($1, 1, $2, 'check_run', 10022, $3, 1, 'close-hidden-receipt', 1, 100, now(), 'ENVOY_CI_COPIES'),
			($1, 1, $4, 'check_run', 10099, $3, 1, 'close-other-head-receipt', 1, 101, now(), 'ENVOY_CI_COPIES')`, closeCheckRepo, head, ciCheckRun, otherHead)
	closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusServiceUnavailable, closeCheckUnreadable,
		"k1 (unknown, read_failed)")
	closeCheckStatus(t, database, issue, "triage", false)
	seedExec(t, database, "cover only the receipt the close reads", `update ci_receipt_debts
		set answered_through = raw_seq where delivery_guid = 'close-hidden-receipt'`)
	requireTaken(t, "close after both operational obligations are covered", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
	requireNoCIReadOfGitHub(t, github, "the close-check operational evidence reads")
}
