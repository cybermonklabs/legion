package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *doneByChecksRig) mergeStatusShown() {
	t := r.t
	t.Helper()
	var shown string
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, "Dispatch's status of "+r.key+" after its merge", func() bool {
		var err error
		shown, err = r.dispatchStatus(r.key)
		return err == nil && shown != "" && shown != "retro"
	})
	t.Logf("Dispatch shows %s %s after its merge", r.key, shown)
}

func (r *doneByChecksRig) documentVersions(issue, slug string) int {
	r.t.Helper()
	_, numbers, err := r.documentListing(issue, slug)
	if err != nil {
		r.t.Fatalf("read the documents of %s: %v", issue, err)
	}
	return len(numbers)
}

func (r *doneByChecksRig) awaitCloseMessage(issue string) {
	t := r.t
	t.Helper()
	opening := fmt.Sprintf("A person closed %s before the checks of its goal closed it.", issue)
	var why error
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
		var queued int
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2`,
			issue, string(record.OutboxKindDispatchMessage)).Scan(&queued); err != nil {
			why = err
			return false
		}
		if queued != 0 {
			why = fmt.Errorf("the outbox still holds %d notice rows of %s", queued, issue)
			return false
		}
		notices, err := r.daemonNotices(issue)
		if err != nil {
			why = err
			return false
		}
		if slices.ContainsFunc(notices, func(body string) bool { return strings.HasPrefix(body, opening) }) {
			return true
		}
		why = fmt.Errorf("Dispatch holds %d notices of the daemon on %s, none of them the close's", len(notices), issue)
		return false
	}) {
		t.Fatalf("the notice of the person's close of %s: %v", issue, why)
	}
	t.Logf("Dispatch holds the notice of the person's close of %s, and the outbox holds no notice row of it", issue)
}

func (r *doneByChecksRig) forgetMerge(issue string) map[record.DesignStep]record.DesignGate {
	t := r.t
	t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update issues set merge_number = null, merge_head = null, merge_sha = null, merge_base = null,
			merge_repo = null, merged_at = null where key = $1`, issue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from pull_requests where issue = $1`, issue); err != nil {
			return err
		}
		var err error
		gates, err = record.NewStore().GatesOf(ctx, tx, issue)
		return err
	}); err != nil {
		t.Fatalf("take the merge snapshot and the pull request of %s out of the store: %v", issue, err)
	}
	history := r.mergeHistoryOf(issue)
	evidence := history.Evidence
	if history.Class != record.MergeHistoryAnswered || evidence.Snapshot || evidence.MergedRow || evidence.PullRequest != nil || !evidence.MergeOnlyCheck ||
		evidence.Merge.Number != doneByChecksPull || evidence.Merge.SHA != doneByChecksMergeCommit {
		t.Fatalf("%s's merge history with no snapshot and no pull request is %s from %+v, want ANSWERED by its production check of #%d alone",
			issue, history.Class, evidence, doneByChecksPull)
	}
	if spec, held := gates[record.DesignStepSpec]; !held || spec.ApprovedVersion == nil {
		t.Fatalf("%s's gates after its close are %+v, want its spec gate approved", issue, gates)
	}
	t.Logf("%s holds no merge snapshot and no pull request: its merge history is %s by its production check of #%d at %s, and its spec gate stands at %+v",
		issue, history.Class, evidence.Merge.Number, evidence.Merge.SHA, gates[record.DesignStepSpec])
	return gates
}

func (r *doneByChecksRig) mergeHistoryOf(issue string) record.MergeHistoryRow {
	r.t.Helper()
	var history record.MergeHistoryRow
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		history, err = record.NewStore().MergeHistoryOf(ctx, tx, issue)
		return err
	}); err != nil {
		r.t.Fatalf("read the merge history of %s: %v", issue, err)
	}
	return history
}

func (r *doneByChecksRig) gatesOf(issue string) map[record.DesignStep]record.DesignGate {
	r.t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		gates, err = record.NewStore().GatesOf(ctx, tx, issue)
		return err
	}); err != nil {
		r.t.Fatalf("read the gates of %s: %v", issue, err)
	}
	return gates
}

func (r *doneByChecksRig) openRequest(issue string) (record.Defect, bool) {
	r.t.Helper()
	var open []record.Defect
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		open, err = r.records.OpenDefects(ctx, tx, issue)
		return err
	}); err != nil {
		r.t.Fatalf("read the open reasons of %s: %v", issue, err)
	}
	for _, defect := range open {
		if defect.Kind == record.DefectKindRequest {
			return defect, true
		}
	}
	return record.Defect{}, false
}

func (r *doneByChecksRig) controllerRequest(issue string) int {
	t := r.t
	t.Helper()
	session := r.controllerSession
	r.dispatch.stop()
	r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+r.cfg.Project)
	r.dispatch.start()
	broker := sharedScratchBroker()
	identity := broker.withDaemonIdentity(nil)
	cfg := config.Config{Project: r.cfg.Project, DispatchURL: r.dispatch.base, DispatchTokenBroker: true}
	transport, err := settledDispatch(t.Context(), cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the test's controller publisher: %v", err)
	}
	daemon := daemonDispatchClient(cfg, transport, "")
	binding, err := daemon.PutProjectController(t.Context(), r.cfg.Project, dispatch.ProjectControllerPublication{
		StatusSession: &session, Revision: 1,
	})
	if err != nil || binding.StatusSession == nil || *binding.StatusSession != session {
		t.Fatalf("publish the controller status binding: %+v, %v", binding, err)
	}
	if code, posted := r.agent(http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body":  "Reopened after an early close: the widgets report no merge on main. The early-close table of this project records it.",
		"actor": map[string]string{"kind": "session", "id": session},
	}); code != http.StatusCreated {
		t.Fatalf("the controller's comment on %s = %d %s, want 201", issue, code, posted)
	}
	reading := scratchIssueOf(t, r.dispatch.base, issue)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := broker.mint(session, r.cfg.Project, false, keyThumbprint(t, key))
	client := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	_, from := r.standIn.requestsSince(0)
	status, body := dispatchAnswerWithClient(t, client, r.dispatch.base, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"status": "todo", "expected_sequence": reading.LastSeq}, func(request *http.Request) {
			request.Header.Set("Authorization", "DPoP "+token)
		})
	var written scratchIssue
	if err := json.Unmarshal(body, &written); err != nil || status != http.StatusOK || written.Status != "todo" || written.LastSeq <= reading.LastSeq {
		t.Fatalf("the controller's Dispatch todo on %s = %d %s (%v), want todo after %d", issue, status, body, err, reading.LastSeq)
	}
	r.awaitApplied("the controller's Dispatch todo", issue, func(event doneByChecksEvent) bool {
		return event.Seq == written.LastSeq && event.Type == "issue.updated"
	})
	return from
}

func (g *doneByChecksGitHub) prepareRepairBranch(branch string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	base := g.refs["main"]
	g.refs[branch] = base
	return base
}
