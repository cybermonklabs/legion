package catchup

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *Service) serveReceipt(ctx context.Context, p *logins, msg *nats.Msg) (outcome string, cause lists.Cause) {
	return serveCall(ctx, s, p, msg, callForm[native.SessionReceiptRequest, native.SessionPlaces]{
		verb:   native.SessionCallVerbReceipt,
		decode: native.DecodeSessionReceiptRequest,
		id:     func(request native.SessionReceiptRequest) string { return request.RequestID },
		carryOut: func(ctx context.Context, caller calls.Caller, request native.SessionReceiptRequest) (native.SessionPlaces, error) {
			return s.calls.Receipt(ctx, p.conns(), caller, request)
		},
		encode:  native.EncodeSessionReceiptAnswer,
		outcome: func(native.SessionPlaces) string { return outcomeStored },
	})
}

func (s *Service) serveRefuse(ctx context.Context, p *logins, msg *nats.Msg) (outcome string, cause lists.Cause) {
	return serveCall(ctx, s, p, msg, callForm[native.SessionRefuseRequest, native.SessionRefuseResult]{
		verb:   native.SessionCallVerbRefuse,
		decode: native.DecodeSessionRefuseRequest,
		id:     func(request native.SessionRefuseRequest) string { return request.RequestID },
		carryOut: func(ctx context.Context, caller calls.Caller, request native.SessionRefuseRequest) (native.SessionRefuseResult, error) {
			return s.calls.Refuse(ctx, p.conns(), caller, request)
		},
		encode:  native.EncodeSessionRefuseAnswer,
		outcome: func(result native.SessionRefuseResult) string { return result.Status },
	})
}
