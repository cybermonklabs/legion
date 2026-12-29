package gcp

import (
	"github.com/pulumi/pulumi-go-provider/infer"
)

// ClusteredHubLinkArgs is this hub's side of the link over which the stores move from an old hub to a new
// one. Seed makes it the old hub, whose servers open the connection. Its auth.conf stays as it is, since
// the command that moves the stores links it (natslayout.LinkOldHub). PublicKey, the public key of that
// seed, and OldHub make it the new hub, whose servers take the connection and whose auth.conf is closed
// (natslayout.CloseHub).
//
// The new hub's side changes no pod template, so a program that drops it once the hub is open restarts no
// server.
type ClusteredHubLinkArgs struct {
	Seed      *ClusteredHubLinkSeedArgs   `pulumi:"seed,optional"`
	PublicKey string                      `pulumi:"publicKey,optional"`
	OldHub    *ClusteredHubLinkOldHubArgs `pulumi:"oldHub,optional"`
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
