package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/dispatchops/credentialrequests"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// CredentialRequestOperations binds the operations on a person's credential requests to handlers that run
// on the server that server answers.
func CredentialRequestOperations(server func() *core.Server) []routing.Binding {
	handle := credentialRequestHandlers{server}
	return []routing.Binding{
		routing.Bind(credentialrequests.Decide, handle.decide, routing.Hooks{}),
		routing.Bind(credentialrequests.List, handle.list, routing.Hooks{}),
	}
}

type credentialRequestHandlers struct{ server func() *core.Server }

func (h credentialRequestHandlers) decide(ctx context.Context, in *credentialrequests.DecideInput) (*credentialrequests.DecideAnswer, error) {
	s := &Server{Server: h.server()}
	person, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	client := s.Deps.AgentSecrets
	if client == nil {
		return nil, apicode.Refuse(apicode.FeatureOff, brokerOffMessage)
	}
	if in.Body.State != credentialrequests.Approved && in.Body.Scopes != nil {
		return nil, apicode.Refuse(apicode.InvalidInput, scopesWithoutApprovalMessage)
	}
	_, browser, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	said, err := s.settleCredentialRequest(ctx, client, credentialDecision{
		DecideRequest: cipherwire.DecideRequest{Approver: model.CanonicalLogin(person.(model.Actor).ID), Code: in.Body.Code, Scopes: in.Body.Scopes},
		RecordID:      in.ID, State: in.Body.State, Browser: browser, AsDecided: true,
	})
	if failed, ok := errors.AsType[*brokerCallError](err); ok {
		return nil, &brokerCallError{call: credentialrequests.Relayed(failed.call), err: failed.err}
	}
	if err != nil {
		return nil, err
	}
	decided, err := decidedOf(in.ID, in.Body.State, said)
	if err != nil {
		return nil, err
	}
	return &credentialrequests.DecideAnswer{Body: decided}, nil
}

// decidedOf reads what the broker said of a request once it stood in state: the decision, the
// dismissal, or the record that its code reads where it stood so already.
func decidedOf(id, state string, said json.RawMessage) (credentialrequests.Decided, error) {
	var record struct {
		CredentialID *string    `json:"credential_id"`
		DismissedAt  *time.Time `json:"dismissed_at"`
		Decided      *struct {
			At           time.Time `json:"at"`
			CredentialID *string   `json:"credential_id"`
		} `json:"decided"`
	}
	if err := json.Unmarshal(said, &record); err != nil {
		return credentialrequests.Decided{}, fmt.Errorf("read the secrets broker's answer to a decision: %w", err)
	}
	decided := credentialrequests.Decided{RecordID: id, State: state, DecidedAt: record.DismissedAt, CredentialID: record.CredentialID}
	if record.Decided != nil {
		decided.DecidedAt, decided.CredentialID = &record.Decided.At, record.Decided.CredentialID
	}
	if state != credentialrequests.Approved {
		decided.CredentialID = nil
	}
	return decided, nil
}

// credentialDecision is what one request asks the broker to make of a credential request.
type credentialDecision struct {
	cipherwire.DecideRequest
	RecordID, State string
	Browser         bool
	// AsDecided takes the broker's answer to the decision itself, with no look-up of the record after it.
	AsDecided bool
}

// settleCredentialRequest asks the broker for one decision or dismissal, and returns what the broker then
// says of the request. Where the request stands so already, it returns that and asks for no decision.
func (s *Server) settleCredentialRequest(ctx context.Context, client *ciphercontrol.Approver, asked credentialDecision) (json.RawMessage, error) {
	if asked.State == credentialrequests.Dismissed {
		if err := s.BeforeOutsideWrite(ctx); err != nil {
			return nil, err
		}
		dismissed, err := client.Dismiss(ctx, asked.RecordID, asked.Approver)
		if err != nil {
			return nil, &brokerCallError{call: brokercall.Dismissal, err: err}
		}
		return dismissed.Body, nil
	}
	var standing json.RawMessage
	if asked.Code != nil {
		record, raw, err := lookupMachineRecord(ctx, client, *asked.Code, asked.Browser)
		if err != nil {
			return nil, err
		}
		switch {
		case raw == nil || record.RecordID != asked.RecordID:
		case asked.State == credentialrequests.Denied && record.Service != nil && *record.Service != "":
			if record.State == asked.State {
				standing = raw
			}
		case asked.Scopes == nil && apiform.ChangesNothing(asked.State, record.State, recordSetter(record, asked.Approver), asked.Approver):
			return raw, nil
		}
	}
	if err := s.BeforeOutsideWrite(ctx); err != nil {
		return nil, err
	}
	decided, err := decideCredentialRequest(ctx, client, asked.State == credentialrequests.Approved, asked.RecordID, asked.DecideRequest, asked.Browser)
	if err != nil {
		var brokerErr *ciphercontrol.RefusedError
		if standing != nil && errors.As(err, &brokerErr) &&
			brokerErr.Status == apicode.RecordTerminal.Status() && brokerErr.Refusal.Code == apicode.RecordTerminal.Name() {
			return standing, nil
		}
		return nil, &brokerCallError{call: brokercall.Decision, err: err}
	}
	core.OutsideWriteMayStand(ctx)
	if asked.Code == nil || asked.AsDecided {
		return decided, nil
	}
	record, raw, err := lookupMachineRecord(ctx, client, *asked.Code, asked.Browser)
	switch {
	case err != nil:
		return nil, err
	case raw == nil:
		return nil, fmt.Errorf("the secrets broker decided credential request %s and then read no record by its code", asked.RecordID)
	case record.RecordID != asked.RecordID:
		return nil, fmt.Errorf("the secrets broker decided credential request %s, and its code now reads record %s", asked.RecordID, record.RecordID)
	}
	return raw, nil
}
