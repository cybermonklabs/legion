package atefake

import (
	"context"
	"net"
	"slices"
	"strings"
	"testing"

	"go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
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

func TestRequestsTheForkRefusesAreRefused(t *testing.T) {
	_, c := fixture(t, Config{Workers: map[string]map[string]string{"a": {"pool": "a"}, "b": nil}})
	for _, r := range refusals(t, c) {
		t.Run(r.rpc+", "+r.name, func(t *testing.T) {
			err := r.call(t.Context())
			code(t, err, codes.InvalidArgument)
			if msg := status.Convert(err).Message(); !strings.HasPrefix(strings.TrimPrefix(msg, "["), r.field+": ") {
				t.Fatalf("refusal %q does not start with %s, so it is not the request validation's error", msg, r.field)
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
	s, c := fixture(t, Config{Workers: map[string]map[string]string{"a": {"pool": "a"}, "b": nil}})
	covered := map[string]bool{}
	for _, r := range refusals(t, c) {
		covered[r.rpc] = true
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	g := grpc.NewServer()
	s.Register(g)
	go func() { _ = g.Serve(l) }()
	t.Cleanup(g.Stop)
	conn, err := grpc.NewClient(l.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	must(t, err)
	t.Cleanup(func() { must(t, conn.Close()) })
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(ateapi.Control_ServiceDesc.ServiceName))
	must(t, err)
	methods := d.(protoreflect.ServiceDescriptor).Methods()
	served := 0
	for i := range methods.Len() {
		m := methods.Get(i)
		if m.IsStreamingClient() || m.IsStreamingServer() {
			continue
		}
		in, out := dynamicpb.NewMessage(m.Input()), dynamicpb.NewMessage(m.Output())
		err := conn.Invoke(t.Context(), "/"+ateapi.Control_ServiceDesc.ServiceName+"/"+string(m.Name()), in, out)
		if status.Code(err) == codes.Unimplemented {
			continue
		}
		served++
		if !covered[string(m.Name())] {
			t.Errorf("%s is served but has no refused request in refusals", m.Name())
		}
	}
	if served == 0 {
		t.Fatalf("found no served method among %d", methods.Len())
	}
}
