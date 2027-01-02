package actors

import (
	"context"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	workloadNamespace = "builds"
	actorUserPrefix   = "principal://iam.googleapis.com/projects/805240912354/locations/global/workloadIdentityPools/ate-actors/subject/legion-legion/"
	roleDoc           = "../../../../../docs/kubernetes/running-a-workload-in-the-cluster-from-a-role.md"
)

func testWorkloads() *config.ActorWorkloads {
	return &config.ActorWorkloads{
		APIEndpoint: config.ActorEndpoint{Host: "gke-0123456789abcdef.us-central1.gke.goog", Port: 443},
		Namespace:   workloadNamespace, Role: "submit",
		IdentityPool:     "projects/805240912354/locations/global/workloadIdentityPools/ate-actors",
		IdentityProvider: "oidc", CAFile: "/etc/legion/egress-ca.pem", ClusterDomain: "cluster.local",
	}
}

func workloadRig(t *testing.T, setups ...func(*fake.Clientset, *Options)) (*rig, *fake.Clientset) {
	t.Helper()
	kube := fake.NewClientset()
	var mu sync.Mutex
	watched := map[string]bool{}
	kube.PrependWatchReactor("*", func(action k8stesting.Action) (bool, watch.Interface, error) {
		var opts metav1.ListOptions
		if w, ok := action.(k8stesting.WatchActionImpl); ok {
			opts = w.ListOptions
		}
		w, err := kube.Tracker().Watch(action.GetResource(), action.GetNamespace(), opts)
		if err == nil {
			mu.Lock()
			watched[action.GetResource().Resource] = true
			mu.Unlock()
		}
		return true, w, err
	})
	g := newRig(t, func(o *Options) {
		o.Actors.Workloads = testWorkloads()
		o.Workloads = kube
		for _, setup := range setups {
			setup(kube, o)
		}
	})
	ctx, cancel := context.WithCancel(g.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := g.r.RunWorkloads(ctx); err != nil && ctx.Err() == nil {
			t.Errorf("RunWorkloads: %v", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	testwait.Eventually(t, "the runtime's watches of the Jobs and Services", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return watched["jobs"] && watched["services"]
	})
	testwait.Eventually(t, "the end of the startup sweep, whose read of the owner records the first refresh's follows", func() bool {
		return g.owners.listed() >= 2
	})
	return g, kube
}

func TestAnIssueActorsStartWritesOneRoleBindingOfTheRoleToTheActorAlone(t *testing.T) {
	t.Parallel()
	g, kube := workloadRig(t)
	spec := g.spec(testIssue, claim.RoleTester, 1)
	if _, err := g.r.Spawn(g.ctx, spec); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	want := rbacv1.RoleBinding{
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: "submit"},
		Subjects: []rbacv1.Subject{{Kind: "User", APIGroup: "rbac.authorization.k8s.io", Name: actorUserPrefix + owner.Name}},
	}
	only := func(when string) rbacv1.RoleBinding {
		t.Helper()
		all, err := kube.RbacV1().RoleBindings("").List(g.ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(all.Items) != 1 {
			t.Fatalf("%s: the cluster holds %d RoleBindings, want one for actor %s", when, len(all.Items), owner.Name)
		}
		held := all.Items[0]
		if held.Namespace != workloadNamespace || held.Name != owner.Name || !reflect.DeepEqual(held.RoleRef, want.RoleRef) || !reflect.DeepEqual(held.Subjects, want.Subjects) {
			t.Fatalf("%s: the RoleBinding is %s/%s %+v %+v, want %s/%s %+v %+v", when, held.Namespace, held.Name, held.RoleRef, held.Subjects,
				workloadNamespace, owner.Name, want.RoleRef, want.Subjects)
		}
		return held
	}
	held := only("after the start")
	if err := g.r.bindActor(g.ctx, owner); err != nil {
		t.Fatalf("the next write of the actor's RoleBinding: %v", err)
	}
	only("after the next write")

	bindings := kube.RbacV1().RoleBindings(workloadNamespace)
	edited := held.DeepCopy()
	edited.Subjects = []rbacv1.Subject{{Kind: "User", APIGroup: "rbac.authorization.k8s.io", Name: actorUserPrefix + "legion-209-abcdefgh"}}
	if _, err := bindings.Update(g.ctx, edited, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := g.r.bindActor(g.ctx, owner); err == nil || !strings.Contains(err.Error(), "is not the daemon's grant") {
		t.Errorf("the write of the actor's RoleBinding over one that names another subject = %v, want a refusal", err)
	}
	after, err := bindings.Get(g.ctx, owner.Name, metav1.GetOptions{})
	if err != nil || !reflect.DeepEqual(after.Subjects, edited.Subjects) {
		t.Fatalf("the RoleBinding after the refused write is %+v (%v), want it left with the subjects %+v", after, err, edited.Subjects)
	}
	after.Subjects = held.Subjects
	if _, err := bindings.Update(g.ctx, after, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	controller := Owner{Atespace: owner.Atespace, Name: "legion-controller-abcdefgh", UID: "controller-uid", Kind: OwnerController, Key: testProject}
	if err := g.r.bindActor(g.ctx, controller); err != nil {
		t.Fatal(err)
	}
	only("after a write for the controller's actor")

	start := testwait.Until(t, "the launcher start of "+string(spec.Claim), func() (shimwire.LauncherStart, bool) {
		return g.launcherStart(spec.Claim, spec.Generation)
	})
	for name, want := range map[string]string{
		"LEGION_WORKLOAD_SERVER":         "https://gke-0123456789abcdef.us-central1.gke.goog",
		"LEGION_WORKLOAD_CA_FILE":        "/etc/legion/egress-ca.pem",
		"LEGION_WORKLOAD_NAMESPACE":      "builds",
		"LEGION_WORKLOAD_SERVICE_DOMAIN": "builds.svc.cluster.local",
	} {
		if got := shimwire.EnvValue(start.Env, name); got != want {
			t.Errorf("the role's %s = %q, want %q", name, got, want)
		}
	}
}

func TestTheDaemonLeavesASameNameRoleBindingThatItDidNotWrite(t *testing.T) {
	t.Parallel()
	for variant, change := range map[string]func(*rbacv1.RoleBinding){
		"without the daemon's labels": func(b *rbacv1.RoleBinding) { b.Labels = map[string]string{"team": "linux"} },
		"of another Role":             func(b *rbacv1.RoleBinding) { b.RoleRef.Name = "admin" },
		"to another subject":          func(b *rbacv1.RoleBinding) { b.Subjects[0].Name = actorUserPrefix + "legion-209-manualxx" },
	} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			g, kube := workloadRig(t)
			bindings := kube.RbacV1().RoleBindings(workloadNamespace)
			loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
			if err != nil {
				t.Fatal(err)
			}
			owner := g.owner(testIssue)
			g.rolesConnected(owner.UID)
			g.stopRole(loc)
			if err := bindings.Delete(g.ctx, owner.Name, metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
			manual := &rbacv1.RoleBinding{
				ObjectMeta: metav1.ObjectMeta{Name: owner.Name, Namespace: workloadNamespace,
					Labels: map[string]string{"legion.dev/actor-binding": "true", "legion.dev/atespace": "legion-legion"}},
				RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: "submit"},
				Subjects: []rbacv1.Subject{{Kind: "User", APIGroup: "rbac.authorization.k8s.io", Name: actorUserPrefix + owner.Name}},
			}
			change(manual)
			if _, err := bindings.Create(g.ctx, manual, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			survives := func(when string) {
				t.Helper()
				held, err := bindings.Get(g.ctx, manual.Name, metav1.GetOptions{})
				if err != nil {
					t.Fatalf("%s: the hand-made RoleBinding %s: %v, want it kept", when, manual.Name, err)
				}
				if !reflect.DeepEqual(held.Labels, manual.Labels) || !reflect.DeepEqual(held.RoleRef, manual.RoleRef) || !reflect.DeepEqual(held.Subjects, manual.Subjects) {
					t.Fatalf("%s: the hand-made RoleBinding is %+v %+v %+v, want it unchanged: %+v %+v %+v", when,
						held.Labels, held.RoleRef, held.Subjects, manual.Labels, manual.RoleRef, manual.Subjects)
				}
			}
			err = g.r.bindActor(g.ctx, owner)
			if err == nil || !strings.Contains(err.Error(), "is not the daemon's") || !strings.Contains(err.Error(), owner.Name) {
				t.Errorf("the write of the actor's RoleBinding over a hand-made one = %v, want a refusal that names %s", err, owner.Name)
			}
			survives("after the write of the actor's RoleBinding")
			g.r.sweepBindings(g.ctx)
			survives("after the sweep while the actor is live")
			if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || ok {
				t.Fatalf("the record of the deleted actor is live = %t (%v), want it closed", ok, err)
			}
			survives("after the actor's delete")
			g.r.sweepBindings(g.ctx)
			survives("after the sweep once the actor is gone")
		})
	}
}

func TestARestartedDaemonDeletesTheGrantOfAnActorItDeletedAndRestoresALiveActorsGrant(t *testing.T) {
	t.Parallel()
	var refuse atomic.Bool
	g, kube := workloadRig(t, func(kube *fake.Clientset, _ *Options) {
		kube.PrependReactor("delete", "rolebindings", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
			if refuse.Load() {
				return true, nil, errors.New("the rig refuses this delete, as for a daemon that stops before it")
			}
			return false, nil, nil
		})
	})
	bindings := kube.RbacV1().RoleBindings(workloadNamespace)
	locs := map[string]runtime.Locator{}
	for _, issue := range []string{testIssue, otherIssue} {
		loc, err := g.r.Spawn(g.ctx, g.spec(issue, claim.RoleTester, 1))
		if err != nil {
			t.Fatal(err)
		}
		locs[issue] = loc
		g.rolesConnected(g.owner(issue).UID)
	}
	deleted, live := g.owner(testIssue), g.owner(otherIssue)
	g.stopRole(locs[testIssue])
	refuse.Store(true)
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err == nil {
		t.Fatal("the delete of an actor whose RoleBinding delete fails succeeded, want it to fail")
	}
	refuse.Store(false)
	if held, ok, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || !ok || !held.Deleting() {
		t.Fatalf("the record of the actor whose delete stopped: %+v live %t (%v), want it live and being deleted", held, ok, err)
	}
	if _, err := bindings.Get(g.ctx, deleted.Name, metav1.GetOptions{}); err != nil {
		t.Fatalf("the RoleBinding of the actor whose delete stopped: %v, want it still there before the restart", err)
	}
	if err := bindings.Delete(g.ctx, live.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}

	restarted, err := New(g.options)
	if err != nil {
		t.Fatal(err)
	}
	restarted.sweepBindings(g.ctx)
	if _, err := bindings.Get(g.ctx, deleted.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("the RoleBinding of actor %s, which Agent Substrate deleted: %v, want the restarted daemon's sweep to delete it", deleted.Name, err)
	}
	held, err := bindings.Get(g.ctx, live.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the RoleBinding of the live actor %s: %v, want the restarted daemon's sweep to write it again", live.Name, err)
	}
	wantLabels := map[string]string{"legion.dev/actor-binding": "true", "legion.dev/atespace": "legion-legion"}
	wantRole := rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: "submit"}
	wantSubjects := []rbacv1.Subject{{Kind: "User", APIGroup: "rbac.authorization.k8s.io", Name: actorUserPrefix + live.Name}}
	if !reflect.DeepEqual(held.Labels, wantLabels) || !reflect.DeepEqual(held.RoleRef, wantRole) || !reflect.DeepEqual(held.Subjects, wantSubjects) {
		t.Errorf("the written RoleBinding is %+v %+v %+v, want %+v %+v %+v", held.Labels, held.RoleRef, held.Subjects, wantLabels, wantRole, wantSubjects)
	}
}

func TestAnActorsDeleteDeletesItsRoleBindingAndTheSweepDeletesOnlyOrphans(t *testing.T) {
	t.Parallel()
	g, kube := workloadRig(t)
	bindings := kube.RbacV1().RoleBindings(workloadNamespace)
	loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	g.rolesConnected(owner.UID)
	if _, err := bindings.Get(g.ctx, owner.Name, metav1.GetOptions{}); err != nil {
		t.Fatalf("the RoleBinding of the started actor: %v", err)
	}
	g.stopRole(loc)
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatal(err)
	}
	if _, err := bindings.Get(g.ctx, owner.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the RoleBinding of the deleted actor %s: %v, want it deleted", owner.Name, err)
	}

	if _, err := g.r.Spawn(g.ctx, g.spec(otherIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	live := g.owner(otherIssue)
	g.rolesConnected(live.UID)
	w := g.r.workloads
	orphan := w.binding(owner.Atespace, "legion-208-zzzzzzzz")
	foreign := w.binding(owner.Atespace, "legion-208-yyyyyyyy")
	foreign.Subjects[0].Name = "principal://iam.googleapis.com/projects/805240912354/locations/global/workloadIdentityPools/ate-actors/subject/legion-other/legion-208-yyyyyyyy"
	otherSpace := w.binding("legion-other", "other-5-aaaaaaaa")
	for _, b := range []*rbacv1.RoleBinding{orphan, foreign, otherSpace} {
		if _, err := bindings.Create(g.ctx, b, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	g.r.sweepBindings(g.ctx)
	if _, err := bindings.Get(g.ctx, orphan.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("the RoleBinding %s, whose actor has no live record: %v, want it deleted", orphan.Name, err)
	}
	for name, why := range map[string]string{live.Name: "its actor is live", foreign.Name: "its subject is no actor of this atespace", otherSpace.Name: "it is another atespace's"} {
		if _, err := bindings.Get(g.ctx, name, metav1.GetOptions{}); err != nil {
			t.Errorf("the RoleBinding %s, which the sweep keeps because %s: %v", name, why, err)
		}
	}
}

func issueJob(name, uid string) *batchv1.Job {
	return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: workloadNamespace, UID: types.UID(uid)}}
}

func issueService(name, jobUID, jobName string, ports ...corev1.ServicePort) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: workloadNamespace},
		Spec: corev1.ServiceSpec{Selector: map[string]string{"batch.kubernetes.io/controller-uid": jobUID, "batch.kubernetes.io/job-name": jobName},
			Ports: ports},
	}
}

func tcpRulesOf(t *testing.T, g *rig, owner Owner) []substrate.Rule {
	t.Helper()
	rules, _, err := g.client.EgressPolicy(g.ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID})
	if err != nil {
		t.Fatal(err)
	}
	var tcp []substrate.Rule
	for _, rule := range rules {
		if rule.Kind == substrate.RuleTCP {
			tcp = append(tcp, rule)
		}
	}
	return tcp
}

func TestTheOwnerWritesOneTCPRuleForEachServiceOfTheIssuesJobs(t *testing.T) {
	t.Parallel()
	g, kube := workloadRig(t)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	if got := tcpRulesOf(t, g, owner); len(got) != 0 {
		t.Fatalf("the tcp rules of an issue with no workload are %+v, want none", got)
	}
	jobs, services := kube.BatchV1().Jobs(workloadNamespace), kube.CoreV1().Services(workloadNamespace)
	for _, job := range []*batchv1.Job{issueJob("legion-208-db-x7k2p", "uid-208-db"), issueJob("legion-209-db-abcde", "uid-209-db")} {
		if _, err := jobs.Create(g.ctx, job, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	outside := issueService("legion-208-out-bbbbb", "uid-208-db", "legion-208-db-x7k2p", corev1.ServicePort{Port: 443})
	outside.Spec.Type, outside.Spec.ExternalName = corev1.ServiceTypeExternalName, "example.com"
	unnamed := issueService("legion-208-unnamed-ccccc", "uid-208-db", "", corev1.ServicePort{Port: 8000})
	delete(unnamed.Spec.Selector, "batch.kubernetes.io/job-name")
	for _, service := range []*corev1.Service{
		issueService("legion-208-cache-q9w8e", "uid-209-db", "legion-209-db-abcde", corev1.ServicePort{Port: 6379}),
		issueService("legion-208-ghost-aaaaa", "uid-of-no-job", "legion-208-ghost-aaaaa", corev1.ServicePort{Port: 7000}),
		issueService("legion-208-misnamed-ddddd", "uid-208-db", "legion-209-db-abcde", corev1.ServicePort{Port: 8001}),
		issueService("legion-208-crossed-eeeee", "uid-209-db", "legion-208-db-x7k2p", corev1.ServicePort{Port: 8002}),
		unnamed,
		outside,
		issueService("legion-208-db-x7k2p", "uid-208-db", "legion-208-db-x7k2p",
			corev1.ServicePort{Name: "metrics", Port: 9187, Protocol: corev1.ProtocolTCP}, corev1.ServicePort{Name: "db", Port: 5432},
			corev1.ServicePort{Name: "dns", Port: 53, Protocol: corev1.ProtocolUDP}),
	} {
		if _, err := services.Create(g.ctx, service, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	db := substrate.Rule{Kind: substrate.RuleTCP, Hostnames: []string{"legion-208-db-x7k2p.builds.svc.cluster.local"}, Ports: []int32{5432, 9187}}
	hasDB := func(rules []substrate.Rule) bool {
		return slices.ContainsFunc(rules, func(r substrate.Rule) bool { return reflect.DeepEqual(r, db) })
	}
	got := testwait.Until(t, "the tcp rule of legion-208-db-x7k2p", func() ([]substrate.Rule, bool) {
		rules := tcpRulesOf(t, g, owner)
		return rules, hasDB(rules)
	})
	if want := []substrate.Rule{db}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tcp rules are %+v, want only %+v: no rule for a Service that selects another issue's Job or no Job, that names no Job name or another Job's, whose selector names one Job by UID and another by name, or that names an outside host", got, want)
	}

	broker := substrate.Rule{Kind: substrate.RuleTCP, Hostnames: []string{"legion-208-broker-zzzzz.builds.svc.cluster.local"}, Ports: []int32{4222}}
	if _, err := services.Create(g.ctx, issueService("legion-208-broker-zzzzz", "uid-208-db", "legion-208-db-x7k2p", corev1.ServicePort{Port: 4222}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the tcp rules of both Services, in order", func() ([]substrate.Rule, bool) {
		rules := tcpRulesOf(t, g, owner)
		return rules, reflect.DeepEqual(rules, []substrate.Rule{broker, db})
	})
	if err := services.Delete(g.ctx, "legion-208-db-x7k2p", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the tcp rules with the deleted Service's gone", func() ([]substrate.Rule, bool) {
		rules := tcpRulesOf(t, g, owner)
		return rules, reflect.DeepEqual(rules, []substrate.Rule{broker})
	})
}

func TestAnActorsStartWritesItsTCPRuleToAgentSubstrateWithThePreviewHeader(t *testing.T) {
	t.Parallel()
	g, kube := workloadRig(t)
	if _, err := kube.BatchV1().Jobs(workloadNamespace).Create(g.ctx, issueJob("legion-208-db-x7k2p", "uid-208-db"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := kube.CoreV1().Services(workloadNamespace).Create(g.ctx, issueService("legion-208-db-x7k2p", "uid-208-db", "legion-208-db-x7k2p", corev1.ServicePort{Port: 5432}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the workloads cache holds the Service", func() bool {
		rules, _, err := g.r.workloads.tcpRules(testIssue, maxRules)
		return err == nil && len(rules) == 1
	})
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatalf("the start of an actor whose policy holds a tcp rule: %v", err)
	}
	want := []substrate.Rule{{Kind: substrate.RuleTCP, Hostnames: []string{"legion-208-db-x7k2p.builds.svc.cluster.local"}, Ports: []int32{5432}}}
	if got := tcpRulesOf(t, g, g.owner(testIssue)); !reflect.DeepEqual(got, want) {
		t.Fatalf("the tcp rules Agent Substrate holds are %+v, want %+v", got, want)
	}
}

func TestAServiceOfSeventeenPortsGetsRulesOfAtMostSixteenPortsAndBlocksNoOtherRule(t *testing.T) {
	t.Parallel()
	g, kube := workloadRig(t)
	jobs, services := kube.BatchV1().Jobs(workloadNamespace), kube.CoreV1().Services(workloadNamespace)
	var wide []corev1.ServicePort
	var widePorts []int32
	for port := int32(5000); port < 5017; port++ {
		wide = append(wide, corev1.ServicePort{Name: "p" + strconv.Itoa(int(port)), Port: port})
		widePorts = append(widePorts, port)
	}
	for _, job := range []*batchv1.Job{issueJob("legion-208-wide-aaaaa", "uid-208-wide"), issueJob("legion-208-db-x7k2p", "uid-208-db")} {
		if _, err := jobs.Create(g.ctx, job, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, service := range []*corev1.Service{
		issueService("legion-208-wide-aaaaa", "uid-208-wide", "legion-208-wide-aaaaa", wide...),
		issueService("legion-208-db-x7k2p", "uid-208-db", "legion-208-db-x7k2p", corev1.ServicePort{Port: 5432}),
	} {
		if _, err := services.Create(g.ctx, service, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Eventually(t, "the workloads cache holds both Services", func() bool {
		rules, _, err := g.r.workloads.tcpRules(testIssue, maxRules)
		return err == nil && len(rules) >= 2
	})
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatalf("the start of an actor whose issue has a Service of 17 TCP ports: %v", err)
	}
	owner := g.owner(testIssue)
	db := substrate.Rule{Kind: substrate.RuleTCP, Hostnames: []string{"legion-208-db-x7k2p.builds.svc.cluster.local"}, Ports: []int32{5432}}
	wideHost := []string{"legion-208-wide-aaaaa.builds.svc.cluster.local"}
	wideRules := []substrate.Rule{
		{Kind: substrate.RuleTCP, Hostnames: wideHost, Ports: widePorts[:16]},
		{Kind: substrate.RuleTCP, Hostnames: wideHost, Ports: widePorts[16:]},
	}
	if got, want := tcpRulesOf(t, g, owner), append([]substrate.Rule{db}, wideRules...); !reflect.DeepEqual(got, want) {
		t.Fatalf("the tcp rules at the start are %+v, want %+v", got, want)
	}
	if err := services.Delete(g.ctx, "legion-208-db-x7k2p", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the revoke of the one-port Service's rule", func() ([]substrate.Rule, bool) {
		rules := tcpRulesOf(t, g, owner)
		return rules, reflect.DeepEqual(rules, wideRules)
	})
}

func TestAJobReplacedUnderItsNameInOneUpdateRevokesTheRuleOfItsService(t *testing.T) {
	t.Parallel()
	kube := fake.NewClientset(issueJob("legion-208-db-x7k2p", "uid-208-db"),
		issueService("legion-208-db-x7k2p", "uid-208-db", "legion-208-db-x7k2p", corev1.ServicePort{Port: 5432}))
	w, err := newWorkloads(testWorkloads(), kube, testProject, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	w.factory.Start(ctx.Done())
	defer func() {
		cancel()
		w.factory.Shutdown()
	}()
	if !cache.WaitForCacheSync(ctx.Done(), w.synced...) {
		t.Fatal("the Jobs and Services were not read")
	}
	if rules, _, err := w.tcpRules(testIssue, maxRules); err != nil || len(rules) != 1 {
		t.Fatalf("control: the tcp rules of the Service of a Job = %+v (%v), want one", rules, err)
	}
	select {
	case <-w.changed:
	default:
	}
	if _, err := kube.BatchV1().Jobs(workloadNamespace).Update(ctx, issueJob("legion-208-db-x7k2p", "uid-208-db-again"), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.changed:
	case <-time.After(10 * time.Second):
		t.Fatal("the watch told no change for a Job replaced under its name in one update, so no policy is written again")
	}
	if rules, _, err := w.tcpRules(testIssue, maxRules); err != nil || len(rules) != 0 {
		t.Fatalf("the tcp rules once the Job was replaced = %+v (%v), want none: the Service selects the old Job's UID", rules, err)
	}
}

type stallClient struct {
	substrate.Client
	mu        sync.Mutex
	stall     string
	inFlight  bool
	ended     error
	overlap   map[string]bool
	loseReply string
}

func (c *stallClient) PutEgressPolicy(ctx context.Context, ref substrate.Ref, rules []substrate.Rule) error {
	c.mu.Lock()
	stalled, armed, lose := ref.Name == c.stall, c.stall != "", ref.Name == c.loseReply
	c.mu.Unlock()
	if lose {
		if err := c.Client.PutEgressPolicy(ctx, ref, rules); err != nil {
			return err
		}
		return errors.New("the rig loses the answer of a policy write that Agent Substrate took")
	}
	c.mu.Lock()
	if stalled {
		c.inFlight = true
	}
	c.mu.Unlock()
	if !stalled {
		for waited := time.Duration(0); armed && waited < time.Second; waited += testwait.Poll {
			c.mu.Lock()
			seen := c.inFlight
			c.overlap[ref.Name] = c.overlap[ref.Name] || seen
			c.mu.Unlock()
			if seen {
				break
			}
			time.Sleep(testwait.Poll)
		}
		return c.Client.PutEgressPolicy(ctx, ref, rules)
	}
	<-ctx.Done()
	c.mu.Lock()
	c.inFlight, c.ended = false, ctx.Err()
	c.mu.Unlock()
	return ctx.Err()
}

func TestAStalledPolicyWriteOfOneActorDelaysNoOtherAndEndsAtItsBound(t *testing.T) {
	t.Parallel()
	stall := &stallClient{overlap: map[string]bool{}}
	g, kube := workloadRig(t, func(_ *fake.Clientset, o *Options) {
		stall.Client = o.Substrate
		o.Substrate = stall
		o.WorkloadBound = 3 * time.Second
	})
	for _, issue := range []string{testIssue, otherIssue} {
		if _, err := g.r.Spawn(g.ctx, g.spec(issue, claim.RoleTester, 1)); err != nil {
			t.Fatal(err)
		}
	}
	first, second := g.owner(testIssue), g.owner(otherIssue)
	stall.mu.Lock()
	stall.stall = first.Name
	stall.mu.Unlock()
	jobs, services := kube.BatchV1().Jobs(workloadNamespace), kube.CoreV1().Services(workloadNamespace)
	for _, name := range []string{"legion-208-db-x7k2p", "legion-209-db-abcde"} {
		if _, err := jobs.Create(g.ctx, issueJob(name, "uid-"+name), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := services.Create(g.ctx, issueService(name, "uid-"+name, name, corev1.ServicePort{Port: 5432}), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Until(t, "the tcp rule of the second actor", func() ([]substrate.Rule, bool) {
		rules := tcpRulesOf(t, g, second)
		return rules, len(rules) == 1
	})
	testwait.Eventually(t, "the end of the stalled policy write at its bound", func() bool {
		stall.mu.Lock()
		defer stall.mu.Unlock()
		return errors.Is(stall.ended, context.DeadlineExceeded)
	}, testwait.Span(30*time.Second))
	stall.mu.Lock()
	overlapped := stall.overlap[second.Name]
	stall.stall = ""
	stall.mu.Unlock()
	if !overlapped {
		t.Error("the second actor's policy write waited for the end of the first actor's stalled write, want it sent while that write stalled")
	}
	if _, err := jobs.Create(g.ctx, issueJob("legion-208-cache-q9w8e", "uid-208-cache"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the tcp rule of the first actor once its writes go through", func() ([]substrate.Rule, bool) {
		rules := tcpRulesOf(t, g, first)
		return rules, len(rules) == 1
	})
}

func TestAPolicyWriteWhoseAnswerIsLostIsWrittenAgainWhenTheRulesComeBack(t *testing.T) {
	t.Parallel()
	lossy := &stallClient{overlap: map[string]bool{}}
	g, kube := workloadRig(t, func(_ *fake.Clientset, o *Options) {
		lossy.Client = o.Substrate
		o.Substrate = lossy
	})
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	jobs, services := kube.BatchV1().Jobs(workloadNamespace), kube.CoreV1().Services(workloadNamespace)
	if _, err := jobs.Create(g.ctx, issueJob("legion-208-db-x7k2p", "uid-208-db"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	service := issueService("legion-208-db-x7k2p", "uid-208-db", "legion-208-db-x7k2p", corev1.ServicePort{Port: 5432})
	if _, err := services.Create(g.ctx, service, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the tcp rule of the Service", func() ([]substrate.Rule, bool) {
		rules := tcpRulesOf(t, g, owner)
		return rules, len(rules) == 1
	})
	lossy.mu.Lock()
	lossy.loseReply = owner.Name
	lossy.mu.Unlock()
	if err := services.Delete(g.ctx, service.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the revoke that Agent Substrate took though its answer was lost", func() ([]substrate.Rule, bool) {
		rules := tcpRulesOf(t, g, owner)
		return rules, len(rules) == 0
	})
	lossy.mu.Lock()
	lossy.loseReply = ""
	lossy.mu.Unlock()
	if _, err := services.Create(g.ctx, service, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the tcp rule of the Service created again", func() ([]substrate.Rule, bool) {
		rules := tcpRulesOf(t, g, owner)
		return rules, len(rules) == 1
	}, testwait.Span(30*time.Second))
}

func TestAPolicyWriteThatWaitsForAnotherOfItsActorDelaysOtherActorsNoLongerThanItsBound(t *testing.T) {
	t.Parallel()
	g, kube := workloadRig(t, func(_ *fake.Clientset, o *Options) { o.WorkloadBound = 2 * time.Second })
	for _, issue := range []string{testIssue, otherIssue} {
		if _, err := g.r.Spawn(g.ctx, g.spec(issue, claim.RoleTester, 1)); err != nil {
			t.Fatal(err)
		}
	}
	first, second := g.owner(testIssue), g.owner(otherIssue)
	unlock, err := g.r.lockPolicy(g.ctx, first.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	jobs, services := kube.BatchV1().Jobs(workloadNamespace), kube.CoreV1().Services(workloadNamespace)
	for _, name := range []string{"legion-208-db-x7k2p", "legion-209-db-abcde", "legion-209-cache-q9w8e"} {
		if _, err := jobs.Create(g.ctx, issueJob(name, "uid-"+name), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"legion-208-db-x7k2p", "legion-209-db-abcde"} {
		if _, err := services.Create(g.ctx, issueService(name, "uid-"+name, name, corev1.ServicePort{Port: 5432}), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Until(t, "the tcp rule of the second actor", func() ([]substrate.Rule, bool) {
		rules := tcpRulesOf(t, g, second)
		return rules, len(rules) == 1
	})
	if _, err := services.Create(g.ctx, issueService("legion-209-cache-q9w8e", "uid-legion-209-cache-q9w8e", "legion-209-cache-q9w8e", corev1.ServicePort{Port: 6379}),
		metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the second actor's next tcp rule while the first actor's write waits", func() ([]substrate.Rule, bool) {
		rules := tcpRulesOf(t, g, second)
		return rules, len(rules) == 2
	}, testwait.Span(30*time.Second))
}

func TestAReplayedResumeWritesTheActorsRoleBinding(t *testing.T) {
	t.Parallel()
	g, kube := workloadRig(t)
	bindings := kube.RbacV1().RoleBindings(workloadNamespace)
	loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	g.rolesConnected(owner.UID)
	g.stopRole(loc)
	g.owners.setSleep(owner.UID, Sleep{Suspended: true, Transition: "suspend/earlier", Phase: SleepSuspending})
	if err := g.r.ReplayTransitions(g.ctx, time.Minute); err != nil {
		t.Fatalf("the replay of a recorded suspend = %v, want it finished", err)
	}
	if err := bindings.Delete(g.ctx, owner.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	g.owners.setSleep(owner.UID, Sleep{Transition: "resume/earlier", Phase: SleepResuming})
	if err := g.r.ReplayTransitions(g.ctx, time.Minute); err != nil {
		t.Fatalf("the replay of a recorded resume = %v, want it finished", err)
	}
	held, err := bindings.Get(g.ctx, owner.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the RoleBinding of the actor that the replay resumed: %v, want it written before the resume", err)
	}
	if want := []rbacv1.Subject{{Kind: "User", APIGroup: "rbac.authorization.k8s.io", Name: actorUserPrefix + owner.Name}}; !reflect.DeepEqual(held.Subjects, want) {
		t.Fatalf("the RoleBinding of the resumed actor names %+v, want %+v", held.Subjects, want)
	}
}

func roleDocBlocks(t *testing.T) []string {
	t.Helper()
	doc, err := os.ReadFile(roleDoc)
	if err != nil {
		t.Fatal(err)
	}
	var blocks []string
	for rest := string(doc); ; {
		var found, closed bool
		var block string
		if _, rest, found = strings.Cut(rest, "```sh\n"); !found {
			break
		}
		if block, rest, closed = strings.Cut(rest, "```\n"); !closed {
			t.Fatalf("%s holds a fenced sh block with no end", roleDoc)
		}
		blocks = append(blocks, block)
	}
	if len(blocks) < 2 {
		t.Fatalf("%s holds %d fenced sh blocks, want the kubeconfig block and the workload block", roleDoc, len(blocks))
	}
	return blocks
}

const fakeKubectl = `#!/usr/bin/env bash
set -eu
count=$(( $(cat "$KUBECTL_RECORD/count" 2>/dev/null || echo 0) + 1 ))
printf '%s' "$count" > "$KUBECTL_RECORD/count"
printf '%s\n' "$*" > "$KUBECTL_RECORD/call-$count"
case "$1" in
create)
  cat > "$KUBECTL_RECORD/manifest-$count"
  case "$*" in *jsonpath*) printf '%s %s' "$KUBECTL_NAME" "$KUBECTL_UID" ;; esac ;;
get)
  if [ "$count" -gt 3 ]; then printf 'pod/%s-abcde\n' "$KUBECTL_NAME"; fi ;;
wait) ;;
*) exit 64 ;;
esac
`

func TestTheRoleDocsWorkloadBlockStartsAJobAndAServiceThatGetATCPRule(t *testing.T) {
	t.Parallel()
	const name, uid = "legion-208-postgres-x7k2p", "6f3c1d2e-8a4b-4c5d-9e6f-7a8b9c0d1e2f"
	dir := t.TempDir()
	bin, record := filepath.Join(dir, "bin"), filepath.Join(dir, "record")
	for _, d := range []string{bin, record} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(fakeKubectl), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-eu", "-c", roleDocBlocks(t)[1])
	cmd.Env = append(workloadEnv(testWorkloads()), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"KUBECTL_RECORD="+record, "KUBECTL_NAME="+name, "KUBECTL_UID="+uid)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the doc's workload block: %v\n%s", err, out)
	}
	read := func(file string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(record, file))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if calls := read("count"); calls != "5" {
		t.Fatalf("the doc's workload block ran kubectl %s times, want 5: create the Job, create the Service, look for its pod twice as the first look finds none, wait for the pod", calls)
	}
	for _, file := range []string{"call-3", "call-4"} {
		if call := read(file); !strings.HasPrefix(call, "get pod ") || !strings.Contains(call, "-l batch.kubernetes.io/controller-uid="+uid+" ") {
			t.Errorf("the doc's kubectl %s is %q, want a look for the pods of Job %s", file, call, uid)
		}
	}
	if call := read("call-5"); !strings.HasPrefix(call, "wait ") || !strings.Contains(call, "-l batch.kubernetes.io/controller-uid="+uid+" ") {
		t.Errorf("the doc's fifth kubectl call is %q, want a wait for the pods of Job %s", call, uid)
	}
	decode := serializer.NewCodecFactory(scheme.Scheme, serializer.EnableStrict).UniversalDeserializer()
	object, _, err := decode.Decode([]byte(read("manifest-1")), nil, nil)
	if err != nil {
		t.Fatalf("the doc's Job: %v", err)
	}
	job, ok := object.(*batchv1.Job)
	if !ok {
		t.Fatalf("the doc's first manifest is a %T, want a Job", object)
	}
	if job.GenerateName != "<issue key in lower case>-postgres-" || job.Name != "" {
		t.Errorf("the doc's Job has name %q and generateName %q, want generateName only, from the issue key", job.Name, job.GenerateName)
	}
	if got := job.Spec.Template.Labels["builds.theorem.dev/reachable"]; got != "true" {
		t.Errorf("the doc's pod template has builds.theorem.dev/reachable %q, want \"true\": the egress gateway reaches only such pods", got)
	}
	requestsACPU := slices.ContainsFunc(job.Spec.Template.Spec.Containers, func(c corev1.Container) bool {
		cpu, set := c.Resources.Requests[corev1.ResourceCPU]
		return set && cpu.Cmp(resource.MustParse("1")) >= 0
	})
	if !requestsACPU {
		t.Error("no container of the doc's Job requests at least one CPU, which the Job admission of builds requires")
	}
	password := ""
	for _, container := range job.Spec.Template.Spec.Containers {
		for _, env := range container.Env {
			if env.Name == "POSTGRES_PASSWORD" {
				password = env.Value
			}
		}
	}
	if len(password) != 32 || strings.Trim(password, "0123456789abcdef") != "" {
		t.Errorf("the doc's Job has POSTGRES_PASSWORD %q, want 32 hexadecimal digits", password)
	}
	object, _, err = decode.Decode([]byte(read("manifest-2")), nil, nil)
	if err != nil {
		t.Fatalf("the doc's Service: %v", err)
	}
	service, ok := object.(*corev1.Service)
	if !ok {
		t.Fatalf("the doc's second manifest is a %T, want a Service", object)
	}
	wantOwners := []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: name, UID: uid}}
	wantSelector := map[string]string{"batch.kubernetes.io/controller-uid": uid, "batch.kubernetes.io/job-name": name}
	if service.Name != name || !reflect.DeepEqual(service.OwnerReferences, wantOwners) || !reflect.DeepEqual(service.Spec.Selector, wantSelector) {
		t.Errorf("the doc's Service is %q owned by %+v selecting %v, want %q owned by %+v selecting %v",
			service.Name, service.OwnerReferences, service.Spec.Selector, name, wantOwners, wantSelector)
	}

	job.Name, job.Namespace, job.UID = name, workloadNamespace, uid
	service.Namespace = workloadNamespace
	w, err := newWorkloads(testWorkloads(), fake.NewClientset(job, service), testProject, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	w.factory.Start(ctx.Done())
	defer func() {
		cancel()
		w.factory.Shutdown()
	}()
	if !cache.WaitForCacheSync(ctx.Done(), w.synced...) {
		t.Fatal("the Jobs and Services were not read")
	}
	rules, _, err := w.tcpRules(testIssue, maxRules)
	if err != nil {
		t.Fatal(err)
	}
	if want := []substrate.Rule{{Kind: substrate.RuleTCP, Hostnames: []string{name + ".builds.svc.cluster.local"}, Ports: []int32{5432}}}; !reflect.DeepEqual(rules, want) {
		t.Errorf("the daemon's tcp rules for the doc's Job and Service are %+v, want %+v", rules, want)
	}
}

func TestTheRoleDocsKubeconfigSendsThePlaceholderTokenToTheClusterItNames(t *testing.T) {
	t.Parallel()
	block := roleDocBlocks(t)[0]

	var mu sync.Mutex
	var sent []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		sent = append(sent, req.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","metadata":{},"items":[]}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	caFile := filepath.Join(dir, "egress-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := testWorkloads()
	cfg.CAFile = caFile
	if cfg.APIEndpoint.Port, err = strconv.Atoi(port); err != nil {
		t.Fatal(err)
	}
	cfg.APIEndpoint.Host = host
	cmd := exec.Command("bash", "-eu", "-c", block+"\nprintf '%s' \"$KUBECONFIG\"\n")
	cmd.Env = append(workloadEnv(cfg), "PATH="+os.Getenv("PATH"), "TMPDIR="+dir)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the doc's kubeconfig block under the role's variables: %v", err)
	}
	loaded, err := clientcmd.LoadFromFile(string(out))
	if err != nil {
		t.Fatalf("load the kubeconfig the doc wrote: %v", err)
	}
	selected := loaded.Contexts[loaded.CurrentContext]
	if selected == nil || loaded.Clusters[selected.Cluster] == nil || loaded.AuthInfos[selected.AuthInfo] == nil {
		t.Fatalf("the kubeconfig the doc wrote has no whole current context: %+v", loaded)
	}
	cluster, user := loaded.Clusters[selected.Cluster], loaded.AuthInfos[selected.AuthInfo]
	if cluster.Server != server.URL || cluster.CertificateAuthority != caFile || selected.Namespace != workloadNamespace {
		t.Errorf("the kubeconfig names server %q, CA %q and namespace %q, want %q, %q and %q",
			cluster.Server, cluster.CertificateAuthority, selected.Namespace, server.URL, caFile, workloadNamespace)
	}
	if user.Token == "" {
		t.Fatal("the kubeconfig the doc wrote names no token, so a request carries no Authorization header for the egress gateway to replace")
	}
	rc, err := clientcmd.NewDefaultClientConfig(*loaded, nil).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	client, err := kubernetes.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.CoreV1().Pods(selected.Namespace).List(t.Context(), metav1.ListOptions{}); err != nil {
		t.Fatalf("a request with the doc's kubeconfig: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"Bearer " + user.Token}; !slices.Equal(sent, want) {
		t.Fatalf("the request carried Authorization %q, want %q", sent, want)
	}
}
