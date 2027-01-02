package actors

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

// googleTokenEndpoint is Google's Security Token Service, the token endpoint of the exchange that the
// egress gateway makes for a request to Google's APIs (the spec's network table: "inspected rule with
// the exchanged Google token").
const googleTokenEndpoint = "https://sts.googleapis.com/v1/token"

// wantGoogleExchange is the one header of the rule of each Google API and build and grade endpoint,
// written out here rather than taken from policy.go: the egress gateway mints the actor token for
// the audience `https:` and the workload identity provider's full resource name, exchanges it at
// Google's Security Token Service with that name as the audience and the cloud-platform scope for
// an access token, and puts that token into the request's Authorization header as a bearer token
// (upstream's egress credential injection guide, "Google Cloud Workload Identity Federation").
func wantGoogleExchange(provider string) substrate.CredentialHeader {
	return substrate.CredentialHeader{Header: "Authorization", Prefix: "Bearer ",
		ActorJWTAudiences: []string{"https:" + provider}, ActorJWTSeconds: 600,
		TokenExchange: &substrate.TokenExchange{URL: googleTokenEndpoint, Audiences: []string{provider},
			Scopes: []string{"https://www.googleapis.com/auth/cloud-platform"}, RequestedTokenType: "urn:ietf:params:oauth:token-type:access_token"}}
}

// reachRow is one destination of v-reach that a Legion actor reaches, and the one rule that names it.
// exchange is the one header of a rule that the egress gateway fills with the token its exchange
// gets for the actor token, or nil for a rule that puts no credential into the request.
type reachRow struct {
	destination string
	host        string
	port        int32
	kind        substrate.RuleKind
	exchange    *substrate.CredentialHeader
}

// reachRows are the destinations of v-reach for a Legion actor of testActorsConfig, each by the one
// exact rule the check wants, and the daemon's worker stream over WSS. v-reach's private PostgreSQL
// is no destination of a Legion actor: the runtime.actors block names none.
func reachRows(cfg *config.Actors) []reachRow {
	pass := func(destination string, endpoint config.ActorEndpoint) reachRow {
		return reachRow{destination: destination, host: endpoint.Host, port: int32(endpoint.Port), kind: substrate.RuleTLSPassthrough}
	}
	rows := []reachRow{
		pass("NATS over WSS to Envoy's WebSocket listener", cfg.Egress.EnvoyWSS),
		pass("the session store's managed pooler", cfg.Egress.SessionStore),
		pass("Envoy's HTTP listener over HTTPS", cfg.Egress.EnvoyListener),
		pass("Dispatch over HTTPS", cfg.Egress.Dispatch),
		pass("Cipher's API over HTTPS", cfg.Egress.CipherAPI),
		pass("the airlock's TLS port", cfg.Egress.CipherAirlock),
		pass("GitHub over HTTPS", cfg.Egress.GitHub),
		pass("the model gateway by a passthrough rule on port 443", cfg.Egress.ModelGateway),
		pass("the daemon's worker stream over WSS", config.ActorEndpoint{Host: cfg.WorkerStreamHost, Port: 443}),
	}
	exchange := wantGoogleExchange(cfg.WorkloadIdentityProvider)
	for _, inspected := range []struct {
		what      string
		endpoints []config.ActorEndpoint
	}{{"Google Cloud's API", cfg.Egress.GoogleAPIs}, {"the build cluster's Kubernetes API", cfg.Egress.BuildEndpoints},
		{"the grade cluster's Kubernetes API", cfg.Egress.GradeEndpoints}} {
		for _, endpoint := range inspected.endpoints {
			rows = append(rows, reachRow{destination: inspected.what + " " + endpoint.Host + " through the egress gateway's token exchange",
				host: endpoint.Host, port: int32(endpoint.Port), kind: substrate.RuleHTTPS, exchange: &exchange})
		}
	}
	return rows
}

// reachOf checks the one rule of policy that names row's host: exactly one rule names it, that rule
// names that host and port alone, by the row's kind, and it puts into the request only what the row
// says: nothing for a passthrough rule, which the gateway does not read, and exactly the row's
// exchange, every field of it, for an exchange row.
func reachOf(policy []substrate.Rule, row reachRow) error {
	var named []substrate.Rule
	for _, rule := range policy {
		if slices.Contains(rule.Hostnames, row.host) {
			named = append(named, rule)
		}
	}
	if len(named) != 1 {
		return fmt.Errorf("%d rules name %s, want exactly one: %s", len(named), row.host, describeRules(named))
	}
	rule := named[0]
	switch {
	case !slices.Equal(rule.Hostnames, []string{row.host}) || !slices.Equal(rule.Ports, []int32{row.port}):
		return fmt.Errorf("the rule %s names more than %s port %d, or another port", describeRule(rule), row.host, row.port)
	case rule.Kind != row.kind:
		return fmt.Errorf("the rule %s is of kind %s, want %s", describeRule(rule), ruleKind(rule.Kind), ruleKind(row.kind))
	case row.exchange == nil && len(rule.Headers) != 0:
		return fmt.Errorf("the rule %s puts a credential into the request, want none", describeRule(rule))
	case row.exchange != nil && !reflect.DeepEqual(rule.Headers, []substrate.CredentialHeader{*row.exchange}):
		return fmt.Errorf("the rule %s does not put exactly the token of the exchange %s into the request, want the exchanged Google token",
			describeRule(rule), describeHeader(*row.exchange))
	}
	return nil
}

func ruleKind(kind substrate.RuleKind) string {
	switch kind {
	case substrate.RuleHTTP:
		return "HTTP"
	case substrate.RuleHTTPS:
		return "inspected HTTPS"
	case substrate.RuleTLSPassthrough:
		return "TLS passthrough"
	}
	return fmt.Sprintf("RuleKind(%d)", kind)
}

func describeRule(rule substrate.Rule) string {
	var headers []string
	for _, h := range rule.Headers {
		headers = append(headers, describeHeader(h))
	}
	return fmt.Sprintf("{%s %s:%v %s}", ruleKind(rule.Kind), strings.Join(rule.Hostnames, ","), rule.Ports, strings.Join(headers, ";"))
}

func describeHeader(h substrate.CredentialHeader) string {
	exchange := ""
	if x := h.TokenExchange; x != nil {
		exchange = fmt.Sprintf(" exchanged at %s for audiences %v resources %v scopes %v as %s with %v", x.URL, x.Audiences, x.Resources, x.Scopes,
			x.RequestedTokenType, x.Parameters)
	}
	return fmt.Sprintf("%s=%q<%s,%ds>%s", h.Header, h.Prefix, strings.Join(h.ActorJWTAudiences, ","), h.ActorJWTSeconds, exchange)
}

func describeRules(rules []substrate.Rule) string {
	all := make([]string, 0, len(rules))
	for _, rule := range rules {
		all = append(all, describeRule(rule))
	}
	return "[" + strings.Join(all, " ") + "]"
}

// controllerSpec is the spawn spec of the project's controller at generation: the controller's
// claim and role, and no issue, tree or repository.
func (g *rig) controllerSpec(generation uint64) runtime.SpawnSpec {
	g.t.Helper()
	spec := g.spec(testIssue, claim.RoleTester, generation)
	token := claim.ControllerToken(spec.Project)
	spec.Claim, spec.Role, spec.Issue, spec.Tree = token, claim.RoleController, "", ""
	spec.Repository, spec.DefaultBranch = ghrepo.Repository{}, ""
	spec.BootToken = fmt.Sprintf("boot-%s-g%d", token, generation)
	spec.Prompt.Addressing = "Legion addressing: notifications.role." + string(token)
	return spec
}

// controllerOwner is the live owner record of the project's controller actor.
func (g *rig) controllerOwner() Owner {
	g.t.Helper()
	owner, ok, err := g.owners.Live(g.ctx, OwnerController, testProject)
	if err != nil || !ok {
		g.t.Fatalf("the owner record of the controller of %s: %v (found %t)", testProject, err, ok)
	}
	return owner
}

// v-reach-legion, the CI block on INFRA-9380/l5-actor-runtime: for an issue actor and for the
// project's controller actor, each on its own, the EgressPolicy that Agent Substrate holds for the
// actor names each destination of v-reach by one exact rule and no other route, and the daemon's
// worker stream over WSS by a passthrough rule. Each destination is one row. A name that the
// policy leaves out (the in-cluster Kubernetes API, the metadata server, the model gateway's
// plain-HTTP endpoint, any other host) has no rule, and every rule of the policy is a row's or a
// token route's. Each Google API and build and grade endpoint is a row whose rule puts exactly the
// token of the workload identity provider's exchange into the request, every field of it checked.
// The controls are plants of the policy build: Dispatch's host or the daemon's host written as an
// inspected rule fails that passthrough row, a model rule that puts a token into the request fails
// the model row, and a Google rule with no exchange, or whose exchange asks for another scope (Cloud
// Storage's read-only scope), fails each Google API, build and grade row.
func TestTheLegionEgressPolicyNamesEachDestinationOfVReachByOneRule(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.Spawn(g.ctx, g.controllerSpec(1)); err != nil {
		t.Fatal(err)
	}
	issue, controller := g.owner(testIssue), g.controllerOwner()
	if issue.UID == "" || controller.UID == "" || issue.UID == controller.UID {
		t.Fatalf("the issue actor's and the controller actor's records hold UIDs %q and %q, want two", issue.UID, controller.UID)
	}
	rows := reachRows(g.actors)
	tokenRoutes := map[string]bool{}
	for _, origin := range []string{g.actors.TokenRoutes.Launcher, g.actors.TokenRoutes.ModelGateway, g.actors.TokenRoutes.Cipher} {
		host, _, err := originHost(origin)
		if err != nil {
			t.Fatal(err)
		}
		tokenRoutes[host] = true
	}
	for _, actor := range []struct {
		name  string
		owner Owner
	}{{"issue actor", issue}, {"controller actor", controller}} {
		t.Run(actor.name, func(t *testing.T) {
			ref := substrate.Ref{Atespace: actor.owner.Atespace, Name: actor.owner.Name, UID: actor.owner.UID}
			policy, ok, err := g.client.EgressPolicy(g.ctx, ref)
			if err != nil || !ok {
				t.Fatalf("the egress policy of %s: held %t, %v; want the policy the daemon wrote", actor.owner.Name, ok, err)
			}
			for _, row := range rows {
				t.Run(row.destination, func(t *testing.T) {
					if err := reachOf(policy, row); err != nil {
						t.Errorf("%s of %s: %v", row.destination, actor.owner.Name, err)
					}
				})
			}
			t.Run("a name missing from the policy has no rule", func(t *testing.T) {
				for _, host := range []string{"kubernetes.default.svc", "kubernetes.default.svc.cluster.local", "metadata.google.internal",
					"api.model-gateway.internal", "example.com"} {
					for _, rule := range policy {
						if slices.Contains(rule.Hostnames, host) {
							t.Errorf("the rule %s of %s names %s, which no destination names", describeRule(rule), actor.owner.Name, host)
						}
					}
				}
			})
			t.Run("no other route", func(t *testing.T) {
				for _, rule := range policy {
					for _, host := range rule.Hostnames {
						if !tokenRoutes[host] && !slices.ContainsFunc(rows, func(row reachRow) bool { return row.host == host }) {
							t.Errorf("the rule %s of %s names %s, which no destination of v-reach and no token route names", describeRule(rule), actor.owner.Name, host)
						}
					}
				}
			})
		})
	}
}
