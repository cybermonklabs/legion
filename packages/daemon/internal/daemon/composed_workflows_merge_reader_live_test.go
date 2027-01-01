//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const namedMergeReaderRefusal = "the named-merge rollout is fenced"

//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestNamedMergeSelectionWaitsForCompatibleDispatchReaders(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	oldBinary, oldRoot := os.Getenv(qrefsOldDispatchEnv), os.Getenv(qrefsOldRootEnv)
	if oldBinary == "" || oldRoot == "" {
		t.Fatal("the proof requires the earlier Dispatch binary and its source tree")
	}
	q := newQrefsRun(t, oldBinary, oldRoot)
	q.old = q.oldProcess()
	t.Cleanup(func() { q.old.stop() })
	q.old.start()
	q.process("before-named-merges", "start", q.old, nil)
	if q.digest(q.old.binary) == q.digest(q.f.board.binary) {
		t.Fatal("both Dispatch processes use the same binary")
	}

	f := q.f
	issue := q.issue("A named merge waits for the work it delivers", "in_progress")
	f.home.addLabel(issue.Key, asPerson, "legion")
	team := composedTeam{rig: f.home}
	before := q.planCount(issue.Key)
	id := uuid.NewString()
	body := map[string]any{
		"source": "default", "generation": 1, "merge_mode": "explicit",
		"tasks": []map[string]any{
			{"id": "work", "role": "implementer"},
			{"id": "deliver", "role": "merger", "merge_of": "work"},
			{"id": "consumer", "role": "implementer", "needs": []string{"deliver"}},
		},
	}
	write := f.planRequest("select-with-earlier-reader", team, issue.Key, id, body)
	answer := make(chan composedPlanResponse, 1)
	write.send(answer)
	selected := <-answer
	if selected.err != nil {
		t.Fatal(selected.err)
	}
	q.capture("named-merge-selection-with-earlier-reader", map[string]any{"status": selected.status, "body": json.RawMessage(selected.body)})
	if selected.status == http.StatusOK {
		view := f.workflow("current-reader-after-early-selection", issue.Key)
		if producer := view.slot(t, "work"); producer.Attempt != "" {
			t.Fatalf("the producer started in the scratch issue before the earlier reader could try the merger: %+v", producer)
		}
		if merger := view.slot(t, "deliver"); merger.Ready || merger.Attempt != "" {
			t.Fatalf("the current reader did not hold the merger before its producer reported: %+v", merger)
		}
		status, raw := q.personWrite("read-the-selected-plan-from-earlier-dispatch", q.old.base, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil)
		var earlier dispatch.WorkflowSnapshot
		if status != http.StatusOK || json.Unmarshal(raw, &earlier) != nil || earlier.Plan == nil || earlier.Plan.ID != id {
			t.Fatalf("the earlier reader did not read the selected plan %s: HTTP %d %s", id, status, raw)
		}
		q.capture("named-merge-earlier-read", earlier)
		if at := slices.IndexFunc(earlier.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == "deliver" }); at >= 0 {
			merger := earlier.Tasks[at]
			path := "/api/v2/issues/" + issue.Key + "/tasks/" + url.PathEscape(merger.Key) + "/take"
			client := &http.Client{Transport: signedScratchDaemonTransport(t, f.home.cfg.Project, nil)}
			takeStatus, takeBody := dispatchAnswerWithClient(t, client, q.old.base, http.MethodPost, path, dispatch.TaskTake{
				TeamRun: uuid.NewString(), RequestID: uuid.NewString(), ReadinessRevision: merger.ReadinessRevision,
				DependencyInputs: merger.DependencyInputs,
			}, func(*http.Request) {})
			q.capture("named-merge-earlier-take", map[string]any{"status": takeStatus, "body": json.RawMessage(takeBody)})
			t.Logf("The earlier reader returned ready=%t and take HTTP %d for %s before its producer reported: %s",
				merger.Ready, takeStatus, merger.Key, takeBody)
		}
		t.Fatalf("the selected named-merge graph became visible while an incompatible Dispatch reader could still serve: HTTP %d", selected.status)
	}
	if selected.status != http.StatusBadRequest || qrefsCode(selected.body) != "PLAN_INPUT" ||
		!strings.Contains(string(selected.body), "compatible") || q.planCount(issue.Key) != before {
		t.Fatalf("early named merge selection should refuse without storing a plan: HTTP %d %s", selected.status, selected.body)
	}

	client := &http.Client{Transport: signedScratchDaemonTransport(t, f.home.cfg.Project, nil)}
	legacyPut := func(issue, id string, body map[string]any) (int, []byte) {
		t.Helper()
		return dispatchAnswerWithClient(t, client, q.old.base, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+id,
			body, func(*http.Request) {})
	}
	legacyIssue := q.issue("A legacy plan still accepts exact replay", "in_progress")
	f.home.addLabel(legacyIssue.Key, asPerson, "legion")
	legacyPlan := uuid.NewString()
	legacy := map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "work", "role": "implementer"}}}
	status, original := legacyPut(legacyIssue.Key, legacyPlan, legacy)
	if status != http.StatusOK {
		t.Fatalf("the predecessor did not select the supported legacy plan: HTTP %d %s", status, original)
	}
	status, replay := legacyPut(legacyIssue.Key, legacyPlan, legacy)
	var record struct {
		ID string `json:"id"`
	}
	if status != http.StatusOK || json.Unmarshal(replay, &record) != nil || record.ID != legacyPlan || q.planCount(legacyIssue.Key) != 1 {
		t.Fatalf("the predecessor did not replay the same legacy selection: HTTP %d %s", status, replay)
	}
	stripped := map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{
			{"id": "work", "role": "implementer"},
			{"id": "deliver", "role": "merger"},
			{"id": "consumer", "role": "implementer", "needs": []string{"deliver"}},
		},
	}
	status, refused := legacyPut(issue.Key, id, stripped)
	q.capture("named-merge-refused-earlier-writer", map[string]any{"status": status, "body": string(refused)})
	if status < http.StatusBadRequest || q.planCount(issue.Key) != before {
		t.Fatalf("the predecessor published the graph after dropping merge fields: HTTP %d %s", status, refused)
	}

	var instance string
	if err := q.pool.QueryRow(t.Context(), `select instance::text from public.server_processes
		where not named_merge_reader`).Scan(&instance); err != nil || !strings.Contains(q.old.output.String(), "instance="+instance) {
		t.Fatalf("find the predecessor's incompatible registration: %q, %v", instance, err)
	}
	fence := uuid.NewString()
	var known []string
	if err := q.pool.QueryRow(t.Context(), `select public.begin_named_merge_activation($1)::text[]`, fence).Scan(&known); err != nil ||
		!slices.Equal(known, []string{instance}) {
		t.Fatalf("fence returned %v, want exactly the observed predecessor %s: %v", known, instance, err)
	}
	finish := func(departed []string) bool {
		t.Helper()
		var activated bool
		if err := q.pool.QueryRow(t.Context(), `select public.finish_named_merge_activation($1, $2::text[]::uuid[])`,
			fence, departed).Scan(&activated); err != nil {
			t.Fatal(err)
		}
		return activated
	}
	if finish(known) {
		t.Fatal("activation succeeded while the predecessor was still registered and serving")
	}

	tag, err := q.pool.Exec(t.Context(), `delete from public.server_processes where instance = $1::uuid`, instance)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("remove the predecessor's registry row to reproduce the state after pruning: %d rows, %v", tag.RowsAffected(), err)
	}
	path := "/api/v2/issues/" + issue.Key + "/workflow"
	status, raw := q.personWrite("named-merge-predecessor-after-registry-loss", q.old.base, http.MethodGet, path, nil)
	var earlier dispatch.WorkflowSnapshot
	if status != http.StatusOK || json.Unmarshal(raw, &earlier) != nil || earlier.Plan != nil {
		t.Fatalf("predecessor should still serve the unchanged workflow: HTTP %d %s", status, raw)
	}
	if finish([]string{}) {
		t.Fatal("activation accepted an empty list after the live predecessor's registry row was removed")
	}
	f.selectAs("select-while-predecessor-unregistered", team, issue.Key, id, body, http.StatusBadRequest)
	if q.planCount(issue.Key) != before {
		t.Fatal("a selection changed the stored plan after the predecessor's registry row was removed")
	}

	command := q.old.command
	q.stop("before-named-merges", q.old)
	if command.ProcessState == nil || !command.ProcessState.Exited() || command.ProcessState.ExitCode() != 0 {
		t.Fatalf("the launcher did not observe a clean exit for predecessor PID %d", command.Process.Pid)
	}
	address := fmt.Sprintf("127.0.0.1:%d", q.old.port)
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err == nil {
		_ = conn.Close()
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("the predecessor still has a listener at %s after exit: %v", address, err)
	}
	q.capture("named-merge-predecessor-exit", map[string]any{
		"instance": instance, "pid": command.Process.Pid, "exit": command.ProcessState.ExitCode(),
		"listener": address, "connection_refused": true,
	})
	replica := q.startReplica()
	var compatibleCount int
	if err := q.pool.QueryRow(t.Context(), `select count(*) from public.server_processes where named_merge_reader`).Scan(&compatibleCount); err != nil ||
		compatibleCount != 2 {
		t.Fatalf("the two compatible processes registered %d named-merge readers: %v", compatibleCount, err)
	}
	if !finish(known) {
		t.Fatal("activation refused the exact predecessor after its verified exit")
	}
	var cancelled bool
	if err := q.pool.QueryRow(t.Context(), `select public.cancel_named_merge_activation($1)`, fence).Scan(&cancelled); err != nil || cancelled {
		t.Fatalf("the activated floor could be removed: cancelled=%t, err=%v", cancelled, err)
	}
	var qualifiedNeedsActive bool
	if err := q.pool.QueryRow(t.Context(), `select activated_at is not null from public.qualified_need_activation`).Scan(&qualifiedNeedsActive); err != nil ||
		qualifiedNeedsActive {
		t.Fatalf("named-merge activation touched the qualified-need gate: active=%t, err=%v", qualifiedNeedsActive, err)
	}

	f.selectAs("select-with-compatible-readers", team, issue.Key, id, body, http.StatusOK)
	if q.planCount(issue.Key) != before+1 {
		t.Fatal("the successful selection did not publish one plan")
	}
	status, raw = q.personWrite("named-merge-compatible-replica", replica.base, http.MethodGet, path, nil)
	var compatible dispatch.WorkflowSnapshot
	if status != http.StatusOK || json.Unmarshal(raw, &compatible) != nil || compatible.Plan == nil ||
		compatible.Plan.ID != id || compatible.Plan.MergeMode != dispatch.ExplicitMerges {
		t.Fatalf("the compatible replica did not read the selected named merge: HTTP %d %s", status, raw)
	}
	tasks := compatible.Plan.Tasks
	if len(tasks) != 3 || tasks[0].ID != "work" || tasks[1].ID != "deliver" || tasks[1].MergeOf != "work" ||
		tasks[2].ID != "consumer" || !slices.Equal(tasks[2].Needs, []string{"deliver"}) ||
		len(compatible.Attempts) != 0 || len(compatible.PullRequests) != 0 {
		t.Fatalf("the compatible replica changed the graph or allocated custody before a take: %s", raw)
	}
	for _, want := range []struct {
		id    string
		ready bool
	}{{"work", true}, {"deliver", false}, {"consumer", false}} {
		at := slices.IndexFunc(compatible.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == want.id })
		if at < 0 {
			t.Fatalf("the compatible replica did not return the %s slot: %+v", want.id, compatible.Tasks)
		}
		slot := compatible.Tasks[at]
		if slot.Ready != want.ready || slot.Attempt != "" {
			t.Fatalf("the compatible replica changed %s readiness or started an attempt: %+v", want.id, slot)
		}
	}
	q.startRefused(1, q.oldProcess(), "before-named-merges", namedMergeReaderRefusal)
	if q.planCount(issue.Key) != before+1 {
		t.Fatal("the refused rollback start changed the selected plan")
	}
}
