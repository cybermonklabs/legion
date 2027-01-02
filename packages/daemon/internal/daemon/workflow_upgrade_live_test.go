//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const workflowUpgradeReleaseEnv = "LEGION_E2E_WORKFLOW_UPGRADE_RELEASE"

type releasedLegion struct {
	t        *testing.T
	cfg      config.Config
	board    *scratchDispatch
	d        *daemon
	logs     *syncBuffer
	contract int
	head     string
	stop     func()
	github   *syncBuffer
	began    time.Time
	release  string
	proxy    string
	ca       string
}

type releasedAgent struct {
	token      claim.Token
	session    string
	secret     string
	grant      string
	generation uint64
}

// TestAnUpgradeKeepsTheRunningWorkOfTheEarlierBuildLive runs legion-v35.2.2 (build A) until a child of a
// waiting parent has a registered plan whose implementation has reported and whose review is live and waits
// on a deadline. Dispatch is upgraded, and the candidate (build B) boots over A's store. The import of the
// child is held at its Dispatch commit while the live reviewer reports under its original attempt, and B
// stops with its import call open. B boots again, Dispatch answers the import and its answer is lost on the
// way. B boots twice more: each replay gets the answer of the one import Dispatch committed, nothing is
// imported twice, the review report is used once, the next task starts once, the live reviewer is not
// started again, and the identities, the history, the deadline and the accepted result match what A recorded.
func TestAnUpgradeKeepsTheRunningWorkOfTheEarlierBuildLive(t *testing.T) {
	u := earlierTree(t, true)
	a, w, relay := u.a, u.child, u.relay
	held, release := holdTaskImportAtCommit(t, a.board.database, w)
	cfg := a.cfg
	cfg.DispatchURL = relay.server.URL
	rt := fake.NewRuntime()
	boot := func() *daemon {
		t.Helper()
		rebindHeldPorts(t, &cfg)
		o := fakeRuntime(rt, &built{})
		o.workflowTokens = &workflowTokenRecorder{}
		return startDaemon(t, cfg, o)
	}
	halt := func(b *daemon) {
		t.Helper()
		b.stopped.Store(true)
		b.transport.CloseIdleConnections()
		b.cancel()
		select {
		case err := <-b.done:
			u.step("B stopped with its import call open: %v", err)
		case <-time.After(15 * time.Second):
			t.Fatal("B did not stop while its import call was open")
		}
	}
	b := boot()
	u.step("B served")
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, held) {
		t.Fatalf("B did not reach the Dispatch commit of the import of %s", w)
	}
	var (
		grant  string
		status int
		body   []byte
	)
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
		grant, status, body = u.tryGrant(b, u.reviewer, u.parent, w)
		return grant != ""
	}) {
		t.Fatalf("B gave A's live reviewer of %s no grant while the import is held: %d %s", w, status, body)
	}
	u.step("grant of the live reviewer during the held import")
	status, body = b.request(http.MethodPost, "/legion/v1/handoff/complete", u.reviewReport(grant), false)
	u.step("report during the held import = %d %s", status, body)
	if status != http.StatusOK {
		t.Fatalf("B refused the report of the live reviewer during the held import: %d %s", status, body)
	}
	if staged := u.rows(`select jsonb_build_object('attempt', attempt, 'launch', launch, 'session', session)::text
		from task_workflow_import_reports where issue = $1 and receipt is null`, w); len(staged) != 1 ||
		staged[0] != u.source.reportKey(u.reviewer.session) {
		t.Fatalf("B kept the reports %v during the held import, want one under the original attempt %s", staged, u.source.reportKey(u.reviewer.session))
	}
	halt(b)
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return !held() }) {
		t.Fatal("the held import transaction did not end when B stopped")
	}
	if imported := u.rows(`select (imported_at is not null)::text from task_workflow_imports where issue = $1`, w); len(imported) != 1 || imported[0] != "false" {
		t.Fatalf("B recorded the import of %s that it stopped before it had an answer: %v", w, imported)
	}
	release()
	relay.dropImport.Store(true)
	b = boot()
	if !testwait.Holds(15*time.Second, 20*time.Millisecond, func() bool { return relay.imports(w) == 1 }) {
		t.Fatalf("Dispatch did not commit the import of %s", w)
	}
	committed := u.snapshot(w)
	halt(b)
	u.step("committed view %s", u.raw(w))
	if imported := u.rows(`select (imported_at is not null)::text from task_workflow_imports where issue = $1`, w); len(imported) != 1 || imported[0] != "false" {
		t.Fatalf("B recorded the import of %s whose answer it did not receive: %v", w, imported)
	}
	u.history(committed)
	original := u.source.attemptIn(t, committed)
	if original.Report != nil || len(original.Launches) > 1 || len(original.Launches) == 1 && !u.source.launchedOnce(original, u.reviewer.session) {
		t.Fatalf("the committed import did not carry the original review %s unreported at launch %d of %s: %+v", u.source.run, u.source.launch, u.reviewer.session, original)
	}
	if waits := u.dispatchRows(`select jsonb_build_object('attempt', attempt, 'session', session, 'wake_at', wake_at)::text
		from workflow_task_waits where issue_key = $1 and ended_at is null`, w); len(waits) != 1 || !u.source.waitIs(waits[0]) {
		t.Fatalf("the committed import holds the waits %v, want the reviewer's wait until %s on %s", waits, u.source.wakeAt, u.source.run)
	}
	relay.dropImport.Store(false)
	issueClaims := a.claimPrefix(w)
	var answered []string
	var settled string
	for recovery := 1; recovery <= 2; recovery++ {
		b = boot()
		if !testwait.Holds(15*time.Second, 20*time.Millisecond, func() bool {
			imported := u.rows(`select (imported_at is not null)::text from task_workflow_imports where issue = $1`, w)
			return len(imported) == 1 && imported[0] == "true"
		}) {
			t.Fatalf("recovery %d: B did not receive the answer of the import of %s", recovery, w)
		}
		answered = relay.answers(w)
		var kept dispatch.WorkflowAttempt
		if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool {
			kept = u.source.attemptIn(t, u.snapshot(w))
			return u.source.launchedOnce(kept, u.reviewer.session)
		}) {
			t.Fatalf("recovery %d: the original review %s lost its launch %d of %s: %+v", recovery, u.source.run, u.source.launch, u.reviewer.session, kept)
		}
		if !testwait.Holds(15*time.Second, 20*time.Millisecond, func() bool {
			return len(u.rows(`select 1 from task_workflow_import_reports where issue = $1 and receipt is null`, w)) == 0 &&
				len(spawnsFor(rt, issueClaims)) > 0
		}) {
			t.Fatalf("recovery %d: B did not settle the review and start the next task of %s: spawns %v\n%s", recovery, w, spawnedClaims(rt), u.raw(w))
		}
		after := u.snapshot(w)
		u.history(after)
		kept = u.source.attemptIn(t, after)
		if kept.Report == nil || !kept.Report.ForLaunch(w, u.source.run, u.source.launch, u.reviewer.session) || kept.Report.Summary != "reviewed" ||
			!u.source.launchedOnce(kept, u.reviewer.session) {
			t.Fatalf("recovery %d: the original review holds the report %+v, want the live reviewer's report", recovery, kept.Report)
		}
		if settled == "" {
			settled = kept.Report.ID
		} else if kept.Report.ID != settled {
			t.Fatalf("recovery %d: the review's receipt moved from %s to %s", recovery, settled, kept.Report.ID)
		}
		if reviews := slices.DeleteFunc(slices.Clone(after.Attempts), func(at dispatch.WorkflowAttempt) bool { return at.Task != original.Task }); len(reviews) != 1 {
			t.Fatalf("recovery %d: the task %s of %s holds the attempts %+v, want the original review %s alone", recovery, original.Task, w, reviews, u.source.run)
		}
		b.stop()
	}
	if got := spawnsFor(rt, issueClaims); len(got) != 1 {
		t.Errorf("B started %d workers of %s across its boots, want the next task once: %v", len(got), w, spawnedClaims(rt))
	}
	if got := launchesOf(rt, u.reviewer.token); len(got) != 0 {
		t.Errorf("B started the live reviewer of %s again: %+v", w, got)
	}
	if reviews := u.handoffs(w, "review"); len(reviews) != 1 {
		t.Errorf("Dispatch holds the review handoffs %v of %s, want the one report", reviews, w)
	}
	stored := u.dispatchRows(`select jsonb_build_object('import_id', import_id, 'plan_id', plan_id)::text from workflow_task_imports where issue_key = $1`, w)
	if len(stored) != 1 {
		t.Fatalf("Dispatch holds the imports %v of %s, want one", stored, w)
	}
	type receipt struct {
		ImportID string `json:"import_id"`
		PlanID   string `json:"plan_id"`
	}
	var first receipt
	if err := json.Unmarshal([]byte(stored[0]), &first); err != nil || first.ImportID == "" || first.PlanID == "" {
		t.Fatalf("read the import of %s that Dispatch committed: %s: %v", w, stored[0], err)
	}
	for i, replayed := range answered {
		var got receipt
		if err := json.Unmarshal([]byte(replayed), &got); err != nil || got != first {
			t.Errorf("answer %d of the import of %s is %s, want the receipt %+v of the import Dispatch committed", i+1, w, replayed, first)
		}
	}
	if len(answered) < 3 || slices.ContainsFunc(answered[1:], func(replayed string) bool { return replayed != answered[0] }) {
		t.Errorf("the replays of the import of %s answered %q, want each the first committed answer", w, answered)
	}
	u.step("done")
}

// TestTheUpgradedStoreServesTheWaitingTreeAndBothClientsLive boots the candidate (build B) once over the
// store that build A left, with Dispatch upgraded. It reads the parent link and the child's view of its
// original work, starts an unrelated new issue, and repeats the takes of the running, finished and unstarted
// tasks. Positional plan writes of a new generation are refused with plan and custody unchanged. Once the
// imported team run holds the plan task, a fresh selection of the equivalent plan is refused, and the imported
// plan keeps its running review. The earlier client (A's reviewer) and the current client (B's next worker)
// then report and read through the shared operations.
func TestTheUpgradedStoreServesTheWaitingTreeAndBothClientsLive(t *testing.T) {
	u := earlierTree(t, false)
	a, w, p := u.a, u.child, u.parent
	cfg := a.cfg
	rebindHeldPorts(t, &cfg)
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	b := startDaemon(t, cfg, o)
	u.step("B served")
	n := createBlockersIssue(t, a.board.base, a.cfg.Project, "Tidy the docs", "", nil)
	if status, answer := dispatchAnswerWith(t, a.board.base, http.MethodPost, "/api/v1/artifacts/"+dispatchPrimaryArtifact(t, a.board.base, n)+"/reviews",
		map[string]any{"state": "approved"}, signedInAsThePerson); status != http.StatusCreated {
		t.Fatalf("approve the spec of %s: %d %s", n, status, answer)
	}
	setDispatchStatus(t, a.board.base, n, "todo")
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
		return len(u.rows(`select 1 from task_workflow_imports where issue = $1 and imported_at is not null`, w)) == 1
	}) {
		t.Fatalf("B did not import %s: %s", w, b.logs.String())
	}
	var child dispatch.WorkflowSnapshot
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool {
		child = u.snapshot(w)
		at, found := taskAttemptOf(child, u.source.run)
		return found && len(at.Launches) != 0
	}) {
		t.Errorf("the original review %s of %s shows no launch after the import", u.source.run, w)
	}
	u.step("child view %s", u.raw(w))
	parent := u.snapshot(p)
	u.step("parent view %s", u.raw(p))
	if len(slices.DeleteFunc(slices.Clone(parent.Children), func(c dispatch.WorkflowChild) bool { return c.Issue != w })) != 1 ||
		child.Parent == nil || child.Parent.Issue != p {
		t.Errorf("Dispatch shows %s with the children %+v and %s with the parent %+v, want the child's one view under its parent", p, parent.Children, w, child.Parent)
	}
	if !slices.ContainsFunc(parent.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Child != nil && slot.Child.Issue == w && slot.Child.Open
	}) &&
		!slices.Contains(parent.Admission.BlockedBy, w) {
		t.Errorf("Dispatch holds no wait of %s on its open child %s: admission %+v, tasks %+v", p, w, parent.Admission, parent.Tasks)
	}
	defer func() {
		if got := spawnsFor(rt, a.claimPrefix(p)); len(got) != 0 {
			t.Errorf("B started %d workers of %s while its child %s is open: %v", len(got), p, w, spawnedClaims(rt))
		}
	}()
	var childIssue, parentIssue struct {
		Parent   *string `json:"parent"`
		Children []struct {
			Key string `json:"key"`
		} `json:"children"`
	}
	childRead, parentRead := a.v1(w, ""), a.v1(p, "")
	if json.Unmarshal([]byte(strings.TrimPrefix(childRead, "200 ")), &childIssue) != nil || childIssue.Parent == nil || *childIssue.Parent != p {
		t.Errorf("the upgraded Dispatch reads %s with the parent link %s, want %s", w, childRead, p)
	}
	listed := 0
	if json.Unmarshal([]byte(strings.TrimPrefix(parentRead, "200 ")), &parentIssue) == nil {
		for _, c := range parentIssue.Children {
			if c.Key == w {
				listed++
			}
		}
	}
	if listed != 1 {
		t.Errorf("the upgraded Dispatch reads %s with the children %s, want %s once", p, parentRead, w)
	}
	u.history(child)
	original := u.source.attemptIn(t, child)
	if same := slices.DeleteFunc(slices.Clone(child.Attempts), func(at dispatch.WorkflowAttempt) bool { return at.Task != original.Task || at.Report != nil }); len(same) != 1 ||
		len(original.Launches) != 1 || original.Launches[0].Session != u.reviewer.session || original.Launches[0].Number != u.source.launch {
		t.Errorf("the child %s shows the open work of its task %s as %+v, want the one original review %s at launch %d of %s",
			w, original.Task, same, u.source.run, u.source.launch, u.reviewer.session)
	}
	if child.Plan == nil || child.Plan.ArtifactID == nil || *child.Plan.ArtifactID != u.planID {
		t.Errorf("the imported plan of %s names the document %+v, want the one A published, %s", w, child.Plan, u.planID)
	}
	var document struct {
		RefKey   string            `json:"ref_key"`
		Versions []json.RawMessage `json:"versions"`
	}
	if status, body := dispatchAnswerWith(t, a.board.base, http.MethodGet, "/api/v1/artifacts/"+u.planID, nil, signedInAsThePerson); status != http.StatusOK ||
		json.Unmarshal(body, &document) != nil || document.RefKey != w+"/plan-md" || len(document.Versions) != 1 {
		t.Errorf("the plan document %s that A published as %s/plan-md answers %d %s", u.planID, w, status, body)
	}
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return len(spawnsFor(rt, a.claimPrefix(n))) != 0 }) {
		t.Errorf("B did not start the unrelated new issue %s while %s waits on %s: spawns %v", n, p, w, spawnedClaims(rt))
	}
	u.step("unrelated issue %s started", n)

	daemonClient := signedDaemonClient(t, cfg.Project)
	held, work := u.custody(w), attemptsSummary(child)
	slotOf := func(what string, holds func(dispatch.WorkflowTaskSlot) bool) dispatch.WorkflowTaskSlot {
		t.Helper()
		at := slices.IndexFunc(child.Tasks, holds)
		if at < 0 {
			t.Fatalf("no task of %s holds %s: %+v", w, what, child.Tasks)
		}
		return child.Tasks[at]
	}
	review := slotOf("the original review", func(s dispatch.WorkflowTaskSlot) bool { return s.Attempt == u.source.run })
	finished := slotOf("the finished implementation", func(s dispatch.WorkflowTaskSlot) bool { return s.Attempt == u.source.built })
	unstarted := slotOf("the unstarted docs", func(s dispatch.WorkflowTaskSlot) bool { return s.ID == "docs" && s.Attempt == "" })
	for _, take := range []struct {
		what    string
		task    dispatch.WorkflowTaskSlot
		teamRun string
	}{
		{"the running review with its own team run", review, original.TeamRun},
		{"the running review with a new team run", review, uuid.NewString()},
		{"the finished implementation", finished, finished.TeamRun},
		{"the unstarted task before its need is met", unstarted, uuid.NewString()},
	} {
		status, body := dispatchAnswerWithClient(t, daemonClient, a.board.base, http.MethodPost,
			"/api/v2/issues/"+w+"/tasks/"+url.PathEscape(take.task.ID)+"/take", map[string]any{"team_run": take.teamRun,
				"request_id": uuid.NewString(), "readiness_revision": take.task.ReadinessRevision}, func(*http.Request) {})
		u.step("take of %s = %d %s", take.what, status, body)
		if status < http.StatusBadRequest || take.task.Attempt == u.source.run && status != http.StatusConflict {
			t.Errorf("the take of %s (task %s of %s) answered %d %s, want a refusal (409 for the running review)", take.what, take.task.ID, w, status, body)
		}
	}
	after := u.snapshot(w)
	u.history(after)
	if got := attemptsSummary(after); got != work {
		t.Errorf("the refused takes changed the attempts of %s:\nbefore %s\nafter  %s", w, work, got)
	}
	for _, version := range []string{"v1", "v2"} {
		status, body := dispatchAnswerWithClient(t, daemonClient, a.board.base, http.MethodPut, "/api/"+version+"/issues/"+w+"/plans/"+uuid.NewString(),
			map[string]any{"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(cfg.Project)}, "source": child.Plan.Source,
				"generation": child.Plan.Generation + 1, "tasks": []map[string]any{{"id": "build", "steps": []string{"implementer", "reviewer"}},
					{"id": "docs", "steps": []string{"implementer"}, "needs": []string{"build"}}}},
			func(*http.Request) {})
		u.step("positional plan write through %s = %d %s", version, status, body)
		if status != http.StatusBadRequest || !strings.Contains(string(body), "PLAN_INPUT") {
			t.Errorf("the positional plan write of a new generation through %s answered %d %s, want 400 PLAN_INPUT", version, status, body)
		}
	}
	if after := u.custody(w); after != held {
		t.Errorf("the refused writes changed the plan or custody of %s:\nbefore %s\nafter  %s", w, held, after)
	}
	if child.PlanTask == nil {
		t.Fatalf("the imported workflow of %s shows no plan task", w)
	}
	status, body := dispatchAnswerWithClient(t, daemonClient, a.board.base, http.MethodPost, "/api/v2/issues/"+w+"/tasks/"+url.PathEscape(child.PlanTask.ID)+"/take",
		map[string]any{"team_run": original.TeamRun, "request_id": uuid.NewString(), "readiness_revision": child.PlanTask.ReadinessRevision}, func(*http.Request) {})
	u.step("take of the plan task by the imported team run = %d %s", status, body)
	if status != http.StatusOK {
		t.Fatalf("Dispatch refused the take of the plan task of %s by its imported team run %s: %d %s", w, original.TeamRun, status, body)
	}
	selected := u.custody(w)
	var equivalent []map[string]any
	for _, task := range child.Plan.Tasks {
		needs := task.Needs
		if needs == nil {
			needs = []string{}
		}
		equivalent = append(equivalent, map[string]any{"id": task.ID, "role": task.Role, "needs": needs, "attests": task.Attests, "merges": false})
	}
	fresh := uuid.NewString()
	status, body = dispatchAnswerWithClient(t, daemonClient, a.board.base, http.MethodPut, "/api/v2/issues/"+w+"/plans/"+fresh,
		map[string]any{"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(cfg.Project)}, "source": child.Plan.Source,
			"artifact_id": child.Plan.ArtifactID, "version": child.Plan.Version, "generation": child.Plan.Generation, "tasks": equivalent},
		func(*http.Request) {})
	u.step("fresh selection of the equivalent plan = %d %s", status, body)
	if status != http.StatusForbidden {
		t.Errorf("Dispatch answered the fresh selection %s of %s while its plan task is held with %d %s, want 403", fresh, w, status, body)
	}
	if after := u.custody(w); after != selected {
		t.Errorf("the refused selection changed the plan or custody of %s:\nbefore %s\nafter  %s", w, selected, after)
	}
	if stored := u.dispatchRows(`select id::text from workflow_nodes where kind = 'plan' and id::text = $1`, fresh); len(stored) != 0 {
		t.Errorf("the refused selection stored the plan %s of %s", fresh, w)
	}
	if now := u.snapshot(w); now.Plan == nil || now.Plan.ID != child.Plan.ID || !slices.ContainsFunc(now.Tasks, func(s dispatch.WorkflowTaskSlot) bool { return s.Attempt == u.source.run }) {
		t.Errorf("after the refused selection %s holds the plan %+v and the tasks %+v, want the imported plan %s with the original review %s", w, now.Plan, now.Tasks, child.Plan.ID, u.source.run)
	}

	reviewer := u.grant(b, u.reviewer, p, w)
	status, body = b.request(http.MethodPost, "/legion/v1/handoff/complete", u.reviewReport(reviewer), false)
	if status != http.StatusOK {
		t.Fatalf("B refused the report of A's reviewer of %s: %d %s", w, status, body)
	}
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return len(spawnsFor(rt, a.claimPrefix(w))) == 1 }) {
		t.Fatalf("B did not start the next task of %s after the refused selection: spawns %v\n%s", w, spawnedClaims(rt), u.raw(w))
	}
	u.step("next task of %s started", w)
	reviewed := u.source.attemptIn(t, u.snapshot(w))
	status, body = b.request(http.MethodPost, "/legion/v1/handoff/complete", u.reviewReport(reviewer), false)
	u.step("repeated report of A's reviewer = %d %s", status, body)
	again := u.source.attemptIn(t, u.snapshot(w))
	if reviews := u.handoffs(w, "review"); reviewed.Report == nil || again.Report == nil || again.Report.ID != reviewed.Report.ID || len(reviews) != 1 ||
		reviews[0] != fmt.Sprintf("%s@%d", reviewed.Report.HandoffID, reviewed.Report.HandoffVersion) {
		t.Errorf("the earlier client reads the review handoffs %v of %s, the current view holds the report %+v and after the repeat %+v", reviews, w, reviewed.Report, again.Report)
	}
	session, secret := registerLaunch(t, b, spawnsFor(rt, a.claimPrefix(w))[0].Spec)
	status, body = b.request(http.MethodPost, "/legion/v1/grants", map[string]any{"sessionId": session, "secret": secret, "tree": p, "issue": w}, false)
	var granted struct {
		GrantID string `json:"grantId"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &granted) != nil {
		t.Fatalf("B refused the grant of its worker of %s: %d %s", w, status, body)
	}
	status, body = b.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{"grantId": granted.GrantID,
		"summary": "documented", "commit": a.head, "report": `{"head":"` + a.head + `"}`}, false)
	u.step("current client report = %d %s", status, body)
	if status != http.StatusOK {
		t.Errorf("B refused the report of its worker of %s: %d %s", w, status, body)
	}
	if !testwait.Holds(8*time.Second, 20*time.Millisecond, func() bool {
		return slices.ContainsFunc(u.snapshot(w).Attempts, func(at dispatch.WorkflowAttempt) bool {
			return at.Report != nil && at.Report.Session == session && at.Report.Commit == a.head
		})
	}) {
		t.Errorf("Dispatch holds no report of the current client %s of %s: %s", session, w, u.raw(w))
	}
	if implemented := u.handoffs(w, "implement"); len(implemented) != 2 || implemented[0] != u.source.handoff && implemented[1] != u.source.handoff {
		t.Errorf("the earlier client reads the implement handoffs %v of %s, want A's %s and the current client's", implemented, w, u.source.handoff)
	}
	if got := launchesOf(rt, u.reviewer.token); len(got) != 0 {
		t.Errorf("B started the live reviewer of %s again: %+v", w, got)
	}
	u.step("done; spawns %v", spawnedClaims(rt))
}

func attemptsSummary(snapshot dispatch.WorkflowSnapshot) string {
	var summary []string
	for _, at := range snapshot.Attempts {
		summary = append(summary, fmt.Sprintf("%s/%s launches=%d reported=%t", at.Task, at.ID, len(at.Launches), at.Report != nil))
	}
	return strings.Join(summary, " ")
}

func spawnsFor(rt *fake.Runtime, prefix string) []fake.Call {
	var calls []fake.Call
	for _, call := range rt.CallsOf("Spawn") {
		if strings.HasPrefix(string(call.Spec.Claim), prefix) {
			calls = append(calls, call)
		}
	}
	return calls
}

type upgradeTree struct {
	t          *testing.T
	a          *releasedLegion
	parent     string
	child      string
	architect  releasedAgent
	reviewer   releasedAgent
	planID     string
	pool       *pgx.Conn
	dispatchDB *pgx.Conn
	source     upgradeSource
	relay      *importRelay
}

type upgradeSource struct {
	built   string
	handoff string
	run     string
	launch  uint64
	wakeAt  time.Time
}

func (s upgradeSource) reportKey(session string) string {
	return fmt.Sprintf(`{"launch": %d, "attempt": "%s", "session": "%s"}`, s.launch, s.run, session)
}

func (s upgradeSource) waitIs(row string) bool {
	var wait struct {
		Attempt, Session string
		WakeAt           time.Time `json:"wake_at"`
	}
	return json.Unmarshal([]byte(row), &wait) == nil && wait.Attempt == s.run && wait.WakeAt.Equal(s.wakeAt)
}

func (s upgradeSource) launchedOnce(attempt dispatch.WorkflowAttempt, session string) bool {
	return len(attempt.Launches) == 1 && attempt.Launches[0].Number == s.launch && attempt.Launches[0].Session == session
}

func (s upgradeSource) attemptIn(t *testing.T, snapshot dispatch.WorkflowSnapshot) dispatch.WorkflowAttempt {
	t.Helper()
	attempt, found := taskAttemptOf(snapshot, s.run)
	if !found {
		t.Fatalf("Dispatch shows no attempt %s of %s: %+v", s.run, snapshot.Issue, snapshot.Attempts)
	}
	return attempt
}

func (u *upgradeTree) tryGrant(b *daemon, agent releasedAgent, tree, issue string) (string, int, []byte) {
	status, body := b.request(http.MethodPost, "/legion/v1/grants", map[string]any{"sessionId": agent.session, "secret": agent.secret, "tree": tree, "issue": issue}, false)
	var granted struct {
		GrantID string `json:"grantId"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &granted) != nil {
		return "", status, body
	}
	return granted.GrantID, status, body
}

func (u *upgradeTree) grant(b *daemon, agent releasedAgent, tree, issue string) string {
	u.t.Helper()
	granted, status, body := u.tryGrant(b, agent, tree, issue)
	if granted == "" {
		u.t.Fatalf("B refused a grant of %s on %s to A's session %s: %d %s", issue, tree, agent.session, status, body)
	}
	return granted
}

func signedDaemonClient(t *testing.T, project string) *http.Client {
	t.Helper()
	key, err := ciphertest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := ciphertest.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(dispatch.DaemonSession(project), project, true, thumbprint)
	sum := sha256.Sum256([]byte(token))
	ath := base64.RawURLEncoding.EncodeToString(sum[:])
	return &http.Client{Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		var payload []byte
		if r.Body != nil {
			read, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			payload = read
		}
		nonce := ""
		for {
			req := r.Clone(r.Context())
			if r.Body != nil {
				req.Body = io.NopCloser(bytes.NewReader(payload))
			}
			proof, err := ciphertest.SignDPoP(key, r.Method, (&url.URL{Scheme: r.URL.Scheme, Host: r.URL.Host, Path: r.URL.Path}).String(), nonce, ath)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "DPoP "+token)
			req.Header.Set("DPoP", proof)
			answer, err := http.DefaultTransport.RoundTrip(req)
			if err != nil || nonce != "" || answer.StatusCode != http.StatusUnauthorized || answer.Header.Get("DPoP-Nonce") == "" {
				return answer, err
			}
			nonce = answer.Header.Get("DPoP-Nonce")
			_ = answer.Body.Close()
		}
	})}
}

func (u *upgradeTree) reviewReport(grant string) map[string]any {
	return map[string]any{"grantId": grant, "summary": "reviewed", "commit": u.a.head, "report": `{"findings":[]}`}
}

func (u *upgradeTree) history(snapshot dispatch.WorkflowSnapshot) {
	u.t.Helper()
	built, found := taskAttemptOf(snapshot, u.source.built)
	if !found || built.Report == nil || fmt.Sprintf("%s@%d", built.Report.HandoffID, built.Report.HandoffVersion) != u.source.handoff ||
		built.Report.Commit != u.a.head {
		u.t.Fatalf("Dispatch shows the finished implementation %s of %s as %+v (found %t), want the report A recorded as %s",
			u.source.built, snapshot.Issue, built, found, u.source.handoff)
	}
}

func (u *upgradeTree) step(format string, args ...any) {
	u.t.Helper()
	u.t.Logf("+%.1fs: "+format, append([]any{time.Since(u.a.began).Seconds()}, args...)...)
}

func (u *upgradeTree) rows(query string, args ...any) []string {
	u.t.Helper()
	return connRows(u.t, u.pool, query, args...)
}

func (u *upgradeTree) dispatchRows(query string, args ...any) []string {
	u.t.Helper()
	return connRows(u.t, u.dispatchDB, query, args...)
}

func connRows(t *testing.T, conn *pgx.Conn, query string, args ...any) []string {
	t.Helper()
	rows, err := conn.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return texts
}

func (u *upgradeTree) snapshot(issue string) dispatch.WorkflowSnapshot {
	u.t.Helper()
	var snapshot dispatch.WorkflowSnapshot
	dispatchCall(u.t, u.a.board.base, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, &snapshot)
	return snapshot
}

func (u *upgradeTree) raw(issue string) string {
	u.t.Helper()
	status, body := dispatchAnswerWith(u.t, u.a.board.base, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, signedInAsThePerson)
	return fmt.Sprintf("%d %s", status, body)
}

func (u *upgradeTree) custody(issue string) string {
	u.t.Helper()
	var view struct {
		Plan     json.RawMessage `json:"plan"`
		PlanTask json.RawMessage `json:"plan_task"`
	}
	dispatchCall(u.t, u.a.board.base, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, &view)
	return string(view.Plan) + " " + string(view.PlanTask)
}

func (u *upgradeTree) handoffs(issue, phase string) []string {
	u.t.Helper()
	var listed []struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
	}
	dispatchCall(u.t, u.a.board.base, http.MethodGet, "/api/v1/issues/"+issue+"/handoffs?phase="+phase, nil, &listed)
	var ids []string
	for _, h := range listed {
		ids = append(ids, fmt.Sprintf("%s@%d", h.ID, h.Version))
	}
	return ids
}

func earlierTree(t *testing.T, relayed bool) *upgradeTree {
	t.Helper()
	if os.Getenv(workflowUpgradeReleaseEnv) == "" {
		t.Skip(workflowUpgradeReleaseEnv + " names no build of " + gateRouteReleaseRef)
	}
	fixtureenv.Live(t)
	a := bootReleasedLegion(t)
	u := &upgradeTree{t: t, a: a}
	u.step("A served")
	u.parent = createBlockersIssue(t, a.board.base, a.cfg.Project, "Ship the service", "", nil)
	u.child = createBlockersIssue(t, a.board.base, a.cfg.Project, "Build the widget", u.parent, nil)
	u.architect = a.rootArchitect(u.parent)
	u.planID = a.plan(u.architect, u.child, ":::plan_task{#build steps=\"implementer reviewer\"}\nBuild the widget.\n:::\n\n"+
		":::plan_task{#docs steps=\"implementer\" needs=\""+dispatch.DocumentRef(u.child, false, "plan-md")+"#b-build\"}\nDocument the widget.\n:::\n")
	if status, body := a.d.request(http.MethodPost, "/legion/v1/waves/release",
		map[string]any{"grantId": u.architect.grant, "issues": []string{u.child}}, false); status != http.StatusOK {
		t.Fatalf("A refused the release of %s: %d %s", u.child, status, body)
	}
	a.openGate(u.architect, u.parent)
	implementer := a.agent(u.parent, u.child, claim.RoleImplementer)
	u.step("A launched the implementer of %s", u.child)
	var status int
	var body []byte
	testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool {
		status, body = a.d.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{"grantId": implementer.grant,
			"summary": "implemented", "commit": a.head, "report": `{"head":"` + a.head + `"}`}, false)
		return status == http.StatusOK
	})
	if status != http.StatusOK {
		t.Fatalf("A refused the report of the implementer of %s: %d %s\n%s", u.child, status, body, a.logs.String())
	}
	u.reviewer = a.agent(u.parent, u.child, claim.RoleReviewer)
	u.step("A launched the reviewer of %s", u.child)
	u.source.wakeAt = time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool {
		status, body = a.d.request(http.MethodPost, "/legion/v1/claims/wait", map[string]any{
			"claimToken": u.reviewer.token, "sessionId": u.reviewer.session, "secret": u.reviewer.secret,
			"wakeAt": u.source.wakeAt.Format(time.RFC3339), "waitingOn": "the checks"}, false)
		return status == http.StatusOK
	})
	if status != http.StatusOK {
		t.Fatalf("A refused the wait of the reviewer of %s: %d %s\n%s", u.child, status, body, a.logs.String())
	}
	u.step("the reviewer of %s waits", u.child)
	var err error
	u.pool, err = pgx.Connect(t.Context(), a.cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = u.pool.Close(context.Background()) })
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
		return len(u.rows(`select delivery_id::text from pending_task_deliveries where claim_token = $1 and confirmed_at is null`, string(u.reviewer.token))) == 0
	}) {
		a.dump("the source records", u.child, u.parent)
		t.Fatalf("A did not record that its live reviewer %s took its task", u.reviewer.token)
	}
	if err := u.pool.QueryRow(t.Context(), `select r.record->>'id', c.generation from step_starts r join claims c on c.token = r.claim
		where r.issue = $1 and r.role = 'reviewer' and r.run = 'open'`, u.child).Scan(&u.source.run, &u.source.launch); err != nil {
		a.dump("the source records", u.child, u.parent)
		t.Fatalf("read the open review of %s that A recorded: %v", u.child, err)
	}
	if err := u.pool.QueryRow(t.Context(), `select record->>'id' from step_starts where issue = $1 and role = 'implementer' and run <> 'open'`,
		u.child).Scan(&u.source.built); err != nil {
		a.dump("the source records", u.child, u.parent)
		t.Fatalf("read the finished implementation of %s that A recorded: %v", u.child, err)
	}
	if implemented := u.handoffs(u.child, "implement"); len(implemented) != 1 {
		t.Fatalf("A's Dispatch holds the implement handoffs %v of %s, want one", implemented, u.child)
	} else {
		u.source.handoff = implemented[0]
	}
	u.step("A recorded the parent %v and the tasks %v", u.rows(`select to_jsonb(i)::text from issues i where key = $1`, u.parent),
		u.rows(`select to_jsonb(t)::text from plan_tasks t where issue in ($1, $2)`, u.parent, u.child))
	a.stop()
	if !a.board.stop() {
		t.Fatal("the Dispatch of build A did not stop")
	}
	a.board.binary = testbuild.EnvoyBinary(t, "./cmd/dispatch")
	runCoveredRelease(t, a.board)
	if relayed {
		u.relay = newImportRelay(t, a.board.base)
		a.board.acceptProofsAt(u.relay.server.URL)
	}
	a.board.start()
	for name, value := range map[string]string{"HTTPS_PROXY": a.proxy, "https_proxy": a.proxy, "NO_PROXY": "127.0.0.0/8,localhost,::1",
		"no_proxy": "127.0.0.0/8,localhost,::1", "GIT_SSL_CAINFO": a.ca} {
		t.Setenv(name, value)
	}
	u.dispatchDB, err = pgx.Connect(t.Context(), a.board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = u.dispatchDB.Close(context.Background()) })
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	digests := map[string]string{
		"A": composedReaderDigest(t, filepath.Join(a.release, "legion")), "A's Dispatch": composedReaderDigest(t, filepath.Join(a.release, "dispatch")),
		"B": composedReaderDigest(t, executable), "B's Dispatch": composedReaderDigest(t, a.board.binary),
		"the covered release": composedReaderDigest(t, os.Getenv(coveredMigrationsDispatchEnv)),
	}
	seen := map[string]string{}
	for build, digest := range digests {
		if other, twice := seen[digest]; twice {
			t.Fatalf("%s and %s are one executable, sha256 %s", build, other, digest)
		}
		seen[digest] = build
	}
	u.step("Dispatch upgraded; executables %v", digests)
	return u
}

func spawnedClaims(rt *fake.Runtime) []claim.Token {
	var tokens []claim.Token
	for _, call := range rt.CallsOf("Spawn") {
		tokens = append(tokens, call.Spec.Claim)
	}
	return tokens
}

type importRelay struct {
	server     *httptest.Server
	dropImport atomic.Bool
	mu         sync.Mutex
	replies    map[string][]string
}

func newImportRelay(t *testing.T, base string) *importRelay {
	t.Helper()
	origin, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	r := &importRelay{replies: map[string][]string{}}
	proxy := httputil.NewSingleHostReverseProxy(origin)
	direct := proxy.Director
	proxy.Director = func(req *http.Request) {
		direct(req)
		req.Header.Set("Accept-Encoding", "identity")
	}
	proxy.ModifyResponse = func(reply *http.Response) error {
		issue, isImport := strings.CutSuffix(strings.TrimPrefix(reply.Request.URL.Path, "/api/v2/issues/"), "/workflow/import")
		if reply.Request.Method != http.MethodPut || !isImport || reply.StatusCode != http.StatusOK {
			return nil
		}
		answer, err := io.ReadAll(reply.Body)
		_ = reply.Body.Close()
		if err != nil {
			return err
		}
		reply.Body = io.NopCloser(bytes.NewReader(answer))
		r.mu.Lock()
		r.replies[issue] = append(r.replies[issue], string(answer))
		r.mu.Unlock()
		if !r.dropImport.Load() {
			return nil
		}
		<-reply.Request.Context().Done()
		return reply.Request.Context().Err()
	}
	r.server = httptest.NewServer(proxy)
	t.Cleanup(r.server.Close)
	return r
}

func (r *importRelay) imports(issue string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.replies[issue])
}

func (r *importRelay) answers(issue string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.replies[issue])
}

func (a *releasedLegion) dump(when string, issues ...string) {
	t := a.t
	t.Helper()
	pool, err := pgx.Connect(t.Context(), a.cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close(context.Background())
	for _, table := range []string{"issues", "plan_tasks", "plan_steps", "step_starts", "claims", "declared_waits", "pending_task_deliveries"} {
		var rows string
		if err := pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(r))::text, '[]') from `+table+` r`).Scan(&rows); err != nil {
			t.Logf("probe %s: read %s: %v", when, table, err)
			continue
		}
		t.Logf("probe %s: %s = %s", when, table, rows)
	}
	for _, issue := range issues {
		t.Logf("probe %s: Dispatch v1 %s handoffs: %s", when, issue, a.v1(issue, "/handoffs"))
	}
}

func (a *releasedLegion) v1(issue, path string) string {
	a.t.Helper()
	status, answer := dispatchAnswerWith(a.t, a.board.base, http.MethodGet, "/api/v1/issues/"+issue+path, nil, signedInAsThePerson)
	return fmt.Sprintf("%d %s", status, answer)
}

func (a *releasedLegion) claimPrefix(issue string) string {
	return strings.TrimSuffix(string(a.token(issue, claim.RoleArchitect)), string(claim.RoleArchitect))
}

func (a *releasedLegion) token(issue string, role claim.Role) claim.Token {
	a.t.Helper()
	project, err := claim.ProjectToken(a.cfg.Project)
	if err != nil {
		a.t.Fatal(err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		a.t.Fatal(err)
	}
	return token
}

func (a *releasedLegion) rootArchitect(key string) releasedAgent {
	t := a.t
	t.Helper()
	primary := dispatchPrimaryArtifact(t, a.board.base, key)
	if status, answer := dispatchAnswerWith(t, a.board.base, http.MethodPost, "/api/v1/artifacts/"+primary+"/reviews",
		map[string]any{"state": "approved"}, signedInAsThePerson); status != http.StatusCreated {
		t.Fatalf("approve the spec of %s: %d %s", key, status, answer)
	}
	setDispatchStatus(t, a.board.base, key, "todo")
	return a.agent(key, key, claim.RoleArchitect)
}

func (a *releasedLegion) openGate(architect releasedAgent, key string) {
	t := a.t
	t.Helper()
	if status, body := a.d.request(http.MethodPost, formerGateRoute, map[string]any{"grantId": architect.grant, "issue": key,
		"artifactId": dispatchPrimaryArtifact(t, a.board.base, key), "version": 1}, false); status != http.StatusOK {
		t.Fatalf("register the design gate of %s: %d %s", key, status, body)
	}
}

func (a *releasedLegion) upload(issue, name, markdown string) string {
	a.t.Helper()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	dispatchCall(a.t, a.board.base, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": name, "content": markdown}, &uploaded)
	return uploaded.Artifact.ID
}

func (a *releasedLegion) plan(architect releasedAgent, issue, markdown string) string {
	t := a.t
	t.Helper()
	artifact := a.upload(issue, "plan.md", markdown)
	status, body := a.d.request(http.MethodPost, "/legion/v1/plans/register",
		map[string]any{"grantId": architect.grant, "issue": issue, "artifactId": artifact, "version": 1}, false)
	if status != http.StatusOK {
		t.Fatalf("register the plan of %s: %d %s", issue, status, body)
	}
	return artifact
}

func (a *releasedLegion) agent(tree, issue string, role claim.Role) releasedAgent {
	t := a.t
	t.Helper()
	token := a.token(issue, role)
	bootFile := filepath.Join(runtime.SecretsDir(a.cfg.StateDir), string(token))
	var boot []byte
	var err error
	if !testwait.Holds(15*time.Second, 100*time.Millisecond, func() bool {
		boot, err = os.ReadFile(bootFile)
		return err == nil && len(strings.TrimSpace(string(boot))) != 0
	}) {
		t.Fatalf("%s did not launch %s within 15s (at +%.1fs); its log:\n%s\nGitHub:\n%s", gateRouteReleaseRef, token,
			time.Since(a.began).Seconds(), a.logs.String(), a.github.String())
	}
	agent := releasedAgent{token: token, session: "ses_" + string(token)}
	status, body := a.d.request(http.MethodPost, "/legion/v1/claims/register", map[string]any{
		"bootToken": strings.TrimSpace(string(boot)), "sessionId": agent.session, "ompSessionFile": filepath.Join(a.cfg.StateDir, agent.session+".jsonl"),
		"agentId": "agent-" + agent.session, "pluginContract": a.contract,
	}, false)
	var registered struct {
		Secret     string `json:"secret"`
		Generation uint64 `json:"generation"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &registered) != nil || registered.Secret == "" {
		t.Fatalf("%s refused the registration of %s: %d %s", gateRouteReleaseRef, token, status, body)
	}
	agent.secret, agent.generation = registered.Secret, registered.Generation
	if status, body := a.d.request(http.MethodPost, "/legion/v1/claims/ready", map[string]any{
		"claimToken": token, "sessionId": agent.session, "secret": agent.secret, "generation": agent.generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("%s refused the ready of %s: %d %s", gateRouteReleaseRef, token, status, body)
	}
	status, body = a.d.request(http.MethodPost, "/legion/v1/grants",
		map[string]any{"sessionId": agent.session, "secret": agent.secret, "tree": tree, "issue": issue}, false)
	var granted struct {
		GrantID string `json:"grantId"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &granted) != nil || granted.GrantID == "" {
		t.Fatalf("%s refused the grant of %s: %d %s", gateRouteReleaseRef, token, status, body)
	}
	agent.grant = granted.GrantID
	return agent
}

func bootReleasedLegion(t *testing.T) *releasedLegion {
	t.Helper()
	began := time.Now()
	release, covered := gateRouteRunfile(t, workflowUpgradeReleaseEnv), gateRouteRunfile(t, coveredMigrationsDispatchEnv)
	t.Setenv(coveredMigrationsDispatchEnv, covered)
	var writer struct{ Ref, Commit string }
	if body, err := os.ReadFile(filepath.Join(release, "writer.json")); err != nil || json.Unmarshal(body, &writer) != nil {
		t.Fatalf("read the identity of the build %s: %v", release, err)
	}
	if writer.Ref != gateRouteReleaseRef || writer.Commit != gateRouteReleaseCommit {
		t.Fatalf("the build %s is %s at %s, want %s at %s", release, writer.Ref, writer.Commit, gateRouteReleaseRef, gateRouteReleaseCommit)
	}
	legion := filepath.Join(release, "legion")
	entries, err := exec.Command(legion, "version", "--contracts").Output()
	header := strings.Fields(strings.SplitN(string(entries), "\n", 2)[0])
	if err != nil || len(header) != 2 || header[0] != "contract" {
		t.Fatalf("%s version --contracts says %q: %v", legion, entries, err)
	}
	contract, err := strconv.Atoi(header[1])
	if err != nil {
		t.Fatal(err)
	}
	tmuxPath, err := hosttool.Path("tmux")
	if err != nil {
		t.Fatal(err)
	}
	nats := testnats.InProcessURL(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, binary: filepath.Join(release, "dispatch")})
	cfg := workflowConfig(t, nats)
	cfg.PostgresDSN = testdb.PlainDatabase(t, "legion_workflow_upgrade")
	cfg.DispatchURL = board.base
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": cfg.Project, "name": "The workflow upgrade " + cfg.Project}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository", map[string]string{"repo": "acme/widgets"}, nil)
	notices := httptest.NewServer(newNoticeListener())
	t.Cleanup(notices.Close)
	work := t.TempDir()
	home := filepath.Join(work, "home")
	git := fixturegit.Isolated(t, work).With("GIT_ALLOW_PROTOCOL=file")
	seed := filepath.Join(work, "seed")
	git.Run(work, fixturegit.InitWorkTree(seed, "main")...)
	if err := os.WriteFile(filepath.Join(seed, "README"), []byte("The workflow upgrade\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(seed, "git", "add", "README")
	head := git.Run(seed, "git", "commit-tree", git.Run(seed, "git", "write-tree"), "-m", "Seed the workflow upgrade")
	git.Run(seed, "git", "update-ref", "refs/heads/main", head)
	gitRoot := filepath.Join(work, "git")
	widgets := filepath.Join(gitRoot, "acme", "widgets")
	if err := os.MkdirAll(filepath.Dir(widgets), 0o700); err != nil {
		t.Fatal(err)
	}
	git.Run(work, fixturegit.InitBare(widgets, "main")...)
	git.Run(widgets, "git", "fetch", seed, "refs/heads/main:refs/heads/main")
	for _, root := range []string{filepath.Join(home, ".omp"), filepath.Join(home, ".omp", "profiles", "legion")} {
		for _, pkg := range []string{"pi-legion", "pi-envoy"} {
			dir := filepath.Join(root, "plugins", "node_modules", "@sjawhar", pkg)
			if err := os.MkdirAll(filepath.Join(dir, "dist"), 0o700); err != nil {
				t.Fatal(err)
			}
			manifest := fmt.Sprintf(`{"name":%q,"version":"1.0.0","legion":{"daemonApiVersion":%d}}`, "@sjawhar/"+pkg, contract)
			if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	omp := filepath.Join(work, "omp")
	if err := testexec.WriteFile(omp, []byte(`#!/bin/sh
root="$HOME/.omp"
[ -n "${OMP_PROFILE:-}" ] && root="$root/profiles/$OMP_PROFILE"
case "$1" in
--version) echo omp/18.18.6; exit 0 ;;
--help) printf '%s\n' '      --resume-in-cwd  Resume in the current working directory'; exit 0 ;;
models) printf '%s\n' LEGION_PLUGIN_LOADED=yes "LEGION_PLUGIN_LOADED_FROM=file://$root/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js" LEGION_PLUGIN_ENVOY_INTERFACE=1 LEGION_ENVOY_INTERFACE=1 "LEGION_ENVOY_LOADED_FROM=file://$root/plugins/node_modules/@sjawhar/pi-envoy/dist/envoy.js" LEGION_PROMPT_AGENTS=resolved LEGION_AGENT_MODELS=resolved LEGION_PROMPT_SKILLS=resolved >&2; exit 0 ;;
esac
if [ "$#" -eq 4 ] && [ "$1" = config ] && [ "$2" = get ] && [ "$3" = retry.modelFallback ] && [ "$4" = --json ]; then
  printf '%s\n' '{"key":"retry.modelFallback","value":false,"type":"boolean"}'
  exit 0
fi
while IFS= read -r line; do
  id=${line#*\"id\":\"}; if [ "$id" = "$line" ]; then id=; else id=${id%%\"*}; fi
  delivery=${line#*\"deliveryId\":\"}; if [ "$delivery" = "$line" ]; then delivery=; else delivery=${delivery%%\"*}; fi
  case "$line" in
  *\"type\":\"negotiate_protocol\"*) printf '{"type":"response","id":"%s","command":"negotiate_protocol","success":true}\n' "$id" ;;
  *\"type\":\"get_state\"*) printf '{"type":"response","id":"%s","command":"get_state","success":true,"data":{"isStreaming":false}}\n' "$id" ;;
  *\"type\":\"prompt\"*) printf '{"type":"response","id":"%s","command":"prompt","success":true}\n{"type":"agent_start","deliveryId":"%s"}\n' "$id" "$delivery" ;;
  *) if [ -n "$id" ]; then printf '{"type":"response","id":"%s","success":false,"error":"unsupported"}\n' "$id"; fi ;;
  esac
done
`), 0o700); err != nil {
		t.Fatal(err)
	}
	app := func(role string) string {
		body := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`,
			role, time.Now().Add(6*time.Hour).UTC().Format(time.RFC3339))
		return "printf '%s\\n' " + shellQuote(body)
	}
	file, err := json.Marshal(map[string]any{
		"project": cfg.Project, "bind": "127.0.0.1", "port": cfg.Port, "daemon_url": cfg.DaemonURL,
		"postgres_dsn": cfg.PostgresDSN, "state_dir": cfg.StateDir, "operator_token_file": cfg.OperatorTokenFile,
		"dispatch_url": cfg.DispatchURL, "dispatch_token_file": cfg.DispatchTokenFile,
		"dispatch_token_broker": true, "envoy_url": notices.URL, "nats_urls": cfg.NatsURLs, "admission_cap": 4,
		"projects": map[string]any{cfg.Project: map[string]any{}}, "runtime": "tmux",
		"github_apps": map[string]any{"implement": map[string]any{"app_id": "1", "token_command": app("implement")},
			"review": map[string]any{"app_id": "2", "token_command": app("review")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(work, "legion.yaml")
	if err := os.WriteFile(configFile, file, 0o600); err != nil {
		t.Fatal(err)
	}
	a := &releasedLegion{t: t, cfg: cfg, board: board, contract: contract, head: head, github: &syncBuffer{}, began: began, release: release}
	var pulled atomic.Value
	proxy, ca := loopbackGitHub(t, gitRoot, head, func(w http.ResponseWriter, r *http.Request) bool {
		fmt.Fprintln(a.github, r.Method+" "+r.URL.String())
		pull := func(issue string) string {
			return fmt.Sprintf(`{"number":42,"state":"open","title":%q,"html_url":"https://github.com/acme/widgets/pull/42","head":{"ref":"legion/%s","sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":"main","sha":%q,"repo":{"full_name":"acme/widgets"}},"mergeable":true,"mergeable_state":"clean","requested_reviewers":[],"requested_teams":[]}`,
				issue, issue, head, head)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls":
			issue := strings.TrimPrefix(r.URL.Query().Get("head"), "acme:legion/")
			pulled.Store(issue)
			fmt.Fprintf(w, "[%s]", pull(issue))
			return true
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/42":
			issue, _ := pulled.Load().(string)
			fmt.Fprint(w, pull(issue))
			return true
		}
		return false
	})
	a.proxy, a.ca = proxy, ca
	env := append(fixtureenv.Isolated(home),
		"PATH="+strings.Join([]string{workerbin.LauncherDir(cfg.StateDir), tmuxOnlyDir(t, tmuxPath), release, os.Getenv("PATH")}, string(os.PathListSeparator)),
		"HOME="+home, "TMUX_TMPDIR="+cfg.StateDir, "TMUX=", "OMP_PROFILE=", "PI_PROFILE=", liveOmpPathEnv+"="+omp, "LEGION_LISTEN_FD=3",
		"HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy, "ALL_PROXY=", "https_proxy="+proxy, "http_proxy=", "all_proxy=",
		"NO_PROXY=127.0.0.0/8,localhost,::1", "no_proxy=", "SSL_CERT_FILE="+ca, "GIT_SSL_CAINFO="+ca)
	if gh := os.Getenv(toolEnv("gh")); gh != "" {
		env = append(env, toolEnv("gh")+"="+gh)
	} else if gh, err := exec.LookPath("gh"); err == nil {
		env = append(env, toolEnv("gh")+"="+gh)
	}
	env = sharedScratchBroker().withDaemonIdentity(env)
	socket := takeHeldSocket(t, "127.0.0.1:"+strconv.Itoa(cfg.Port))
	a.logs = &syncBuffer{}
	start := exec.Command(legion, "start", "--config", configFile)
	start.Dir, start.Env, start.ExtraFiles = home, env, []*os.File{socket}
	start.Stdout, start.Stderr = a.logs, a.logs
	if err := start.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = start.Wait(); close(exited) }()
	stopped := false
	a.stop = func() {
		if stopped {
			return
		}
		stopped = true
		stopLegion(t, start, exited)
		kill := exec.Command(tmuxPath, "-L", "legion-"+strings.ToLower(cfg.Project), "kill-server")
		kill.Env = append(fixtureenv.Isolated(home), "TMUX_TMPDIR="+cfg.StateDir)
		_ = kill.Run()
	}
	t.Cleanup(a.stop)
	a.d = &daemon{t: t, cfg: cfg, base: cfg.DaemonURL, client: &http.Client{Timeout: 10 * time.Second}}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	if !testwait.Holds(40*time.Second, 100*time.Millisecond, func() bool {
		select {
		case <-exited:
			return true
		default:
		}
		resp, err := a.d.client.Get(cfg.DaemonURL + "/healthz")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		var health api.Health
		return resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&health) == nil && health.Project == project
	}) {
		t.Fatalf("%s did not serve project %s; its log:\n%s", gateRouteReleaseRef, project, a.logs.String())
	}
	select {
	case <-exited:
		t.Fatalf("%s exited before it served; its log:\n%s", gateRouteReleaseRef, a.logs.String())
	default:
	}
	return a
}
