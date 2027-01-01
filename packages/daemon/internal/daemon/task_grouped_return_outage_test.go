package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestGroupedReturnPlanAndJoinReport(t *testing.T) {
	t.Parallel()
	setup := prepareGroupedReturn(t)
	t.Logf("Dispatch retained join attempt %s and report %s at %s#%d commit %s",
		setup.join.Run, setup.join.ID, liveRepo, setup.pull, setup.join.Commit)
}

func TestGroupedTaskReportsDoNotReturnWorkDuringDaemonOutage(t *testing.T) {
	t.Parallel()
	for _, first := range []int{0, 1} {
		t.Run([]string{"tester_first", "reviewer_first"}[first], func(t *testing.T) {
			mux := http.NewServeMux()
			front := httptest.NewServer(mux)
			t.Cleanup(front.Close)
			setup := prepareGroupedReturn(t, "DISPATCH_PROOF_ORIGINS="+front.URL)
			r, client := setup.rig, setup.client
			a, b, j := setup.a, setup.b, setup.join
			joined, pull := j.Commit, setup.pull

			tester := takeAttestationTask(r, client, "t", claim.RoleTester, joined, 0, pull)
			reviewer := takeAttestationTask(r, client, "r", claim.RoleReviewer, joined, pull)
			view := readTypedPlan(t, client, r.key)
			inputs := []dispatch.WorkflowInput{{Attempt: a.Run, Attests: true}, {Attempt: b.Run, Attests: true}, {Attempt: j.Run, Attests: true}}
			requireAttestationInputs(t, view, tester.start.Run, inputs)
			requireAttestationInputs(t, view, reviewer.start.Run, inputs)
			if tester.saved.Session == reviewer.saved.Session || tester.saved.Session == a.Session ||
				tester.saved.Session == b.Session || tester.saved.Session == j.Session ||
				reviewer.saved.Session == a.Session || reviewer.saved.Session == b.Session || reviewer.saved.Session == j.Session {
				t.Fatal("the tester and reviewer must have separate sessions from each other and from the three producers")
			}

			recordAttestationCheck(r, joined, "fail")
			check := awaitAttestationCheck(r, client, joined, "no", "fail")
			checks := []struct {
				task  attestationTask
				facts report.Facts
			}{
				{tester, report.Facts{Summary: "Test found that A fails the joined-input check.", Commit: joined, FailedTasks: []string{"a"}, Body: "{}"}},
				{reviewer, report.Facts{Summary: "Review found that A omits the required input validation.", Commit: joined, Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"}},
			}
			var receipts [2]report.Receipt
			for _, i := range []int{first, 1 - first} {
				if i != first {
					r.d.stop()
				}
				candidate := checks[i]
				receipt, err := candidate.task.send(t, client, candidate.facts)
				if err != nil || !receipt.ForLaunch(r.key, candidate.task.start.Run, candidate.task.start.Launch, candidate.task.saved.Session) ||
					receipt.Status == report.Historical || !receipt.Facts.SameAs(candidate.facts) {
					t.Fatalf("submit checker %s on joined pull #%d at %s = %+v (%v)", candidate.task.start.Run, pull, joined, receipt, err)
				}
				receipts[i] = receipt
				if i == first {
					requireNoGroupedReturn(t, readTypedPlan(t, client, r.key), a.Run, "while the other checker was still running")
					candidate.task.worker.endTurn()
				}
			}

			view = readTypedPlan(t, client, r.key)
			for i, receipt := range receipts {
				kept, err := client.RunReportReceipt(t.Context(), r.key, receipt.Run, receipt.ID)
				attempt := attestationAttempt(t, view, receipt.Run)
				if err != nil || kept.ID != receipt.ID || !kept.ForLaunch(r.key, receipt.Run, receipt.Launch, receipt.Session) ||
					kept.Status == report.Historical || !kept.Facts.SameAs(checks[i].facts) || attempt.Report == nil ||
					attempt.Report.ID != receipt.ID || attempt.Decision != "fail" {
					t.Fatalf("Dispatch did not retain checker %s's failed report %s during the outage: receipt %+v (%v), attempt %+v", receipt.Run, receipt.ID, kept, err, attempt)
				}
			}
			if decision := attestationAttempt(t, view, tester.start.Run); decision.CheckSerial != check.Serial {
				t.Fatalf("Dispatch used check serial %d for the tester, want failed serial %d at %s", decision.CheckSerial, check.Serial, joined)
			}
			requireNoGroupedReturn(t, view, a.Run, "while the daemon was down after both reports")
			requireAttestationResult(t, view, "b", b)
			removeGroupedReportWakes(t, r, setup.provider, receipts[1-first])

			requests := loseFirstGroupedReturnReply(r, a.Run, mux, front.URL)
			proxied := typedPlanDispatchClient(t, r.cfg)
			requireNoGroupedReturn(t, readTypedPlan(t, proxied, r.key), a.Run, "before the restarted daemon sends the return")
			r.restartAttestation()
			testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "one return of A after daemon restart", func() bool {
				view = readTypedPlan(t, client, r.key)
				id := typedPlanSlot(t, view, "a").Attempt
				return id != "" && id != a.Run
			})
			replayed := testwait.Until(t, "a replay of the daemon's lost committed return reply", func() ([]groupedReturnHTTP, bool) {
				seen := requests()
				return seen, len(seen) >= 2
			})
			var grant report.TaskGrant
			original, replay := replayed[0], replayed[1]
			if original.status != http.StatusOK || original != replay ||
				json.Unmarshal([]byte(original.answer), &grant) != nil || grant.Attempt != typedPlanSlot(t, view, "a").Attempt ||
				len(original.input) == 0 {
				t.Fatalf("the daemon did not replay the identical saved request and committed answer: first %+v, replay %+v", original, replay)
			}
			t.Logf("Replayed the original return request and exact committed answer for attempt %s", grant.Attempt)
			view = readTypedPlan(t, client, r.key)
			repair := attestationAttempt(t, view, typedPlanSlot(t, view, "a").Attempt)
			if groupedReturnAttempts(view) != 2 || repair.Previous != a.Run || len(repair.Findings) != 2 ||
				!slices.Contains(repair.Findings, receipts[0].ID) || !slices.Contains(repair.Findings, receipts[1].ID) {
				t.Fatalf("restart did not return A once with both findings %s and %s: %+v", receipts[0].ID, receipts[1].ID, repair)
			}
			for i, receipt := range receipts {
				kept, err := client.RunReportReceipt(t.Context(), r.key, receipt.Run, receipt.ID)
				if err != nil || kept.ID != receipt.ID ||
					!kept.ForLaunch(r.key, receipt.Run, receipt.Launch, receipt.Session) ||
					kept.Status == report.Historical || !kept.Facts.SameAs(receipt.Facts) {
					t.Fatalf("return replay changed checker %s's report %s: %+v (%v)", receipt.Run, receipt.ID, kept, err)
				}
				requireAttestationDispatchBinding(r, checks[i].task.start, receipt.Session)
			}
			checks[1-first].task.worker.endTurn()
			requireAttestationResult(t, view, "b", b)
			finishGroupedReturn(t, setup, repair.ID, receipts)
		})
	}
}

func removeGroupedReportWakes(t *testing.T, r *tasksRig, database *pgx.Conn, receipt report.Receipt) {
	t.Helper()
	ctx := testwait.Context(t)
	rows, err := database.Query(ctx, `
		select related.id, related.seq, related.type, related.actor, related.payload
		from events accepted
		join events related on related.xmin = accepted.xmin and related.issue_key = accepted.issue_key
		where accepted.issue_key = $1 and accepted.type = $2
			and accepted.payload = jsonb_build_object('run', $3::text, 'receipt', $4::text)
		order by related.seq desc`, receipt.Issue, report.Event, receipt.Run, receipt.ID)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (scratchEvent, error) {
		var event scratchEvent
		err := row.Scan(&event.ID, &event.Seq, &event.Type, &event.Actor, &event.Payload)
		return event, err
	})
	if err != nil {
		t.Fatal(err)
	}
	want := report.Wake{Run: receipt.Run, Receipt: receipt.ID}
	reportEvents := 0
	for _, event := range committed {
		if event.Type == report.Event {
			var wake report.Wake
			if json.Unmarshal(event.Payload, &wake) != nil || wake != want ||
				event.Actor != (scratchActor{Kind: "session", ID: receipt.Session}) {
				t.Fatalf("the committed report wake does not name the stopped daemon's checker: %+v", event)
			}
			reportEvents++
		}
	}
	if reportEvents != 1 {
		t.Fatalf("found %d acceptance events for final report %s, want one: %+v", reportEvents, receipt.ID, committed)
	}
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range committed {
		for _, scope := range []string{receipt.Issue, r.cfg.Project + "." + receipt.Issue} {
			subject := dispatchSubject(scope, event.Type)
			message := testwait.Until(t, "committed event "+event.factID()+" on "+subject, func() (*jetstream.RawStreamMsg, bool) {
				m, err := stream.GetLastMsgForSubject(ctx, subject)
				if err != nil {
					return nil, false
				}
				var envelope struct {
					Source  string `json:"source"`
					EventID string `json:"event_id"`
					Payload string `json:"payload"`
				}
				var seen scratchEvent
				exact := json.Unmarshal(m.Data, &envelope) == nil && envelope.Source == "dispatch" &&
					envelope.EventID == event.factID() &&
					json.Unmarshal([]byte(envelope.Payload), &seen) == nil && seen.Type == event.Type &&
					seen.ID == event.ID && seen.Seq == event.Seq && seen.Actor == event.Actor
				return m, exact
			})
			if err := stream.DeleteMsg(ctx, message.Sequence); err != nil {
				t.Fatalf("withhold committed event %d from %s at stream sequence %d: %v", event.ID, subject, message.Sequence, err)
			}
			if _, err := stream.GetMsg(ctx, message.Sequence); !errors.Is(err, jetstream.ErrMsgNotFound) {
				t.Fatalf("the withheld notification for %d on %s was still readable: %v", event.ID, subject, err)
			}
			t.Logf("Withheld report %s's %s event %d at revision %d from %s, stream sequence %d",
				receipt.ID, event.Type, event.ID, event.Seq, subject, message.Sequence)
		}
	}
}

type groupedReturnHTTP struct {
	input, answer string
	status        int
}

func loseFirstGroupedReturnReply(r *tasksRig, failed string, mux *http.ServeMux, front string) func() []groupedReturnHTTP {
	r.t.Helper()
	origin, err := url.Parse(r.cfg.DispatchURL)
	if err != nil {
		r.t.Fatal(err)
	}
	type requestKey struct{}
	var mu sync.Mutex
	var requests []groupedReturnHTTP
	lost := errors.New("drop the committed grouped return reply")
	proxy := httputil.NewSingleHostReverseProxy(origin)
	proxy.ModifyResponse = func(response *http.Response) error {
		input, monitored := response.Request.Context().Value(requestKey{}).(string)
		if !monitored {
			return nil
		}
		answer, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			return err
		}
		response.Body = io.NopCloser(bytes.NewReader(answer))
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, groupedReturnHTTP{input: input, answer: string(answer), status: response.StatusCode})
		if len(requests) == 1 {
			return lost
		}
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, request *http.Request, err error) {
		if errors.Is(err, lost) {
			conn, _, hijackErr := http.NewResponseController(w).Hijack()
			if hijackErr == nil {
				_ = conn.Close()
				return
			}
			r.t.Errorf("could not lose the committed return reply: %v", hijackErr)
		}
		http.Error(w, "test proxy could not reach Dispatch", http.StatusBadGateway)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/take") {
			payload, err := io.ReadAll(request.Body)
			_ = request.Body.Close()
			if err != nil {
				http.Error(w, "test proxy could not read the task take", http.StatusBadRequest)
				return
			}
			request.Body = io.NopCloser(bytes.NewReader(payload))
			var input report.TaskTake
			if json.Unmarshal(payload, &input) == nil && input.Retry != nil && input.Retry.Attempt == failed {
				request = request.WithContext(context.WithValue(request.Context(), requestKey{}, string(payload)))
			}
		}
		proxy.ServeHTTP(w, request)
	})
	r.cfg.DispatchURL = front
	return func() []groupedReturnHTTP {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(requests)
	}
}

type groupedReturnSetup struct {
	rig      *tasksRig
	client   *dispatch.HTTPClient
	a, b     report.Receipt
	join     report.Receipt
	pull     int
	provider *pgx.Conn
}

func prepareGroupedReturn(t *testing.T, dispatchEnv ...string) groupedReturnSetup {
	t.Helper()
	env := append([]string{"DISPATCH_TEST_CREATE_STAGED=1"}, dispatchEnv...)
	r, client := newAttestationRig(t, env...)
	branch := claim.IssueBranch(r.key)
	branchA, branchB, joinedBranch := branch+".a", branch+".b", branch+".join"
	base := r.repo.Head(t, "main")
	headA := r.repo.Commit(t, branchA, map[string]string{"a.txt": "broken input A\n"}, "Implement A")
	headB := r.repo.Commit(t, branchB, map[string]string{"b.txt": "working input B\n"}, "Implement B")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joinedBranch, headA)
	joined := mergeAttestationInput(r, joinedBranch, branchB)
	if r.ancestor(headA, headB) || r.ancestor(headB, headA) || !r.ancestor(headA, joined) || !r.ancestor(headB, joined) {
		t.Fatalf("join %s does not contain both independent input commits %s and %s", joined, headA, headB)
	}
	provider, pull := attestationPull(r, joinedBranch, joined, base)
	verification := r.document("verification.md", `:::check{#joined-proof when="before_merge" surface="cli" run="check joined inputs" negative_control="Broken input A fails the check."}
Both inputs work together in the joined tree.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	planBlock := "dispatch://" + r.key + "/artifact/plan-md#b-"
	producerRefs := planBlock + "a " + planBlock + "b"
	checkRefs := producerRefs + " " + planBlock + "j"
	pullURL := fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull)
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Implement A.
:::

:::plan_task{#b role="implementer" merges="false" workspace="worktree"}
Implement B.
:::

:::plan_task{#j role="joiner" needs=%[1]q merges="true" pull_request=%[2]q}
Join the reported revisions of A and B.
:::

:::plan_task{#t role="tester" needs=%[3]q attests=%[3]q}
Test A and B on J's revision.
:::

:::plan_task{#r role="reviewer" needs=%[3]q attests=%[3]q}
Review A and B on J's revision.
:::
`, producerRefs, pullURL, checkRefs))
	document, err := client.PlanDocument(t.Context(), artifact, 1)
	if err != nil || document.IssueKey != r.key {
		t.Fatalf("read saved joined plan %s for %s: issue %q, error %v", artifact, r.key, document.IssueKey, err)
	}
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register joined plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	view := readTypedPlan(t, client, r.key)
	if plan := view.Plan; plan == nil || plan.ArtifactID == nil || *plan.ArtifactID != artifact ||
		plan.Version == nil || *plan.Version != 1 || len(plan.Tasks) != 5 {
		t.Fatalf("Dispatch did not select joined plan %s at version 1: %+v", artifact, plan)
	}
	for id, role := range map[string]string{"a": "implementer", "b": "implementer", "j": "joiner", "t": "tester", "r": "reviewer"} {
		i := slices.IndexFunc(document.Blocks, func(block dispatch.DocumentBlock) bool {
			return block.Type == "plan_task" && block.ID == id
		})
		k := slices.IndexFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == id })
		if i < 0 || k < 0 {
			t.Fatalf("authored task %s is missing from saved blocks %+v or selected tasks %+v", id, document.Blocks, view.Plan.Tasks)
		}
		saved, selected := document.Blocks[i], view.Plan.Tasks[k]
		if saved.BlockID == "" || saved.BlockID != selected.BlockID || saved.Attributes["role"] != role || selected.Role != role {
			t.Fatalf("saved and selected identities for %s disagree: saved %+v, selected %+v, want role %s", id, saved, selected, role)
		}
	}

	a := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	b := takeAttestationTask(r, client, "b", claim.RoleImplementer, base, 0)
	if a.placement.Workspace != "worktree" || b.placement.Workspace != "worktree" || a.placement.PlaceKey == b.placement.PlaceKey {
		t.Fatalf("A and B did not get their own worktrees: A %+v, B %+v", a.placement, b.placement)
	}
	firstA := a.submit(t, client, report.Facts{Summary: "Implemented A.", Commit: headA, Body: "{}"})
	a.worker.endTurn()
	firstB := b.submit(t, client, report.Facts{Summary: "Implemented B.", Commit: headB, Body: "{}"})
	b.worker.endTurn()
	j := reportGroupedReturnJoin(r, client, joined, pull, "", a.start.Run, b.start.Run)
	view = readTypedPlan(t, client, r.key)
	if !slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
		return p.Repository == liveRepo && p.Number == pull && p.Head == joined && p.RepositoryID > 0 && p.PullID > 0
	}) {
		t.Fatalf("Dispatch did not retain the exact attributed pull %s#%d at %s: %+v", liveRepo, pull, joined, view.PullRequests)
	}
	if j.PullRequest == nil || j.PullRequest.Repository != liveRepo || j.PullRequest.Number != pull {
		t.Fatalf("join report %s did not name the attributed pull %s#%d: %+v", j.ID, liveRepo, pull, j.PullRequest)
	}
	requireAttestationResult(t, view, "a", firstA)
	requireAttestationResult(t, view, "b", firstB)
	requireAttestationResult(t, view, "j", j)
	return groupedReturnSetup{rig: r, client: client, a: firstA, b: firstB, join: j, pull: pull, provider: provider}
}

func finishGroupedReturn(t *testing.T, setup groupedReturnSetup, returned string, reports [2]report.Receipt) {
	t.Helper()
	r, client := setup.rig, setup.client
	worker := takeAttestationTask(r, client, "a", claim.RoleImplementer, r.repo.Head(t, "main"), 0)
	if worker.start.Run != returned {
		t.Fatalf("the implementer received %s, want the one returned attempt %s", worker.start.Run, returned)
	}
	branch := claim.IssueBranch(r.key)
	repaired := r.repo.Commit(t, branch+".a", map[string]string{"a.txt": "corrected input A\n"}, "Correct A from both findings")
	joined := mergeAttestationInput(r, branch+".join", branch+".a")
	if joined == setup.join.Commit || !r.ancestor(repaired, joined) || !r.ancestor(setup.b.Commit, joined) {
		t.Fatalf("the fresh join %s did not combine corrected %s and retained %s", joined, repaired, setup.b.Commit)
	}
	moveAttestationPull(r, setup.provider, setup.pull, setup.join.Commit, joined)
	a := worker.submit(t, client, report.Facts{Summary: "Corrected A after both checker findings.", Commit: repaired, Body: "{}"})
	worker.worker.endTurn()
	j := reportGroupedReturnJoin(r, client, joined, setup.pull, setup.join.Run, a.Run, setup.b.Run)
	if j.Run == setup.join.Run || j.Commit != joined || j.PullRequest == nil || j.PullRequest.Number != setup.pull {
		t.Fatalf("the returned work did not produce a new report on the same joined pull: %+v", j)
	}
	tester := takeAttestationTask(r, client, "t", claim.RoleTester, joined, 0, setup.pull)
	reviewer := takeAttestationTask(r, client, "r", claim.RoleReviewer, joined, setup.pull)
	view := readTypedPlan(t, client, r.key)
	inputs := []dispatch.WorkflowInput{{Attempt: a.Run, Attests: true}, {Attempt: setup.b.Run, Attests: true}, {Attempt: j.Run, Attests: true}}
	for i, check := range []attestationTask{tester, reviewer} {
		if check.start.Run == reports[i].Run {
			t.Fatalf("the checker reused the failed attempt %s on the corrected join", check.start.Run)
		}
		requireAttestationInputs(t, view, check.start.Run, inputs)
	}
	t.Logf("Fresh checkers T=%s and R=%s bound corrected join %s at %s on pull %d",
		tester.start.Run, reviewer.start.Run, j.ID, joined, setup.pull)
	defer func() {
		if t.Failed() {
			snapshot := readTypedPlan(t, client, r.key)
			t.Logf("Check sets and pulls after the observation failed: checks %+v, pulls %+v", snapshot.Checks, snapshot.PullRequests)
		}
	}()
	recordAttestationCheck(r, joined, "pass")
	check := awaitAttestationCheck(r, client, joined, "yes", "")
	tested := tester.submit(t, client, report.Facts{Summary: "The exact corrected join passes its check.", Commit: joined, Body: "{}"})
	tester.worker.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to show the verified corrected pull head", func() bool {
		view = readTypedPlan(t, client, r.key)
		return slices.ContainsFunc(view.PullRequests, func(pull dispatch.WorkflowPull) bool {
			return pull.Repository == liveRepo && pull.Number == setup.pull && pull.State == "open" &&
				pull.Head == joined && pull.RepositoryID > 0 && pull.PullID > 0
		})
	})
	reviewed := reviewer.submit(t, client, report.Facts{Summary: "Corrected A and retained B pass review.", Commit: joined, Verdict: "pass", Body: "{}"})
	reviewer.worker.endTurn()
	view = readTypedPlan(t, client, r.key)
	for _, receipt := range []report.Receipt{tested, reviewed} {
		now := attestationAttempt(t, view, receipt.Run)
		if !now.PassStands || now.Report == nil || now.Report.ID != receipt.ID || now.Report.Commit != joined {
			t.Fatalf("the fresh check did not stand at %s: %+v", joined, now)
		}
	}
	if got := attestationAttempt(t, view, tested.Run).CheckSerial; got != check.Serial {
		t.Fatalf("the corrected tester used check serial %d, want %d at %s", got, check.Serial, joined)
	}
	if groupedReturnAttempts(view) != 2 || typedPlanSlot(t, view, "a").Attempt != a.Run {
		t.Fatalf("the corrected checks made another return of A: %+v", typedPlanSlot(t, view, "a"))
	}
	requireAttestationResult(t, view, "b", setup.b)
	t.Logf("Repaired %s, joined it with retained report %s at %s on pull %d, and recorded tester %s and reviewer %s",
		a.ID, setup.b.ID, joined, setup.pull, tested.ID, reviewed.ID)
}

func reportGroupedReturnJoin(r *tasksRig, client *dispatch.HTTPClient, head string, pull int, previous, a, b string) report.Receipt {
	t := r.t
	t.Helper()
	var worker *stepClaimant
	var start reportTaskIdentity
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the joiner's confirmed delivery", func() bool {
		r.attach(claim.RoleImplementer)
		view := readTypedPlan(t, client, r.key)
		id := typedPlanSlot(t, view, "j").Attempt
		if id == "" || id == previous {
			return false
		}
		attempt := attestationAttempt(t, view, id)
		for _, launch := range attempt.Launches {
			if launch.Retired || launch.Session == "" || launch.ReportWriteRoute != report.DurableWriteRoute || launch.Placement == nil {
				continue
			}
			place := launch.Placement
			if !attempt.Current || attempt.Definition.Role != "joiner" || place.Repository != liveRepo || place.PullRequest != pull || place.Revision != head {
				t.Fatalf("J lacks its confirmed joined pull #%d at %s: attempt %+v, placement %+v", pull, head, attempt, place)
			}
			for _, c := range r.claims {
				if c.issue != r.key || c.session != launch.Session || c.role != claim.RoleImplementer {
					continue
				}
				select {
				case prompt := <-c.prompts:
					text, body, found := strings.Cut(prompt.Message, "\n\nTask report identity: ")
					if !found || !strings.HasPrefix(text, "Work on task ") || !strings.Contains(text, "as joiner.") {
						continue
					}
					if err := json.Unmarshal([]byte(body), &start); err != nil || start.Run != id ||
						start.Launch != launch.Number || start.BindingID != prompt.DeliveryID {
						t.Fatalf("the joined prompt names a different durable launch: %+v (%v)", start, err)
					}
					requireAttestationDispatchBinding(r, start, c.session)
					saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, attempt.TaskKey, id)
					if err != nil || !found || saved.Launch != start.Launch || saved.BindingID != start.BindingID ||
						saved.Claim != c.token || saved.Session != c.session || saved.ProcessLocator == nil || saved.ProcessGeneration == 0 {
						t.Fatalf("the joined prompt lacks its exact saved process: %+v (%v)", saved, err)
					}
					if before, begun := c.begunAt(prompt); begun {
						c.awaitTurn(prompt, before)
					} else {
						c.startTurn(prompt)
					}
					worker = c
					requireAttestationInputs(t, view, id, []dispatch.WorkflowInput{{Attempt: a}, {Attempt: b}})
					return true
				default:
				}
			}
		}
		return false
	})
	receipt := submitTypedPlanReport(t, client, worker, start, report.Facts{
		Summary: "Joined the exact reported revisions of A and B.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull},
	})
	worker.endTurn()
	return receipt
}

func requireNoGroupedReturn(t *testing.T, view dispatch.WorkflowSnapshot, original, when string) {
	t.Helper()
	if current, count := typedPlanSlot(t, view, "a").Attempt, groupedReturnAttempts(view); current != original || count != 1 {
		t.Fatalf("Dispatch returned A %s: original attempt %s, selected attempt %s, total A attempts %d", when, original, current, count)
	}
}

func groupedReturnAttempts(view dispatch.WorkflowSnapshot) int {
	count := 0
	for _, attempt := range view.Attempts {
		if attempt.Definition.ID == "a" {
			count++
		}
	}
	return count
}
