package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"

	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	actorsWorkloadsKey   = actorsKey + ".workloads"
	defaultClusterDomain = "cluster.local"
)

var (
	identityPoolShape     = regexp.MustCompile(`^projects/[0-9]+/locations/global/workloadIdentityPools/[a-z0-9-]{4,32}$`)
	identityProviderShape = regexp.MustCompile(`^[a-z0-9-]{4,32}$`)
)

// ActorWorkloads is the `runtime: actors: workloads:` block: the cluster that runs the actors, in
// whose Namespace each issue actor's roles run the issue's test workloads. Kubeconfig and Context
// are the daemon's own connection to that cluster, the daemon's in-cluster credentials when
// Kubeconfig is empty. APIEndpoint is the DNS-based endpoint of the cluster's control plane, which
// an actor reaches through the egress gateway. Role is the Role in Namespace that each issue
// actor's RoleBinding grants. IdentityPool (`projects/<number>/locations/global/workloadIdentityPools/<pool>`)
// and IdentityProvider name the workload identity pool and provider that trust the actor tokens;
// an actor's Kubernetes user and its tokens' audiences derive from them. CAFile is the path inside
// an actor, which its template provides, of the egress gateway's certificate authority bundle.
// ClusterDomain is the cluster's DNS domain, cluster.local where the block names none.
type ActorWorkloads struct {
	Kubeconfig       string
	Context          string
	APIEndpoint      ActorEndpoint
	Namespace        string
	Role             string
	IdentityPool     string
	IdentityProvider string
	CAFile           string
	ClusterDomain    string
	// Grants are the roles of the project's worker account that each live issue actor also holds.
	Grants []ActorGrantCluster
}

// ActorUser is the Kubernetes user of an actor: the principal of its workload identity, whose
// subject is `<atespace>/<name>`.
func (w *ActorWorkloads) ActorUser(atespace, name string) string {
	return "principal://iam.googleapis.com/" + w.IdentityPool + "/subject/" + atespace + "/" + name
}

// ActorJWTAudience is the audience of the actor token that the egress gateway exchanges at
// Google's Security Token Service: the provider's default allowed audience.
func (w *ActorWorkloads) ActorJWTAudience() string {
	return "https://iam.googleapis.com/" + w.IdentityPool + "/providers/" + w.IdentityProvider
}

// STSAudience is the audience parameter of that token exchange: the provider's resource name.
func (w *ActorWorkloads) STSAudience() string {
	return "//iam.googleapis.com/" + w.IdentityPool + "/providers/" + w.IdentityProvider
}

// ServiceDomain is the DNS domain of the Services in Namespace.
func (w *ActorWorkloads) ServiceDomain() string {
	return w.Namespace + ".svc." + w.ClusterDomain
}

// ServiceHost is the DNS name of the Service service in Namespace.
func (w *ActorWorkloads) ServiceHost(service string) string {
	return service + "." + w.ServiceDomain()
}

func readActorWorkloads(value *yaml.Node) (*ActorWorkloads, error) {
	if value.Kind != yaml.MappingNode {
		return nil, errors.New(actorsWorkloadsKey + " must be a mapping")
	}
	fields, err := describedMembers(value, actorsWorkloadsKey, actorsWorkloadsKey)
	if err != nil {
		return nil, err
	}
	block := &ActorWorkloads{}
	if fields["kubeconfig"] != nil {
		if block.Kubeconfig, err = cleanAbsolutePath(fields["kubeconfig"], actorsWorkloadsKey+".kubeconfig"); err != nil {
			return nil, err
		}
	}
	if block.Context, err = optionalString(fields["context"], actorsWorkloadsKey+".context"); err != nil {
		return nil, err
	}
	if block.Context != "" && block.Kubeconfig == "" {
		return nil, errors.New(actorsWorkloadsKey + ".context names a context, and the block names no kubeconfig: in-cluster credentials have no contexts")
	}
	key := actorsWorkloadsKey + ".api_endpoint"
	raw, err := requiredString(fields["api_endpoint"], key, ": an actor reaches the cluster's control plane there")
	if err != nil {
		return nil, err
	}
	if block.APIEndpoint, err = parseActorEndpoint(raw, key); err != nil {
		return nil, err
	}
	key = actorsWorkloadsKey + ".namespace"
	if block.Namespace, err = requiredString(fields["namespace"], key, ": each issue actor's workloads run there"); err != nil {
		return nil, err
	}
	if len(validation.IsDNS1123Label(block.Namespace)) != 0 {
		return nil, fmt.Errorf("%s is %q, which is not a namespace name: a DNS label of at most 63 characters of a-z, 0-9 and `-`", key, block.Namespace)
	}
	key = actorsWorkloadsKey + ".role"
	if block.Role, err = requiredString(fields["role"], key, ": each issue actor's RoleBinding grants it"); err != nil {
		return nil, err
	}
	if len(validation.IsDNS1123Subdomain(block.Role)) != 0 {
		return nil, fmt.Errorf("%s is %q, which is not a Role name: a lowercase DNS name", key, block.Role)
	}
	key = actorsWorkloadsKey + ".identity_pool"
	if block.IdentityPool, err = requiredString(fields["identity_pool"], key, ": an actor's Kubernetes user is a principal of this pool"); err != nil {
		return nil, err
	}
	if !identityPoolShape.MatchString(block.IdentityPool) {
		return nil, fmt.Errorf("%s is %q, which is not projects/<project number>/locations/global/workloadIdentityPools/<pool>", key, block.IdentityPool)
	}
	key = actorsWorkloadsKey + ".identity_provider"
	if block.IdentityProvider, err = requiredString(fields["identity_provider"], key, ": the egress gateway exchanges the actor token at this provider"); err != nil {
		return nil, err
	}
	if !identityProviderShape.MatchString(block.IdentityProvider) {
		return nil, fmt.Errorf("%s is %q, which is not a provider ID: 4 to 32 characters of a-z, 0-9 and `-`", key, block.IdentityProvider)
	}
	key = actorsWorkloadsKey + ".ca_file"
	if block.CAFile, err = requiredString(fields["ca_file"], key, ": it is a path inside the actor, which its template provides, and a role's kubeconfig trusts only this bundle"); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(block.CAFile) || filepath.Clean(block.CAFile) != block.CAFile {
		return nil, fmt.Errorf("%s is %q, which is not a clean absolute path inside the actor", key, block.CAFile)
	}
	key = actorsWorkloadsKey + ".cluster_domain"
	if block.ClusterDomain, err = optionalString(fields["cluster_domain"], key); err != nil {
		return nil, err
	}
	if block.ClusterDomain == "" {
		block.ClusterDomain = defaultClusterDomain
	}
	if !dnsName(block.ClusterDomain) {
		return nil, fmt.Errorf("%s is %q, which is not a DNS name in lowercase", key, block.ClusterDomain)
	}
	if block.Grants, err = readActorGrants(fields["grants"]); err != nil {
		return nil, err
	}
	return block, nil
}
