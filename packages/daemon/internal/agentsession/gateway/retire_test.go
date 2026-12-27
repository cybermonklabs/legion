package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// fakeRetirements judges a retirement as the log does: one at a time for overlapping
// directories, refused while a session claims one, and ended only by its taker.
type fakeRetirements struct {
	mu       sync.Mutex
	next     int64
	open     map[int64]DirectoryRetirement
	claimed  map[string]uuid.UUID
	finished map[int64]bool
}

func newFakeRetirements() *fakeRetirements {
	return &fakeRetirements{open: map[int64]DirectoryRetirement{}, claimed: map[string]uuid.UUID{}, finished: map[int64]bool{}}
}

func overlaps(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func (f *fakeRetirements) RetireDirectory(_ context.Context, taker event.Actor, host, dir string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for claimed, sid := range f.claimed {
		if overlaps(claimed, dir) {
			return 0, fmt.Errorf("%w: session %s claims %s", sessionlog.ErrBusy, sid, claimed)
		}
	}
	for _, r := range f.open {
		if r.Host == host && overlaps(r.Directory, dir) {
			return 0, fmt.Errorf("%w: retirement %d holds %s", sessionlog.ErrDirectoryRetiring, r.ID, r.Directory)
		}
	}
	f.next++
	f.open[f.next] = DirectoryRetirement{ID: f.next, Host: host, Directory: dir, Taker: taker, StartedAt: time.Unix(1700000000, 0).UTC()}
	return f.next, nil
}

func (f *fakeRetirements) FinishRetire(_ context.Context, taker event.Actor, id int64, removed bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.open[id]
	if !ok {
		return fmt.Errorf("%w: no retirement %d stands", sessionlog.ErrForbidden, id)
	}
	if r.Taker != taker {
		return fmt.Errorf("%w: retirement %d is held by %s", sessionlog.ErrForbidden, id, r.Taker)
	}
	delete(f.open, id)
	f.finished[id] = removed
	return nil
}

func (f *fakeRetirements) OpenRetirements(_ context.Context, host string) ([]DirectoryRetirement, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var open []DirectoryRetirement
	for _, r := range f.open {
		if r.Host == host {
			open = append(open, r)
		}
	}
	return open, nil
}

type retireRig struct {
	rig  *rig
	log  *fakeRetirements
	host string
}

const retireExecutor = "local"

func newRetireRig(t *testing.T) *retireRig {
	t.Helper()
	retirements := newFakeRetirements()
	opts := Options{
		Agent: "default", Executor: retireExecutor, Version: "test", StdioActor: event.Person(testOwner),
		Retirements: retirements,
	}
	return &retireRig{rig: newRigWith(t, opts, sessionlog.Config{}, nil), log: retirements, host: retireExecutor}
}

func (r *retireRig) call(t *testing.T, c *client, method string, params any, out any) error {
	t.Helper()
	raw, err := c.conn.CallExtension(c.ctx, method, params)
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

func (r *retireRig) retire(t *testing.T, c *client, dir string) (int64, error) {
	t.Helper()
	var result legionacp.RetireDirectoryResult
	err := r.call(t, c, legionacp.MethodRetireDirectory, legionacp.RetireDirectoryParams{Directory: dir}, &result)
	return result.RetirementID, err
}

func TestRetireDirectoryIsExclusiveAndOnlyItsTakerFinishesIt(t *testing.T) {
	t.Parallel()
	r := newRetireRig(t)
	c := r.rig.dialStdio()
	c.initialize()
	id, err := r.retire(t, c, "/work/issue-7")
	if err != nil || id == 0 {
		t.Fatalf("retire = %d, %v", id, err)
	}
	// While it stands, an overlapping directory is refused, and so is the same one.
	for _, dir := range []string{"/work/issue-7", "/work/issue-7/checkout", "/work"} {
		if _, err := r.retire(t, c, dir); err == nil {
			t.Fatalf("%s was retired while %d stands", dir, id)
		} else if _, data := errorData(t, err); data.Code != "directory_retiring" {
			t.Fatalf("%s = %+v; want directory_retiring", dir, data)
		}
	}
	if other, err := r.retire(t, c, "/work/issue-8"); err != nil || other == id {
		t.Fatalf("a separate directory = %d, %v", other, err)
	}
	// Another caller may not finish it: the log refuses anyone but the taker.
	request := legionacp.FinishRetireParams{RetirementID: id, Removed: true}
	q := event.Person("q@example.com")
	other := newConn(r.rig.ctx, r.rig.g, nil, q)
	t.Cleanup(other.close)
	if _, err := other.finishRetire(r.rig.ctx, q, request); err == nil {
		t.Fatal("another person finished a retirement it does not hold")
	}
	if err := r.call(t, c, legionacp.MethodFinishRetire, legionacp.FinishRetireParams{RetirementID: id + 99, Removed: true}, nil); err == nil {
		t.Fatal("a retirement that does not stand was finished")
	}
	if err := r.call(t, c, legionacp.MethodFinishRetire, request, nil); err != nil {
		t.Fatalf("the taker could not finish its own retirement: %v", err)
	}
	r.log.mu.Lock()
	removed, finished := r.log.finished[id]
	r.log.mu.Unlock()
	if !finished || !removed {
		t.Fatalf("finish recorded %v, %v; want removed", removed, finished)
	}
	// Once finished, the directory may be retired again.
	if again, err := r.retire(t, c, "/work/issue-7"); err != nil || again == 0 {
		t.Fatalf("after finishing = %d, %v", again, err)
	}
}

func TestRetirementsListsWhatStandsWithItsTaker(t *testing.T) {
	t.Parallel()
	r := newRetireRig(t)
	c := r.rig.dialStdio()
	c.initialize()
	id, err := r.retire(t, c, "/work/issue-7")
	if err != nil {
		t.Fatal(err)
	}
	var open legionacp.RetirementsResult
	if err := r.call(t, c, legionacp.MethodRetirements, struct{}{}, &open); err != nil {
		t.Fatal(err)
	}
	if len(open.Retirements) != 1 {
		t.Fatalf("retirements = %+v; want one", open.Retirements)
	}
	got := open.Retirements[0]
	if got.RetirementID != id || got.Directory != "/work/issue-7" || got.Taker != event.Person(testOwner).String() || got.StartedAt == "" {
		t.Fatalf("retirement = %+v", got)
	}
}

func TestRetireDirectoryRefusesAToolAndABadDirectory(t *testing.T) {
	t.Parallel()
	r := newRetireRig(t)
	c := r.rig.dialStdio()
	c.initialize()
	sid := c.newSession()
	tool := event.SessionActor(sid)
	conn := newConn(r.rig.ctx, r.rig.g, nil, tool)
	t.Cleanup(conn.close)
	if _, err := conn.retireDirectory(r.rig.ctx, tool, legionacp.RetireDirectoryParams{Directory: "/work/issue-7"}); err == nil {
		t.Fatal("a tool retired a directory")
	}
	if _, err := conn.retirements(r.rig.ctx, tool); err == nil {
		t.Fatal("a tool listed the retirements")
	}
	if _, err := conn.finishRetire(r.rig.ctx, tool, legionacp.FinishRetireParams{RetirementID: 1}); err == nil {
		t.Fatal("a tool finished a retirement")
	}
	for _, dir := range []string{"", "work/issue-7", "/work/../etc", "/work/issue-7/"} {
		if _, err := r.retire(t, c, dir); err == nil {
			t.Fatalf("%q was accepted as a directory", dir)
		}
	}
	r.log.mu.Lock()
	open := len(r.log.open)
	r.log.mu.Unlock()
	if open != 0 {
		t.Fatalf("refused requests took %d retirements", open)
	}
}

// A session claiming an overlapping directory refuses the retirement, naming the claimant.
func TestRetireDirectoryWaitsForTheClaimToGo(t *testing.T) {
	t.Parallel()
	r := newRetireRig(t)
	c := r.rig.dialStdio()
	c.initialize()
	claimant := uuid.New()
	r.log.mu.Lock()
	r.log.claimed["/work/issue-7"] = claimant
	r.log.mu.Unlock()
	_, err := r.retire(t, c, "/work/issue-7/checkout")
	if err == nil {
		t.Fatal("a claimed directory was retired")
	}
	if _, data := errorData(t, err); data.Code != legionacp.ErrForbidden || !strings.Contains(data.Detail, claimant.String()) {
		t.Fatalf("claimed = %+v; want forbidden naming %s", data, claimant)
	}
	r.log.mu.Lock()
	delete(r.log.claimed, "/work/issue-7")
	r.log.mu.Unlock()
	if id, err := r.retire(t, c, "/work/issue-7/checkout"); err != nil || id == 0 {
		t.Fatalf("after the claim went = %d, %v", id, err)
	}
}
