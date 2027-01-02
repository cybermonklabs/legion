package access

import (
	"context"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/dispatchops/credentialrequests"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (h credentialRequestHandlers) list(ctx context.Context, in *credentialrequests.ListInput) (*credentialrequests.ListAnswer, error) {
	person, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	broker := h.server().Deps.AgentSecrets
	if broker == nil {
		return nil, apicode.Refuse(apicode.FeatureOff, brokerOffMessage)
	}
	login := model.CanonicalLogin(person.(model.Actor).ID)
	if in.Limit == 0 {
		return countRequests(ctx, broker, login, in.State)
	}
	if in.PageToken.Set && in.PageToken.Value == "" {
		// The client leaves an empty place out, so the broker would answer the first page again.
		return nil, apicode.Refuse(apicode.PageTokenInvalid, "%s", brokercall.FixedMessages[apicode.PageTokenInvalid])
	}
	page := ciphercontrol.PendingPage{
		State: in.State, OldestFirst: in.Sort == "requested_at", Limit: in.Limit, After: in.PageToken.Value,
	}
	answer, err := broker.PendingPage(ctx, login, page)
	if err != nil {
		return nil, &brokerCallError{call: credentialrequests.PageCall, err: err}
	}
	list, err := answer.Read()
	if err != nil {
		return nil, err
	}
	cipher.SortPending(list.Pending, page.OldestFirst)
	requests := credentialrequests.CredentialRequestsPageV2{Items: list.Pending}
	if requests.Items == nil {
		requests.Items = []cipherwire.PendingEntry{}
	}
	if list.NextAfter != "" {
		address := in.Address()
		next := continuation.NextTarget(address.EscapedPath(), address.Query(), list.NextAfter)
		requests.Next = &next
	}
	return &credentialrequests.ListAnswer{Body: requests}, nil
}

func countRequests(ctx context.Context, broker *ciphercontrol.Approver, login, state string) (*credentialrequests.ListAnswer, error) {
	answer, err := cipher.PendingCount(ctx, broker, login, state)
	if err != nil {
		return nil, &brokerCallError{call: credentialrequests.CountCall, err: err}
	}
	count, err := answer.Read()
	if err != nil {
		return nil, err
	}
	return &credentialrequests.ListAnswer{Body: credentialrequests.CredentialRequestsPageV2{
		Items: []cipherwire.PendingEntry{}, Total: &count.Pending,
	}}, nil
}
