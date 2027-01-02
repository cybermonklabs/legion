package config

import (
	"reflect"
	"strings"
	"testing"
)

const actorsGrants = `      grants:
        - cluster: dispatch
          roles:
            - {namespace: eval-site, kind: Role, name: legion-eval-site-token}
            - {kind: ClusterRole, name: prod-read}
        - cluster: central
          kubeconfig: /etc/legion/central/kubeconfig
          context: theorem-us-central1
          roles:
            - namespace: builds-linux
              kind: ClusterRole
              name: lean-tree-remake
`

// grants lists, by cluster, the roles of the project's worker account that each live issue actor
// also holds; a block without it grants an actor none of them.
func TestTheWorkloadsBlockReadsTheActorGrants(t *testing.T) {
	t.Parallel()
	withGrants := func(old, new string) string {
		t.Helper()
		block := actorsGrants
		if old != "" {
			if !strings.Contains(block, old) {
				t.Fatalf("the grants block holds no %q to replace", old)
			}
			block = strings.Replace(block, old, new, 1)
		}
		return actorsFile(t, "    env:\n", actorsWorkloads+block+"    env:\n")
	}
	plain, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "    env:\n", actorsWorkloads+"    env:\n")), noEnv)
	if err != nil || plain.Runtime.Actors.Workloads.Grants != nil {
		t.Fatalf("a workloads block with no grants: Grants = %+v, %v, want nil", plain.Runtime.Actors.Workloads.Grants, err)
	}
	cfg, err := LoadForValidation(writeConfigFile(t, withGrants("", "")), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	want := []ActorGrantCluster{
		{Cluster: "dispatch", Roles: []ActorGrantRole{
			{Namespace: "eval-site", Kind: "Role", Name: "legion-eval-site-token"},
			{Kind: "ClusterRole", Name: "prod-read"},
		}},
		{Cluster: "central", Kubeconfig: "/etc/legion/central/kubeconfig", Context: "theorem-us-central1", Roles: []ActorGrantRole{
			{Namespace: "builds-linux", Kind: "ClusterRole", Name: "lean-tree-remake"},
		}},
	}
	if got := cfg.Runtime.Actors.Workloads.Grants; !reflect.DeepEqual(got, want) {
		t.Fatalf("Grants = %+v, want %+v", got, want)
	}
	for _, tc := range []struct{ name, old, new, want string }{
		{"an unknown key", "        - cluster: central\n", "        - cluster: central\n          namespace: builds\n", "unknown key runtime.actors.workloads.grants[1].namespace"},
		{"an unknown role key", "{kind: ClusterRole, name: prod-read}", "{kind: ClusterRole, name: prod-read, verbs: [get]}", "unknown key runtime.actors.workloads.grants[0].roles[1].verbs"},
		{"no cluster", "        - cluster: central\n          kubeconfig:", "        - kubeconfig:", "runtime.actors.workloads.grants[1].cluster is required"},
		{"a cluster named twice", "cluster: central", "cluster: dispatch", "grants[1].cluster names dispatch, which an earlier entry names"},
		{"a cluster that is no DNS label", "cluster: central", "cluster: Central", "grants[1].cluster is \"Central\", which is not a DNS label"},
		{"a context with no kubeconfig", "          kubeconfig: /etc/legion/central/kubeconfig\n", "", "grants[1].context names a context, and the entry names no kubeconfig"},
		{"a relative kubeconfig", "/etc/legion/central/kubeconfig", "central/kubeconfig", "grants[1].kubeconfig must be a clean absolute path"},
		{"no roles", "          roles:\n            - namespace: builds-linux\n              kind: ClusterRole\n              name: lean-tree-remake\n", "", "grants[1].roles is required"},
		{"an empty roles list", "          roles:\n            - namespace: builds-linux\n              kind: ClusterRole\n              name: lean-tree-remake\n", "          roles: []\n", "grants[1].roles names no role"},
		{"a Role with no namespace", "{namespace: eval-site, kind: Role, name: legion-eval-site-token}", "{kind: Role, name: legion-eval-site-token}", "grants[0].roles[0] names a Role and no namespace"},
		{"another kind", "kind: ClusterRole, name: prod-read", "kind: Group, name: prod-read", "grants[0].roles[1].kind is \"Group\", which is neither Role nor ClusterRole"},
		{"a role named twice", "{kind: ClusterRole, name: prod-read}", "{namespace: eval-site, kind: Role, name: legion-eval-site-token}", "grants[0].roles[1] names Role legion-eval-site-token in eval-site twice"},
		{"a role name that is no DNS name", "name: prod-read", "name: Prod_Read", "grants[0].roles[1].name is \"Prod_Read\", which is not a role name"},
		{"a namespace that is no DNS label", "namespace: builds-linux", "namespace: builds.linux", "grants[1].roles[0].namespace is \"builds.linux\", which is not a namespace name"},
		{"grants that are no list", actorsGrants, "      grants: {dispatch: prod-read}\n", "runtime.actors.workloads.grants must be an array of clusters"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, withGrants(tc.old, tc.new)), noEnv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadForValidation = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}
