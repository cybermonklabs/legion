package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type capacityGrantBoard struct {
	mu      sync.Mutex
	keys    []string
	arrived chan struct{}
	answer  chan struct{}
	release func()
	client  *dispatch.HTTPClient
}

func newCapacityGrantBoard(t *testing.T, blocks bool) *capacityGrantBoard {
	t.Helper()
	b := &capacityGrantBoard{arrived: make(chan struct{}, 8), answer: make(chan struct{})}
	b.release = sync.OnceFunc(func() { close(b.answer) })
	if !blocks {
		b.release()
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key := req.Header.Get(dispatch.IdempotencyKeyHeader)
		b.mu.Lock()
		b.keys = append(b.keys, key)
		b.mu.Unlock()
		b.arrived <- struct{}{}
		<-b.answer
		issue := req.URL.Path[len("/api/v2/issues/"):]
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(dispatch.IdempotencyKeyHeader, key)
		fmt.Fprintf(w, `{"key":%q,"status":"in_progress","last_seq":2,"labels":["legion"],"admission_checked":true}`, issue)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(b.release)
	b.client = dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	return b
}

func (b *capacityGrantBoard) sent() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.keys)
}

// A provider capacity hold whose third refusal arrives while a checked Dispatch grant is on its way
// takes effect only after Dispatch answers that grant, and a grant that begins during the hold sends nothing.
func TestAProviderCapacityHoldTakesEffectOnlyAfterTheCheckedDispatchGrantInFlight(t *testing.T) {
	t.Parallel()
	at := time.Now()
	pacer := wakepace.NewPacer(wakepace.New(8, 1, nil), func() time.Time { return at }, func(time.Time, func()) {})
	w := &workflowRuntime{admission: admit.New(nil, nil, 1, "LEGION", quietLogger())}
	w.admission.UseCapacityAdmission(pacer.BeginAdmission)
	board := newCapacityGrantBoard(t, true)
	reservation := record.SlotReservation{Slot: record.Slot{Issue: "LEGION-1"}, ID: "grant-1", Revision: 1, LocalRevision: 2, MoveToActive: true}
	type grant struct {
		revision int64
		err      error
	}
	answered := make(chan grant, 1)
	go func() {
		revision, err := w.moveToActive(t.Context(), board.client, reservation)
		answered <- grant{revision, err}
	}()
	testwait.Receive(t, "the checked grant at Dispatch", board.arrived)
	for _, from := range []string{"first", "first", "second"} {
		pacer.ReportReceivedCapacityRefusal(wakepace.CapacityRefusal{Claim: from, Status: 429, At: at})
	}
	if hold := pacer.CapacityHold(); hold != nil {
		t.Fatalf("while the checked grant of %s waited for Dispatch's answer, the hold was in effect: %+v; want it to wait for the answer",
			reservation.Issue, hold)
	}
	board.release()
	if got := testwait.Receive(t, "the answer of the checked grant", answered); got.err != nil || got.revision != 2 {
		t.Fatalf("the checked grant in flight answered revision %d and error %v; want revision 2", got.revision, got.err)
	}
	testwait.Eventually(t, "the hold in effect after the grant's answer", func() bool { return pacer.CapacityHold() != nil })
	if revision, err := w.moveToActive(t.Context(), board.client, reservation); revision != 0 || !errors.Is(err, admit.ErrCapacityHoldsAdmission) ||
		len(board.sent()) != 1 {
		t.Fatalf("a grant during the hold answered revision %d and error %v, with the requests %v; want no request and the capacity hold's refusal",
			revision, err, board.sent())
	}
}

func reserveCapacityGrant(t *testing.T, r *busRig) record.SlotReservation {
	t.Helper()
	root := r.rootAt(r.key(1), phase.Admitted)
	root.Status, root.DispatchStatus = "todo", "todo"
	r.seedRoot(root)
	var reservation record.SlotReservation
	if err := store.TransactAdmission(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		reservation, err = r.records.ReserveAdmissionSlot(ctx, tx, root, record.Slot{Issue: root.Key, AdmittedAt: time.Now().UTC()}, 1, true)
		return err
	}); err != nil {
		t.Fatalf("reserve the admission slot of %s: %v", root.Key, err)
	}
	return reservation
}

func pauseCapacityGrantProject(t *testing.T, r *busRig, reason string) store.Pause {
	t.Helper()
	paused, _, err := r.st.Pause(t.Context(), store.PauseRequest{
		Project: r.cfg.Project, By: store.PauseActor{Kind: store.PauseByOperator}, At: time.Now().UTC(), Reason: reason,
		StopRow: func(_ store.Pause, stop store.PauseStopClaim) (store.PauseRow, error) {
			t.Fatalf("the pause found the live role %+v; the fixture has none", stop)
			return store.PauseRow{}, nil
		},
	})
	if err != nil {
		t.Fatalf("pause %s: %v", r.cfg.Project, err)
	}
	return paused
}

// A provider capacity hold that ends while the project is paused leaves a reserved slot's Dispatch
// grant unsent until the resume, and the resume sends it under the original reservation.
func TestAProviderCapacityHoldThatEndsDuringAPauseLeavesTheGrantUnsentUntilTheResume(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	reservation := reserveCapacityGrant(t, r)
	board := newCapacityGrantBoard(t, false)
	w := &workflowRuntime{pool: r.st.Pool(), records: r.records, dispatchProject: r.cfg.Project, taskIssues: &taskIssueQueue{},
		admission: admit.New(r.records, nil, 1, r.cfg.Project, quietLogger())}
	var held bool
	w.admission.UseCapacityAdmission(func() (func(), bool) {
		if held {
			return nil, false
		}
		return func() {}, true
	})
	w.admission.UseTaskGrantFence(func(ctx context.Context, row record.SlotReservation) (int64, error) {
		return w.taskGrantRevision(ctx, board.client, row)
	})
	held = true
	paused := pauseCapacityGrantProject(t, r, "hold the grant through a provider capacity hold")
	if _, err := w.readTaskGrantChecks(t.Context()); err != nil || len(board.sent()) != 0 {
		t.Fatalf("during the hold and the pause, Dispatch received %v (read error %v); want nothing", board.sent(), err)
	}
	held = false
	if _, err := w.readTaskGrantChecks(t.Context()); err != nil || len(board.sent()) != 0 {
		t.Fatalf("after the hold ended during the pause, Dispatch received %v (read error %v); want nothing until the resume", board.sent(), err)
	}
	endLegionPause(t, r.st.Pool(), paused.ID, time.Now().UTC())
	want := []string{"legion:admission:" + reservation.ID + ":v2"}
	if _, err := w.readTaskGrantChecks(t.Context()); err != nil || !slices.Equal(board.sent(), want) {
		t.Fatalf("after the resume, Dispatch received %v (read error %v); want %v, the original reservation once", board.sent(), err, want)
	}
}

// A pause that lands after the admission read the reserved slots, and before it sends their
// Dispatch grant, holds that grant until the resume, which sends it under the original reservation.
func TestAPauseAfterTheReservedSlotsWereReadHoldsTheCheckedDispatchGrant(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	reservation := reserveCapacityGrant(t, r)
	board := newCapacityGrantBoard(t, false)
	w := &workflowRuntime{pool: r.st.Pool(), records: r.records, dispatchProject: r.cfg.Project,
		admission: admit.New(r.records, nil, 1, r.cfg.Project, quietLogger())}
	paused := pauseCapacityGrantProject(t, r, "pause after the reserved slots were read")
	if revision, err := w.taskGrantRevision(t.Context(), board.client, reservation); revision != 0 || !errors.Is(err, admit.ErrPauseHoldsAdmission) ||
		len(board.sent()) != 0 {
		t.Fatalf("during the pause, the grant answered revision %d and error %v, with the requests %v; want no request and %v",
			revision, err, board.sent(), admit.ErrPauseHoldsAdmission)
	}
	endLegionPause(t, r.st.Pool(), paused.ID, time.Now().UTC())
	want := []string{"legion:admission:" + reservation.ID + ":v2"}
	if revision, err := w.taskGrantRevision(t.Context(), board.client, reservation); revision != 2 || err != nil || !slices.Equal(board.sent(), want) {
		t.Fatalf("after the resume, the grant answered revision %d and error %v, with the requests %v; want revision 2 and %v",
			revision, err, board.sent(), want)
	}
}

// The held admission count of a provider capacity hold leaves out a root that stops during the hold,
// shows nothing while the project is paused, and counts the root that still waits again after the resume.
func TestAProviderCapacityHoldCountsNoStoppedRootAndNothingDuringAPause(t *testing.T) {
	const interval = 7500 * time.Millisecond
	r := newPacingLive(t, time.Now().Add(-5*time.Minute).Truncate(time.Minute))
	r.cfg.AdmissionCap, r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 5, 8, 1
	r.cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
	r.o.githubAPI = admissionIssuesGitHub(t)
	keys := []string{r.key(1), r.key(2), r.key(3)}
	for _, key := range keys {
		r.board.show(key, "todo")
	}
	blocker := r.key(99)
	r.board.place(blocker, "in_progress", "", false)
	stopped, waiting := r.key(4), r.key(5)
	for _, key := range []string{stopped, waiting} {
		r.board.show(key, "todo")
		r.board.block(key, []string{blocker})
	}

	connect := providerCapacityLaunchers(t, r, keys)()
	testwait.Eventually(t, "five roots recorded, with three slots", r.d.stateMeets(func(s api.State) bool {
		_, first := s.Issues[stopped]
		_, second := s.Issues[waiting]
		return first && second && len(s.Admission.Active) == len(keys)
	}))
	for i := range keys {
		r.clock.advanceTo(r.origin.Add(time.Duration(i) * interval))
		testwait.Eventually(t, fmt.Sprintf("%d runtime starts", i+1), func() bool { return len(r.rt.launches()) == i+1 })
	}
	codes := [...]int{429, 529, 429}
	for i, launch := range r.rt.launches() {
		worker := connect(launch.claim, i)
		worker.start(1)
		r.clock.advanceTo(r.origin.Add(time.Duration(58+i) * time.Second))
		worker.end(1, codes[i])
	}
	if hold := readCapacityLiveHold(t, r); hold == nil || hold.HeldAdmissions != 0 {
		t.Fatalf("after three refusals from three claims, hold = %+v; want one that holds no admission while %s and %s wait on %s",
			hold, stopped, waiting, blocker)
	}
	unblockCapacityLiveIssues(t, r, blocker, []string{stopped, waiting})
	testwait.Eventually(t, "two eligible roots held back by provider capacity", func() bool {
		hold := readCapacityLiveHold(t, r)
		return hold != nil && hold.HeldAdmissions == 2
	})

	tick := func(name string) map[string]any {
		t.Helper()
		ticks := len(capacityLiveTickPasses(t, r))
		if result, err := r.apply(t.Context(), "controller", name, intake.ControllerTick{}); err != nil || result.Refusal != nil {
			t.Fatalf("controller tick %s: result %+v, error %v", name, result, err)
		}
		return testwait.Until(t, "the admission pass of the controller tick "+name, func() (map[string]any, bool) {
			passes := capacityLiveTickPasses(t, r)
			if len(passes) <= ticks {
				return nil, false
			}
			return passes[ticks], true
		})
	}
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		marked, err := record.NewStore().MarkStopped(ctx, tx, []string{stopped}, stopped)
		if err == nil && !slices.Equal(marked, []string{stopped}) {
			return fmt.Errorf("the stop marked %v, want %s", marked, stopped)
		}
		return err
	}); err != nil {
		t.Fatalf("stop %s: %v", stopped, err)
	}
	if pass := tick("tick-after-the-stop"); pass["capacityHeld"] != float64(1) {
		t.Fatalf("the pass after %s stopped = %v; want one admission held, %s alone", stopped, pass, waiting)
	}
	if hold := readCapacityLiveHold(t, r); hold == nil || hold.HeldAdmissions != 1 {
		t.Fatalf("after %s stopped, hold = %+v; want one held admission, %s alone", stopped, hold, waiting)
	}

	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause",
		api.OperatorPauseRequest{Reason: "provider capacity count proof"}, true); status != http.StatusOK {
		t.Fatalf("pause = %d %s", status, body)
	}
	if hold := readCapacityLiveHold(t, r); hold == nil || hold.HeldAdmissions != 0 {
		t.Fatalf("right after the pause, hold = %+v; want the hold with no held admission while the project is paused", hold)
	}
	if pass := tick("tick-during-the-pause"); pass["paused"] != true || pass["capacityHeld"] != float64(0) {
		t.Fatalf("the pass during the pause = %v; want a paused pass that holds no admission", pass)
	}
	if hold := readCapacityLiveHold(t, r); hold == nil || hold.HeldAdmissions != 0 {
		t.Fatalf("after a pass during the pause, hold = %+v; want the hold with no held admission", hold)
	}

	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true); status != http.StatusOK {
		t.Fatalf("resume = %d %s", status, body)
	}
	testwait.Eventually(t, "the root that still waits counted again after the resume", func() bool {
		hold := readCapacityLiveHold(t, r)
		return hold != nil && hold.HeldAdmissions == 1
	})
	if slots := capacityLiveSlots(t, r, []string{stopped, waiting}); len(slots) != 0 {
		t.Fatalf("the hold admitted %v; want neither %s nor %s", slots, stopped, waiting)
	}
}
