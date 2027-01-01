package substrate

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"golang.org/x/oauth2"
	"google.golang.org/api/idtoken"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/oauth"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const policyName = "default"

const previewHeader = "Ate-Preview-Allowed"

const lifecycleTimeout = 20 * time.Minute

func lifecycleContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(lifecycleTimeout)
	if until, ok := ctx.Value(untilKey{}).(time.Time); ok && until.Before(deadline) {
		deadline = until
	}
	return context.WithDeadline(context.WithoutCancel(ctx), deadline)
}

var _ Workers = (*grpcClient)(nil)

var newTokenSource = idtoken.NewTokenSource

type grpcClient struct{ control ateapi.ControlClient }

// New adapts a connection to Agent Substrate's Control service. The caller keeps and closes conn.
// The client's promise that it never sends again a call that the server may have acted on holds
// only when conn has no retry policy, from its dial options or from a service config. A retry
// could send again a create that the server made, and answer ErrExists for the actor that the
// first attempt made. DialControl makes a connection with no retry policy.
func New(conn grpc.ClientConnInterface) Client {
	return &grpcClient{control: ateapi.NewControlClient(conn)}
}

// DialControl connects to Agent Substrate's Control API at an HTTPS origin. Each call carries a
// Google ID token for audience, from the daemon's Application Default Credentials; an empty
// audience is the origin. Neither the token nor its source reaches an actor. The token source
// refreshes with ctx, so ctx must outlive the connection; the caller closes the connection.
func DialControl(ctx context.Context, origin, audience string) (Client, *grpc.ClientConn, error) {
	target, serverName, audience, err := controlOrigin(origin, audience)
	if err != nil {
		return nil, nil, err
	}
	source, err := newTokenSource(ctx, audience)
	if err != nil {
		return nil, nil, fmt.Errorf("prepare the daemon's Agent Substrate identity: %w", err)
	}
	return dialControl("dns:///"+target, serverName, nil, source)
}

func controlOrigin(origin, audience string) (target, serverName, tokenAudience string, err error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", "", "", errors.New("the Agent Substrate API address must be an HTTPS origin")
	}
	if audience == "" {
		audience = u.Scheme + "://" + u.Host
	}
	target = u.Host
	if u.Port() == "" {
		target += ":443"
	}
	return target, u.Hostname(), audience, nil
}

func dialControl(target, serverName string, roots *x509.CertPool, source oauth2.TokenSource) (Client, *grpc.ClientConn, error) {
	conn, err := grpc.NewClient(target,
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12, ServerName: serverName, RootCAs: roots})),
		grpc.WithPerRPCCredentials(oauth.TokenSource{TokenSource: source}),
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

func (c *grpcClient) CreateActor(ctx context.Context, atespace, name, template string) (Actor, error) {
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, previewHeader, "true")
	a, err := c.control.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: atespace, Name: name},
		ActorTemplate: &ateapi.ObjectRef{Atespace: atespace, Name: template},
	}})
	if err != nil {
		if status.Code(err) == codes.AlreadyExists {
			err = fmt.Errorf("%w: %w", ErrExists, err)
		}
		return Actor{}, fmt.Errorf("CreateActor %s/%s: %w", atespace, name, err)
	}
	return named(Ref{Atespace: atespace, Name: name}, a)
}

func (c *grpcClient) GetWorker(ctx context.Context, name string) (Worker, error) {
	w, err := c.control.GetWorker(ctx, &ateapi.GetWorkerRequest{Worker: &ateapi.ObjectRef{Name: name}})
	if err != nil {
		if status.Code(err) == codes.NotFound {
			err = fmt.Errorf("%w: %w", ErrGone, err)
		}
		return Worker{}, fmt.Errorf("GetWorker %s: %w", name, err)
	}
	return Worker{Name: w.GetMetadata().GetName(), PodUID: w.GetWorkerPodUid(), RegisteredEpoch: w.GetStatus().GetRegisteredEpoch()}, nil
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
	_, err := c.change(ctx, "DeleteActor", ref, 0, func(ctx context.Context) (*ateapi.Actor, error) {
		_, err := c.control.DeleteActor(ctx, &ateapi.DeleteActorRequest{Actor: objectRef(ref), Options: &ateapi.DeleteOptions{Uid: ref.UID}})
		return nil, err
	})
	return err
}

func (c *grpcClient) SuspendActor(ctx context.Context, ref Ref) (Actor, error) {
	return c.lifecycle(ctx, "SuspendActor", ref, 0, func(ctx context.Context) (*ateapi.Actor, error) {
		r, err := c.control.SuspendActor(ctx, &ateapi.SuspendActorRequest{Actor: objectRef(ref),
			Options: &ateapi.SuspendOptions{Mode: ateapi.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS, Uid: ref.UID}})
		return r.GetActor(), err
	})
}

func (c *grpcClient) ResumeActor(ctx context.Context, ref Ref) (Actor, error) {
	return c.lifecycle(ctx, "ResumeActor", ref, 0, func(ctx context.Context) (*ateapi.Actor, error) {
		r, err := c.control.ResumeActor(ctx, &ateapi.ResumeActorRequest{Actor: objectRef(ref), Options: &ateapi.ResumeActorRequest_Options{Uid: ref.UID}})
		return r.GetActor(), err
	})
}

func (c *grpcClient) RevertActor(ctx context.Context, ref Ref) (Actor, error) {
	return c.lifecycle(ctx, "RevertActor", ref, 0, func(ctx context.Context) (*ateapi.Actor, error) {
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
	return c.lifecycle(ctx, "UpdateActor", ref, v, func(ctx context.Context) (*ateapi.Actor, error) {
		return c.control.UpdateActor(ctx, &ateapi.UpdateActorRequest{Actor: &ateapi.Actor{
			Metadata:      &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: ref.Name, Uid: ref.UID, Version: v},
			ActorTemplate: &ateapi.ObjectRef{Atespace: ref.Atespace, Name: template},
		}})
	})
}

func (c *grpcClient) lifecycle(ctx context.Context, name string, ref Ref, version int64, call func(context.Context) (*ateapi.Actor, error)) (Actor, error) {
	a, err := c.change(ctx, name, ref, version, call)
	if err != nil {
		return Actor{}, err
	}
	if a.GetMetadata() == nil {
		return Actor{}, fmt.Errorf("%s %s/%s: %w", name, ref.Atespace, ref.Name, ErrNoActor)
	}
	return named(ref, a)
}

func (c *grpcClient) change(ctx context.Context, name string, ref Ref, version int64, call func(context.Context) (*ateapi.Actor, error)) (*ateapi.Actor, error) {
	if err := needUID(name, ref); err != nil {
		return nil, err
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	a, err := call(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s %s/%s: %w", name, ref.Atespace, ref.Name, c.answer(ctx, ref, version, err))
	}
	return a, nil
}

func (c *grpcClient) answer(ctx context.Context, ref Ref, version int64, err error) error {
	switch status.Code(err) {
	case codes.NotFound, codes.Aborted:
		a, readErr := c.control.GetActor(ctx, &ateapi.GetActorRequest{Actor: objectRef(ref)})
		switch {
		case status.Code(readErr) == codes.NotFound:
			return fmt.Errorf("%w: %w", ErrGone, err)
		case readErr != nil:
		case a.GetMetadata().GetUid() != ref.UID || version != 0 && a.GetMetadata().GetVersion() != version:
			return fmt.Errorf("%w: %w", ErrChanged, err)
		}
	}
	return err
}

func (c *grpcClient) EgressPolicy(ctx context.Context, ref Ref) ([]Rule, bool, error) {
	p, err := c.control.GetActorEgressPolicy(ctx, &ateapi.GetActorEgressPolicyRequest{Actor: objectRef(ref), Name: policyName})
	if err != nil && status.Code(err) != codes.NotFound {
		return nil, false, fmt.Errorf("GetActorEgressPolicy %s/%s: %w", ref.Atespace, ref.Name, err)
	}
	if _, actorErr := c.GetActor(ctx, ref); actorErr != nil {
		return nil, false, actorErr
	}
	if err != nil {
		return nil, false, nil
	}
	rules, err := fromPolicy(p)
	if err != nil {
		return nil, false, fmt.Errorf("the egress policy of %s/%s: %w", ref.Atespace, ref.Name, err)
	}
	return rules, true, nil
}

// PutEgressPolicy reads the actor before and after its write, and the write is the named actor's
// when the actor has ref.UID at both reads. The fork's policy requests name the actor by atespace
// and name alone, with no guard on its UID, so the caller must make sure that no other actor ever
// takes the name, as the Client contract says. If one took it between the two reads, the write
// could reach that actor, and PutEgressPolicy would then return ErrChanged.
func (c *grpcClient) PutEgressPolicy(ctx context.Context, ref Ref, rules []Rule) error {
	if err := needUID("PutEgressPolicy", ref); err != nil {
		return err
	}
	policy, err := toPolicy(ref.Atespace, rules)
	if err != nil {
		return fmt.Errorf("the egress policy of %s/%s: %w", ref.Atespace, ref.Name, err)
	}
	if _, err := c.GetActor(ctx, ref); err != nil {
		return err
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
	_, actorErr := c.GetActor(ctx, ref)
	switch {
	case errors.Is(actorErr, ErrGone) || errors.Is(actorErr, ErrChanged):
		return actorErr
	case err != nil:
		return fmt.Errorf("write the egress policy of %s/%s: %w", ref.Atespace, ref.Name, err)
	}
	return actorErr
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
	}
	if w := st.GetWorkerAssignment(); w != nil {
		actor.Placement = Placement{
			Namespace: w.GetWorkerNamespace(), Pod: w.GetWorkerPod(), PodUID: w.GetWorkerPodUid(), Node: w.GetNodeName(),
			Worker: w.GetWorker().GetName(), Epoch: w.GetWorkerEpoch(),
		}
	}
	if m.GetUpdateTime() != nil {
		actor.Updated = m.GetUpdateTime().AsTime()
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
