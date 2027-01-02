package actors

import (
	"context"
	"slices"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
)

// The binding names are the contract with the admission policy of the clusters, which admits a
// daemon's write only under its own legion-<project>-actors. prefix.
const (
	evalSiteBinding  = "legion-legion-actors.role.legion-eval-site-token"
	prodReadBinding  = "legion-legion-actors.clusterrole.prod-read"
	leanTreeBinding  = "legion-legion-actors.clusterrole.lean-tree-remake"
	otherSpacePrefix = "legion-other-actors."
)

func grantClusters() []config.ActorGrantCluster {
	return []config.ActorGrantCluster{
		{Cluster: "dispatch", Roles: []config.ActorGrantRole{
			{Namespace: "eval-site", Kind: "Role", Name: "legion-eval-site-token"},
			{Kind: "ClusterRole", Name: "prod-read"},
		}},
		{Cluster: "central", Kubeconfig: "/etc/legion/central.kubeconfig", Roles: []config.ActorGrantRole{
			{Namespace: "builds-linux", Kind: "ClusterRole", Name: "lean-tree-remake"},
		}},
	}
}

func grantRig(t *testing.T) (*rig, *fake.Clientset, *fake.Clientset) {
	t.Helper()
	dispatch, central := fake.NewClientset(), fake.NewClientset()
	g := newRig(t, func(o *Options) {
		cfg := testWorkloads()
		cfg.Grants = grantClusters()
		o.Actors.Workloads = cfg
		o.Workloads = fake.NewClientset()
		o.GrantClients = map[string]kubernetes.Interface{"dispatch": dispatch, "central": central}
	})
	return g, dispatch, central
}

func subjectNames(t *testing.T, kube *fake.Clientset, namespace, name string) []string {
	t.Helper()
	var subjects []rbacv1.Subject
	var ref rbacv1.RoleRef
	if namespace == "" {
		b, err := kube.RbacV1().ClusterRoleBindings().Get(context.Background(), name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		subjects, ref = b.Subjects, b.RoleRef
	} else {
		b, err := kube.RbacV1().RoleBindings(namespace).Get(context.Background(), name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		subjects, ref = b.Subjects, b.RoleRef
	}
	if ref.APIGroup != "rbac.authorization.k8s.io" {
		t.Errorf("the binding %s/%s names role API group %q", namespace, name, ref.APIGroup)
	}
	var out []string
	for _, s := range subjects {
		if s.Kind != "User" || s.APIGroup != "rbac.authorization.k8s.io" {
			t.Errorf("the binding %s/%s has subject %+v, want only Users", namespace, name, s)
		}
		out = append(out, s.Name)
	}
	return out
}

func TestEachLiveIssueActorHoldsEveryGrantOfItsProjectUntilItIsDeleted(t *testing.T) {
	t.Parallel()
	g, dispatch, central := grantRig(t)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	first := g.owner(testIssue)
	g.rolesConnected(first.UID)
	if _, err := g.r.Spawn(g.ctx, g.spec(otherIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	second := g.owner(otherIssue)
	g.rolesConnected(second.UID)

	both := []string{actorUserPrefix + first.Name, actorUserPrefix + second.Name}
	slices.Sort(both)
	check := func(when string, want []string) {
		t.Helper()
		for _, b := range []struct {
			kube            *fake.Clientset
			namespace, name string
		}{{dispatch, "eval-site", evalSiteBinding}, {dispatch, "", prodReadBinding}, {central, "builds-linux", leanTreeBinding}} {
			if got := subjectNames(t, b.kube, b.namespace, b.name); !slices.Equal(got, want) {
				t.Errorf("%s: the binding %s/%s holds %q, want %q", when, b.namespace, b.name, got, want)
			}
		}
	}
	check("after two issue actors started", both)

	rb, err := dispatch.RbacV1().RoleBindings("eval-site").Get(g.ctx, evalSiteBinding, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rb.RoleRef.Kind != "Role" || rb.RoleRef.Name != "legion-eval-site-token" {
		t.Errorf("the eval-site binding's role is %+v, want Role legion-eval-site-token", rb.RoleRef)
	}
	crb, err := central.RbacV1().RoleBindings("builds-linux").Get(g.ctx, leanTreeBinding, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if crb.RoleRef.Kind != "ClusterRole" || crb.RoleRef.Name != "lean-tree-remake" {
		t.Errorf("the builds-linux binding's role is %+v, want ClusterRole lean-tree-remake", crb.RoleRef)
	}

	controller := Owner{Atespace: first.Atespace, Name: "legion-controller-abcdefgh", UID: "controller-uid", Kind: OwnerController, Key: testProject}
	if err := g.r.bindActor(g.ctx, controller); err != nil {
		t.Fatal(err)
	}
	check("after a write for the controller's actor", both)

	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatal(err)
	}
	check("after the first actor was deleted", []string{actorUserPrefix + second.Name})
}

func TestTheGrantSweepSetsEachBindingToTheLiveActorsAndDeletesTheBindingsNoGrantNames(t *testing.T) {
	t.Parallel()
	g, dispatch, _ := grantRig(t)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	live := g.owner(testIssue)
	g.rolesConnected(live.UID)
	user := actorUserPrefix + live.Name
	labels := map[string]string{"legion.dev/actor-grant": "true", "legion.dev/atespace": live.Atespace}

	held, err := dispatch.RbacV1().RoleBindings("eval-site").Get(g.ctx, evalSiteBinding, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	held.Subjects = append(held.Subjects,
		rbacv1.Subject{Kind: "User", APIGroup: "rbac.authorization.k8s.io", Name: actorUserPrefix + "legion-207-zzzzzzzz"},
		rbacv1.Subject{Kind: "Group", APIGroup: "rbac.authorization.k8s.io", Name: "system:authenticated"})
	if _, err := dispatch.RbacV1().RoleBindings("eval-site").Update(g.ctx, held, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := dispatch.RbacV1().ClusterRoleBindings().Delete(g.ctx, prodReadBinding, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	stale := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "legion-legion-actors.role.retired", Namespace: "eval-site", Labels: labels},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: "retired"},
		Subjects:   []rbacv1.Subject{{Kind: "User", APIGroup: "rbac.authorization.k8s.io", Name: user}},
	}
	other := stale.DeepCopy()
	other.Name, other.Labels = otherSpacePrefix+"role.retired", map[string]string{"legion.dev/actor-grant": "true", "legion.dev/atespace": "legion-other"}
	unlabelled := stale.DeepCopy()
	unlabelled.Name, unlabelled.Labels = "legion-legion-actors.role.hand-made", nil
	for _, b := range []*rbacv1.RoleBinding{stale, other, unlabelled} {
		if _, err := dispatch.RbacV1().RoleBindings("eval-site").Create(g.ctx, b, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	g.r.sweepGrants(g.ctx)

	if got := subjectNames(t, dispatch, "eval-site", evalSiteBinding); !slices.Equal(got, []string{user}) {
		t.Errorf("after the sweep the eval-site binding holds %q, want only the live actor %q", got, user)
	}
	if got := subjectNames(t, dispatch, "", prodReadBinding); !slices.Equal(got, []string{user}) {
		t.Errorf("after the sweep the deleted prod-read binding holds %q, want it written again with %q", got, user)
	}
	if _, err := dispatch.RbacV1().RoleBindings("eval-site").Get(g.ctx, stale.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("the daemon's binding %s, which no grant names: %v, want it deleted", stale.Name, err)
	}
	for name, why := range map[string]string{other.Name: "it is another atespace's", unlabelled.Name: "it has not the daemon's labels"} {
		if _, err := dispatch.RbacV1().RoleBindings("eval-site").Get(g.ctx, name, metav1.GetOptions{}); err != nil {
			t.Errorf("the binding %s, which the sweep keeps because %s: %v", name, why, err)
		}
	}
}

func TestABindingWhoseRoleDiffersIsWrittenAgainWithItsGrantsRole(t *testing.T) {
	t.Parallel()
	g, dispatch, _ := grantRig(t)
	wrong := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: evalSiteBinding, Namespace: "eval-site"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"},
	}
	if _, err := dispatch.RbacV1().RoleBindings("eval-site").Create(g.ctx, wrong, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	held, err := dispatch.RbacV1().RoleBindings("eval-site").Get(g.ctx, evalSiteBinding, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if held.RoleRef.Kind != "Role" || held.RoleRef.Name != "legion-eval-site-token" {
		t.Errorf("the binding's role is %+v after the start, want Role legion-eval-site-token", held.RoleRef)
	}
}

func TestTheRuntimeRefusesAGrantClusterWithNoClient(t *testing.T) {
	t.Parallel()
	for name, clients := range map[string]map[string]kubernetes.Interface{
		"a grant cluster with no client": {"dispatch": fake.NewClientset()},
		"a client of no named cluster":   {"dispatch": fake.NewClientset(), "central": fake.NewClientset(), "grade": fake.NewClientset()},
	} {
		if _, err := newActorGrants(grantClusters(), clients, testProject, "legion-legion"); err == nil {
			t.Errorf("%s: newActorGrants took it, want a refusal", name)
		}
	}
}
