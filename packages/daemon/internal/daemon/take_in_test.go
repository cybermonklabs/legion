package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const takeInPath = "/legion/v1/children/take-in"

func newTakeInRig(t *testing.T, roots int, proxy func(*scratchDispatch) string, configure ...func(*tasksRig)) *tasksRig {
	t.Helper()
	bus := workflowNATS(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: bus})
	proof := newLiveProofWith(t, bus, false, true)
	r := newTasksPodRig(t, &proof, false)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, roots, config.Project{}, nil)
	if proxy != nil {
		r.cfg.DispatchURL = proxy(board)
		board.acceptProofsAt(r.cfg.DispatchURL)
	}
	for _, setup := range configure {
		setup(r)
	}
	r.boot()
	r.registerArchitects()
	for _, root := range r.issues {
		owner := r.workerOf(root.key, claim.RoleArchitect)
		want := dispatch.RoleHolder{Role: "architect", Session: owner.session}
		testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "Dispatch to record the architect of "+root.key, func() bool {
			var answer struct {
				Holders []dispatch.RoleHolder `json:"holders"`
			}
			return r.personRead("/api/v1/issues/"+root.key+"/role-holders", &answer) == nil && slices.Contains(answer.Holders, want)
		})
	}
	return r
}

func newTakeInChild(r *tasksRig) string {
	r.t.Helper()
	var issue createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project,
		"title": "Compiler diagnostic for malformed operands"}, http.StatusCreated, &issue)
	return issue.Key
}

func queueTakeInRoot(r *tasksRig, issue string) int64 {
	r.t.Helper()
	var shown createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, &shown)
	return shown.LastSeq
}

func holdTakeInRootStarts(r *tasksRig) {
	r.t.Helper()
	_, err := r.st.Pool().Exec(r.t.Context(), `
		create function delay_take_in_root_start() returns trigger language plpgsql as $$
		begin new.next_at = now() + interval '1 day'; return new; end $$;
		create trigger delay_take_in_root_start before insert on outbox for each row
		when (new.kind = 'supervise' and new.payload->>'op' = 'start' and new.payload->>'role' = 'architect'
			and new.payload->>'tree' = new.issue) execute function delay_take_in_root_start()`)
	if err != nil {
		r.t.Fatal(err)
	}
}

func takeInBody(grant, parent, issue string) map[string]string {
	return map[string]string{"grantId": grant, "parent": parent, "issue": issue}
}

func awaitTakenIn(r *tasksRig, issue, tree string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, issue+" to join "+tree, func() bool {
		return r.d.state().Issues[issue].Tree == tree
	})
}

func noRootLaunch(r *tasksRig, issue string) {
	r.t.Helper()
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == r.tokenOf(issue, claim.RoleArchitect) && call.Spec.Tree == issue {
			r.t.Fatalf("%s launched its own root architect: %+v", issue, call.Spec)
		}
	}
}

func TestArchitectTakesUnplannedChildAndRunsOnlyItsSelectedPlan(t *testing.T) {
	t.Parallel()
	r := newTakeInRig(t, 1, nil)
	root := r.key
	if status, body := r.registerPlan(r.document("plan.md", strings.Replace(planOf("implementer", "tester"), "#a ", "#parent ", 1)), 1); status != http.StatusOK {
		t.Fatalf("register parent's plan = %d %s", status, body)
	}
	r.openGate(phase.Implementing)
	child := newTakeInChild(r)
	holdTakeInRootStarts(r)
	queueTakeInRoot(r, child)
	var oldStart, epoch int64
	var oldGeneration uint64
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the independent promotion to queue its start", func() bool {
		return r.st.Pool().QueryRow(t.Context(), `select o.id, l.epoch, i.generation from outbox o
			join tree_lifecycles l on l.tree = o.issue join slots s on s.issue = o.issue join issues i on i.key = o.issue
			where o.kind = 'supervise' and o.issue = $1 and o.payload->>'role' = 'architect'
			and o.payload->>'op' = 'start' and o.next_at > now()`, child).Scan(&oldStart, &epoch, &oldGeneration) == nil
	})
	owner := r.worker(claim.RoleArchitect)
	if status, body := r.d.request(http.MethodPost, takeInPath, takeInBody(owner.grant(), root, child), false); status != http.StatusOK {
		t.Fatalf("take_in = %d %s, want 200", status, body)
	}
	awaitTakenIn(r, child, root)
	got := r.d.state().Issues[child]
	if got.Generation != oldGeneration+1 {
		t.Fatalf("take-in moved %s from generation %d to %d, want the next generation", child, oldGeneration, got.Generation)
	}
	if got.Phase != phase.Admitted || r.storedPlan(child, got.Generation) != nil {
		t.Fatalf("taken-in issue moved before its owner selected a plan: %+v", got)
	}
	if !slices.ContainsFunc(r.d.state().Admission.Held, func(hold api.HeldIssue) bool {
		return hold.Issue == child && hold.Reason == "awaiting_plan"
	}) {
		t.Fatalf("%s is not shown waiting for its selected plan", child)
	}
	var slots int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from slots where issue = $1`, child).Scan(&slots); err != nil || slots != 0 {
		t.Fatalf("superseded root holds %d slots: %v", slots, err)
	}
	// Do not accept deletion at adoption as evidence that the old start reached its fence.
	if tag, err := r.st.Pool().Exec(t.Context(), `update outbox set next_at = now() where id = $1`, oldStart); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("release the original root start %d: %v (%s)", oldStart, err, tag)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the old start to finish", func() bool {
		var exists bool
		return r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from outbox where id = $1)`, oldStart).Scan(&exists) == nil && !exists
	})
	if launches := r.issueLaunches(child); len(launches) != 0 {
		t.Fatalf("the superseded generation launched work before the new plan: %v", launches)
	}
	artifact := r.documentOf(child, "plan.md", planOf("implementer", "tester"))
	if status, body := r.registerPlanOf(child, artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan = %d %s, want 200", status, body)
	}
	r.waitPhaseOf(child, phase.Implementing)
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from slots s join issues i on i.key = s.issue where s.issue = $1 and i.tree = $2`, child, root).Scan(&slots); err != nil || slots != 1 {
		t.Fatalf("the running child holds %d slots in %s: %v", slots, root, err)
	}
	r.key = child
	c, step := r.stepWhere("the selected step of the original issue", func(step taskStep) bool { return step.task == "a" })
	if step.task != "a" || c.issue != child || c.tree != root {
		t.Fatalf("step %+v launched for %s in %s", step, c.issue, c.tree)
	}
	var firstWorker claim.Token
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == child && call.Spec.Role != claim.RoleArchitect {
			firstWorker = call.Spec.Claim
			break
		}
	}
	if firstWorker != c.token || c.role != claim.RoleImplementer {
		t.Fatalf("first worker of %s was %q, want the selected implementer %q", child, firstWorker, c.token)
	}
	r.workStep(c, step)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the selected implementation to finish", func() bool {
		return r.d.state().Issues[child].Phase != phase.Implementing
	})
	if tasks := r.taskStates(); len(tasks) != 1 || tasks["a"] == "" {
		t.Fatalf("%s ran tasks %v, want only a", child, tasks)
	}
	var defaults int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from plan_tasks where issue = $1 and task = 'default'`, child).Scan(&defaults); err != nil || defaults != 0 {
		t.Fatalf("%s held %d default tasks across its generations: %v", child, defaults, err)
	}
	_, creates := r.podLaunches()
	pods := 0
	for _, created := range creates {
		if strings.HasPrefix(created, "sandbox-"+strings.ToLower(child)+" ") {
			pods++
		}
	}
	if pods != 1 {
		t.Fatalf("%s created %d pods: %v", child, pods, creates)
	}
	if launches := r.issueLaunches(child); slices.Contains(launches, "Spawn planner") || slices.Contains(launches, "Resume planner") {
		t.Fatalf("%s launched an unselected planner: %v", child, launches)
	}
	var currentEpoch int64
	var confirmed bool
	if err := r.st.Pool().QueryRow(t.Context(), `select epoch, cleanup_confirmed_at is not null from tree_lifecycles where tree = $1`, child).Scan(&currentEpoch, &confirmed); err != nil || currentEpoch != epoch || !confirmed {
		t.Fatalf("superseded root lifecycle = epoch %d confirmed %t (was %d): %v", currentEpoch, confirmed, epoch, err)
	}
	childArchitect, found, err := r.st.ReadClaim(t.Context(), r.tokenOf(child, claim.RoleArchitect))
	if err != nil || !found || childArchitect.Tree != root || childArchitect.LastStartRow <= oldStart {
		t.Fatalf("the sub-architect did not start from a new row in %s: found=%t tree=%q row=%d old=%d err=%v",
			root, found, childArchitect.Tree, childArchitect.LastStartRow, oldStart, err)
	}
	noRootLaunch(r, child)
}

func TestTakeInAndIndependentAdmissionHaveOneReservation(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	refusals := []struct {
		status int
		code   string
	}{
		{http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE"},
		{http.StatusRequestTimeout, "REQUEST_TIMEOUT"},
		{http.StatusTooManyRequests, "RATE_LIMITED"},
		{http.StatusConflict, dispatch.IdempotencyKeyInFlight},
	}
	type tried struct{ key, proof string }
	triedWrites := make(chan tried, len(refusals)+2)
	var lostAnswers, replayed atomic.Int32
	receiptHeld, releaseReceipt := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseReceipt) })
	lost := errors.New("lost take-in response")
	r := newTakeInRig(t, 2, func(board *scratchDispatch) string {
		origin, err := url.Parse(board.base)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(origin)
		proxy.ModifyResponse = func(response *http.Response) error {
			if response.StatusCode == http.StatusOK && takeInPOST(response.Request) {
				if response.Header.Get(dispatch.IdempotencyReplayedHeader) == "?1" {
					replayed.Add(1)
				} else if lostAnswers.Add(1) == 1 {
					return lost
				}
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
			if takeInPOST(req) {
				n := int(attempts.Add(1))
				if n == 1 {
					close(receiptHeld)
				}
				select {
				case <-releaseReceipt:
				case <-req.Context().Done():
					return
				}
				key := req.Header.Get(dispatch.IdempotencyKeyHeader)
				select {
				case triedWrites <- tried{key: key, proof: req.Header.Get("DPoP")}:
				default:
				}
				if i := n - 2; i >= 0 && i < len(refusals) {
					w.Header().Set(dispatch.IdempotencyKeyHeader, key)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(refusals[i].status)
					_ = json.NewEncoder(w).Encode(map[string]string{
						"code": refusals[i].code, "error": "transient take-in refusal",
					})
					return
				}
			}
			proxy.ServeHTTP(w, req)
		}))
		t.Cleanup(server.Close)
		t.Cleanup(release)
		return server.URL
	})
	child := newTakeInChild(r)
	holdTakeInRootStarts(r)
	type answer struct {
		parent string
		status int
		body   []byte
	}
	answers := make(chan answer, 2)
	grants := make(map[string]string, 2)
	for _, root := range r.issues {
		grants[root.key] = r.workerOf(root.key, claim.RoleArchitect).grant()
	}
	pool := r.st.Pool()
	// Hold the reservation insert, not a barrier call that a background fact can make.
	barrier := holdLock(t, pool.Config(), "the take-in reservation insert", `lock table take_ins in share mode`)
	for parent, grant := range grants {
		go func() {
			status, body := r.d.request(http.MethodPost, takeInPath, takeInBody(grant, parent, child), false)
			answers <- answer{parent, status, body}
		}()
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "a take-in insert to wait on the reservation table lock", func() bool {
		select {
		case got := <-answers:
			t.Fatalf("take-in under %s answered before the reservation insert waited: %d %s", got.parent, got.status, got.body)
		default:
		}
		w, waiting, err := waiterOn(t.Context(), pool, `insert into take\_ins (operation, issue, tree,%`, barrier)
		if err != nil {
			t.Fatalf("read the waiter on the reservation table lock: %v", err)
		}
		if !waiting {
			return false
		}
		// The insert runs after both locks of legion_take_exclusive were taken by this backend.
		var locks int
		if err := pool.QueryRow(t.Context(), `select count(*) from pg_locks
			where pid = $1 and locktype = 'advisory' and granted and mode = 'ExclusiveLock'
			and ((objsubid = 2 and classid = 1208004 and objid = hashtext($2)::oid)
				or (objsubid = 1 and ((classid::bigint << 32) | objid::bigint) = hashtext('legion.apply_fact')::bigint))`,
			w.pid, r.cfg.Project).Scan(&locks); err != nil || locks != 2 {
			t.Fatalf("reservation insert backend %d holds %d exclusive fact locks, want the project barrier and legion.apply_fact: %v", w.pid, locks, err)
		}
		return true
	})
	barrier.commit(t)
	winner := ""
	var refused []answer
	for range 2 {
		select {
		case got := <-answers:
			if got.status == http.StatusOK {
				if winner != "" {
					t.Fatalf("both %s and %s reserved %s", winner, got.parent, child)
				}
				winner = got.parent
			} else {
				refused = append(refused, got)
			}
		case <-time.After(stepRecordsWait):
			t.Fatal("take-in did not return")
		}
	}
	if winner == "" || len(refused) != 1 || refused[0].status != http.StatusConflict {
		for _, got := range refused {
			t.Logf("%s: %d %s", got.parent, got.status, got.body)
		}
		t.Fatalf("want one winner and one conflict for %s, got winner %q and %d refusals", child, winner, len(refused))
	}
	select {
	case <-receiptHeld:
	case <-time.After(stepRecordsWait):
		t.Fatal("the winning reservation did not reach Dispatch")
	}
	var reservations, pendingWinner int
	if err := pool.QueryRow(t.Context(), `select count(*), count(*) filter (where tree = $2 and state = 'pending')
		from take_ins where issue = $1`, child, winner).Scan(&reservations, &pendingWinner); err != nil || reservations != 1 || pendingWinner != 1 {
		t.Fatalf("%s has %d reservations and %d pending for %s, want one of each: %v", child, reservations, pendingWinner, winner, err)
	}
	awaitTakeInObservation(r, child, queueTakeInRoot(r, child))
	awaitTakenIn(r, child, child)
	var control createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project,
		"title": "Independent operand diagnostics"}, http.StatusCreated, &control)
	queueTakeInRoot(r, control.Key)
	awaitTakeInSlot(r, control.Key)
	var slot, lifecycle bool
	if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from slots where issue = $1),
		exists(select 1 from tree_lifecycles where tree = $1)`, child).Scan(&slot, &lifecycle); err != nil || slot || lifecycle {
		t.Fatalf("independent admission crossed the reservation for %s: slot=%t lifecycle=%t err=%v", child, slot, lifecycle, err)
	}
	release()
	var settled, code string
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the durable take-in to settle", func() bool {
		return r.st.Pool().QueryRow(t.Context(), `select state, refusal_code from take_ins where issue = $1 and tree = $2`,
			child, winner).Scan(&settled, &code) == nil && settled != "pending"
	})
	if settled != "taken" {
		t.Fatalf("take-in settled as %s %s after the lost response, want taken", settled, code)
	}
	awaitTakenIn(r, child, winner)
	if got := int(attempts.Load()); got != cap(triedWrites) || lostAnswers.Load() != 1 || replayed.Load() != 1 {
		t.Fatalf("take-in made %d requests (%d lost answers, %d stored replays), want %d requests with one lost answer and one replay",
			got, lostAnswers.Load(), replayed.Load(), cap(triedWrites))
	}
	first := <-triedWrites
	proofs := map[string]bool{first.proof: true}
	if first.key == "" || first.proof == "" {
		t.Fatal("the first take-in write did not carry a key and a proof")
	}
	for range cap(triedWrites) - 1 {
		next := <-triedWrites
		if next.key != first.key || next.proof == "" || proofs[next.proof] {
			t.Fatal("a take-in retry did not use the original key and a fresh proof")
		}
		proofs[next.proof] = true
	}
	var events []doneByChecksEvent
	r.person(http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?limit=200", child), nil, http.StatusOK, &events)
	var receipts int
	for _, event := range events {
		var payload struct {
			TakenIn *struct {
				Tree string `json:"tree"`
			} `json:"taken_in"`
		}
		if event.Type == "issue.updated" && json.Unmarshal(event.Payload, &payload) == nil && payload.TakenIn != nil {
			receipts++
			if payload.TakenIn.Tree != winner {
				t.Fatalf("Dispatch receipt names %s; winner is %s", payload.TakenIn.Tree, winner)
			}
		}
	}
	var adopted int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from take_ins t join issues i on i.key = t.issue
		where t.issue = $1 and t.tree = $2 and t.state = 'taken' and i.generation = (t.moved->>i.key)::bigint`, child, winner).Scan(&adopted); err != nil {
		t.Fatal(err)
	}
	if receipts != 1 || adopted != 1 {
		t.Fatalf("Dispatch has %d receipts; daemon has %d adoptions; want one each", receipts, adopted)
	}
	noRootLaunch(r, child)
}

func TestTakeInRefusesLiveAndSilentArchitectsWithoutWriting(t *testing.T) {
	t.Parallel()
	for _, silent := range []bool{false, true} {
		name := "live"
		if silent {
			name = "silent"
		}
		t.Run(name, func(t *testing.T) {
			r := newTakeInRig(t, 1, nil, func(r *tasksRig) { r.cfg.WorkerSilence = ownerBound })
			root, child := r.key, newTakeInChild(r)
			queueTakeInRoot(r, child)
			owner := r.workerOf(root, claim.RoleArchitect)
			holder := r.workerOf(child, claim.RoleArchitect)
			awaitTakeInSlot(r, child)
			awaitTakeInHolder(r, holder)
			holder.waitState(supervise.StateIdle)
			held, found, err := r.st.ReadClaim(t.Context(), holder.token)
			if err != nil || !found {
				t.Fatalf("read %s: %v", holder.token, err)
			}
			if silent {
				at := time.Now().Add(-2 * r.cfg.WorkerSilence)
				if tag, err := r.st.Pool().Exec(t.Context(), `update claims set step_at = $2, turn_started_at = $2 where token = $1`,
					holder.token, at); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("record the holder's last step: %v, %v", tag, err)
				}
			} else {
				held.State = supervise.StateReady
				if err := r.st.PutClaim(t.Context(), held); err != nil {
					t.Fatal(err)
				}
			}
			claimBefore, found, err := r.st.ReadClaim(t.Context(), holder.token)
			if err != nil || !found {
				t.Fatalf("read %s: %v", holder.token, err)
			}
			if silent {
				now := time.Now()
				if !workflow.PastBound(claimBefore.Step.LastStep(), r.cfg.WorkerSilence, now) ||
					workflow.ReportExplainsQuiet(claimBefore.ActivityBackground, claimBefore.ActivityNextReminderAt, now) {
					t.Fatal("the daemon's silence rule does not judge the holder silent")
				}
			} else if claimBefore.State != supervise.StateReady {
				t.Fatalf("the live holder is %s, want ready", claimBefore.State)
			}
			issueBefore := r.d.state().Issues[child]
			type lifecycleSnapshot struct {
				epoch    uint64
				index    int
				cleaning bool
			}
			readLifecycle := func() lifecycleSnapshot {
				var snapshot lifecycleSnapshot
				if err := r.st.Pool().QueryRow(t.Context(), `select l.epoch, s.index, l.cleanup_started
					from tree_lifecycles l join slots s on s.issue = l.tree where l.tree = $1`, child).
					Scan(&snapshot.epoch, &snapshot.index, &snapshot.cleaning); err != nil {
					t.Fatalf("read %s's slot and lifecycle: %v", child, err)
				}
				return snapshot
			}
			lifecycleBefore := readLifecycle()
			terms := takeoverTerms{Issue: child, Tree: root, Parent: root, Operation: uuid.NewString()}
			grant := owner.grant()
			beforeRefusal := readTakeoverSnapshot(r, child)
			if parent, present := beforeRefusal.shown["parent"]; !present || parent != nil || beforeRefusal.reservations != "[]" {
				t.Fatalf("before refusal %s has parent %v (present=%t) and take-in rows %s; want a null parent and no take-in rows",
					child, parent, present, beforeRefusal.reservations)
			}
			status, body := terms.takeIn(r, grant)
			requireTakeoverTerms(t, status, body, terms, holder.session)
			beforeRefusal.unchanged(r, child)
			claimAfter, found, err := r.st.ReadClaim(t.Context(), holder.token)
			if err != nil || !found {
				t.Fatalf("read %s: %v", holder.token, err)
			}
			issueAfter := r.d.state().Issues[child]
			if issueBefore.Tree != issueAfter.Tree || issueBefore.Generation != issueAfter.Generation ||
				claimBefore.Session != claimAfter.Session || claimBefore.Tree != claimAfter.Tree ||
				claimBefore.Generation != claimAfter.Generation || claimBefore.LastStartRow != claimAfter.LastStartRow {
				t.Fatalf("refusal changed the attachment of %s, its run, or its architect's claim", child)
			}
			if got := readLifecycle(); got != lifecycleBefore {
				t.Fatalf("refusal changed %s's slot or lifecycle: %+v → %+v", child, lifecycleBefore, got)
			}
		})
	}
}

func awaitTakeInSlot(r *tasksRig, key string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, key+" to hold its independent admission slot", func() bool {
		var tree string
		return r.st.Pool().QueryRow(r.t.Context(), `select i.tree from slots s join issues i on i.key = s.issue where s.issue = $1`, key).Scan(&tree) == nil && tree == key
	})
}

func awaitTakeInHolder(r *tasksRig, owner *stepClaimant) {
	r.t.Helper()
	want := dispatch.RoleHolder{Role: "architect", Session: owner.session}
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "Dispatch to record the architect of "+owner.issue, func() bool {
		var answer struct {
			Holders []dispatch.RoleHolder `json:"holders"`
		}
		return r.personRead("/api/v1/issues/"+owner.issue+"/role-holders", &answer) == nil && slices.Contains(answer.Holders, want)
	})
}
