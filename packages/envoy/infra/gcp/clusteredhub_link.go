package gcp

import (
	"github.com/nats-io/nkeys"
	"github.com/pulumi/pulumi-go-provider/infer"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natslayout"
)

// ClusteredHubLinkArgs is this hub's side of the link over which the message log and the stores beside it move from
// an old hub to a new one (core.HubLink).
//
// Seed is on the old hub, and gives its servers the seed of the link's key. They start again for it. NewServers, the
// host and the port of the new hub's link, makes them open the connection, and close it once it is gone. They take
// both by a reload, and refuse one without the seed, so give NewServers in a deploy after the one with Seed.
//
// PublicKey, the public key of that seed, and OldHub are on the new hub, which needs AccountLayout: its servers take
// the connection, from the old hub's pods alone. They start again for it, and again once it is gone.
type ClusteredHubLinkArgs struct {
	Seed       *ClusteredHubLinkSeedArgs   `pulumi:"seed,optional"`
	NewServers string                      `pulumi:"newServers,optional"`
	PublicKey  string                      `pulumi:"publicKey,optional"`
	OldHub     *ClusteredHubLinkOldHubArgs `pulumi:"oldHub,optional"`
}

func (l *ClusteredHubLinkArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "ClusteredHubLink") }

// ClusteredHubLinkSeedArgs names the Secret of the hub's namespace and the key in it that hold the seed of
// the link's key. A pod starts without them too, since the Secret goes once the stores have moved.
type ClusteredHubLinkSeedArgs struct {
	SecretName string `pulumi:"secretName"`
	SecretKey  string `pulumi:"secretKey"`
}

func (s *ClusteredHubLinkSeedArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubLinkSeed")
}

// ClusteredHubLinkOldHubArgs are the namespace and the name of the old hub, whose pods alone reach the
// link's port.
type ClusteredHubLinkOldHubArgs struct {
	Namespace string `pulumi:"namespace"`
	Name      string `pulumi:"name"`
}

func (o *ClusteredHubLinkOldHubArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ClusteredHubLinkOldHub")
}

func hubLinkSeedFields(l *ClusteredHubLinkArgs) []struct{ path, value string } {
	if l == nil {
		return nil
	}
	fields := []struct{ path, value string }{{"hubLink.publicKey", l.PublicKey}, {"hubLink.newServers", l.NewServers}}
	if seed := l.Seed; seed != nil {
		fields = append(fields, []struct{ path, value string }{{"hubLink.seed.secretName", seed.SecretName}, {"hubLink.seed.secretKey", seed.SecretKey}}...)
	}
	if old := l.OldHub; old != nil {
		fields = append(fields, []struct{ path, value string }{{"hubLink.oldHub.namespace", old.Namespace}, {"hubLink.oldHub.name", old.Name}}...)
	}
	return fields
}

func (l *ClusteredHubLinkArgs) check(release, namespace string) error {
	switch {
	case l == nil:
		return nil
	case l.Seed == nil && (l.OldHub == nil || l.NewServers != ""), l.Seed != nil && (l.OldHub != nil || l.PublicKey != ""):
		return core.InputErrorf("hubLink", "hubLink is one side of the link: seed and then newServers on the old hub, or publicKey and oldHub on the new one")
	case l.Seed != nil && !dnsSubdomain(l.Seed.SecretName):
		return core.InputErrorf("hubLink.seed.secretName", "hubLink.seed.secretName %q must be a DNS subdomain, the name of a Secret in namespace %s", l.Seed.SecretName, namespace)
	case l.Seed != nil && !isSecretKey(l.Seed.SecretKey):
		return core.InputErrorf("hubLink.seed.secretKey", "hubLink.seed.secretKey %q must match %s", l.Seed.SecretKey, secretKeyRule)
	case l.Seed != nil:
		return nil
	case !nkeys.IsValidPublicUserKey(l.PublicKey):
		return core.InputErrorf("hubLink.publicKey", "hubLink.publicKey is no public user key (U and 55 base32 characters with a valid checksum); give the public key of the seed that the old hub's hubLink.seed names")
	case !dnsLabel(l.OldHub.Namespace):
		return core.InputErrorf("hubLink.oldHub.namespace", "hubLink.oldHub.namespace %q must be a DNS label, a namespace's name", l.OldHub.Namespace)
	case !dns1035LabelRule.MatchString(l.OldHub.Name):
		return core.InputErrorf("hubLink.oldHub.name", "hubLink.oldHub.name %q must be a DNS-1035 label, the name input of the old hub", l.OldHub.Name)
	case l.OldHub.Name == release:
		return core.InputErrorf("hubLink.oldHub.name", "hubLink.oldHub.name %q is this hub's own name: the chart names a hub's cluster by it, and nats-server refuses a leaf connection between two clusters of one name, in any namespace", l.OldHub.Name)
	}
	return nil
}

func (l *ClusteredHubLinkArgs) side() *core.HubLink {
	if l == nil || l.PublicKey == "" && l.NewServers == "" {
		return nil
	}
	return &core.HubLink{Key: l.PublicKey, NewServers: l.NewServers}
}

func (l *ClusteredHubLinkArgs) env() pulumi.Map {
	if l == nil || l.Seed == nil {
		return nil
	}
	return pulumi.Map{natslayout.HubLinkSeedVariable: pulumi.Map{"valueFrom": pulumi.Map{"secretKeyRef": pulumi.Map{
		"name": pulumi.String(l.Seed.SecretName), "key": pulumi.String(l.Seed.SecretKey), "optional": pulumi.Bool(true),
	}}}}
}

func (l *ClusteredHubLinkArgs) expose(service pulumi.Map) {
	if l == nil || l.OldHub == nil {
		return
	}
	service["patch"] = pulumi.Array{pulumi.Map{
		"op": pulumi.String("add"), "path": pulumi.String("/spec/ports/-"),
		"value": pulumi.Map{"name": pulumi.String("hub-link"), "port": pulumi.Int(natslayout.HubLinkPort), "targetPort": pulumi.Int(natslayout.HubLinkPort), "appProtocol": pulumi.String("tcp")},
	}}
}

func (l *ClusteredHubLinkArgs) ingress() networkingv1.NetworkPolicyIngressRuleArray {
	if l == nil || l.OldHub == nil {
		return nil
	}
	return networkingv1.NetworkPolicyIngressRuleArray{ingressFrom(natslayout.HubLinkPort, networkingv1.NetworkPolicyPeerArray{networkingv1.NetworkPolicyPeerArgs{
		NamespaceSelector: &metav1.LabelSelectorArgs{MatchLabels: pulumi.StringMap{"kubernetes.io/metadata.name": pulumi.String(l.OldHub.Namespace)}},
		PodSelector:       &metav1.LabelSelectorArgs{MatchLabels: pulumi.ToStringMap(clusteredHubSelector(l.OldHub.Name))},
	}})}
}
