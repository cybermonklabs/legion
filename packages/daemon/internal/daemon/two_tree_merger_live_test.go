//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (r *lateCompletionLive) mergerCompletesLate() {
	t := r.t
	earlyRetro := r.armOldRetro()
	retroMark := time.Now()
	architect := r.token(claim.RoleArchitect)
	r.await("the workflow-started architect to register", 2*time.Minute, func() bool {
		return slices.ContainsFunc(r.d.claims(), func(c api.OperatorClaim) bool { return c.Token == architect && c.Session != "" })
	})
	if r.twoTree != nil {
		r.twoTree.observeRegistration(architect, r.twoTree.helper.Contract)
	}
	r.assertPaneBackend(claim.RoleArchitect)
	result, _ := r.repeatCompletion(claim.RoleArchitect, "accept the reviewed issue", map[string]any{"op": "sign_off", "issue": r.key})
	if result.isError {
		t.Fatalf("ordinary-merge-transition: architect sign_off: %s", result.text)
	}
	var oldPanes *twoTreeOldTurn
	legacyRetro := r.twoTreeInputs != nil && r.twoTreeInputs.ViaSupport && r.twoTreeInputs.Old.Contract < 312
	if legacyRetro {
		r.waitPhase(phase.Retro)
		if r.oldSubcase == oldRetroBeforeMerge {
			r.heldTurn(claim.RoleImplementer, phase.Retro, earlyRetro)
			oldPanes = r.upgradeOldPanes(claim.RoleImplementer, earlyRetro)
			r.completeRetainedOldRetro(earlyRetro, oldPanes)
		} else {
			r.oldRetroReported(earlyRetro, retroMark)
		}
	}
	merging := r.waitPhase(phase.Merging)
	switch r.oldSubcase {
	case oldEarlyRetro:
		oldPanes = r.swapOverOldRetro(earlyRetro)
	case oldHeldMerger:
		if !legacyRetro {
			r.oldRetroReported(earlyRetro, retroMark)
		}
	}
	held := r.heldTurn(claim.RoleMerger, phase.Merging, r.mergerCall)
	if held.Pending == nil || held.Pending.Phase != phase.Merging {
		t.Fatalf("merger-run-entry: claim %+v holds no merging task", held)
	}
	if (r.oldSubcase == oldEarlyRetro || r.oldSubcase == oldRetroBeforeMerge) && held.PluginContract != r.twoTreeInputs.Client.Contract {
		t.Fatalf("old-plugins-next-task: the relaunched merger took its merging task on plugin contract %d, want the current %d", held.PluginContract, r.twoTreeInputs.Client.Contract)
	}
	var generation uint64
	var entry int64
	if err := r.st.Pool().QueryRow(context.Background(), `select generation, entry from pending_task_deliveries
		where claim_token = $1 and delivery_id = $2 and phase = $3`, held.Token, held.Pending.ID, phase.Merging).Scan(&generation, &entry); err != nil {
		t.Fatal(err)
	}
	if generation == 0 || entry == 0 || generation != merging.Generation || entry != merging.PhaseEntry {
		t.Fatalf("merger-run-entry: claim %+v run %d entry %d", held, generation, entry)
	}
	r.rollbackLatePaneAtSupport(claim.RoleMerger)
	if r.oldSubcase == oldHeldMerger {
		oldPanes = r.upgradeOldPanes(claim.RoleMerger, r.mergerCall)
		r.note("the early retro's report OLD took, read in the new server's store: %+v", r.reportedRetro())
	}
	if r.twoTreeInputs != nil && r.twoTreeInputs.ViaSupport {
		path := "/legion/v1/issues/" + r.key + "/record?claim=" + url.QueryEscape(string(held.Token))
		status, body := r.d.request(http.MethodGet, path, nil, true)
		var current api.Issue
		if err := json.Unmarshal(body, &current); err != nil || status != http.StatusOK ||
			current.Generation != generation || current.CompletionPhase != phase.Merging {
			t.Fatalf("old-merger-run: GET %s = %d %s, decode %v", path, status, body, err)
		}
		var run json.RawMessage
		if err := r.st.Pool().QueryRow(context.Background(), `select to_jsonb(s) from step_starts s
			where issue = $1 and generation = $2 and entry = $3 and claim = $4 and kind = 'merge'`,
			r.key, generation, entry, held.Token).Scan(&run); err != nil {
			t.Fatal(err)
		}
		r.twoTree.observe("old-merger-run", map[string]any{
			"pane": twoTreePaneEvidence(r.twoTree.pane(held.Token)), "status": status, "record": json.RawMessage(body),
			"generation": generation, "entry": entry, "commit": r.head, "run": run,
		})
	}
	var child struct {
		Key string `json:"key"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "The close waits while this child stays open", "parent": r.key}, http.StatusCreated, &child)
	r.note("real Dispatch child %s holds the close in verifying while the owed merger reports", child.Key)
	r.setGitHubPull(true)
	r.workspaceJJ("new", "-r", r.head)
	if head := r.workspaceJJ("log", "-r", "@-", "--no-graph", "-T", "commit_id"); head != r.head {
		t.Fatalf("merger-commit: %s, want %s", head, r.head)
	}
	payload, err := json.Marshal(map[string]string{"action": "closed", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(r.number), "merged": "true",
		"merge_commit_sha": r.head, "head_sha": r.head, "base_ref": "main", "head_ref": claim.IssueBranch(r.key), "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	event := r.publish(fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), r.number), "github", "late-merger-merged", string(payload))
	r.waitProcessed(event)
	r.waitPhase(phase.Verifying)
	if !r.mergerCompletionOwed() {
		t.Fatal("owed-merger-first-completion: merge reached verifying without MergerCompletionOwed")
	}
	beforeGeneration, beforeEntry := r.mergerReceipt(r.head)
	if beforeGeneration != 0 || beforeEntry != 0 {
		t.Fatalf("owed-merger-first-completion: existing receipt %d:%d", beforeGeneration, beforeEntry)
	}
	r.note("the real merger %s session %s holds run %d entry %d at commit %s; merge recorded, verifying, MergerCompletionOwed=true, no receipt", held.Token, held.Session, generation, entry, r.head)
	if r.rollbackSubcase == "rollback-merger" {
		r.twoTree.observe("rollback-merger-owed", map[string]any{
			"claim": twoTreeClaimEvidence(held), "generation": generation, "entry": entry, "commit": r.head,
			"phase": phase.Verifying, "owed": r.mergerCompletionOwed(),
			"receiptGeneration": beforeGeneration, "receiptEntry": beforeEntry,
		})
	}
	if r.twoTreeInputs != nil && r.twoTreeInputs.ViaSupport {
		r.twoTree.observe("old-merger-owed", map[string]any{
			"claim": twoTreeClaimEvidence(held), "generation": generation, "entry": entry, "commit": r.head,
			"phase": phase.Verifying, "owed": true, "receiptGeneration": beforeGeneration, "receiptEntry": beforeEntry,
		})
	}
	before := r.unrelatedTasks()
	mark := time.Now()
	if r.twoTreeInputs != nil && r.twoTreeInputs.ViaSupport && r.oldSubcase == oldHeldMerger {
		r.releaseOldTurn(oldPanes)
	} else {
		r.mergerCall.release()
	}
	answer := r.mergerCall.awaitResult(t, 2*time.Minute)
	line := r.settledAnswer("the merger's first owed completion", mark, r.token(claim.RoleMerger))
	r.note("merger tool answered (error %t): %s; daemon: %s", answer.isError, answer.text, answeredLine(line))
	if answer.isError || line.Attrs["status"] != float64(http.StatusOK) || line.Attrs["commit"] != r.head || line.Attrs["handoffId"] != "" {
		t.Fatalf("owed-merger-first-completion: %s, tool %+v; want 200 at %s with no fabricated handoff record", answeredLine(line), answer, r.head)
	}
	if r.mergerCompletionOwed() {
		t.Fatal("owed-merger-cleared: first completion left MergerCompletionOwed")
	}
	gotGeneration, gotEntry := r.mergerReceipt(r.head)
	if gotGeneration != generation || gotEntry != entry {
		t.Fatalf("owed-merger-receipt: got %d:%d, want actual run/entry %d:%d", gotGeneration, gotEntry, generation, entry)
	}
	if after := r.unrelatedTasks(); after != before {
		t.Fatalf("unrelated-task-not-moved: before %s; after %s", before, after)
	}
	r.note("first completion cleared the owed mark and recorded receipt %d:%d; unrelated tasks unchanged: %s", gotGeneration, gotEntry, before)
	r.finishOldPaneUpgrade(oldPanes)
	repeat, repeatedAt := r.repeatCompletion(claim.RoleMerger, "report the recorded merger completion again", map[string]any{"op": "handoff_complete", "summary": "The merge is complete; reporting the same completion again."})
	repeated := r.settledAnswer("the merger's recorded repeat", repeatedAt, r.token(claim.RoleMerger))
	if !repeat.isError || repeated.Attrs["status"] != float64(http.StatusConflict) || repeated.Attrs["code"] != "HANDOFF_ALREADY_RECORDED" {
		t.Fatalf("merger-receipt-repeat-fence: %s, tool %+v", answeredLine(repeated), repeat)
	}
	r.run.Run(r.toolTree(claim.RoleMerger), "jj", "new", "-r", r.unpushedCommit)
	other, otherAt := r.repeatCompletion(claim.RoleMerger, "report a merger completion at another commit after its step ended", map[string]any{"op": "handoff_complete", "summary": "An operator task is not a new merge run."})
	refused := r.settledAnswer("the merger's completion at another commit", otherAt, r.token(claim.RoleMerger))
	if !other.isError || refused.Attrs["status"] != float64(http.StatusConflict) || refused.Attrs["code"] != "HANDOFF_NOT_CURRENT_PHASE" {
		t.Fatalf("merger-ended-step-fence: %s, tool %+v", answeredLine(refused), other)
	}
	if r.mergerCompletionOwed() || r.unrelatedTasks() != before {
		t.Fatal("merger-repeat-state-fence: repeat changed owed completion or unrelated tasks")
	}
	if gotGeneration, gotEntry := r.mergerReceipt(r.head); gotGeneration != generation || gotEntry != entry {
		t.Fatalf("merger-repeat-state-fence: receipt moved to %d:%d, want %d:%d", gotGeneration, gotEntry, generation, entry)
	}
	r.note("the same merger completion is HANDOFF_ALREADY_RECORDED; one at another commit after the merger's step ended is HANDOFF_NOT_CURRENT_PHASE; both made one real request and left the receipt")
	if r.rollbackSubcase == "rollback-merger" {
		r.twoTree.captureServerObservations()
		r.twoTree.observe("rollback-merger-completion", map[string]any{
			"claim": twoTreeClaimEvidence(held), "generation": gotGeneration, "entry": gotEntry, "commit": r.head,
			"first": line.Attrs, "repeat": repeated.Attrs, "ended": refused.Attrs, "toolError": answer.isError,
			"toolResult": answer.text, "owed": r.mergerCompletionOwed(), "unrelatedUnchanged": true,
			"repeatToolError": repeat.isError, "endedToolError": other.isError,
		})
	}
	if r.twoTreeInputs != nil && r.twoTreeInputs.ViaSupport {
		r.twoTree.captureServerObservations()
		r.twoTree.observe("old-merger-completion", map[string]any{
			"claim": twoTreeClaimEvidence(held), "generation": gotGeneration, "entry": gotEntry, "commit": r.head,
			"input": r.mergerCall.input, "callID": r.mergerCall.id, "first": line.Attrs, "repeat": repeated.Attrs, "ended": refused.Attrs,
			"toolError": answer.isError, "toolResult": answer.text, "owed": false, "unrelatedUnchanged": true,
			"repeatToolError": repeat.isError, "repeatToolResult": repeat.text, "endedToolError": other.isError, "endedToolResult": other.text,
		})
	}
}

func (r *lateCompletionLive) mergerCompletionOwed() bool {
	var owed bool
	if err := r.st.Pool().QueryRow(context.Background(), `select merger_completion_owed from issues where key = $1`, r.key).Scan(&owed); err != nil {
		r.t.Fatal(err)
	}
	return owed
}

func (r *lateCompletionLive) mergerReceipt(commit string) (uint64, int64) {
	var generation uint64
	var entry int64
	err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		generation, entry, err = record.ReadMergerCompletion(ctx, tx, r.key, r.token(claim.RoleMerger), commit)
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return generation, entry
}

func (r *lateCompletionLive) unrelatedTasks() string {
	// A server-ref store keeps R's schema, which may hold no plan_tasks; issues is in every release.
	ctx := context.Background()
	query := `select to_jsonb(i)::text from issues i where i.key = $1`
	var tasks bool
	if err := r.st.Pool().QueryRow(ctx, `select to_regclass('plan_tasks') is not null`).Scan(&tasks); err != nil {
		r.t.Fatal(err)
	}
	if tasks {
		query += ` union all select * from (select to_jsonb(t)::text from plan_tasks t where t.issue = $1 order by t.generation, t.task) tasks`
	}
	rows, err := r.st.Pool().Query(ctx, query, r.unrelatedKey)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var kept []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			r.t.Fatal(err)
		}
		kept = append(kept, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	if len(kept) == 0 {
		r.t.Fatalf("unrelated-task-not-moved: the store holds no record of unrelated issue %s", r.unrelatedKey)
	}
	return strings.Join(kept, "\n")
}
