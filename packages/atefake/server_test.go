package atefake

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const giveUp = 10 * time.Second

func eventually(holds func() bool) bool {
	expired := time.NewTimer(giveUp)
	defer expired.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for !holds() {
		select {
		case <-expired.C:
			return holds()
		case <-tick.C:
		}
	}
	return true
}

var readProcessFile = os.ReadFile

func frozen(t *testing.T, pid int) bool {
	t.Helper()
	if runtime.GOOS != "linux" {
		state := processState(t, pid)
		return state == 'T' || state == 't'
	}
	stat, err := readProcessFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return false
	}
	must(t, err)
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 || end+2 >= len(stat) {
		t.Fatalf("unreadable stat of process %d: %q", pid, stat)
	}
	switch stat[end+2] {
	case 'T', 't':
		return true
	case 'Z', 'X':
		return false
	}
	membership, err := readProcessFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return false
	}
	must(t, err)
	for line := range strings.SplitSeq(string(membership), "\n") {
		if group, ok := strings.CutPrefix(line, "0::"); ok {
			events, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", group, "cgroup.events"))
			return err == nil && slices.Contains(strings.Split(string(events), "\n"), "frozen 1")
		}
	}
	return false
}

func processState(t *testing.T, pid int) byte {
	t.Helper()
	out, err := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
	state := bytes.TrimSpace(out)
	var exit *exec.ExitError
	if len(state) == 0 && errors.As(err, &exit) {
		return 0
	}
	must(t, err)
	if len(state) == 0 {
		t.Fatalf("ps printed no state for process %d", pid)
	}
	return state[0]
}

func exited(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func waitCallReturned(t *testing.T, s *Server, ref *ateapi.ObjectRef) {
	t.Helper()
	if !eventually(func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.actorLeases[refID(ref)] == nil
	}) {
		t.Fatal("the canceled call did not return on the server")
	}
}

func controlBudget(s *Server) func() {
	expired := make(chan time.Time)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.budgetTimer = func(time.Duration) <-chan time.Time { return expired }
	return func() { close(expired) }
}

func waitShutdown(t *testing.T, s *Server) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		s.drains.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(giveUp):
		t.Fatal("worker shutdown did not finish")
	}
}

func fixture(t *testing.T, cfg Config, dial ...grpc.DialOption) (*Server, ateapi.ControlClient) {
	t.Helper()
	cfg.StateDir = t.TempDir()
	if cfg.Templates == nil {
		cfg.Templates = map[string]Template{"test": {Command: []string{"sleep", "60"}}}
	}
	s, err := New(cfg)
	must(t, err)
	t.Cleanup(func() { must(t, s.Close()) })
	return s, ateapi.NewControlClient(serve(t, s, dial...))
}

func serve(t *testing.T, s *Server, dial ...grpc.DialOption) *grpc.ClientConn {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	g := grpc.NewServer()
	s.Register(g)
	go func() { _ = g.Serve(l) }()
	t.Cleanup(g.Stop)
	conn, err := grpc.NewClient(l.Addr().String(), append([]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}, dial...)...)
	must(t, err)
	t.Cleanup(func() { must(t, conn.Close()) })
	return conn
}

func selectorOf(labels map[string]string) *ateapi.Selector {
	if len(labels) == 0 {
		return nil
	}
	return &ateapi.Selector{MatchLabels: labels}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func code(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func statusMessage(t *testing.T, err error, wantCode codes.Code, wantMessage string) {
	t.Helper()
	st := status.Convert(err)
	if st.Code() != wantCode || st.Message() != wantMessage {
		t.Fatalf("got %v, want %s: %q", err, wantCode, wantMessage)
	}
}

func actor(t *testing.T, c ateapi.ControlClient, selector map[string]string) (*ateapi.ObjectRef, string) {
	t.Helper()
	ref := &ateapi.ObjectRef{Atespace: "test", Name: "counter"}
	a, err := c.CreateActor(t.Context(), &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
		Metadata:       &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: ref.Name},
		ActorTemplate:  &ateapi.ObjectRef{Atespace: "test", Name: "test"},
		WorkerSelector: selectorOf(selector),
	}})
	must(t, err)
	return ref, a.GetMetadata().GetUid()
}

func readActor(t *testing.T, c ateapi.ControlClient, ref *ateapi.ObjectRef) *ateapi.Actor {
	t.Helper()
	a, err := c.GetActor(t.Context(), &ateapi.GetActorRequest{Actor: ref})
	must(t, err)
	return a
}

func resume(ctx context.Context, c ateapi.ControlClient, ref *ateapi.ObjectRef, uid string) (*ateapi.ResumeActorResponse, error) {
	return c.ResumeActor(ctx, &ateapi.ResumeActorRequest{Actor: ref, Options: &ateapi.ResumeActorRequest_Options{Uid: uid}})
}

func suspend(ctx context.Context, c ateapi.ControlClient, ref *ateapi.ObjectRef, uid string) (*ateapi.SuspendActorResponse, error) {
	return c.SuspendActor(ctx, &ateapi.SuspendActorRequest{Actor: ref, Options: &ateapi.SuspendOptions{Uid: uid, Mode: ateapi.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS}})
}

func TestUIDGuards(t *testing.T) {
	s, _ := fixture(t, Config{})
	conn := serve(t, s)
	c := ateapi.NewControlClient(conn)
	ref, old := actor(t, c, nil)
	_, err := c.DeleteActor(t.Context(), &ateapi.DeleteActorRequest{Actor: ref, Options: &ateapi.DeleteOptions{Uid: old}})
	must(t, err)
	_, uid := actor(t, c, nil)
	if uid == old || uid == "" {
		t.Fatalf("UID after recreation = %q; old = %q", uid, old)
	}
	for _, row := range []struct {
		name string
		call func(string) error
	}{
		{"resume", func(uid string) error { _, err := resume(t.Context(), c, ref, uid); return err }},
		{"suspend", func(uid string) error { _, err := suspend(t.Context(), c, ref, uid); return err }},
		{"revert", func(uid string) error {
			_, err := c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref, Options: &ateapi.RevertActorRequest_Options{Uid: uid}})
			return err
		}},
		{"delete", func(uid string) error {
			_, err := c.DeleteActor(t.Context(), &ateapi.DeleteActorRequest{Actor: ref, Options: &ateapi.DeleteOptions{Uid: uid}})
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) { code(t, row.call(old), codes.Aborted) })
	}
	for name, crash := range map[string]func() (*ateapi.Actor, error){
		"crash":        func() (*ateapi.Actor, error) { return s.Crash(ref, old) },
		"remote crash": func() (*ateapi.Actor, error) { return CrashRemote(t.Context(), conn, ref, old) },
	} {
		t.Run(name, func(t *testing.T) {
			_, err := crash()
			code(t, err, codes.Aborted)
		})
	}
	_, err = resume(t.Context(), c, ref, uid)
	must(t, err)
}

// CreateOptions.request_id, as the fork keeps it: a create that repeats the request ID of the
// create that made the actor returns that actor, a create with another ID or none is ALREADY_EXISTS,
// an ID that is no UUID is INVALID_ARGUMENT, and once the actor is deleted the same ID creates a
// new one. The control is the create with another ID.
func TestCreateActorRequestID(t *testing.T) {
	_, c := fixture(t, Config{})
	const id = "0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10"
	template := "test"
	create := func(requestID string) (*ateapi.Actor, error) {
		req := &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
			Metadata:      &ateapi.ResourceMetadata{Atespace: "test", Name: "counter"},
			ActorTemplate: &ateapi.ObjectRef{Atespace: "test", Name: template},
		}}
		if requestID != "" {
			req.Options = &ateapi.CreateOptions{RequestId: requestID}
		}
		return c.CreateActor(t.Context(), req)
	}
	first, err := create(id)
	must(t, err)
	again, err := create(id)
	must(t, err)
	if again.GetMetadata().GetUid() != first.GetMetadata().GetUid() {
		t.Fatalf("the repeated create returned UID %q, want the first create's %q", again.GetMetadata().GetUid(), first.GetMetadata().GetUid())
	}
	// As the fork: the request ID is read before the template, so a repeat finds its actor whatever template it names.
	template = "no-such-template"
	again, err = create(id)
	must(t, err)
	if again.GetMetadata().GetUid() != first.GetMetadata().GetUid() {
		t.Fatalf("the repeated create that names another template returned UID %q, want the first create's %q",
			again.GetMetadata().GetUid(), first.GetMetadata().GetUid())
	}
	template = "test"
	_, err = create("9d1e2f3a-5b6c-4d7e-8f90-a1b2c3d4e5f6")
	code(t, err, codes.AlreadyExists)
	_, err = create("")
	code(t, err, codes.AlreadyExists)
	_, err = create("not-a-uuid")
	code(t, err, codes.InvalidArgument)
	ref := &ateapi.ObjectRef{Atespace: "test", Name: "counter"}
	_, err = c.DeleteActor(t.Context(), &ateapi.DeleteActorRequest{Actor: ref, Options: &ateapi.DeleteOptions{Uid: first.GetMetadata().GetUid()}})
	must(t, err)
	next, err := create(id)
	must(t, err)
	if uid := next.GetMetadata().GetUid(); uid == "" || uid == first.GetMetadata().GetUid() {
		t.Fatalf("the create after the delete returned UID %q, want a new actor (the deleted one was %q)", uid, first.GetMetadata().GetUid())
	}
}

func TestWorkerSelectors(t *testing.T) {
	s, c := fixture(t, Config{Templates: map[string]Template{"test": {Command: []string{"sleep", "60"}, WorkerSelector: map[string]string{"class": "vm"}}}, Workers: map[string]map[string]string{"slot": {"class": "vm", "pool": "old"}}})
	ref, uid := actor(t, c, map[string]string{"pool": "ready"})
	_, err := resume(t.Context(), c, ref, uid)
	code(t, err, codes.ResourceExhausted)
	if state := readActor(t, c, ref).GetStatus().GetState(); state != ateapi.ActorState_ACTOR_STATE_SUSPENDED {
		t.Fatal(state)
	}
	must(t, s.SetWorkerLabels("slot", map[string]string{"class": "gvisor", "pool": "ready"}))
	_, err = resume(t.Context(), c, ref, uid)
	code(t, err, codes.ResourceExhausted)
	must(t, s.SetWorkerLabels("slot", map[string]string{"class": "vm", "pool": "ready"}))
	r, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	if worker := r.GetActor().GetStatus().GetWorkerAssignment().GetWorker().GetName(); worker != "slot" {
		t.Fatal(worker)
	}
}

func TestRevertUnreachableAssignedWorker(t *testing.T) {
	s, c := fixture(t, Config{})
	ref, uid := actor(t, c, nil)
	_, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	_, err = suspend(t.Context(), c, ref, uid)
	must(t, err)
	before, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	worker := before.GetActor().GetStatus().GetWorkerAssignment().GetWorker()
	must(t, s.SetNodeError(worker.GetName(), status.Error(codes.Unavailable, "worker stopped answering")))
	_, err = c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
	code(t, err, codes.Unavailable)
	a := readActor(t, c, ref).GetStatus()
	if a.GetWorkerAssignment().GetWorker().GetName() != worker.GetName() || a.GetAssignedNode() == "" {
		t.Fatalf("revert detached the actor: %s", a)
	}
}

func TestWarmResumeKeepsMemory(t *testing.T) {
	s, c := fixture(t, Config{Templates: map[string]Template{"test": {Command: []string{"sh", "-c", `sh -c 'm=0; while :; do m=$((m+1)); printf "%s %s\n" "$$" "$m" >> "$ATEFAKE_VOLUME/child"; sleep 0.02; done' & n=0; while :; do n=$((n+1)); printf '%s %s\n' "$$" "$n" >> "$ATEFAKE_VOLUME/counter"; sleep 0.02; done`}}}})
	ref, uid := actor(t, c, nil)
	_, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	paths, err := s.Paths(ref)
	must(t, err)
	counter, child := filepath.Join(paths.Volume, "counter"), filepath.Join(paths.Volume, "child")
	pid, _ := waitCounter(t, counter, 3)
	childPID, _ := waitCounter(t, child, 3)
	if childPID == pid {
		t.Fatalf("descendant shares PID 1's process ID %d", pid)
	}
	_, err = suspend(t.Context(), c, ref, uid)
	must(t, err)
	_, frozenAt := waitCounter(t, counter, 3)
	_, childFrozenAt := waitCounter(t, child, 3)
	for _, p := range []int{pid, childPID} {
		if !frozen(t, p) {
			t.Fatalf("process %d is not frozen after suspend", p)
		}
	}
	_, err = resume(t.Context(), c, ref, uid)
	must(t, err)
	after, value := waitCounter(t, counter, frozenAt+1)
	if after != pid || value < frozenAt+1 {
		t.Fatalf("lost memory: pid/value %d/%d -> %d/%d", pid, frozenAt, after, value)
	}
	if after, _ := waitCounter(t, child, childFrozenAt+1); after != childPID {
		t.Fatalf("descendant process changed across resume: %d -> %d", childPID, after)
	}
}

func waitCounter(t *testing.T, path string, minimum int) (int, int) {
	t.Helper()
	var pid, n int
	if !eventually(func() bool {
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		fields, _ := fmt.Sscanf(lines[len(lines)-1], "%d %d", &pid, &n)
		return fields == 2 && n >= minimum
	}) {
		t.Fatalf("counter %s never reached %d", path, minimum)
	}
	return pid, n
}

func TestCanceledTransitionCanBeRetried(t *testing.T) {
	for _, method := range []string{"ResumeActor", "SuspendActor"} {
		t.Run(method, func(t *testing.T) {
			s, c := fixture(t, Config{})
			ref, uid := actor(t, c, nil)
			call := func(ctx context.Context) error { _, err := resume(ctx, c, ref, uid); return err }
			held, final := ateapi.ActorState_ACTOR_STATE_RESUMING, ateapi.ActorState_ACTOR_STATE_RUNNING
			if method == "SuspendActor" {
				must(t, call(t.Context()))
				call = func(ctx context.Context) error { _, err := suspend(ctx, c, ref, uid); return err }
				held, final = ateapi.ActorState_ACTOR_STATE_SUSPENDING, ateapi.ActorState_ACTOR_STATE_SUSPENDED
			}
			gate := s.Hold(method)
			defer gate.Release()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- call(ctx) }()
			select {
			case <-gate.Entered():
			case <-time.After(3 * time.Second):
				t.Fatal("call did not reach gate")
			}
			cancel()
			code(t, <-done, codes.Canceled)
			waitCallReturned(t, s, ref)
			if got := readActor(t, c, ref).GetStatus().GetState(); got != held {
				t.Fatalf("canceled %s left %s, want %s", method, got, held)
			}
			must(t, call(t.Context()))
			if got := readActor(t, c, ref).GetStatus().GetState(); got != final {
				t.Fatalf("retry left %s, want %s", got, final)
			}
		})
	}
}

func TestRetriedResumeChecksItsAssignment(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*Server, ateapi.ControlClient) error
	}{
		{"draining", func(_ *Server, c ateapi.ControlClient) error {
			_, err := c.DrainWorker(t.Context(), &ateapi.DrainWorkerRequest{Worker: &ateapi.ObjectRef{Name: "a"}})
			return err
		}},
		{"ineligible", func(s *Server, _ ateapi.ControlClient) error {
			return s.SetWorkerLabels("a", map[string]string{"pool": "other"})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ready := map[string]string{"pool": "ready"}
			s, c := fixture(t, Config{Workers: map[string]map[string]string{"a": ready, "b": ready}})
			ref, uid := actor(t, c, ready)
			gate := s.Hold("ResumeActor")
			defer gate.Release()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := resume(ctx, c, ref, uid); done <- err }()
			select {
			case <-gate.Entered():
			case <-time.After(3 * time.Second):
				t.Fatal("resume did not reach gate")
			}
			cancel()
			code(t, <-done, codes.Canceled)
			waitCallReturned(t, s, ref)
			if st := readActor(t, c, ref).GetStatus(); st.GetState() != resuming || st.GetWorkerAssignment().GetWorker().GetName() != "a" {
				t.Fatalf("canceled resume left no assignment to a: %s", st)
			}
			must(t, row.change(s, c))
			_, err := resume(t.Context(), c, ref, uid)
			code(t, err, codes.Aborted)
			if st := readActor(t, c, ref).GetStatus(); st.GetState() != crashed || st.GetCrash() == nil || st.GetWorkerAssignment() != nil {
				t.Fatalf("retried resume did not crash the actor off its assignment: %s", st)
			}
		})
	}
}

func TestHeldLifecycleRefusesSecondCaller(t *testing.T) {
	s, c := fixture(t, Config{})
	ref, uid := actor(t, c, nil)
	gate := s.Hold("ResumeActor")
	defer gate.Release()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := resume(ctx, c, ref, uid); done <- err }()
	select {
	case <-gate.Entered():
	case <-ctx.Done():
		t.Fatal("resume did not reach the gate")
	}
	_, err := resume(ctx, c, ref, uid)
	code(t, err, codes.Aborted)
	if state := readActor(t, c, ref).GetStatus().GetState(); state != resuming {
		t.Fatalf("second call changed held state: %s", state)
	}
	gate.Release()
	must(t, <-done)
}

func TestLostSuspendReplyLeavesCommittedSnapshot(t *testing.T) {
	s, c := fixture(t, Config{})
	ref, uid := actor(t, c, nil)
	_, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	s.FailNext("SuspendActor", codes.Internal)
	_, err = suspend(t.Context(), c, ref, uid)
	code(t, err, codes.Internal)
	if state := readActor(t, c, ref).GetStatus().GetState(); state != ateapi.ActorState_ACTOR_STATE_RUNNING {
		t.Fatal(state)
	}
	s.LoseReplyAfterCommit("SuspendActor")
	_, err = suspend(t.Context(), c, ref, uid)
	code(t, err, codes.Unavailable)
	st := readActor(t, c, ref).GetStatus()
	if st.GetState() != ateapi.ActorState_ACTOR_STATE_SUSPENDED || len(st.GetSnapshots()) != 1 {
		t.Fatalf("suspend did not commit: %s", st)
	}
	again, err := suspend(t.Context(), c, ref, uid)
	must(t, err)
	if got := again.GetActor().GetStatus().GetLastAssignedGeneration(); got != 1 {
		t.Fatalf("retry created snapshot generation %d", got)
	}
}

func TestSlowFreezeEndsAtProcessTimeout(t *testing.T) {
	s, c := fixture(t, Config{})
	ref, uid := actor(t, c, nil)
	_, err := resume(t.Context(), c, ref, uid)
	must(t, err)

	s.mu.Lock()
	proc := s.actors[refID(ref)].proc
	group, timeout := proc.group, proc.timeout
	proc.group, proc.timeout = "", 0
	s.mu.Unlock()
	_, err = suspend(t.Context(), c, ref, uid)
	s.mu.Lock()
	proc.group, proc.timeout = group, timeout
	s.mu.Unlock()

	if !errors.Is(err, ErrFreezeTimeout) {
		t.Fatalf("suspend with an expired process deadline: got %v, want %v", err, ErrFreezeTimeout)
	}
	if st := readActor(t, c, ref).GetStatus(); st.GetState() != suspending || len(st.GetSnapshots()) != 0 {
		t.Fatalf("expired suspend left %s, want SUSPENDING without a snapshot", st)
	}
	retried, err := suspend(t.Context(), c, ref, uid)
	must(t, err)
	if st := retried.GetActor().GetStatus(); st.GetState() != suspended || len(st.GetSnapshots()) != 1 {
		t.Fatalf("retried suspend left %s, want SUSPENDED with one snapshot", st)
	}
}

func TestPolicySingleton(t *testing.T) {
	_, c := fixture(t, Config{})
	ref, _ := actor(t, c, nil)
	policy := &ateapi.EgressPolicy{Metadata: &ateapi.ResourceMetadata{Atespace: "test", Name: "other"}}
	create := &ateapi.CreateActorEgressPolicyRequest{Actor: ref, EgressPolicy: policy}
	_, err := c.CreateActorEgressPolicy(t.Context(), create)
	code(t, err, codes.InvalidArgument)
	policy.Metadata.Name = "default"
	saved, err := c.CreateActorEgressPolicy(t.Context(), create)
	must(t, err)
	uid := saved.GetMetadata().GetUid()
	if uid == "" {
		t.Fatalf("created policy has no UID: %s", saved)
	}
	_, err = c.CreateActorEgressPolicy(t.Context(), create)
	code(t, err, codes.AlreadyExists)
	saved.Rules = []*ateapi.EgressRule{{TlsPassthrough: &ateapi.TlsPassthroughRule{Hostnames: []string{"api.example.com"}, Ports: &ateapi.Ports{Numbers: []int32{443}}}}}
	saved, err = c.UpdateActorEgressPolicy(t.Context(), &ateapi.UpdateActorEgressPolicyRequest{Actor: ref, EgressPolicy: saved})
	must(t, err)
	got, err := c.GetActorEgressPolicy(t.Context(), &ateapi.GetActorEgressPolicyRequest{Actor: ref, Name: "default"})
	must(t, err)
	if got.GetMetadata().GetVersion() != 2 || got.GetMetadata().GetUid() != uid || saved.GetMetadata().GetUid() != uid {
		t.Fatal(got)
	}
	if rules := got.GetRules(); len(rules) != 1 || !slices.Equal(rules[0].GetTlsPassthrough().GetHostnames(), []string{"api.example.com"}) {
		t.Fatalf("updated policy read back without its rule: %s", got)
	}
	_, err = c.DeleteActorEgressPolicy(t.Context(), &ateapi.DeleteActorEgressPolicyRequest{Actor: ref, Name: "default"})
	must(t, err)
	_, err = c.GetActorEgressPolicy(t.Context(), &ateapi.GetActorEgressPolicyRequest{Actor: ref, Name: "default"})
	code(t, err, codes.NotFound)
}

func updateActor(t *testing.T, c ateapi.ControlClient, ref *ateapi.ObjectRef, change func(*ateapi.Actor)) (*ateapi.Actor, *ateapi.Actor, error) {
	t.Helper()
	before := readActor(t, c, ref)
	in := proto.CloneOf(before)
	change(in)
	_, err := c.UpdateActor(t.Context(), &ateapi.UpdateActorRequest{Actor: in})
	return before, readActor(t, c, ref), err
}

func TestUpdateActorMatchesTheFork(t *testing.T) {
	_, c := fixture(t, Config{})
	missing := &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: "test", Name: "actor-missing"},
		ActorTemplate: &ateapi.ObjectRef{Atespace: "test", Name: "test"},
	}
	_, err := c.UpdateActor(t.Context(), &ateapi.UpdateActorRequest{Actor: missing})
	statusMessage(t, err, codes.InvalidArgument, "while updating actor test/actor-missing: persistence: precondition required: uid")
	missing.Metadata.Uid, missing.Metadata.Version = "00000000-0000-0000-0000-000000000001", 1
	_, err = c.UpdateActor(t.Context(), &ateapi.UpdateActorRequest{Actor: missing})
	if st := status.Convert(err); st.Code() != codes.NotFound || st.Message() != "actor test/actor-missing not found" {
		t.Fatalf("guarded UpdateActor of a missing actor = %v, want the fork's NotFound \"actor test/actor-missing not found\"", err)
	}
	ref, uid := actor(t, c, nil)
	stale := readActor(t, c, ref).GetMetadata().GetVersion()
	_, err = resume(t.Context(), c, ref, uid)
	must(t, err)
	if readActor(t, c, ref).GetMetadata().GetVersion() == stale {
		t.Fatalf("resume kept version %d, so no version is stale", stale)
	}
	for _, row := range []struct {
		name  string
		guard func(*ateapi.ResourceMetadata)
		msg   string
	}{
		{"stale uid", func(m *ateapi.ResourceMetadata) { m.Uid = missing.Metadata.Uid }, "Actor test/counter does not have uid " + missing.Metadata.Uid},
		{"stale version", func(m *ateapi.ResourceMetadata) { m.Version = stale }, "concurrent update conflict, please retry"},
	} {
		before, after, err := updateActor(t, c, ref, func(a *ateapi.Actor) { row.guard(a.Metadata) })
		if st := status.Convert(err); st.Code() != codes.Aborted || st.Message() != row.msg {
			t.Fatalf("UpdateActor with a %s = %v, want Aborted %q", row.name, err, row.msg)
		}
		if !proto.Equal(before, after) {
			t.Fatalf("UpdateActor with a %s changed the actor:\nbefore %s\nafter  %s", row.name, before, after)
		}
	}
}

func holdActorUpdate(t *testing.T, s *Server, c ateapi.ControlClient, a *ateapi.Actor) func() error {
	t.Helper()
	gate := s.Hold("UpdateActor")
	t.Cleanup(gate.Release)
	ctx, cancel := context.WithTimeout(t.Context(), giveUp)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		_, err := c.UpdateActor(ctx, &ateapi.UpdateActorRequest{Actor: a})
		done <- err
	}()
	select {
	case <-gate.Entered():
	case err := <-done:
		t.Fatalf("held UpdateActor returned before entering the gate: %v", err)
	case <-ctx.Done():
		t.Fatal("UpdateActor did not reach the gate")
	}
	return func() error {
		gate.Release()
		return <-done
	}
}

func TestResumeRunningActorDuringUpdate(t *testing.T) {
	s, c := fixture(t, Config{})
	ref, uid := actor(t, c, nil)
	r, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	runningActor := r.GetActor()
	update := proto.CloneOf(runningActor)
	update.WorkerSelector = selectorOf(map[string]string{"tier": "1"})
	finish := holdActorUpdate(t, s, c, update)
	r, err = resume(t.Context(), c, ref, uid)
	must(t, err)
	if r.GetResumed() || !proto.Equal(r.GetActor(), runningActor) {
		t.Fatalf("ResumeActor during update = %v, want the same running actor with resumed=false", r)
	}
	_, err = c.ResumeActor(t.Context(), &ateapi.ResumeActorRequest{Actor: ref, Options: &ateapi.ResumeActorRequest_Options{Uid: uid, Version: runningActor.GetMetadata().GetVersion() + 1}})
	statusMessage(t, err, codes.Aborted, fmt.Sprintf("Actor test/counter is not at version %d, please retry", runningActor.GetMetadata().GetVersion()+1))
	must(t, finish())
}

func TestResumeCrashedActorDuringUpdate(t *testing.T) {
	s, c := fixture(t, Config{})
	ref, uid := actor(t, c, nil)
	a, err := s.Crash(ref, uid)
	must(t, err)
	finish := holdActorUpdate(t, s, c, a)
	_, err = resume(t.Context(), c, ref, uid)
	statusMessage(t, err, codes.FailedPrecondition, "Actor test/counter cannot be resumed from ACTOR_STATE_CRASHED")
	must(t, finish())
}

func TestUpdateMissingActorUsesTheLease(t *testing.T) {
	s, c := fixture(t, Config{})
	missing := &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: "test", Name: "actor-missing", Uid: "00000000-0000-0000-0000-000000000001", Version: 1},
		ActorTemplate: &ateapi.ObjectRef{Atespace: "test", Name: "test"},
	}
	finish := holdActorUpdate(t, s, c, missing)
	_, err := c.UpdateActor(t.Context(), &ateapi.UpdateActorRequest{Actor: missing})
	statusMessage(t, err, codes.Aborted, "another operation is in progress for this actor")
	unguarded := proto.CloneOf(missing)
	unguarded.Metadata.Version = 0
	_, err = c.UpdateActor(t.Context(), &ateapi.UpdateActorRequest{Actor: unguarded})
	statusMessage(t, err, codes.Aborted, "another operation is in progress for this actor")
	_, err = c.DeleteActor(t.Context(), &ateapi.DeleteActorRequest{Actor: &ateapi.ObjectRef{Atespace: "test", Name: "actor-missing"}})
	statusMessage(t, err, codes.Aborted, "another operation is in progress for this actor")
	otherSpace := proto.CloneOf(missing)
	otherSpace.Metadata.Atespace = "other"
	_, err = c.UpdateActor(t.Context(), &ateapi.UpdateActorRequest{Actor: otherSpace})
	statusMessage(t, err, codes.NotFound, "actor other/actor-missing not found")
	statusMessage(t, finish(), codes.NotFound, "actor test/actor-missing not found")
	_, err = c.UpdateActor(t.Context(), &ateapi.UpdateActorRequest{Actor: unguarded})
	statusMessage(t, err, codes.InvalidArgument, "while updating actor test/actor-missing: persistence: precondition required: version")
}

func TestDeleteActorLeaseAndStoreConflicts(t *testing.T) {
	s, c := fixture(t, Config{})
	ref, uid := actor(t, c, nil)
	before := readActor(t, c, ref)
	staleVersion := &ateapi.DeleteActorRequest{Actor: ref, Options: &ateapi.DeleteOptions{Uid: uid, Version: before.GetMetadata().GetVersion() + 1}}
	t.Run("contended", func(t *testing.T) {
		update := proto.CloneOf(before)
		update.WorkerSelector = selectorOf(map[string]string{"tier": "1"})
		finish := holdActorUpdate(t, s, c, update)
		_, err := c.DeleteActor(t.Context(), staleVersion)
		must(t, finish())
		statusMessage(t, err, codes.Aborted, "another operation is in progress for this actor")
	})
	t.Run("stale version", func(t *testing.T) {
		req := proto.CloneOf(staleVersion)
		req.Options.Version = before.GetMetadata().GetVersion() + 2
		_, err := c.DeleteActor(t.Context(), req)
		statusMessage(t, err, codes.Aborted, "concurrent update conflict, please retry")
	})
	t.Run("stale uid and version", func(t *testing.T) {
		_, err := c.DeleteActor(t.Context(), &ateapi.DeleteActorRequest{Actor: ref, Options: &ateapi.DeleteOptions{Uid: "00000000-0000-0000-0000-000000000001", Version: before.GetMetadata().GetVersion() + 2}})
		statusMessage(t, err, codes.Aborted, "Actor test/counter does not have uid 00000000-0000-0000-0000-000000000001")
	})
	if a := readActor(t, c, ref); a.GetStatus().GetState() != suspended || a.GetMetadata().GetDeleteTime() != nil {
		t.Fatalf("refused delete changed the actor: %v", a)
	}
}

func TestMissingActorMessagesByMethod(t *testing.T) {
	_, c := fixture(t, Config{})
	ref := &ateapi.ObjectRef{Atespace: "test", Name: "missing"}
	t.Run("resume", func(t *testing.T) {
		_, err := resume(t.Context(), c, ref, "")
		statusMessage(t, err, codes.NotFound, "actor test/missing not found")
	})
	t.Run("suspend", func(t *testing.T) {
		_, err := suspend(t.Context(), c, ref, "")
		statusMessage(t, err, codes.NotFound, "actor test/missing not found")
	})
	t.Run("get", func(t *testing.T) {
		_, err := c.GetActor(t.Context(), &ateapi.GetActorRequest{Actor: ref})
		statusMessage(t, err, codes.NotFound, "Actor test/missing not found")
	})
	t.Run("revert", func(t *testing.T) {
		_, err := c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
		statusMessage(t, err, codes.NotFound, "Actor test/missing not found")
	})
	t.Run("delete", func(t *testing.T) {
		_, err := c.DeleteActor(t.Context(), &ateapi.DeleteActorRequest{Actor: ref})
		statusMessage(t, err, codes.NotFound, "Actor test/missing not found")
	})
}

func TestDeleteWorkerGuardMessages(t *testing.T) {
	_, c := fixture(t, Config{Workers: map[string]map[string]string{"a": nil}})
	list, err := c.ListWorkers(t.Context(), &ateapi.ListWorkersRequest{})
	must(t, err)
	if len(list.GetWorkers()) != 1 {
		t.Fatalf("ListWorkers returned %d records, want one", len(list.GetWorkers()))
	}
	w := list.GetWorkers()[0]
	for _, row := range []struct {
		name string
		opts *ateapi.DeleteOptions
		msg  string
	}{
		{"stale uid", &ateapi.DeleteOptions{Uid: "00000000-0000-0000-0000-000000000001"}, "Worker a does not have uid 00000000-0000-0000-0000-000000000001"},
		{"stale version", &ateapi.DeleteOptions{Uid: w.GetMetadata().GetUid(), Version: w.GetMetadata().GetVersion() + 1}, "concurrent update conflict, please retry"},
		{"stale uid and version", &ateapi.DeleteOptions{Uid: "00000000-0000-0000-0000-000000000001", Version: w.GetMetadata().GetVersion() + 1}, "Worker a does not have uid 00000000-0000-0000-0000-000000000001"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := c.DeleteWorker(t.Context(), &ateapi.DeleteWorkerRequest{Worker: &ateapi.ObjectRef{Name: "a"}, Options: row.opts})
			statusMessage(t, err, codes.Aborted, row.msg)
		})
	}
	after, err := c.ListWorkers(t.Context(), &ateapi.ListWorkersRequest{})
	must(t, err)
	if !proto.Equal(list, after) {
		t.Fatalf("refused deletes changed worker records:\nbefore %s\nafter  %s", list, after)
	}
}

func TestDeleteWorkerRefusesTheOldVersionAfterABusyDelete(t *testing.T) {
	s, c := fixture(t, Config{Workers: map[string]map[string]string{"a": nil}})
	ref, uid := actor(t, c, nil)
	_, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	drained, err := c.DrainWorker(t.Context(), &ateapi.DrainWorkerRequest{Worker: &ateapi.ObjectRef{Name: "a"}})
	must(t, err)
	version := drained.GetWorker().GetMetadata().GetVersion()
	remove := func(version int64) error {
		_, err := c.DeleteWorker(t.Context(), &ateapi.DeleteWorkerRequest{Worker: &ateapi.ObjectRef{Name: "a"}, Options: &ateapi.DeleteOptions{Version: version}})
		return err
	}
	finish := holdActorUpdate(t, s, c, readActor(t, c, ref))
	code(t, remove(version), codes.Aborted)
	must(t, finish())
	statusMessage(t, remove(version), codes.Aborted, "concurrent update conflict, please retry")
	list, err := c.ListWorkers(t.Context(), &ateapi.ListWorkersRequest{})
	must(t, err)
	if len(list.GetWorkers()) != 1 || list.GetWorkers()[0].GetMetadata().GetDeleteTime() == nil {
		t.Fatalf("workers after the busy delete: %s, want one with a delete_time", list)
	}
	must(t, remove(list.GetWorkers()[0].GetMetadata().GetVersion()))
}

func TestCreateActorTaggedDuplicateAfterTemplate(t *testing.T) {
	_, c := fixture(t, Config{})
	ref, _ := actor(t, c, nil)
	req := &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: ref.Name},
		ActorTemplate: &ateapi.ObjectRef{Atespace: "test", Name: "tmpl-missing"},
		SourceTag:     &ateapi.ObjectRef{Atespace: "test", Name: "seed"},
	}}
	_, err := c.CreateActor(t.Context(), req)
	statusMessage(t, err, codes.FailedPrecondition, "actor template not found")
	req.Actor.ActorTemplate.Name = "test"
	_, err = c.CreateActor(t.Context(), req)
	statusMessage(t, err, codes.AlreadyExists, "Actor counter already exists")
	req.Actor.Metadata.Name = "new-actor"
	_, err = c.CreateActor(t.Context(), req)
	statusMessage(t, err, codes.Unimplemented, "source tags are not supported by the local fake")
}

func TestUpdateActorToMissingTemplateLeavesActor(t *testing.T) {
	_, c := fixture(t, Config{})
	ref, _ := actor(t, c, nil)
	before, after, err := updateActor(t, c, ref, func(a *ateapi.Actor) {
		a.ActorTemplate = &ateapi.ObjectRef{Atespace: "test", Name: "tmpl-missing"}
	})
	if state := before.GetStatus().GetState(); state != suspended {
		t.Fatalf("actor before the update is %s, want %s", state, suspended)
	}
	code(t, err, codes.FailedPrecondition)
	if !proto.Equal(before, after) {
		t.Fatalf("refused update changed the actor:\nbefore %s\nafter  %s", before, after)
	}
}

func TestCreateActorResolvesTemplateFirst(t *testing.T) {
	_, c := fixture(t, Config{})
	ref, _ := actor(t, c, nil)
	create := func(template string) error {
		_, err := c.CreateActor(t.Context(), &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
			Metadata:      &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: ref.Name},
			ActorTemplate: &ateapi.ObjectRef{Atespace: "test", Name: template},
		}})
		return err
	}
	code(t, create("tmpl-missing"), codes.FailedPrecondition)
	if st := status.Convert(create("test")); st.Code() != codes.AlreadyExists || st.Message() != "Actor counter already exists" {
		t.Fatalf("duplicate CreateActor = %v, want the fork's AlreadyExists \"Actor counter already exists\"", st.Err())
	}
	_, err := c.GetActor(t.Context(), &ateapi.GetActorRequest{Actor: &ateapi.ObjectRef{Atespace: "test", Name: "other"}})
	if st := status.Convert(err); st.Code() != codes.NotFound || st.Message() != "Actor test/other not found" {
		t.Fatalf("GetActor of a missing actor = %v, want the fork's NotFound \"Actor test/other not found\"", err)
	}
}

const externalVolumeRefusal = "actor.actor_template: Forbidden: ActorTemplates with external volumes require the ExternalVolumes preview gate to be enabled on the server and the client to opt in to preview features (kubectl ate --preview, or the Ate-Preview-Allowed header)"

func externalFixture(t *testing.T) ateapi.ControlClient {
	t.Helper()
	_, c := fixture(t, Config{Templates: map[string]Template{
		"test":  {Command: []string{"sleep", "60"}},
		"issue": {Command: []string{"sleep", "60"}, ExternalVolume: true},
	}})
	return c
}

func optIn(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "Ate-Preview-Allowed", "true")
}

func createFrom(ctx context.Context, c ateapi.ControlClient, name, template string) (*ateapi.Actor, error) {
	return c.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: "test", Name: name},
		ActorTemplate: &ateapi.ObjectRef{Atespace: "test", Name: template},
	}})
}

func TestAnExternalVolumeTemplateNeedsThePreviewHeader(t *testing.T) {
	c := externalFixture(t)
	for _, value := range []string{"", "false"} {
		ctx := t.Context()
		if value != "" {
			ctx = metadata.AppendToOutgoingContext(ctx, "Ate-Preview-Allowed", value)
		}
		_, err := createFrom(ctx, c, "worker", "issue")
		statusMessage(t, err, codes.InvalidArgument, externalVolumeRefusal)
	}
	_, err := c.GetActor(t.Context(), &ateapi.GetActorRequest{Actor: &ateapi.ObjectRef{Atespace: "test", Name: "worker"}})
	code(t, err, codes.NotFound)
	a, err := createFrom(optIn(t.Context()), c, "worker", "issue")
	must(t, err)
	if got := a.GetStatus().GetExternalVolumes(); len(got) != 1 || got[0].GetName() != "volume" || got[0].GetExternalVolume() != nil {
		t.Fatalf("a create from a template with an external volume gave external_volumes %v, want one named \"volume\" with no ExternalVolume until the first resume", got)
	}
	ref := &ateapi.ObjectRef{Atespace: "test", Name: "worker"}
	resumed, err := resume(t.Context(), c, ref, a.GetMetadata().GetUid())
	must(t, err)
	got := resumed.GetActor().GetStatus().GetExternalVolumes()
	if len(got) != 1 || got[0].GetName() != "volume" || got[0].GetExternalVolume().GetAtespace() != "test" || got[0].GetExternalVolume().GetName() == "" {
		t.Fatalf("the first resume gave external_volumes %v, want the volume \"volume\" with an ExternalVolume in atespace test", got)
	}
}

func TestAResumeThatFindsNoWorkerRecordsTheVolume(t *testing.T) {
	s, c := fixture(t, Config{
		Templates: map[string]Template{"issue": {Command: []string{"sleep", "60"}, WorkerSelector: map[string]string{"class": "vm"}, ExternalVolume: true}},
		Workers:   map[string]map[string]string{"slot": nil},
	})
	created, err := createFrom(optIn(t.Context()), c, "worker", "issue")
	must(t, err)
	ref := &ateapi.ObjectRef{Atespace: "test", Name: "worker"}
	uid := created.GetMetadata().GetUid()
	_, err = resume(t.Context(), c, ref, uid)
	code(t, err, codes.ResourceExhausted)
	refused := readActor(t, c, ref)
	got := refused.GetStatus().GetExternalVolumes()
	if len(got) != 1 || got[0].GetExternalVolume().GetAtespace() != "test" || got[0].GetExternalVolume().GetName() != uid {
		t.Fatalf("a resume that found no worker left external_volumes %v, want the volume recorded as the fork records it before it looks for a worker", got)
	}
	if v, want := refused.GetMetadata().GetVersion(), created.GetMetadata().GetVersion()+1; v != want || refused.GetStatus().GetState() != suspended {
		t.Fatalf("a resume that found no worker left version %d in %s, want version %d in SUSPENDED: one step for the volume record", v, refused.GetStatus().GetState(), want)
	}
	_, err = resume(t.Context(), c, ref, uid)
	code(t, err, codes.ResourceExhausted)
	if again := readActor(t, c, ref); !proto.Equal(again, refused) {
		t.Fatalf("a second resume that found no worker changed the actor from %v to %v", refused, again)
	}
	must(t, s.SetWorkerLabels("slot", map[string]string{"class": "vm"}))
	resumed, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	if after := resumed.GetActor().GetStatus().GetExternalVolumes(); len(after) != 1 || !proto.Equal(after[0], got[0]) {
		t.Fatalf("the resume that found a worker gave external_volumes %v, want the recorded %v", after, got)
	}
}

func TestATemplateWithNoExternalVolumeNeedsNoHeaderAndGetsNoVolume(t *testing.T) {
	c := externalFixture(t)
	a, err := createFrom(t.Context(), c, "plain", "test")
	must(t, err)
	resumed, err := resume(t.Context(), c, &ateapi.ObjectRef{Atespace: "test", Name: "plain"}, a.GetMetadata().GetUid())
	must(t, err)
	if got := resumed.GetActor().GetStatus().GetExternalVolumes(); len(got) != 0 {
		t.Fatalf("an actor from a template with no external volume has external_volumes %v after resume, want none", got)
	}
}

func TestATagCannotCloneAnExternalVolumeTemplate(t *testing.T) {
	c := externalFixture(t)
	_, err := c.CreateActor(optIn(t.Context()), &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: "test", Name: "clone"},
		ActorTemplate: &ateapi.ObjectRef{Atespace: "test", Name: "issue"},
		SourceTag:     &ateapi.ObjectRef{Atespace: "test", Name: "golden"},
	}})
	statusMessage(t, err, codes.FailedPrecondition, "Tag cloning does not support ActorTemplates with external volumes")
}

func TestATemplateChangeMustKeepTheVolumes(t *testing.T) {
	c := externalFixture(t)
	_, err := createFrom(optIn(t.Context()), c, "worker", "issue")
	must(t, err)
	_, err = createFrom(t.Context(), c, "plain", "test")
	must(t, err)
	const differ = "volumes differ between the current and the new actor template; volumes must be identical to repoint an actor"
	for name, to := range map[string]string{"worker": "test", "plain": "issue"} {
		before, after, err := updateActor(t, c, &ateapi.ObjectRef{Atespace: "test", Name: name}, func(a *ateapi.Actor) {
			a.ActorTemplate.Name = to
		})
		statusMessage(t, err, codes.FailedPrecondition, differ)
		if !proto.Equal(before, after) {
			t.Fatalf("a refused template change of %s changed the actor from %v to %v", name, before, after)
		}
	}
}

func TestUpdateActorOfDeletingActorLeavesActor(t *testing.T) {
	s, c, ref, uid, _ := runningWriter(t)
	del := &ateapi.DeleteActorRequest{Actor: ref, Options: &ateapi.DeleteOptions{Uid: uid}}
	must(t, s.SetNodeError("a", status.Error(codes.Unavailable, "node down")))
	_, err := c.DeleteActor(t.Context(), del)
	code(t, err, codes.Unavailable)
	before, after, err := updateActor(t, c, ref, func(a *ateapi.Actor) {
		a.WorkerSelector = selectorOf(map[string]string{"tier": "1"})
	})
	if state := before.GetStatus().GetState(); state != deleting || before.GetMetadata().GetDeleteTime() == nil {
		t.Fatalf("actor after a failed delete is %s with delete_time %v, want %s with a delete_time", state, before.GetMetadata().GetDeleteTime(), deleting)
	}
	code(t, err, codes.FailedPrecondition)
	if !proto.Equal(before, after) {
		t.Fatalf("refused update changed the actor:\nbefore %s\nafter  %s", before, after)
	}
	must(t, s.SetNodeError("a", nil))
	_, err = c.DeleteActor(t.Context(), del)
	must(t, err)
}

func TestUpdateActorWaitsForTheLeaseNotTheState(t *testing.T) {
	s, c := fixture(t, Config{})
	ref, uid := actor(t, c, nil)
	_, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	gate := s.Hold("SuspendActor")
	defer gate.Release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := suspend(ctx, c, ref, uid); done <- err }()
	select {
	case <-gate.Entered():
	case <-time.After(3 * time.Second):
		t.Fatal("suspend did not reach the gate")
	}
	_, err = resume(t.Context(), c, ref, uid)
	statusMessage(t, err, codes.Aborted, "another operation is in progress for this actor")
	want := selectorOf(map[string]string{"tier": "1"})
	before, after, err := updateActor(t, c, ref, func(a *ateapi.Actor) { a.WorkerSelector = want })
	statusMessage(t, err, codes.Aborted, "another operation is in progress for this actor")
	if !proto.Equal(before, after) {
		t.Fatalf("update refused for the held lease changed the actor:\nbefore %s\nafter  %s", before, after)
	}
	cancel()
	code(t, <-done, codes.Canceled)
	waitCallReturned(t, s, ref)
	_, err = resume(t.Context(), c, ref, uid)
	statusMessage(t, err, codes.FailedPrecondition, "Actor test/counter cannot be resumed from ACTOR_STATE_SUSPENDING")
	before, after, err = updateActor(t, c, ref, func(a *ateapi.Actor) { a.WorkerSelector = want })
	if state := before.GetStatus().GetState(); state != suspending {
		t.Fatalf("canceled suspend left %s, want %s", state, suspending)
	}
	must(t, err)
	if after.GetStatus().GetState() != suspending || !proto.Equal(after.GetWorkerSelector(), want) || after.GetMetadata().GetVersion() != before.GetMetadata().GetVersion()+1 {
		t.Fatalf("update of a SUSPENDING actor:\nbefore %s\nafter  %s", before, after)
	}
}

func TestEgressPolicyWritesMatchTheFork(t *testing.T) {
	_, c := fixture(t, Config{})
	ref, _ := actor(t, c, nil)
	spec := func() *ateapi.EgressPolicy {
		return &ateapi.EgressPolicy{Metadata: &ateapi.ResourceMetadata{Atespace: "test", Name: "default"}}
	}
	_, err := c.CreateActorEgressPolicy(t.Context(), &ateapi.CreateActorEgressPolicyRequest{Actor: &ateapi.ObjectRef{Atespace: "test", Name: "actor-missing"}, EgressPolicy: spec()})
	statusMessage(t, err, codes.FailedPrecondition, "parent Actor does not exist")
	_, err = c.UpdateActorEgressPolicy(t.Context(), &ateapi.UpdateActorEgressPolicyRequest{Actor: ref, EgressPolicy: spec()})
	code(t, err, codes.InvalidArgument)
	guarded := spec()
	guarded.Metadata.Uid, guarded.Metadata.Version = "00000000-0000-0000-0000-000000000001", 1
	_, err = c.UpdateActorEgressPolicy(t.Context(), &ateapi.UpdateActorEgressPolicyRequest{Actor: ref, EgressPolicy: guarded})
	code(t, err, codes.NotFound)
	_, err = c.DeleteActorEgressPolicy(t.Context(), &ateapi.DeleteActorEgressPolicyRequest{Actor: ref, Name: "default"})
	code(t, err, codes.NotFound)
	created, err := c.CreateActorEgressPolicy(t.Context(), &ateapi.CreateActorEgressPolicyRequest{Actor: ref, EgressPolicy: spec()})
	must(t, err)
	uid, version := created.GetMetadata().GetUid(), created.GetMetadata().GetVersion()
	current := spec()
	current.Metadata.Uid, current.Metadata.Version = uid, version
	created, err = c.UpdateActorEgressPolicy(t.Context(), &ateapi.UpdateActorEgressPolicyRequest{Actor: ref, EgressPolicy: current})
	must(t, err)
	stale := version
	uid, version = created.GetMetadata().GetUid(), created.GetMetadata().GetVersion()
	if version == stale {
		t.Fatalf("a guarded update kept version %d, so no version is stale", stale)
	}
	for _, row := range []struct {
		meta *ateapi.ResourceMetadata
		msg  string
	}{
		{&ateapi.ResourceMetadata{Atespace: "test", Name: "default", Uid: guarded.Metadata.Uid, Version: version}, "EgressPolicy UID conflict"},
		{&ateapi.ResourceMetadata{Atespace: "test", Name: "default", Uid: uid, Version: stale}, "EgressPolicy version conflict"},
	} {
		_, err = c.UpdateActorEgressPolicy(t.Context(), &ateapi.UpdateActorEgressPolicyRequest{Actor: ref, EgressPolicy: &ateapi.EgressPolicy{Metadata: row.meta}})
		statusMessage(t, err, codes.Aborted, row.msg)
	}
	for _, row := range []struct {
		opts *ateapi.DeleteOptions
		msg  string
	}{
		{&ateapi.DeleteOptions{Uid: guarded.Metadata.Uid}, "EgressPolicy UID conflict"},
		{&ateapi.DeleteOptions{Uid: guarded.Metadata.Uid, Version: version + 1}, "EgressPolicy UID conflict"},
		{&ateapi.DeleteOptions{Uid: uid, Version: version + 1}, "EgressPolicy version conflict"},
	} {
		_, err = c.DeleteActorEgressPolicy(t.Context(), &ateapi.DeleteActorEgressPolicyRequest{Actor: ref, Name: "default", Options: row.opts})
		statusMessage(t, err, codes.Aborted, row.msg)
	}
	got, err := c.GetActorEgressPolicy(t.Context(), &ateapi.GetActorEgressPolicyRequest{Actor: ref, Name: "default"})
	must(t, err)
	if !proto.Equal(created, got) {
		t.Fatalf("refused writes changed the policy:\nwant %s\ngot  %s", created, got)
	}
	deleted, err := c.DeleteActorEgressPolicy(t.Context(), &ateapi.DeleteActorEgressPolicyRequest{Actor: ref, Name: "default", Options: &ateapi.DeleteOptions{Uid: uid, Version: version}})
	must(t, err)
	if deleted.GetMetadata().GetDeleteTime() == nil {
		t.Fatalf("deleted policy has no delete_time: %s", deleted)
	}
}

// A suspended actor with no snapshot on a node, a new one or one that a revert returned to SUSPENDED,
// is already at its latest completed upload. As Agent Substrate's workflow_revert.go does, a revert
// of it with the actor's uid guard returns it as it is, and one without a uid guard fails as
// FAILED_PRECONDITION. Control: the fake of before this change refused the guarded revert as well.
func TestARevertOfASuspendedActorWithNoLocalSnapshotReturnsItUnderItsUIDGuard(t *testing.T) {
	_, c := fixture(t, Config{})
	ref, uid := actor(t, c, nil)
	revert := func(uid string) (*ateapi.Actor, error) {
		r, err := c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref, Options: &ateapi.RevertActorRequest_Options{Uid: uid}})
		return r.GetActor(), err
	}
	unchanged := func(what string, before *ateapi.Actor) {
		t.Helper()
		got, err := revert(uid)
		must(t, err)
		if got.GetStatus().GetState() != suspended || got.GetMetadata().GetVersion() != before.GetMetadata().GetVersion() {
			t.Fatalf("the guarded revert of %s answered %s at version %d, want it as it was at version %d", what, got.GetStatus().GetState(),
				got.GetMetadata().GetVersion(), before.GetMetadata().GetVersion())
		}
	}
	fresh := readActor(t, c, ref)
	_, err := revert("")
	code(t, err, codes.FailedPrecondition)
	unchanged("a new actor", fresh)
	_, err = resume(t.Context(), c, ref, uid)
	must(t, err)
	reverted, err := revert(uid)
	must(t, err)
	if reverted.GetStatus().GetState() != suspended {
		t.Fatalf("the revert of the running actor answered %s", reverted.GetStatus().GetState())
	}
	_, err = revert("")
	code(t, err, codes.FailedPrecondition)
	unchanged("a reverted actor", reverted)
}

func TestCrashRevertColdStartsNewTemplateWithSameVolume(t *testing.T) {
	s, c := fixture(t, Config{Templates: map[string]Template{
		"test": {Command: []string{"sh", "-c", `echo old >> "$ATEFAKE_VOLUME/starts"; exec sleep 60`}},
		"new":  {Command: []string{"sh", "-c", `echo new >> "$ATEFAKE_VOLUME/starts"; exec sleep 60`}},
	}})
	ref, uid := actor(t, c, nil)
	first, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	paths, err := s.Paths(ref)
	must(t, err)
	starts := filepath.Join(paths.Volume, "starts")
	waitText(t, starts, "old\n")
	_, err = s.Crash(ref, uid)
	must(t, err)
	_, err = resume(t.Context(), c, ref, uid)
	code(t, err, codes.FailedPrecondition)
	r, err := c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref, Options: &ateapi.RevertActorRequest_Options{Uid: uid}})
	must(t, err)
	updated := r.GetActor()
	updated.ActorTemplate.Name = "new"
	_, err = c.UpdateActor(t.Context(), &ateapi.UpdateActorRequest{Actor: updated})
	must(t, err)
	second, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	waitText(t, starts, "old\nnew\n")
	st := second.GetActor().GetStatus().GetWorkerAssignment()
	if st.GetActorActivationUid() == first.GetActor().GetStatus().GetWorkerAssignment().GetActorActivationUid() {
		t.Fatal("cold start reused activation UID")
	}
	for name, want := range map[string]string{"actor-uid": uid, "actor-name": "counter", "atespace": "test", "activation-uid": st.GetActorActivationUid()} {
		file, err := os.ReadFile(filepath.Join(paths.Metadata, name))
		must(t, err)
		if string(file) != want || want == "" {
			t.Fatalf("%s: got %q, want %q", name, file, want)
		}
	}
}

func waitText(t *testing.T, path, want string) {
	t.Helper()
	var data []byte
	if !eventually(func() bool {
		data, _ = os.ReadFile(path)
		return string(data) == want
	}) {
		t.Fatalf("%s: got %q, want %q", path, data, want)
	}
}

func TestRevertWithoutWorker(t *testing.T) {
	for _, row := range []struct {
		name      string
		complete  bool
		workerErr error
		want      codes.Code
	}{
		{"missing with completed upload", true, ErrNoWorkerOnNode, codes.OK},
		{"unavailable with completed upload", true, status.Error(codes.Unavailable, "worker down"), codes.OK},
		{"deadline with completed upload", true, status.Error(codes.DeadlineExceeded, "worker late"), codes.OK},
		{"raw node deadline with completed upload", true, context.DeadlineExceeded, codes.OK},
		{"unavailable with pending upload", false, status.Error(codes.Unavailable, "worker down"), codes.Unavailable},
		{"permission denied with completed upload", true, status.Error(codes.PermissionDenied, "refused"), codes.PermissionDenied},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, c := fixture(t, Config{})
			ref, uid := actor(t, c, nil)
			_, err := resume(t.Context(), c, ref, uid)
			must(t, err)
			_, err = c.SuspendActor(t.Context(), &ateapi.SuspendActorRequest{Actor: ref})
			must(t, err)
			if row.complete {
				must(t, s.CompleteSnapshot(ref))
			}
			must(t, s.SetNodeError("local", row.workerErr))
			_, err = c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
			code(t, err, row.want)
			node := readActor(t, c, ref).GetStatus().GetAssignedNode()
			if (node == "") != (row.want == codes.OK) {
				t.Fatalf("wrong node binding after revert: %q", node)
			}
		})
	}
}

func TestWorkerDrainAndDelete(t *testing.T) {
	s, c := fixture(t, Config{
		Workers:   map[string]map[string]string{"a": nil, "b": nil},
		Templates: map[string]Template{"test": {Command: []string{"sh", "-c", `trap 'echo term >> "$ATEFAKE_VOLUME/status"' TERM; trap 'echo mark >> "$ATEFAKE_VOLUME/status"' URG; echo ready > "$ATEFAKE_VOLUME/status"; while :; do sleep .01; done`}}},
	})
	expire := controlBudget(s)
	ref, uid := actor(t, c, nil)
	_, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	paths, err := s.Paths(ref)
	must(t, err)
	file := filepath.Join(paths.Volume, "status")
	waitText(t, file, "ready\n")
	first := &ateapi.ObjectRef{Name: "a"}
	req := &ateapi.ListWorkerActorAssignmentsRequest{Worker: first}
	assigned, err := c.ListWorkerActorAssignments(t.Context(), req)
	must(t, err)
	if list := assigned.GetActorAssignments(); len(list) != 1 || list[0].GetActorUid() != uid {
		t.Fatal(assigned)
	}
	drained, err := c.DrainWorker(t.Context(), &ateapi.DrainWorkerRequest{Worker: first})
	must(t, err)
	if drained.GetWorker().GetStatus().GetState() != ateapi.WorkerState_WORKER_STATE_DRAINING {
		t.Fatal(drained)
	}
	s.mu.Lock()
	pid := s.actors[refID(ref)].proc.cmd.Process.Pid
	s.mu.Unlock()
	must(t, syscall.Kill(pid, syscall.SIGURG))
	waitText(t, file, "ready\nmark\n")
	if st := readActor(t, c, ref).GetStatus(); st.GetState() != running || st.GetWorkerAssignment().GetWorker().GetName() != "a" {
		t.Fatalf("drain changed the running actor: %s", st)
	}
	replacement := &ateapi.ObjectRef{Atespace: ref.GetAtespace(), Name: "replacement"}
	created, err := c.CreateActor(t.Context(), &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: replacement.GetAtespace(), Name: replacement.GetName()},
		ActorTemplate: &ateapi.ObjectRef{Atespace: ref.GetAtespace(), Name: "test"},
	}})
	must(t, err)
	placed, err := resume(t.Context(), c, replacement, created.GetMetadata().GetUid())
	must(t, err)
	if node := placed.GetActor().GetStatus().GetAssignedNode(); node != "b" {
		t.Fatalf("new actor placed on %q, want b", node)
	}
	_, err = s.TerminateWorker(first.GetName())
	must(t, err)
	waitText(t, file, "ready\nmark\nterm\n")
	if st := readActor(t, c, ref).GetStatus(); st.GetState() != running {
		t.Fatalf("shutdown crashed the actor before its budget ended: %s", st)
	}
	expire()
	waitShutdown(t, s)
	if st := readActor(t, c, ref).GetStatus(); st.GetState() != crashed {
		t.Fatalf("shutdown did not crash the actor at the end of its budget: %s", st)
	}
	assigned, err = c.ListWorkerActorAssignments(t.Context(), req)
	must(t, err)
	if len(assigned.GetActorAssignments()) != 0 {
		t.Fatal(assigned)
	}
	_, err = c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
	must(t, err)
	next, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	second := next.GetActor().GetStatus().GetWorkerAssignment().GetWorker()
	if second.GetName() != "b" {
		t.Fatal(next)
	}
	_, err = c.DeleteWorker(t.Context(), &ateapi.DeleteWorkerRequest{Worker: second})
	must(t, err)
	if st := readActor(t, c, ref).GetStatus(); st.GetState() != ateapi.ActorState_ACTOR_STATE_CRASHED || st.GetWorkerAssignment() != nil {
		t.Fatal(st)
	}
	_, err = c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
	must(t, err)
	listed, err := c.ListWorkers(t.Context(), &ateapi.ListWorkersRequest{})
	must(t, err)
	if list := listed.GetWorkers(); len(list) != 1 || list[0].GetMetadata().GetName() != "a" {
		t.Fatal(listed)
	}
}

func TestDeleteUnreachableWorkerDoesNotEndActor(t *testing.T) {
	s, c, ref, _, paths := runningWriter(t)
	writer := waitWriters(t, paths.Volume, 1, nil)[0]
	must(t, s.SetNodeError("a", status.Error(codes.Unavailable, "node stopped answering")))
	_, err := c.DeleteWorker(t.Context(), &ateapi.DeleteWorkerRequest{Worker: &ateapi.ObjectRef{Name: "a"}})
	must(t, err)
	st := readActor(t, c, ref).GetStatus()
	if st.GetState() != ateapi.ActorState_ACTOR_STATE_CRASHED || st.GetCrash() == nil || st.GetAssignedNode() != "a" || st.GetWorkerAssignment() != nil {
		t.Fatalf("wrong actor after worker record deletion: %s", st)
	}
	waitWriters(t, paths.Volume, 1, []string{writer})
	_, err = c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
	code(t, err, codes.Unavailable)
	waitWriters(t, paths.Volume, 1, []string{writer})
	must(t, s.SetNodeError("a", nil))
	_, err = c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
	must(t, err)
	assertWriterExited(t, filepath.Join(paths.Volume, writer))
}

func TestDeleteWorkerLeavesActorWithHeldSuspend(t *testing.T) {
	s, c, ref, uid, paths := runningWriter(t)
	old := waitWriters(t, paths.Volume, 1, nil)
	gate := s.Hold("SuspendActor")
	defer gate.Release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := suspend(ctx, c, ref, uid); done <- err }()
	select {
	case <-gate.Entered():
	case <-time.After(3 * time.Second):
		t.Fatal("suspend did not reach gate")
	}
	worker := &ateapi.ObjectRef{Name: "a"}
	_, err := c.DeleteWorker(t.Context(), &ateapi.DeleteWorkerRequest{Worker: worker})
	code(t, err, codes.Aborted)
	if st := readActor(t, c, ref).GetStatus(); st.GetState() != suspending || st.GetWorkerAssignment().GetWorker().GetName() != "a" {
		t.Fatalf("refused worker deletion changed the actor: %s", st)
	}
	listed, err := c.ListWorkers(t.Context(), &ateapi.ListWorkersRequest{})
	must(t, err)
	if list := listed.GetWorkers(); len(list) != 2 || list[0].GetMetadata().GetName() != "a" || list[0].GetStatus().GetState() != ateapi.WorkerState_WORKER_STATE_DRAINING {
		t.Fatalf("refused worker deletion did not keep a draining record: %s", listed)
	}
	waitWriters(t, paths.Volume, 1, old)
	cancel()
	code(t, <-done, codes.Canceled)
	_, err = c.DeleteWorker(t.Context(), &ateapi.DeleteWorkerRequest{Worker: worker})
	must(t, err)
	if st := readActor(t, c, ref).GetStatus(); st.GetState() != crashed || st.GetWorkerAssignment() != nil {
		t.Fatalf("worker deletion after the suspend ended did not crash the actor: %s", st)
	}
	assertWriterExited(t, filepath.Join(paths.Volume, old[0]))
}

func TestTerminationStopsProcessOfDeletedWorker(t *testing.T) {
	for _, row := range []struct {
		name   string
		gone   bool
		revert bool
		want   codes.Code
		resume bool
	}{
		{name: "crashed"},
		{name: "failed revert", revert: true, want: codes.Unavailable},
		{name: "revert after node deletion", gone: true, revert: true, want: codes.OK},
		{name: "revert after node deletion then resume elsewhere", gone: true, revert: true, want: codes.OK, resume: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, c := fixture(t, Config{
				Workers: map[string]map[string]string{"a": nil, "b": nil},
				Templates: map[string]Template{"test": {Command: []string{
					"sh", "-c", `trap '' TERM; n=0; while :; do n=$((n+1)); printf '%s %s\n' "$$" "$n" >> "$ATEFAKE_VOLUME/writer-$$"; sleep .02; done`,
				}}},
			})
			expire := controlBudget(s)
			ref, uid := actor(t, c, nil)
			first, err := resume(t.Context(), c, ref, uid)
			must(t, err)
			if node := first.GetActor().GetStatus().GetAssignedNode(); node != "a" {
				t.Fatalf("initial node = %q, want a", node)
			}
			paths, err := s.Paths(ref)
			must(t, err)
			old := waitWriters(t, paths.Volume, 1, nil)
			_, err = s.TerminateWorker("a")
			must(t, err)
			if row.gone {
				must(t, s.SetNodeGone("a"))
			} else {
				must(t, s.SetNodeError("a", status.Error(codes.Unavailable, "node stopped answering")))
			}
			_, err = c.DeleteWorker(t.Context(), &ateapi.DeleteWorkerRequest{Worker: &ateapi.ObjectRef{Name: "a"}})
			must(t, err)
			if row.revert {
				_, err := c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
				code(t, err, row.want)
			}
			var fresh []string
			if row.resume {
				moved, err := resume(t.Context(), c, ref, uid)
				must(t, err)
				if node := moved.GetActor().GetStatus().GetAssignedNode(); node != "b" {
					t.Fatalf("resumed on %q, want b", node)
				}
				fresh = slices.DeleteFunc(waitWriters(t, paths.Volume, 2, nil), func(name string) bool { return name == old[0] })
			}
			waitWriters(t, paths.Volume, 1+len(fresh), append(slices.Clone(old), fresh...))
			expire()
			waitShutdown(t, s)
			assertWriterExited(t, filepath.Join(paths.Volume, old[0]))
			if row.resume {
				waitWriters(t, paths.Volume, 2, fresh)
				if st := readActor(t, c, ref).GetStatus(); st.GetState() != running || st.GetAssignedNode() != "b" {
					t.Fatalf("a's shutdown changed the actor resumed on b: %s", st)
				}
			}
		})
	}
}

func TestTerminationKeepsMemoryOfActorSuspendedAfterSignal(t *testing.T) {
	s, c := fixture(t, Config{
		Templates: map[string]Template{"test": {Command: []string{
			"sh", "-c", `trap '' TERM; n=0; while :; do n=$((n+1)); printf '%s %s\n' "$$" "$n" >> "$ATEFAKE_VOLUME/writer-$$"; sleep .02; done`,
		}}},
	})
	expire := controlBudget(s)
	ref, uid := actor(t, c, nil)
	_, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	paths, err := s.Paths(ref)
	must(t, err)
	waitWriters(t, paths.Volume, 1, nil)
	_, err = s.TerminateWorker("local")
	must(t, err)
	_, err = suspend(t.Context(), c, ref, uid)
	must(t, err)
	expire()
	waitShutdown(t, s)
	s.mu.Lock()
	alive := s.actors[refID(ref)].proc != nil
	s.mu.Unlock()
	if !alive {
		t.Fatal("termination budget stopped the frozen process of an actor suspended after the signal")
	}
	reverted, err := c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
	must(t, err)
	snaps := reverted.GetActor().GetStatus().GetSnapshots()
	if len(snaps) == 0 {
		t.Fatal("revert left no snapshot")
	}
	for _, snap := range snaps {
		if got := snap.GetFidelity(); got != ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY {
			t.Fatalf("snapshot fidelity after revert = %v, want MEMORY", got)
		}
	}
}

func TestMissingNodeObjectDoesNotEndOldExecution(t *testing.T) {
	s, c, ref, uid, paths := runningWriter(t)
	first := readActor(t, c, ref).GetStatus().GetWorkerAssignment().GetActorActivationUid()
	old := waitWriters(t, paths.Volume, 1, nil)
	must(t, s.SetNodeGone("a"))
	_, err := c.DeleteWorker(t.Context(), &ateapi.DeleteWorkerRequest{Worker: &ateapi.ObjectRef{Name: "a"}})
	must(t, err)
	_, err = c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
	must(t, err)
	waitWriters(t, paths.Volume, 1, old)
	next, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	if node := next.GetActor().GetStatus().GetAssignedNode(); node != "b" {
		t.Fatalf("replacement node = %q, want b", node)
	}
	replacement, err := s.Paths(ref)
	must(t, err)
	for _, execution := range []struct{ name, metadata, activation string }{
		{"old", paths.Metadata, first},
		{"replacement", replacement.Metadata, next.GetActor().GetStatus().GetWorkerAssignment().GetActorActivationUid()},
	} {
		got, err := os.ReadFile(filepath.Join(execution.metadata, "activation-uid"))
		must(t, err)
		if string(got) != execution.activation {
			t.Errorf("the %s execution reads activation-uid %q, want %q", execution.name, got, execution.activation)
		}
	}
	both := waitWriters(t, paths.Volume, 2, old)
	waitWriters(t, paths.Volume, 2, both)
	must(t, s.Close())
	for _, writer := range both {
		assertWriterExited(t, filepath.Join(paths.Volume, writer))
	}
}

func TestMissingNodeRestoresDurableMemory(t *testing.T) {
	s, c, ref, uid, paths := runningWriter(t)
	old := waitWriters(t, paths.Volume, 1, nil)[0]
	counter := filepath.Join(paths.Volume, old)
	pid, _ := waitCounter(t, counter, 3)
	_, err := suspend(t.Context(), c, ref, uid)
	must(t, err)
	_, frozenAt := waitCounter(t, counter, 3)
	must(t, s.SetNodeGone("a"))
	_, err = c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
	must(t, err)
	next, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	if node := next.GetActor().GetStatus().GetAssignedNode(); node != "b" {
		t.Fatalf("replacement node = %q, want b", node)
	}
	resumedPID, _ := waitCounter(t, counter, frozenAt+1)
	if resumedPID != pid {
		t.Fatalf("process ID changed across durable restore: %d -> %d", pid, resumedPID)
	}
	s.mu.Lock()
	orphans := len(s.orphans)
	s.mu.Unlock()
	if orphans != 0 {
		t.Fatalf("durable restore left %d orphan processes", orphans)
	}
}

func runningWriter(t *testing.T) (*Server, ateapi.ControlClient, *ateapi.ObjectRef, string, Paths) {
	t.Helper()
	s, c := fixture(t, Config{
		Workers: map[string]map[string]string{"a": nil, "b": nil},
		Templates: map[string]Template{"test": {Command: []string{
			"sh", "-c", `n=0; while :; do n=$((n+1)); printf '%s %s\n' "$$" "$n" >> "$ATEFAKE_VOLUME/writer-$$"; sleep .02; done`,
		}}},
	})
	ref, uid := actor(t, c, nil)
	r, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	if node := r.GetActor().GetStatus().GetAssignedNode(); node != "a" {
		t.Fatalf("initial node = %q, want a", node)
	}
	paths, err := s.Paths(ref)
	must(t, err)
	return s, c, ref, uid, paths
}

func waitWriters(t *testing.T, dir string, count int, advancing []string) []string {
	t.Helper()
	before := make(map[string]int64, len(advancing))
	for _, name := range advancing {
		info, err := os.Stat(filepath.Join(dir, name))
		must(t, err)
		before[name] = info.Size()
	}
	var writers []string
	if !eventually(func() bool {
		entries, err := os.ReadDir(dir)
		must(t, err)
		writers = writers[:0]
		active := 0
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), "writer-") {
				continue
			}
			writers = append(writers, entry.Name())
			if size, ok := before[entry.Name()]; ok {
				info, err := entry.Info()
				must(t, err)
				if info.Size() > size {
					active++
				}
			}
		}
		return len(writers) == count && active == len(advancing)
	}) {
		t.Fatalf("expected %d writers in %s with these writers still advancing: %v", count, dir, advancing)
	}
	return writers
}

func writerPID(t *testing.T, path string) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(path), "writer-"))
	must(t, err)
	return pid
}

func assertWriterExited(t *testing.T, path string) {
	t.Helper()
	if pid := writerPID(t, path); !exited(pid) {
		t.Fatalf("writer %s: process %d still exists after its process was stopped", path, pid)
	}
}

func assertWriterFrozen(t *testing.T, path string) {
	t.Helper()
	if pid := writerPID(t, path); !frozen(t, pid) {
		t.Fatalf("writer %s: process %d is not frozen", path, pid)
	}
}

func TestSuspendRefusesUnreachableNode(t *testing.T) {
	s, c, ref, uid, paths := runningWriter(t)
	old := waitWriters(t, paths.Volume, 1, nil)
	must(t, s.SetNodeError("a", status.Error(codes.Unavailable, "node down")))
	_, err := suspend(t.Context(), c, ref, uid)
	code(t, err, codes.Unavailable)
	st := readActor(t, c, ref).GetStatus()
	if st.GetState() != suspending || st.GetWorkerAssignment().GetWorker().GetName() != "a" {
		t.Fatalf("suspend lost its assignment: %s", st)
	}
	waitWriters(t, paths.Volume, 1, old)
	_, err = c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
	code(t, err, codes.FailedPrecondition)
	must(t, s.SetNodeError("a", nil))
	result, err := suspend(t.Context(), c, ref, uid)
	must(t, err)
	if result.GetActor().GetStatus().GetState() != suspended {
		t.Fatal(result)
	}
	assertWriterFrozen(t, filepath.Join(paths.Volume, old[0]))
}

func TestResumeRespectsPinnedSnapshotNode(t *testing.T) {
	for _, row := range []struct {
		name                string
		gone, durable, move bool
		want                codes.Code
		state               ateapi.ActorState
		ended               bool
	}{
		{"unreachable pinned", false, false, false, codes.Unavailable, resuming, false},
		{"unreachable moving local only", false, false, true, codes.Unavailable, suspended, false},
		{"unreachable moving durable", false, true, true, codes.OK, running, false},
		{"gone local only", true, false, false, codes.FailedPrecondition, crashed, true},
		{"gone durable", true, true, false, codes.OK, running, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, c, ref, uid, paths := runningWriter(t)
			old := waitWriters(t, paths.Volume, 1, nil)
			if row.durable {
				_, err := suspend(t.Context(), c, ref, uid)
				must(t, err)
			} else {
				_, err := c.SuspendActor(t.Context(), &ateapi.SuspendActorRequest{Actor: ref})
				must(t, err)
			}
			if row.move {
				_, err := c.DrainWorker(t.Context(), &ateapi.DrainWorkerRequest{Worker: &ateapi.ObjectRef{Name: "a"}})
				must(t, err)
			}
			if row.gone {
				must(t, s.SetNodeGone("a"))
			} else {
				must(t, s.SetNodeError("a", status.Error(codes.Unavailable, "node down")))
			}
			_, err := resume(t.Context(), c, ref, uid)
			code(t, err, row.want)
			st := readActor(t, c, ref).GetStatus()
			if st.GetState() != row.state {
				t.Fatalf("resume left %s, want %s", st.GetState(), row.state)
			}
			switch {
			case row.want == codes.OK:
				if st.GetAssignedNode() != "b" {
					t.Fatal(st)
				}
				waitWriters(t, paths.Volume, 1, old)
			case row.ended:
				assertWriterExited(t, filepath.Join(paths.Volume, old[0]))
			default:
				assertWriterFrozen(t, filepath.Join(paths.Volume, old[0]))
			}
		})
	}
}

func TestDeleteUnreachableActorKeepsRecordAndWriter(t *testing.T) {
	s, c, ref, uid, paths := runningWriter(t)
	old := waitWriters(t, paths.Volume, 1, nil)
	req := &ateapi.DeleteActorRequest{Actor: ref, Options: &ateapi.DeleteOptions{Uid: uid}}
	must(t, s.SetNodeError("a", status.Error(codes.Unavailable, "node down")))
	_, err := c.DeleteActor(t.Context(), req)
	code(t, err, codes.Unavailable)
	if st := readActor(t, c, ref).GetStatus(); st.GetState() != deleting || st.GetAssignedNode() != "a" {
		t.Fatal(st)
	}
	waitWriters(t, paths.Volume, 1, old)
	must(t, s.SetNodeGone("a"))
	_, err = c.DeleteWorker(t.Context(), &ateapi.DeleteWorkerRequest{Worker: &ateapi.ObjectRef{Name: "a"}})
	must(t, err)
	if st := readActor(t, c, ref).GetStatus(); st.GetState() != deleting || st.GetAssignedNode() != "a" || st.GetWorkerAssignment() != nil {
		t.Fatalf("worker deletion did not leave the actor deleting and unassigned: %s", st)
	}
	waitWriters(t, paths.Volume, 1, old)
	_, err = c.DeleteActor(t.Context(), req)
	must(t, err)
	_, err = c.GetActor(t.Context(), &ateapi.GetActorRequest{Actor: ref})
	code(t, err, codes.NotFound)
	waitWriters(t, paths.Volume, 1, old)
	must(t, s.Close())
	_, err = os.Stat(paths.Volume)
	if !os.IsNotExist(err) {
		t.Fatalf("deleted actor volume still present after Close: %v", err)
	}
}

func TestTerminationSparesActorResumedOnAnotherWorker(t *testing.T) {
	s, c := fixture(t, Config{
		Workers: map[string]map[string]string{"a": nil, "b": nil},
		Templates: map[string]Template{"test": {Command: []string{
			"sh", "-c", `trap '' TERM; n=0; while :; do n=$((n+1)); printf '%s %s\n' "$$" "$n" >> "$ATEFAKE_VOLUME/writer-$$"; sleep .02; done`,
		}}},
	})
	expire := controlBudget(s)
	ref, uid := actor(t, c, nil)
	first, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	if node := first.GetActor().GetStatus().GetAssignedNode(); node != "a" {
		t.Fatalf("initial node = %q, want a", node)
	}
	paths, err := s.Paths(ref)
	must(t, err)
	writer := waitWriters(t, paths.Volume, 1, nil)
	_, err = s.TerminateWorker("a")
	must(t, err)
	_, err = suspend(t.Context(), c, ref, uid)
	must(t, err)
	moved, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	if node := moved.GetActor().GetStatus().GetAssignedNode(); node != "b" {
		t.Fatalf("resumed on %q, want b", node)
	}
	expire()
	waitShutdown(t, s)
	if st := readActor(t, c, ref).GetStatus(); st.GetState() != running || st.GetWorkerAssignment().GetWorker().GetName() != "b" {
		t.Fatalf("old worker's shutdown changed the actor resumed on b: %s", st)
	}
	s.mu.Lock()
	alive := s.actors[refID(ref)].proc != nil
	s.mu.Unlock()
	if !alive {
		t.Fatal("old worker's shutdown stopped the process of the actor resumed on b")
	}
	waitWriters(t, paths.Volume, 1, writer)
}

func TestTerminationSparesAnExecutionThatAnotherNodeKept(t *testing.T) {
	s, c := fixture(t, Config{
		Workers: map[string]map[string]string{"a": nil, "b": nil},
		Templates: map[string]Template{"test": {Command: []string{
			"sh", "-c", `trap '' TERM; n=0; while :; do n=$((n+1)); printf '%s %s\n' "$$" "$n" >> "$ATEFAKE_VOLUME/writer-$$"; sleep .02; done`,
		}}},
	})
	expire := controlBudget(s)
	ref, uid := actor(t, c, nil)
	_, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	paths, err := s.Paths(ref)
	must(t, err)
	writer := waitWriters(t, paths.Volume, 1, nil)
	_, err = s.TerminateWorker("a")
	must(t, err)
	_, err = suspend(t.Context(), c, ref, uid)
	must(t, err)
	moved, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	if node := moved.GetActor().GetStatus().GetAssignedNode(); node != "b" {
		t.Fatalf("resumed on %q, want b", node)
	}
	must(t, s.SetNodeGone("b"))
	_, err = c.DeleteWorker(t.Context(), &ateapi.DeleteWorkerRequest{Worker: &ateapi.ObjectRef{Name: "b"}})
	must(t, err)
	_, err = c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
	must(t, err)
	waitWriters(t, paths.Volume, 1, writer)
	expire()
	waitShutdown(t, s)
	waitWriters(t, paths.Volume, 1, writer)
}

func TestTerminationEndsAtItsBudget(t *testing.T) {
	const budget = 500 * time.Millisecond
	s, c := fixture(t, Config{
		TerminationBudget: budget,
		Templates: map[string]Template{"test": {Command: []string{
			"sh", "-c", `trap '' TERM; n=0; while :; do n=$((n+1)); printf '%s %s\n' "$$" "$n" >> "$ATEFAKE_VOLUME/writer-$$"; sleep .02; done`,
		}}},
	})
	ref, uid := actor(t, c, nil)
	_, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	paths, err := s.Paths(ref)
	must(t, err)
	writer := waitWriters(t, paths.Volume, 1, nil)
	signaled := time.Now()
	_, err = s.TerminateWorker("local")
	must(t, err)
	waitShutdown(t, s)
	if waited := time.Since(signaled); waited < budget {
		t.Fatalf("shutdown ended after %s, before its %s budget", waited, budget)
	}
	if st := readActor(t, c, ref).GetStatus(); st.GetState() != crashed || st.GetWorkerAssignment() != nil {
		t.Fatalf("shutdown did not crash the actor at the end of its budget: %s", st)
	}
	assertWriterExited(t, filepath.Join(paths.Volume, writer[0]))
}

func TestAsyncSuspendKeepsLastCompletedSnapshot(t *testing.T) {
	pending, completed := ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_PENDING, ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED
	for _, row := range []struct {
		name     string
		complete bool
		fidelity ateapi.SnapshotFidelity
	}{
		{"pending upload reverts to the earlier generation and ends the newer execution", false, ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES},
		{"completed upload reverts to itself and keeps the frozen execution", true, ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, c, ref, uid, paths := runningWriter(t)
			writer := waitWriters(t, paths.Volume, 1, nil)
			first, err := suspend(t.Context(), c, ref, uid)
			must(t, err)
			earlier := first.GetActor().GetStatus().GetSnapshots()
			if len(earlier) != 1 || earlier[0].GetDurableSnapshot().GetState() != completed {
				t.Fatalf("synchronous suspend did not record one completed snapshot: %s", first.GetActor().GetStatus())
			}
			_, err = resume(t.Context(), c, ref, uid)
			must(t, err)
			second, err := c.SuspendActor(t.Context(), &ateapi.SuspendActorRequest{Actor: ref, Options: &ateapi.SuspendOptions{Uid: uid}})
			must(t, err)
			st := second.GetActor().GetStatus()
			var kept, newest *ateapi.Snapshot
			for _, snap := range st.GetSnapshots() {
				switch snap.GetUuid() {
				case earlier[0].GetUuid():
					kept = snap
				default:
					newest = snap
				}
			}
			if len(st.GetSnapshots()) != 2 || kept.GetDurableSnapshot().GetState() != completed || kept.GetLocality() != "" ||
				newest.GetGeneration() <= kept.GetGeneration() || newest.GetDurableSnapshot().GetState() != pending || newest.GetLocality() != "a" {
				t.Fatalf("asynchronous suspend did not keep the completed generation beside its pending one on a: %s", st)
			}
			want := kept.GetUuid()
			if row.complete {
				must(t, s.CompleteSnapshot(ref))
				want = newest.GetUuid()
			}
			reverted, err := c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref, Options: &ateapi.RevertActorRequest_Options{Uid: uid}})
			must(t, err)
			snaps := reverted.GetActor().GetStatus().GetSnapshots()
			if len(snaps) != 1 || snaps[0].GetUuid() != want || snaps[0].GetDurableSnapshot().GetState() != completed || snaps[0].GetLocality() != "" || snaps[0].GetFidelity() != row.fidelity {
				t.Fatalf("revert did not return to the latest completed generation %s with fidelity %s: %s", want, row.fidelity, reverted.GetActor().GetStatus())
			}
			if row.complete {
				assertWriterFrozen(t, filepath.Join(paths.Volume, writer[0]))
			} else {
				assertWriterExited(t, filepath.Join(paths.Volume, writer[0]))
			}
			_, err = resume(t.Context(), c, ref, uid)
			must(t, err)
			if row.complete {
				waitWriters(t, paths.Volume, 1, writer)
				return
			}
			fresh := slices.DeleteFunc(waitWriters(t, paths.Volume, 2, nil), func(name string) bool { return name == writer[0] })
			waitWriters(t, paths.Volume, 2, fresh)
		})
	}
}

func TestResumeOnAnotherNodeDetachesPendingSnapshot(t *testing.T) {
	pending, completed := ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_PENDING, ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED
	for _, row := range []struct {
		name     string
		move     bool
		node     string
		storage  ateapi.SnapshotStorageState
		locality string
	}{
		{"same node keeps the local copy", false, "a", pending, "a"},
		{"another node gets the durable copy", true, "b", completed, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, c, ref, uid, paths := runningWriter(t)
			writer := waitWriters(t, paths.Volume, 1, nil)
			suspended, err := c.SuspendActor(t.Context(), &ateapi.SuspendActorRequest{Actor: ref, Options: &ateapi.SuspendOptions{Uid: uid}})
			must(t, err)
			snapshot := suspended.GetActor().GetStatus().GetSnapshots()[0].GetUuid()
			if row.move {
				_, err := c.DrainWorker(t.Context(), &ateapi.DrainWorkerRequest{Worker: &ateapi.ObjectRef{Name: "a"}})
				must(t, err)
			}
			r, err := resume(t.Context(), c, ref, uid)
			must(t, err)
			st := r.GetActor().GetStatus()
			if st.GetAssignedNode() != row.node || len(st.GetSnapshots()) != 1 {
				t.Fatalf("resume on %s: %s", row.node, st)
			}
			snap := st.GetSnapshots()[0]
			if snap.GetUuid() != snapshot || snap.GetDurableSnapshot().GetState() != row.storage || snap.GetLocality() != row.locality || snap.GetFidelity() != ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY {
				t.Fatalf("snapshot after resume on %s = %s, want storage %s, locality %q and fidelity MEMORY", row.node, snap, row.storage, row.locality)
			}
			waitWriters(t, paths.Volume, 1, writer)
		})
	}
}

func TestListActorsFiltersAndPages(t *testing.T) {
	_, c := fixture(t, Config{})
	for _, ref := range []*ateapi.ObjectRef{{Atespace: "x", Name: "b"}, {Atespace: "x", Name: "a"}, {Atespace: "y", Name: "c"}, {Atespace: "x", Name: "c"}} {
		_, err := c.CreateActor(t.Context(), &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
			Metadata:      &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: ref.Name},
			ActorTemplate: &ateapi.ObjectRef{Atespace: "test", Name: "test"},
		}})
		must(t, err)
	}
	names := func(r *ateapi.ListActorsResponse) []string {
		var out []string
		for _, a := range r.GetActors() {
			out = append(out, a.GetMetadata().GetAtespace()+"/"+a.GetMetadata().GetName())
		}
		return out
	}
	all, err := c.ListActors(t.Context(), &ateapi.ListActorsRequest{})
	must(t, err)
	if got := names(all); len(got) != 4 || all.GetNextPageToken() != "" {
		t.Fatalf("all actors: %v, next page %q", got, all.GetNextPageToken())
	}
	var paged []string
	token := ""
	for page := 0; page == 0 || token != ""; page++ {
		r, err := c.ListActors(t.Context(), &ateapi.ListActorsRequest{Atespace: "x", Options: &ateapi.ListOptions{PageSize: 2, PageToken: token}})
		must(t, err)
		token = r.GetNextPageToken()
		if page == 0 && (len(r.GetActors()) > 2 || token == "") {
			t.Fatalf("first page of two in atespace x: %v, next page %q", names(r), token)
		}
		if page > 3 {
			t.Fatalf("atespace x still pages after %d pages", page)
		}
		paged = append(paged, names(r)...)
	}
	slices.Sort(paged)
	if want := []string{"x/a", "x/b", "x/c"}; !slices.Equal(paged, want) {
		t.Fatalf("atespace x by pages of two: %v, want %v", paged, want)
	}
	_, err = c.ListActors(t.Context(), &ateapi.ListActorsRequest{Options: &ateapi.ListOptions{PageToken: "bogus"}})
	code(t, err, codes.InvalidArgument)
}

// A suspend's snapshot names the UID of the template its process booted under, as the fork's
// suspend stamps actor_template_uid: each template has its own UID, and a later suspend under the
// same template names the same UID.
func TestASnapshotNamesTheUIDOfTheTemplateItsProcessBootedUnder(t *testing.T) {
	_, c := fixture(t, Config{Templates: map[string]Template{"test": {Command: []string{"sleep", "60"}}, "other": {Command: []string{"sleep", "60"}}}})
	ref, uid := actor(t, c, nil)
	snapshotUID := func() string {
		t.Helper()
		_, err := resume(t.Context(), c, ref, uid)
		must(t, err)
		suspended, err := suspend(t.Context(), c, ref, uid)
		must(t, err)
		var latest *ateapi.Snapshot
		for _, snap := range suspended.GetActor().GetStatus().GetSnapshots() {
			if snap.GetGeneration() > latest.GetGeneration() {
				latest = snap
			}
		}
		if latest.GetActorTemplateUid() == "" {
			t.Fatalf("the suspend's snapshot names no template UID: %v", suspended.GetActor().GetStatus().GetSnapshots())
		}
		return latest.GetActorTemplateUid()
	}
	first := snapshotUID()
	if again := snapshotUID(); again != first {
		t.Fatalf("two suspends under one template name the template UIDs %s and %s", first, again)
	}
	_, _, err := updateActor(t, c, ref, func(a *ateapi.Actor) { a.ActorTemplate.Name = "other" })
	must(t, err)
	if other := snapshotUID(); other == first {
		t.Fatalf("a suspend under another template names the first template's UID %s", first)
	}
}
