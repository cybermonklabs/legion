package gcp

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

type clusteredHubRouteStage int

const (
	routeStageEnv clusteredHubRouteStage = iota
	routeStageRoutes
	routeStageAuthorization
)

var clusteredHubRouteStageNames = [...]string{
	routeStageEnv:           "env",
	routeStageRoutes:        "routes",
	routeStageAuthorization: "authorization",
}

func (s clusteredHubRouteStage) String() string { return clusteredHubRouteStageNames[s] }

const (
	clusteredHubRouteUser        = "route"
	clusteredHubRoutePasswordEnv = "NATS_ROUTE_PASSWORD"
	clusteredHubRouteURLsEnv     = "NATS_ROUTE_URLS"
)

func newClusteredHubRoute(args *ClusteredHubRouteAuthorizationArgs, namespace string) (*clusteredHubRoute, error) {
	if args == nil {
		return nil, nil
	}
	if !dnsSubdomain(args.SecretName) {
		return nil, core.InputErrorf("routeAuthorization.secretName", "routeAuthorization.secretName %q must be a DNS subdomain, the name of a Secret in namespace %s", args.SecretName, namespace)
	}
	if !isSecretKey(args.SecretKey) {
		return nil, core.InputErrorf("routeAuthorization.secretKey", "routeAuthorization.secretKey %q must match %s", args.SecretKey, secretKeyRule)
	}
	stage := slices.Index(clusteredHubRouteStageNames[:], args.Stage)
	if stage < 0 {
		return nil, core.InputErrorf("routeAuthorization.stage", "routeAuthorization.stage %q must be one of %s: env gives the pods the credential, routes presents it, and authorization requires it. "+
			"A running hub takes them in that order, one apply each, and a new hub with accounts starts with authorization", args.Stage, strings.Join(clusteredHubRouteStageNames[:], ", "))
	}
	return &clusteredHubRoute{secretName: args.SecretName, secretKey: args.SecretKey, stage: clusteredHubRouteStage(stage)}, nil
}

func (r *clusteredHubRoute) env(release, namespace string) pulumi.Map {
	urls := make([]string, clusteredHubServers)
	for i := range urls {
		pod := clusterLocal(fmt.Sprintf("%s-%d.%s-headless", release, i, release), namespace) + "."
		urls[i] = fmt.Sprintf("nats://%s:$(%s)@%s:%d", clusteredHubRouteUser, clusteredHubRoutePasswordEnv, pod, clusteredHubClusterPort)
	}
	return pulumi.Map{
		clusteredHubRoutePasswordEnv: pulumi.Map{"valueFrom": pulumi.Map{"secretKeyRef": pulumi.Map{
			"name": pulumi.String(r.secretName), "key": pulumi.String(r.secretKey),
		}}},
		clusteredHubRouteURLsEnv: pulumi.String("[" + strings.Join(urls, ", ") + "]"),
	}
}

func (r *clusteredHubRoute) merge(merge pulumi.Map) {
	if r.stage >= routeStageRoutes {
		merge["routes"] = pulumi.String("<< $" + clusteredHubRouteURLsEnv + " >>")
	}
	if r.stage >= routeStageAuthorization {
		merge["authorization"] = pulumi.Map{
			"user":     pulumi.String(clusteredHubRouteUser),
			"password": pulumi.String("<< $" + clusteredHubRoutePasswordEnv + " >>"),
		}
	}
}
