package actors

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/atefake"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
)

func TestMain(m *testing.M) { os.Exit(testpg.Main("actor_suspend", m.Run)) }

// The owner uses its real client adapter. The fake receives and checks the
// same UID guards and stops/resumes a real process, without a remote worker.
type suspendClient struct {
	ateapi.ControlClient
	fake              *atefake.Server
	suspends, resumes atomic.Int64
}

func (c *suspendClient) GetActor(ctx context.Context, req *ateapi.GetActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	return c.fake.GetActor(ctx, req)
}

func (c *suspendClient) SuspendActor(ctx context.Context, req *ateapi.SuspendActorRequest, _ ...grpc.CallOption) (*ateapi.SuspendActorResponse, error) {
	c.suspends.Add(1)
	return c.fake.SuspendActor(ctx, req)
}

func (c *suspendClient) ResumeActor(ctx context.Context, req *ateapi.ResumeActorRequest, _ ...grpc.CallOption) (*ateapi.ResumeActorResponse, error) {
	c.resumes.Add(1)
	return c.fake.ResumeActor(ctx, req)
}

func (c *suspendClient) DeleteActor(ctx context.Context, req *ateapi.DeleteActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	return c.fake.DeleteActor(ctx, req)
}

func (c *suspendClient) RevertActor(ctx context.Context, req *ateapi.RevertActorRequest, _ ...grpc.CallOption) (*ateapi.RevertActorResponse, error) {
	return c.fake.RevertActor(ctx, req)
}

func (c *suspendClient) CreateActor(ctx context.Context,req *ateapi.CreateActorRequest,_ ...grpc.CallOption)(*ateapi.Actor,error){
	return c.fake.CreateActor(ctx,req)
}

type suspendRig struct {
	t             *testing.T
	ctx           context.Context
	rt            *Runtime
	client        *suspendClient
	initial       store.ActorOwnerRecord
	procFile, pid string
	frames        chan string
}

func newSuspendRig(t *testing.T, freezes, background, parkAck bool, beforeReply func(shimwire.Frame)) *suspendRig {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	t.Cleanup(cancel)
	st := testpg.CloneStore(t, "actor_suspend")
	const project, space = "test", "legion-test"
	key := store.ActorOwnerKey{Project: project, Kind: "controller", Key: project}
	f, err := atefake.New(atefake.Config{StateDir: t.TempDir(),
		Templates: map[string]atefake.Template{"test": {Command: []string{"sh", "-c", `printf '%s\n' "$$" > process-id; exec sleep 600`}}},
		Workers:   map[string]map[string]string{"worker": {}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	initial, err := st.ReserveActorOwner(ctx, store.ActorOwnerRecord{Key: key, Atespace: space, ActorName: "test-suspend", IntendedState: "running", TransitionID: "fixture-start", Phase: "create", LauncherGeneration: 1, RecoveryGeneration: 1})
	if err != nil {
		t.Fatal(err)
	}
	ref := &ateapi.ObjectRef{Atespace: space, Name: initial.ActorName}
	a, err := f.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: &ateapi.Actor{Metadata: &ateapi.ResourceMetadata{Atespace: space, Name: ref.Name}, ActorTemplate: &ateapi.ObjectRef{Atespace: space, Name: "test"}}})
	if err != nil {
		t.Fatal(err)
	}
	next := initial
	next.ActorUID, next.TransitionID, next.Phase = a.GetMetadata().GetUid(), "", ""
	if err := st.ChangeActorOwner(ctx, initial, next); err != nil {
		t.Fatal(err)
	}
	initial, err = st.ActorOwner(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.ResumeActor(ctx, &ateapi.ResumeActorRequest{Actor: ref, Options: &ateapi.ResumeActorRequest_Options{Uid: initial.ActorUID}}); err != nil {
		t.Fatal(err)
	}
	paths, err := f.Paths(ref)
	if err != nil {
		t.Fatal(err)
	}
	procFile := filepath.Join(paths.Volume, "process-id")
	pid := testwait.Until(t, "the original actor process to write its PID", func() (string, bool) {
		value, err := os.ReadFile(procFile)
		return string(value), err == nil && len(value) > 0
	})
	client := &suspendClient{fake: f}
	rt := &Runtime{client: client, store: st, project: project, atespace: space,
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), turns: make(map[store.ActorOwnerKey]*actorTurn),
		opts: Options{RoleList: func(store.ActorOwnerRecord) []claim.Role { return []claim.Role{claim.RoleController} },
			ResolveLauncher: func(ctx context.Context, _ shimwire.LauncherHello) (store.ActorOwnerRecord, error) {
				return st.ActorOwner(ctx, key)
			}}}
	frames := make(chan string, 24)
	// Exercise the real daemon frame path. The stand-in answers the launcher
	// seams without needing a delegated cgroup on the PostgreSQL runner.
	hello := shimwire.LauncherHello{Role: string(claim.RoleController), Sandbox: initial.ActorName, PodUID: initial.ActorUID, LauncherID: "fixture-launcher-process", Build: "fixture-launcher-build", Freezes: freezes}
	handler, _, reason := rt.LauncherResolver()(hello)
	if handler == nil || reason != "" {
		t.Fatalf("launcher refused: %s", reason)
	}
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	launcher, err := rt.Launcher(ctx, initial)
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan error, 1)
	go func() { ready <- serveSuspendLauncher(peer, frames, background, parkAck, beforeReply) }()
	go func() { <-ctx.Done(); _ = peer.Close() }()
	if _, err := launcher.wait(ctx, claim.RoleController); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = peer.Close()
		if err := <-ready; err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
			t.Error(err)
		}
	})
	return &suspendRig{t: t, ctx: ctx, rt: rt, client: client, initial: initial, procFile: procFile, pid: pid, frames: frames}
}

func serveSuspendLauncher(peer net.Conn, frames chan<- string, background, parkAck bool, beforeReply func(shimwire.Frame)) error {
	read, write := shimwire.NewReader(peer), shimwire.NewWriter(peer)
	if err := write.WriteFrame(shimwire.LauncherState{}); err != nil {
		return err
	}
	var nonce string
	for {
		line, err := read.ReadLine()
		if err != nil {
			return err
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return err
		}
		frames <- frame.FrameType()
		if beforeReply != nil {
			beforeReply(frame)
		}
		var response shimwire.Frame
		switch f := frame.(type) {
		case shimwire.LauncherAdmission:
			response = shimwire.LauncherAdmissionResult{TransitionID: f.TransitionID, Closed: f.Closed,
				Background: f.Closed && background, PresenceReleased: f.ReleasePresence && parkAck}
		case shimwire.LauncherNonce:
			if f.Value != nil {
				nonce = *f.Value
			}
			response = shimwire.LauncherNonceResult{ID: f.ID, Value: nonce}
		case shimwire.LauncherFreeze:
			response = shimwire.LauncherTransitionResult{TransitionID: f.TransitionID, Command: frame.FrameType()}
		case shimwire.LauncherThaw:
			response = shimwire.LauncherTransitionResult{TransitionID: f.TransitionID, Command: frame.FrameType()}
		case shimwire.WorkspaceWork:
			response = shimwire.WorkspaceWorkResult{ID: f.ID, OK: true, AllHeads: f.AllHeads, Head: strings.Repeat("c", 40), Count: 1}
		default:
			return errors.New("unexpected launcher frame: " + frame.FrameType())
		}
		if err := write.WriteFrame(response); err != nil {
			return err
		}
	}
}

func (r *suspendRig) wake() {
	r.t.Helper()
	if err := r.rt.UpdateActorOwner(r.ctx, func(ctx context.Context, tx pgx.Tx) error {
		owed, err := store.RecordActorWake(ctx, tx, r.initial.Key)
		if err == nil && !owed {
			return errors.New("the in-progress transition discarded a wake")
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *suspendRig) counts(suspends, resumes int64) {
	r.t.Helper()
	if s, w := r.client.suspends.Load(), r.client.resumes.Load(); s != suspends || w != resumes {
		r.t.Fatalf("SuspendActor calls=%d ResumeActor calls=%d, want %d/%d", s, w, suspends, resumes)
	}
}

func (r *suspendRig) checkRunning() {
	r.t.Helper()
	held, err := r.rt.ActorOwner(r.ctx, r.initial.Key)
	if err != nil || held.Phase != "" || held.OwedWake || held.IntendedState != "running" || held.ActorUID != r.initial.ActorUID {
		r.t.Fatalf("owner after wake: %+v, %v", held, err)
	}
	pid, err := os.ReadFile(r.procFile)
	if err != nil || string(pid) != r.pid {
		r.t.Fatalf("the actor did not keep its process: original %q now %q, %v", r.pid, pid, err)
	}
}

func TestActorWakeAfterHandBackBeforeFreezeCancelsTheSuspend(t *testing.T) {
	parked, release := make(chan struct{}), make(chan struct{})
	r := newSuspendRig(t, true, false, true, func(frame shimwire.Frame) {
		if f, ok := frame.(shimwire.LauncherAdmission); ok && f.ReleasePresence {
			close(parked)
			<-release
		}
	})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	done := make(chan error, 1)
	go func() { done <- r.rt.SuspendPlace(r.ctx, r.initial.Key, SuspendOptions{}) }()
	select {
	case <-parked:
	case <-r.ctx.Done():
		t.Fatal("role never reached its hand-back")
	}
	r.wake()
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r.counts(0, 0)
	r.checkRunning()
	for len(r.frames) > 0 {
		if <-r.frames == shimwire.TypeLauncherFreeze {
			t.Fatal("freeze was sent after the wake won")
		}
	}
}

func TestActorWakeDuringAndAfterSuspendResumesOnlyOnce(t *testing.T) {
	for _, where := range []string{"in-flight", "saved", "lost suspend reply"} {
		t.Run(where, func(t *testing.T) {
			r := newSuspendRig(t, true, false, true, nil)
			if where == "in-flight" {
				barrier := r.client.fake.Hold("SuspendActor")
				defer barrier.Release()
				done := make(chan error, 1)
				go func() { done <- r.rt.SuspendPlace(r.ctx, r.initial.Key, SuspendOptions{}) }()
				select {
				case <-barrier.Entered():
				case <-r.ctx.Done():
					t.Fatal("never entered SuspendActor")
				}
				r.wake()
				r.counts(1, 0)
				barrier.Release()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			} else {
				if where == "lost suspend reply" {
					r.client.fake.LoseReplyAfterCommit("SuspendActor")
				}
				err := r.rt.SuspendPlace(r.ctx, r.initial.Key, SuspendOptions{})
				if (err != nil) != (where == "lost suspend reply") {
					t.Fatalf("unexpected initial suspend: %v", err)
				}
				r.counts(1, 0)
				r.wake()
				if handled, err := r.rt.ReconcileSuspend(r.ctx, r.initial.Key); err != nil || !handled {
					t.Fatalf("reconcile: handled=%t err=%v", handled, err)
				}
			}
			if err := r.rt.ResumePlace(r.ctx, r.initial.Key); err != nil {
				t.Fatal(err)
			}
			r.counts(1, 1)
			r.checkRunning()
		})
	}
}

func TestActorSuspendKeepsOldOrBusyLauncherRunning(t *testing.T) {
	for _, tc := range []struct {
		name                string
		freezes, background bool
	}{{"old", false, false}, {"background work", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSuspendRig(t, tc.freezes, tc.background, true, nil)
			err := r.rt.SuspendPlace(r.ctx, r.initial.Key, SuspendOptions{})
			if !errors.Is(err, ErrSuspendHeld) {
				t.Fatalf("suspend=%v, want held", err)
			}
			if !tc.freezes && (!strings.Contains(err.Error(), "fixture-launcher-build") || len(r.frames) != 0) {
				t.Fatalf("old launcher refusal=%v, sent %d frames", err, len(r.frames))
			}
			r.counts(0, 0)
			r.checkRunning()
		})
	}
}

func TestActorSuspendRefusesFreezeOnlyLauncherParkAcknowledgement(t *testing.T) {
	r := newSuspendRig(t, true, false, false, nil)
	err := r.rt.SuspendPlace(r.ctx, r.initial.Key, SuspendOptions{})
	if !errors.Is(err, ErrSuspendHeld) || !strings.Contains(err.Error(), "presence") {
		t.Fatalf("a freeze-only launcher must acknowledge the role's presence release: %v", err)
	}
	r.counts(0, 0)
	for len(r.frames) != 0 {
		if <-r.frames == shimwire.TypeLauncherFreeze {
			t.Fatal("an old admission acknowledgement let a freeze through")
		}
	}
	r.checkRunning()
}
