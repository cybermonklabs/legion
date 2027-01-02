package access

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/dispatchops/grants"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// GrantOperations binds the operations on a person's grants to handlers that run on the server that
// server answers.
func GrantOperations(server func() *core.Server) []routing.Binding {
	handle := grantHandlers{server}
	return []routing.Binding{
		routing.Bind(grants.List, handle.list, routing.Hooks{}),
		routing.Bind(grants.End, handle.end, routing.Hooks{}),
	}
}

type grantHandlers struct{ server func() *core.Server }

func (h grantHandlers) list(ctx context.Context, in *grants.ListInput) (*grants.ListAnswer, error) {
	login, client, err := brokerPerson(h.server(), in.Callers())
	if err != nil {
		return nil, err
	}
	page, err := grants.Pages.Open(in.Address(), in.Limit)
	if err != nil {
		return nil, err
	}
	all, err := grantsOf(ctx, client, login)
	if err != nil {
		return nil, err
	}
	items, next := keyset.Sort(page.Page, all, func(grant grants.Grant) keyset.Place {
		return keyset.Place{keyset.IntegerValue(grant.CreatedAt.UnixMicro()), keyset.TextValue(grant.ID)}
	})
	return &grants.ListAnswer{Body: dispatchwire.List[grants.Grant]{Items: items, Total: len(all), Next: next}}, nil
}

func (h grantHandlers) end(ctx context.Context, in *grants.EndInput) (*grants.EndAnswer, error) {
	s := h.server()
	kind, id, named := brokerGrant(in.ID)
	if kind == grants.KindCredential {
		viewer, err := in.Callers().Viewer(ctx)
		if err != nil {
			return nil, err
		}
		if err := core.FullMemberRefusal("a restricted member ends no grant of a secret", viewer.(model.Viewer)); err != nil {
			return nil, err
		}
	}
	login, client, err := brokerPerson(s, in.Callers())
	if err != nil {
		return nil, err
	}
	if !named {
		return nil, apicode.Refuse(apicode.CredentialGrantNotFound, "no grant has this id: take one from GET /api/v2/me/grants as it came")
	}
	revoke, call := client.RevokeByApprover, grants.EndCredential
	switch kind {
	case grants.KindMachineLogin:
		revoke, call = client.RevokeMachineLogin, grants.EndMachineLogin
	case grants.KindSignIn:
		revoke, call = client.RevokeSignIn, grants.EndSignIn
	}
	if err := s.BeforeOutsideWrite(ctx); err != nil {
		return nil, err
	}
	if _, err := revoke(ctx, id, login); err != nil {
		return nil, &brokerCallError{call: call, err: err}
	}
	return &grants.EndAnswer{}, nil
}

// brokerPerson is the login that the broker knows the acting person by, and the client that asks it.
func brokerPerson(s *core.Server, callers routing.Callers) (string, *cipher.Client, error) {
	person, err := callers.Person()
	if err != nil {
		return "", nil, err
	}
	if s.Deps.AgentSecrets == nil {
		return "", nil, apicode.Refuse(apicode.FeatureOff, brokerOffMessage)
	}
	return model.CanonicalLogin(person.(model.Actor).ID), s.Deps.AgentSecrets, nil
}

func grantID(kind, id string) string { return kind + "." + id }

// brokerGrant is the kind and the broker's id that an id of the list names. The broker's ids are UUIDs, and
// no other text goes to it.
func brokerGrant(grant string) (kind, id string, named bool) {
	kind, id, _ = strings.Cut(grant, ".")
	switch kind {
	case grants.KindCredential, grants.KindMachineLogin, grants.KindSignIn:
	default:
		return kind, "", false
	}
	parsed, err := uuid.Parse(id)
	return kind, id, err == nil && parsed.String() == id
}

func grantsOf(ctx context.Context, client *cipher.Client, login string) ([]grants.Grant, error) {
	var (
		all     []grants.Grant
		secrets cipherwire.ApproverGrantsResponse
		logins  cipherwire.LauncherCredentialsResponse
		signIns cipherwire.PersonSignInsResponse
	)
	for _, list := range []struct {
		read func(context.Context, string) (json.RawMessage, error)
		call brokercall.Call
		into any
	}{
		{client.Grants, grants.ListCredentials, &secrets},
		{client.MachineLogins, grants.ListMachineLogins, &logins},
		{client.SignIns, grants.ListSignIns, &signIns},
	} {
		said, err := list.read(ctx, login)
		if err != nil {
			return nil, &brokerCallError{call: list.call, err: err}
		}
		if err := json.Unmarshal(said, list.into); err != nil {
			return nil, fmt.Errorf("read the secrets broker's answer to %s: %w", list.call.Routes[0], err)
		}
	}
	for _, grant := range secrets.Grants {
		all = append(all, grants.Grant{
			ID: grantID(grants.KindCredential, grant.GrantID), Kind: grants.KindCredential, CreatedAt: grant.CreatedAt,
			Credential: &grants.SecretGrant{
				Names: append([]string{}, grant.Names...), Granted: grant.Granted, RecordID: grant.RecordID, Approver: grant.Approver,
				DecidedBy: grant.DecidedBy, ExpiresAt: grant.ExpiresAt, Session: grants.GrantSession(grant.Enrollment),
			},
		})
	}
	for _, login := range logins.Credentials {
		all = append(all, grants.Grant{
			ID: grantID(grants.KindMachineLogin, login.CredentialID), Kind: grants.KindMachineLogin, CreatedAt: login.IssuedAt,
			MachineLogin: &grants.MachineLogin{
				CredentialID: login.CredentialID, Host: login.Host, Service: login.Service, Subject: login.Subject, Person: login.Person,
				ApprovedBy: login.ApprovedBy, ExpiresAt: login.ExpiresAt, Expired: login.Expired, DispatchScopes: login.DispatchScopes, Reason: login.Reason,
			},
		})
	}
	for _, signIn := range signIns.SignIns {
		all = append(all, grants.Grant{
			ID: grantID(grants.KindSignIn, signIn.SignInID), Kind: grants.KindSignIn, CreatedAt: signIn.CreatedAt,
			SignIn: &grants.SignIn{Machine: signIn.Machine, Thumbprint: signIn.Thumbprint, LastUsedAt: signIn.LastUsedAt, Approve: signIn.Approve},
		})
	}
	return all, nil
}
