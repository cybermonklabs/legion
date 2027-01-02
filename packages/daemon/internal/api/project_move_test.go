package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// movingRelease is a release that can move: StartMove records its bound.
type movingRelease struct {
	fakeProjectRelease
	moves []time.Duration
}

func (m *movingRelease) StartMove(ctx context.Context, bound time.Duration) (ProjectReleaseResponse, bool, error) {
	m.moves = append(m.moves, bound)
	return m.Start(ctx, bound, false)
}

type fakeProjectMove struct {
	view ProjectMoveResponse
	err  error
}

func (f fakeProjectMove) ReadMove(context.Context) (ProjectMoveResponse, error) { return f.view, f.err }

func projectMoveHarness(t *testing.T, release ProjectRelease, move ProjectMove) *harness {
	t.Helper()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		ProjectRelease: release, ProjectMove: move,
	}).Handler
	return h
}

// A release with move starts through StartMove with its bound; a dry run with move, and a release
// without it, start as before. A daemon whose release cannot move refuses a release with move and
// starts nothing.
func TestAReleaseWithMoveStartsTheMoveAndADaemonThatCannotMoveRefusesIt(t *testing.T) {
	t.Parallel()
	release := &movingRelease{}
	h := projectMoveHarness(t, release, nil)
	if recorder := h.operator(http.MethodPost, ProjectReleaseRoute, ProjectReleaseRequest{DryRun: true, Move: true}); recorder.Code != http.StatusOK {
		t.Fatalf("a dry run with move = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if len(release.moves) != 0 || release.dryRuns != 1 {
		t.Fatalf("a dry run with move ran %v moves and %d dry runs, want a dry run alone", release.moves, release.dryRuns)
	}
	if recorder := h.operator(http.MethodPost, ProjectReleaseRoute, ProjectReleaseRequest{Bound: "45m", Move: true}); recorder.Code != http.StatusAccepted {
		t.Fatalf("a release with move = %d, want 202; body %s", recorder.Code, recorder.Body)
	}
	if len(release.moves) != 1 || release.moves[0] != 45*time.Minute {
		t.Fatalf("the move was started %v, want once with 45m", release.moves)
	}

	plain := &fakeProjectRelease{}
	refused := projectMoveHarness(t, plain, nil).operator(http.MethodPost, ProjectReleaseRoute, ProjectReleaseRequest{Move: true})
	wantRefusal(t, refused, http.StatusConflict, ErrProjectReleaseCannotMove.Error()+"; nothing changed")
	if len(plain.starts) != 0 {
		t.Fatalf("a daemon that cannot move started %v releases, want none", plain.starts)
	}
}

// The read of the project's move answers the daemon's reading as it is, and a daemon that reads no
// move refuses with 409.
func TestTheMoveReadAnswersTheReadingAndADaemonWithNoMoveRefuses(t *testing.T) {
	t.Parallel()
	want := ProjectMoveResponse{
		Records: []ProjectMoveRecord{{ProjectMoveSandbox: ProjectMoveSandbox{Name: "legion-infra-12", UID: "uid-12", Kind: "issue", Issue: "INFRA-12"},
			Phase: "deleted", Outcome: "rescued", Record: json.RawMessage(`{"Phase":"deleted"}`)}},
		Listed:  []ProjectMoveSandbox{{Name: "legion-infra-controller", UID: "uid-c", Kind: "controller"}},
		Faults:  []string{},
		Depends: []string{"the old cluster still lists the controller Sandbox legion-infra-controller"},
	}
	recorder := projectMoveHarness(t, &fakeProjectRelease{}, fakeProjectMove{view: want}).operator(http.MethodGet, ProjectMoveRoute, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the move read = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var got ProjectMoveResponse
	decodeInto(t, recorder, &got)
	if len(got.Records) != 1 || got.Records[0].Outcome != "rescued" || got.Records[0].Name != "legion-infra-12" ||
		len(got.Listed) != 1 || len(got.Depends) != 1 || string(got.Records[0].Record) != `{"Phase":"deleted"}` {
		t.Fatalf("the move read answered %+v, want %+v", got, want)
	}
	wantRefusal(t, projectMoveHarness(t, &fakeProjectRelease{}, fakeProjectMove{err: ErrNoProjectMove}).operator(http.MethodGet, ProjectMoveRoute, nil),
		http.StatusConflict, ErrNoProjectMove.Error())
	wantRefusal(t, projectMoveHarness(t, &fakeProjectRelease{}, nil).operator(http.MethodGet, ProjectMoveRoute, nil),
		http.StatusConflict, ErrNoProjectMove.Error())
}
