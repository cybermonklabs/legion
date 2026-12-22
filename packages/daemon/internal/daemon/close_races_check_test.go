package daemon

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestCloseRacesStartupRepair checks v-close-races: Dispatch reopens only done ancestors in
// the listed project, with the ordinary reopen events, and a second boot makes no change.
func TestCloseRacesStartupRepair(t *testing.T) {
	t.Parallel()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	const listed, unlisted = "LISTED", "UNLISTED"
	for _, project := range []string{listed, unlisted} {
		dispatchCall(t, d.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project}, nil)
	}
	type row struct {
		key, parent, initial, repaired string
	}
	var rows []row
	var keys []string
	file := func(project, title, parent, initial, repaired string) string {
		t.Helper()
		fields := map[string]any{"project": project, "title": title}
		if parent != "" {
			fields["parent"] = parent
		}
		key := createDispatchIssue(t, d.base, title, fields, asPerson)
		setDispatchStatus(t, d.base, key, initial)
		rows = append(rows, row{key, parent, initial, repaired})
		keys = append(keys, key)
		return key
	}
	root := file(listed, "Calibrate the meter", "", "done", "in_progress")
	middle := file(listed, "Read the scale", root, "done", "in_progress")
	file(listed, "Replace the probe", middle, "todo", "todo")
	backlog := file(listed, "Hold the lens assembly", "", "backlog", "backlog")
	file(listed, "Polish the lens", backlog, "in_progress", "in_progress")
	icebox := file(listed, "Hold the stand", "", "icebox", "icebox")
	belowIcebox := file(listed, "Balance the stand", icebox, "done", "in_progress")
	file(listed, "Replace the feet", belowIcebox, "testing", "testing")
	outside := file(unlisted, "Close the drawing", "", "done", "done")
	file(unlisted, "Correct the drawing scale", outside, "in_progress", "in_progress")

	ctx := t.Context()
	db, err := pgx.Connect(ctx, d.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	type snapshot struct {
		Rows    string
		EventID int64
	}
	read := func() snapshot {
		t.Helper()
		var s snapshot
		if err := db.QueryRow(ctx, `select (select jsonb_agg(to_jsonb(i) order by i.key)::text from issues i where key = any($1)),
			(select coalesce(max(id), 0) from events)`, keys).Scan(&s.Rows, &s.EventID); err != nil {
			t.Fatalf("read the repair's issue rows and event horizon: %v", err)
		}
		return s
	}
	assertRows := func(stage string, repaired bool) {
		t.Helper()
		for _, row := range rows {
			issue := scratchIssueOf(t, d.base, row.key)
			want := row.initial
			if repaired {
				want = row.repaired
			}
			if issue.Status != want || closeRaceParent(issue.Parent) != row.parent {
				t.Errorf("%s: %s = status %s, parent %q; want %s, parent %q", stage, row.key,
					issue.Status, closeRaceParent(issue.Parent), want, row.parent)
			}
		}
	}
	assertRows("before boot", false)
	if t.Failed() {
		return
	}
	before := read()
	if !d.stop() {
		t.Fatal("could not stop Dispatch before turning the parent rule on")
	}
	d.env = append(d.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+listed)
	d.start()
	assertRows("first boot", true)
	first := read()
	for _, key := range []string{root, middle, belowIcebox} {
		var n int
		var cleared bool
		if err := db.QueryRow(ctx, `select closed_at is null,
			(select count(*) from events where id > $2 and issue_key = $1 and type = 'issue.updated'
			 and payload->>'key' = $1 and payload->>'status' = 'in_progress'
			 and payload->'changed' = '["status", "closed_at"]'::jsonb)
			from issues where key = $1`, key, before.EventID).Scan(&cleared, &n); err != nil || !cleared || n != 1 {
			t.Errorf("first boot: %s cleared closed_at = %v and wrote %d reopen events (read error %v); want true and one", key, cleared, n, err)
		}
	}
	for _, edge := range [][2]string{{root, middle}, {icebox, belowIcebox}} {
		var n int
		if err := db.QueryRow(ctx, `select count(*) from events where id > $1 and issue_key = $2 and type = 'child.status'
			and payload->>'child_key' = $3 and payload->>'from' = 'done' and payload->>'to' = 'in_progress'`,
			before.EventID, edge[0], edge[1]).Scan(&n); err != nil || n != 1 {
			t.Errorf("first boot: %s observed %d reopen events for its child %s (read error %v); want one", edge[0], n, edge[1], err)
		}
	}
	if !d.stop() {
		t.Fatal("could not stop Dispatch after the first repair")
	}
	d.start()
	assertRows("second boot", true)
	if second := read(); second != first {
		t.Errorf("second boot changed repair rows or appended events: first = %+v; second = %+v", first, second)
	}
}

func closeRaceDoneWrites(r *doneByChecksRig, issue string) int {
	r.t.Helper()
	var writes int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from outbox_written
		where issue = $1 and kind = $2 and payload->>'status' = 'done'`,
		issue, string(record.OutboxKindDispatchStatus)).Scan(&writes); err != nil {
		r.t.Fatalf("read queued done writes for %s: %v", issue, err)
	}
	return writes
}

func closeRaceParent(parent *string) string {
	if parent == nil {
		return ""
	}
	return *parent
}

type closeRaceReadGate struct {
	entered   chan struct{}
	cancelled chan struct{}
	release   chan bool
	holdPass  bool
}

func closeRaceProxy(t *testing.T, base string, handler func(http.ResponseWriter, *http.Request, http.Handler)) string {
	t.Helper()
	upstream, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	listen, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		handler(w, req, proxy)
	})}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listen) }()
	return "http://" + listen.Addr().String()
}

const closeRaceReadFailure = "close-races fixture refused the results read"

func closeRaceDispatchProxy(t *testing.T, base string, armed *atomic.Pointer[closeRaceReadGate]) string {
	return closeRaceProxy(t, base, func(w http.ResponseWriter, req *http.Request, next http.Handler) {
		gate := armed.Load()
		if gate == nil || req.Method != http.MethodGet ||
			!strings.HasSuffix(req.URL.Path, "/issues/"+doneByChecksIssue+"/results") || req.URL.RawQuery != "" {
			next.ServeHTTP(w, req)
			return
		}
		var reply *httptest.ResponseRecorder
		if gate.holdPass {
			// Let scratch Dispatch compute the pass before we hold its reply to the daemon.
			req.Header.Set("Accept-Encoding", "identity")
			reply = httptest.NewRecorder()
			next.ServeHTTP(reply, req)
			var results dispatch.IssueResults
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &results) != nil ||
				eachPasses(doneByChecksCheck)(doneByChecksRead{answer: record.CheckReadAnswer{Results: results}}) != nil {
				gate = nil
			}
		}
		if gate != nil && armed.CompareAndSwap(gate, nil) {
			close(gate.entered)
			select {
			case fail := <-gate.release:
				if fail {
					http.Error(w, closeRaceReadFailure, http.StatusServiceUnavailable)
					return
				}
			case <-req.Context().Done():
				close(gate.cancelled)
				return
			}
		}
		if reply == nil {
			next.ServeHTTP(w, req)
			return
		}
		maps.Copy(w.Header(), reply.Header())
		w.WriteHeader(reply.Code)
		_, _ = w.Write(reply.Body.Bytes())
	})
}

func armCloseRaceRead(armed *atomic.Pointer[closeRaceReadGate], holdPass bool) *closeRaceReadGate {
	gate := &closeRaceReadGate{entered: make(chan struct{}), cancelled: make(chan struct{}), release: make(chan bool, 1), holdPass: holdPass}
	armed.Store(gate)
	return gate
}

func closeRaceOptions(t *testing.T, armed *atomic.Pointer[closeRaceReadGate], verification string) doneByChecksOptions {
	return doneByChecksOptions{
		parentStatusRule: true,
		issues:           []doneByChecksIssueSpec{{title: doneByChecksTitle, verification: verification, number: doneByChecksPull, head: stepRecordsHead}},
		tune: func(o *overrides) {
			o.controllerTicks = make(chan time.Time)
			o.outboxSweep = 50 * time.Millisecond
		},
		dispatchURL: func(base string) string { return closeRaceDispatchProxy(t, base, armed) },
		beforeBoot: func(r *doneByChecksRig, _ []madeIssue) {
			if r.cfg.Runtime.Kubernetes != nil {
				r.cfg.Runtime.Kubernetes.IdleRelease = config.IdleReleaseConfig{}
			}
		},
	}
}

func closeRaceAssertOpen(r *doneByChecksRig, issue, when string) {
	r.t.Helper()
	shown := scratchIssueOf(r.t, r.dispatch.base, issue)
	got := r.issueRow(issue)
	if shown.Status == record.DoneStatus || got.Phase != phase.Verifying {
		r.t.Fatalf("%s: premature close of %s: Dispatch status %s, daemon phase %s; want open in verifying", when, issue, shown.Status, got.Phase)
	}
}

func closeRaceSet(t *testing.T, r *doneByChecksRig, key string, fields map[string]string) createdIssue {
	t.Helper()
	var updated createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+key, fields, http.StatusOK, &updated)
	return updated
}

// TestCloseRacesWithChildWrites checks v-close-races: a passing close read cannot close a
// parent across concurrent child admission, backlog, filing or moving an open child into it.
func TestCloseRacesWithChildWrites(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"admission", "backlog", "new child", "move"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			var armed atomic.Pointer[closeRaceReadGate]
			r := newDoneByChecksRigWith(t, closeRaceOptions(t, &armed, doneByChecksVerification))
			root := r.key
			var child string
			recordOutboxWrites(t, r.st.Pool())
			r.walkToMerging(doneByChecksPull, stepRecordsHead)
			merged := r.mergeOf(root, doneByChecksPull, doneByChecksMergeCommit)
			r.awaitCloseRead(root, "its merge with no pass", merged, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
			r.awaitIssue(root, "its merge", inVerifying)
			switch action {
			case "admission":
				child = fileParentStatusChild(r, root, "Admit the switch", "triage")
			case "backlog":
				child = r.childFiled(doneByChecksIssueSpec{title: "Move the lamp to backlog", number: doneByChecksGearsPull, head: doneByChecksGearsHead})
			case "move":
				other := createUnhandedIssue(t, r.dispatch.base, r.cfg.Project, "The other parent")
				closeRaceSet(t, r, other, map[string]string{"status": "in_progress"})
				child = fileParentStatusChild(r, other, "Move the test fixture", "backlog")
			}
			awaitParentStatusRows(r)
			statusWrites := outboxWrites(t, r.st.Pool(), root, record.OutboxKindDispatchStatus)
			gate := armCloseRaceRead(&armed, true)
			r.awaitResultFact(r.record("pass", doneByChecksMergeCommit))
			testwait.Receive(t, "scratch Dispatch's passing results reply to be held", gate.entered)
			var changed createdIssue
			wantStatus := "backlog"
			switch action {
			case "admission":
				r.person(http.MethodPatch, "/api/v1/issues/"+child,
					map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, &changed)
				wantStatus = ""
			case "backlog":
				changed = closeRaceSet(t, r, child, map[string]string{"status": "backlog"})
			case "new child":
				r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "parent": root,
					"title": "File the missing gasket"}, http.StatusCreated, &changed)
				child = changed.Key
				wantStatus = "triage"
			case "move":
				changed = closeRaceSet(t, r, child, map[string]string{"parent": root})
			}
			applied := r.awaitApplied("the overlapping child write", child, func(event doneByChecksEvent) bool {
				return event.Seq == changed.LastSeq
			})
			code, body := dispatchAnswerAs(t, r.dispatch.base, http.MethodPatch, "/api/v1/issues/"+root,
				map[string]string{"status": "done"}, asPerson)
			refusedAs(t, "a close concurrent with the open child", code, body, http.StatusConflict, "PARENT_STATUS_CONFLICT")
			closeRaceAssertOpen(r, root, "while the result read is held")
			select {
			case <-gate.cancelled:
				t.Fatal("the passing results request ended before the overlapping child write could be judged")
			default:
			}
			// The pass predates the write. The daemon still has to read the children before it
			// can judge closure. The results reply is not a snapshot of the parent and child.
			gate.release <- false
			if action == "admission" {
				r.awaitIssue(child, "its todo to admit it", inPhase(phase.Planning))
				planner := r.workerOf(child, claim.RolePlanner)
				r.taskOf(planner)
				draft := createUnhandedIssue(t, r.dispatch.base, r.cfg.Project, "Draft a replacement enclosure")
				const draftName = "enclosure-draft.md"
				const draftText = "# Enclosure\n\nKeep the cable clear of the enclosure."
				var upload struct {
					Artifact struct {
						ID   string `json:"id"`
						Slug string `json:"slug"`
					} `json:"artifact"`
				}
				r.person(http.MethodPost, "/api/v1/issues/"+draft+"/artifacts",
					map[string]string{"name": draftName, "content": draftText}, http.StatusCreated, &upload)
				id, versions, err := r.documentListing(draft, upload.Artifact.Slug)
				if err != nil || id == "" || id != upload.Artifact.ID || !slices.Equal(versions, []int{1}) {
					t.Fatalf("Dispatch did not open the unrelated draft: uploaded %+v, listed artifact=%s versions=%v error=%v", upload.Artifact, id, versions, err)
				}
				if text, err := r.versionMarkdown(id, 1); err != nil || strings.TrimSpace(text) != draftText {
					t.Fatalf("Dispatch draft %s version 1 reads %q, error %v; want %q", id, text, err, draftText)
				}
				const draftPull = 743
				r.standIn.open(draftPull, claim.IssueBranch(draft), doneByChecksBranchLaterCommit)
				pull, _ := r.standIn.pullRequest(draftPull)
				subject, payload := rigPullEvent(t, pull.rigGitHubPull, "Sketch a new enclosure", "", "opened")
				var event map[string]string
				if err := json.Unmarshal([]byte(payload), &event); err != nil {
					t.Fatal(err)
				}
				event["draft"] = "true"
				encoded, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				r.awaitProcessed("github", r.publish(subject, "github", "unrelated-draft-opened", string(encoded)))
				if running := r.issueRow(child); running.Phase != phase.Planning || running.Tree != root || running.Generation != 1 {
					t.Fatalf("the unrelated draft interrupted the running child: phase %s, tree %s, generation %d", running.Phase, running.Tree, running.Generation)
				}
			}
			r.awaitCloseReadApplied(root, "the overlapping write", applied, func(read doneByChecksRead) error {
				if err := eachPasses(doneByChecksCheck)(read); err != nil {
					return err
				}
				if got, ok := read.child(child); !ok || got.Status == record.DoneStatus || wantStatus != "" && got.Status != wantStatus {
					return fmt.Errorf("child after overlapping %s = %+v, present %v; want it open under %s (specific status %q)", action, got, ok, root, wantStatus)
				}
				return nil
			})
			closeRaceAssertOpen(r, root, "after the read with passing evidence and an open child")
			if writes := closeRaceDoneWrites(r, root); writes != 0 {
				t.Fatalf("premature close: the daemon queued %d done writes for %s while %s was open", writes, root, child)
			}
			if writes := outboxWrites(t, r.st.Pool(), root, record.OutboxKindDispatchStatus); writes != statusWrites {
				t.Fatalf("the daemon wrote a status for %s while %s was open and the parent's own work was done: wrote %d, want %d", root, child, writes, statusWrites)
			}
			if got := scratchIssueOf(t, r.dispatch.base, child); closeRaceParent(got.Parent) != root || got.Status == record.DoneStatus {
				t.Fatalf("child after %s = %+v; want open under %s", action, got, root)
			}
			if got, found := r.d.state().Issues[child]; found && got.Tree != "" && got.Tree != root {
				t.Fatalf("child after %s was promoted to %s, want it to stay in %s", action, got.Tree, root)
			}
			closed := closeRaceSet(t, r, child, map[string]string{"status": "done"})
			r.awaitApplied("the last child's close", child, func(event doneByChecksEvent) bool { return event.Seq == closed.LastSeq })
			r.awaitIssue(root, "the last child's close with standing passing evidence", inPhase(phase.Done))
			awaitParentBoardStatus(r, record.DoneStatus)
			switch action {
			case "new child":
				code, body := dispatchAnswerAs(t, r.dispatch.base, http.MethodPost, "/api/v1/issues",
					map[string]string{"project": r.cfg.Project, "title": "A second gasket", "parent": root}, asPerson)
				refusedAs(t, "a child filed after the close wins", code, body, http.StatusConflict, "PARENT_STATUS_CONFLICT")
			case "move":
				other := createUnhandedIssue(t, r.dispatch.base, r.cfg.Project, "Another open issue")
				code, body := dispatchAnswerAs(t, r.dispatch.base, http.MethodPatch, "/api/v1/issues/"+other,
					map[string]string{"parent": root}, asPerson)
				refusedAs(t, "an open issue moved after the close wins", code, body, http.StatusConflict, "PARENT_STATUS_CONFLICT")
				if got := scratchIssueOf(t, r.dispatch.base, other); got.Parent != nil || got.Status != "triage" {
					t.Fatalf("the refused move changed the open issue: %+v", got)
				}
			}
		})
	}
}

// TestCloseRacesClosedChildRequests checks v-close-races: a person or controller starts only
// the requested child's next change in its original tree, and that tree's owner cannot reopen it.
func TestCloseRacesClosedChildRequests(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"person", "controller", "owner"} {
		t.Run(writer, func(t *testing.T) {
			t.Parallel()
			var armed atomic.Pointer[closeRaceReadGate]
			r := newDoneByChecksRigWith(t, closeRaceOptions(t, &armed, doneByChecksVerification))
			root := r.key
			owner := r.worker(claim.RoleArchitect)
			pool := r.st.Pool()
			recordOutboxWrites(t, pool)
			r.walkToMerging(doneByChecksPull, stepRecordsHead)
			merged := r.mergeOf(root, doneByChecksPull, doneByChecksMergeCommit)
			r.awaitCloseRead(root, "the parent's merge", merged, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
			r.awaitIssue(root, "the parent's merge", inVerifying)
			member := func(title, check string, number int, head, merge string) string {
				t.Helper()
				key := mergeNoLingerMember(r, root, root, doneByChecksIssueSpec{
					title: title, number: number, head: head,
					verification: strings.Replace(doneByChecksVerification, doneByChecksCheck, check, 1),
				}, check, merge)
				closesOnPassOf(r, check, merge)
				return key
			}
			child := member("Align the stop", "c-stop", doneByChecksGearsPull, doneByChecksGearsHead, doneByChecksGearsMerge)
			sibling := member("Tighten the clutch", "c-clutch", nextChangeWriteChildPull, nextChangeWriteChildHead, nextChangeWriteChildMerge)
			r.on(root)
			if writer == "owner" {
				r.awaitHolds(owner)
				closed := scratchIssueOf(t, r.dispatch.base, child)
				code, body := r.agent(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{
					"status": "todo", "expected_sequence": closed.LastSeq, "actor": map[string]string{"kind": "session", "id": owner.session},
				})
				refusedAs(t, "the owner's todo on the closed child", code, body, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
				if got := scratchIssueOf(t, r.dispatch.base, child); got.Status != record.DoneStatus || got.LastSeq != closed.LastSeq ||
					closeRaceParent(got.Parent) != root {
					t.Fatalf("the refused owner changed the child on Dispatch: before %+v, after %+v", closed, got)
				}
				if got := r.issueRow(child); got.Phase != phase.Done || got.Generation != 1 || got.Tree != root {
					t.Fatalf("the refused owner started the child: %+v", got)
				}
				return
			}
			closesOnPassOf(r, doneByChecksCheck, nextChangeWriteChildMerge)
			awaitParentStatusRows(r)
			var epoch uint64
			testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the closed tree to finish cleanup before the request", func() bool {
				var confirmed bool
				err := pool.QueryRow(t.Context(), `select epoch, cleanup_confirmed_at is not null
					from tree_lifecycles where project = $1 and tree = $2`, r.project, root).Scan(&epoch, &confirmed)
				return err == nil && confirmed
			})
			rootBefore, childBefore, siblingBefore := r.issueRow(root), r.issueRow(child), r.issueRow(sibling)
			if rootBefore.Phase != phase.Done || childBefore.Phase != phase.Done || siblingBefore.Phase != phase.Done ||
				childBefore.Tree != root || siblingBefore.Tree != root {
				t.Fatalf("the request fixture has no closed parent and two closed members: root %s, child %s, sibling %s", rootBefore.Phase, childBefore.Phase, siblingBefore.Phase)
			}
			var mark int64
			if err := pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from outbox_written`).Scan(&mark); err != nil {
				t.Fatal(err)
			}
			switch writer {
			case "person":
				written := closeRaceSet(t, r, child, map[string]string{"status": "todo"})
				r.awaitApplied("the person's todo", child, func(event doneByChecksEvent) bool { return event.Seq == written.LastSeq })
			case "controller":
				r.controllerRequest(child)
			}
			r.awaitIssue(child, "the authorized request to start the child's next change", func(issue api.Issue) error {
				if issue.Tree != root {
					t.Fatalf("the requested child %s was orphaned into %s; want it in %s", child, issue.Tree, root)
				}
				if issue.Generation != childBefore.Generation+1 || issue.Phase != phase.Planning {
					return fmt.Errorf("child = %s generation %d; want planning generation %d", issue.Phase, issue.Generation, childBefore.Generation+1)
				}
				return nil
			})
			if got := r.issueRow(child); closeRaceParent(got.Parent) != root || got.HandedOverFrom != "" ||
				got.NextChanges != childBefore.NextChanges+1 {
				t.Fatalf("the requested child did not start exactly one change in its own tree: %+v", got)
			}
			var reopened uint64
			var open bool
			if err := pool.QueryRow(t.Context(), `select epoch, authority = 'workflow' and not cleanup_started
				from tree_lifecycles where project = $1 and tree = $2`, r.project, root).Scan(&reopened, &open); err != nil || !open || reopened != epoch+1 {
				t.Fatalf("the child's request did not reopen its tree once: open=%v epoch=%d (read error %v), want open epoch %d", open, reopened, err, epoch+1)
			}
			for _, before := range []record.Issue{rootBefore, siblingBefore} {
				got := r.issueRow(before.Key)
				var starts int
				err := pool.QueryRow(t.Context(), `select count(*) from outbox_written where id > $1 and issue = $2 and kind = 'supervise' and payload->>'op' = 'start'`,
					mark, before.Key).Scan(&starts)
				if err != nil || starts != 0 || got.Generation != before.Generation || got.Phase != phase.Done ||
					got.Tree != before.Tree || got.TreeRun() != before.TreeRun() || got.Merge.SHA != before.Merge.SHA {
					t.Errorf("request reran unrequested work on %s: generation=%d phase=%s starts=%d merge=%+v (read error %v); want generation=%d phase=done starts=0 and merge=%+v",
						before.Key, got.Generation, got.Phase, starts, got.Merge, err, before.Generation, before.Merge)
				}
			}
			for key, want := range map[string]string{root: "in_progress", sibling: "done"} {
				if got := scratchIssueOf(t, r.dispatch.base, key); got.Status != want {
					t.Errorf("the child's authorized request left %s %s; want %s", key, got.Status, want)
				}
			}
		})
	}
}

const (
	closeRaceUnit       = "close-race-unit"
	closeRaceUnitCheck  = "c-race-unit"
	closeRaceLint       = "close-race-lint"
	closeRaceLintCheck  = "c-race-lint"
	closeRaceHookSecret = "close-races-test-webhook"
)

type closeRaceRun struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
}

func closeRaceCICheck(check, job string) string {
	return fmt.Sprintf(":::check{#%s surface=\"api\" when=\"before_merge\" ci_check=%q negative_control=\"Break the checked build.\"}\nThe build passes.\n:::\n", check, job)
}

func postCloseRaceRun(t *testing.T, listener *testenvoy.Listener, repo, head string, run closeRaceRun, omitPRList bool) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339)
	owner, name, _ := strings.Cut(repo, "/")
	pulls := []any{}
	if !omitPRList {
		pulls = append(pulls, map[string]any{"number": doneByChecksPull, "head": map[string]string{"sha": head}})
	}
	action := "created"
	check := map[string]any{
		"id": run.ID, "name": run.Name, "status": run.Status, "conclusion": run.Conclusion, "head_sha": head,
		"started_at": now, "html_url": fmt.Sprintf("https://github.com/%s/runs/%d", repo, run.ID),
		"check_suite":   map[string]any{"id": 672, "head_branch": fmt.Sprintf("refs/pull/%d/head", doneByChecksPull)},
		"pull_requests": pulls, "app": map[string]any{"id": 2, "slug": "github-actions"},
	}
	if run.Status == "completed" {
		action = "completed"
		check["completed_at"] = now
	}
	body, err := json.Marshal(map[string]any{
		"action": action, "check_run": check,
		"repository": map[string]any{"full_name": repo, "name": name, "owner": map[string]string{"login": owner}, "default_branch": "main"},
		"sender":     map[string]string{"login": "github-actions[bot]", "type": "Bot"},
	})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(closeRaceHookSecret))
	mac.Write(body)
	ctx, cancel := replyContext(t)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, listener.BaseURL()+"/webhook/github", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", "check_run")
	req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("close-race-%d-%s", run.ID, action))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := scratchDispatchClient.Do(req)
	if err != nil {
		t.Fatalf("send the check_run of %s at %s in %s: %v", run.Name, head, repo, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the listener's answer to check_run %d: %s, want 200", run.ID, resp.Status)
	}
}

func closeRaceCIRecord(r *doneByChecksRig, repo, head string, run closeRaceRun) {
	t := r.t
	t.Helper()
	kv, err := r.js.KeyValue(t.Context(), "envoy_ci_state")
	if err != nil {
		t.Fatalf("read the listener's CI bucket: %v", err)
	}
	owner, name, _ := strings.Cut(repo, "/")
	key := fmt.Sprintf("%s.%s.pr%d.%s", owner, name, doneByChecksPull, head)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the listener to record "+run.Name+" of "+key+" as "+run.Status, func() bool {
		entry, err := kv.Get(t.Context(), key)
		if err != nil {
			return false
		}
		var saved struct {
			Checks map[string]struct {
				ID     int    `json:"check_run_id"`
				Status string `json:"status"`
			} `json:"checks"`
		}
		if json.Unmarshal(entry.Value(), &saved) != nil {
			return false
		}
		for _, check := range saved.Checks {
			if check.ID == run.ID && check.Status == run.Status {
				return true
			}
		}
		return false
	})
}

func closeRaceCIAnswer(read doneByChecksRead, check, answer string, id int) error {
	block, held := read.check(check)
	subject, named := subjectAt(block.PassStands.Subjects, stepRecordsHead)
	if !held || !named || !subject.Basis.Merged || subject.Basis.PullRequest == nil ||
		*subject.Basis.PullRequest != doneByChecksPull || subject.Answer != answer {
		return fmt.Errorf("%s at the last merged head %s = %+v, want %s on the merged pull request #%d", check, stepRecordsHead, block.PassStands, answer, doneByChecksPull)
	}
	if id != 0 && !slices.Equal(subject.Results, []string{fmt.Sprintf("ci-run:%d", id)}) {
		return fmt.Errorf("%s evidence = %v, want only the derived CI run %d", check, subject.Results, id)
	}
	return nil
}

func awaitCloseRaceRead(r *doneByChecksRig, gate *closeRaceReadGate, news string) {
	t := r.t
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, news+" to ask for an authoritative read", func() bool {
		closeRaceAssertOpen(r, r.key, news+" before the authoritative read")
		select {
		case <-gate.entered:
			return true
		default:
			return false
		}
	})
}

func closeRaceSettlementBoundary(t *testing.T, stream jetstream.Stream) uint64 {
	t.Helper()
	info, err := stream.Info(t.Context())
	if err != nil {
		t.Fatalf("read the notification stream's position before the webhook: %v", err)
	}
	return info.State.LastSeq
}

func awaitCloseRaceSettlement(r *doneByChecksRig, listener *testenvoy.Listener, stream jetstream.Stream, subject, head string, after uint64, want closeRaceRun) []byte {
	t := r.t
	t.Helper()
	var data []byte
	var eventID string
	at := "at " + head
	if head == stepRecordsHead {
		at = "at the merged head"
	}
	// The listener settles each commit separately on the same PR subject. A later
	// settlement for a different head must not hide the envelope we are waiting for.
	next := after + 1
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		msg, err := stream.GetMsg(t.Context(), next, jetstream.WithGetMsgSubject(subject))
		if err != nil {
			return false
		}
		next = msg.Sequence + 1
		var wire struct {
			EventID string `json:"event_id"`
			Payload string `json:"payload"`
		}
		var settlement struct {
			SHA       string         `json:"sha"`
			CheckRuns []closeRaceRun `json:"check_runs"`
		}
		if json.Unmarshal(msg.Data, &wire) != nil || wire.EventID == "" ||
			json.Unmarshal([]byte(wire.Payload), &settlement) != nil || settlement.SHA != head ||
			!slices.ContainsFunc(settlement.CheckRuns, func(run closeRaceRun) bool {
				return run.ID == want.ID && run.Name == want.Name && run.Conclusion == want.Conclusion
			}) {
			return false
		}
		data, eventID = msg.Data, wire.EventID
		return true
	}) {
		t.Fatalf("timed out waiting for the GitHub settlement of run %d %s on %s after sequence %d\nlistener output:\n%s",
			want.ID, at, subject, after, listener.Output())
	}
	r.awaitProcessed("github", eventID)
	t.Logf("the daemon processed GitHub settlement %s for run %d %s", eventID, want.ID, at)
	return data
}

// Write at the listener's output boundary so this case cannot receive a settlement as well.
func putCloseRacePartialCIRecord(t *testing.T, r *doneByChecksRig, unit closeRaceRun) {
	t.Helper()
	ctx := t.Context()
	const bucket = "envoy_ci_state"
	kv, err := r.js.KeyValue(ctx, bucket)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := r.js.Stream(ctx, "KV_"+bucket)
	if err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch's CI record watch to attach", func() bool {
		listed := stream.ListConsumers(ctx)
		filter := "$KV." + bucket + ".*.*.*.*"
		var attached bool
		for consumer := range listed.Info() {
			attached = attached || consumer.Config.FilterSubject == filter || slices.Contains(consumer.Config.FilterSubjects, filter)
		}
		return attached && listed.Err() == nil
	})
	db, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the merged head's previous check-state marks to drain", func() bool {
		var idle bool
		err := db.QueryRow(ctx, `select exists (
			select from pull_request_heads where lower(repo) = $2 and number = $3 and head_sha = $4 and state = 'merged'
		) and not exists (select from check_states_owed where issue_key = $1)`,
			r.key, liveRepo, doneByChecksPull, stepRecordsHead).Scan(&idle)
		return err == nil && idle
	})
	owner, repo, _ := strings.Cut(liveRepo, "/")
	now := time.Now().UTC()
	value, err := json.Marshal(map[string]any{
		"owner": owner, "repo": repo, "number": fmt.Sprint(doneByChecksPull), "sha": stepRecordsHead,
		"last_event_at": now.UnixMilli(), "generation": 1, "schema": 1, "webhook": true, "webhook_at": now.UnixMilli(),
		"checks": map[string]any{
			unit.Name:     map[string]any{"name": unit.Name, "check_run_id": unit.ID, "status": unit.Status, "conclusion": unit.Conclusion, "observed_at": now.Format(time.RFC3339)},
			closeRaceLint: map[string]any{"name": closeRaceLint, "check_run_id": 714, "status": "in_progress", "observed_at": now.Format(time.RFC3339)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(ctx, fmt.Sprintf("%s.%s.pr%d.%s", owner, repo, doneByChecksPull, stepRecordsHead), value); err != nil {
		t.Fatal(err)
	}
}

// delayCloseRaceRead leaves a scheduled read which only an event can make due during the test.
func delayCloseRaceRead(r *doneByChecksRig) time.Time {
	t := r.t
	t.Helper()
	awaitParentStatusRows(r)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the first close read to finish", func() bool {
		var idle bool
		err := r.st.Pool().QueryRow(t.Context(), `select not exists (select from outbox where issue = $1 and kind = 'close_read')`, r.key).Scan(&idle)
		return err == nil && idle
	})
	retry := time.Now().Add(time.Hour)
	enqueueOutbox(t, r.st.Pool(), r.records, mustOutboxRow(t, r.key, record.CloseRead{Generation: r.issueRow(r.key).Generation}, retry))
	return retry
}

func TestACIMergedHeadWakesCloseBeforeRetry(t *testing.T) {
	t.Parallel()
	t.Run("settlement", func(t *testing.T) { mergedHeadWakesCloseBeforeRetry(t, false) })
	t.Run("record_change", func(t *testing.T) { mergedHeadWakesCloseBeforeRetry(t, true) })
}

func mergedHeadWakesCloseBeforeRetry(t *testing.T, fromRecord bool) {
	t.Helper()
	t.Parallel()
	var passing atomic.Bool
	var armed atomic.Pointer[closeRaceReadGate]
	unit := closeRaceRun{ID: 713, Name: closeRaceUnit, Status: "completed", Conclusion: "success"}
	options := closeRaceOptions(t, &armed, "# Verification\n\n"+closeRaceCICheck(closeRaceUnitCheck, closeRaceUnit))
	if fromRecord {
		beforeBoot := options.beforeBoot
		options.beforeBoot = func(r *doneByChecksRig, issues []madeIssue) {
			beforeBoot(r, issues)
			testbuild.ProvisionFixtureBuckets(t, r.dispatch.natsURL)
		}
	}
	options.githubURL = func(base string) string {
		return closeRaceProxy(t, base, func(w http.ResponseWriter, req *http.Request, next http.Handler) {
			if req.URL.Path != "/repos/"+liveRepo+"/commits/"+stepRecordsHead+"/check-runs" {
				next.ServeHTTP(w, req)
				return
			}
			var runs []closeRaceRun
			if passing.Load() {
				runs = []closeRaceRun{unit}
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs}); err != nil {
				t.Errorf("serve the merged head's runs: %v", err)
			}
		})
	}
	r := newDoneByChecksRigWith(t, options)
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	merged := r.mergeOf(r.key, doneByChecksPull, doneByChecksMergeCommit)
	r.awaitCloseRead(r.key, "the merge without CI evidence", merged, func(read doneByChecksRead) error {
		return closeRaceCIAnswer(read, closeRaceUnitCheck, dispatch.PassStandsNo, 0)
	})
	retry := delayCloseRaceRead(r)

	if !fromRecord {
		r.publishSettlementOf(doneByChecksPull, doneByChecksBranchLaterCommit, 1, []string{closeRaceUnit}, nil)
		var due time.Time
		if err := r.st.Pool().QueryRow(t.Context(), `select next_at from outbox where issue = $1 and kind = 'close_read'`, r.key).Scan(&due); err != nil ||
			!due.Equal(retry.Truncate(time.Microsecond)) {
			t.Fatalf("a settlement for the wrong head changed the close read due at %s to %s: %v", retry, due, err)
		}
	}
	gate := armCloseRaceRead(&armed, false)
	after := time.Now()
	passing.Store(true)
	if fromRecord {
		putCloseRacePartialCIRecord(t, r, unit)
	} else {
		// This case sends no listener record change, so only the daemon's settlement can wake the read.
		r.publishSettlementOf(doneByChecksPull, stepRecordsHead, 2, []string{closeRaceUnit}, nil)
	}
	awaitCloseRaceRead(r, gate, "the merged head's CI evidence before the retry")
	gate.release <- false
	r.awaitCloseRead(r.key, "the final head's passing CI evidence", after, func(read doneByChecksRead) error {
		return closeRaceCIAnswer(read, closeRaceUnitCheck, dispatch.PassStandsYes, unit.ID)
	})
	r.awaitIssue(r.key, "the immediate close read", inPhase(phase.Done))
	awaitParentBoardStatus(r, record.DoneStatus)
}

// TestCloseRacesCIEvidence checks v-close-races: real CI news about the merged head prompts
// an authoritative read, and neither a signal nor a wrong, incomplete or failed read can close it.
func TestCloseRacesCIEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		active bool
	}{
		{name: "without a pull request list"},
		{name: "with another check active", active: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var armed atomic.Pointer[closeRaceReadGate]
			var published atomic.Pointer[[]closeRaceRun]
			var reads atomic.Int64
			var settlementOnly atomic.Bool
			var listener *testenvoy.Listener
			verification := "# Verification\n\n" + closeRaceCICheck(closeRaceUnitCheck, closeRaceUnit)
			if tc.active {
				verification += "\n" + closeRaceCICheck(closeRaceLintCheck, closeRaceLint)
			}
			options := closeRaceOptions(t, &armed, verification)
			tune := options.tune
			options.tune = func(o *overrides) {
				tune(o)
				o.dropConsumedEvent = func(fact intake.Fact) bool {
					state, ok := fact.(intake.DispatchCheckState)
					return ok && state.Key == doneByChecksIssue && settlementOnly.Load()
				}
			}
			if !tc.active {
				options.issues[0].head = doneByChecksBranchLaterCommit
			}
			configure := options.beforeBoot
			options.beforeBoot = func(r *doneByChecksRig, issues []madeIssue) {
				configure(r, issues)
				testbuild.ProvisionFixtureBuckets(t, r.dispatch.natsURL)
				listener = testenvoy.Start(t, testbuild.EnvoyBinary(t, "./cmd/listener"), r.dispatch.natsURL, testenvoy.Options{
					MachineID: "close-races",
					Env:       []string{"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + closeRaceHookSecret, "ENVOY_REVIEWER_APP_ID=1"},
				})
			}
			options.githubURL = func(base string) string {
				return closeRaceProxy(t, base, func(w http.ResponseWriter, req *http.Request, next http.Handler) {
					if req.URL.Path == "/repos/"+liveRepo+"/commits/"+stepRecordsHead+"/check-runs" {
						reads.Add(1)
						runs := []closeRaceRun{}
						if reported := published.Load(); reported != nil {
							runs = *reported
						}
						w.Header().Set("Content-Type", "application/json")
						if err := json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs}); err != nil {
							t.Errorf("serve the check runs of the merged head: %v", err)
						}
						return
					}
					next.ServeHTTP(w, req)
				})
			}
			r := newDoneByChecksRigWith(t, options)
			recordOutboxWrites(t, r.st.Pool())
			if !tc.active {
				r.standIn.synchronizeRigPull(doneByChecksPull, rigDaemonPush{
					Head: stepRecordsHead, Parents: []string{doneByChecksBranchLaterCommit}, Main: doneByChecksBaseCommit,
				}, true)
				r.awaitProcessed("github", r.publishPull(doneByChecksPull, "synchronize"))
			}
			unit := closeRaceRun{ID: 710, Name: closeRaceUnit, Status: "completed", Conclusion: "success"}
			lint := closeRaceRun{ID: 711, Name: closeRaceLint, Status: "in_progress"}
			if tc.active {
				published.Store(&[]closeRaceRun{lint})
				postCloseRaceRun(t, listener, liveRepo, stepRecordsHead, lint, false)
				closeRaceCIRecord(r, liveRepo, stepRecordsHead, lint)
			}
			r.walkToMerging(doneByChecksPull, stepRecordsHead)
			merged := r.mergeOf(r.key, doneByChecksPull, doneByChecksMergeCommit)
			r.awaitCloseRead(r.key, "the merge without CI evidence", merged, func(read doneByChecksRead) error {
				return closeRaceCIAnswer(read, closeRaceUnitCheck, dispatch.PassStandsNo, 0)
			})
			closeRaceAssertOpen(r, r.key, "the merge without evidence")

			stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
			if err != nil {
				t.Fatal(err)
			}
			subject := fmt.Sprintf("notifications.github.acme.widgets.pr.%d.checks", doneByChecksPull)

			if tc.active {
				gate := armCloseRaceRead(&armed, false)
				after := time.Now()
				observed := reads.Load()
				published.Store(&[]closeRaceRun{unit, lint})
				postCloseRaceRun(t, listener, liveRepo, stepRecordsHead, unit, false)
				closeRaceCIRecord(r, liveRepo, stepRecordsHead, unit)
				awaitCloseRaceRead(r, gate, "a passing check while the other check is active")
				gate.release <- false
				r.awaitCloseRead(r.key, "the first CI pass with another check active", after, func(read doneByChecksRead) error {
					if err := closeRaceCIAnswer(read, closeRaceUnitCheck, dispatch.PassStandsYes, unit.ID); err != nil {
						return err
					}
					return closeRaceCIAnswer(read, closeRaceLintCheck, dispatch.PassStandsNo, 0)
				})
				if reads.Load() <= observed {
					t.Fatal("the CI news beside a running check did not reach the authoritative GitHub read")
				}
				closeRaceAssertOpen(r, r.key, "one required check still active")
			} else {
				// Keep Dispatch's CI record but drop its check-state wake during this part
				// of the test. Only the right GitHub settlement may bring the retry forward.
				settlementOnly.Store(true)
				retry := delayCloseRaceRead(r)
				previous := closeRaceSettlementBoundary(t, stream)
				for _, input := range []struct{ repo, head string }{
					{liveRepo, doneByChecksBranchLaterCommit}, {"unrelated/widgets", stepRecordsHead},
				} {
					wrong := unit
					wrong.ID += 10
					if input.repo != liveRepo {
						wrong.ID++
					}
					postCloseRaceRun(t, listener, input.repo, input.head, wrong, true)
					closeRaceCIRecord(r, input.repo, input.head, wrong)
					if input.repo == liveRepo {
						// Finish the stale settlement before arming the read for the right
						// head. The unrelated repository has a different subject and is
						// not in the daemon's GitHub consumer filter.
						awaitCloseRaceSettlement(r, listener, stream, subject, input.head, previous, wrong)
					}
					var board dispatch.IssueResults
					r.person(http.MethodGet, "/api/v1/issues/"+r.key+"/results", nil, http.StatusOK, &board)
					if err := closeRaceCIAnswer(doneByChecksRead{answer: record.CheckReadAnswer{Results: board}}, closeRaceUnitCheck, dispatch.PassStandsNo, 0); err != nil {
						t.Fatalf("a success from the wrong repository or head counted: %v", err)
					}
					closeRaceAssertOpen(r, r.key, "a passing event at the wrong repository or head")
				}
				var due time.Time
				if err := r.st.Pool().QueryRow(t.Context(), `select next_at from outbox where issue = $1 and kind = 'close_read'`, r.key).Scan(&due); err != nil ||
					!due.Equal(retry.Truncate(time.Microsecond)) {
					t.Fatalf("wrong-head or unrelated CI changed the close read due at %s to %s: %v", retry, due, err)
				}
				previous = closeRaceSettlementBoundary(t, stream)
				failed := armCloseRaceRead(&armed, false)
				at := time.Now()
				postCloseRaceRun(t, listener, liveRepo, stepRecordsHead, unit, true)
				closeRaceCIRecord(r, liveRepo, stepRecordsHead, unit)
				t.Logf("the listener recorded run %d in the CI bucket at the merged head", unit.ID)
				awaitCloseRaceSettlement(r, listener, stream, subject, stepRecordsHead, previous, unit)
				awaitCloseRaceRead(r, failed, "the settlement with no pull request list")
				t.Log("the settlement with no pull request list asked for an authoritative read before the retry")
				published.Store(&[]closeRaceRun{unit})
				var board dispatch.IssueResults
				r.person(http.MethodGet, "/api/v1/issues/"+r.key+"/results", nil, http.StatusOK, &board)
				if err := closeRaceCIAnswer(doneByChecksRead{answer: record.CheckReadAnswer{Results: board}}, closeRaceUnitCheck, dispatch.PassStandsYes, unit.ID); err != nil {
					t.Fatalf("failure control: GitHub did not have passing evidence for an unblocked reader: %v", err)
				}
				published.Store(nil)
				failed.release <- true
				testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to record the failed authoritative read", func() bool {
					var reason string
					err := r.st.Pool().QueryRow(t.Context(), `select failure from close_reads where issue = $1 and read_at > $2`, r.key, at).Scan(&reason)
					return err == nil && strings.Contains(reason, closeRaceReadFailure)
				})
				closeRaceAssertOpen(r, r.key, "an unavailable authoritative answer")
				t.Log("the daemon recorded the failed authoritative read and kept the issue open")
				settlementOnly.Store(false)
				unit.ID++
			}

			previous := closeRaceSettlementBoundary(t, stream)
			gate := armCloseRaceRead(&armed, false)
			final := unit
			if tc.active {
				lint.Status, lint.Conclusion = "completed", "success"
				final = lint
			}
			postCloseRaceRun(t, listener, liveRepo, stepRecordsHead, final, !tc.active)
			closeRaceCIRecord(r, liveRepo, stepRecordsHead, final)
			awaitCloseRaceRead(r, gate, "the final CI settlement")

			// The daemon must lose the process that started the read, not simply retry after
			// receiving its answer. GitHub starts answering with both conclusions while it is down.
			at := time.Now()
			r.restartWith(func() {
				testwait.Receive(t, "the old daemon's blocked HTTP read to be cancelled", gate.cancelled)
				if tc.active {
					published.Store(&[]closeRaceRun{unit, lint})
				} else {
					published.Store(&[]closeRaceRun{unit})
				}
			})
			r.awaitCloseRead(r.key, "the restart during the final read", at, func(read doneByChecksRead) error {
				if err := closeRaceCIAnswer(read, closeRaceUnitCheck, dispatch.PassStandsYes, unit.ID); err != nil {
					return err
				}
				if tc.active {
					return closeRaceCIAnswer(read, closeRaceLintCheck, dispatch.PassStandsYes, lint.ID)
				}
				return nil
			})
			r.awaitIssue(r.key, "passing CI evidence at the last merged head", inPhase(phase.Done))
			awaitParentBoardStatus(r, record.DoneStatus)
			awaitParentStatusRows(r)
			envelope := awaitCloseRaceSettlement(r, listener, stream, subject, stepRecordsHead, previous, final)
			consumer, err := stream.Consumer(t.Context(), "legion-go-"+r.cfg.Project+"-github")
			if err != nil {
				t.Fatalf("open the daemon's GitHub consumer: %v", err)
			}
			duplicate, err := r.js.Publish(t.Context(), subject, envelope)
			if err != nil {
				t.Fatalf("redeliver the identical GitHub settlement: %v", err)
			}
			testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to acknowledge the duplicate settlement", func() bool {
				info, err := consumer.Info(t.Context())
				return err == nil && info.AckFloor.Stream >= duplicate.Sequence
			})
			if shown := scratchIssueOf(t, r.dispatch.base, r.key); shown.Status != record.DoneStatus || closeRaceDoneWrites(r, r.key) != 1 {
				t.Errorf("duplicate settlement left Dispatch status %s with %d queued done writes; want done with one write", shown.Status, closeRaceDoneWrites(r, r.key))
			}
			if event, found, err := r.eventOf(r.key, func(event doneByChecksEvent) bool { return event.Type == "result.recorded" }); err != nil || found {
				t.Errorf("a manual result decided the CI-only test: event=%+v found=%v error=%v", event, found, err)
			}
		})
	}
}
