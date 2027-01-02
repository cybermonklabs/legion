//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestThePinnedBuildAndTheCandidateRecoverEveryStartCloseAndAdmissionLive runs the pinned earlier
// build as its own process and then the candidate over the same store, Dispatch and issues. Each
// build admits a root, admits a root once its prerequisite closes and applies a verified child
// close. The earlier build's admission write is withheld once and lands from its own second send.
// The candidate loses an eligibility update and a child close update and recovers both from what
// Dispatch shows now, admits a dependent once its producer's planned work merged while the producer
// stays open, follows a prerequisite-only edit, answers a lost admission reply with the grant of
// the original request, and takes a fresh decision after a refusal. Nothing reaches the controller.
func TestThePinnedBuildAndTheCandidateRecoverEveryStartCloseAndAdmissionLive(t *testing.T) {
	pinnedBuildOf(t)
	fixtureenv.Live(t)
	r := newLegacyRig(t)
	earlier := startPinnedBuild(t, r.cfg, legacyRepository)
	r.on, r.build = earlier.daemon, "the pinned build"
	r.openStore()

	root := r.issue("Root the pinned build admits", "")
	first := r.issue("Child the pinned build closes", root)
	second := r.issue("Child the candidate closes", root)
	for _, child := range []string{first, second} {
		setDispatchStatus(t, r.board.base, child, "backlog")
		r.plan(child, legacyCheck("check"))
	}
	r.plan(root, legacyChild("first", first), legacyChild("second", second))

	t.Run("the pinned build sends its withheld admission write again under its key", func(t *testing.T) {
		r.front.lose(root, withheldWrite)
		setDispatchStatus(t, r.board.base, root, "todo")
		if !r.within(40*time.Second, func() bool { return r.status(root) == "in_progress" }) {
			t.Fatalf("the pinned build left %s at %s after its admission write was withheld; its writes were %+v",
				root, r.status(root), r.front.writesOf(root))
		}
		r.requireOneGrantUnderOneKey(t, root, withheldWrite)
		r.requireOneArchitectStart(t, root)
	})

	t.Run("the pinned build admits a root once its prerequisite closes", func(t *testing.T) {
		r.admitsOnceItsPrerequisiteCloses(t, "pinned")
	})

	t.Run("the pinned build applies a verified child close once", func(t *testing.T) {
		r.requestVerifiedClose(t, first)
		if !r.within(30*time.Second, func() bool { return r.shows(first, "done") }) {
			t.Fatalf("the pinned build shows %s as %+v after Dispatch closed it verified", first, r.state().Issues[first])
		}
		r.requireClosedOnceWithNoWorker(t, first)
	})

	earlier.stop()
	candidate, _ := earlier.replaceWithCandidate(r.overrides())
	r.on, r.build = candidate, "the candidate"

	t.Run("the candidate admits from current Dispatch facts after losing the eligibility update", func(t *testing.T) {
		prerequisite := r.outsider("Prerequisite whose close update is lost")
		dependent := r.issue("Root waiting on a prerequisite whose close update is lost", "", prerequisite)
		setDispatchStatus(t, r.board.base, dependent, "todo")
		r.requireBlockedBy(t, dependent, prerequisite)
		r.drops.hold(prerequisite, dependent)
		setDispatchStatus(t, r.board.base, prerequisite, "done")
		r.requireDropped(t, prerequisite)
		r.drops.release()
		r.tick()
		if !r.within(30*time.Second, func() bool { return r.status(dependent) == "in_progress" }) {
			t.Fatalf("the candidate did not admit %s from current Dispatch facts after losing its eligibility update; Dispatch shows %s and the candidate %+v",
				dependent, r.status(dependent), r.state().Issues[dependent])
		}
		r.requireOneGrantUnderOneKey(t, dependent, 0)
		r.requireOneArchitectStart(t, dependent)
	})

	t.Run("the candidate closes the child once from current Dispatch facts after losing its close update", func(t *testing.T) {
		r.drops.hold(second)
		r.requestVerifiedClose(t, second)
		r.requireDropped(t, second)
		r.drops.release()
		r.tick()
		if !r.within(30*time.Second, func() bool { return r.shows(second, "done") }) {
			t.Fatalf("the candidate left child %s at %+v after losing its verified close update", second, r.state().Issues[second])
		}
		r.requireClosedOnceWithNoWorker(t, second)
	})

	t.Run("the candidate admits a root once its prerequisite closes", func(t *testing.T) {
		r.admitsOnceItsPrerequisiteCloses(t, "candidate")
	})

	t.Run("a protected delivery releases the dependent before its producer closes", func(t *testing.T) {
		r.enablePlannedBlockerDelivery()
		producer := r.issue("Producer whose planned work merges", "")
		r.plan(producer, dispatch.WorkflowTask{ID: "work", Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(true)})
		setDispatchStatus(t, r.board.base, producer, "todo")
		if !r.within(30*time.Second, func() bool { return r.status(producer) == "in_progress" }) {
			t.Fatalf("the candidate did not admit the producer %s: Dispatch shows %s", producer, r.status(producer))
		}
		dependent := r.issue("Dependent of the producer", "", producer)
		r.plan(dependent, dispatch.WorkflowTask{ID: "planner", Role: "planner", Type: "planning", Agent: "planner", Needs: []string{}, Merges: new(false)})
		setDispatchStatus(t, r.board.base, dependent, "todo")
		r.requireBlockedBy(t, dependent, producer)
		work := typedPlanSlot(t, readTypedPlan(t, r.client, producer), "work")
		r.recordProtectedMerge(producer, work.Key)
		if !r.within(30*time.Second, func() bool { return r.status(dependent) == "in_progress" }) {
			view := readTypedPlan(t, r.client, dependent)
			t.Fatalf("the candidate did not admit %s once all planned work of %s merged: Dispatch shows %s with admission %+v",
				dependent, producer, r.status(dependent), view.Admission)
		}
		if status := r.status(producer); status == "done" {
			t.Fatalf("the producer %s is %s, want it open while its dependent %s starts", producer, status, dependent)
		}
		r.requireOneGrantUnderOneKey(t, dependent, 0)
		r.requireOneArchitectStart(t, dependent)
		var inputs []dispatch.WorkflowDependencyInput
		if !r.within(20*time.Second, func() bool {
			inputs = typedPlanSlot(t, readTypedPlan(t, r.client, dependent), "planner").DependencyInputs
			return slices.ContainsFunc(inputs, func(input dispatch.WorkflowDependencyInput) bool { return input.Issue == producer })
		}) {
			t.Fatalf("the planner of %s holds the inputs %+v, want the protected delivery of %s", dependent, inputs, producer)
		}
		for _, input := range inputs {
			if input.Issue == producer && input.Evidence == "" {
				t.Fatalf("the planner of %s takes %s as an input with no delivery evidence: %+v", dependent, producer, input)
			}
		}
		t.Logf("the planner of %s takes the inputs %+v while %s is %s", dependent, inputs, producer, r.status(producer))
	})

	t.Run("a prerequisite-only edit changes current eligibility", func(t *testing.T) {
		before, after := r.outsider("Prerequisite named first"), r.outsider("Prerequisite named second")
		edited := r.issue("Root whose prerequisites change", "", before)
		setDispatchStatus(t, r.board.base, edited, "todo")
		r.requireBlockedBy(t, edited, before)
		r.editPrerequisites(t, edited, before, after)
		r.requireBlockedBy(t, edited, before, after)
		r.drops.hold(edited)
		r.editPrerequisites(t, edited)
		r.requireDropped(t, edited)
		r.drops.release()
		r.tick()
		if !r.within(30*time.Second, func() bool { return r.status(edited) == "in_progress" }) {
			t.Fatalf("the candidate did not admit %s after its prerequisites were removed: Dispatch shows %s, the candidate %+v, blocked %+v",
				edited, r.status(edited), r.state().Issues[edited], r.state().Admission.Blocked)
		}
		if moved := r.statusWriters(edited); !slices.Equal(moved, []string{"person:todo", "daemon:in_progress"}) {
			t.Fatalf("the status of %s moved by %v, want the person's todo and the daemon's admission alone", edited, moved)
		}
		r.requireOneGrantUnderOneKey(t, edited, 0)
		r.requireOneArchitectStart(t, edited)
	})

	t.Run("a lost admission reply is answered by the grant of the original request", func(t *testing.T) {
		lost := r.issue("Root whose admission answer is lost", "")
		r.front.lose(lost, lostAnswer)
		setDispatchStatus(t, r.board.base, lost, "todo")
		if !r.within(30*time.Second, func() bool { return r.status(lost) == "in_progress" }) {
			t.Fatalf("the candidate did not admit %s after the answer to its admission write was lost: %+v", lost, r.front.writesOf(lost))
		}
		r.requireOneGrantUnderOneKey(t, lost, lostAnswer)
		r.requireOneArchitectStart(t, lost)
	})

	t.Run("a refused admission needs a fresh decision", func(t *testing.T) {
		gate := r.outsider("Prerequisite that opens again")
		refused := r.issue("Root refused on a prerequisite that opened again", "", gate)
		setDispatchStatus(t, r.board.base, refused, "todo")
		r.requireBlockedBy(t, refused, gate)
		r.front.beforeWrite(refused, func() error { return r.setStatusQuietly(gate, "todo") })
		setDispatchStatus(t, r.board.base, gate, "done")
		var refusal legacyWrite
		if !r.within(30*time.Second, func() bool {
			for _, write := range r.front.writesOf(refused) {
				if write.Status != http.StatusOK && write.Lost == 0 {
					refusal = write
					return true
				}
			}
			return r.status(refused) == "in_progress"
		}) {
			t.Fatalf("the candidate sent no admission write for %s after %s closed: %+v", refused, gate, r.front.writesOf(refused))
		}
		if status, grants := r.status(refused), r.grants(refused); status != "todo" || len(grants) != 0 || refusal.Key == "" {
			t.Fatalf("Dispatch granted %s on its old prerequisite result: it shows %s with the grants %v after the writes %+v",
				refused, status, grants, r.front.writesOf(refused))
		}
		reservation := strings.TrimSuffix(strings.TrimPrefix(refusal.Key, "legion:admission:"), ":v2")
		if !r.within(15*time.Second, func() bool { return !r.holdsReservation(reservation) }) {
			t.Fatalf("the candidate still holds reservation %s of %s after Dispatch refused it", reservation, refused)
		}
		r.requireNotSentAgain(t, refused, refusal.Key)
		setDispatchStatus(t, r.board.base, gate, "done")
		var sent struct {
			ExpectedSeq int64 `json:"expected_seq"`
		}
		if err := json.Unmarshal([]byte(refusal.Body), &sent); err != nil || sent.ExpectedSeq == 0 {
			t.Fatalf("the refused write of %s names no expected sequence: %s (%v)", refused, refusal.Body, err)
		}
		revision, err := r.direct.CheckIssueAdmission(t.Context(), refused, sent.ExpectedSeq, reservation, true)
		if err != nil || revision != 0 {
			t.Fatalf("the refused request of %s sent again under %s answered revision %d (%v), want its refusal once more", refused, refusal.Key, revision, err)
		}
		if !r.within(30*time.Second, func() bool { return r.status(refused) == "in_progress" }) {
			t.Fatalf("the candidate made no fresh decision for %s after %s closed again: Dispatch shows %s after the writes %+v",
				refused, gate, r.status(refused), r.front.writesOf(refused))
		}
		r.requireNotSentAgain(t, refused, refusal.Key)
		var fresh []string
		for _, write := range r.front.writesOf(refused) {
			if write.Status == http.StatusOK {
				fresh = append(fresh, write.Key)
			}
		}
		if len(fresh) != 1 || fresh[0] == refusal.Key {
			t.Fatalf("the candidate was granted %s under the keys %v, want one fresh key other than the refused %s", refused, fresh, refusal.Key)
		}
		if grants := r.grants(refused); len(grants) != 1 {
			t.Fatalf("Dispatch granted %s %d times (%v), want the one fresh decision", refused, len(grants), grants)
		}
		r.requireOneArchitectStart(t, refused)
	})

	t.Run("nothing is relayed through the controller", func(t *testing.T) {
		if relayed := r.controllerNotices(); len(relayed) != 0 {
			t.Fatalf("the builds queued the controller notices %v about the issues of this story, want none", relayed)
		}
	})
}

const legacyRepository = "acme/widgets"

type legacyLoss int

const (
	withheldWrite legacyLoss = iota + 1
	lostAnswer
)

type legacyWrite struct {
	Issue     string
	Key       string
	Body      string
	Status    int
	Replayed  bool
	Lost      legacyLoss
	BeforeErr string
}

type legacyFront struct {
	t       *testing.T
	server  *httptest.Server
	forward atomic.Pointer[httputil.ReverseProxy]
	mu      sync.Mutex
	writes  []legacyWrite
	losses  map[string]legacyLoss
	before  map[string]func() error
}

func newLegacyFront(t *testing.T) *legacyFront {
	t.Helper()
	f := &legacyFront{t: t, losses: map[string]legacyLoss{}, before: map[string]func() error{}}
	f.server = httptest.NewServer(f)
	t.Cleanup(f.server.Close)
	return f
}

func (f *legacyFront) target(base string) {
	to, err := url.Parse(base)
	if err != nil {
		f.t.Fatalf("parse the scratch Dispatch address %s: %v", base, err)
	}
	f.forward.Store(httputil.NewSingleHostReverseProxy(to))
}

func (f *legacyFront) lose(issue string, loss legacyLoss) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.losses[issue] = loss
}

func (f *legacyFront) beforeWrite(issue string, run func() error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.before[issue] = run
}

func (f *legacyFront) writesOf(issue string) []legacyWrite {
	f.mu.Lock()
	defer f.mu.Unlock()
	var of []legacyWrite
	for _, write := range f.writes {
		if write.Issue == issue {
			of = append(of, write)
		}
	}
	return of
}

func (f *legacyFront) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	forward := f.forward.Load()
	key := r.Header.Get(dispatch.IdempotencyKeyHeader)
	issue, ofIssue := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
	if r.Method != http.MethodPatch || !ofIssue || strings.Contains(issue, "/") || !strings.HasPrefix(key, "legion:admission:") {
		forward.ServeHTTP(w, r)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	f.mu.Lock()
	write := legacyWrite{Issue: issue, Key: key, Body: string(body), Lost: f.losses[issue]}
	delete(f.losses, issue)
	before := f.before[issue]
	delete(f.before, issue)
	f.mu.Unlock()
	if write.Lost == withheldWrite {
		write.Status = http.StatusServiceUnavailable
		f.record(write)
		http.Error(w, `{"error":{"code":"UNAVAILABLE","message":"the write was withheld before Dispatch"}}`, http.StatusServiceUnavailable)
		return
	}
	if before != nil {
		if err := before(); err != nil {
			write.BeforeErr = err.Error()
		}
	}
	answer := httptest.NewRecorder()
	forward.ServeHTTP(answer, r)
	write.Status = answer.Code
	write.Replayed = strings.TrimSpace(answer.Header().Get(dispatch.IdempotencyReplayedHeader)) == "?1"
	f.record(write)
	if write.Lost == lostAnswer {
		http.Error(w, `{"error":{"code":"UNAVAILABLE","message":"the answer was lost after Dispatch"}}`, http.StatusBadGateway)
		return
	}
	for name, values := range answer.Header() {
		w.Header()[name] = values
	}
	w.WriteHeader(answer.Code)
	_, _ = w.Write(answer.Body.Bytes())
}

func (f *legacyFront) record(write legacyWrite) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, write)
}

type legacyDrops struct {
	mu      sync.Mutex
	held    map[string]bool
	dropped map[string]int
}

func (d *legacyDrops) hold(keys ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, key := range keys {
		d.held[key] = true
	}
}

func (d *legacyDrops) release() {
	d.mu.Lock()
	defer d.mu.Unlock()
	clear(d.held)
}

func (d *legacyDrops) drop(fact intake.Fact) bool {
	issue, ok := fact.(intake.DispatchIssue)
	if !ok {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.held[issue.Key] {
		return false
	}
	d.dropped[issue.Key]++
	return true
}

func (d *legacyDrops) count(key string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dropped[key]
}

type legacyRig struct {
	t       *testing.T
	board   *scratchDispatch
	front   *legacyFront
	cfg     config.Config
	client  *dispatch.HTTPClient
	direct  *dispatch.HTTPClient
	pool    *store.Pool
	on      *daemon
	build   string
	project string
	drops   *legacyDrops
	ticks   chan time.Time
	issues  []string
	pulls   int
}

func newLegacyRig(t *testing.T) *legacyRig {
	t.Helper()
	front := newLegacyFront(t)
	nats := testnats.InProcessURL(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		natsURL: nats, github: blockersGitHubWithDelivery(t, true),
		env: append(slices.Clone(createsStaged), "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s"),
		addressed: func(base string) []string {
			return []string{"DISPATCH_PROOF_ORIGINS=" + base + "," + front.server.URL}
		},
	})
	front.target(board.base)
	cfg := workflowConfig(t, nats)
	cfg.PostgresDSN = testdb.PlainDatabase(t, "legion_legacy_replacements")
	cfg.DispatchURL = front.server.URL
	cfg.AdmissionCap = 16
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": cfg.Project, "name": "Legacy replacements " + cfg.Project}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository", map[string]string{"repo": legacyRepository}, nil)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	direct := cfg
	direct.DispatchURL = board.base
	r := &legacyRig{t: t, board: board, front: front, cfg: cfg, project: project,
		client: typedPlanDispatchClient(t, cfg), direct: typedPlanDispatchClient(t, direct),
		drops: &legacyDrops{held: map[string]bool{}, dropped: map[string]int{}}, ticks: make(chan time.Time, 8)}
	t.Cleanup(func() {
		if t.Failed() {
			r.front.mu.Lock()
			t.Logf("the admission writes that passed the front: %+v", r.front.writes)
			r.front.mu.Unlock()
		}
	})
	return r
}

func (r *legacyRig) openStore() {
	r.t.Helper()
	st, err := testpg.OpenStore(r.t.Context(), r.cfg.PostgresDSN)
	if err != nil {
		r.t.Fatalf("open the store the builds share: %v", err)
	}
	r.t.Cleanup(st.Close)
	r.pool = testpg.ForProject(st.Pool()).(*store.Pool)
}

func (r *legacyRig) overrides() overrides {
	return overrides{dropConsumedEvent: r.drops.drop, controllerTicks: r.ticks}
}

func (r *legacyRig) tick() {
	r.ticks <- time.Now()
}

func (r *legacyRig) issue(title, parent string, waits ...string) string {
	r.t.Helper()
	key := createBlockersIssue(r.t, r.board.base, r.cfg.Project, title, parent, waits)
	r.issues = append(r.issues, key)
	return key
}

func (r *legacyRig) outsider(title string) string {
	r.t.Helper()
	key := createUnhandedIssue(r.t, r.board.base, r.cfg.Project, title)
	setDispatchStatus(r.t, r.board.base, key, "todo")
	r.issues = append(r.issues, key)
	return key
}

func (r *legacyRig) plan(issue string, tasks ...dispatch.WorkflowTask) {
	r.t.Helper()
	if _, err := r.client.PutTaskPlan(r.t.Context(), issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil {
		r.t.Fatalf("select the plan of %s: %v", issue, err)
	}
}

func legacyChild(id, child string) dispatch.WorkflowTask {
	return dispatch.WorkflowTask{ID: id, Type: "implementation", Role: "implementer", ChildIssue: child, Needs: []string{}, Merges: new(false)}
}

func legacyCheck(id string) dispatch.WorkflowTask {
	return dispatch.WorkflowTask{ID: id, Type: "testing", Role: "tester", Agent: "tester", Needs: []string{}, Merges: new(false)}
}

func (r *legacyRig) within(bound time.Duration, holds func() bool) bool {
	return testwait.Holds(bound, 50*time.Millisecond, holds)
}

func (r *legacyRig) status(key string) string {
	r.t.Helper()
	var read struct {
		Status string `json:"status"`
	}
	dispatchCall(r.t, r.board.base, http.MethodGet, "/api/v1/issues/"+key, nil, &read)
	return read.Status
}

func (r *legacyRig) setStatusQuietly(key, status string) error {
	encoded, err := json.Marshal(map[string]any{"status": status})
	if err != nil {
		return err
	}
	request, err := http.NewRequest(http.MethodPatch, r.board.base+"/api/v1/issues/"+key, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "smoke")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("move %s to %s = %s: %s", key, status, response.Status, answer)
	}
	return nil
}

func (r *legacyRig) editPrerequisites(t *testing.T, key string, waits ...string) {
	t.Helper()
	var edited struct {
		Status    string   `json:"status"`
		BlockedBy []string `json:"blocked_by"`
	}
	dispatchCall(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"blocked_by": append([]string{}, waits...)}, &edited)
	if edited.Status != "todo" || !slices.Equal(slices.Sorted(slices.Values(edited.BlockedBy)), slices.Sorted(slices.Values(waits))) {
		t.Fatalf("Dispatch answered the prerequisite edit of %s with status %s and prerequisites %v, want todo and %v", key, edited.Status, edited.BlockedBy, waits)
	}
}

func (r *legacyRig) state() api.State {
	return r.on.state()
}

func (r *legacyRig) shows(key, status string) bool {
	state, answered := r.on.readState()
	return answered && state.Issues[key].Status == status
}

func (r *legacyRig) requireBlockedBy(t *testing.T, key string, waits ...string) {
	t.Helper()
	want := slices.Sorted(slices.Values(waits))
	var shown []string
	if !r.within(30*time.Second, func() bool {
		state, answered := r.on.readState()
		if !answered {
			return false
		}
		shown = slices.Sorted(slices.Values(blockedBy(state, key)))
		return slices.Equal(shown, want)
	}) {
		t.Fatalf("%s names %s blocked by %v, want %v", r.build, key, shown, want)
	}
	if status, grants := r.status(key), r.grants(key); status != "todo" || len(grants) != 0 {
		t.Fatalf("%s is %s with the grants %v while it waits on %v", key, status, grants, want)
	}
}

func (r *legacyRig) requireDropped(t *testing.T, key string) {
	t.Helper()
	if !r.within(20*time.Second, func() bool { return r.drops.count(key) > 0 }) {
		t.Fatalf("%s consumed no update of %s to lose", r.build, key)
	}
}

func (r *legacyRig) admitsOnceItsPrerequisiteCloses(t *testing.T, of string) {
	t.Helper()
	prerequisite := r.outsider("Prerequisite outside Legion that the " + of + " build waits on")
	dependent := r.issue("Root the "+of+" build admits once its prerequisite closes", "", prerequisite)
	setDispatchStatus(t, r.board.base, dependent, "todo")
	r.requireBlockedBy(t, dependent, prerequisite)
	setDispatchStatus(t, r.board.base, prerequisite, "done")
	if !r.within(30*time.Second, func() bool { return r.status(dependent) == "in_progress" }) {
		t.Fatalf("%s did not admit %s once %s closed: Dispatch shows %s", r.build, dependent, prerequisite, r.status(dependent))
	}
	r.requireOneGrantUnderOneKey(t, dependent, 0)
	r.requireOneArchitectStart(t, dependent)
}

func (r *legacyRig) requireOneGrantUnderOneKey(t *testing.T, key string, loss legacyLoss) {
	t.Helper()
	writes := r.front.writesOf(key)
	var landed []legacyWrite
	for _, write := range writes {
		if write.Status == http.StatusOK {
			landed = append(landed, write)
		}
		if write.Key != writes[0].Key || write.Body != writes[0].Body {
			t.Fatalf("%s sent the admission of %s as %+v, then as %+v: want every send to be the original request", r.build, key, writes[0], write)
		}
	}
	switch loss {
	case withheldWrite:
		if len(writes) < 2 || writes[0].Lost != withheldWrite || len(landed) != 1 || landed[0].Replayed {
			t.Fatalf("%s sent the admission of %s as %+v, want the withheld write and then one send that Dispatch granted", r.build, key, writes)
		}
	case lostAnswer:
		if len(writes) != 2 || writes[0].Lost != lostAnswer || writes[0].Status != http.StatusOK || !writes[1].Replayed || writes[1].Status != http.StatusOK {
			t.Fatalf("%s sent the admission of %s as %+v, want the write whose answer was lost and then its replay", r.build, key, writes)
		}
	default:
		if len(writes) != 1 || len(landed) != 1 {
			t.Fatalf("%s sent the admission of %s as %+v, want one granted write", r.build, key, writes)
		}
	}
	if grants := r.grants(key); len(grants) != 1 || grants[0] != "daemon" {
		t.Fatalf("Dispatch moved %s into progress by %v, want one grant to the daemon", key, grants)
	}
}

func (r *legacyRig) requireOneArchitectStart(t *testing.T, key string) {
	t.Helper()
	token, err := claim.NewToken(r.project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	var starts []api.OperatorClaim
	if !r.within(20*time.Second, func() bool {
		starts = starts[:0]
		for _, held := range r.on.claims() {
			if held.Token == token {
				starts = append(starts, held)
			}
		}
		return len(starts) == 1 && starts[0].Locator != nil
	}) {
		t.Fatalf("%s holds the architect claims %+v of %s, want one started architect", r.build, starts, key)
	}
	if starts[0].Generation != 1 {
		t.Fatalf("%s started the architect of %s at generation %d, want its first start", r.build, key, starts[0].Generation)
	}
}

func (r *legacyRig) requestVerifiedClose(t *testing.T, key string) {
	t.Helper()
	check := typedPlanSlot(t, readTypedPlan(t, r.client, key), "check")
	r.recordProtectedMerge(key, check.Key)
	var closed dispatch.CloseRecord
	if !r.within(20*time.Second, func() bool {
		before := readTypedPlan(t, r.client, key)
		var err error
		closed, err = r.client.RequestClose(t.Context(), key, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: before.Revision})
		var refusal *dispatch.Error
		if err != nil && (!errors.As(err, &refusal) || refusal.Code != dispatch.CloseRevisionStale) {
			t.Fatalf("request the verified close of %s: %v", key, err)
		}
		return err == nil
	}) || closed.Outcome != "closed" {
		t.Fatalf("Dispatch answered the verified close of %s with %+v", key, closed)
	}
	if state, err := r.client.ReadCloseState(t.Context(), key); err != nil || state.State != "closed" || state.Disposition != "verified" {
		t.Fatalf("Dispatch shows the close of %s as %+v (%v), want verified", key, state, err)
	}
}

func (r *legacyRig) requireClosedOnceWithNoWorker(t *testing.T, key string) {
	t.Helper()
	if closes := r.closes(key); closes != 1 {
		t.Fatalf("Dispatch closed %s %d times, want once", key, closes)
	}
	if got := readIssue(t, r.pool, key); got == nil || got.Phase != phase.Done || got.Status != "done" {
		t.Fatalf("the store holds %s as %+v, want it done", key, got)
	}
	for _, held := range r.on.claims() {
		if held.Issue == key {
			t.Fatalf("%s holds the claim %+v on the closed child %s, want no worker", r.build, held, key)
		}
	}
	if grants := r.grants(key); len(grants) != 0 {
		t.Fatalf("Dispatch moved the child %s into progress by %v, want no start", key, grants)
	}
}

func (r *legacyRig) requireNotSentAgain(t *testing.T, key, refused string) {
	t.Helper()
	var sends int
	for _, write := range r.front.writesOf(key) {
		if write.Key == refused {
			sends++
		}
	}
	if sends != 1 {
		t.Fatalf("the candidate sent its refused admission of %s under %s %d times, want once", key, refused, sends)
	}
}

func (r *legacyRig) dispatchDatabase(read func(conn *pgx.Conn) error) {
	r.t.Helper()
	conn, err := pgx.Connect(r.t.Context(), r.board.database)
	if err != nil {
		r.t.Fatalf("open the scratch Dispatch database: %v", err)
	}
	defer conn.Close(r.t.Context())
	if err := read(conn); err != nil {
		r.t.Fatalf("read the scratch Dispatch database: %v", err)
	}
}

func (r *legacyRig) grants(key string) []string {
	r.t.Helper()
	var actors []string
	r.dispatchDatabase(func(conn *pgx.Conn) error {
		rows, err := conn.Query(r.t.Context(), `select case when actor->>'kind' = 'session' and actor->>'id' = $2 then 'daemon'
			else coalesce(actor->>'kind', '') || ':' || coalesce(actor->>'id', '') end
			from events where issue_key = $1 and type = 'issue.updated' and payload->'changed' ? 'status'
			and payload->>'status' = 'in_progress' order by seq`, key, dispatch.DaemonSession(key))
		if err != nil {
			return err
		}
		actors, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return actors
}

func (r *legacyRig) statusWriters(key string) []string {
	r.t.Helper()
	var moves []string
	r.dispatchDatabase(func(conn *pgx.Conn) error {
		rows, err := conn.Query(r.t.Context(), `select case when actor->>'kind' = 'session' and actor->>'id' = $2 then 'daemon'
			when actor->>'kind' = 'user' then 'person' else coalesce(actor->>'kind', '') end || ':' || (payload->>'status')
			from events where issue_key = $1 and type = 'issue.updated' and payload->'changed' ? 'status' order by seq`, key, dispatch.DaemonSession(key))
		if err != nil {
			return err
		}
		moves, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return moves
}

func (r *legacyRig) closes(key string) int {
	r.t.Helper()
	var closes int
	r.dispatchDatabase(func(conn *pgx.Conn) error {
		return conn.QueryRow(r.t.Context(), `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, key).Scan(&closes)
	})
	return closes
}

func (r *legacyRig) enablePlannedBlockerDelivery() {
	r.t.Helper()
	r.dispatchDatabase(func(conn *pgx.Conn) error {
		_, err := conn.Exec(r.t.Context(), `create or replace function issue_planned_blocker_delivery_enabled() returns boolean
			language sql immutable parallel safe as $$ select true $$`)
		return err
	})
}

func (r *legacyRig) recordProtectedMerge(issue, taskKey string) {
	r.t.Helper()
	r.pulls++
	number := 100 + r.pulls
	pullID := 2000 + number
	head, merge := fmt.Sprintf("%040x", number), fmt.Sprintf("%040x", pullID)
	r.dispatchDatabase(func(conn *pgx.Conn) error {
		return pgx.BeginFunc(r.t.Context(), conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(r.t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now()) on conflict (repo) do update set base_sha = excluded.base_sha, read_at = now()`,
				legacyRepository, merge); err != nil {
				return fmt.Errorf("record the default branch of %s: %w", legacyRepository, err)
			}
			branch := claim.IssueBranch(issue)
			if _, err := tx.Exec(r.t.Context(), `insert into pull_request_heads
				(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, merge_commit_sha, merged_at,
				attribution_complete, verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
				pull_repository_id, pull_request_id, verified_repository_pull_repository_id, verified_repository_pull_request_id)
				values ($1, $2, $3, $4, 'main', 'merged', $5, now(), now(), $6, now(), true, $1, $3, now(), 1, $7, 1, $7)`,
				legacyRepository, number, head, branch, issue, merge, pullID); err != nil {
				return fmt.Errorf("record the merge of %s: %w", issue, err)
			}
			if _, err := tx.Exec(r.t.Context(), `insert into workflow_task_pull_requests
				(repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
				values ($1, $2, $3, $4, $5, 1, $6)`, legacyRepository, number, issue, taskKey, branch, pullID); err != nil {
				return fmt.Errorf("bind the merge of %s to task %s: %w", issue, taskKey, err)
			}
			return nil
		})
	})
}

func (r *legacyRig) holdsReservation(id string) bool {
	r.t.Helper()
	var held bool
	if err := r.pool.QueryRow(r.t.Context(), `select exists (select 1 from admission_slot_reservations where id::text = $1)`, id).Scan(&held); err != nil {
		r.t.Fatalf("read the reservation %s: %v", id, err)
	}
	return held
}

func (r *legacyRig) controllerNotices() []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select issue || ':' || coalesce(payload->>'kind', '') from outbox
		where kind = 'controller_notice' and issue = any($1) order by id`, r.issues)
	if err != nil {
		r.t.Fatalf("read the controller notices: %v", err)
	}
	notices, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the controller notices: %v", err)
	}
	return notices
}
