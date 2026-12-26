package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type unansweredStart struct{ *releaseRecord }

func (unansweredStart) StartProjectRelease(ctx context.Context, _ string, _ func() time.Time, _ time.Duration) (store.ProjectRelease, []store.ProjectReleaseClaim, error) {
	<-ctx.Done()
	return store.ProjectRelease{}, nil, ctx.Err()
}

func TestAProjectReleaseStartTheStoreDoesNotAnswerGivesUpAtItsOwnDeadline(t *testing.T) {
	t.Parallel()
	mark := &projectRelease{}
	r := &projectReleaser{ctx: context.Background(), project: "legion", mark: mark, store: unansweredStart{&releaseRecord{}},
		pods: &releasePods{}, defaultBound: time.Minute, now: time.Now, log: quietLogger()}
	request, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	began := time.Now()
	_, started, err := r.Start(request, 10*time.Second, false)
	took := time.Since(began)
	if !errors.Is(err, context.DeadlineExceeded) || started {
		t.Fatalf("Start whose store never answered = started %v, %v; want the deadline's error", started, err)
	}
	if took < projectReleaseStartFloor || took > 30*time.Second || request.Err() != nil {
		t.Fatalf("Start whose store never answered answered after %s, the request %v; want at least %s, the start's deadline for a bound of 10s, and well before the request's minute ended",
			took, request.Err(), projectReleaseStartFloor)
	}
	if mark.held() {
		t.Fatal("the start that answered an error left the mark held, which holds every start of the project until the next boot")
	}
}

func TestProjectReleasePostAnswersTheEpisodeWhoseCommitWasUnknown(t *testing.T) {
	t.Parallel()
	st := outboxTreeStore(t, isolatedOutboxPool(t))
	faulted, fault := faultedStoreOf(t, st)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	mark := &projectRelease{}
	pods := &releasePods{}
	releaser := testReleaser(t.Context(), mark, faulted, sup, pods)
	handler := api.NewServer("127.0.0.1", 8437, api.Options{
		Supervisor: sup, BootTokens: api.NewBootTokens(st), Project: "legion", DispatchProject: "LEGION",
		OperatorToken: testOperatorToken, Controller: st, Trees: st, Releaser: rt, Pool: st.Pool(), Record: record.NewStore(),
		Log: quietLogger(), ProjectRelease: releaser,
	}).Handler
	post := func(bound string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, api.ProjectReleaseRoute,
			strings.NewReader(`{"bound":"`+bound+`"}`))
		req.Header.Set("Authorization", "Bearer "+testOperatorToken)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, req)
		return answer
	}
	finished := func(id int64) bool {
		episode, found, err := st.ReadProjectRelease(t.Context(), "legion")
		return err == nil && found && episode.ID == id && !episode.FinishedAt.IsZero()
	}
	inventoryReads := func() int {
		pods.mu.Lock()
		defer pods.mu.Unlock()
		return pods.storeLists
	}

	first := post("1m")
	var previous api.ProjectReleaseResponse
	if err := json.Unmarshal(first.Body.Bytes(), &previous); first.Code != http.StatusAccepted || err != nil || previous.ID == 0 {
		t.Fatalf("initial POST = %d %s (decode error %v), want an accepted episode", first.Code, first.Body, err)
	}
	testwait.Eventually(t, "the initial episode to finish", func() bool { return finished(previous.ID) })
	runner := &outbox{pool: st.Pool(), project: "legion", dispatchProject: "LEGION", release: mark,
		records: record.NewStore(), log: quietLogger(), runs: func(record.OutboxLane) bool { return false }}
	if err := runner.reconcileRelease(t.Context(), &record.ReleaseCompleted{Project: "legion", Episode: previous.ID}); err != nil {
		t.Fatalf("reconcile the initial episode's completion: %v", err)
	}
	before := inventoryReads()
	if mark.held() || before == 0 {
		t.Fatalf("initial episode %d: hold=%t, inventory reads=%d; want a finished run with its hold cleared", previous.ID, mark.held(), before)
	}

	cut := fault.Cut("insert into project_releases", testdb.CutAfterCommitRefusing)
	lost := post("15s")
	testdb.Met(t, cut)
	if lost.Code != http.StatusInternalServerError || !strings.Contains(lost.Body.String(), pg.ErrCommitOutcomeUnknown.Error()) {
		t.Fatalf("POST for the second episode = %d %s, want an unknown commit outcome", lost.Code, lost.Body)
	}
	if !mark.held() {
		t.Error("the uncertain commit cleared the start hold")
	}
	active, found, err := st.ReadProjectRelease(t.Context(), "legion")
	if err != nil || !found || !active.Runs() || active.ID <= previous.ID {
		t.Fatalf("stored release = %+v, %t, %v; want a committed active episode after %d", active, found, err, previous.ID)
	}
	fault.Refuse(false)
	repeat := post("10m")
	if repeat.Code != http.StatusOK {
		t.Fatalf("retry POST = %d %s, want 200 with the active episode", repeat.Code, repeat.Body)
	}
	var view api.ProjectReleaseResponse
	if err := json.Unmarshal(repeat.Body.Bytes(), &view); err != nil || view.ID != active.ID || !view.BoundAt.Equal(active.BoundAt) {
		t.Fatalf("retry POST = %+v, %v; want episode %d with its original bound %s", view, err, active.ID, active.BoundAt)
	}
	if !testwait.Holds(testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll, func() bool {
		return inventoryReads() > before && finished(active.ID)
	}) {
		t.Fatalf("retry POST answered 200 for episode %d, but it did not run to completion; pod inventory reads before retry=%d, after=%d",
			active.ID, before, inventoryReads())
	}
	t.Logf("retry POST answered 200 for episode %d and it ran to completion; pod inventory reads before retry=%d, after=%d",
		active.ID, before, inventoryReads())
}
