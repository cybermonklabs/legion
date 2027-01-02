package access

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/dispatchops/grants"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"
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
		routing.Bind(grants.End, handle.end, routing.Hooks{
			AuthorizeRequestKey: func(ctx context.Context, request *routing.Request) error {
				return refuseRestrictedEnd(ctx, request.Callers, request.PathValue("id"))
			},
		}),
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
	all, err := grantsOf(ctx, client, login, in.Kind)
	if err != nil {
		return nil, err
	}
	items, next := keyset.Sort(page.Page, all, func(grant grants.Grant) keyset.Place {
		return keyset.Place{keyset.IntegerValue(grant.CreatedAt.UnixMicro()), keyset.TextValue(grant.ID)}
	})
	return &grants.ListAnswer{Body: dispatchwire.List[grants.Grant]{Items: items, Total: len(all), Next: next}}, nil
}

// refuseRestrictedEnd runs before the request's key is taken, as the sight gate does at
// DELETE /credential-grants/{id}, and in the handler for a request without a key.
func refuseRestrictedEnd(ctx context.Context, callers routing.Callers, grant string) error {
	if kind, _ := brokerGrant(grant); kind != grants.KindCredential {
		return nil
	}
	viewer, err := callers.Viewer(ctx)
	if err != nil {
		return err
	}
	return core.FullMemberRefusal("a restricted member ends no grant of a secret", viewer.(model.Viewer))
}

func (h grantHandlers) end(ctx context.Context, in *grants.EndInput) (*grants.EndAnswer, error) {
	s := h.server()
	if err := refuseRestrictedEnd(ctx, in.Callers(), in.ID); err != nil {
		return nil, err
	}
	kind, id := brokerGrant(in.ID)
	login, client, err := brokerPerson(s, in.Callers())
	if err != nil {
		return nil, err
	}
	if kind == "" {
		return nil, apicode.RefuseInput("id", apicode.InvalidInput,
			"the id names no kind of grant: put %s, %s or %s and a dot in front of it, as GET /api/v2/me/grants gives it",
			grants.KindCredential, grants.KindMachineLogin, grants.KindSignIn)
	}
	if id == "" {
		return nil, apicode.Refuse(apicode.CredentialGrantNotFound, "no grant has this id: take one from GET /api/v2/me/grants as it came")
	}
	if err := s.BeforeOutsideWrite(ctx); err != nil {
		return nil, err
	}
	call := grants.EndCredential
	switch kind {
	case grants.KindMachineLogin:
		call = grants.EndMachineLogin
		_, err = client.RevokeMachineLogin(ctx, id, login)
	case grants.KindSignIn:
		call = grants.EndSignIn
		_, err = client.RevokeSignIn(ctx, id, login)
	default:
		_, err = client.RevokeByApprover(ctx, id, login)
	}
	if err != nil {
		return nil, &brokerCallError{call: call, err: err}
	}
	return &grants.EndAnswer{}, nil
}

func brokerPerson(s *core.Server, callers routing.Callers) (string, *ciphercontrol.Approver, error) {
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

func brokerGrant(grant string) (kind, id string) {
	kind, id, _ = strings.Cut(grant, ".")
	switch {
	case kind == grant:
		return "", ""
	case kind != grants.KindCredential && kind != grants.KindMachineLogin && kind != grants.KindSignIn:
		return "", ""
	}
	if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
		return kind, ""
	}
	return kind, id
}

func grantsOf(ctx context.Context, client *ciphercontrol.Approver, login, kind string) ([]grants.Grant, error) {
	var all []grants.Grant
	for _, list := range []struct {
		kind string
		read func(context.Context, *ciphercontrol.Approver, string) ([]grants.Grant, error)
	}{
		{grants.KindCredential, secretGrants}, {grants.KindMachineLogin, machineLoginGrants}, {grants.KindSignIn, signInGrants},
	} {
		if kind != "" && kind != list.kind {
			continue
		}
		some, err := list.read(ctx, client, login)
		if err != nil {
			return nil, err
		}
		all = append(all, some...)
	}
	return all, nil
}

func secretGrants(ctx context.Context, client *ciphercontrol.Approver, login string) ([]grants.Grant, error) {
	said, err := brokerList(ctx, client.Grants, grants.ListCredentials, login)
	listed := make([]grants.Grant, len(said.Grants))
	for at, grant := range said.Grants {
		listed[at] = grants.Grant{
			ID: grantID(grants.KindCredential, grant.GrantID), Kind: grants.KindCredential, CreatedAt: grant.CreatedAt,
			Credential: &grants.SecretGrant{
				Names: append([]string{}, grant.Names...), Granted: grant.Granted, RecordID: grant.RecordID, Approver: grant.Approver,
				DecidedBy: grant.DecidedBy, ExpiresAt: grant.ExpiresAt, Session: grants.GrantSession(grant.Enrollment),
			},
		}
	}
	return listed, err
}

func machineLoginGrants(ctx context.Context, client *ciphercontrol.Approver, login string) ([]grants.Grant, error) {
	said, err := brokerList(ctx, client.MachineLogins, grants.ListMachineLogins, login)
	listed := make([]grants.Grant, len(said.Credentials))
	for at, login := range said.Credentials {
		listed[at] = grants.Grant{
			ID: grantID(grants.KindMachineLogin, login.CredentialID), Kind: grants.KindMachineLogin, CreatedAt: login.IssuedAt,
			MachineLogin: &grants.MachineLogin{
				CredentialID: login.CredentialID, Host: login.Host, Service: login.Service, Subject: login.Subject, Person: login.Person,
				ApprovedBy: login.ApprovedBy, ExpiresAt: login.ExpiresAt, Expired: login.Expired, DispatchScopes: login.DispatchScopes, Reason: login.Reason,
			},
		}
	}
	return listed, err
}

func signInGrants(ctx context.Context, client *ciphercontrol.Approver, login string) ([]grants.Grant, error) {
	said, err := brokerList(ctx, client.SignIns, grants.ListSignIns, login)
	listed := make([]grants.Grant, len(said.SignIns))
	for at, signIn := range said.SignIns {
		listed[at] = grants.Grant{
			ID: grantID(grants.KindSignIn, signIn.SignInID), Kind: grants.KindSignIn, CreatedAt: signIn.CreatedAt,
			SignIn: &grants.SignIn{Machine: signIn.Machine, Thumbprint: signIn.Thumbprint, LastUsedAt: signIn.LastUsedAt, Approve: signIn.Approve},
		}
	}
	return listed, err
}

func brokerList[T any](ctx context.Context, read func(context.Context, string) (ciphercontrol.Answer[T], error), call brokercall.Call, login string) (T, error) {
	said, err := read(ctx, login)
	if err != nil {
		var none T
		return none, &brokerCallError{call: call, err: err}
	}
	return said.Read()
}
