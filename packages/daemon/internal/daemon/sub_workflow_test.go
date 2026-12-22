package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The driver control starts a separate implementation of the same work in the parent.
func TestChildBindingIsOneWorkflowAcrossReplay(t *testing.T) {
	t.Parallel()
	w := newBoundWorkflow(t, workflowNATS(t), nil, "", nil)
	w.selectParent(false, false)
	w.startChild()
	w.runChild(mergingChildPlan(), false, nil)
	w.r.waitPhaseOf(w.child, phase.Accepting)
	w.r.waitStepsOf(w.child, "the tester's pass and the next acceptance before replay", func(read stepRecordsRead) error {
		tested, accepted := read.find("step", 2, 1), read.find("step", 3, 1)
		if tested.Result != "passed" || tested.Session == "" || accepted.Role != "acceptance" {
			return fmt.Errorf("tester pass or acceptance not yet published: %+v, %+v", tested, accepted)
		}
		return nil
	})
	w.assertReplay()
}

// The HTTP barrier leaves the pending operation durable while the old root delivery is leased.
// Dropping the first successful receipt exercises retry of the same committed Dispatch write.
func TestStagedChildBindingFencesAnOldStartAndReplaysItsOutcome(t *testing.T) {
	t.Parallel()
	for _, rejected := range []bool{false, true} {
		name := "lost successful receipt"
		if rejected {
			name = "terminal refusal"
		}
		t.Run(name, func(t *testing.T) {
			waiting, resume := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			lost := errors.New("lost committed reply")
			var sends atomic.Int32
			var lostOnce atomic.Bool
			r := newTakeInRig(t, 1, func(board *scratchDispatch) string {
				origin, err := url.Parse(board.base)
				if err != nil {
					t.Fatal(err)
				}
				proxy := httputil.NewSingleHostReverseProxy(origin)
				proxy.ModifyResponse = func(res *http.Response) error {
					if strings.HasSuffix(res.Request.URL.Path, "/take-in") && res.StatusCode == http.StatusOK && lostOnce.CompareAndSwap(false, true) {
						return lost
					}
					return nil
				}
				proxy.ErrorHandler = func(w http.ResponseWriter, req *http.Request, err error) {
					if errors.Is(err, lost) {
						panic(http.ErrAbortHandler)
					}
					http.Error(w, err.Error(), http.StatusBadGateway)
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/take-in") {
						if sends.Add(1) == 1 {
							close(waiting)
						}
						select {
						case <-resume:
						case <-req.Context().Done():
							return
						}
						if rejected {
							w.Header().Set("Content-Type", "application/json")
							w.Header().Set("Idempotency-Key", req.Header.Get("Idempotency-Key"))
							w.WriteHeader(http.StatusForbidden)
							_, _ = w.Write([]byte(`{"code":"ROLE_HOLDER_FORBIDDEN","error":"Dispatch refused this management move"}`))
							return
						}
					}
					proxy.ServeHTTP(w, req)
				}))
				t.Cleanup(server.Close)
				return server.URL
			})
			parent, owner := r.key, r.worker(claim.RoleArchitect)
			child := newTakeInChild(r)
			holdTakeInRootStarts(r)
			queueTakeInRoot(r, child)
			var oldStart int64
			testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "ordinary admission to queue but not act on the child's architect start", func() bool {
				return r.st.Pool().QueryRow(t.Context(), `select id from outbox where issue=$1 and kind='supervise'
					and payload->>'op'='start' and payload->>'role'='architect' and payload->>'tree'=$1`, child).Scan(&oldStart) == nil
			})
			var originalGeneration uint64
			if err := r.st.Pool().QueryRow(t.Context(), `select generation from issues where key=$1`, child).Scan(&originalGeneration); err != nil {
				t.Fatal(err)
			}
			p := tasksPlan{order: []string{"f"}, issues: map[string]string{"f": child}}
			doc := r.document("plan.md", r.planText(p))
			readStatus := func(version int) (int, string, stagedWorkflowAnswer) {
				t.Helper()
				status, body := r.registerPlanAs(owner, parent, doc, version)
				var answer stagedWorkflowAnswer
				_ = json.Unmarshal([]byte(body), &answer)
				return status, body, answer
			}
			owner.ownTurn()
			var oldOperation string
			if !rejected {
				var priorContract int
				for _, entry := range api.NumberedEntries() {
					if entry.Slug == "plan-staged" {
						priorContract = entry.Number - 1
						break
					}
				}
				if priorContract <= 0 {
					t.Fatal("no contract preceding plan-staged")
				}
				oldBody, err := json.Marshal(api.PlanRegisterRequest{GrantID: owner.grant(), Issue: parent, ArtifactID: doc, Version: 1})
				if err != nil {
					t.Fatal(err)
				}
				old, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.d.base+"/legion/v1/plans/register", bytes.NewReader(oldBody))
				if err != nil {
					t.Fatal(err)
				}
				old.Header.Set("Content-Type", "application/json")
				old.Header.Set("Legion-Plugin-Contract", strconv.Itoa(priorContract))
				status, body := r.send(old)
				if status != http.StatusAccepted {
					t.Fatalf("old contract registering a child binding = %d %s; want 202", status, body)
				}
				var answer map[string]json.RawMessage
				if err := json.Unmarshal(body, &answer); err != nil || answer == nil {
					t.Fatalf("old contract did not receive a JSON object: %s (%v)", body, err)
				}
				if answer["plan"] != nil || answer["staged"] != nil {
					t.Fatalf("old contract response %s claims a selected plan or exposes the staged field", body)
				}
				// Read the reservation before a current client can create it.
				if err := r.st.Pool().QueryRow(t.Context(), `select p.operation::text
					from staged_plan_versions p join take_ins t on t.operation=p.operation
					where p.issue=$1 and p.artifact_id=$2 and p.version=1 and p.state='pending'
					and t.parent=p.issue and t.kind='sub_workflow' and t.state='pending' and $3=any(t.issues)`,
					parent, doc, child).Scan(&oldOperation); err != nil {
					t.Fatalf("old contract left no pending reservation for %s: %v", child, err)
				}
			}
			status, body, first := readStatus(1)
			if status != http.StatusAccepted || first.Staged.State != "pending" || first.Staged.Operation == "" {
				t.Fatalf("the initial child binding did not stage: %d %s", status, body)
			}
			if !rejected && first.Staged.Operation != oldOperation {
				t.Fatalf("current client did not recover the old client's reservation %s: %s", oldOperation, body)
			}
			select {
			case <-waiting:
			case <-time.After(stepRecordsWait):
				t.Fatal("the pending binding reached no Dispatch management write")
			}
			if n := r.workflowCount(`select count(*) from take_ins where operation=$1 and kind='sub_workflow' and state='pending' and $2=any(issues)`,
				first.Staged.Operation, child); n != 1 {
				t.Fatalf("the staged plan left %d pending sub-workflow reservations for %s, want one", n, child)
			}
			if status, body, again := readStatus(1); status != http.StatusAccepted || again.Staged != first.Staged {
				t.Fatalf("while the send was held, retry changed the pending operation: %d %s", status, body)
			}
			if rejected {
				p.steps = map[string]string{"f": "implementer tester"}
				version := r.writeComposition(p)
				denied, refusal := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
					GrantID: "unknown", Issue: parent, ArtifactID: doc, Version: version,
				}, false)
				var failure api.Failure
				if denied != http.StatusForbidden || json.Unmarshal(refusal, &failure) != nil || failure.Code != "GRANT_UNAVAILABLE" {
					t.Fatalf("competing registration without a valid grant = %d %s; want 403 GRANT_UNAVAILABLE", denied, refusal)
				}
				status, body, competing := readStatus(version)
				if status != http.StatusAccepted || competing.Staged != first.Staged {
					t.Fatalf("competing version %d = %d %s; want 202 for the same pending operation %s",
						version, status, body, first.Staged.Operation)
				}
				versions := r.workflowCount(`select count(*) from staged_plan_versions where issue=$1`, parent)
				reservations := r.workflowCount(`select count(*) from take_ins where $1=any(issues)`, child)
				selected := r.workflowCount(`select count(*) from issue_plans where issue=$1`, parent)
				if versions != 1 || reservations != 1 || selected != 0 {
					t.Fatalf("competing registration left %d staged versions, %d child reservations and %d selected plans; want 1, 1 and 0",
						versions, reservations, selected)
				}
			}
			r.exec(`drop trigger delay_take_in_root_start on outbox; drop function delay_take_in_root_start()`)
			var releasedAt time.Time
			if err := r.st.Pool().QueryRow(t.Context(), `update outbox set next_at=now() where id=$1 returning next_at`, oldStart).Scan(&releasedAt); err != nil {
				t.Fatalf("release the exact competing start after staging: %v", err)
			}
			wantWait := fmt.Sprintf("the start of %s waits for sub-workflow operation %s", child, first.Staged.Operation)
			testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the old start to release its lease and wait for the pending operation", func() bool {
				return r.workflowCount(`select count(*) from outbox where id=$1 and lease_token='' and lease_until is null
					and next_at>$2 and last_error=$3`, oldStart, releasedAt, wantWait) == 1
			})
			if got := r.issueLaunches(child); len(got) != 0 || r.workflowCount(`select count(*) from issue_plans where issue=$1`, parent) != 0 {
				t.Fatalf("the pending operation activated a plan or independent child work: launches %v", got)
			}
			release()
			final := "taken"
			if rejected {
				final = "refused"
			}
			var outcome stagedWorkflowAnswer
			testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the operation to retain its terminal outcome", func() bool {
				status, body, reply := readStatus(1)
				if status != reply.status() || reply.Staged.Operation != first.Staged.Operation {
					t.Fatalf("the staged retry lost its operation: %d %s", status, body)
				}
				outcome = reply
				return reply.Staged.State == final
			})
			if rejected {
				testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the original root start to run after Dispatch refused the reservation", func() bool {
					for _, call := range r.rt.Calls() {
						if call.Method == "Spawn" && call.Spec.Issue == child && call.Spec.Tree == child && call.Spec.Role == claim.RoleArchitect {
							return true
						}
					}
					return false
				})
			} else {
				noRootLaunch(r, child)
				var tree, hierarchyParent string
				var generation uint64
				err := r.st.Pool().QueryRow(t.Context(), `select tree, coalesce(parent, ''), generation from issues where key=$1`, child).
					Scan(&tree, &hierarchyParent, &generation)
				if err != nil || tree != parent || hierarchyParent != "" || generation != originalGeneration {
					t.Fatalf("committed child %s belongs to tree %s, parent %q, generation %d (%v); want tree %s, no Dispatch parent and generation %d before any launch",
						child, tree, hierarchyParent, generation, err, parent, originalGeneration)
				}
			}
			owner.endTurn()
			r.restartAttestation()
			owner.ownTurn()
			status, body, again := readStatus(1)
			owner.endTurn()
			if status != http.StatusOK || again != outcome {
				t.Fatalf("restart lost the operation's %s receipt: %d %s", final, status, body)
			}
			var events []scratchEvent
			if err := r.personRead("/api/v1/issues/"+parent+"/events", &events); err != nil {
				t.Fatal(err)
			}
			var receipts []dispatch.TakeInReceipt
			for _, event := range events {
				var data struct {
					TakenIn *dispatch.TakeInReceipt `json:"taken_in"`
				}
				if event.Type == "issue.updated" && json.Unmarshal(event.Payload, &data) == nil && data.TakenIn != nil {
					receipts = append(receipts, *data.TakenIn)
				}
			}
			bindings := r.workflowCount(`select count(*) from sub_workflows where issue=$1 and child=$2`, parent, child)
			selected := r.workflowCount(`select count(*) from issue_plans where issue=$1`, parent)
			if rejected {
				if bindings != 0 || selected != 0 || len(receipts) != 0 || outcome.Staged.Code == "" {
					t.Fatalf("a refused move activated the staged version: %d bindings, %d plans, Dispatch receipts %+v, outcome %+v", bindings, selected, receipts, outcome)
				}
				return
			}
			if !lostOnce.Load() || sends.Load() < 2 || bindings != 1 || selected != 1 || len(receipts) != 1 ||
				receipts[0].Operation != first.Staged.Operation || receipts[0].Kind != "sub_workflow" ||
				len(receipts[0].Children) != 1 || receipts[0].Children[0].Child != child || receipts[0].Children[0].ManagementRevision <= 0 {
				t.Fatalf("lost receipt did not act exactly once: dropped %t, %d sends, %d bindings, %d plans, Dispatch receipts %+v",
					lostOnce.Load(), sends.Load(), bindings, selected, receipts)
			}
			if r.workflowCount(`select count(*) from sub_workflows where issue=$1 and child=$2 and revision=$3`,
				parent, child, receipts[0].Children[0].ManagementRevision) != 1 {
				t.Fatalf("the binding did not keep Dispatch's revision for %s: %+v", child, receipts[0])
			}
			r.approveDesignGate()
			reportOwnerDesign(t, r.d, owner.grant())
			childOwner := r.tokenOf(child, claim.RoleArchitect)
			testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "one actual manager of the bound child", func() bool {
				r.attach()
				return r.claims[childOwner] != nil
			})
			if got := r.issueLaunches(child); len(got) != 1 || r.claims[childOwner].tree != parent {
				t.Fatalf("child %s has launches %v and architect in tree %s after replay; want one launch and tree %s",
					child, got, r.claims[childOwner].tree, parent)
			}
			if r.workflowCount(`select count(*) from claims where token=$1 and last_start_row=$2`, childOwner, oldStart) != 0 {
				t.Fatalf("the independent start row %d reached the bound child's architect", oldStart)
			}
			noRootLaunch(r, child)
			r.checkSubOwnerPrompt(childOwner)
		})
	}
}

func TestChildBindingRefusalDoesNotSelectAnyOfTheVersion(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"self cycle", "ancestor cycle", "other project", "another declaration", "live child"} {
		t.Run(reason, func(t *testing.T) {
			r := newTakeInRig(t, 2, nil)
			parent, other := r.issues[0].key, r.issues[1].key
			child := newTakeInChild(r)
			key := parent
			owner := r.workerOf(parent, claim.RoleArchitect)
			try := child
			switch reason {
			case "self cycle":
				try = parent
			case "ancestor cycle":
				first := r.document("plan.md", r.planText(tasksPlan{order: []string{"f"}, issues: map[string]string{"f": child}}))
				r.selectStagedWorkflow(owner, parent, first, 1)
				queueTakeInRoot(r, child)
				r.approveDesignGate()
				reportOwnerDesign(t, r.d, owner.grant())
				childClaim := r.tokenOf(child, claim.RoleArchitect)
				testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the bound child's architect to start", func() bool {
					r.attach()
					return r.claims[childClaim] != nil
				})
				key, owner, try = child, r.claims[childClaim], parent
			case "other project":
				project := "CW" + randomSuffix(t)[:6]
				r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Other workflow"}, http.StatusCreated, nil)
				var external createdIssue
				r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": "Unserved workflow"}, http.StatusCreated, &external)
				try = external.Key
			case "another declaration":
				first := r.document("plan.md", r.planText(tasksPlan{order: []string{"original"}, issues: map[string]string{"original": child}}))
				r.selectStagedWorkflow(owner, parent, first, 1)
				key, owner = other, r.workerOf(other, claim.RoleArchitect)
			case "live child":
				try = other
			}
			r.key = key
			p := tasksPlan{order: []string{"refused", "unchanged"}, issues: map[string]string{"refused": try},
				steps: map[string]string{"unchanged": "implementer tester"},
				needs: map[string][]string{"unchanged": {"refused"}}}
			doc := r.document("plan.md", r.planText(p))
			plans := r.workflowCount(`select count(*) from issue_plans where issue=$1`, key)
			bindings := r.workflowCount(`select count(*) from sub_workflows where issue=$1`, key)
			owner.ownTurn()
			status, body := r.registerPlanAs(owner, key, doc, 1)
			owner.endTurn()
			wantWorkflowRefusal(t, status, body, "refused", try)
			if got := r.workflowCount(`select count(*) from issue_plans where issue=$1`, key); got != plans {
				t.Fatalf("%s refusal partially selected the version: %d plans -> %d", reason, plans, got)
			}
			if got := r.workflowCount(`select count(*) from sub_workflows where issue=$1`, key); got != bindings {
				t.Fatalf("%s refusal wrote a binding: %d -> %d", reason, bindings, got)
			}
			if r.workflowCount(`select count(*) from plan_tasks where issue=$1 and task='unchanged'`, key) != 0 {
				t.Fatalf("%s refusal activated the valid sibling of the refused task", reason)
			}
		})
	}
}

// A real acceptance pass without a report must not start the merger. Readiness after a report
// is still distinct from a verified issue close.
func TestBoundChildReportsThenAcceptsItsPullRequest(t *testing.T) {
	t.Parallel()
	t.Run("child merges after report", func(t *testing.T) {
		w := newBoundWorkflow(t, workflowNATS(t), nil, "", nil)
		w.selectParent(false, true)
		w.startChild()
		w.runChild(mergingChildPlan(), false, nil)
		w.r.waitPhaseOf(w.child, phase.Accepting)
		w.r.signComposition(w.owner, w.child, "work")
		w.r.waitStepsOf(w.child, "the child's acceptance before its report", func(read stepRecordsRead) error {
			if got := read.find("step", 3, 1); got.Role != "acceptance" || got.Result != "passed" {
				return fmt.Errorf("the child has not passed its listed acceptance: %+v", got)
			}
			return nil
		})
		if w.r.workflowCount(`select count(*) from step_starts where issue=$1 and kind='merge'`, w.child) != 0 {
			t.Fatal("the child started merging after acceptance without a sub-workflow report")
		}
		w.takeReport(w.r.lasts["work"])
		w.r.walkOn(nil)
		w.assertReferenceHasNoRun()
	})
	t.Run("parent merge contains the child", func(t *testing.T) {
		w := newBoundWorkflow(t, workflowNATS(t), nil, "", nil)
		w.selectParent(true, true)
		w.startChild()
		w.runChild(nonMergingChildPlan(), false, nil)
		w.beforeContainingMerge(nil)
		w.passVerification()
	})
	t.Run("child reports after its containing merge", func(t *testing.T) {
		w := newBoundWorkflow(t, workflowNATS(t), nil, "", nil)
		r := w.r
		w.selectParent(true, true)
		w.startChild()
		plan := nonMergingChildPlan()
		w.runChild(plan, false, nil)
		childHead := r.lasts["work"]
		w.takeReport(childHead)
		r.key = w.parent
		c, h := r.stepWhere("h's first implementation after f reports readiness", func(s taskStep) bool { return s.task == "h" && s.place == 1 })
		r.workStep(c, h)
		merged := w.squashContainingTask(childHead, func() {
			// Keep the child's passed work but supersede its report after h reaches merging.
			// This lets the real merge arrive with no current report for its child.
			r.key = w.child
			previous := w.version
			version := r.writePlanText(r.planText(plan) + "The next report belongs to this version of the plan.\n")
			if version <= w.version {
				t.Fatalf("the child's replacement plan did not advance version %d: got %d", w.version, version)
			}
			w.owner.ownTurn()
			r.giveComposition(w.owner, w.child, w.childPlan, version)
			w.owner.endTurn()
			w.version = version
			if r.workflowCount(`select count(*) from sub_workflows where child=$1 and reported_version=$2 and not report_current`,
				w.child, previous) != 1 {
				t.Fatal("the previous report was not retained and marked non-current after the child's plan changed")
			}
			r.key = w.parent
		})
		testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the containing merge to wait for an eligible child report", func() bool {
			return r.workflowCount(`select count(*) from sub_workflow_merges where child=$1 and merge_commit=$2 and required_heads='{}'`,
				w.child, merged.commit) == 1
		})
		w.requireOpenBeforePass()
		r.key = w.child
		w.takeReport(childHead)
		w.waitForInclusion(merged, childHead)
		w.passVerification()
	})
}

// A person's todo starts a new run of the bound child while the old report is reading.
// The old report must not write a receipt for work of the new generation.
func TestBoundChildReportIsStaleWhenWorkReturnsDuringCompare(t *testing.T) {
	t.Parallel()
	var target atomic.Pointer[string]
	entered, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	w := newBoundWorkflow(t, workflowNATS(t), nil, "", func(r *tasksRig) {
		r.githubBefore = func(req *http.Request) {
			path := target.Load()
			if path == nil || req.URL.Path != *path || !target.CompareAndSwap(path, nil) {
				return
			}
			close(entered)
			select {
			case <-resume:
			case <-req.Context().Done():
			}
		}
	})
	w.selectParent(true, true)
	w.startChild()
	plan := nonMergingChildPlan()
	plan.order = []string{"input", "work"}
	plan.steps["input"] = "implementer tester"
	plan.needs = map[string][]string{"work": {"input"}}
	w.runChild(plan, false, nil)
	w.owner.ownTurn()
	plan.order = append(plan.order, "returning-test")
	plan.steps["returning-test"] = "tester"
	plan.needs["returning-test"] = []string{"work"}
	plan.attests = map[string][]string{"returning-test": {"work"}}
	version := w.r.writeComposition(plan)
	status, body := w.r.registerPlanAs(w.owner, w.child, w.childPlan, version)
	wantWorkflowRefusal(t, status, body, "PLAN_REFUSED", "task work is running, so a later version can change only its text.")
	w.waitReportHeads()
	joined := w.r.lasts["work"]
	path := "/repos/" + liveRepo + "/compare/" + w.r.lasts["input"] + "..." + joined
	target.Store(&path)
	req := w.reportBody(w.owner.grant(), joined)
	type answer struct {
		status int
		body   string
	}
	answers := make(chan answer, 1)
	go func() {
		status, body := w.r.d.request(http.MethodPost, "/legion/v1/sub-workflows/report", req, false)
		answers <- answer{status, string(body)}
	}()
	select {
	case <-entered:
	case got := <-answers:
		t.Fatalf("the report never reached its ancestry read: %d %s", got.status, got.body)
	case <-time.After(stepRecordsWait):
		t.Fatal("the report never reached its ancestry read")
	}
	movedByPerson(t, w.r.dispatch.base, w.child, "todo")
	testwait.Eventually(t, "the person's todo to start a new generation of the bound child", func() bool {
		return w.r.workflowCount(`select count(*) from issues where key=$1 and generation=$2`, w.child, w.generation+1) == 1
	})
	// Keep the same selected plan and the binding in the new run. Without those
	// prerequisites the report would read stale even without the generation fence.
	w.r.giveComposition(w.owner, w.child, w.childPlan, w.version)
	if w.r.workflowCount(`select count(*) from issue_plans where issue=$1 and generation=$2 and version=$3`,
		w.child, w.generation+1, w.version) != 1 ||
		w.r.workflowCount(`select count(*) from sub_workflows where issue=$1 and child=$2 and started`,
			w.parent, w.child) != 1 {
		t.Fatal("the new generation must have the same plan version and active binding")
	}
	release()
	select {
	case got := <-answers:
		wantWorkflowRefusal(t, got.status, got.body, "REPORT_STALE", "read the current sub-workflow generation and plan")
	case <-time.After(stepRecordsWait):
		t.Fatal("the fenced report did not answer")
	}
	w.owner.endTurn()
	if w.r.workflowCount(`select count(*) from sub_workflows where child=$1 and reported_version > 0`, w.child) != 0 {
		t.Fatal("the stale report updated the binding")
	}
}

func (w *boundWorkflow) addReturningAttester(p tasksPlan, task string) {
	r := w.r
	r.t.Helper()
	r.key = w.child
	p.order = append(p.order, "returning-test")
	if p.needs == nil {
		p.needs = map[string][]string{}
	}
	p.needs["returning-test"] = []string{task}
	p.steps["returning-test"] = "tester"
	p.attests = map[string][]string{"returning-test": {task}}
	w.version = r.writeComposition(p)
	r.giveComposition(w.owner, w.child, w.childPlan, w.version)
	c, step := r.stepWhere("the added tester to read already passed work", func(s taskStep) bool { return s.task == "returning-test" && s.phase == string(phase.Testing) })
	req := api.HandoffCompleteRequest{
		Summary: "The new check withdraws its pass for the input.", Verdict: "fail",
		Commit: r.repo.Head(r.t, step.branch), FailedTasks: []string{task}, Report: r.report(c.session, "test"),
	}
	if status, body := r.complete(c, req); status != http.StatusOK {
		r.t.Fatalf("the added tester could not revoke the completed input: %d %s", status, body)
	}
	c.endTurn()
	w.passedPlaces["returning-test"] = 1
}

func (w *boundWorkflow) passReturnedWorkAtSameHead(task, head string) string {
	r := w.r
	r.t.Helper()
	c, step := r.stepWhere("the returned work's replacement implementation", func(s taskStep) bool { return s.task == task && s.phase == string(phase.Implementing) })
	if got := r.repo.Head(r.t, step.branch); got != head {
		r.t.Fatalf("the replacement did not stay at the same commit: %s -> %s", head, got)
	}
	if status, body := r.complete(c, api.HandoffCompleteRequest{Summary: "The input still holds at this commit.",
		Commit: head, Report: r.report(c.session, "implement")}); status != http.StatusOK {
		r.t.Fatalf("report the replacement attempt at the unchanged commit: %d %s", status, body)
	}
	c.endTurn()
	r.finishCompositionTask(task)
	attester, reread := r.stepWhere("the added tester to reread the returned work", func(s taskStep) bool { return s.task == "returning-test" && s.phase == string(phase.Testing) })
	r.workStep(attester, reread)
	passed := r.repo.Head(r.t, reread.branch)
	if !r.ancestor(head, passed) {
		r.t.Fatal("the replacement attestation did not read the returned work")
	}
	r.lasts["returning-test"] = passed
	return passed
}

// A grandchild invalidates both reports when its attester returns its work. Keeping the Git head
// unchanged makes an implementation that compares only the reported heads fail.
func TestNestedBindingReportRevisionInvalidatesTheParentAtTheSameHead(t *testing.T) {
	t.Parallel()
	w := newBoundWorkflow(t, workflowNATS(t), nil, "", nil)
	w.selectParent(true, true)
	w.startChild()
	r := w.r
	var grandchild createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "parent": w.child,
		"title": "Read the histogram", "spec": "Read each completed histogram cell."}, http.StatusCreated, &grandchild)
	if grandchild.Key == "" {
		t.Fatal("the grandchild was not created")
	}
	r.key = w.child
	g := &boundWorkflow{r: r, parent: w.child, child: grandchild.Key, parentOwner: w.owner}
	g.selectParentPlan(tasksPlan{order: []string{"f", "outer"}, issues: map[string]string{"f": g.child},
		needs: map[string][]string{"outer": {"f"}}, steps: map[string]string{"outer": "implementer tester"}})
	w.version, w.passedPlaces = 1, map[string]int{"outer": 2}
	g.startChild()
	plan := nonMergingChildPlan()
	g.runChild(plan, false, nil)
	old := r.lasts["work"]
	g.takeReport(old)
	revision := g.reportRevision()
	r.key = w.child
	outer, step := r.stepWhere("C's local task after its bound dependency is ready", func(s taskStep) bool {
		return s.task == "outer" && s.phase == string(phase.Implementing)
	})
	r.workStep(outer, step)
	r.finishCompositionTask("outer")
	w.nested = []map[string]any{{"task": "f", "child": g.child, "report_revision": revision}}
	w.takeReport(r.lasts["outer"])
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the original nested work to become ready in P", w.referenceReady)
	g.owner.ownTurn()
	g.addReturningAttester(plan, "work")
	g.owner.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the same-head return to invalidate the grandchild report and P's readiness", func() bool {
		return g.reportRevision() > revision && !w.referenceReady()
	})
	if r.workflowCount(`select count(*) from sub_workflows where child=$1 and report_current`, w.child) != 0 {
		t.Fatal("C's report remained current across a return in its nested bound task")
	}
	if n := r.workflowCount(`select count(*) from step_starts where issue in ($1,$2) and task='f'`, w.parent, w.child); n != 0 {
		t.Fatalf("a nested reference ran a proxy step instead of the original work: %d", n)
	}
	g.takeReport(g.passReturnedWorkAtSameHead("work", old))
}

func (w *boundWorkflow) reportRevision() int64 {
	r := w.r
	r.t.Helper()
	var revision int64
	if err := r.st.Pool().QueryRow(r.t.Context(), `select report_revision from sub_workflows where child=$1`, w.child).Scan(&revision); err != nil || revision <= 0 {
		r.t.Fatalf("read the accepted report revision of %s: %d %v", w.child, revision, err)
	}
	return revision
}

func (w *boundWorkflow) referenceReady() bool {
	r := w.r
	r.t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
	var state struct {
		Issues map[string]struct {
			SubWorkflows map[string]struct {
				WorkReady bool `json:"work_ready"`
			} `json:"subWorkflows"`
		} `json:"issues"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &state) != nil {
		r.t.Fatalf("read the parent's workflow readiness: %d %s", status, body)
	}
	if f, ok := state.Issues[w.parent].SubWorkflows["f"]; ok {
		return f.WorkReady
	}
	r.t.Fatalf("daemon state omits %s's declared reference f", w.parent)
	return false
}

type boundWorkflow struct {
	r                  *tasksRig
	restart            func()
	parent, child      string
	parentPlan         string
	childPlan          string
	version            int
	parentOwner, owner *stepClaimant
	generation         uint64
	startEvent         scratchEvent
	passedPlaces       map[string]int
	nested             []map[string]any
}

func newBoundWorkflow(t *testing.T, bus string, board *scratchDispatch, dsn string, configure func(*tasksRig)) *boundWorkflow {
	t.Helper()
	r := newBoundWorkflowRig(t, bus, board, dsn, configure)
	restart := r.registerBoundStateReader()
	return &boundWorkflow{r: r, restart: restart, parent: r.key, child: r.createWorkflowChild(r.key), parentOwner: r.worker(claim.RoleArchitect)}
}

func newBoundWorkflowRig(t *testing.T, bus string, board *scratchDispatch, dsn string, configure func(*tasksRig)) *tasksRig {
	t.Helper()
	var proof liveProof
	if dsn == "" {
		proof = newLiveProofWith(t, bus, false, true)
	} else {
		cfg := workflowConfig(t, bus)
		cfg.PostgresDSN = dsn
		proof = newLiveProofWithConfig(t, cfg, false, false)
	}
	r := newTasksPodRig(t, &proof, false)
	if board == nil {
		options := scratchDispatchOptions{natsURL: bus, github: r.githubURL, env: createsStagedAttests}
		if log := os.Getenv(liveDaemonLogEnv); log != "" {
			options.log = evidenceFile(t, filepath.Join(filepath.Dir(log), "dispatch.log"))
		}
		board = startScratchDispatchOn(t, options)
	} else {
		board.stop()
		board.github = r.githubURL
		board.env = append(board.env, "DISPATCH_GITHUB_API_BASE="+r.githubURL,
			"DISPATCH_APP_CLIENT_ID=Iv1.scratch", "DISPATCH_APP_PEM_B64="+scratchAppKey(t))
		board.env = append(board.env, createsStagedAttests...)
		board.start()
	}
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 1, config.Project{}, nil)
	if board.github != "" {
		r.person(http.MethodPut, "/api/v1/settings/delivery", map[string]any{
			"deploy_repo": liveRepo, "deploy_workflow_path": ".github/workflows/deploy.yaml", "production_job_names": []string{"deploy"},
			"pr_checks_workflow_path": ".github/workflows/ci.yaml", "population_authors": []string{stepRecordsPerson},
		}, http.StatusOK, nil)
	}
	if configure != nil {
		configure(r)
	}
	r.notices.forwardPublishes(notify.StateTopic(r.project), func(published listenerPublish) error {
		// The listener defaults the daemon's unnamed source to "agent". Keep the outbox key
		// and payload; Dispatch handles repeats by their store and state sequence.
		return r.putEnvelope(published.Topic, "agent", published.DedupeKey, published.Payload)
	})
	r.boot()
	r.registerArchitects()
	parent := r.worker(claim.RoleArchitect)
	parent.walksSteps.Store(true)
	parent.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, parent.session)
	return r
}

// registerBoundStateReader gives Dispatch one URL for its whole reads. The returned restart
// keeps that setting and its cursor, and redirects reads to the daemon's new held port.
func (r *tasksRig) registerBoundStateReader() func() {
	t := r.t
	t.Helper()
	bearer, err := os.ReadFile(r.d.cfg.OperatorTokenFile)
	if err != nil {
		t.Fatal(err)
	}
	authorization := "Bearer " + strings.TrimSpace(string(bearer))
	proxyForBoot := func() *httputil.ReverseProxy {
		endpoint, err := url.Parse(r.d.base)
		if err != nil {
			t.Fatal(err)
		}
		return httputil.NewSingleHostReverseProxy(endpoint)
	}
	var mu sync.RWMutex
	proxy := proxyForBoot()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/legion/v1/state" {
			http.NotFound(w, req)
			return
		}
		mu.RLock()
		defer mu.RUnlock()
		req.Header.Set("Authorization", authorization)
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	setting := "/api/v1/projects/" + r.cfg.Project + "/legion/daemon"
	r.person(http.MethodPut, setting, map[string]string{"state_url": server.URL}, http.StatusOK, nil)
	// The composed upgrade reuses this board after the bound fixture ends.
	t.Cleanup(func() { r.person(http.MethodDelete, setting, nil, http.StatusNoContent, nil) })
	// Establish the cursor before any report. The following readiness must come from the state lane.
	var board struct {
		Header struct {
			ReadAt    *time.Time `json:"read_at"`
			ReadOK    bool       `json:"read_ok"`
			ReadError *string    `json:"read_error"`
		} `json:"header"`
	}
	var lastBoardError error
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		lastBoardError = r.personRead("/api/v1/projects/"+r.cfg.Project+"/legion/board", &board)
		return lastBoardError == nil && board.Header.ReadAt != nil && board.Header.ReadOK
	}) {
		readError := ""
		if board.Header.ReadError != nil {
			readError = *board.Header.ReadError
		}
		t.Fatalf("Dispatch did not complete its initial daemon read: read_at=%v read_ok=%t read_error=%q board_error=%v",
			board.Header.ReadAt, board.Header.ReadOK, readError, lastBoardError)
	}
	return func() {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		r.restartAttestation()
		proxy = proxyForBoot()
	}
}

func (r *tasksRig) createWorkflowChild(parent string) string {
	r.t.Helper()
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "parent": parent,
		"title": "Serialize operands", "spec": "Build the operand serializer.\n"}, http.StatusCreated, &child)
	if child.Key == "" || child.Key == parent {
		r.t.Fatalf("create a separate Dispatch child: %+v", child)
	}
	return child.Key
}

func (w *boundWorkflow) selectParent(contains, ownerNamed bool) {
	r := w.r
	r.t.Helper()
	p := tasksPlan{order: []string{"f"}, issues: map[string]string{"f": w.child}}
	if ownerNamed {
		p.owners = map[string]string{"f": "architect"}
	}
	if contains {
		p.order = append(p.order, "h")
		p.needs = map[string][]string{"h": {"f"}}
		p.steps = map[string]string{"h": "implementer tester acceptance:owner"}
		r.documentOf(w.child, "verification.md", doneByChecksVerification)
	}
	w.selectParentPlan(p)
}

func (w *boundWorkflow) selectParentPlan(p tasksPlan) {
	r := w.r
	r.t.Helper()
	w.parentPlan = r.documentOf(w.parent, "plan.md", r.planText(p))
	if got := r.issueLaunches(w.child); len(got) != 0 {
		r.t.Fatalf("the unselected declaration started the child: %v", got)
	}
	r.selectStagedWorkflow(w.parentOwner, w.parent, w.parentPlan, 1)
	var queued createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+w.child, map[string]string{"status": "todo"}, http.StatusOK, &queued)
	var events []scratchEvent
	if err := r.personRead("/api/v1/issues/"+w.child+"/events", &events); err != nil {
		r.t.Fatal(err)
	}
	for _, event := range events {
		if event.Seq == queued.LastSeq && event.Type == "issue.updated" && event.status() == "todo" {
			w.startEvent = event
		}
	}
	if w.startEvent.ID == 0 {
		r.t.Fatal("the child has no recorded start event to replay")
	}
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the daemon to take the child's todo event", func() bool {
		return r.workflowCount(`select count(*) from processed_events where source='dispatch' and event_id=$1`, w.startEvent.factID()) == 1
	})
	if got := r.issueLaunches(w.child); len(got) != 0 {
		r.t.Fatalf("child launched before its declaring parent's design report: %v", got)
	}
}

func (w *boundWorkflow) startChild() {
	r := w.r
	r.t.Helper()
	if w.parentOwner.tree == w.parent {
		r.approveDesignGate()
	}
	var started bool
	if err := r.st.Pool().QueryRow(r.t.Context(), `select started from sub_workflows where issue=$1 and child=$2`,
		w.parent, w.child).Scan(&started); err != nil || started {
		r.t.Fatalf("%s's binding to %s before the parent's design report: started=%t, err=%v; want an unstarted binding",
			w.parent, w.child, started, err)
	}
	// A bound reference can start without a parent step. Observe the child's architect instead.
	reportOwnerDesign(r.t, r.d, w.parentOwner.grant())
	w.waitChildManager()
}

func (w *boundWorkflow) waitChildManager() {
	r := w.r
	r.t.Helper()
	want := r.tokenOf(w.child, claim.RoleArchitect)
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the bound child's own architect to start", func() bool {
		r.attach()
		w.owner = r.claims[want]
		return w.owner != nil
	})
	if w.owner.issue != w.child || w.owner.tree != w.parentOwner.tree {
		r.t.Fatalf("child owner claim serves %s in %s, want %s in %s", w.owner.issue, w.owner.tree, w.child, w.parentOwner.tree)
	}
	r.checkSubOwnerPrompt(w.owner.token)
	w.generation = r.d.state().Issues[w.child].Generation
	if w.generation == 0 {
		r.t.Fatal("bound child launched without a generation")
	}
	w.assertChildAwaitingDesign()
}

func (w *boundWorkflow) assertChildAwaitingDesign() {
	r := w.r
	r.t.Helper()
	if got := r.d.state().Issues[w.child].Phase; got != phase.Admitted {
		r.t.Fatalf("%s is %s before its own design report, want admitted", w.child, got)
	}
	if starts := r.workflowCount(`select count(*) from step_starts where issue=$1 and generation=$2 and kind='step'`,
		w.child, w.generation); starts != 0 {
		r.t.Fatalf("%s has %d task starts before its own design report", w.child, starts)
	}
}

type stagedWorkflowAnswer struct {
	Staged struct {
		Operation string `json:"operation"`
		State     string `json:"state"`
		Code      string `json:"code"`
		Message   string `json:"message"`
	} `json:"staged"`
}

func (a stagedWorkflowAnswer) status() int {
	if a.Staged.State == "pending" {
		return http.StatusAccepted
	}
	return http.StatusOK
}

func (r *tasksRig) selectStagedWorkflow(c *stepClaimant, issue, artifact string, version int) {
	r.t.Helper()
	c.ownTurn()
	defer c.endTurn()
	r.awaitStagedWorkflow(c, issue, artifact, version)
}

func (r *tasksRig) awaitStagedWorkflow(c *stepClaimant, issue, artifact string, version int) {
	r.t.Helper()
	var operation string
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the staged child binding to settle on the same operation", func() bool {
		status, body := r.registerPlanAs(c, issue, artifact, version)
		var reply stagedWorkflowAnswer
		if json.Unmarshal([]byte(body), &reply) != nil || status != reply.status() || reply.Staged.Operation == "" {
			r.t.Fatalf("register the staged workflow plan of %s: %d %s", issue, status, body)
		}
		if operation != "" && reply.Staged.Operation != operation {
			r.t.Fatalf("repeating the same plan got a new staged operation: %s -> %s", operation, reply.Staged.Operation)
		}
		operation = reply.Staged.Operation
		switch reply.Staged.State {
		case "pending":
			return false
		case "taken":
			return true
		default:
			r.t.Fatalf("registration did not take the planned binding of %s: %s", issue, body)
			return false
		}
	})
}

func mergingChildPlan() tasksPlan {
	return tasksPlan{order: []string{"work"}, steps: map[string]string{"work": "implementer tester acceptance:owner"}}
}

func nonMergingChildPlan() tasksPlan {
	return tasksPlan{order: []string{"work"}, steps: map[string]string{"work": "implementer tester"}}
}

func (w *boundWorkflow) runChild(p tasksPlan, retry bool, observe func(string)) {
	r := w.r
	r.t.Helper()
	r.key = w.child
	w.passedPlaces = make(map[string]int, len(p.order))
	for _, task := range p.order {
		w.passedPlaces[task] = len(strings.Fields(p.steps[task]))
	}
	w.childPlan, w.version = r.document("plan.md", r.planText(p)), 1
	w.owner.ownTurn()
	r.giveComposition(w.owner, w.child, w.childPlan, w.version)
	w.assertChildAwaitingDesign()
	reportOwnerDesign(r.t, r.d, w.owner.grant())
	w.owner.endTurn()
	for _, task := range p.order {
		c, step := r.stepWhere(task+"'s implementation on the original child", func(s taskStep) bool { return s.task == task && s.phase == string(phase.Implementing) })
		if c.issue != w.child || c.tree != w.parentOwner.tree {
			r.t.Fatalf("a parent proxy launched child work: %s works for %s in %s", c.token, c.issue, c.tree)
		}
		if retry && observe != nil {
			observe("running")
		}
		r.workStep(c, step)
		if retry {
			w.failAndRetry(observe)
		}
		r.finishCompositionTask(task)
	}
}

func (w *boundWorkflow) failAndRetry(observe func(string)) {
	r := w.r
	r.t.Helper()
	c, tested := r.stepWhere("the child's first tester", func(s taskStep) bool { return s.task == "work" && s.phase == string(phase.Testing) })
	failed := api.HandoffCompleteRequest{Summary: "The first implementation omitted empty input.", Verdict: "fail",
		Commit: r.repo.Head(r.t, tested.branch), ReturnTo: new(1), Report: r.report(c.session, "test")}
	if status, body := r.complete(c, failed); status != http.StatusOK {
		r.t.Fatalf("fail the child's real test step: %d %s", status, body)
	}
	c.endTurn()
	if observe != nil {
		observe("failed")
	}
	fixer, fix := r.stepWhere("the replacement implementation", func(s taskStep) bool { return s.task == "work" && s.phase == string(phase.Implementing) })
	if observe != nil {
		observe("retry")
	}
	r.workStep(fixer, fix)
}

func (w *boundWorkflow) reportBody(grant, head string) map[string]any {
	r := w.r
	r.t.Helper()
	tasks := make([]map[string]any, 0, len(w.passedPlaces))
	names := make([]string, 0, len(w.passedPlaces))
	for task := range w.passedPlaces {
		names = append(names, task)
	}
	slices.Sort(names)
	for _, task := range names {
		place := w.passedPlaces[task]
		passed := r.lasts[task]
		var starts int64
		if err := r.st.Pool().QueryRow(r.t.Context(), `select starts from step_starts where issue=$1 and generation=$2
			and task=$3 and kind='step' and place=$4 and end_commit=$5 order by starts desc limit 1`,
			w.child, w.generation, task, place, passed).Scan(&starts); err != nil || starts == 0 || passed == "" {
			r.t.Fatalf("read the passed attempt of %s/%s step %d at %s: %v", w.child, task, place, passed, err)
		}
		tasks = append(tasks, map[string]any{"task": task, "kind": "step", "place": place, "starts": starts, "head": passed})
	}
	nested := w.nested
	if nested == nil {
		nested = []map[string]any{}
	}
	return map[string]any{"grantId": grant, "issue": w.child, "generation": w.generation, "version": w.version,
		"heads": []map[string]string{{"repo": liveRepo, "head": head}}, "tasks": tasks, "nested": nested}
}

func (w *boundWorkflow) waitReportHeads() {
	r := w.r
	r.t.Helper()
	// The final handoff queues a branch-head read. Send the report only after that read is
	// recorded for the passed head and no read of the task is still queued, including on a
	// return that passed at the same commit.
	for task := range w.passedPlaces {
		passed := r.lasts[task]
		testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the branch-head read of "+w.child+"/"+task, func() bool {
			return r.workflowCount(`select count(*) from plan_tasks
				where issue=$1 and generation=$2 and task=$3 and joined_inputs->>$4=$5
				and not exists (select 1 from outbox where issue=$1 and kind='task_branch'
					and payload->>'readAttestations'='true' and (payload->>'generation')::bigint=$2
					and payload->>'task'=$3)`,
				w.child, w.generation, task, record.HeadReadKey(task), passed) == 1
		})
	}
}

func (w *boundWorkflow) takeReport(head string) {
	r := w.r
	r.t.Helper()
	w.waitReportHeads()
	w.owner.ownTurn()
	status, body := r.d.request(http.MethodPost, "/legion/v1/sub-workflows/report", w.reportBody(w.owner.grant(), head), false)
	w.owner.endTurn()
	var report struct {
		Taken bool `json:"taken"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &report) != nil || !report.Taken {
		r.t.Fatalf("child report at %s not taken: %d %s", head, status, body)
	}
}

func (w *boundWorkflow) assertReplay() {
	r := w.r
	r.t.Helper()
	r.waitStepsOf(w.child, "the child's own recorded steps", func(read stepRecordsRead) error {
		if len(read.records()) < 2 {
			return fmt.Errorf("the child has no implementation and test runs: %+v", read.Tasks)
		}
		return nil
	})
	before := w.sameCanonicalRuns(false)
	launches := r.issueLaunches(w.child)
	for range 2 {
		r.selectStagedWorkflow(w.parentOwner, w.parent, w.parentPlan, 1)
	}
	var events []json.RawMessage
	path := fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", w.child, w.startEvent.ID)
	if err := r.personRead(path, &events); err != nil || len(events) != 1 {
		r.t.Fatalf("read the original start event: %s %v", events, err)
	}
	w.restart()
	replay := w.startEvent.factID()
	offset := len(r.logs.String())
	r.publishEnvelope("notifications.dispatch.issue."+w.child+"."+w.startEvent.Type, "dispatch", replay, string(events[0]))
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the restarted daemon to recognize the delivered start event", func() bool {
		log := r.logs.String()[offset:]
		return strings.Contains(log, "an intake fact was delivered again and dropped as already applied") && strings.Contains(log, replay)
	})
	if got := r.issueLaunches(w.child); !slices.Equal(launches, got) {
		r.t.Fatalf("replay started a second execution of the bound child: %v -> %v", launches, got)
	}
	if got := r.workflowCount(`select count(*) from sub_workflows where child=$1 and issue=$2 and task='f'`, w.child, w.parent); got != 1 {
		r.t.Fatalf("replay left %d bindings for the same child", got)
	}
	if got := r.workflowCount(`select count(*) from issue_plans where issue=$1`, w.child); got != 1 {
		r.t.Fatalf("replay left %d selected plans of the original child", got)
	}
	if got := w.sameCanonicalRuns(false); !slices.Equal(before, got) {
		r.t.Fatalf("replay changed the child's run identities: %v -> %v", before, got)
	}
	w.assertReferenceHasNoRun()
}

func (w *boundWorkflow) sameCanonicalRuns(pending bool) []string {
	r := w.r
	r.t.Helper()
	var child stepRecordsRead
	r.waitStepsOf(w.child, "the original child's records and verification state", func(read stepRecordsRead) error {
		if read.Issue != w.child || len(read.records()) < 2 || (pending && !(read.WorkReady && read.VerificationPending)) {
			return fmt.Errorf("child does not have its own workflow records or expected verification state: %+v", read)
		}
		child = read
		return nil
	})
	runs := workflowRunIDs(child)
	r.waitStepsOf(w.parent, "the bound child's canonical run identities and attempts", func(read stepRecordsRead) error {
		for _, f := range read.Tasks {
			if f.Task != "f" || f.Issue != w.child {
				continue
			}
			if got := workflowRunIDs(stepRecordsRead{Tasks: f.Children}); !slices.Equal(got, runs) {
				return fmt.Errorf("the parent and child disagree about canonical workflow runs: %v and %v", got, runs)
			}
			if len(f.Steps) != 0 || (pending && !(f.WorkReady && f.VerificationPending && child.WorkReady && child.VerificationPending)) {
				return fmt.Errorf("composed workflow has its own steps, or omits work ready / verification pending: %+v child %+v", f, child)
			}
			return nil
		}
		return fmt.Errorf("parent steps omit f's child link to %s: %+v", w.child, read.Tasks)
	})
	return runs
}

func (w *boundWorkflow) assertReferenceHasNoRun() {
	r := w.r
	r.t.Helper()
	if got := r.workflowCount(`select count(*) from step_starts where issue=$1 and task<>'h'`, w.parent); got != 0 {
		r.t.Fatalf("the reference started parent executions of the child: %d", got)
	}
}

func (r *tasksRig) signComposition(c *stepClaimant, issue, task string) {
	r.t.Helper()
	c.ownTurn()
	status, body := r.signOffAs(c, issue, task)
	c.endTurn()
	if status != http.StatusOK {
		r.t.Fatalf("sign off %s of %s: %d %s", task, issue, status, body)
	}
}

func (w *boundWorkflow) beforeContainingMerge(observe func(string)) string {
	r := w.r
	r.t.Helper()
	childHead := r.lasts["work"]
	w.takeReport(childHead)
	w.requireOpenBeforePass()
	r.key = w.parent
	c, h := r.stepWhere("h's first implementation after f reports readiness", func(s taskStep) bool { return s.task == "h" && s.place == 1 })
	r.workStep(c, h)
	if !r.ancestor(childHead, r.lasts["h"]) {
		r.t.Fatal("parent task h did not include the bound child's work")
	}
	merged := w.squashContainingTask(childHead, nil)
	w.waitForInclusion(merged, childHead)
	if observe != nil {
		observe("pending")
	}
	return merged.commit
}

type containingWorkflowMerge struct {
	number       int
	head, commit string
}

func (w *boundWorkflow) squashContainingTask(childHead string, beforeMerge func()) containingWorkflowMerge {
	r := w.r
	r.t.Helper()
	r.finishCompositionTask("h")
	r.signComposition(w.parentOwner, w.parent, "h")
	retroAgent, retro := r.stepWhere("the containing task's retro", func(s taskStep) bool { return s.task == "h" && s.phase == string(phase.Retro) })
	r.workStep(retroAgent, retro)
	mergeAgent, merger := r.stepWhere("the containing pull request's merge", func(s taskStep) bool { return s.task == "h" && s.phase == string(phase.Merging) })
	if beforeMerge != nil {
		beforeMerge()
	}
	number := r.openPullOf(merger.branch)
	if number == 0 {
		r.t.Fatal("containing work has no pull request")
	}
	head := r.repo.Head(r.t, merger.branch)
	checkout := r.t.TempDir()
	r.git.Run(checkout, "git", "clone", "--quiet", "--branch", "main", r.repo.Dir(), ".")
	r.git.Run(checkout, "git", "merge", "--quiet", "--squash", "origin/"+merger.branch)
	r.git.Run(checkout, "git", "commit", "--quiet", "-m", fmt.Sprintf("Squash merge #%d", number))
	merge := strings.TrimSpace(r.git.Run(checkout, "git", "rev-parse", "HEAD"))
	r.git.Run(checkout, "git", "push", "--quiet", "origin", "HEAD:main")
	if !r.ancestor(childHead, head) || r.ancestor(childHead, merge) {
		r.t.Fatal("fixture must contain the child's head in the merged pull request, not in the squash commit ancestry")
	}
	r.waitProcessed(r.announceTaskMerge(merger, number, head, merge, time.Now().UTC()))
	if status, body := r.complete(mergeAgent, api.HandoffCompleteRequest{Summary: "Merged the containing work.", Commit: head}); status != http.StatusOK {
		r.t.Fatalf("complete the containing pull request's merge: %d %s", status, body)
	}
	mergeAgent.endTurn()
	return containingWorkflowMerge{number, head, merge}
}

func (w *boundWorkflow) waitForInclusion(merge containingWorkflowMerge, childHead string) {
	r := w.r
	r.t.Helper()
	r.waitPhaseOf(w.child, phase.Verifying)
	w.requireOpenBeforePass()
	if count := r.workflowCount(`select count(*) from sub_workflow_merges where child=$1 and generation=$2
		and repo=$3 and number=$4 and head=$5 and merge_commit=$6 and required_heads->>$3=$7`,
		w.child, w.generation, liveRepo, merge.number, merge.head, merge.commit, childHead); count != 1 {
		r.t.Fatalf("the child has %d verified inclusions of the actual containing pull request, want one", count)
	}
	if count := r.workflowCount(`select count(*) from step_starts where issue=$1 and kind in ('merge','retro')`, w.child); count != 0 {
		r.t.Fatalf("the non-merging child ran %d merge or retro steps", count)
	}
	if count := r.workflowCount(`select count(*) from pull_requests where issue=$1 and state='merged'`, w.child); count != 0 {
		r.t.Fatalf("the non-merging child merged %d of its own pull requests", count)
	}
	w.assertReferenceHasNoRun()
	w.sameCanonicalRuns(true)
}

func (w *boundWorkflow) requireOpenBeforePass() {
	r := w.r
	r.t.Helper()
	for _, issue := range []string{w.child, w.parent} {
		var current struct {
			Status string `json:"status"`
		}
		if err := r.personRead("/api/v1/issues/"+issue, &current); err != nil || current.Status == "" {
			r.t.Fatalf("cannot read the open issue %s before the check: status %q (%v)", issue, current.Status, err)
		}
		if closes := w.closeEvents(issue); current.Status == "done" || len(closes) != 0 {
			r.t.Fatalf("workflow closed before its production check passed: %s, close events: %+v", issue, closes)
		}
	}
}

func (w *boundWorkflow) passVerification() {
	r := w.r
	r.t.Helper()
	var merge string
	if err := r.st.Pool().QueryRow(r.t.Context(), `select merge_sha from pull_requests where issue=$1 and state='merged'`, w.parent).Scan(&merge); err != nil || merge == "" {
		r.t.Fatalf("read the containing squash merge: %q %v", merge, err)
	}
	childChecks := &doneByChecksRig{stepRecordsRig: r.stepRecordsRig}
	r.key = w.child
	check := childChecks.record("pass", merge)
	childChecks.awaitResultFact(check)
	awaitDispatchStatus(r.t, r.dispatch.base, w.child, "done")
	awaitDispatchStatus(r.t, r.dispatch.base, w.parent, "done")
	if closes := w.closeEvents(w.child); len(closes) != 1 {
		r.t.Fatalf("the canonical child closed %d times after its production verification; want once", len(closes))
	}
}

func (w *boundWorkflow) closeEvents(issue string) []scratchEvent {
	r := w.r
	r.t.Helper()
	var events []scratchEvent
	if err := r.personRead("/api/v1/issues/"+issue+"/events", &events); err != nil {
		r.t.Fatal(err)
	}
	return slices.DeleteFunc(events, func(event scratchEvent) bool {
		return event.Type != "issue.closed" || event.status() != "done"
	})
}
