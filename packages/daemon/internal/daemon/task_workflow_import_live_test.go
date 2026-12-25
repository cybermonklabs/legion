//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTaskWorkflowImportContinuesAReleasedWriterLive(t *testing.T) {
	const setup = "scripts/e2e/composed-workflows.sh --cases upgrade --seed writers"
	if os.Getenv("LEGION_E2E_TASK_UPGRADE") != "1" {
		t.Skip(setup + " supplies exact earlier writer binaries and live services")
	}
	fixtureenv.Live(t)
	requireHandoffReportInputs(t, setup, "LEGION_E2E_TWO_TREE_INPUT", liveOmpPathEnv, liveNATSURLEnv, "LEGION_TEST_PG_DSN",
		"LEGION_E2E_PREBUILT_ENVOY", "LEGION_E2E_TASK_UPGRADE_DISPATCH")
	input := loadTwoTreeInputs(t)
	switch input.Server.Ref {
	case "legion-v34.1.0":
		if input.Server.Commit != "6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865" || input.Server.Tree != "60d69bceeb87b719c7974917acf60bf62518b3a8" {
			t.Fatal("the v34.1.0 writer has another source identity")
		}
	case "legion-v35.2.2":
		if input.Server.Commit != "a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7" || input.Server.Tree != "e63783ddd43d83223ac2a7487d637cf1d54175dd" {
			t.Fatal("the v35.2.2 writer has another source identity")
		}
	default:
		t.Fatalf("unsupported task import witness %s", input.Server.Ref)
	}
	if input.Server.Commit == input.Client.Commit || input.Old != nil || input.ViaSupport || input.Controls["twoTree"] != "" || input.Controls["rollback"] != "" {
		t.Fatal("this case needs the pinned earlier writer and a separate candidate")
	}
	r := newLateCompletionLive(t, runtime.BackendOmp, input, "task-import", "")
	worker := r.token(claim.RoleImplementer)
	tester := r.token(claim.RoleTester)
	r.heldTurn(claim.RoleImplementer, phase.Implementing, r.implementerCall)
	original := r.twoTree.pane(worker)
	previous := legacyImplementationBefore(r)
	var run string
	for id, open := range previous {
		if open {
			if run != "" {
				t.Fatal("the earlier writer has two open implementation attempts")
			}
			run = id
		}
	}
	if run == "" || original.Session == "" {
		t.Fatal("the earlier writer did not leave a live, published implementation attempt")
	}
	origin, err := url.Parse(r.dispatch.base)
	if err != nil {
		t.Fatal(err)
	}
	beforeCommit := make(chan struct{}, 1)
	afterCommit := make(chan struct{}, 1)
	var arm atomic.Int32
	proxy := httputil.NewSingleHostReverseProxy(origin)
	isImport := func(req *http.Request) bool {
		return req.Method == http.MethodPut && req.URL.Path == "/api/v2/issues/"+r.key+"/workflow/import"
	}
	proxy.ModifyResponse = func(reply *http.Response) error {
		if isImport(reply.Request) && reply.StatusCode == http.StatusOK && arm.Load() == 2 {
			select {
			case afterCommit <- struct{}{}:
			default:
			}
			<-reply.Request.Context().Done()
			return reply.Request.Context().Err()
		}
		return nil
	}
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if isImport(req) && arm.Load() == 1 {
			select {
			case beforeCommit <- struct{}{}:
			default:
			}
			<-req.Context().Done()
			return
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(relay.Close)
	h := r.twoTree
	t.Cleanup(h.stop)
	h.stop()
	previousDispatch := r.dispatch.binary
	candidateDispatch := os.Getenv("LEGION_E2E_TASK_UPGRADE_DISPATCH")
	oldDigest, newDigest := twoTreeDigest(t, previousDispatch), twoTreeDigest(t, candidateDispatch)
	if oldDigest == newDigest || !r.dispatch.stop() {
		t.Fatal("the earlier Dispatch writer did not stop before changing to the candidate binary")
	}
	r.dispatch.binary = candidateDispatch
	r.dispatch.start()
	h.cfg.DispatchURL = relay.URL
	boot := func() { r.d = h.boot(input.Client, input.Client, nil) }
	read := func() dispatch.WorkflowSnapshot {
		var snapshot dispatch.WorkflowSnapshot
		r.dispatch.user(http.MethodGet, "/api/v2/issues/"+r.key+"/workflow", nil, http.StatusOK, &snapshot)
		return snapshot
	}
	startedTester := func() bool {
		return slices.ContainsFunc(r.d.claims(), func(c api.OperatorClaim) bool { return c.Token == tester && c.Session != "" })
	}
	arm.Store(1)
	boot()
	testwait.ReceiveWithin(t, time.Minute, "the import request before Dispatch", "the request must leave the upgraded daemon", beforeCommit)
	if got := read(); len(got.Attempts) != 0 || startedTester() || !sameRollbackPane(original, h.pane(worker)) {
		t.Fatalf("candidate made work or replaced the original process before import: %+v", got.Attempts)
	}
	r.implementerCall.release()
	if result := r.implementerCall.awaitResult(t, time.Minute); result.isError {
		t.Fatalf("the original worker could not retain its report: %s", result.text)
	}
	staged, err := store.ReadTaskWorkflowReports(t.Context(), r.st.Pool(), r.key)
	if err != nil || len(staged) != 1 || staged[0].Attempt != run || staged[0].Session != original.Session || staged[0].Launch != original.Claim.Generation {
		t.Fatalf("report staged under another attempt or session: %+v, error %v", staged, err)
	}
	if len(r.dispatch.handoffs(r.key)) != 0 || startedTester() {
		t.Fatal("the report or a successor appeared before the issue import committed")
	}
	h.stop()
	arm.Store(2)
	boot()
	testwait.ReceiveWithin(t, time.Minute, "the reply of the committed import", "Dispatch must commit before the reply is interrupted", afterCommit)
	committed := read()
	if !slices.ContainsFunc(committed.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == run && a.Report == nil }) || startedTester() {
		t.Fatalf("the committed import did not retain just the original unreported attempt: %+v", committed.Attempts)
	}
	localStage, err := store.ReadTaskWorkflowImport(t.Context(), r.st.Pool(), r.key)
	if err != nil || localStage.Imported {
		t.Fatalf("the daemon marked an unreceived import as complete: %+v, error %v", localStage, err)
	}
	h.stop()
	paused, _, err := r.st.Pause(t.Context(), store.PauseRequest{
		Project: r.cfg.Project, By: store.PauseActor{Kind: store.PauseByOperator},
		At: time.Now(), Reason: "Keep new starts held during import recovery", StopRow: pause.StopRow,
	})
	if err != nil {
		t.Fatal(err)
	}
	arm.Store(0)
	boot()
	var kept *report.Receipt
	r.await("Dispatch to accept the retained report of the original worker", time.Minute, func() bool {
		for _, a := range read().Attempts {
			if a.ID == run && a.Report != nil {
				kept = a.Report
				return true
			}
		}
		return false
	})
	if !kept.ForLaunch(r.key, run, original.Claim.Generation, original.Session) || kept.Commit != r.head || len(r.dispatch.handoffs(r.key)) != 1 {
		t.Fatalf("Dispatch did not keep one result for the original attempt: %+v", kept)
	}
	h.stop()
	boot()
	standing, open, err := r.st.OpenPause(t.Context(), r.cfg.Project)
	if err != nil || !open || standing.ID != paused.ID || startedTester() {
		t.Fatalf("the original project pause did not hold across the two candidate boots: %+v, %t, %v", standing, open, err)
	}
	for _, a := range read().Attempts {
		if a.ID == run && a.Report != nil && a.Report.ID == kept.ID && len(r.dispatch.handoffs(r.key)) == 1 {
			body, err := json.MarshalIndent(map[string]any{"complete": true, "writer": input.Server.Commit,
				"candidate": input.Client.Commit, "attempt": run, "session": original.Session, "launch": kept.Launch,
				"receipt": kept.ID, "commit": kept.Commit, "boots": h.bootCount, "pause": standing.ID,
				"writerDispatch": oldDigest, "candidateDispatch": newDigest}, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			writeProofFile(t, filepath.Join(filepath.Dir(os.Getenv("LEGION_E2E_TWO_TREE_INPUT")), "task-import-complete.json"), string(body)+"\n")
			return
		}
	}
	t.Fatal("the next boot lost or replaced the original report")
}
