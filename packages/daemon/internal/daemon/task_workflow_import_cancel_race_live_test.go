//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTaskWorkflowImportCancellationLosesTheArtifactRaceLive sends the plan holder's valid cancellation of
// the only authored task of a running plan that the legion-v35.2.2 writer selected before the upgrade,
// while another writer holds the issue's Dispatch write lock and selects a different artifact at the
// same numeric version. The stale cancellation must get 409 and the new selection must survive.
func TestTaskWorkflowImportCancellationLosesTheArtifactRaceLive(t *testing.T) {
	runCancelRace(t, taskWorkflowImportInput(t, "legion-v35.2.2"))
}

const (
	cancelRaceWaiting = `select coalesce(min(l.pid), 0) from pg_locks l join pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and not l.granted and l.objsubid = 2 and a.wait_event_type = 'Lock'
			and l.database = (select oid from pg_database where datname = current_database())
			and l.classid = x'4F574E52'::int::oid and l.objid = hashtext($1)::oid`
	cancelRaceLocks = `select coalesce(jsonb_agg(jsonb_build_object('pid', l.pid, 'classid', l.classid::bigint,
			'objid', l.objid::bigint, 'granted', l.granted, 'mode', l.mode, 'wait_event_type', a.wait_event_type,
			'query', left(a.query, 160)) order by l.pid, l.granted desc), '[]'::jsonb)
		from pg_locks l left join pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and l.database = (select oid from pg_database where datname = current_database())
			and l.classid in (x'4F574E52'::int::oid, x'54524545'::int::oid)`
)

type cancelRacePut struct {
	path    string
	request []byte
	status  int
	answer  []byte
	done    bool
}

type cancelRaceRelay struct {
	mu   sync.Mutex
	path string
	puts []*cancelRacePut
}

func (relay *cancelRaceRelay) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPut || !strings.HasPrefix(req.URL.Path, relay.path) {
			next.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			http.Error(w, "read the plan write", http.StatusBadGateway)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		if !bytes.Contains(body, []byte(`"cancellations"`)) {
			next.ServeHTTP(w, req)
			return
		}
		put := &cancelRacePut{path: req.URL.Path, request: body}
		relay.mu.Lock()
		relay.puts = append(relay.puts, put)
		relay.mu.Unlock()
		req.Header.Del("Accept-Encoding")
		answer := &answerRecorder{ResponseWriter: w}
		next.ServeHTTP(answer, req)
		relay.mu.Lock()
		put.status, put.answer, put.done = answer.status, append([]byte(nil), answer.plain()...), true
		if put.status == 0 {
			put.status = http.StatusOK
		}
		relay.mu.Unlock()
	})
}

func (relay *cancelRaceRelay) count() int {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	return len(relay.puts)
}

func (relay *cancelRaceRelay) since(mark int) []cancelRacePut {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	puts := make([]cancelRacePut, 0, len(relay.puts)-mark)
	for _, put := range relay.puts[mark:] {
		puts = append(puts, *put)
	}
	return puts
}

func runCancelRace(t *testing.T, input *twoTreeInputs) {
	t.Helper()
	ctx := t.Context()
	writerInput := *input
	writerInput.Old = &writerInput.Server
	t.Setenv(lateCompletionDispatchBinary, testbuild.EnvoyBinary(t, "./cmd/dispatch"))
	r := newLateCompletionLive(t, runtime.BackendOmp, &writerInput, "cancel-race", "")
	readRateLaneLive(t, r.js)
	out := filepath.Join(filepath.Dir(os.Getenv("LEGION_E2E_TWO_TREE_INPUT")), "cancel_race")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	architect, implementer := r.token(claim.RoleArchitect), r.token(claim.RoleImplementer)
	r.heldTurn(claim.RoleImplementer, phase.Implementing, r.implementerCall)
	first := r.twoTree.pane(implementer)
	main := r.head
	work, sibling := cancelImportRevisions(t, r)
	if work == main || sibling == work {
		t.Fatalf("the reported work %s must be a distinct revision beside main %s and the sibling %s", work, main, sibling)
	}
	asked := 0
	deliver := func(held bool, call map[string]any) *paneCall {
		t.Helper()
		asked++
		marker := fmt.Sprintf("CANCEL-RACE-%d", asked)
		r.await("the architect to stand between turns", paneReady, func() bool {
			current, _, found := r.listedClaim(architect)
			return found && current.Session != "" && freeForAnOperatorTask(current)
		})
		armed := r.panes[architect].arm(marker, call, held)
		r.legionClaims("deliver", "--claim", string(architect), "--task", marker+": act on "+r.key+" with the legion tool.")
		return armed
	}
	act := func(call map[string]any) toolResult {
		t.Helper()
		result := deliver(false, call).awaitResult(t, 2*time.Minute)
		r.note("architect legion %v answered (error %t): %s", call["op"], result.isError, result.text)
		return result
	}
	stepForm := ":::plan_task{#" + cancelImportTask + " steps=\"implementer\"}\nImplement the change " + r.key + " asks for.\n:::\n"
	upload := func(name string) string {
		t.Helper()
		var uploaded struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		r.dispatch.user(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts", map[string]any{"name": name, "content": stepForm},
			http.StatusCreated, &uploaded)
		return uploaded.Artifact.ID
	}
	edit := func(artifact, label string, ops []map[string]string) int {
		t.Helper()
		var saved struct {
			Version struct {
				Number int `json:"number"`
			} `json:"version"`
		}
		r.dispatch.user(http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{"ops": ops}, http.StatusOK, &saved)
		r.note("%s saved document %s version %d", label, artifact, saved.Version.Number)
		return saved.Version.Number
	}
	removal := []map[string]string{{"op": "delete", "block": cancelImportTask}}
	marking := []map[string]string{{"op": "insert", "after": "end",
		"markdown": ":::plan_task{#" + cancelImportTask + " role=\"implementer\" merges=\"true\"}\nImplement the change " + r.key + " asks for.\n:::\n"}}
	doc := upload("plan.md")
	if stopped := act(map[string]any{"op": "stop_task", "issue": r.key, "task": cancelImportTask}); stopped.isError {
		t.Fatalf("the released architect could not stop task %s: %s", cancelImportTask, stopped.text)
	}
	r.implementerCall.input = map[string]any{"op": "look"}
	r.implementerCall.release()
	ended := r.implementerCall.awaitResult(t, 2*time.Minute)
	r.note("the stopped implementer ended its held turn (error %t): %s", ended.isError, ended.text)
	restarted := r.panes[implementer].arm("Phase: implementing.", r.implementation(), true)
	registered := act(map[string]any{"op": "register_plan", "issue": r.key, "artifactId": doc, "version": 1})
	var selected api.PlanRegisterResponse
	if registered.isError || json.Unmarshal([]byte(registered.text), &selected) != nil || selected.Plan.Version != 1 ||
		len(selected.Plan.Tasks) != 1 || selected.Plan.Tasks[0].ID != cancelImportTask ||
		!slices.Equal(selected.Plan.Tasks[0].Steps, []string{string(claim.RoleImplementer)}) {
		t.Fatalf("the released writer did not select version 1 with the one authored task: %s", registered.text)
	}
	restarted.awaitReached(t, paneReady)
	original := r.twoTree.pane(implementer)
	if original.Session == first.Session || original.Claim.PluginContract != input.Server.Contract {
		t.Fatalf("the released writer did not restart task %s on its own plugin: first %s, now %+v", cancelImportTask, first.Session, original.Claim)
	}
	writeTaskImportEvidence(t, out, "task-import-released-plan.json", map[string]any{
		"issue": r.key, "writer": input.Server.Commit, "artifact": doc, "registered": json.RawMessage(registered.text),
		"session": original.Session, "launch": original.Claim.Generation, "main": main, "work": work, "sibling": sibling,
	})

	remote := &cancelImportRemote{git: filepath.Join(t.TempDir(), "archive.git")}
	r.run.Run(filepath.Dir(remote.git), "git", "clone", "--bare", "--no-hardlinks", "--quiet", filepath.Join(filepath.Dir(r.home), "origin.git"), remote.git)
	r.run.Run(remote.git, "git", "update-ref", "refs/heads/main", main)
	r.run.Run(remote.git, "git", "update-ref", "refs/tags/"+cancelImportTag, work)
	h := r.twoTree
	t.Cleanup(h.stop)
	h.stop()
	provider, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	opened := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	if _, err := provider.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, head_before_sha,
			attribution_complete, read_via, facts_at)
		values ($1, $2, $3, $4, 'main', 'open', $5, 'title_body', $6, $7, $8, $8, 18, '', null, null, true, null, $8)`,
		liveRepo, r.number, work, claim.IssueBranch(r.key), r.key, r.key+" "+r.title,
		fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, r.number), opened); err != nil {
		t.Fatal(err)
	}
	if err := provider.Close(ctx); err != nil {
		t.Fatal(err)
	}
	github := cancelImportGitHub(t, r, remote, &cancelImportPull{r: r, id: int64(810000 + r.number), main: main, work: work, opened: opened})
	if !r.dispatch.stop() {
		t.Fatal("the earlier Dispatch writer did not stop before changing to the candidate binary")
	}
	cancelImportCoveredRelease(t, r.dispatch.scratchDispatch)
	r.dispatch.binary = os.Getenv("LEGION_E2E_TASK_UPGRADE_DISPATCH")
	r.dispatch.env = append(r.dispatch.env,
		"DISPATCH_GITHUB_API_BASE="+github,
		"DISPATCH_APP_CLIENT_ID=Iv1.scratch",
		"DISPATCH_APP_PEM_B64="+scratchAppKey(t),
		"DISPATCH_TEST_HOOKS=1",
		"DISPATCH_TEST_RECONCILE_AT_START=1",
		"DISPATCH_CREATE_HELD_PLAN_FIELDS=on",
	)
	origin, err := url.Parse(r.dispatch.base)
	if err != nil {
		t.Fatal(err)
	}
	race := &cancelRaceRelay{path: "/api/v2/issues/" + r.key + "/plans/"}
	relay := httptest.NewServer(race.wrap(httputil.NewSingleHostReverseProxy(origin)))
	t.Cleanup(relay.Close)
	r.dispatch.acceptProofsAt(relay.URL)
	h.cfg.DispatchURL = relay.URL
	r.d = h.boot(input.Client, input.Client, nil)
	r.await("the candidate to import the running plan", 2*time.Minute, func() bool {
		stage, err := store.ReadTaskWorkflowImport(ctx, r.st.Pool(), r.key)
		if err != nil {
			t.Fatal(err)
		}
		return stage.Imported
	})
	read := func() (cancelImportView, cancelImportSlot) {
		t.Helper()
		var view cancelImportView
		r.dispatch.user(http.MethodGet, "/api/v2/issues/"+r.key+"/workflow", nil, http.StatusOK, &view)
		at := slices.IndexFunc(view.Tasks, func(slot cancelImportSlot) bool { return slot.ID == cancelImportTask })
		if view.Plan == nil || at < 0 {
			t.Fatalf("the workflow of %s holds no selected plan or no slot %s: plan %+v, slots %+v", r.key, cancelImportTask, view.Plan, view.Tasks)
		}
		return view, view.Tasks[at]
	}
	restarted.release()
	if result := restarted.awaitResult(t, 2*time.Minute); result.isError {
		t.Fatalf("the restarted implementer could not report its work: %s", result.text)
	}
	var before cancelImportView
	var slot cancelImportSlot
	r.await("Dispatch to keep the report of the imported attempt", 2*time.Minute, func() bool {
		before, slot = read()
		attempt, found := taskAttemptOf(before.WorkflowSnapshot, slot.Attempt)
		return found && attempt.Report != nil
	})
	reported, _ := taskAttemptOf(before.WorkflowSnapshot, slot.Attempt)
	if before.Plan.Version == nil || *before.Plan.Version != 1 || before.Plan.ArtifactID == nil || *before.Plan.ArtifactID != doc ||
		len(before.Plan.Tasks) != 1 || before.Plan.Tasks[0].ID != cancelImportTask || reported.Report.Commit != work ||
		reported.Delivered || len(reported.Launches) != 1 || reported.Launches[0].Session != original.Session ||
		reported.Launches[0].Number != uint64(original.Claim.Generation) {
		t.Fatalf("the import did not keep version 1 running with the unmerged report of its one launch: plan %+v, attempt %+v", before.Plan, reported)
	}
	imported := slot

	r.note("%s", r.legionClaims("stop", "--claim", string(architect)))
	r.await("the released plan holder to retire", 2*time.Minute, func() bool {
		return claimHeldIn(r.claim(architect), supervise.StateQueued, nil)
	})
	r.note("%s", r.legionClaims("retry", "--claim", string(architect), "--fresh-session"))
	var holder string
	r.await("the candidate to relaunch the plan holder on its own plugin", paneReady, func() bool {
		current, _, found := r.listedClaim(architect)
		holder = current.Session
		return found && current.Session != "" && current.PluginContract == input.Client.Contract && freeForAnOperatorTask(current)
	})
	edit(doc, "the removal of the step-form block", removal)
	selectedVersion := edit(doc, "the task-form marking", marking)
	if selectedVersion != 3 {
		t.Fatalf("the task-form marking saved plan version %d, want version 3", selectedVersion)
	}
	if result := act(map[string]any{"op": "register_plan", "issue": r.key, "artifactId": doc, "version": selectedVersion}); result.isError {
		t.Fatalf("the task-form marking at version %d answered %s", selectedVersion, result.text)
	}
	starts := func() map[claim.Token]uint64 {
		launched := map[claim.Token]uint64{}
		for _, c := range r.d.claims() {
			if c.Issue == r.key && c.Session != "" {
				launched[c.Token] = c.Generation
			}
		}
		return launched
	}
	before, slot = read()
	if before.Plan.Version == nil || *before.Plan.Version != selectedVersion || before.Plan.ArtifactID == nil || *before.Plan.ArtifactID != doc ||
		slot.Cancelled || slot.Key != imported.Key || slot.Attempt != reported.ID || before.PlanTask == nil {
		t.Fatalf("the task-form marking did not keep the imported slot %s with its attempt %s at version %d: plan %+v, slot %+v, holder %+v",
			imported.Key, reported.ID, selectedVersion, before.Plan, slot, before.PlanTask)
	}
	startsBefore := starts()
	if startsBefore[implementer] != original.Claim.Generation {
		t.Fatalf("before the race the implementer must hold its imported launch %d: %v", original.Claim.Generation, startsBefore)
	}
	version := edit(doc, "the removal of the last authored task", removal)
	if version != 4 {
		t.Fatalf("the removal saved plan version %d, want version 4", version)
	}
	replacement := upload("replacement.md")
	edit(replacement, "the replacement's removal of the step-form block", removal)
	if same := edit(replacement, "the replacement's task-form marking", marking); same != selectedVersion || replacement == doc {
		t.Fatalf("the replacement %s is at version %d, want a different document at the selected version %d of %s", replacement, same, selectedVersion, doc)
	}
	cancellations := []report.PlanTaskCancellation{{Task: cancelImportTask, Reason: cancelImportReason}}
	archives := []report.TaskArchive{{Task: slot.Key, Repository: liveRepo, Tag: cancelImportTag, Commit: work}}

	observer, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observer.Close(testwait.Context(t)) })
	locker, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locker.Close(testwait.Context(t)) })
	owner := "issue:" + r.key
	mark := race.count()
	readsBefore := remote.tagReads.Load()
	call := deliver(true, map[string]any{"op": "register_plan", "issue": r.key, "artifactId": doc, "version": version,
		"cancellations": cancellations, "archives": archives})
	call.awaitReached(t, paneReady)
	writer, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(testwait.Context(t)) }()
	if _, err := writer.Exec(ctx, `select pg_advisory_xact_lock(x'4F574E52'::int, hashtext($1))`, owner); err != nil {
		t.Fatalf("take the Dispatch write lock of %s: %v", r.key, err)
	}
	call.release()
	var waiter int32
	r.await("the stale cancellation to wait for the Dispatch write lock of "+r.key, 2*time.Minute, func() bool {
		puts := race.since(mark)
		if slices.ContainsFunc(puts, func(put cancelRacePut) bool { return put.done }) {
			t.Fatalf("Dispatch answered the cancellation before it waited for the write lock: %+v", puts)
		}
		if err := observer.QueryRow(ctx, cancelRaceWaiting, owner).Scan(&waiter); err != nil {
			t.Fatal(err)
		}
		return len(puts) == 1 && waiter != 0
	})
	readsAtLock := remote.tagReads.Load()
	var locks json.RawMessage
	if err := observer.QueryRow(ctx, cancelRaceLocks).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	swapped, err := writer.Exec(ctx, `update workflow_nodes set attributes = jsonb_set(attributes, '{artifact_id}', to_jsonb($2::text))
		where kind = 'plan' and id = $1 and attributes ->> 'artifact_id' = $3`, before.Plan.ID, replacement, doc)
	if err != nil || swapped.RowsAffected() != 1 {
		t.Fatalf("select the replacement %s in plan %s under the write lock: %d rows, %v", replacement, before.Plan.ID, swapped.RowsAffected(), err)
	}
	var selection json.RawMessage
	if err := writer.QueryRow(ctx, `select attributes from workflow_nodes where kind = 'plan' and id = $1`, before.Plan.ID).Scan(&selection); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the new selection and release the write lock: %v", err)
	}
	result := call.awaitResult(t, 2*time.Minute)
	r.note("the stale cancellation answered (error %t): %s", result.isError, result.text)
	puts := race.since(mark)
	if len(puts) != 1 || !puts[0].done {
		t.Fatalf("the cancellation sent %d plan writes through the relay, want one answered write: %+v", len(puts), puts)
	}
	put := puts[0]
	var sent struct {
		Generation       int64                         `json:"generation"`
		PlanAttempt      string                        `json:"plan_attempt"`
		ArchitectSession string                        `json:"architect_session"`
		ArtifactID       string                        `json:"artifact_id"`
		Version          int                           `json:"version"`
		Tasks            []json.RawMessage             `json:"tasks"`
		Cancellations    []report.PlanTaskCancellation `json:"cancellations"`
		Archives         []report.TaskArchive          `json:"archives"`
	}
	caller := ""
	if before.PlanTask.Attempt != "" {
		caller = holder
	}
	if err := json.Unmarshal(put.request, &sent); err != nil || put.path != race.path+before.Plan.ID ||
		sent.Generation != before.Plan.Generation || sent.PlanAttempt != before.PlanTask.Attempt || sent.ArchitectSession != caller ||
		sent.ArtifactID != doc || sent.Version != version || sent.Tasks == nil || len(sent.Tasks) != 0 ||
		!slices.Equal(sent.Cancellations, cancellations) || !slices.Equal(sent.Archives, archives) {
		t.Fatalf("the stale cancellation did not hold the caller, version, plan, generation and task fixed: PUT %s %s (%v)", put.path, put.request, err)
	}
	t.Logf("the stale cancellation got Dispatch's HTTP %d %s; the architect got (error %t) %s", put.status, put.answer, result.isError, result.text)
	if !result.isError || !strings.Contains(result.text, "failed with 409 PLAN_REFUSED") || put.status != http.StatusConflict ||
		!strings.Contains(string(put.answer), "RUN_REPORT_CONFLICT") || !strings.Contains(string(put.answer), replacement) {
		t.Errorf("the stale cancellation of version %d was not refused with 409 naming the new selection %s: the architect got (error %t) %q, Dispatch answered HTTP %d %q",
			version, replacement, result.isError, result.text, put.status, put.answer)
	}
	survived := func(label string) cancelImportView {
		t.Helper()
		after, got := read()
		want := *before.Plan
		want.ArtifactID = &replacement
		historical, found := taskAttemptOf(after.WorkflowSnapshot, reported.ID)
		if !reflect.DeepEqual(*after.Plan, want) || after.Plan.Version == nil || *after.Plan.Version != selectedVersion ||
			got.Cancelled || got.Key != slot.Key || got.Attempt != slot.Attempt || !reflect.DeepEqual(cancelImportSlots(after), cancelImportSlots(before)) ||
			!reflect.DeepEqual(after.Attempts, before.Attempts) || !reflect.DeepEqual(after.PullRequests, before.PullRequests) ||
			after.PlanTask == nil || after.PlanTask.Attempt != before.PlanTask.Attempt {
			selected, _ := json.Marshal(after.Plan)
			slots, _ := json.Marshal(after.Tasks)
			t.Fatalf("%s: the new selection of %s at version %d did not survive the stale cancellation: plan %s, slots %s, holder %+v",
				label, replacement, selectedVersion, selected, slots, after.PlanTask)
		}
		if !found || historical.Delivered || !reflect.DeepEqual(historical.Report, reported.Report) || !reflect.DeepEqual(historical.Launches, reported.Launches) {
			t.Fatalf("%s: the running task lost the launch or report from before the upgrade: %+v", label, historical)
		}
		if now := starts(); !reflect.DeepEqual(now, startsBefore) || !reflect.DeepEqual(cancelImportCheckResults(after), cancelImportCheckResults(before)) {
			t.Fatalf("%s changed the starts or the checks: starts %v, then %v; checks %+v, then %+v", label, startsBefore, now, before.Checks, after.Checks)
		}
		return after
	}
	survived("the refused stale cancellation")
	if unwanted := testwait.Holds(2*time.Second, 25*time.Millisecond, func() bool {
		return !reflect.DeepEqual(starts(), startsBefore)
	}); unwanted {
		t.Fatalf("the race started another task: %v, before %v", starts(), startsBefore)
	}
	final := survived("the new selection after the race")
	evidence := map[string]any{"writer": input.Server.Commit, "candidate": input.Client.Commit, "artifact": doc,
		"replacement": replacement, "selectedVersion": selectedVersion, "cancellationVersion": version, "plan": before.Plan.ID,
		"generation": before.Plan.Generation, "task": slot.Key, "attempt": reported.ID, "holderAttempt": before.PlanTask.Attempt,
		"holderSession": holder, "waitingBackend": waiter, "locksBeforeSelection": locks, "selectionUnderLock": selection,
		"tagReadsBefore": readsBefore, "tagReadsAtLock": readsAtLock, "tagReads": remote.tagReads.Load(),
		"dispatchStatus": put.status, "dispatchAnswer": string(put.answer), "dispatchRequest": json.RawMessage(put.request),
		"architectError": result.isError, "architectAnswer": result.text, "starts": startsBefore, "finalPlan": final.Plan}
	writeTaskImportEvidence(t, out, "task-import-race.json", evidence)
	evidence["complete"] = true
	writeTaskImportEvidence(t, out, "task-import-complete.json", evidence)
}
