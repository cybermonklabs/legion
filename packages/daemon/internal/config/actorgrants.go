package config

import (
	"errors"
	"fmt"

	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	actorsGrantsKey     = actorsWorkloadsKey + ".grants[]"
	actorsGrantRolesKey = actorsGrantsKey + ".roles[]"

	// GrantRole and GrantClusterRole are the kinds of role an actor grant names.
	GrantRole        = "Role"
	GrantClusterRole = "ClusterRole"
)

// ActorGrantCluster is one entry of `runtime.actors.workloads.grants`: the roles of one cluster
// that the project's worker account holds there, which the daemon also grants to each live issue
// actor's Kubernetes user. Kubeconfig and Context are the daemon's connection to that cluster, its
// in-cluster credentials when Kubeconfig is empty.
type ActorGrantCluster struct {
	Cluster    string
	Kubeconfig string
	Context    string
	Roles      []ActorGrantRole
}

// ActorGrantRole is one role an actor grant names. A Namespace makes the binding a RoleBinding
// there, of a Role or a ClusterRole; no Namespace makes it a ClusterRoleBinding of a ClusterRole.
type ActorGrantRole struct {
	Namespace string
	Kind      string
	Name      string
}

func readActorGrants(value *yaml.Node) ([]ActorGrantCluster, error) {
	key := actorsWorkloadsKey + ".grants"
	if value == nil {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be an array of clusters, each a mapping with cluster, roles and an optional kubeconfig and context", key)
	}
	clusters := make([]ActorGrantCluster, 0, len(value.Content))
	seen := map[string]bool{}
	for index, entry := range value.Content {
		field := fmt.Sprintf("%s[%d]", key, index)
		if entry.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s must be a mapping with cluster, roles and an optional kubeconfig and context", field)
		}
		fields, err := describedMembers(entry, field, actorsGrantsKey)
		if err != nil {
			return nil, err
		}
		var c ActorGrantCluster
		if c.Cluster, err = requiredString(fields["cluster"], field+".cluster", ": it names the cluster in the daemon's logs and alerts"); err != nil {
			return nil, err
		}
		if len(validation.IsDNS1123Label(c.Cluster)) != 0 {
			return nil, fmt.Errorf("%s.cluster is %q, which is not a DNS label of at most 63 characters of a-z, 0-9 and `-`", field, c.Cluster)
		}
		if seen[c.Cluster] {
			return nil, fmt.Errorf("%s.cluster names %s, which an earlier entry names", field, c.Cluster)
		}
		seen[c.Cluster] = true
		if fields["kubeconfig"] != nil {
			if c.Kubeconfig, err = cleanAbsolutePath(fields["kubeconfig"], field+".kubeconfig"); err != nil {
				return nil, err
			}
		}
		if c.Context, err = optionalString(fields["context"], field+".context"); err != nil {
			return nil, err
		}
		if c.Context != "" && c.Kubeconfig == "" {
			return nil, errors.New(field + ".context names a context, and the entry names no kubeconfig: in-cluster credentials have no contexts")
		}
		if c.Roles, err = readActorGrantRoles(fields["roles"], field+".roles"); err != nil {
			return nil, err
		}
		clusters = append(clusters, c)
	}
	return clusters, nil
}

func readActorGrantRoles(value *yaml.Node, key string) ([]ActorGrantRole, error) {
	switch {
	case value == nil:
		return nil, errors.New(key + " is required: a cluster entry grants at least one role")
	case value.Kind != yaml.SequenceNode:
		return nil, fmt.Errorf("%s must be an array of roles, each a mapping with kind, name and an optional namespace", key)
	case len(value.Content) == 0:
		return nil, errors.New(key + " names no role: a cluster entry grants at least one role")
	}
	roles := make([]ActorGrantRole, 0, len(value.Content))
	seen := map[ActorGrantRole]bool{}
	for index, entry := range value.Content {
		field := fmt.Sprintf("%s[%d]", key, index)
		if entry.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s must be a mapping with kind, name and an optional namespace", field)
		}
		fields, err := describedMembers(entry, field, actorsGrantRolesKey)
		if err != nil {
			return nil, err
		}
		var role ActorGrantRole
		if role.Namespace, err = optionalString(fields["namespace"], field+".namespace"); err != nil {
			return nil, err
		}
		if role.Namespace != "" && len(validation.IsDNS1123Label(role.Namespace)) != 0 {
			return nil, fmt.Errorf("%s.namespace is %q, which is not a namespace name: a DNS label of at most 63 characters of a-z, 0-9 and `-`", field, role.Namespace)
		}
		if role.Kind, err = requiredString(fields["kind"], field+".kind", ": Role or ClusterRole"); err != nil {
			return nil, err
		}
		switch {
		case role.Kind != GrantRole && role.Kind != GrantClusterRole:
			return nil, fmt.Errorf("%s.kind is %q, which is neither %s nor %s", field, role.Kind, GrantRole, GrantClusterRole)
		case role.Kind == GrantRole && role.Namespace == "":
			return nil, fmt.Errorf("%s names a Role and no namespace: a Role lives in a namespace", field)
		}
		if role.Name, err = requiredString(fields["name"], field+".name", ": the role the actors are granted"); err != nil {
			return nil, err
		}
		if len(validation.IsDNS1123Subdomain(role.Name)) != 0 {
			return nil, fmt.Errorf("%s.name is %q, which is not a role name: a lowercase DNS name", field, role.Name)
		}
		if seen[role] {
			where := "cluster-wide"
			if role.Namespace != "" {
				where = "in " + role.Namespace
			}
			return nil, fmt.Errorf("%s names %s %s %s twice", field, role.Kind, role.Name, where)
		}
		seen[role] = true
		roles = append(roles, role)
	}
	return roles, nil
}
