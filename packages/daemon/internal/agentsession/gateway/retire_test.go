package gateway

import (
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// These tests drive the three retirement methods against the real log: its overlap and claim
// checks, its taker rule and its grants are what answer, not a stand-in.

const retireExecutor = "local"

type retireRig struct {
	rig    *rig
	client *client
}

func newRetireRig(t *testing.T) *retireRig {
	t.Helper()
	r := newRig(t)
	g, err := New(r.ctx, r.log, Options{
		Agent: "default", Executor: retireExecutor, Version: "test", StdioActor: event.Person(testOwner),
		Logger: slog.New(slog.DiscardHandler), Retirements: r.log,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.g = g
	c := r.dialStdio()
	c.initialize()
	return &retireRig{rig: r, client: c}
}

func (r *retireRig) call(t *testing.T, method string, params, out any) error {
	t.Helper()
	raw, err := r.client.conn.CallExtension(r.client.ctx, method, params)
	if err != nil {
		return err
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatal(err)
		}
	}
	return nil
}

func (r *retireRig) retire(t *testing.T, dir string) (int64, error) {
	t.Helper()
	var result legionacp.RetireDirectoryResult
	err := r.call(t, legionacp.MethodRetireDirectory, legionacp.RetireDirectoryParams{Directory: dir}, &result)
	return result.RetirementID, err
}

func (r *retireRig) open(t *testing.T) []legionacp.Retirement {
	t.Helper()
	var result legionacp.RetirementsResult
	if err := r.call(t, legionacp.MethodRetirements, struct{}{}, &result); err != nil {
		t.Fatal(err)
	}
	return result.Retirements
}

func TestRetireDirectoryIsExclusiveAndOnlyItsTakerFinishesIt(t *testing.T) {
	t.Parallel()
	r := newRetireRig(t)
	const dir = "/srv/legion/issue-7"
	id, err := r.retire(t, dir)
	if err != nil || id == 0 {
		t.Fatalf("retire = %d, %v", id, err)
	}
	for _, overlapping := range []string{dir, dir + "/checkout", "/srv/legion"} {
		_, err := r.retire(t, overlapping)
		if err == nil {
			t.Fatalf("%s was retired while %d stands", overlapping, id)
		}
		if _, data := errorData(t, err); data.Code != "directory_retiring" {
			t.Fatalf("%s = %+v; want directory_retiring", overlapping, data)
		}
	}
	if other, err := r.retire(t, "/srv/other"); err != nil || other == id {
		t.Fatalf("a separate directory = %d, %v", other, err)
	}
	open := r.open(t)
	if len(open) != 2 {
		t.Fatalf("retirements = %+v; want two", open)
	}
	for _, got := range open {
		if got.Taker != event.Person(testOwner).String() || got.StartedAt == "" {
			t.Fatalf("retirement = %+v", got)
		}
	}
	// Another person may not finish it: the log refuses anyone but the taker.
	q := event.Person("q@example.com")
	other := newConn(r.rig.ctx, r.rig.g, nil, q)
	t.Cleanup(other.close)
	if _, err := other.finishRetire(r.rig.ctx, q, legionacp.FinishRetireParams{RetirementID: id, Removed: true}); err == nil {
		t.Fatal("another person finished a retirement it does not hold")
	}
	if err := r.call(t, legionacp.MethodFinishRetire, legionacp.FinishRetireParams{RetirementID: id, Removed: true}, nil); err != nil {
		t.Fatalf("the taker could not finish its own retirement: %v", err)
	}
	for _, got := range r.open(t) {
		if got.RetirementID == id {
			t.Fatalf("the finished retirement still stands: %+v", got)
		}
	}
	if again, err := r.retire(t, dir); err != nil || again == 0 || again == id {
		t.Fatalf("after finishing = %d, %v; want a new retirement", again, err)
	}
}

// A session working in an overlapping directory keeps it: the retirement is refused, naming the
// session, and the log refuses a session as a taker itself, whatever the gateway did.
func TestRetireDirectoryWaitsForTheClaimToGo(t *testing.T) {
	t.Parallel()
	r := newRetireRig(t)
	sid := r.client.newSession()
	head, err := r.rig.log.Head(r.rig.ctx, sid)
	if err != nil || head.Spec.Workspace == nil {
		t.Fatalf("the session's workspace = %+v, %v", head.Spec.Workspace, err)
	}
	claimed := head.Spec.Workspace.Dir
	_, err = r.retire(t, claimed+"/inside")
	if err == nil {
		t.Fatal("a claimed directory was retired")
	}
	if _, data := errorData(t, err); data.Code != legionacp.ErrForbidden || !strings.Contains(data.Detail, sid.String()) {
		t.Fatalf("claimed = %+v; want forbidden naming %s", data, sid)
	}
	if _, err := r.rig.log.RetireDirectory(r.rig.ctx, event.SessionActor(sid), retireExecutor, "/srv/elsewhere"); !errors.Is(err, sessionlog.ErrForbidden) {
		t.Fatalf("the log let a session retire a directory: %v", err)
	}
}

func TestRetireDirectoryRefusesAToolAndABadDirectory(t *testing.T) {
	t.Parallel()
	r := newRetireRig(t)
	sid := r.client.newSession()
	tool := event.SessionActor(sid)
	conn := newConn(r.rig.ctx, r.rig.g, nil, tool)
	t.Cleanup(conn.close)
	if _, err := conn.retireDirectory(r.rig.ctx, tool, legionacp.RetireDirectoryParams{Directory: "/srv/legion/issue-7"}); err == nil {
		t.Fatal("a tool retired a directory")
	}
	if _, err := conn.retirements(r.rig.ctx, tool); err == nil {
		t.Fatal("a tool listed the retirements")
	}
	if _, err := conn.finishRetire(r.rig.ctx, tool, legionacp.FinishRetireParams{RetirementID: 1}); err == nil {
		t.Fatal("a tool finished a retirement")
	}
	for _, dir := range []string{"", "srv/legion", "/srv/../etc", "/srv/legion/"} {
		if _, err := r.retire(t, dir); err == nil {
			t.Fatalf("%q was accepted as a directory", dir)
		}
	}
	if open := r.open(t); len(open) != 0 {
		t.Fatalf("refused requests took retirements: %+v", open)
	}
}
