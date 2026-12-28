package atefake

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/atefake/internal/fork/apierror"
	"github.com/sjawhar/legion/atefake/internal/fork/ateinterceptors"
	"go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"
)

type refusal struct {
	rpc, name, field string
	call             func(ctx context.Context) error
}

const notUUID = "not-a-uuid"

func padTo513(token string) string {
	return token + strings.Repeat("\n", 513-len(token))
}

func refusals(t *testing.T, c ateapi.ControlClient) []refusal {
	t.Helper()
	uids := createActors(t, c, "x", map[string]string{"pool": "a"}, "b", "c")
	ref := &ateapi.ObjectRef{Atespace: "x", Name: "b"}
	upper := &ateapi.ObjectRef{Atespace: "X", Name: "b"}
	for name, uid := range uids {
		_, err := resume(t.Context(), c, &ateapi.ObjectRef{Atespace: "x", Name: name}, uid)
		must(t, err)
	}
	actorsInX := listActors(t, c, "x", 1, "").GetNextPageToken()
	workers, err := c.ListWorkers(t.Context(), &ateapi.ListWorkersRequest{Options: &ateapi.ListOptions{PageSize: 1}})
	must(t, err)
	assigned, err := c.ListWorkerActorAssignments(t.Context(), &ateapi.ListWorkerActorAssignmentsRequest{Worker: &ateapi.ObjectRef{Name: "a"}, Options: &ateapi.ListOptions{PageSize: 1}})
	must(t, err)
	if actorsInX == "" || workers.GetNextPageToken() == "" || assigned.GetNextPageToken() == "" {
		t.Fatalf("no next page to pad: actors %q, workers %q, assignments %q", actorsInX, workers.GetNextPageToken(), assigned.GetNextPageToken())
	}
	policy := func(space string) *ateapi.EgressPolicy {
		return &ateapi.EgressPolicy{Metadata: &ateapi.ResourceMetadata{Atespace: space, Name: "default"}}
	}
	return []refusal{
		{"ListActors", "page token padded to 513 characters", "options.page_token", func(ctx context.Context) error {
			_, err := c.ListActors(ctx, &ateapi.ListActorsRequest{Atespace: "x", Options: &ateapi.ListOptions{PageSize: 1, PageToken: padTo513(actorsInX)}})
			return err
		}},
		{"ListActors", "uppercase atespace", "atespace", func(ctx context.Context) error {
			_, err := c.ListActors(ctx, &ateapi.ListActorsRequest{Atespace: "X"})
			return err
		}},
		{"ListActors", "negative page size", "options.page_size", func(ctx context.Context) error {
			_, err := c.ListActors(ctx, &ateapi.ListActorsRequest{Options: &ateapi.ListOptions{PageSize: -1}})
			return err
		}},
		{"ListWorkers", "page token padded to 513 characters", "options.page_token", func(ctx context.Context) error {
			_, err := c.ListWorkers(ctx, &ateapi.ListWorkersRequest{Options: &ateapi.ListOptions{PageSize: 1, PageToken: padTo513(workers.GetNextPageToken())}})
			return err
		}},
		{"ListWorkers", "negative page size", "options.page_size", func(ctx context.Context) error {
			_, err := c.ListWorkers(ctx, &ateapi.ListWorkersRequest{Options: &ateapi.ListOptions{PageSize: -1}})
			return err
		}},
		{"ListWorkerActorAssignments", "page token padded to 513 characters", "options.page_token", func(ctx context.Context) error {
			_, err := c.ListWorkerActorAssignments(ctx, &ateapi.ListWorkerActorAssignmentsRequest{Worker: &ateapi.ObjectRef{Name: "a"}, Options: &ateapi.ListOptions{PageSize: 1, PageToken: padTo513(assigned.GetNextPageToken())}})
			return err
		}},
		{"ListWorkerActorAssignments", "negative page size for a missing worker", "options.page_size", func(ctx context.Context) error {
			_, err := c.ListWorkerActorAssignments(ctx, &ateapi.ListWorkerActorAssignmentsRequest{Worker: &ateapi.ObjectRef{Name: "missing"}, Options: &ateapi.ListOptions{PageSize: -1}})
			return err
		}},
		{"ListWorkerActorAssignments", "uppercase worker name", "worker.name", func(ctx context.Context) error {
			_, err := c.ListWorkerActorAssignments(ctx, &ateapi.ListWorkerActorAssignmentsRequest{Worker: &ateapi.ObjectRef{Name: "A"}})
			return err
		}},
		{"CreateActor", "uppercase atespace", "actor.metadata.atespace", func(ctx context.Context) error {
			_, err := c.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
				Metadata:      &ateapi.ResourceMetadata{Atespace: "X", Name: "d"},
				ActorTemplate: &ateapi.ObjectRef{Atespace: "test", Name: "test"},
			}})
			return err
		}},
		{"CreateActor", "uppercase worker selector key", "actor.worker_selector.match_labels", func(ctx context.Context) error {
			_, err := c.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
				Metadata:       &ateapi.ResourceMetadata{Atespace: "x", Name: "d"},
				ActorTemplate:  &ateapi.ObjectRef{Atespace: "test", Name: "test"},
				WorkerSelector: &ateapi.Selector{MatchLabels: map[string]string{"bad key": "v"}},
			}})
			return err
		}},
		{"GetActor", "uppercase atespace", "actor.atespace", func(ctx context.Context) error {
			_, err := c.GetActor(ctx, &ateapi.GetActorRequest{Actor: upper})
			return err
		}},
		{"UpdateActor", "uppercase atespace", "actor.metadata.atespace", func(ctx context.Context) error {
			_, err := c.UpdateActor(ctx, &ateapi.UpdateActorRequest{Actor: &ateapi.Actor{
				Metadata:      &ateapi.ResourceMetadata{Atespace: "X", Name: "b", Uid: uids["b"], Version: 1},
				ActorTemplate: &ateapi.ObjectRef{Atespace: "test", Name: "test"},
			}})
			return err
		}},
		{"UpdateActor", "UID that is not a UUID", "actor.metadata.uid", func(ctx context.Context) error {
			_, err := c.UpdateActor(ctx, &ateapi.UpdateActorRequest{Actor: &ateapi.Actor{
				Metadata:      &ateapi.ResourceMetadata{Atespace: "x", Name: "b", Uid: notUUID, Version: 1},
				ActorTemplate: &ateapi.ObjectRef{Atespace: "test", Name: "test"},
			}})
			return err
		}},
		{"UpdateActor", "uppercase worker selector key", "actor.worker_selector.match_labels", func(ctx context.Context) error {
			a, err := c.GetActor(ctx, &ateapi.GetActorRequest{Actor: ref})
			if err != nil {
				return err
			}
			a.WorkerSelector = &ateapi.Selector{MatchLabels: map[string]string{"bad key": "v"}}
			_, err = c.UpdateActor(ctx, &ateapi.UpdateActorRequest{Actor: a})
			return err
		}},
		{"DeleteActor", "uppercase atespace", "actor.atespace", func(ctx context.Context) error {
			_, err := c.DeleteActor(ctx, &ateapi.DeleteActorRequest{Actor: upper})
			return err
		}},
		{"DeleteActor", "UID that is not a UUID", "options.uid", func(ctx context.Context) error {
			_, err := c.DeleteActor(ctx, &ateapi.DeleteActorRequest{Actor: ref, Options: &ateapi.DeleteOptions{Uid: notUUID}})
			return err
		}},
		{"SuspendActor", "uppercase atespace", "actor.atespace", func(ctx context.Context) error {
			_, err := c.SuspendActor(ctx, &ateapi.SuspendActorRequest{Actor: upper})
			return err
		}},
		{"SuspendActor", "UID that is not a UUID", "options.uid", func(ctx context.Context) error {
			_, err := c.SuspendActor(ctx, &ateapi.SuspendActorRequest{Actor: ref, Options: &ateapi.SuspendOptions{Uid: notUUID}})
			return err
		}},
		{"ResumeActor", "uppercase atespace", "actor.atespace", func(ctx context.Context) error {
			_, err := c.ResumeActor(ctx, &ateapi.ResumeActorRequest{Actor: upper})
			return err
		}},
		{"ResumeActor", "UID that is not a UUID", "options.uid", func(ctx context.Context) error {
			_, err := resume(ctx, c, ref, notUUID)
			return err
		}},
		{"RevertActor", "uppercase atespace", "actor.atespace", func(ctx context.Context) error {
			_, err := c.RevertActor(ctx, &ateapi.RevertActorRequest{Actor: upper})
			return err
		}},
		{"RevertActor", "UID that is not a UUID", "options.uid", func(ctx context.Context) error {
			_, err := c.RevertActor(ctx, &ateapi.RevertActorRequest{Actor: ref, Options: &ateapi.RevertActorRequest_Options{Uid: notUUID}})
			return err
		}},
		{"GetActorEgressPolicy", "uppercase atespace", "actor.atespace", func(ctx context.Context) error {
			_, err := c.GetActorEgressPolicy(ctx, &ateapi.GetActorEgressPolicyRequest{Actor: upper, Name: "default"})
			return err
		}},
		{"CreateActorEgressPolicy", "uppercase atespace", "actor.atespace", func(ctx context.Context) error {
			_, err := c.CreateActorEgressPolicy(ctx, &ateapi.CreateActorEgressPolicyRequest{Actor: upper, EgressPolicy: policy("X")})
			return err
		}},
		{"CreateActorEgressPolicy", "TLS passthrough rule without ports", "egress_policy.rules[0].tls_passthrough.ports", func(ctx context.Context) error {
			p := policy("x")
			p.Rules = []*ateapi.EgressRule{{TlsPassthrough: &ateapi.TlsPassthroughRule{Hostnames: []string{"api.example.com"}}}}
			_, err := c.CreateActorEgressPolicy(ctx, &ateapi.CreateActorEgressPolicyRequest{Actor: ref, EgressPolicy: p})
			return err
		}},
		{"UpdateActorEgressPolicy", "uppercase atespace", "actor.atespace", func(ctx context.Context) error {
			_, err := c.UpdateActorEgressPolicy(ctx, &ateapi.UpdateActorEgressPolicyRequest{Actor: upper, EgressPolicy: policy("X")})
			return err
		}},
		{"DeleteActorEgressPolicy", "uppercase atespace", "actor.atespace", func(ctx context.Context) error {
			_, err := c.DeleteActorEgressPolicy(ctx, &ateapi.DeleteActorEgressPolicyRequest{Actor: upper, Name: "default"})
			return err
		}},
		{"DeleteActorEgressPolicy", "UID that is not a UUID", "options.uid", func(ctx context.Context) error {
			_, err := c.DeleteActorEgressPolicy(ctx, &ateapi.DeleteActorEgressPolicyRequest{Actor: ref, Name: "default", Options: &ateapi.DeleteOptions{Uid: notUUID}})
			return err
		}},
		{"DrainWorker", "uppercase worker name", "worker.name", func(ctx context.Context) error {
			_, err := c.DrainWorker(ctx, &ateapi.DrainWorkerRequest{Worker: &ateapi.ObjectRef{Name: "A"}})
			return err
		}},
		{"DrainWorker", "worker named with an atespace", "worker.atespace", func(ctx context.Context) error {
			_, err := c.DrainWorker(ctx, &ateapi.DrainWorkerRequest{Worker: &ateapi.ObjectRef{Atespace: "x", Name: "a"}})
			return err
		}},
		{"DeleteWorker", "uppercase worker name", "worker.name", func(ctx context.Context) error {
			_, err := c.DeleteWorker(ctx, &ateapi.DeleteWorkerRequest{Worker: &ateapi.ObjectRef{Name: "A"}})
			return err
		}},
		{"DeleteWorker", "worker named with an atespace", "worker.atespace", func(ctx context.Context) error {
			_, err := c.DeleteWorker(ctx, &ateapi.DeleteWorkerRequest{Worker: &ateapi.ObjectRef{Atespace: "x", Name: "a"}})
			return err
		}},
	}
}

func recordRefusals(refused *[]string) grpc.DialOption {
	return grpc.WithChainUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		err := invoke(ctx, method, req, reply, cc, opts...)
		if status.Code(err) == codes.InvalidArgument {
			*refused = append(*refused, method)
		}
		return err
	})
}

func controlMethod(rpc string) string {
	return "/" + ateapi.Control_ServiceDesc.ServiceName + "/" + rpc
}

func refuse(t *testing.T, refused *[]string, r refusal) string {
	t.Helper()
	*refused = nil
	err := r.call(t.Context())
	code(t, err, codes.InvalidArgument)
	if len(*refused) != 1 {
		t.Fatalf("%d calls were refused, want 1: %v", len(*refused), *refused)
	}
	if msg := status.Convert(err).Message(); !strings.HasPrefix(strings.TrimPrefix(msg, "["), r.field+": ") {
		t.Fatalf("refusal %q does not start with %s, so it is not the request validation's error", msg, r.field)
	}
	return (*refused)[0]
}

func TestRequestsTheForkRefusesAreRefused(t *testing.T) {
	var refused []string
	_, c := fixture(t, Config{Workers: map[string]map[string]string{"a": {"pool": "a"}, "b": nil}}, recordRefusals(&refused))
	for _, r := range refusals(t, c) {
		t.Run(r.rpc+", "+r.name, func(t *testing.T) {
			if got := refuse(t, &refused, r); got != controlMethod(r.rpc) {
				t.Fatalf("the refused call went to %s, not %s", got, controlMethod(r.rpc))
			}
		})
	}
	r, err := c.ListActors(t.Context(), &ateapi.ListActorsRequest{Atespace: "x", Options: &ateapi.ListOptions{PageSize: 1, PageToken: listActors(t, c, "x", 1, "").GetNextPageToken()}})
	must(t, err)
	if got := actorNames(r); !slices.Equal(got, []string{"c"}) {
		t.Fatalf("unpadded token continued to %v, want [c]", got)
	}
}

func TestEveryServedRPCHasARefusal(t *testing.T) {
	var refused []string
	s, c := fixture(t, Config{Workers: map[string]map[string]string{"a": {"pool": "a"}, "b": nil}}, recordRefusals(&refused))
	covered := map[string]bool{}
	for _, r := range refusals(t, c) {
		covered[refuse(t, &refused, r)] = true
	}
	conn := serve(t, s)
	served := 0
	for _, m := range unaryControlMethods(t) {
		if !isServed(t, conn, m) {
			continue
		}
		served++
		if !covered[controlMethod(string(m.Name()))] {
			t.Errorf("%s is served but has no refused request in refusals", m.Name())
		}
	}
	if served == 0 {
		t.Fatal("found no served method")
	}
}

func unaryControlMethods(t *testing.T) []protoreflect.MethodDescriptor {
	t.Helper()
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(ateapi.Control_ServiceDesc.ServiceName))
	must(t, err)
	methods := d.(protoreflect.ServiceDescriptor).Methods()
	var unary []protoreflect.MethodDescriptor
	for i := range methods.Len() {
		if m := methods.Get(i); !m.IsStreamingClient() && !m.IsStreamingServer() {
			unary = append(unary, m)
		}
	}
	return unary
}

func invoke(t *testing.T, conn *grpc.ClientConn, m protoreflect.MethodDescriptor, req proto.Message) error {
	t.Helper()
	return conn.Invoke(t.Context(), controlMethod(string(m.Name())), req, dynamicpb.NewMessage(m.Output()))
}

func isServed(t *testing.T, conn *grpc.ClientConn, m protoreflect.MethodDescriptor) bool {
	t.Helper()
	return status.Code(invoke(t, conn, m, dynamicpb.NewMessage(m.Input()))) != codes.Unimplemented
}

func requestsWithAnUnknownField(t *testing.T, root protoreflect.MessageDescriptor) []*dynamicpb.Message {
	t.Helper()
	var out []*dynamicpb.Message
	var walk func(path []protoreflect.FieldDescriptor, md protoreflect.MessageDescriptor, onPath map[protoreflect.FullName]bool)
	walk = func(path []protoreflect.FieldDescriptor, md protoreflect.MessageDescriptor, onPath map[protoreflect.FullName]bool) {
		req := dynamicpb.NewMessage(root)
		var leaf protoreflect.Message = req
		for _, fd := range path {
			switch {
			case fd.IsList():
				l := leaf.Mutable(fd).List()
				e := l.NewElement()
				l.Append(e)
				leaf = e.Message()
			case fd.IsMap():
				if fd.MapKey().Kind() != protoreflect.StringKind {
					t.Fatalf("no key to build for map %s", fd.FullName())
				}
				m := leaf.Mutable(fd).Map()
				v := m.NewValue()
				m.Set(protoreflect.ValueOfString("k").MapKey(), v)
				leaf = v.Message()
			default:
				leaf = leaf.Mutable(fd).Message()
			}
		}
		unknownField(leaf.Interface(), 9999)
		out = append(out, req)
		for i := range md.Fields().Len() {
			fd := md.Fields().Get(i)
			next := fd.Message()
			if fd.IsMap() {
				next = fd.MapValue().Message()
			}
			if next == nil || onPath[next.FullName()] {
				continue
			}
			onPath[next.FullName()] = true
			walk(append(slices.Clone(path), fd), next, onPath)
			delete(onPath, next.FullName())
		}
	}
	walk(nil, root, map[protoreflect.FullName]bool{root.FullName(): true})
	return out
}

// The fork's server runs its unknown-field check on every request before any handler
// (cmd/ateapi/internal/server/server.go:183), so each served RPC must answer a request with an
// unknown field in any one message exactly as that check answers the request as sent. The
// expected answer comes from the fork's check, which TestCopiesMatchTheFork holds to the pinned
// source; this test proves where the fake runs it. RPCs the fake does not serve stay Unimplemented.
func TestUnknownFieldsAreCheckedOnServedRPCsOnly(t *testing.T) {
	s, _ := fixture(t, Config{Workers: map[string]map[string]string{"a": {"pool": "a"}}})
	conn := serve(t, s)
	forkCheck := ateinterceptors.NewRejectUnknownFieldsUnaryInterceptor(skipUnknownStatusField)
	accept := func(context.Context, any) (any, error) { return nil, nil }
	var served, unserved, refused, skipped int
	for _, m := range unaryControlMethods(t) {
		root := dynamicpb.NewMessage(m.Input())
		unknownField(root, 9999)
		if !isServed(t, conn, m) {
			unserved++
			if err := invoke(t, conn, m, root); status.Code(err) != codes.Unimplemented {
				t.Errorf("%s is not served, but a request with an unknown field got %v, want Unimplemented", m.Name(), err)
			}
			continue
		}
		served++
		if msg := status.Convert(invoke(t, conn, m, root)).Message(); !strings.HasPrefix(msg, "request: Invalid value") {
			t.Errorf("%s answered an unknown field of the request with %q, want a refusal naming the request", m.Name(), msg)
		}
		for _, req := range requestsWithAnUnknownField(t, m.Input()) {
			_, forkErr := forkCheck(t.Context(), req, &grpc.UnaryServerInfo{FullMethod: controlMethod(string(m.Name()))}, accept)
			got := status.Convert(invoke(t, conn, m, req))
			if forkErr == nil {
				skipped++
				if strings.Contains(got.Message(), "unknown field") {
					t.Errorf("%s refused an unknown field the fork skips: %v", m.Name(), got.Err())
				}
				continue
			}
			refused++
			want, _ := apierror.FromError(forkErr)
			if got.Code() != want.Code() || got.Message() != want.Message() {
				t.Errorf("%s answered %v, want the fork's %v", m.Name(), got.Err(), want.Err())
			}
		}
	}
	t.Logf("%d served and %d unserved methods; served requests the fork refuses: %d, skips: %d", served, unserved, refused, skipped)
	if served == 0 || unserved == 0 || refused == 0 || skipped == 0 {
		t.Fatalf("enumerated %d served, %d unserved methods, %d refused and %d skipped requests; each must be above zero", served, unserved, refused, skipped)
	}
}

func unknownField(m proto.Message, num protowire.Number) {
	m.ProtoReflect().SetUnknown(protowire.AppendVarint(protowire.AppendTag(nil, num, protowire.VarintType), 42))
}

// The fork's functional test TestRejectUnknownFields_UpdateActorUserField: an unknown field under
// actor.worker_selector is refused with InvalidArgument naming actor.worker_selector, even when
// actor.status also carries one, and the actor stays as it was. The fork skips status alone on an
// Update, so a create with an unknown field under status is refused before the create drops the
// status, and an unknown field of the request itself is named "request".
func TestUnknownFieldsAreRefusedLikeTheFork(t *testing.T) {
	_, c := fixture(t, Config{Templates: map[string]Template{"test": {Command: []string{"sleep", "60"}}}, Workers: map[string]map[string]string{"slot": nil}})
	ref, uid := actor(t, c, nil)
	_, err := resume(t.Context(), c, ref, uid)
	must(t, err)
	before := readActor(t, c, ref)
	update := proto.Clone(before).(*ateapi.Actor)
	update.WorkerSelector = &ateapi.Selector{MatchLabels: map[string]string{"tier": "1"}}
	unknownField(update.WorkerSelector, 9999)
	unknownField(update.GetStatus().GetWorkerAssignment(), 9998)
	_, err = c.UpdateActor(t.Context(), &ateapi.UpdateActorRequest{Actor: update})
	code(t, err, codes.InvalidArgument)
	if msg := status.Convert(err).Message(); !strings.HasPrefix(msg, "actor.worker_selector: Invalid value") {
		t.Fatalf("refusal %q does not name actor.worker_selector", msg)
	}
	if after := readActor(t, c, ref); !proto.Equal(before, after) {
		t.Fatalf("refused update changed the actor:\nbefore %v\nafter  %v", before, after)
	}
	statusOnly := proto.Clone(before).(*ateapi.Actor)
	unknownField(statusOnly.GetStatus().GetWorkerAssignment(), 9998)
	_, err = c.UpdateActor(t.Context(), &ateapi.UpdateActorRequest{Actor: statusOnly})
	must(t, err)
	create := &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: "test", Name: "with-status"},
		ActorTemplate: &ateapi.ObjectRef{Atespace: "test", Name: "test"},
		Status:        &ateapi.ActorStatus{WorkerAssignment: &ateapi.WorkerAssignment{}},
	}
	unknownField(create.Status.WorkerAssignment, 9998)
	_, err = c.CreateActor(t.Context(), &ateapi.CreateActorRequest{Actor: create})
	code(t, err, codes.InvalidArgument)
	if msg := status.Convert(err).Message(); !strings.HasPrefix(msg, "actor.status.worker_assignment: Invalid value") {
		t.Fatalf("refusal %q does not name actor.status.worker_assignment", msg)
	}
	get := &ateapi.GetActorRequest{Actor: ref}
	unknownField(get, 9999)
	_, err = c.GetActor(t.Context(), get)
	code(t, err, codes.InvalidArgument)
	if msg := status.Convert(err).Message(); !strings.HasPrefix(msg, "request: Invalid value") {
		t.Fatalf("refusal %q does not name the request", msg)
	}
}
