package access

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/dispatchops/credentialrequests"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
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
	if in.LoginCode.Set {
		return h.loginByCode(ctx, broker, in)
	}
	login := model.CanonicalLogin(person.(model.Actor).ID)
	if in.Limit == 0 {
		return countRequests(ctx, broker, login, in.State)
	}
	if in.PageToken.Set && in.PageToken.Value == "" {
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
	requests := credentialrequests.CredentialRequestsPageV2{Items: make([]credentialrequests.CredentialRequestV2, len(list.Pending))}
	for index, entry := range list.Pending {
		requests.Items[index] = waitingRequest(entry)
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
		Items: []credentialrequests.CredentialRequestV2{}, Total: &count.Pending,
	}}, nil
}

// loginByCode finds the one login whose code the caller typed, for a page of one row, or of none where no
// login has that code. The answer is for that one request, so no cache keeps it.
func (h credentialRequestHandlers) loginByCode(ctx context.Context, broker *ciphercontrol.Approver, in *credentialrequests.ListInput) (*credentialrequests.ListAnswer, error) {
	if in.LoginCode.Value == "" {
		return nil, apicode.Refuse(apicode.InvalidInput, "the header %s holds no code: send the code that the machine shows, or no such header for the list", credentialrequests.LoginCodeHeader)
	}
	if in.Address().RawQuery != "" {
		return nil, apicode.Refuse(apicode.InvalidInput, "the header %s finds one login, which no query key narrows: send it with no query", credentialrequests.LoginCodeHeader)
	}
	_, browser, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	record, raw, err := lookupMachineRecord(ctx, broker, in.LoginCode.Value, browser)
	if failed, ok := errors.AsType[*brokerCallError](err); ok {
		return nil, &brokerCallError{call: credentialrequests.LookupCall, err: failed.err}
	}
	if err != nil {
		return nil, err
	}
	found := []credentialrequests.CredentialRequestV2{}
	if raw != nil {
		found = append(found, loginOf(record))
	}
	return &credentialrequests.ListAnswer{CacheControl: "private, no-store", Body: credentialrequests.CredentialRequestsPageV2{Items: found}}, nil
}

func waitingRequest(entry cipherwire.PendingEntry) credentialrequests.CredentialRequestV2 {
	return credentialrequests.CredentialRequestV2{
		RecordID: entry.RecordID, Kind: entry.Kind, Identifiers: entry.Identifiers, RequestedAt: entry.RequestedAt,
		Session: entry.Session, ApproveURL: entry.ApproveURL, State: entry.State, ExpiresAt: entry.ExpiresAt,
		DispatchScopes: entry.DispatchScopes, Reason: entry.Reason,
	}
}

func loginOf(record cipherwire.RecordResponse) credentialrequests.CredentialRequestV2 {
	found := credentialrequests.CredentialRequestV2{
		RecordID: record.RecordID, Kind: record.Kind, Identifiers: record.Identifiers, RequestedAt: record.RequestedAt,
		Session: record.Session, State: record.State, ExpiresAt: record.ExpiresAt,
		DispatchScopes: record.DispatchScopes, Reason: record.Reason,
		Login: &credentialrequests.CredentialRequestLoginV2{
			Approver: record.Approver, MachineAccount: record.MachineAccount, Thumbprint: record.Thumbprint,
			Service: record.Service, LifetimeSeconds: record.LifetimeSeconds, RulesVersion: record.RulesVersion,
		},
	}
	if record.Decided != nil {
		found.Login.Decided = &credentialrequests.CredentialRequestDecisionV2{
			Event: record.Decided.Event, At: record.Decided.At, CredentialID: record.Decided.CredentialID,
		}
	}
	return found
}
