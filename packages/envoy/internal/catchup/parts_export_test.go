package catchup

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func ContextPartForTest(ctx context.Context, s *Service, sid, cid string, verb listenerwire.CatchupVerb, request native.ContextPartRequest) (native.ContextPartAnswer, error) {
	return s.contextPart(ctx, sid, cid, verb, request)
}

func ContextManifestForTest(ctx context.Context, s *Service, sid, cid string, verb listenerwire.CatchupVerb, request native.ContextManifest) (native.ContextCommitAnswer, error) {
	commit, _, err := s.contextManifest(ctx, sid, cid, verb, request)
	return commit, err
}

func ContextRefusalForTest(change string, err error) native.ContextRefusal {
	return contextRefusal(change, err)
}

func ConsumeOwnerRetirementsForTest(ctx context.Context, s *Service) (*bus.Consumption, error) {
	return s.consumeRetirements(ctx)
}

var OwnerRetirementChange = ownerRetirementChange
