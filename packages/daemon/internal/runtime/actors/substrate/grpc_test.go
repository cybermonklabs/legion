package substrate

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/atefake"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/resolver"
	"google.golang.org/grpc/resolver/manual"
	"google.golang.org/grpc/status"
)

const (
	space     = "legion-infra"
	issue     = "issue"
	next      = "issue-next"
	absentUID = "00000000-0000-4000-8000-000000000000"
)

type rig struct {
	s       *atefake.Server
	c       Client
	read    Reader
	control ateapi.ControlClient
}

func serve(t *testing.T, opts ...grpc.ServerOption) (*atefake.Server, string) {
	t.Helper()
	l, err := testport.ListenLoopback()
	must(t, err)
	return serveOn(t, l, opts...), l.Addr().String()
}

// serveOn serves atefake on l until the test ends.
func serveOn(t *testing.T, l net.Listener, opts ...grpc.ServerOption) *atefake.Server {
	t.Helper()
	s, err := atefake.New(atefake.Config{StateDir: t.TempDir(), Templates: map[string]atefake.Template{
		issue: {Command: []string{"sleep", "60"}, ExternalVolume: true},
		next:  {Command: []string{"sleep", "60"}, ExternalVolume: true},
	}})
	must(t, err)
	t.Cleanup(func() { must(t, s.Close()) })
	g := grpc.NewServer(opts...)
	s.Register(g)
	go func() { _ = g.Serve(l) }()
	t.Cleanup(g.Stop)
	return s
}

func fake(t *testing.T, opts ...grpc.ServerOption) rig {
	t.Helper()
	s, addr := serve(t, opts...)
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return rig{s: s, c: New(conn), read: NewReader(conn), control: ateapi.NewControlClient(conn)}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func is(t *testing.T, call string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("%s: got %v, want %v", call, err, want)
	}
}

// newRequestID is a lowercase UUID, version 4, as the owner records one before each create.
func newRequestID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func create(t *testing.T, c Client, name string) Actor {
	t.Helper()
	a, err := c.CreateActor(t.Context(), space, name, issue, newRequestID(t))
	must(t, err)
	return a
}

func state(t *testing.T, r Reader, ref Ref, want State) Actor {
	t.Helper()
	a, err := r.GetActor(t.Context(), ref)
	must(t, err)
	if a.State != want {
		t.Fatalf("%s/%s is %v, want %v", ref.Atespace, ref.Name, a.State, want)
	}
	return a
}

func method(info *grpc.UnaryServerInfo) string { return path.Base(info.FullMethod) }

func TestEachCallThroughAtefake(t *testing.T) {
	t.Parallel()
	f := fake(t)
	c, read := f.c, f.read
	ctx := t.Context()
	name := "infra-1-abcdefgh"
	id := newRequestID(t)
	created, err := c.CreateActor(ctx, space, name, issue, id)
	must(t, err)
	if created.Atespace != space || created.Name != name || created.UID == "" || created.Version == "" || created.Template != issue || created.State != StateSuspended {
		t.Fatalf("created %+v", created)
	}
	again, err := c.CreateActor(ctx, space, name, issue, id)
	must(t, err)
	if !reflect.DeepEqual(again, created) {
		t.Fatalf("a create with the first create's request ID = %+v, want the actor the first create made: %+v", again, created)
	}
	_, err = c.CreateActor(ctx, space, name, issue, newRequestID(t))
	is(t, "a create with another request ID", err, ErrExists)
	_, err = c.CreateActor(ctx, space, name, issue, "")
	is(t, "a create with no request ID", err, ErrNoRequestID)
	ref := created.Ref

	byName, err := read.GetActor(ctx, Ref{Atespace: space, Name: name})
	must(t, err)
	if byName.UID != ref.UID {
		t.Fatalf("get without UID: UID %q, want %q", byName.UID, ref.UID)
	}
	byUID := state(t, read, ref, StateSuspended)
	if !reflect.DeepEqual(byUID, created) {
		t.Fatalf("get with UID = %+v, want %+v", byUID, created)
	}
	listed, err := read.ListActors(ctx, space)
	must(t, err)
	if len(listed) != 1 || listed[0].UID != ref.UID {
		t.Fatalf("list = %+v", listed)
	}

	running, err := c.ResumeActor(ctx, ref)
	must(t, err)
	if running.State != StateRunning || running.ActivationUID == "" || len(running.Volumes) != 1 {
		t.Fatalf("resumed %+v", running)
	}
	suspended, err := c.SuspendActor(ctx, ref)
	must(t, err)
	if suspended.State != StateSuspended || suspended.ActivationUID != "" {
		t.Fatalf("suspended %+v", suspended)
	}
	reverted, err := c.RevertActor(ctx, ref)
	must(t, err)
	if reverted.State != StateSuspended {
		t.Fatalf("reverted %+v", reverted)
	}

	updated, err := c.UpdateActor(ctx, ref, reverted.Version, next)
	must(t, err)
	if updated.Template != next || updated.Version == reverted.Version {
		t.Fatalf("updated %+v from version %s", updated, reverted.Version)
	}
	if got := state(t, read, ref, StateSuspended); got.Template != next || got.Version != updated.Version {
		t.Fatalf("after update %+v", got)
	}
	_, err = c.UpdateActor(ctx, ref, reverted.Version, issue)
	if status.Code(err) != codes.Aborted || Answered(err) {
		t.Fatalf("update at a stale version = %v, want ABORTED, which is no answer", err)
	}

	must(t, c.DeleteActor(ctx, ref))
	_, err = read.GetActor(ctx, ref)
	is(t, "get after delete", err, ErrGone)
	listed, err = read.ListActors(ctx, space)
	must(t, err)
	if len(listed) != 0 {
		t.Fatalf("list after delete = %+v", listed)
	}
}

// Each Client method reaches the server, CreateActor alone with the preview header, and no call of
// the Client reads an actor: no GetActor and no ListActors reach the server, also not after a
// refusal (spec-live 216: the owner reads no actor's state). Control: the client of before this
// change read the actor around each policy write and after the NOT_FOUND of the last step.
func TestOnlyCreateActorSendsThePreviewHeader(t *testing.T) {
	t.Parallel()
	type rpc struct {
		method string
		header []string
	}
	var mu sync.Mutex
	var sent []rpc
	_, addr := serve(t, grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		mu.Lock()
		sent = append(sent, rpc{info.FullMethod, md.Get("ate-preview-allowed")})
		mu.Unlock()
		return handler(ctx, req)
	}))
	// The client interceptor runs on the goroutine that called the Client method, so the outermost
	// Client method on its stack is the one that the test invoked and that sent the call.
	client := reflect.TypeFor[Client]()
	clientMethod := map[string]string{}
	invoked := map[string]bool{}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			pcs := make([]uintptr, 64)
			frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
			outermost := ""
			for more := true; more; {
				var frame runtime.Frame
				frame, more = frames.Next()
				if name, ok := clientMethod[frame.Function]; ok {
					outermost = name
				}
			}
			invoked[outermost] = true
			return invoker(ctx, method, req, reply, cc, opts...)
		}))
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	c := New(conn)
	for i := range client.NumMethod() {
		m, _ := reflect.TypeOf(c).MethodByName(client.Method(i).Name)
		clientMethod[runtime.FuncForPC(m.Func.Pointer()).Name()] = m.Name
	}
	ctx := t.Context()
	var ref Ref
	var version string
	// needs names the Control calls that show that a step reaches its case; the header check
	// covers every call that arrives, and the check after the loop covers every Client method.
	steps := []struct {
		what  string
		call  func() error
		needs []string
	}{
		{"a create", func() error {
			a, err := c.CreateActor(ctx, space, "infra-30-abcdefgh", issue, newRequestID(t))
			ref = a.Ref
			return err
		}, []string{ateapi.Control_CreateActor_FullMethodName}},
		{"a resume", func() error {
			a, err := c.ResumeActor(ctx, ref)
			if err == nil && len(a.Volumes) != 1 {
				err = fmt.Errorf("an actor from a template with an external volume resumed with volumes %q, want one", a.Volumes)
			}
			return err
		}, nil},
		{"a policy write with no policy held", func() error { return c.PutEgressPolicy(ctx, ref, []Rule{exchangeRule()}) },
			[]string{ateapi.Control_CreateActorEgressPolicy_FullMethodName}},
		{"a policy write over the held policy", func() error { return c.PutEgressPolicy(ctx, ref, nil) },
			[]string{ateapi.Control_UpdateActorEgressPolicy_FullMethodName}},
		{"a suspend", func() error { _, err := c.SuspendActor(ctx, ref); return err }, nil},
		{"a revert", func() error {
			a, err := c.RevertActor(ctx, ref)
			version = a.Version
			return err
		}, nil},
		{"an update", func() error { _, err := c.UpdateActor(ctx, ref, version, next); return err }, nil},
		{"a read of the actor's work volume object", func() error {
			// atefake keeps no ExternalVolume object and answers Unimplemented: the call reaches the
			// server, which is what this test checks of it (TestExternalVolumeTakesTheVolumesOwnStatus
			// checks its answer).
			if _, err := c.ExternalVolume(ctx, space, ref.UID); status.Code(err) != codes.Unimplemented {
				return fmt.Errorf("ExternalVolume through atefake = %v, want atefake's Unimplemented", err)
			}
			return nil
		}, []string{ateapi.Control_GetExternalVolume_FullMethodName}},
		{"a delete", func() error { return c.DeleteActor(ctx, ref) }, nil},
		{"a suspend of the deleted actor", func() error {
			if _, err := c.SuspendActor(ctx, ref); !errors.Is(err, ErrGone) {
				return fmt.Errorf("SuspendActor of the deleted actor = %v, want ErrGone from its NOT_FOUND alone", err)
			}
			return nil
		}, []string{ateapi.Control_SuspendActor_FullMethodName}},
		{"a policy write for the deleted actor", func() error {
			if err := c.PutEgressPolicy(ctx, ref, nil); status.Code(err) != codes.FailedPrecondition {
				return fmt.Errorf("PutEgressPolicy for the deleted actor = %v, want the fork's FAILED_PRECONDITION for a parent that is not there", err)
			}
			return nil
		}, []string{ateapi.Control_CreateActorEgressPolicy_FullMethodName}},
	}
	for _, step := range steps {
		mu.Lock()
		sent = nil
		mu.Unlock()
		must(t, step.call())
		mu.Lock()
		got := slices.Clone(sent)
		mu.Unlock()
		for _, call := range got {
			want := []string(nil)
			if call.method == ateapi.Control_CreateActor_FullMethodName {
				want = []string{"true"}
			}
			if !slices.Equal(call.header, want) {
				t.Errorf("%s sent %s %q in %s, want %q", call.method, previewHeader, call.header, step.what, want)
			}
			if call.method == ateapi.Control_GetActor_FullMethodName || call.method == ateapi.Control_ListActors_FullMethodName {
				t.Errorf("%s sent %s, a read of an actor's state", step.what, call.method)
			}
		}
		for _, need := range step.needs {
			if !slices.ContainsFunc(got, func(call rpc) bool { return call.method == need }) {
				t.Errorf("%s reached the server as %v, with no %s", step.what, got, need)
			}
		}
	}
	for i := range client.NumMethod() {
		if name := client.Method(i).Name; !invoked[name] {
			t.Errorf("no call from Client.%s reached the server, so its header goes unchecked", name)
		}
	}
}

// volumeControl answers GetExternalVolume from its fields and records the volume it was asked for.
// Any other call panics on the nil embedded client.
type volumeControl struct {
	ateapi.ControlClient
	volume *ateapi.ExternalVolume
	err    error
	asked  *ateapi.ObjectRef
}

func (c *volumeControl) GetExternalVolume(_ context.Context, in *ateapi.GetExternalVolumeRequest, _ ...grpc.CallOption) (*ateapi.ExternalVolume, error) {
	c.asked = in.GetExternalVolume()
	return c.volume, c.err
}

// ExternalVolume reads the volume object by the atespace and name it is given, and no actor, and
// takes what the object's own status says: its owner actor and that actor's UID, whether Agent
// Substrate manages it, and its CSI driver, handle and volume context. A volume of another
// management mode is not managed, and a volume that is not there is ErrGone.
func TestExternalVolumeTakesTheVolumesOwnStatus(t *testing.T) {
	t.Parallel()
	const owner, uid = "42ab1425-5a56-4eff-9140-8c482962f08f", "63fac5cc-9051-41ad-bc16-7640da97f315"
	control := &volumeControl{volume: &ateapi.ExternalVolume{
		Metadata: &ateapi.ResourceMetadata{Atespace: space, Name: "work-old-actor", Uid: uid},
		Status: &ateapi.ExternalVolumeStatus{OwnerActor: &ateapi.ObjectRef{Atespace: space, Name: "old-actor"}, OwnerActorUid: owner,
			ManagementMode: ateapi.ExternalVolumeManagementMode_EXTERNAL_VOLUME_MANAGEMENT_MODE_MANAGED,
			Csi: &ateapi.CsiVolumeStatus{DriverName: "nfs.csi.k8s.io", VolumeId: "10.204.0.18#work#provisioned-name##",
				VolumeContext: map[string]string{"server": "10.204.0.18", "share": "/work", "subDir": "provisioned-name"}}}}}
	c := &grpcClient{control: control}
	got, err := c.ExternalVolume(t.Context(), space, "work-old-actor")
	want := Volume{Atespace: space, Name: "work-old-actor", UID: uid, Owner: Ref{Atespace: space, Name: "old-actor", UID: owner}, Managed: true,
		Driver: "nfs.csi.k8s.io", Handle: "10.204.0.18#work#provisioned-name##",
		Context: map[string]string{"server": "10.204.0.18", "share": "/work", "subDir": "provisioned-name"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ExternalVolume = %+v, %v; want %+v", got, err, want)
	}
	if control.asked.GetAtespace() != space || control.asked.GetName() != "work-old-actor" {
		t.Fatalf("ExternalVolume asked for %v, want %s/work-old-actor", control.asked, space)
	}
	for _, mode := range []ateapi.ExternalVolumeManagementMode{ateapi.ExternalVolumeManagementMode_EXTERNAL_VOLUME_MANAGEMENT_MODE_UNSPECIFIED,
		ateapi.ExternalVolumeManagementMode_EXTERNAL_VOLUME_MANAGEMENT_MODE_UNMANAGED} {
		control.volume.Status.ManagementMode = mode
		if got, err := c.ExternalVolume(t.Context(), space, "work-old-actor"); err != nil || got.Managed {
			t.Errorf("ExternalVolume of a volume in the mode %s = %+v, %v; want it not managed", mode, got, err)
		}
	}
	control.err = status.Error(codes.NotFound, "no such volume")
	if _, err := c.ExternalVolume(t.Context(), space, "work-old-actor"); !errors.Is(err, ErrGone) {
		t.Errorf("ExternalVolume of a volume that is not there = %v, want ErrGone", err)
	}
}

func TestSuspendReturnsWithItsSnapshotInDurableStorage(t *testing.T) {
	t.Parallel()
	r := fake(t)
	ctx := t.Context()
	ref := create(t, r.c, "infra-2-abcdefgh").Ref
	_, err := r.c.ResumeActor(ctx, ref)
	must(t, err)
	_, err = r.c.SuspendActor(ctx, ref)
	must(t, err)
	a, err := r.control.GetActor(ctx, &ateapi.GetActorRequest{Actor: objectRef(ref)})
	must(t, err)
	var latest *ateapi.Snapshot
	for _, snap := range a.GetStatus().GetSnapshots() {
		if snap.GetGeneration() > latest.GetGeneration() {
			latest = snap
		}
	}
	if got := latest.GetDurableSnapshot().GetState(); got != ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED {
		t.Fatalf("the suspend's snapshot is %v in durable storage when SuspendActor returns, want COMPLETED: %v", got, a.GetStatus().GetSnapshots())
	}
}

func TestLifecycleCallsRunUnderTwentyMinutesOfTheirOwn(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	left := map[string]time.Duration{}
	r := fake(t, grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		remaining := time.Duration(-1)
		if deadline, ok := ctx.Deadline(); ok {
			remaining = time.Until(deadline)
		}
		mu.Lock()
		left[method(info)] = remaining
		mu.Unlock()
		return handler(ctx, req)
	}))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	created, err := r.c.CreateActor(ctx, space, "infra-3-abcdefgh", issue, newRequestID(t))
	must(t, err)
	ref := created.Ref
	_, err = r.c.ResumeActor(ctx, ref)
	must(t, err)
	_, err = r.c.SuspendActor(ctx, ref)
	must(t, err)
	reverted, err := r.c.RevertActor(ctx, ref)
	must(t, err)
	_, err = r.c.UpdateActor(ctx, ref, reverted.Version, next)
	must(t, err)
	must(t, r.c.DeleteActor(ctx, ref))
	_, err = r.read.GetActor(ctx, ref)
	is(t, "get after delete", err, ErrGone)

	const want = 20 * time.Minute
	mu.Lock()
	defer mu.Unlock()
	for _, call := range []string{"CreateActor", "ResumeActor", "SuspendActor", "RevertActor", "UpdateActor", "DeleteActor"} {
		if got := left[call]; got <= want-time.Minute || got > want {
			t.Errorf("%s reached Agent Substrate with %v left (-1s: no deadline), want about %v of its own rather than the caller's minute", call, got, want)
		}
	}
	if got := left["GetActor"]; got <= 0 || got > time.Minute {
		t.Errorf("GetActor reached Agent Substrate with %v left, want the caller's minute", got)
	}
}

// A lifecycle call that names a UID its name no longer holds gets ABORTED, the server's answer to a
// UID guard that does not match (controlapi/preconditions.go), which is no answer: the client reads
// nothing, and an owner sends the same call again. The call changes nothing. A read with the old UID
// is ErrChanged. Control: the client of before this change read the actor and answered ErrChanged.
func TestAnotherUIDIsAbortedAndNoAnswer(t *testing.T) {
	t.Parallel()
	r := fake(t)
	c := r.c
	ctx := t.Context()
	name := "infra-4-abcdefgh"
	old := create(t, c, name)
	must(t, c.DeleteActor(ctx, old.Ref))
	current := create(t, c, name)
	if current.UID == old.UID {
		t.Fatalf("recreated %s with the same UID %s", name, old.UID)
	}
	ref := old.Ref
	for call, run := range map[string]func() error{
		"suspend": func() error { _, err := c.SuspendActor(ctx, ref); return err },
		"resume":  func() error { _, err := c.ResumeActor(ctx, ref); return err },
		"revert":  func() error { _, err := c.RevertActor(ctx, ref); return err },
		"update":  func() error { _, err := c.UpdateActor(ctx, ref, current.Version, next); return err },
		"delete":  func() error { return c.DeleteActor(ctx, ref) },
	} {
		t.Run(call, func(t *testing.T) {
			err := run()
			if status.Code(err) != codes.Aborted || Answered(err) || errors.Is(err, ErrChanged) || errors.Is(err, ErrGone) {
				t.Fatalf("%s with the old UID = %v, want ABORTED, which is no answer, and neither ErrChanged nor ErrGone", call, err)
			}
		})
	}
	_, err := r.read.GetActor(ctx, ref)
	is(t, "get with the old UID", err, ErrChanged)
	if got := state(t, r.read, current.Ref, StateSuspended); !reflect.DeepEqual(got, current) {
		t.Fatalf("calls with the old UID changed the actor: %+v, was %+v", got, current)
	}
}

func TestAnotherCallInProgressIsNotErrChanged(t *testing.T) {
	t.Parallel()
	r := fake(t)
	ctx := t.Context()
	ref := create(t, r.c, "infra-5-abcdefgh").Ref
	_, err := r.c.ResumeActor(ctx, ref)
	must(t, err)
	gate := r.s.Hold("SuspendActor")
	t.Cleanup(gate.Release)
	suspended := make(chan error, 1)
	go func() {
		_, err := r.c.SuspendActor(ctx, ref)
		suspended <- err
	}()
	testwait.Receive(t, "SuspendActor to reach atefake", gate.Entered())
	_, err = r.c.ResumeActor(ctx, ref)
	if status.Code(err) != codes.Aborted || Answered(err) || errors.Is(err, ErrChanged) || errors.Is(err, ErrGone) {
		t.Fatalf("ResumeActor beside a held SuspendActor of the same actor = %v, want ABORTED, which is no answer, and neither ErrChanged nor ErrGone", err)
	}
	gate.Release()
	must(t, testwait.Receive(t, "the held SuspendActor's answer", suspended))
	state(t, r.read, ref, StateSuspended)
}

func TestMissingActorIsErrGone(t *testing.T) {
	t.Parallel()
	r := fake(t)
	c := r.c
	ctx := t.Context()
	ref := Ref{Atespace: space, Name: "infra-6-abcdefgh", UID: absentUID}
	for call, run := range map[string]func() error{
		"get":     func() error { _, err := r.read.GetActor(ctx, ref); return err },
		"suspend": func() error { _, err := c.SuspendActor(ctx, ref); return err },
		"resume":  func() error { _, err := c.ResumeActor(ctx, ref); return err },
		"revert":  func() error { _, err := c.RevertActor(ctx, ref); return err },
		"update":  func() error { _, err := c.UpdateActor(ctx, ref, "1", next); return err },
		"delete":  func() error { return c.DeleteActor(ctx, ref) },
	} {
		t.Run(call, func(t *testing.T) { is(t, call, run(), ErrGone) })
	}
	if err := c.PutEgressPolicy(ctx, ref, nil); status.Code(err) != codes.FailedPrecondition || !Answered(err) {
		t.Fatalf("a policy write for an actor that is not there = %v, want the fork's FAILED_PRECONDITION for its parent", err)
	}
	if rules, ok, err := r.read.EgressPolicy(ctx, ref); err != nil || ok {
		t.Fatalf("the egress policy of an actor that is not there = %v, %+v, %v, want none", ok, rules, err)
	}
}

// NOT_FOUND is ErrGone from its code alone: the client reads no actor after it, also when the actor
// stays. Control: the client of before this change read the actor and kept the call's own error.
func TestNotFoundIsErrGoneFromItsCodeAlone(t *testing.T) {
	t.Parallel()
	const refusal = "a NOT_FOUND about something other than the actor"
	var reads atomic.Int32
	r := fake(t, grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		switch method(info) {
		case "UpdateActor":
			return nil, status.Error(codes.NotFound, refusal)
		case "GetActor", "ListActors":
			reads.Add(1)
		}
		return handler(ctx, req)
	}))
	created := create(t, r.c, "infra-14-abcdefgh")
	_, err := r.c.UpdateActor(t.Context(), created.Ref, created.Version, next)
	if status.Code(err) != codes.NotFound || !strings.Contains(err.Error(), refusal) || !errors.Is(err, ErrGone) || !Answered(err) {
		t.Fatalf("UpdateActor refused with NOT_FOUND = %v, want ErrGone, an answer, with that NOT_FOUND in its chain", err)
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("the client read actors %d times after the NOT_FOUND, want none", n)
	}
}

func TestLifecycleCallsNeedTheUID(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	r := fake(t, grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		requests.Add(1)
		return handler(ctx, req)
	}))
	c := r.c
	ctx := t.Context()
	created := create(t, c, "infra-9-abcdefgh")
	_, err := c.ResumeActor(ctx, created.Ref)
	must(t, err)
	ref := Ref{Atespace: space, Name: created.Name}
	sent := requests.Load()
	for call, run := range map[string]func() error{
		"suspend": func() error { _, err := c.SuspendActor(ctx, ref); return err },
		"resume":  func() error { _, err := c.ResumeActor(ctx, ref); return err },
		"revert":  func() error { _, err := c.RevertActor(ctx, ref); return err },
		"update":  func() error { _, err := c.UpdateActor(ctx, ref, created.Version, next); return err },
		"delete":  func() error { return c.DeleteActor(ctx, ref) },
		"put":     func() error { return c.PutEgressPolicy(ctx, ref, nil) },
	} {
		t.Run(call, func(t *testing.T) { is(t, call, run(), ErrNoUID) })
	}
	if more := requests.Load() - sent; more != 0 {
		t.Errorf("the calls without a UID sent %d requests, want none", more)
	}
	state(t, r.read, created.Ref, StateRunning)
}

func TestAnAnswerWithNoActorIsRefused(t *testing.T) {
	t.Parallel()
	var empty atomic.Bool
	r := fake(t, grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		resp, err := handler(ctx, req)
		if err != nil || !empty.Load() {
			return resp, err
		}
		if method(info) == "UpdateActor" {
			return &ateapi.Actor{}, nil
		}
		switch resp.(type) {
		case *ateapi.SuspendActorResponse:
			return &ateapi.SuspendActorResponse{}, nil
		case *ateapi.ResumeActorResponse:
			return &ateapi.ResumeActorResponse{}, nil
		case *ateapi.RevertActorResponse:
			return &ateapi.RevertActorResponse{}, nil
		}
		return resp, err
	}))
	ctx := t.Context()
	ref := create(t, r.c, "infra-10-abcdefgh").Ref
	empty.Store(true)
	for _, call := range []struct {
		name string
		run  func() (Actor, error)
	}{
		{"ResumeActor", func() (Actor, error) { return r.c.ResumeActor(ctx, ref) }},
		{"SuspendActor", func() (Actor, error) { return r.c.SuspendActor(ctx, ref) }},
		{"RevertActor", func() (Actor, error) { return r.c.RevertActor(ctx, ref) }},
		{"UpdateActor", func() (Actor, error) {
			a, err := r.read.GetActor(ctx, ref)
			if err != nil {
				return Actor{}, err
			}
			return r.c.UpdateActor(ctx, ref, a.Version, next)
		}},
	} {
		if a, err := call.run(); !errors.Is(err, ErrNoActor) {
			t.Errorf("%s answered with no actor = %+v, %v; want %v", call.name, a, err, ErrNoActor)
		}
	}
	must(t, r.c.DeleteActor(ctx, ref))
}

func TestCanceledSuspendStillCompletes(t *testing.T) {
	t.Parallel()
	r := fake(t)
	ctx := t.Context()
	ref := create(t, r.c, "infra-11-abcdefgh").Ref
	_, err := r.c.ResumeActor(ctx, ref)
	must(t, err)
	gate := r.s.Hold("SuspendActor")
	t.Cleanup(gate.Release)
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		actor Actor
		err   error
	}
	done := make(chan result, 1)
	go func() {
		a, err := r.c.SuspendActor(callCtx, ref)
		done <- result{a, err}
	}()
	testwait.Receive(t, "SuspendActor to reach atefake", gate.Entered())
	state(t, r.read, ref, StateSuspending)
	cancel()
	if testwait.Holds(500*time.Millisecond, testwait.Poll, func() bool { return len(done) > 0 }) {
		got := <-done
		t.Fatalf("SuspendActor returned on the caller's cancel, before atefake finished it: %+v, %v", got.actor, got.err)
	}
	gate.Release()
	got := testwait.Receive(t, "SuspendActor's answer after atefake let it go on", done)
	must(t, got.err)
	if got.actor.State != StateSuspended {
		t.Fatalf("SuspendActor returned %+v", got.actor)
	}
	state(t, r.read, ref, StateSuspended)
}

func TestListActorsReadsEveryPage(t *testing.T) {
	t.Parallel()
	var pages atomic.Int32
	r := fake(t, grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if list, ok := req.(*ateapi.ListActorsRequest); ok {
			pages.Add(1)
			list.Options = &ateapi.ListOptions{PageSize: 2, PageToken: list.GetOptions().GetPageToken()}
		}
		return handler(ctx, req)
	}))
	var want []string
	for i := range 5 {
		want = append(want, create(t, r.c, fmt.Sprintf("infra-2%d-abcdefgh", i)).UID)
	}
	listed, err := r.read.ListActors(t.Context(), space)
	must(t, err)
	var got []string
	for _, a := range listed {
		got = append(got, a.UID)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || pages.Load() != 3 {
		t.Fatalf("ListActors over pages of 2 read %v in %d pages, want %v in 3", got, pages.Load(), want)
	}
}

func TestListActorsRefusesAnActorOfAnotherAtespace(t *testing.T) {
	t.Parallel()
	r := fake(t, grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		resp, err := handler(ctx, req)
		if list, ok := resp.(*ateapi.ListActorsResponse); ok && err == nil {
			list.Actors = append(list.Actors, &ateapi.Actor{
				Metadata:      &ateapi.ResourceMetadata{Atespace: "other", Name: "infra-35-abcdefgh", Uid: absentUID, Version: 1},
				ActorTemplate: &ateapi.ObjectRef{Atespace: "other", Name: issue},
			})
		}
		return resp, err
	}))
	create(t, r.c, "infra-34-abcdefgh")
	listed, err := r.read.ListActors(t.Context(), space)
	if err == nil || !strings.Contains(err.Error(), "other/infra-35-abcdefgh") {
		t.Fatalf("ListActors %s with an actor of atespace other in the answer = %+v, %v; want an error that names other/infra-35-abcdefgh", space, listed, err)
	}
}

const (
	jwtAudience  = "https://iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/legion/providers/substrate"
	tokenURL     = "https://sts.googleapis.com/v1/token"
	stsResource  = "https://storage.googleapis.com/"
	stsAudience  = "//iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/legion/providers/substrate"
	stsScope     = "https://www.googleapis.com/auth/cloud-platform"
	stsTokenType = "urn:ietf:params:oauth:token-type:access_token"
	stsOptions   = `{"userProject":"legion-infra"}`
)

func exchangeRule() Rule {
	return Rule{Kind: RuleHTTPS, Hostnames: []string{"storage.googleapis.com"}, Ports: []int32{443}, Headers: []CredentialHeader{{
		Header: "Authorization", Prefix: "Bearer ", ActorJWTAudiences: []string{jwtAudience}, ActorJWTSeconds: 900,
		TokenExchange: &TokenExchange{URL: tokenURL, Resources: []string{stsResource}, Audiences: []string{stsAudience}, Scopes: []string{stsScope},
			RequestedTokenType: stsTokenType, Parameters: []FormEntry{{Key: "options", Value: stsOptions}}},
	}}}
}

func TestEgressPolicyReadsBackWhatWasPut(t *testing.T) {
	t.Parallel()
	f := fake(t)
	c := f.c
	ctx := t.Context()
	ref := create(t, c, "infra-12-abcdefgh").Ref
	rules, ok, err := f.read.EgressPolicy(ctx, ref)
	if err != nil || ok || rules != nil {
		t.Fatalf("before any put: %v, %v, %v", rules, ok, err)
	}
	first := []Rule{
		{Kind: RuleTLSPassthrough, Hostnames: []string{"stream.legion.internal"}, Ports: []int32{443}},
		{Kind: RuleHTTPS, Hostnames: []string{"token.legion.internal"}, Ports: []int32{443}, Headers: []CredentialHeader{{
			Header: "X-Legion-Actor-Token", Prefix: "Bearer ", ActorJWTAudiences: []string{"https://stream.legion.internal"}, ActorJWTSeconds: 600,
		}}},
		{Kind: RuleHTTP, Hostnames: []string{"plain.legion.internal"}, Ports: []int32{8080}},
		exchangeRule(),
	}
	second := []Rule{{Kind: RuleTLSPassthrough, Hostnames: []string{"stream.legion.internal"}, Ports: []int32{443, 8443}}}
	noPorts := []Rule{
		{Kind: RuleHTTPS, Hostnames: []string{"a.example.com"}},
		{Kind: RuleHTTP, Hostnames: []string{"b.example.com"}},
	}
	withPorts := []Rule{
		{Kind: RuleHTTPS, Hostnames: []string{"a.example.com"}, Ports: []int32{443}},
		{Kind: RuleHTTP, Hostnames: []string{"b.example.com"}, Ports: []int32{80}},
	}
	for _, step := range []struct{ put, want []Rule }{{first, first}, {second, second}, {noPorts, withPorts}} {
		must(t, c.PutEgressPolicy(ctx, ref, step.put))
		got, ok, err := f.read.EgressPolicy(ctx, ref)
		must(t, err)
		if !ok || !reflect.DeepEqual(got, step.want) {
			t.Fatalf("put %+v, read back %v (%+v), want %+v", step.put, ok, got, step.want)
		}
	}
}

func TestPutEgressPolicyWritesEachTokenExchangeFieldToItsProtobufField(t *testing.T) {
	t.Parallel()
	r := fake(t)
	ctx := t.Context()
	ref := create(t, r.c, "infra-15-abcdefgh").Ref
	must(t, r.c.PutEgressPolicy(ctx, ref, []Rule{exchangeRule()}))
	p, err := r.control.GetActorEgressPolicy(ctx, &ateapi.GetActorEgressPolicyRequest{Actor: &ateapi.ObjectRef{Atespace: space, Name: ref.Name}, Name: "default"})
	must(t, err)
	if len(p.GetRules()) != 1 || len(p.GetRules()[0].GetHttps().GetEffects().GetReplaceHeaders()) != 1 {
		t.Fatalf("the stored policy is %v, want one HTTPS rule with one header", p)
	}
	h := p.GetRules()[0].GetHttps().GetEffects().GetReplaceHeaders()[0]
	x := h.GetTokenExchange()
	for _, f := range []struct {
		field     string
		got, want []string
	}{
		{"header", []string{h.GetHeader()}, []string{"Authorization"}},
		{"prefix", []string{h.GetPrefix()}, []string{"Bearer "}},
		{"token_exchange.token_url", []string{x.GetTokenUrl()}, []string{tokenURL}},
		{"token_exchange.subject_actor_jwt.audiences", x.GetSubjectActorJwt().GetAudiences(), []string{jwtAudience}},
		{"token_exchange.resources", x.GetResources(), []string{stsResource}},
		{"token_exchange.audiences", x.GetAudiences(), []string{stsAudience}},
		{"token_exchange.scopes", x.GetScopes(), []string{stsScope}},
		{"token_exchange.requested_token_type", []string{x.GetRequestedTokenType()}, []string{stsTokenType}},
	} {
		if !slices.Equal(f.got, f.want) {
			t.Errorf("the stored header's %s is %q, want %q", f.field, f.got, f.want)
		}
	}
	if got := x.GetSubjectActorJwt().GetExpirationSeconds(); got != 900 {
		t.Errorf("the stored header's token_exchange.subject_actor_jwt.expiration_seconds is %d, want 900", got)
	}
	if got := x.GetAdditionalParameters(); len(got) != 1 || got[0].GetKey() != "options" || got[0].GetValue() != stsOptions {
		t.Errorf("the stored header's token_exchange.additional_parameters are %v, want options=%s", got, stsOptions)
	}
	if h.GetActorJwt() != nil || h.GetCredentialUri() != "" {
		t.Errorf("the stored header also has actor_jwt %v or credential_uri %q, want neither", h.GetActorJwt(), h.GetCredentialUri())
	}
}

func TestEgressPolicyReadsEachTokenExchangeFieldFromItsProtobufField(t *testing.T) {
	t.Parallel()
	r := fake(t)
	ctx := t.Context()
	ref := create(t, r.c, "infra-16-abcdefgh").Ref
	_, err := r.control.CreateActorEgressPolicy(ctx, &ateapi.CreateActorEgressPolicyRequest{
		Actor: &ateapi.ObjectRef{Atespace: space, Name: ref.Name},
		EgressPolicy: &ateapi.EgressPolicy{
			Metadata: &ateapi.ResourceMetadata{Atespace: space, Name: "default"},
			Rules: []*ateapi.EgressRule{{Https: &ateapi.HttpsRule{
				Hostnames: []string{"storage.googleapis.com"},
				Ports:     &ateapi.Ports{Numbers: []int32{443}},
				Effects: &ateapi.HttpRuleEffects{ReplaceHeaders: []*ateapi.CredentialHeader{{
					Header: "Authorization",
					Prefix: "Bearer ",
					TokenExchange: &ateapi.TokenExchangeSource{
						TokenUrl:             tokenURL,
						SubjectActorJwt:      &ateapi.ActorJwtSource{Audiences: []string{jwtAudience}, ExpirationSeconds: 900},
						Resources:            []string{stsResource},
						Audiences:            []string{stsAudience},
						Scopes:               []string{stsScope},
						RequestedTokenType:   stsTokenType,
						AdditionalParameters: []*ateapi.FormEntry{{Key: "options", Value: stsOptions}},
					},
				}}},
			}}},
		},
	})
	must(t, err)
	got, ok, err := r.read.EgressPolicy(ctx, ref)
	must(t, err)
	want := exchangeRule()
	if !ok || len(got) != 1 || len(got[0].Headers) != 1 || got[0].Headers[0].TokenExchange == nil {
		t.Fatalf("read %v (%+v) from the protobuf fixture, want one HTTPS rule with one token exchange header", ok, got)
	}
	if x, wx := *got[0].Headers[0].TokenExchange, *want.Headers[0].TokenExchange; !reflect.DeepEqual(x, wx) {
		t.Errorf("the token exchange read from the protobuf fixture is %+v, want %+v", x, wx)
	}
	if !reflect.DeepEqual(got, []Rule{want}) {
		t.Errorf("read %+v from the protobuf fixture, want %+v", got, []Rule{want})
	}
}

func TestARuleWithNoPortIsWrittenWithItsProtocolsPort(t *testing.T) {
	t.Parallel()
	p, err := toPolicy(space, []Rule{
		{Kind: RuleHTTP, Hostnames: []string{"b.example.com"}},
		{Kind: RuleHTTPS, Hostnames: []string{"a.example.com"}},
	})
	must(t, err)
	if got := [][]int32{p.GetRules()[0].GetHttp().GetPorts().GetNumbers(), p.GetRules()[1].GetHttps().GetPorts().GetNumbers()}; !reflect.DeepEqual(got, [][]int32{{80}, {443}}) {
		t.Fatalf("the written ports are %v, want [80] for HTTP and [443] for HTTPS", got)
	}
}

func TestPolicyARuleCannotHoldIsRefused(t *testing.T) {
	t.Parallel()
	jwt := &ateapi.ActorJwtSource{Audiences: []string{"https://stream.legion.internal"}, ExpirationSeconds: 600}
	exchange := &ateapi.TokenExchangeSource{TokenUrl: "https://sts.googleapis.com/v1/token", SubjectActorJwt: jwt}
	hosts := []string{"storage.googleapis.com"}
	https := func(h *ateapi.CredentialHeader) *ateapi.EgressRule {
		return &ateapi.EgressRule{Https: &ateapi.HttpsRule{Hostnames: hosts,
			Effects: &ateapi.HttpRuleEffects{ReplaceHeaders: []*ateapi.CredentialHeader{h}}}}
	}
	for name, rule := range map[string]*ateapi.EgressRule{
		"a provider's secret":                https(&ateapi.CredentialHeader{Header: "Authorization", CredentialUri: "ate-secret://class/name/tail"}),
		"no credential":                      https(&ateapi.CredentialHeader{Header: "Authorization"}),
		"both the JWT and a token exchange":  https(&ateapi.CredentialHeader{Header: "Authorization", ActorJwt: jwt, TokenExchange: exchange}),
		"a provider's secret beside the JWT": https(&ateapi.CredentialHeader{Header: "Authorization", ActorJwt: jwt, CredentialUri: "ate-secret://class/name/tail"}),
		"a header on cleartext HTTP": {Http: &ateapi.HttpRule{Hostnames: hosts,
			Effects: &ateapi.HttpRuleEffects{ReplaceHeaders: []*ateapi.CredentialHeader{{Header: "Authorization", ActorJwt: jwt}}}}},
		"every port":           {Http: &ateapi.HttpRule{Hostnames: hosts, Ports: &ateapi.Ports{All: &ateapi.AllPorts{}}}},
		"upstream TLS effects": {Https: &ateapi.HttpsRule{Hostnames: hosts, TlsEffects: &ateapi.HttpsUpstreamTlsEffects{}}},
		"no protocol":          {},
		"two protocols":        {Http: &ateapi.HttpRule{Hostnames: hosts}, Https: &ateapi.HttpsRule{Hostnames: hosts}},
	} {
		t.Run("read "+name, func(t *testing.T) {
			if rules, err := fromPolicy(&ateapi.EgressPolicy{Rules: []*ateapi.EgressRule{rule}}); err == nil {
				t.Fatalf("read %+v, want a refusal", rules)
			}
		})
	}
	headers := []CredentialHeader{{Header: "Authorization", ActorJWTAudiences: []string{"https://stream.legion.internal"}, ActorJWTSeconds: 600}}
	for name, rule := range map[string]Rule{
		"headers on cleartext HTTP":  {Kind: RuleHTTP, Hostnames: hosts, Headers: headers},
		"headers on TLS passthrough": {Kind: RuleTLSPassthrough, Hostnames: hosts, Ports: []int32{443}, Headers: headers},
		"no kind":                    {Hostnames: hosts},
		"an unknown kind":            {Kind: RuleTLSPassthrough + 1, Hostnames: hosts},
		"TLS passthrough on no port": {Kind: RuleTLSPassthrough, Hostnames: hosts},
	} {
		t.Run("write "+name, func(t *testing.T) {
			if p, err := toPolicy(space, []Rule{rule}); err == nil {
				t.Fatalf("wrote %v, want a refusal", p)
			}
		})
	}
}

func TestAStateShowsItsNameOrItsNumber(t *testing.T) {
	t.Parallel()
	if got := StateRunning.String(); got != "RUNNING" {
		t.Errorf("StateRunning is %q, want \"RUNNING\"", got)
	}
	for number, name := range ateapi.ActorState_name {
		if got, want := State(number).String(), strings.TrimPrefix(name, "ACTOR_STATE_"); got != want {
			t.Errorf("State(%d) is %q, want %q", number, got, want)
		}
	}
	wide := int64(1)<<32 | int64(StateRunning)
	if got, want := State(wide).String(), fmt.Sprintf("State(%d)", wide); got != want {
		t.Errorf("State(%d), whose low 32 bits are RUNNING's, is %q, want %q", wide, got, want)
	}
	a, err := toActor(&ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: space, Name: "infra-32-abcdefgh"},
		ActorTemplate: &ateapi.ObjectRef{Atespace: space, Name: issue},
		Status:        &ateapi.ActorStatus{State: 99},
	})
	must(t, err)
	if a.State != State(99) || a.State.String() != "State(99)" {
		t.Fatalf("an actor in state 99 is in %v (%d), want State(99)", a.State, a.State)
	}
}

// writeFile writes content to name in a directory of the test's own, and answers its path.
func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), name)
	must(t, os.WriteFile(file, []byte(content), 0o600))
	return file
}

func TestDialControlTakesOnlyAnHTTPSOrigin(t *testing.T) {
	t.Parallel()
	token := writeFile(t, "token", "a-token\n")
	for _, origin := range []string{
		"http://substrate.example",
		"https://",
		"https://user@substrate.example",
		"https://substrate.example/api",
		"https://substrate.example/?a=b",
		"https://substrate.example/#part",
		"substrate.example:443",
	} {
		client, conn, err := DialControl(Control{Origin: origin, TokenFile: token})
		if err == nil || client != nil || conn != nil || !strings.Contains(err.Error(), "must be an HTTPS origin") {
			t.Errorf("DialControl(%q) = %v, %v, %v", origin, client, conn, err)
		}
	}
}

func TestAnOriginNamesTheTargetAndTheServer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ origin, target, serverName string }{
		{"https://substrate.example", "substrate.example:443", "substrate.example"},
		{"https://substrate.example:8443/", "substrate.example:8443", "substrate.example"},
		{"https://10.0.0.7:8443", "10.0.0.7:8443", "10.0.0.7"},
	} {
		target, serverName, err := controlOrigin(c.origin)
		if err != nil || target != c.target || serverName != c.serverName {
			t.Errorf("controlOrigin(%q) = %q, %q, %v; want %q, %q", c.origin, target, serverName, err, c.target, c.serverName)
		}
	}
}

// tlsControl serves atefake over TLS on a loopback address, with a certificate for host, or for
// that address when host is empty, from a certificate authority of the test's own. It answers the
// address, that authority's roots and the authorization each call carried.
func tlsControl(t *testing.T, host string) (addr string, roots *x509.CertPool, seen func() []string) {
	t.Helper()
	l, err := testport.ListenLoopback()
	must(t, err)
	addr = l.Addr().String()
	if host == "" {
		host, _, err = net.SplitHostPort(addr)
		must(t, err)
	}
	cert, roots := serverCertificate(t, host)
	var mu sync.Mutex
	var got []string
	serveOn(t, l, grpc.Creds(credentials.NewServerTLSFromCert(&cert)), grpc.UnaryInterceptor(
		func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			md, _ := metadata.FromIncomingContext(ctx)
			mu.Lock()
			got = append(got, md.Get("authorization")...)
			mu.Unlock()
			return handler(ctx, req)
		}))
	return addr, roots, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

// Each call carries the token that the token file holds at that call, less the white space around
// it, over TLS: a token rotated in place goes out from the next call. Control: the first call
// carries the first token.
func TestEachControlCallSendsTheTokenTheFileHoldsThen(t *testing.T) {
	t.Parallel()
	addr, roots, seen := tlsControl(t, "")
	token := writeFile(t, "token", "token-1\n")
	c, conn, err := DialControl(Control{Origin: "https://" + addr, TokenFile: token, roots: roots})
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	create(t, c, "infra-13-abcdefgh")
	if got := seen(); !slices.Equal(got, []string{"Bearer token-1"}) {
		t.Fatalf("control: Agent Substrate saw authorization %q, want the first token once", got)
	}
	must(t, os.WriteFile(token, []byte("  token-2\n"), 0o600))
	create(t, c, "infra-14-abcdefgh")
	if got := seen(); !slices.Equal(got, []string{"Bearer token-1", "Bearer token-2"}) {
		t.Fatalf("Agent Substrate saw authorization %q after the token file was rotated, want the first token and then the second", got)
	}
}

// The dial refuses a token file that is missing, empty, or holds white space within its token, so a
// daemon with no token for Agent Substrate refuses to start. A call once the file is gone fails
// with Unavailable, which the owner takes for no answer, and reaches no server. Control: the same
// dial with the token in its file connects, and its call goes through.
func TestDialControlRefusesAMissingOrEmptyTokenFile(t *testing.T) {
	t.Parallel()
	addr, roots, seen := tlsControl(t, "")
	dial := func(token string) (Client, *grpc.ClientConn, error) {
		return DialControl(Control{Origin: "https://" + addr, TokenFile: token, roots: roots})
	}
	for name, c := range map[string]struct{ file, want string }{
		"a missing file":       {filepath.Join(t.TempDir(), "absent"), "read the daemon's Agent Substrate API token"},
		"an empty file":        {writeFile(t, "token", " \n"), "is empty"},
		"a file of two tokens": {writeFile(t, "token", "token-1\ntoken-2\n"), "white space or a control character within its token"},
	} {
		if client, conn, err := dial(c.file); err == nil || client != nil || conn != nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("DialControl with %s = %v, %v, %v; want a refusal naming %q", name, client, conn, err, c.want)
		}
	}
	token := writeFile(t, "token", "token-1")
	c, conn, err := dial(token)
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	create(t, c, "infra-15-abcdefgh")
	must(t, os.Remove(token))
	_, err = c.CreateActor(t.Context(), space, "infra-16-abcdefgh", issue, newRequestID(t))
	if status.Code(err) != codes.Unavailable || Answered(err) || !strings.Contains(err.Error(), "read the daemon's Agent Substrate API token") {
		t.Fatalf("CreateActor once the token file is gone = %v (answered %t), want Unavailable naming the token file, which is no answer", err, Answered(err))
	}
	if got := seen(); !slices.Equal(got, []string{"Bearer token-1"}) {
		t.Fatalf("Agent Substrate saw authorization %q, want only the call made while the token file held its token", got)
	}
}

// The connection trusts only its roots, the system's outside this package's tests, and the
// certificate must hold the origin's host: a dial with the system's roots to a server whose
// authority they do not hold, or to a server whose certificate names another host, fails its
// handshake, and the server sees no call. Control: the server's own roots and a certificate for the
// origin's host connect.
func TestTheControlConnectionTrustsOnlyItsRootsAndTheOriginsHost(t *testing.T) {
	t.Parallel()
	addr, roots, seen := tlsControl(t, "")
	otherAddr, otherRoots, otherSeen := tlsControl(t, "substrate.example")
	token := writeFile(t, "token", "token-1")
	call := func(c Control) error {
		client, conn, err := DialControl(c)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close() }()
		_, err = client.CreateActor(t.Context(), space, "infra-17-"+strings.ToLower(rand.Text()[:8]), issue, newRequestID(t))
		return err
	}
	if err := call(Control{Origin: "https://" + addr, TokenFile: token, roots: roots}); err != nil {
		t.Fatalf("control: a call with the server's roots to a certificate for the origin's host = %v, want it through", err)
	}
	for name, c := range map[string]Control{
		"the system's roots": {Origin: "https://" + addr, TokenFile: token},
		"a certificate for another host than the origin's": {Origin: "https://" + otherAddr, TokenFile: token, roots: otherRoots},
	} {
		if err := call(c); status.Code(err) != codes.Unavailable || !strings.Contains(err.Error(), "certificate") {
			t.Errorf("a call with %s = %v, want a handshake that fails on the certificate", name, err)
		}
	}
	if got, other := seen(), otherSeen(); len(got) != 1 || len(other) != 0 {
		t.Fatalf("the servers saw %d and %d calls, want only the control's: a failed handshake sends nothing", len(got), len(other))
	}
}

var configResolver = func() *manual.Resolver {
	r := manual.NewBuilderWithScheme("substrate-service-config")
	resolver.Register(r)
	return r
}()

func TestTheControlConnectionTakesNoServiceConfigFromTheResolver(t *testing.T) {
	t.Parallel()
	cert, roots := serverCertificate(t, "substrate.example")
	var creates atomic.Int32
	var left atomic.Int64
	_, addr := serve(t, grpc.Creds(credentials.NewServerTLSFromCert(&cert)), grpc.UnaryInterceptor(
		func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			if method(info) != "CreateActor" {
				return handler(ctx, req)
			}
			creates.Add(1)
			if deadline, ok := ctx.Deadline(); ok {
				left.Store(int64(time.Until(deadline)))
			}
			return nil, status.Error(codes.Unavailable, "the answer of a create that went through is lost")
		}))
	config := fmt.Sprintf(`{"methodConfig":[{"name":[{"service":%q}],"timeout":"5s","retryPolicy":{"maxAttempts":3,"initialBackoff":"0.01s","maxBackoff":"0.01s","backoffMultiplier":1,"retryableStatusCodes":["UNAVAILABLE"]}}]}`,
		ateapi.Control_ServiceDesc.ServiceName)
	configResolver.BuildCallback = func(_ resolver.Target, cc resolver.ClientConn, _ resolver.BuildOptions) {
		configResolver.InitialState(resolver.State{Addresses: []resolver.Address{{Addr: addr}}, ServiceConfig: cc.ParseServiceConfig(config)})
	}
	c, conn, err := dialControl(configResolver.Scheme()+":///substrate.example", "substrate.example", roots, tokenFile{path: writeFile(t, "token", "a-token")})
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, err = c.CreateActor(t.Context(), space, "infra-31-abcdefgh", issue, newRequestID(t))
	if status.Code(err) != codes.Unavailable || creates.Load() != 1 {
		t.Fatalf("CreateActor through a resolver that gives a retry policy = %v after %d creates, want one create and its Unavailable", err, creates.Load())
	}
	if got := time.Duration(left.Load()); got < lifecycleTimeout-time.Minute {
		t.Fatalf("CreateActor reached Agent Substrate with %v left, want the client's own %v, not the resolver's 5s", got, lifecycleTimeout)
	}
}

func serverCertificate(t *testing.T, host string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	must(t, err)
	leaf, err := x509.ParseCertificate(der)
	must(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, roots
}
