package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const admissionDispatchBinaryEnv = "LEGION_E2E_ADMISSION_DISPATCH_BIN"
const admissionEvidenceEnv = "LEGION_E2E_ADMISSION_EVIDENCE_DIR"

// admissionEvidence keeps only this proof's transitions and runtime boundary, never a session
// transcript or a launch's credentials. The daemon's JSON log supplies the committed pass records.
type admissionEvidence struct {
	mu  sync.Mutex
	out io.Writer
}

func (e *admissionEvidence) put(kind string, value any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := json.NewEncoder(e.out).Encode(map[string]any{"at": time.Now().UTC(), "kind": kind, "value": value}); err != nil {
		panic(fmt.Sprintf("write admission evidence: %v", err))
	}
}

func admissionTrace(t *testing.T, name string) *admissionEvidence {
	t.Helper()
	dir := os.Getenv(admissionEvidenceEnv)
	if dir == "" {
		dir = t.TempDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name+".jsonl")
	t.Logf("admission trace: %s", path)
	return &admissionEvidence{out: evidenceFile(t, path)}
}

func admissionBoard(t *testing.T, broker string) *scratchDispatch {
	t.Helper()
	binary := os.Getenv(admissionDispatchBinaryEnv)
	if binary == "" {
		t.Fatalf("%s must name a prebuilt Dispatch executable; the proof performs no nested build", admissionDispatchBinaryEnv)
	}
	var log io.Writer
	if dir := os.Getenv(admissionEvidenceEnv); dir != "" {
		log = evidenceFile(t, filepath.Join(dir, "dispatch.log"))
	}
	return startScratchDispatchOn(t, scratchDispatchOptions{
		root: os.Getenv(testbuild.RootEnv), binary: binary, natsURL: broker, log: log,
	})
}

// proofSignals is the approved test-only source of all five admission signals. Production
// registers no callback. Every reading is recorded and has a limit, including the clear readings.
type proofSignals struct {
	mu      sync.Mutex
	binding string
	trace   *admissionEvidence
}

func (s *proofSignals) bind(name string) {
	s.mu.Lock()
	s.binding = name
	s.mu.Unlock()
}

func (s *proofSignals) read(at time.Time) (signals.Snapshot, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	readings := make(map[string]signals.Reading, len(signals.Names()))
	for _, name := range signals.Names() {
		value, limit := 0.0, 1.0
		if name == s.binding {
			value = limit
		}
		readings[name] = signals.Reading{Value: signals.Value{Recorded: true, Value: value}, Limit: &limit}
	}
	snapshot := signals.Snapshot{Mode: signals.Ceiling, At: at, Readings: readings}
	s.trace.put("admission-signals", snapshot)
	return snapshot, true, nil
}

// admissionProject uses the real-daemon handover setup and the step-records rig's agents. Unlike
// its seeded walks, every issue here enters through Dispatch's own todo/release producers. facts
// is the booted daemon's own pool and the board's owedPasses its owed-pass timer, which each boot
// hands the rig (hearPasses) and passesSettled reads.
type admissionProject struct {
	*stepRecordsRig
	board   *personHandoverRig
	trace   *admissionEvidence
	signals proofSignals
	facts   *store.Pool
}

func newAdmissionProject(t *testing.T, board *scratchDispatch, broker string, cap int, trace *admissionEvidence, configure func(*config.Config)) *admissionProject {
	t.Helper()
	h := newProjectRigOn(t, board, broker, "AP"+randomSuffix(t)[:7], liveRepo, cap)
	if configure != nil {
		configure(&h.cfg)
	}
	st, err := store.Open(t.Context(), h.cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	project, err := claim.ProjectToken(h.cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	notices := newNoticeListener()
	listener := httptest.NewServer(notices)
	t.Cleanup(listener.Close)
	h.cfg.EnvoyURL = listener.URL
	proof := liveProof{t: t, cfg: h.cfg, project: project, records: record.NewStore(), st: st,
		js: workflowJetStream(t, broker), notices: notices}
	r := &admissionProject{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: board,
		github: newStepRecordsGitHub(t), claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)},
		board: h, trace: trace, signals: proofSignals{trace: trace}}
	r.promptRead = func(token claim.Token, prompt shimwire.Prompt) {
		trace.put("runtime-prompt", map[string]any{"claim": token, "delivery": prompt.DeliveryID, "task": prompt.Message})
	}
	r.tune = func(o *overrides) {
		r.hearPasses(o)
		o.controllerFirstWake = time.Hour
		o.admissionSignals = r.signals.read
		o.beforeStartTask = func(_ context.Context, row record.OutboxRow, task record.SuperviseRequest) {
			trace.put("task-handout", map[string]any{"project": r.cfg.Project, "row": row.ID, "issue": row.Issue,
				"role": task.Role, "phase": task.Phase, "generation": task.Generation, "entry": task.Entry, "task": task.Task})
		}
		o.taskConfirmedApplied = func(token claim.Token, delivery string, err error) {
			r.confirmations.add(token, delivery, err)
			failure := ""
			if err != nil {
				failure = err.Error()
			}
			trace.put("task-confirmed", map[string]any{"claim": token, "delivery": delivery, "error": failure})
		}
	}
	return r
}

func (r *admissionProject) bootProof() {
	r.boot()
	r.board.d, r.board.rt = r.d, r.rt
}

// booted waits until the daemon has applied the fact of its newest boot (intake.DaemonBooted,
// workflowRuntime.runBooted). That fact runs an admission pass of its own beside the serving API,
// after the readiness a boot waits for, so a check made next reads what that pass left.
func (r *admissionProject) booted() {
	r.t.Helper()
	var boot int64
	if err := r.board.pool.QueryRow(r.t.Context(), "select max(id) from daemon_boot where project = $1", r.cfg.Project).Scan(&boot); err != nil {
		r.t.Fatalf("read the newest boot of %s: %v", r.cfg.Project, err)
	}
	id := fmt.Sprintf("boot:%s:%d", r.cfg.Project, boot)
	admissionWait(r.t, "the daemon to apply its boot's fact "+id, func() bool { return r.board.processed("daemon", id) })
}

// hearPasses sets the boot hooks that hand the rig the daemon's owed-pass timer, kept as the
// board's (overrides.owedPasses), and the daemon's own pool, whose fact turn each of its facts
// takes (overrides.supervising). Each boot runs them again, so a restarted daemon's replace the
// last.
func (r *admissionProject) hearPasses(o *overrides) {
	o.owedPasses = func(timer *owedPassTimer) { r.board.owedPasses = timer }
	o.supervising = func(sup *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.facts = sup.store.Pool()
	}
}

func (r *admissionProject) file(title string, parent string) scratchIssue {
	fields := map[string]any{"force": true}
	identity := asSession
	if parent == "" {
		fields["labels"] = []string{"legion"}
	} else {
		fields["parent"] = parent
		identity = asPerson
	}
	issue := r.board.create(identity, title, fields)
	r.issues = append(r.issues, walkIssue{key: issue.Key, title: title, number: 9000 + len(r.issues)})
	r.trace.put("dispatch-created", issue)
	return issue
}

func (r *admissionProject) patch(key string, fields map[string]any) scratchIssue {
	changed := r.board.patch(key, asPerson, fields)
	r.applied(key, changed.LastSeq)
	r.trace.put("dispatch-patched", map[string]any{"issue": key, "sequence": changed.LastSeq, "fields": fields})
	return changed
}

func (r *admissionProject) applied(key string, seq int64) scratchEvent {
	r.t.Helper()
	events := r.board.issueEvents(key)
	at := slices.IndexFunc(events, func(e scratchEvent) bool { return e.Seq == seq && factEvent(e.Type) })
	if at < 0 {
		r.t.Fatalf("the event log of %s has no handled fact at sequence %d: %+v", key, seq, events)
	}
	event := events[at]
	r.board.applied(event)
	return event
}

func (r *admissionProject) todo(issue scratchIssue) {
	r.patch(issue.Key, map[string]any{"status": "todo"})
}

func (r *admissionProject) architect(issue scratchIssue) *stepClaimant {
	r.on(issue.Key)
	c := r.worker(claim.RoleArchitect)
	c.awaitAlone(1)
	return c
}

func (r *admissionProject) agentWrite(c *stepClaimant, method, path string, body map[string]any, into any) {
	r.t.Helper()
	body["actor"] = map[string]string{"kind": "session", "id": c.session}
	code, answer := dispatchAnswerAs(r.t, r.dispatch.base, method, path, body, asSession)
	if code != http.StatusOK && code != http.StatusCreated {
		r.t.Fatalf("%s %s as %s: %d %s", method, path, c.session, code, answer)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *admissionProject) question(c *stepClaimant, key string) string {
	var ask struct {
		ID string `json:"id"`
	}
	r.agentWrite(c, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": "Which rollout region should this run use?", "urgency": "med"}, &ask)
	if ask.ID == "" {
		r.t.Fatal("Dispatch opened no question")
	}
	return ask.ID
}

func (r *admissionProject) gate(issue scratchIssue, c *stepClaimant, wait bool) {
	r.t.Helper()
	code, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: c.grant(), Issue: issue.Key, ArtifactID: issue.PrimaryArtifactID, Version: 1}, false)
	if code != http.StatusOK {
		r.t.Fatalf("register design gate: %d %s", code, body)
	}
	if wait {
		var request struct {
			Ask *struct {
				ID string `json:"id"`
			} `json:"ask"`
		}
		r.agentWrite(c, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
			map[string]any{"summary": "Approve this run's design."}, &request)
		if request.Ask == nil || request.Ask.ID == "" {
			r.t.Fatal("Dispatch opened no design approval ask")
		}
		r.agentWrite(c, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"ask_id": request.Ask.ID, "body": "The design is ready for your decision.", "turn": "human"}, nil)
		return
	}
	r.board.approve(issue.PrimaryArtifactID)
	r.waitPhaseOf(issue.Key, phase.Planning)
}

// snapshot checks that exactly active hold admission rows once every admission pass owed for the
// facts applied before it is paid and a current delivery-rank decision covers the line
// (passesSettled). It never waits for the holders it checks: each caller first observes what its
// step produced, the phase the step moved to, the Dispatch fact it applied, or after a boot the
// boot's own applied fact (booted). So a row that the next owed pass gives back, or a start that
// pass makes, fails this count, not a wait's deadline.
func (r *admissionProject) snapshot(label string, active ...string) api.State {
	r.t.Helper()
	state := r.passesSettled()
	if got, want := holders(state), slices.Sorted(slices.Values(active)); !slices.Equal(got, want) {
		r.t.Fatalf("%s: once the admission passes settled the holders are %v, want %v", label, got, want)
	}
	body, err := json.Marshal(state)
	if err != nil {
		r.t.Fatal(err)
	}
	r.trace.put("transition", map[string]any{"label": label, "state": json.RawMessage(body)})
	for _, call := range r.rt.Calls() {
		if call.Method == "Spawn" || call.Method == "Resume" {
			r.trace.put("runtime-request", map[string]any{"method": call.Method, "claim": call.Spec.Claim,
				"issue": call.Spec.Issue, "role": call.Spec.Role, "generation": call.Spec.Generation, "repository": call.Spec.Repository.String()})
		}
	}
	return state
}

func (r *admissionProject) permit(key string) record.RunPermit {
	r.t.Helper()
	issue := recordOf(r.t, r.st.Pool(), r.records, key)
	if !record.Continues(issue) {
		r.t.Fatalf("%s holds no live permit: %+v", key, issue.RunPermit)
	}
	return *issue.RunPermit
}

func (r *admissionProject) keepsPermit(key string, want record.RunPermit) {
	r.t.Helper()
	if got := r.permit(key); got != want {
		r.t.Fatalf("%s replaced its permit: %+v, want %+v", key, got, want)
	}
}

// passesSettled waits until the daemon has judged every fact it committed before the call on a
// current delivery-rank decision, so a check made next reads the state those passes left, and
// answers the daemon's state it read when the wait ended. Two passes can stand between such a fact
// and a start: the owed pass and the pass of a rank read.
//
// A fact whose transaction wrote a record admission reads, such as the copy of a Dispatch issue an
// edit changes, runs no pass of its own: it owes one, which the owed-pass timer applies after its
// rest (wakeForOwedPasses). A fact tells the timer its owe, and a pass its payment, from a commit
// hook that runs after the COMMIT that makes the fact's processed mark visible and before the fact
// hands the pool's fact turn on (intake.OnCommitBeforeNextFact), so counts read right after the
// mark can lack the owe. Each such fact took the turn before its transaction and holds it through
// those hooks, so taking the turn here (store.Pool.FactTurn) and handing it straight back waits
// them out, and the owed count read then counts every pass those facts owe. A pass reports as its
// payment the owed count it read when it began, and reports only after its own COMMIT, so a
// payment of at least that count is a pass that began after every one of those owes and whose
// admissions and queued starts are committed. A fact that wrote no record admission reads owes
// nothing, since it left every input of the last pass as that pass read it, and a fact that ran
// its own pass committed it with its own writes.
//
// A new run starts only where a current Dispatch delivery-rank decision orders the line (admit's
// promote). A fact that changes the line, or an issue the decision was read for, leaves no current
// decision, so the pass that judges it starts no new run and asks for a read. The answer is a fact
// whose own pass (intake.RankDecisionRead) starts what the new decision lets start and owes
// nothing, and only such an answer stores a decision, in its pass's transaction. So the wait also
// needs the state's admission.rank.unread empty. The state route judges the line as a pass does
// (blockers.JudgeLine) and names a reason where the stored decision is unread or no longer covers
// the line, its holders or the issues that wait for a slot; the stored unread column alone stays
// empty after a pass that gave a row and asked again (admit's finalRank). An answer's pass can
// change the line and ask again, so each round takes the turn and reads the owed count again, and
// the wait ends at the first round that finds that count paid and no reason named. Under a Dispatch
// that serves no delivery-rank route (record.RankReasonNoRoute) no decision is ever read and no new
// run starts, so that reason ends the wait as a current decision does.
//
// A commit whose outcome the store could not say runs its hooks after the turn is handed on, which
// this does not order.
func (r *admissionProject) passesSettled() api.State {
	r.t.Helper()
	passes, facts := r.board.owedPasses, r.facts
	if passes == nil || facts == nil {
		r.t.Fatal("the rig holds no owed-pass timer or pool of the booted daemon (hearPasses)")
	}
	bound := 30 * time.Second
	settling, cancel := context.WithTimeout(r.t.Context(), bound)
	defer cancel()
	deadline, _ := settling.Deadline()
	var owed, paid uint64
	unread := "not read"
	for {
		release, err := facts.FactGate(settling, true)
		if err != nil {
			r.t.Fatalf("within %s the daemon did not settle the admission passes before the check: its fact turn: %v; %d owed, %d paid, rank unread: %s",
				bound, err, owed, paid, unread)
		}
		release()
		passes.mu.Lock()
		owed = passes.owed
		passes.mu.Unlock()
		if testwait.Holds(time.Until(deadline), testwait.Poll, func() bool {
			passes.mu.Lock()
			defer passes.mu.Unlock()
			paid = passes.paid
			return owed <= paid
		}) {
			state := r.d.state()
			rank := state.Admission.Rank
			if rank == nil {
				r.t.Fatal("the daemon's state serves no admission rank to read the delivery-rank decision from")
			}
			if rank.Unread == nil || rank.Unread.Reason == record.RankReasonNoRoute {
				return state
			}
			unread = rank.Unread.Reason
		}
		if !time.Now().Before(deadline) {
			r.t.Fatalf("within %s the daemon did not settle the admission passes before the check: %d owed, %d paid, rank unread: %s",
				bound, owed, paid, unread)
		}
		time.Sleep(testwait.Poll)
	}
}

// forbidden fails where any of keys started a new run: a live permit, a row, a runtime start or a
// queued start. It reads once every admission pass owed for the facts applied before it is paid
// and a current delivery-rank decision covers the line (passesSettled), so a start that the owed
// pass or the rank read's pass made fails it. The rows are the state that wait read; each
// permit is read afresh.
func (r *admissionProject) forbidden(keys ...string) {
	r.t.Helper()
	state := r.passesSettled()
	for _, key := range keys {
		issue := recordOf(r.t, r.st.Pool(), r.records, key)
		if record.Continues(issue) || state.Issues[key].Slot != nil {
			r.t.Fatalf("forbidden new run %s started: permit %+v, slot %+v", key, issue.RunPermit, state.Issues[key].Slot)
		}
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == key {
				r.t.Fatalf("forbidden runtime start of %s: %s %s", key, call.Method, call.Spec.Claim)
			}
		}
		var starts int
		if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, key).Scan(&starts); err != nil {
			r.t.Fatal(err)
		}
		if starts != 0 {
			r.t.Fatalf("forbidden new run %s has %d queued starts", key, starts)
		}
	}
}

func (r *admissionProject) unchangedHolder(key string, slot api.SlotView, calls int) {
	r.t.Helper()
	current := r.d.state().Issues[key].Slot
	if current == nil || current.Index != slot.Index || !current.AdmittedAt.Equal(slot.AdmittedAt) {
		r.t.Fatalf("continuation displaced %s's row: %+v, want %+v", key, current, slot)
	}
	for _, call := range r.rt.Calls()[calls:] {
		if (call.Method == "Suspend" || call.Method == "Release") &&
			(call.Locator.Claim == r.tokenOf(key, claim.RoleArchitect) || call.Released.Claim == r.tokenOf(key, claim.RoleArchitect)) {
			r.t.Fatalf("continuation evicted %s: %+v", key, call)
		}
	}
}

// A processed Dispatch fact and the restored row must have the same inserting transaction.
// Observing both later in state alone would miss a return delayed until a subsequent pass.
func (r *admissionProject) samePass(key string, event scratchEvent) {
	r.t.Helper()
	var slotTx, eventTx string
	if err := r.st.Pool().QueryRow(r.t.Context(), `select s.xmin::text, p.xmin::text from slots s cross join processed_events p
		where s.issue = $1 and p.source = 'dispatch' and p.event_id = $2`, key, event.factID()).Scan(&slotTx, &eventTx); err != nil {
		r.t.Fatalf("read return transaction of %s: %v", key, err)
	}
	if slotTx != eventTx {
		r.t.Fatalf("%s returned in transaction %s, not its wait-ending fact's %s", key, slotTx, eventTx)
	}
	r.trace.put("same-pass-return", map[string]any{"issue": key, "event": event.factID(), "transaction": slotTx})
}

func (r *admissionProject) endByPerson(issue scratchIssue) {
	r.patch(issue.Key, map[string]any{"status": "done"})
	r.waitPhaseOf(issue.Key, phase.Done)
	if got := recordOf(r.t, r.st.Pool(), r.records, issue.Key); got.RunPermit != nil {
		r.t.Fatalf("done run %s kept permit %+v", issue.Key, got.RunPermit)
	}
}

func (r *admissionProject) take(role claim.Role) *stepClaimant {
	r.t.Helper()
	c := r.worker(role)
	prompt := c.take()
	if prompt.Message == "" || prompt.DeliveryID == "" {
		r.t.Fatalf("%s got no actual task handout: %+v", c.token, prompt)
	}
	r.trace.put("runtime-task", map[string]any{"claim": c.token, "delivery": prompt.DeliveryID, "task": prompt.Message})
	return c
}

func (r *admissionProject) finishStep(role claim.Role, word string, req api.HandoffCompleteRequest, next phase.Phase) {
	c := r.take(role)
	r.finish(c, word, req, next)
}

func (r *admissionProject) reviewStep(next phase.Phase) {
	c := r.take(claim.RoleReviewer)
	c.endTurn()
	r.approve(c, r.number)
	r.waitPhase(next)
}

// release asks the daemon, as c, to release issues, then waits until the daemon has applied each
// one's newest Dispatch event, the todo the release wrote (quiet), so a check made next reads the
// release without waiting for the start that the check is about.
func (r *admissionProject) release(c *stepClaimant, issues ...scratchIssue) {
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	code, body := r.d.request(http.MethodPost, "/legion/v1/waves/release", api.WaveReleaseRequest{GrantID: c.grant(), Issues: keys}, false)
	if code != http.StatusOK {
		r.t.Fatalf("release children %v: %d %s", keys, code, body)
	}
	r.board.quiet(keys...)
}

func (r *admissionProject) waitingForPerson(key string) {
	r.waitPhaseOf(key, phase.AwaitingPerson)
	if r.d.state().Issues[key].Slot != nil {
		r.t.Fatalf("person wait %s reserves capacity", key)
	}
}

func (r *admissionProject) pulse(issue scratchIssue, label string) {
	r.patch(issue.Key, map[string]any{"title": issue.Key + " " + label})
}

func admissionWait(t *testing.T, label string, f func() bool) {
	t.Helper()
	testwait.WithinPolling(t, 90*time.Second, 25*time.Millisecond, label, f)
}
