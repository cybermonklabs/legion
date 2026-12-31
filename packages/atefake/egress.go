package atefake

import (
	"context"

	"github.com/sjawhar/legion/atefake/internal/fork/apivalidation"
	"github.com/sjawhar/legion/atefake/internal/fork/defaults"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func (a *localActor) requirePolicy() error {
	if a.policy == nil {
		return status.Error(codes.NotFound, "egress policy not found")
	}
	return nil
}

func (s *Server) GetActorEgressPolicy(ctx context.Context, r *ateapi.GetActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	if err := checkRequest(ctx, apivalidation.Validate_GetActorEgressPolicyRequest, r, nil); err != nil {
		return nil, err
	}
	return call(ctx, s, "GetActorEgressPolicy", nil, func() (*ateapi.EgressPolicy, error) {
		a, err := s.find(refID(r.GetActor()))
		if err != nil {
			return nil, err
		}
		if err := a.requirePolicy(); err != nil {
			return nil, err
		}
		return proto.CloneOf(a.policy), nil
	})
}

func (s *Server) writePolicy(ctx context.Context, ref *ateapi.ObjectRef, p *ateapi.EgressPolicy, update bool) (*ateapi.EgressPolicy, error) {
	meta := p.GetMetadata()
	a, err := s.find(refID(ref))
	if err != nil {
		return nil, err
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
		merged := proto.CloneOf(p)
		merged.Metadata = a.policy.Metadata
		defaults.Apply(merged)
		if err := checkUpdate(ctx, apivalidation.Validate_EgressPolicy, "egress_policy", merged, a.policy); err != nil {
			return nil, err
		}
		p = merged
		meta = proto.CloneOf(a.policy.Metadata)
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
	if err := checkRequest(ctx, apivalidation.Validate_CreateActorEgressPolicyRequest, r, func() {
		if p := r.GetEgressPolicy(); p != nil {
			scrubResourceMetadataForCreate(p.Metadata)
			defaults.Apply(p)
		}
	}); err != nil {
		return nil, err
	}
	return call(ctx, s, "CreateActorEgressPolicy", nil, func() (*ateapi.EgressPolicy, error) {
		return s.writePolicy(ctx, r.GetActor(), r.GetEgressPolicy(), false)
	})
}

func (s *Server) UpdateActorEgressPolicy(ctx context.Context, r *ateapi.UpdateActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	if err := checkRequest(ctx, apivalidation.Validate_UpdateActorEgressPolicyRequest, r, func() {
		if p := r.GetEgressPolicy(); p != nil {
			scrubResourceMetadataForUpdate(p.Metadata)
		}
	}); err != nil {
		return nil, err
	}
	return call(ctx, s, "UpdateActorEgressPolicy", nil, func() (*ateapi.EgressPolicy, error) {
		return s.writePolicy(ctx, r.GetActor(), r.GetEgressPolicy(), true)
	})
}

func (s *Server) DeleteActorEgressPolicy(ctx context.Context, r *ateapi.DeleteActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	if err := checkRequest(ctx, apivalidation.Validate_DeleteActorEgressPolicyRequest, r, nil); err != nil {
		return nil, err
	}
	return call(ctx, s, "DeleteActorEgressPolicy", nil, func() (*ateapi.EgressPolicy, error) {
		a, err := s.find(refID(r.GetActor()))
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
