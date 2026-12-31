//go:build hubkind

package gcp_test

import (
	"encoding/base64"
	"os"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sjawhar/envoy/infra/gcp"
)

func init() {
	if os.Getenv("ZZ_HUB_GKE") == "" {
		return
	}
	scratchCluster = func(args *gcp.ClusteredNatsHubArgs, kubeconfig string) {
		held, err := clientcmd.Load([]byte(kubeconfig))
		if err != nil {
			panic(err)
		}
		cluster := held.Clusters[held.Contexts[held.CurrentContext].Cluster]
		if cluster.Server != "https://127.0.0.1:443" {
			panic("the cluster listens at " + cluster.Server)
		}
		ca := base64.StdEncoding.EncodeToString(cluster.CertificateAuthorityData)
		args.Kubeconfig = nil
		args.GkeCluster = &gcp.ClusteredHubGkeClusterArgs{
			Endpoint: pulumi.String("127.0.0.1"), Name: pulumi.String("example-cluster"),
			ClusterCaCertificate: pulumi.ToSecret(pulumi.String(ca)).(pulumi.StringOutput),
		}
	}
}
