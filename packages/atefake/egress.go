package atefake

import (
	"context"

	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/apierror"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/apivalidation"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/defaults"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/resources"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func (s *Server) GetActorEgressPolicy(ctx context.Context, r *ateapi.GetActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	if err := checkRequest(ctx, s.gates, ateapi.Control_GetActorEgressPolicy_FullMethodName, apivalidation.ValidateGetActorEgressPolicyRequest, r, nil); err != nil {
		return nil, err
	}
	return call(ctx, s, "GetActorEgressPolicy", nil, func() (*ateapi.EgressPolicy, error) {
		a := s.actors[refID(r.GetActor())]
		if a == nil || a.policy == nil {
			return nil, apierror.NotFound("EgressPolicy for actor %s not found", resources.ActorRefFromObjectRef(r.GetActor())).WithCause(store.ErrNotFound)
		}
		return proto.CloneOf(a.policy), nil
	})
}

func (s *Server) createPolicy(ref *ateapi.ObjectRef, p *ateapi.EgressPolicy) (*ateapi.EgressPolicy, error) {
	a := s.actors[refID(ref)]
	switch {
	case a == nil:
		return nil, store.ErrFailedPrecondition
	case a.policy != nil:
		return nil, store.ErrAlreadyExists
	}
	a.policy = proto.CloneOf(p)
	a.policy.Metadata = newMetadata(ref.GetAtespace(), "default")
	return proto.CloneOf(a.policy), nil
}

func (s *Server) updatePolicy(ctx context.Context, ref *ateapi.ObjectRef, p *ateapi.EgressPolicy) (*ateapi.EgressPolicy, error) {
	precondition := store.PreconditionFrom(p)
	if err := precondition.ValidateRequired(); err != nil {
		return nil, err
	}
	a := s.actors[refID(ref)]
	if a == nil || a.policy == nil {
		return nil, store.ErrNotFound
	}
	if err := precondition.Check(a.policy.Metadata); err != nil {
		return nil, err
	}
	updated := proto.CloneOf(p)
	updated.Metadata = a.policy.Metadata
	defaults.Apply(updated)
	if errs := apivalidation.ValidateEgressPolicyUpdate(previewContext(ctx, s.gates), s.gates, field.NewPath("egress_policy"), updated, a.policy); len(errs) > 0 {
		return nil, resources.ToAPIError(errs)
	}
	updated.Metadata = proto.CloneOf(a.policy.Metadata)
	bump(updated.Metadata)
	a.policy = updated
	return proto.CloneOf(a.policy), nil
}

func (s *Server) deletePolicy(ref *ateapi.ObjectRef, precondition store.Precondition) (*ateapi.EgressPolicy, error) {
	a := s.actors[refID(ref)]
	if a == nil || a.policy == nil {
		return nil, store.ErrNotFound
	}
	if err := precondition.Check(a.policy.Metadata); err != nil {
		return nil, err
	}
	deleted := a.policy
	a.policy = nil
	deleted.Metadata.DeleteTime = timestamppb.Now()
	return deleted, nil
}

func (s *Server) CreateActorEgressPolicy(ctx context.Context, r *ateapi.CreateActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	if err := checkRequest(ctx, s.gates, ateapi.Control_CreateActorEgressPolicy_FullMethodName, apivalidation.ValidateCreateActorEgressPolicyRequest, r, func() {
		if p := r.GetEgressPolicy(); p != nil {
			scrubResourceMetadataForCreate(p.Metadata)
			defaults.Apply(p)
		}
	}); err != nil {
		return nil, err
	}
	return call(ctx, s, "CreateActorEgressPolicy", nil, func() (*ateapi.EgressPolicy, error) {
		return mapEgressPolicyWrite(s.createPolicy(r.GetActor(), r.GetEgressPolicy()))
	})
}

func (s *Server) UpdateActorEgressPolicy(ctx context.Context, r *ateapi.UpdateActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	if err := checkRequest(ctx, s.gates, ateapi.Control_UpdateActorEgressPolicy_FullMethodName, apivalidation.ValidateUpdateActorEgressPolicyRequest, r, func() {
		if p := r.GetEgressPolicy(); p != nil {
			scrubResourceMetadataForUpdate(p.Metadata)
		}
	}); err != nil {
		return nil, err
	}
	return call(ctx, s, "UpdateActorEgressPolicy", nil, func() (*ateapi.EgressPolicy, error) {
		return mapEgressPolicyWrite(s.updatePolicy(ctx, r.GetActor(), r.GetEgressPolicy()))
	})
}

func (s *Server) DeleteActorEgressPolicy(ctx context.Context, r *ateapi.DeleteActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	if err := checkRequest(ctx, s.gates, ateapi.Control_DeleteActorEgressPolicy_FullMethodName, apivalidation.ValidateDeleteActorEgressPolicyRequest, r, nil); err != nil {
		return nil, err
	}
	return call(ctx, s, "DeleteActorEgressPolicy", nil, func() (*ateapi.EgressPolicy, error) {
		return mapEgressPolicyWrite(s.deletePolicy(r.GetActor(), toPreconditions(r.GetOptions())))
	})
}
