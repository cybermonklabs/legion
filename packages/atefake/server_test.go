package atefake

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func fixture(t *testing.T, cfg Config) (*Server, ateapi.ControlClient) {
	t.Helper()
	cfg.StateDir = t.TempDir()
	if cfg.Templates == nil {
		cfg.Templates = map[string]Template{"test": {Command: []string{"sleep", "60"}}}
	}
	s, err := New(cfg)
	must(t, err)
	t.Cleanup(func() { must(t, s.Close()) })
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	g := grpc.NewServer()
	s.Register(g)
	go func() { _ = g.Serve(l) }()
	t.Cleanup(g.Stop)
	conn, err := grpc.NewClient(l.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	must(t, err)
	t.Cleanup(func() { must(t, conn.Close()) })
	return s, ateapi.NewControlClient(conn)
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

func actor(t *testing.T, c ateapi.ControlClient, selector map[string]string) (*ateapi.ObjectRef, string) {
	t.Helper()
	ref := &ateapi.ObjectRef{Atespace: "test", Name: "counter"}
	a, err := c.CreateActor(t.Context(), &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
		Metadata:       &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: ref.Name},
		ActorTemplate:  &ateapi.ObjectRef{Atespace: "test", Name: "test"},
		WorkerSelector: &ateapi.Selector{MatchLabels: selector},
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
	_, c := fixture(t, Config{})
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
	_, err = resume(t.Context(), c, ref, uid)
	must(t, err)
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
	if !executionStopped(t, pid) || !executionStopped(t, childPID) {
		t.Fatalf("suspend left PID 1 (%d) or its descendant (%d) able to run", pid, childPID)
	}
	_, frozen := waitCounter(t, counter, 3)
	_, childFrozen := waitCounter(t, child, 3)
	_, err = resume(t.Context(), c, ref, uid)
	must(t, err)
	after, value := waitCounter(t, counter, frozen+1)
	if after != pid || value < frozen+1 {
		t.Fatalf("lost memory: pid/value %d/%d -> %d/%d", pid, frozen, after, value)
	}
	if after, _ := waitCounter(t, child, childFrozen+1); after != childPID {
		t.Fatalf("descendant process changed across resume: %d -> %d", childPID, after)
	}
}

func waitCounter(t *testing.T, path string, minimum int) (int, int) {
	t.Helper()
	var pid, n int
	eventually(t, fmt.Sprintf("counter %s to reach %d", path, minimum), func() bool {
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		fields, _ := fmt.Sscanf(lines[len(lines)-1], "%d %d", &pid, &n)
		return fields == 2 && n >= minimum
	})
	return pid, n
}

// within ends shortly before the test binary's deadline, so a wait that never
// sees its event fails with its own message rather than the timeout panic.
func within(t *testing.T) context.Context {
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Until(deadline)/10))
		t.Cleanup(cancel)
	}
	return ctx
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	ctx := within(t)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for !done() {
		select {
		case <-ctx.Done():
			t.Fatalf("gave up waiting for %s", what)
		case <-tick.C:
		}
	}
}

func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-within(t).Done():
		t.Fatalf("gave up waiting for %s", what)
		panic("unreachable")
	}
}

// executionStopped reports whether the process can no longer run: it exited,
// a signal stopped it, or its cgroup is frozen.
func executionStopped(t *testing.T, pid int) bool {
	t.Helper()
	out, err := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
	state := strings.TrimSpace(string(out))
	if err != nil && state == "" {
		return true
	}
	must(t, err)
	if stoppedTask(state[0]) {
		return true
	}
	groups, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(groups), "\n") {
		if path, ok := strings.CutPrefix(line, "0::"); ok {
			events, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", path, "cgroup.events"))
			if err == nil && strings.Contains(string(events), "frozen 1\n") {
				return true
			}
		}
	}
	return false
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
			receive(t, gate.Entered(), method+" to reach the gate")
			cancel()
			code(t, <-done, codes.Canceled)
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
			receive(t, gate.Entered(), "resume to reach the gate")
			cancel()
			code(t, <-done, codes.Canceled)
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

// The expected codes follow the fork's ResumeActor, which refuses a CRASHED or
// DELETING actor before it takes the lease:
// https://github.com/sjawhar/substrate/blob/ef10c1dfc027/cmd/ateapi/internal/controlapi/workflow_resume.go#L86-L106
func TestHeldLifecycleRefusesSecondCaller(t *testing.T) {
	for _, row := range []struct {
		held string
		mid  ateapi.ActorState
		want codes.Code
	}{
		{"ResumeActor", resuming, codes.Aborted},
		{"DeleteActor", deleting, codes.FailedPrecondition},
	} {
		t.Run(row.held, func(t *testing.T) {
			s, c := fixture(t, Config{})
			ref, uid := actor(t, c, nil)
			gate := s.Hold(row.held)
			defer gate.Release()
			done := make(chan error, 1)
			go func() {
				var err error
				if row.held == "DeleteActor" {
					_, err = c.DeleteActor(t.Context(), &ateapi.DeleteActorRequest{Actor: ref, Options: &ateapi.DeleteOptions{Uid: uid}})
				} else {
					_, err = resume(t.Context(), c, ref, uid)
				}
				done <- err
			}()
			receive(t, gate.Entered(), row.held+" to reach the gate")
			_, err := resume(t.Context(), c, ref, uid)
			code(t, err, row.want)
			if state := readActor(t, c, ref).GetStatus().GetState(); state != row.mid {
				t.Fatalf("second call changed held state: %s", state)
			}
			gate.Release()
			must(t, receive(t, done, row.held+" to return"))
		})
	}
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
	_, err = c.CreateActorEgressPolicy(t.Context(), create)
	code(t, err, codes.AlreadyExists)
	saved, err = c.UpdateActorEgressPolicy(t.Context(), &ateapi.UpdateActorEgressPolicyRequest{Actor: ref, EgressPolicy: saved})
	must(t, err)
	got, err := c.GetActorEgressPolicy(t.Context(), &ateapi.GetActorEgressPolicyRequest{Actor: ref, Name: "default"})
	must(t, err)
	if got.GetMetadata().GetVersion() != 2 || got.GetMetadata().GetUid() != saved.GetMetadata().GetUid() {
		t.Fatal(got)
	}
	_, err = c.DeleteActorEgressPolicy(t.Context(), &ateapi.DeleteActorEgressPolicyRequest{Actor: ref, Name: "default"})
	must(t, err)
	_, err = c.GetActorEgressPolicy(t.Context(), &ateapi.GetActorEgressPolicyRequest{Actor: ref, Name: "default"})
	code(t, err, codes.NotFound)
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
	eventually(t, fmt.Sprintf("%s to hold %q", path, want), func() bool {
		data, _ := os.ReadFile(path)
		return string(data) == want
	})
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
		TerminationBudget: 400 * time.Millisecond,
		Workers:           map[string]map[string]string{"a": nil, "b": nil},
		Templates: map[string]Template{"test": {Command: []string{"sh", "-c",
			`trap 'echo term >> "$ATEFAKE_VOLUME/status"' TERM; echo ready > "$ATEFAKE_VOLUME/status"; n=0; while :; do n=$((n+1)); printf '%s %s\n' "$$" "$n" >> "$ATEFAKE_VOLUME/ticks"; sleep .01; done`,
		}}},
	})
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
	ticks := filepath.Join(paths.Volume, "ticks")
	drained, err := c.DrainWorker(t.Context(), &ateapi.DrainWorkerRequest{Worker: first})
	must(t, err)
	if drained.GetWorker().GetStatus().GetState() != ateapi.WorkerState_WORKER_STATE_DRAINING {
		t.Fatal(drained)
	}
	// The shell runs a trap before its next loop iteration, so two further
	// ticks show that a signal sent during the drain would already be logged.
	_, tick := waitCounter(t, ticks, 1)
	waitCounter(t, ticks, tick+2)
	statusText, err := os.ReadFile(file)
	must(t, err)
	if string(statusText) != "ready\n" {
		t.Fatalf("DrainWorker sent SIGTERM: %q", statusText)
	}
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
	terminated := terminate(t, s, first.GetName())
	waitText(t, file, "ready\nterm\n")
	receive(t, terminated, "the end of worker a's termination budget")
	if state := readActor(t, c, ref).GetStatus().GetState(); state != crashed {
		t.Fatalf("shutdown left the actor %s at the end of its budget, want CRASHED", state)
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
	assertWriterStopped(t, filepath.Join(paths.Volume, writer))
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
	receive(t, gate.Entered(), "suspend to reach the gate")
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
	assertWriterStopped(t, filepath.Join(paths.Volume, old[0]))
}

// ignoresTerm writes its process ID and a counter, and outlives SIGTERM.
var ignoresTerm = Template{Command: []string{
	"sh", "-c", `trap '' TERM; n=0; while :; do n=$((n+1)); printf '%s %s\n' "$$" "$n" >> "$ATEFAKE_VOLUME/writer-$$"; sleep .02; done`,
}}

func terminate(t *testing.T, s *Server, name string) <-chan struct{} {
	t.Helper()
	_, err := s.TerminateWorker(name)
	must(t, err)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workers[name].terminated
}

func TestTerminationStopsProcessOfDeletedWorker(t *testing.T) {
	for _, tc := range []struct {
		name         string
		failedRevert bool
	}{
		{name: "crashed"},
		{name: "failed revert", failedRevert: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c := fixture(t, Config{TerminationBudget: 200 * time.Millisecond, Templates: map[string]Template{"test": ignoresTerm}})
			ref, uid := actor(t, c, nil)
			_, err := resume(t.Context(), c, ref, uid)
			must(t, err)
			paths, err := s.Paths(ref)
			must(t, err)
			old := waitWriters(t, paths.Volume, 1, nil)
			terminated := terminate(t, s, "local")
			must(t, s.SetNodeError("local", status.Error(codes.Unavailable, "node stopped answering")))
			_, err = c.DeleteWorker(t.Context(), &ateapi.DeleteWorkerRequest{Worker: &ateapi.ObjectRef{Name: "local"}})
			must(t, err)
			if tc.failedRevert {
				if _, err := c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref}); status.Code(err) != codes.Unavailable {
					t.Fatalf("revert of a crashed actor on an unanswering node: got %v, want Unavailable", err)
				}
			}
			waitWriters(t, paths.Volume, 1, old)
			receive(t, terminated, "the end of the termination budget")
			if !executionStopped(t, writerPID(t, old[0])) {
				t.Fatal("termination budget ended without stopping the deleted worker's process")
			}
		})
	}
}

func TestTerminationSparesActorResumedOnAnotherWorker(t *testing.T) {
	s, c := fixture(t, Config{
		TerminationBudget: 200 * time.Millisecond,
		Workers:           map[string]map[string]string{"a": nil, "b": nil},
		Templates:         map[string]Template{"test": ignoresTerm},
	})
	ref, uid := actor(t, c, nil)
	_, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	paths, err := s.Paths(ref)
	must(t, err)
	old := waitWriters(t, paths.Volume, 1, nil)
	terminated := terminate(t, s, "a")
	_, err = suspend(t.Context(), c, ref, uid)
	must(t, err)
	moved, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	if node := moved.GetActor().GetStatus().GetAssignedNode(); node != "b" {
		t.Fatalf("resume after worker a's shutdown placed the actor on %q, want b", node)
	}
	receive(t, terminated, "the end of worker a's termination budget")
	if executionStopped(t, writerPID(t, old[0])) {
		t.Fatal("worker a's termination budget stopped the actor that runs on worker b")
	}
	if st := readActor(t, c, ref).GetStatus(); st.GetState() != running || st.GetWorkerAssignment().GetWorker().GetName() != "b" {
		t.Fatalf("worker a's shutdown changed the actor on b: %s", st)
	}
	waitWriters(t, paths.Volume, 1, old)
}

func TestTerminationKeepsMemoryOfActorSuspendedAfterSignal(t *testing.T) {
	s, c := fixture(t, Config{TerminationBudget: 200 * time.Millisecond, Templates: map[string]Template{"test": ignoresTerm}})
	ref, uid := actor(t, c, nil)
	_, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	paths, err := s.Paths(ref)
	must(t, err)
	old := waitWriters(t, paths.Volume, 1, nil)
	terminated := terminate(t, s, "local")
	_, err = suspend(t.Context(), c, ref, uid)
	must(t, err)
	receive(t, terminated, "the end of the termination budget")
	if !processExists(t, writerPID(t, old[0])) {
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
	both := waitWriters(t, paths.Volume, 2, old)
	waitWriters(t, paths.Volume, 2, both)
	must(t, s.Close())
	for _, writer := range both {
		assertWriterStopped(t, filepath.Join(paths.Volume, writer))
	}
}

func TestMissingNodeRestoresDurableMemory(t *testing.T) {
	s, c, ref, uid, paths := runningWriter(t)
	old := waitWriters(t, paths.Volume, 1, nil)[0]
	counter := filepath.Join(paths.Volume, old)
	pid, _ := waitCounter(t, counter, 3)
	_, err := suspend(t.Context(), c, ref, uid)
	must(t, err)
	_, frozen := waitCounter(t, counter, 3)
	must(t, s.SetNodeGone("a"))
	_, err = c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
	must(t, err)
	next, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	if node := next.GetActor().GetStatus().GetAssignedNode(); node != "b" {
		t.Fatalf("replacement node = %q, want b", node)
	}
	resumedPID, _ := waitCounter(t, counter, frozen+1)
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
	eventually(t, fmt.Sprintf("%d writers in %s with these writers still advancing: %v", count, dir, advancing), func() bool {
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
	})
	return writers
}

func writerPID(t *testing.T, name string) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(name), "writer-"))
	must(t, err)
	return pid
}

func processExists(t *testing.T, pid int) bool {
	t.Helper()
	out, _ := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
	state := strings.TrimSpace(string(out))
	return state != "" && state[0] != 'Z'
}

func assertWriterStopped(t *testing.T, path string) {
	t.Helper()
	if !executionStopped(t, writerPID(t, path)) {
		t.Fatalf("writer %s can still run after its process was stopped", path)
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
	assertWriterStopped(t, filepath.Join(paths.Volume, old[0]))
}

func TestResumeRespectsPinnedSnapshotNode(t *testing.T) {
	for _, row := range []struct {
		name                string
		gone, durable, move bool
		want                codes.Code
		state               ateapi.ActorState
	}{
		{"unreachable pinned", false, false, false, codes.Unavailable, resuming},
		{"unreachable moving local only", false, false, true, codes.Unavailable, suspended},
		{"unreachable moving durable", false, true, true, codes.OK, running},
		{"gone local only", true, false, false, codes.FailedPrecondition, crashed},
		{"gone durable", true, true, false, codes.OK, running},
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
			if row.want == codes.OK {
				if st.GetAssignedNode() != "b" {
					t.Fatal(st)
				}
				waitWriters(t, paths.Volume, 1, old)
			} else {
				assertWriterStopped(t, filepath.Join(paths.Volume, old[0]))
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
