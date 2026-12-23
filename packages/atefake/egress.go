package atefake

import (
	"context"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func (s *Server) findPolicy(ref *ateapi.ObjectRef, name string) (*localActor, error) {
	if name != "default" {
		return nil, status.Error(codes.InvalidArgument, "egress policy name must be default")
	}
	return s.find(refID(ref))
}

func (a *localActor) requirePolicy() error {
	if a.policy == nil {
		return status.Error(codes.NotFound, "egress policy not found")
	}
	return nil
}

func (s *Server) GetActorEgressPolicy(ctx context.Context, r *ateapi.GetActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	return call(ctx, s, "GetActorEgressPolicy", nil, func() (*ateapi.EgressPolicy, error) {
		a, err := s.findPolicy(r.GetActor(), r.GetName())
		if err != nil {
			return nil, err
		}
		if err := a.requirePolicy(); err != nil {
			return nil, err
		}
		return proto.CloneOf(a.policy), nil
	})
}

func (s *Server) writePolicy(ref *ateapi.ObjectRef, p *ateapi.EgressPolicy, update bool) (*ateapi.EgressPolicy, error) {
	meta := p.GetMetadata()
	a, err := s.findPolicy(ref, meta.GetName())
	if err != nil {
		return nil, err
	}
	if meta.GetAtespace() != ref.GetAtespace() {
		return nil, status.Error(codes.InvalidArgument, "policy atespace must match actor")
	}
	if update {
		if err := a.requirePolicy(); err != nil {
			return nil, err
		}
		if meta.GetUid() == "" || meta.GetVersion() == 0 {
			return nil, status.Error(codes.InvalidArgument, "policy update requires UID and version")
		}
		if err := guard(a.policy.Metadata, meta.GetUid(), meta.GetVersion()); err != nil {
			return nil, err
		}
		meta = a.policy.Metadata
		bump(meta)
	} else {
		if a.policy != nil {
			return nil, status.Error(codes.AlreadyExists, "egress policy already exists")
		}
		meta = newMetadata(ref.GetAtespace(), "default")
	}
	a.policy = proto.CloneOf(p)
	a.policy.Metadata = meta
	return proto.CloneOf(a.policy), nil
}

func (s *Server) CreateActorEgressPolicy(ctx context.Context, r *ateapi.CreateActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	return call(ctx, s, "CreateActorEgressPolicy", nil, func() (*ateapi.EgressPolicy, error) {
		return s.writePolicy(r.GetActor(), r.GetEgressPolicy(), false)
	})
}

func (s *Server) UpdateActorEgressPolicy(ctx context.Context, r *ateapi.UpdateActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	return call(ctx, s, "UpdateActorEgressPolicy", nil, func() (*ateapi.EgressPolicy, error) {
		return s.writePolicy(r.GetActor(), r.GetEgressPolicy(), true)
	})
}

func (s *Server) DeleteActorEgressPolicy(ctx context.Context, r *ateapi.DeleteActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	return call(ctx, s, "DeleteActorEgressPolicy", nil, func() (*ateapi.EgressPolicy, error) {
		a, err := s.findPolicy(r.GetActor(), r.GetName())
		if err != nil {
			return nil, err
		}
		if err := a.requirePolicy(); err != nil {
			return nil, err
		}
		if err := guard(a.policy.Metadata, r.GetOptions().GetUid(), r.GetOptions().GetVersion()); err != nil {
			return nil, err
		}
		p := a.policy
		a.policy = nil
		return p, nil
	})
}
