package actors

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
)

// The binding names are the contract with the deployment, which declares each binding, and with
// the admission policy of the clusters, which admits a daemon's update only under its own prefix.
const (
	evalSiteBinding = "legion-legion-actors.role.legion-eval-site-token"
	prodReadBinding = "legion-legion-actors.clusterrole.prod-read"
	leanTreeBinding = "legion-legion-actors.clusterrole.lean-tree-remake"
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

// declare writes a binding as the deployment declares it: its role, its labels, and the users given.
func declare(t *testing.T, kube kubernetes.Interface, namespace, name, kind, role string, users ...string) {
	t.Helper()
	declareLabelled(t, kube, map[string]string{grantLabel: "true", bindingSpaceLabel: "legion-legion"}, namespace, name, kind, role, users...)
}

func declareLabelled(t *testing.T, kube kubernetes.Interface, labels map[string]string, namespace, name, kind, role string, users ...string) {
	t.Helper()
	meta := metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels}
	ref := rbacv1.RoleRef{APIGroup: rbacGroup, Kind: kind, Name: role}
	var err error
	if namespace == "" {
		_, err = kube.RbacV1().ClusterRoleBindings().Create(context.Background(), &rbacv1.ClusterRoleBinding{ObjectMeta: meta, RoleRef: ref, Subjects: subjectsOf(users)}, metav1.CreateOptions{})
	} else {
		_, err = kube.RbacV1().RoleBindings(namespace).Create(context.Background(), &rbacv1.RoleBinding{ObjectMeta: meta, RoleRef: ref, Subjects: subjectsOf(users)}, metav1.CreateOptions{})
	}
	if err != nil {
		t.Fatal(err)
	}
}

func grantRig(t *testing.T, setups ...func(*fake.Clientset, *Options)) (*rig, *fake.Clientset, *fake.Clientset) {
	t.Helper()
	dispatch, central := fake.NewClientset(), fake.NewClientset()
	declare(t, dispatch, "eval-site", evalSiteBinding, "Role", "legion-eval-site-token")
	declare(t, dispatch, "", prodReadBinding, "ClusterRole", "prod-read")
	declare(t, central, "builds-linux", leanTreeBinding, "ClusterRole", "lean-tree-remake")
	g, _ := workloadRig(t, append([]func(*fake.Clientset, *Options){func(_ *fake.Clientset, o *Options) {
		o.Actors.Workloads.Grants = grantClusters()
		o.GrantClients = map[string]kubernetes.Interface{"dispatch": dispatch, "central": central}
	}}, setups...)...)
	return g, dispatch, central
}

func subjectNames(t *testing.T, kube *fake.Clientset, namespace, name string) []string {
	t.Helper()
	var subjects []rbacv1.Subject
	if namespace == "" {
		b, err := kube.RbacV1().ClusterRoleBindings().Get(context.Background(), name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		subjects = b.Subjects
	} else {
		b, err := kube.RbacV1().RoleBindings(namespace).Get(context.Background(), name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		subjects = b.Subjects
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
	loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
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

	controller := Owner{Atespace: first.Atespace, Name: "legion-controller-abcdefgh", UID: "controller-uid", Kind: OwnerController, Key: testProject}
	if err := g.r.bindActor(g.ctx, controller); err != nil {
		t.Fatal(err)
	}
	check("after a write for the controller's actor", both)

	g.stopRole(loc)
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatal(err)
	}
	check("after the first actor was deleted", []string{actorUserPrefix + second.Name})
}

// The sweep sets each binding to the users of the live records: it takes out a user with no open
// record, the user of a record marked for delete and a subject that is no User, and puts back a
// live one.
func TestTheGrantSweepSetsEachBindingToTheLiveActors(t *testing.T) {
	t.Parallel()
	g, dispatch, central := grantRig(t)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	live := g.owner(testIssue)
	g.rolesConnected(live.UID)
	if _, err := g.r.Spawn(g.ctx, g.spec(otherIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	deleting := g.owner(otherIssue)
	g.rolesConnected(deleting.UID)
	if _, err := g.owners.MarkDeleting(g.ctx, deleting.UID, deleting.Revision, DeleteRescued); err != nil {
		t.Fatal(err)
	}
	want := []string{actorUserPrefix + live.Name}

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
	cleared, err := central.RbacV1().RoleBindings("builds-linux").Get(g.ctx, leanTreeBinding, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cleared.Subjects = nil
	if _, err := central.RbacV1().RoleBindings("builds-linux").Update(g.ctx, cleared, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	g.r.sweepGrants(g.ctx)

	for _, b := range []struct {
		kube            *fake.Clientset
		namespace, name string
	}{{dispatch, "eval-site", evalSiteBinding}, {dispatch, "", prodReadBinding}, {central, "builds-linux", leanTreeBinding}} {
		if got := subjectNames(t, b.kube, b.namespace, b.name); !slices.Equal(got, want) {
			t.Errorf("after the sweep the binding %s/%s holds %q, want the live actor alone %q", b.namespace, b.name, got, want)
		}
	}
}

// The daemon only updates a binding that the deployment declares with the grant's role and the
// labels of the daemon's atespace: it creates no binding and leaves any other as it is, and the
// start fails.
func TestAStartFailsWhenItsGrantsBindingIsNotDeclaredOrDeclaresAnotherRole(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		replace func(t *testing.T, kube *fake.Clientset)
		want    string
	}{
		"not declared": {func(*testing.T, *fake.Clientset) {}, "declares no such binding"},
		"another role": {func(t *testing.T, kube *fake.Clientset) {
			declare(t, kube, "eval-site", evalSiteBinding, "ClusterRole", "cluster-admin")
		}, "declared with ClusterRole cluster-admin"},
		"no labels": {func(t *testing.T, kube *fake.Clientset) {
			declareLabelled(t, kube, nil, "eval-site", evalSiteBinding, "Role", "legion-eval-site-token")
		}, "lacks the labels"},
		"another atespace's labels": {func(t *testing.T, kube *fake.Clientset) {
			declareLabelled(t, kube, map[string]string{grantLabel: "true", bindingSpaceLabel: "legion-other"}, "eval-site", evalSiteBinding, "Role", "legion-eval-site-token")
		}, "lacks the labels"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, dispatch, _ := grantRig(t)
			if err := dispatch.RbacV1().RoleBindings("eval-site").Delete(g.ctx, evalSiteBinding, metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
			tc.replace(t, dispatch)
			_, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
			if err == nil || !strings.Contains(err.Error(), evalSiteBinding) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Spawn = %v, want an error that names %s and says %q", err, evalSiteBinding, tc.want)
			}
			held, err := dispatch.RbacV1().RoleBindings("eval-site").Get(g.ctx, evalSiteBinding, metav1.GetOptions{})
			switch {
			case name == "not declared" && !apierrors.IsNotFound(err):
				t.Errorf("the daemon wrote the binding the deployment does not declare: %+v, %v", held, err)
			case name != "not declared" && (err != nil || len(held.Subjects) != 0):
				t.Errorf("the binding after the refused start: %+v, %v; want it as it was, with no subject", held, err)
			}
		})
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

// A binding that the deployment retired before the actor's delete holds no one: the delete closes
// the owner record, and the other grants lose the actor.
func TestADeleteClosesTheRecordWhenTheDeploymentRetiredAGrantsBinding(t *testing.T) {
	t.Parallel()
	g, dispatch, central := grantRig(t)
	loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	g.rolesConnected(owner.UID)
	if err := dispatch.RbacV1().RoleBindings("eval-site").Delete(g.ctx, evalSiteBinding, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	g.stopRole(loc)
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatalf("DeleteRescuedIssueActor = %v, want the actor deleted", err)
	}
	if _, open, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || open {
		t.Fatalf("the owner record after the delete: open %v, %v; want it closed", open, err)
	}
	if got := subjectNames(t, dispatch, "", prodReadBinding); len(got) != 0 {
		t.Errorf("the prod-read binding holds %q after the delete, want no one", got)
	}
	if got := subjectNames(t, central, "builds-linux", leanTreeBinding); len(got) != 0 {
		t.Errorf("the lean-tree binding holds %q after the delete, want no one", got)
	}
}

// An actor loses its grants once its record is marked for delete, before Agent Substrate deletes
// it: a delete that stops later, at the read of its workloads RoleBinding or at the close of its
// record, leaves the record open and marked, and the sweep gives the grants no one back.
func TestAnActorMarkedForDeleteLosesItsGrantsWhenItsDeleteStopsLater(t *testing.T) {
	t.Parallel()
	for name, stop := range map[string]func(*rig, *atomic.Bool){
		"at the read of its RoleBinding": func(_ *rig, refuse *atomic.Bool) { refuse.Store(true) },
		"at the close of its record": func(g *rig, _ *atomic.Bool) {
			g.owners.failCall("MarkDeleted", errors.New("the rig fails this close of the record"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var refuse atomic.Bool
			g, dispatch, central := grantRig(t, func(kube *fake.Clientset, _ *Options) {
				kube.PrependReactor("get", "rolebindings", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
					if refuse.Load() {
						return true, nil, errors.New("the rig fails this read of the actor's RoleBinding")
					}
					return false, nil, nil
				})
			})
			loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
			if err != nil {
				t.Fatal(err)
			}
			g.rolesConnected(g.owner(testIssue).UID)
			g.stopRole(loc)
			stop(g, &refuse)
			if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err == nil {
				t.Fatal("the delete that stops = nil, want its error")
			}
			if held, open, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || !open || !held.Deleting() {
				t.Fatalf("the owner record after the delete stopped: %+v open %t (%v), want it open and marked for delete", held, open, err)
			}
			check := func(when string) {
				t.Helper()
				for _, b := range []struct {
					kube            *fake.Clientset
					namespace, name string
				}{{dispatch, "eval-site", evalSiteBinding}, {dispatch, "", prodReadBinding}, {central, "builds-linux", leanTreeBinding}} {
					if got := subjectNames(t, b.kube, b.namespace, b.name); len(got) != 0 {
						t.Errorf("%s: the binding %s/%s holds %q, want no one", when, b.namespace, b.name, got)
					}
				}
			}
			check("after the delete stopped")
			g.r.sweepGrants(g.ctx)
			check("after the sweep")
		})
	}
}
