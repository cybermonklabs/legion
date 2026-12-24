package actors

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type guardClient struct {
	ateapi.ControlClient
	t     *testing.T
	calls int
}

func (c *guardClient) GetActor(_ context.Context, req *ateapi.GetActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	return &ateapi.Actor{Metadata: &ateapi.ResourceMetadata{Atespace: req.Actor.Atespace, Name: req.Actor.Name, Uid: "replacement", Version: 1}}, nil
}

func (c *guardClient) ResumeActor(_ context.Context, req *ateapi.ResumeActorRequest, _ ...grpc.CallOption) (*ateapi.ResumeActorResponse, error) {
	c.calls++
	if req.GetOptions().GetUid() != "held-uid" {
		c.t.Fatalf("resume carried UID guard %q, want held-uid", req.GetOptions().GetUid())
	}
	return nil, status.Error(codes.Aborted, "UID changed")
}

func TestActorReadAndLifecycleRefuseReplacement(t *testing.T) {
	ctx := context.Background()
	client := &guardClient{t: t}
	r := &Runtime{client: client, project: "example", atespace: "legion-example"}
	row := store.ActorOwnerRecord{Key: store.ActorOwnerKey{Project: "example"}, Atespace: "legion-example", ActorName: "recorded-name", ActorUID: "held-uid"}
	if got, err := r.GetActor(ctx, row); got != nil || status.Code(err) != codes.Aborted {
		t.Fatalf("replacement read: got %v, %v; want a UID refusal", got, err)
	}
	if err := r.ResumeActor(ctx, row); status.Code(err) != codes.Aborted || client.calls != 1 {
		t.Fatalf("replacement resume: got %v with %d calls; want one guarded refusal", err, client.calls)
	}
	row.ActorUID = ""
	if err := r.ResumeActor(ctx, row); err == nil || client.calls != 1 {
		t.Fatalf("a missing owner UID reached the actor API: err %v, calls %d", err, client.calls)
	}
}
