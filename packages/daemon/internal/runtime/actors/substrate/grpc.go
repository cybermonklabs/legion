package substrate

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const policyName = "default"

const previewHeader = "Ate-Preview-Allowed"

const lifecycleTimeout = 20 * time.Minute

func lifecycleContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), lifecycleTimeout)
}

type grpcClient struct{ control ateapi.ControlClient }

// New adapts a connection to Agent Substrate's Control service. The caller keeps and closes conn.
// The client's promise that it never sends again a call that the server may have acted on holds
// only when conn has no retry policy, from its dial options or from a service config: the owner
// sends each call again itself, with the same request ID or UID. DialControl makes a connection
// with no retry policy.
func New(conn grpc.ClientConnInterface) Client {
	return &grpcClient{control: ateapi.NewControlClient(conn)}
}

// NewReader adapts a connection to Agent Substrate's Control service for reads: see Reader.
func NewReader(conn grpc.ClientConnInterface) Reader {
	return &grpcClient{control: ateapi.NewControlClient(conn)}
}

// Control is where the daemon reaches Agent Substrate's Control API, and how: Origin is its HTTPS
// origin, whose host the API's certificate must hold, from a certificate authority of the system's
// roots; TokenFile holds the bearer token each call carries.
type Control struct {
	Origin    string
	TokenFile string

	roots *x509.CertPool // the roots trusted for the API in this package's tests; the system's when nil
}

// DialControl connects to Agent Substrate's Control API over TLS. Each call carries the bearer
// token that the token file holds then, less the white space around it, so a token rotated in
// place is sent from the next call; a call while the file is missing or empty fails with
// Unavailable before anything is sent. The dial refuses a token file that is missing or empty. The
// token reaches only the API, never an actor. The caller closes the connection.
func DialControl(c Control) (Client, *grpc.ClientConn, error) {
	target, serverName, err := controlOrigin(c.Origin)
	if err != nil {
		return nil, nil, err
	}
	if _, err := readToken(c.TokenFile); err != nil {
		return nil, nil, err
	}
	return dialControl("dns:///"+target, serverName, c.roots, tokenFile{path: c.TokenFile})
}

func controlOrigin(origin string) (target, serverName string, err error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", "", errors.New("the Agent Substrate API address must be an HTTPS origin")
	}
	target = u.Host
	if u.Port() == "" {
		target += ":443"
	}
	return target, u.Hostname(), nil
}

// tokenFile is the per-call credential of the Control API: the bearer token its file holds at
// each call. It goes only over TLS. A call whose token cannot be read fails with Unavailable, as
// nothing of it was sent: the owner sends it again, and does not take it for Agent Substrate's
// answer (Answered). gRPC would make any other error of a credential Unauthenticated, which is an
// answer.
type tokenFile struct{ path string }

func (f tokenFile) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	token, err := readToken(f.path)
	if err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	return map[string]string{"authorization": "Bearer " + token}, nil
}

func (tokenFile) RequireTransportSecurity() bool { return true }

// readToken is the token that path holds, less the white space around it. A file that is missing,
// empty or holds white space within the token is refused: no call goes out without a token.
func readToken(path string) (string, error) {
	held, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read the daemon's Agent Substrate API token: %w", err)
	}
	token := strings.TrimSpace(string(held))
	switch {
	case token == "":
		return "", fmt.Errorf("the daemon's Agent Substrate API token file %s is empty", path)
	case strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r == 0x7f }):
		return "", fmt.Errorf("the daemon's Agent Substrate API token file %s holds white space or a control character within its token", path)
	}
	return token, nil
}

func dialControl(target, serverName string, roots *x509.CertPool, creds credentials.PerRPCCredentials) (Client, *grpc.ClientConn, error) {
	conn, err := grpc.NewClient(target,
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12, ServerName: serverName, RootCAs: roots})),
		grpc.WithPerRPCCredentials(creds),
		grpc.WithDisableServiceConfig(),
		grpc.WithDisableRetry())
	if err != nil {
		return nil, nil, err
	}
	return New(conn), conn, nil
}

func objectRef(ref Ref) *ateapi.ObjectRef {
	return &ateapi.ObjectRef{Atespace: ref.Atespace, Name: ref.Name}
}

func needUID(call string, ref Ref) error {
	if ref.Atespace == "" || ref.Name == "" || ref.UID == "" {
		return fmt.Errorf("%s %s/%s (UID %q): %w", call, ref.Atespace, ref.Name, ref.UID, ErrNoUID)
	}
	return nil
}

func (c *grpcClient) CreateActor(ctx context.Context, atespace, name, template, requestID string) (Actor, error) {
	if requestID == "" {
		return Actor{}, fmt.Errorf("CreateActor %s/%s: %w", atespace, name, ErrNoRequestID)
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, previewHeader, "true")
	a, err := c.control.CreateActor(ctx, &ateapi.CreateActorRequest{
		Actor: &ateapi.Actor{
			Metadata:      &ateapi.ResourceMetadata{Atespace: atespace, Name: name},
			ActorTemplate: &ateapi.ObjectRef{Atespace: atespace, Name: template},
		},
		Options: &ateapi.CreateOptions{RequestId: requestID},
	})
	if err != nil {
		if status.Code(err) == codes.AlreadyExists {
			err = fmt.Errorf("%w: %w", ErrExists, err)
		}
		return Actor{}, fmt.Errorf("CreateActor %s/%s: %w", atespace, name, err)
	}
	return named(Ref{Atespace: atespace, Name: name}, a)
}

func (c *grpcClient) GetActor(ctx context.Context, ref Ref) (Actor, error) {
	a, err := c.control.GetActor(ctx, &ateapi.GetActorRequest{Actor: objectRef(ref)})
	if err != nil {
		if status.Code(err) == codes.NotFound {
			err = fmt.Errorf("%w: %w", ErrGone, err)
		}
		return Actor{}, fmt.Errorf("GetActor %s/%s: %w", ref.Atespace, ref.Name, err)
	}
	return named(ref, a)
}

func (c *grpcClient) ListActors(ctx context.Context, atespace string) ([]Actor, error) {
	if atespace == "" {
		return nil, errors.New("ListActors needs an atespace")
	}
	var actors []Actor
	token := ""
	for {
		page, err := c.control.ListActors(ctx, &ateapi.ListActorsRequest{Atespace: atespace, Options: &ateapi.ListOptions{PageToken: token}})
		if err != nil {
			return nil, fmt.Errorf("ListActors %s: %w", atespace, err)
		}
		for _, a := range page.GetActors() {
			actor, err := toActor(a)
			if err != nil {
				return nil, err
			}
			if actor.Atespace != atespace {
				return nil, fmt.Errorf("ListActors %s returned actor %s/%s", atespace, actor.Atespace, actor.Name)
			}
			actors = append(actors, actor)
		}
		next := page.GetNextPageToken()
		if next == "" {
			return actors, nil
		}
		if next == token {
			return nil, fmt.Errorf("ListActors %s returned the page token it was given", atespace)
		}
		token = next
	}
}

func (c *grpcClient) DeleteActor(ctx context.Context, ref Ref) error {
	_, err := c.change(ctx, "DeleteActor", ref, func(ctx context.Context) (*ateapi.Actor, error) {
		_, err := c.control.DeleteActor(ctx, &ateapi.DeleteActorRequest{Actor: objectRef(ref), Options: &ateapi.DeleteOptions{Uid: ref.UID}})
		return nil, err
	})
	return err
}

func (c *grpcClient) SuspendActor(ctx context.Context, ref Ref) (Actor, error) {
	return c.lifecycle(ctx, "SuspendActor", ref, func(ctx context.Context) (*ateapi.Actor, error) {
		r, err := c.control.SuspendActor(ctx, &ateapi.SuspendActorRequest{Actor: objectRef(ref),
			Options: &ateapi.SuspendOptions{Mode: ateapi.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS, Uid: ref.UID}})
		return r.GetActor(), err
	})
}

func (c *grpcClient) ResumeActor(ctx context.Context, ref Ref) (Actor, error) {
	return c.lifecycle(ctx, "ResumeActor", ref, func(ctx context.Context) (*ateapi.Actor, error) {
		r, err := c.control.ResumeActor(ctx, &ateapi.ResumeActorRequest{Actor: objectRef(ref), Options: &ateapi.ResumeActorRequest_Options{Uid: ref.UID}})
		return r.GetActor(), err
	})
}

func (c *grpcClient) RevertActor(ctx context.Context, ref Ref) (Actor, error) {
	return c.lifecycle(ctx, "RevertActor", ref, func(ctx context.Context) (*ateapi.Actor, error) {
		r, err := c.control.RevertActor(ctx, &ateapi.RevertActorRequest{Actor: objectRef(ref), Options: &ateapi.RevertActorRequest_Options{Uid: ref.UID}})
		return r.GetActor(), err
	})
}

// UpdateActor sends the actor's whole mutable part: the template, and no worker selector, which
// Legion never sets.
func (c *grpcClient) UpdateActor(ctx context.Context, ref Ref, version, template string) (Actor, error) {
	v, err := strconv.ParseInt(version, 10, 64)
	if err != nil || v < 1 {
		return Actor{}, fmt.Errorf("UpdateActor needs the actor's version, and has %q", version)
	}
	if template == "" {
		return Actor{}, errors.New("UpdateActor needs a template")
	}
	return c.lifecycle(ctx, "UpdateActor", ref, func(ctx context.Context) (*ateapi.Actor, error) {
		return c.control.UpdateActor(ctx, &ateapi.UpdateActorRequest{Actor: &ateapi.Actor{
			Metadata:      &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: ref.Name, Uid: ref.UID, Version: v},
			ActorTemplate: &ateapi.ObjectRef{Atespace: ref.Atespace, Name: template},
		}})
	})
}

func (c *grpcClient) lifecycle(ctx context.Context, name string, ref Ref, call func(context.Context) (*ateapi.Actor, error)) (Actor, error) {
	a, err := c.change(ctx, name, ref, call)
	if err != nil {
		return Actor{}, err
	}
	if a.GetMetadata() == nil {
		return Actor{}, fmt.Errorf("%s %s/%s: %w", name, ref.Atespace, ref.Name, ErrNoActor)
	}
	return named(ref, a)
}

func (c *grpcClient) change(ctx context.Context, name string, ref Ref, call func(context.Context) (*ateapi.Actor, error)) (*ateapi.Actor, error) {
	if err := needUID(name, ref); err != nil {
		return nil, err
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	a, err := call(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s %s/%s: %w", name, ref.Atespace, ref.Name, answer(err))
	}
	return a, nil
}

// answer tells a refused call from its gRPC code alone, and reads nothing (see Client): NOT_FOUND
// is ErrGone, and every other code stands as the server answered it.
func answer(err error) error {
	if status.Code(err) == codes.NotFound {
		return fmt.Errorf("%w: %w", ErrGone, err)
	}
	return err
}

func (c *grpcClient) EgressPolicy(ctx context.Context, ref Ref) ([]Rule, bool, error) {
	p, err := c.control.GetActorEgressPolicy(ctx, &ateapi.GetActorEgressPolicyRequest{Actor: objectRef(ref), Name: policyName})
	if status.Code(err) == codes.NotFound {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("GetActorEgressPolicy %s/%s: %w", ref.Atespace, ref.Name, err)
	}
	rules, err := fromPolicy(p)
	if err != nil {
		return nil, false, fmt.Errorf("the egress policy of %s/%s: %w", ref.Atespace, ref.Name, err)
	}
	return rules, true, nil
}

// PutEgressPolicy writes the policy of the actor that holds ref's name, and reads no actor: the
// Client contract says why that actor is ref's.
func (c *grpcClient) PutEgressPolicy(ctx context.Context, ref Ref, rules []Rule) error {
	if err := needUID("PutEgressPolicy", ref); err != nil {
		return err
	}
	policy, err := toPolicy(ref.Atespace, rules)
	if err != nil {
		return fmt.Errorf("the egress policy of %s/%s: %w", ref.Atespace, ref.Name, err)
	}
	_, err = c.control.CreateActorEgressPolicy(ctx, &ateapi.CreateActorEgressPolicyRequest{Actor: objectRef(ref), EgressPolicy: policy})
	if status.Code(err) == codes.AlreadyExists {
		var held *ateapi.EgressPolicy
		held, err = c.control.GetActorEgressPolicy(ctx, &ateapi.GetActorEgressPolicyRequest{Actor: objectRef(ref), Name: policyName})
		if err == nil {
			policy.Metadata.Uid, policy.Metadata.Version = held.GetMetadata().GetUid(), held.GetMetadata().GetVersion()
			_, err = c.control.UpdateActorEgressPolicy(ctx, &ateapi.UpdateActorEgressPolicyRequest{Actor: objectRef(ref), EgressPolicy: policy})
		}
	}
	if err != nil {
		return fmt.Errorf("write the egress policy of %s/%s: %w", ref.Atespace, ref.Name, answer(err))
	}
	return nil
}

// ExternalVolume reads one ExternalVolume object, and no actor: see Client.
func (c *grpcClient) ExternalVolume(ctx context.Context, atespace, name string) (Volume, error) {
	v, err := c.control.GetExternalVolume(ctx, &ateapi.GetExternalVolumeRequest{ExternalVolume: &ateapi.ObjectRef{Atespace: atespace, Name: name}})
	if err != nil {
		return Volume{}, fmt.Errorf("GetExternalVolume %s/%s: %w", atespace, name, answer(err))
	}
	m, st := v.GetMetadata(), v.GetStatus()
	csi := st.GetCsi()
	return Volume{
		Atespace: m.GetAtespace(), Name: m.GetName(), UID: m.GetUid(),
		Owner:   Ref{Atespace: st.GetOwnerActor().GetAtespace(), Name: st.GetOwnerActor().GetName(), UID: st.GetOwnerActorUid()},
		Managed: st.GetManagementMode() == ateapi.ExternalVolumeManagementMode_EXTERNAL_VOLUME_MANAGEMENT_MODE_MANAGED,
		Driver:  csi.GetDriverName(), Handle: csi.GetVolumeId(), Context: maps.Clone(csi.GetVolumeContext()),
	}, nil
}

func named(ref Ref, a *ateapi.Actor) (Actor, error) {
	actor, err := toActor(a)
	if err != nil {
		return Actor{}, err
	}
	if actor.Atespace != ref.Atespace || actor.Name != ref.Name {
		return Actor{}, fmt.Errorf("the actor that Agent Substrate returned is %s/%s, not %s/%s", actor.Atespace, actor.Name, ref.Atespace, ref.Name)
	}
	if ref.UID != "" && actor.UID != ref.UID {
		return Actor{}, fmt.Errorf("%w: %s/%s has UID %s, not %s", ErrChanged, ref.Atespace, ref.Name, actor.UID, ref.UID)
	}
	return actor, nil
}

func toActor(a *ateapi.Actor) (Actor, error) {
	m, t := a.GetMetadata(), a.GetActorTemplate()
	if t.GetAtespace() != m.GetAtespace() {
		return Actor{}, fmt.Errorf("actor %s/%s uses template %s/%s of another atespace", m.GetAtespace(), m.GetName(), t.GetAtespace(), t.GetName())
	}
	st := a.GetStatus()
	actor := Actor{
		Ref:           Ref{Atespace: m.GetAtespace(), Name: m.GetName(), UID: m.GetUid()},
		Version:       strconv.FormatInt(m.GetVersion(), 10),
		Template:      t.GetName(),
		State:         State(st.GetState()),
		ActivationUID: st.GetWorkerAssignment().GetActorActivationUid(),
		WorkerPool:    st.GetWorkerAssignment().GetWorkerPool(),
	}
	for _, v := range st.GetExternalVolumes() {
		if name := v.GetExternalVolume().GetName(); name != "" {
			actor.Volumes = append(actor.Volumes, name)
		}
	}
	return actor, nil
}

func toPolicy(atespace string, rules []Rule) (*ateapi.EgressPolicy, error) {
	policy := &ateapi.EgressPolicy{Metadata: &ateapi.ResourceMetadata{Atespace: atespace, Name: policyName}}
	for i, r := range rules {
		if len(r.Headers) > 0 && r.Kind != RuleHTTPS {
			return nil, fmt.Errorf("rule %d replaces headers, which only an HTTPS rule does", i)
		}
		hosts := slices.Clone(r.Hostnames)
		var rule ateapi.EgressRule
		switch r.Kind {
		case RuleHTTP:
			rule.Http = &ateapi.HttpRule{Hostnames: hosts, Ports: portsOr(r.Ports, 80)}
		case RuleHTTPS:
			rule.Https = &ateapi.HttpsRule{Hostnames: hosts, Ports: portsOr(r.Ports, 443)}
			if len(r.Headers) > 0 {
				effects := &ateapi.HttpRuleEffects{}
				for _, h := range r.Headers {
					effects.ReplaceHeaders = append(effects.ReplaceHeaders, toHeader(h))
				}
				rule.Https.Effects = effects
			}
		case RuleTLSPassthrough:
			if len(r.Ports) == 0 {
				return nil, fmt.Errorf("rule %d passes TLS through on no port, and that protocol has no default port", i)
			}
			rule.TlsPassthrough = &ateapi.TlsPassthroughRule{Hostnames: hosts, Ports: &ateapi.Ports{Numbers: slices.Clone(r.Ports)}}
		default:
			return nil, fmt.Errorf("rule %d has kind %d, which is no protocol", i, r.Kind)
		}
		policy.Rules = append(policy.Rules, &rule)
	}
	return policy, nil
}

func portsOr(ports []int32, standard int32) *ateapi.Ports {
	if len(ports) == 0 {
		return &ateapi.Ports{Numbers: []int32{standard}}
	}
	return &ateapi.Ports{Numbers: slices.Clone(ports)}
}

func fromPolicy(p *ateapi.EgressPolicy) ([]Rule, error) {
	var rules []Rule
	for i, r := range p.GetRules() {
		var rule Rule
		var ports *ateapi.Ports
		var effects *ateapi.HttpRuleEffects
		switch http, https, pass := r.GetHttp(), r.GetHttps(), r.GetTlsPassthrough(); {
		case http != nil && https == nil && pass == nil:
			rule.Kind, rule.Hostnames, ports, effects = RuleHTTP, http.GetHostnames(), http.GetPorts(), http.GetEffects()
		case https != nil && http == nil && pass == nil:
			if https.GetTlsEffects() != nil {
				return nil, fmt.Errorf("rule %d sets upstream TLS effects", i)
			}
			rule.Kind, rule.Hostnames, ports, effects = RuleHTTPS, https.GetHostnames(), https.GetPorts(), https.GetEffects()
		case pass != nil && http == nil && https == nil:
			rule.Kind, rule.Hostnames, ports = RuleTLSPassthrough, pass.GetHostnames(), pass.GetPorts()
		default:
			return nil, fmt.Errorf("rule %d does not set exactly one protocol", i)
		}
		if ports.GetAll() != nil {
			return nil, fmt.Errorf("rule %d allows every port", i)
		}
		rule.Hostnames, rule.Ports = slices.Clone(rule.Hostnames), slices.Clone(ports.GetNumbers())
		for _, h := range effects.GetReplaceHeaders() {
			if rule.Kind != RuleHTTPS {
				return nil, fmt.Errorf("rule %d replaces header %s, which only an HTTPS rule does", i, h.GetHeader())
			}
			header, err := fromHeader(h)
			if err != nil {
				return nil, fmt.Errorf("rule %d: %w", i, err)
			}
			rule.Headers = append(rule.Headers, header)
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func toHeader(h CredentialHeader) *ateapi.CredentialHeader {
	jwt := &ateapi.ActorJwtSource{Audiences: slices.Clone(h.ActorJWTAudiences), ExpirationSeconds: h.ActorJWTSeconds}
	header := &ateapi.CredentialHeader{Header: h.Header, Prefix: h.Prefix}
	x := h.TokenExchange
	if x == nil {
		header.ActorJwt = jwt
		return header
	}
	header.TokenExchange = &ateapi.TokenExchangeSource{TokenUrl: x.URL, SubjectActorJwt: jwt,
		Resources: slices.Clone(x.Resources), Audiences: slices.Clone(x.Audiences), Scopes: slices.Clone(x.Scopes),
		RequestedTokenType: x.RequestedTokenType}
	for _, p := range x.Parameters {
		header.TokenExchange.AdditionalParameters = append(header.TokenExchange.AdditionalParameters, &ateapi.FormEntry{Key: p.Key, Value: p.Value})
	}
	return header
}

func fromHeader(h *ateapi.CredentialHeader) (CredentialHeader, error) {
	header := CredentialHeader{Header: h.GetHeader(), Prefix: h.GetPrefix()}
	jwt, x := h.GetActorJwt(), h.GetTokenExchange()
	switch {
	case h.GetCredentialUri() != "" || (jwt == nil) == (x == nil):
		return CredentialHeader{}, fmt.Errorf("header %s takes its credential from other than exactly one of the actor's JWT and a token exchange of it", h.GetHeader())
	case x != nil:
		jwt = x.GetSubjectActorJwt()
		header.TokenExchange = &TokenExchange{URL: x.GetTokenUrl(), Resources: slices.Clone(x.GetResources()),
			Audiences: slices.Clone(x.GetAudiences()), Scopes: slices.Clone(x.GetScopes()), RequestedTokenType: x.GetRequestedTokenType()}
		for _, p := range x.GetAdditionalParameters() {
			header.TokenExchange.Parameters = append(header.TokenExchange.Parameters, FormEntry{Key: p.GetKey(), Value: p.GetValue()})
		}
	}
	header.ActorJWTAudiences, header.ActorJWTSeconds = slices.Clone(jwt.GetAudiences()), jwt.GetExpirationSeconds()
	return header, nil
}
