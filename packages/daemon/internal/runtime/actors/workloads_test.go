package actors

import (
	"context"
	"encoding/pem"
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
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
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

func workloadRig(t *testing.T, opts ...func(*Options)) (*rig, *fake.Clientset) {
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
	g := newRig(t, append([]func(*Options){func(o *Options) {
		o.Actors.Workloads = testWorkloads()
		o.Workloads = kube
	}}, opts...)...)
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

	held.Subjects = []rbacv1.Subject{{Kind: "User", APIGroup: "rbac.authorization.k8s.io", Name: actorUserPrefix + "legion-209-abcdefgh"}}
	if _, err := kube.RbacV1().RoleBindings(workloadNamespace).Update(g.ctx, &held, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := g.r.bindActor(g.ctx, owner); err != nil {
		t.Fatalf("the next write of the actor's RoleBinding: %v", err)
	}
	only("after another subject was written into it")

	controller := Owner{Atespace: owner.Atespace, Name: "legion-controller-abcdefgh", UID: "controller-uid", Kind: OwnerController, Key: testProject}
	if err := g.r.bindActor(g.ctx, controller); err != nil {
		t.Fatal(err)
	}
	only("after a write for the controller's actor")

	start := testwait.Until(t, "the launcher start of "+string(spec.Claim), func() (shimwire.LauncherStart, bool) {
		return g.launcherStart(spec.Claim, spec.Generation)
	})
	for _, pair := range workloadEnv(testWorkloads()) {
		name, value, _ := strings.Cut(pair, "=")
		if got := shimwire.EnvValue(start.Env, name); got != value {
			t.Errorf("the role's %s = %q, want %q", name, got, value)
		}
	}
}

func TestAnActorsDeleteDeletesItsRoleBindingAndTheSweepDeletesOnlyOrphans(t *testing.T) {
	t.Parallel()
	g, kube := workloadRig(t)
	bindings := kube.RbacV1().RoleBindings(workloadNamespace)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	g.rolesConnected(owner.UID)
	if _, err := bindings.Get(g.ctx, owner.Name, metav1.GetOptions{}); err != nil {
		t.Fatalf("the RoleBinding of the started actor: %v", err)
	}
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

func issueService(name, jobUID string, ports ...corev1.ServicePort) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: workloadNamespace},
		Spec:       corev1.ServiceSpec{Selector: map[string]string{"batch.kubernetes.io/controller-uid": jobUID}, Ports: ports},
	}
}

func tcpRulesOf(t *testing.T, g *rig, owner Owner) []substrate.Rule {
	t.Helper()
	rules, _, err := g.client.EgressPolicy(g.ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID})
	if err != nil {
		t.Fatal(err)
	}
	base, err := egressRules(g.actors)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) < len(base) || !reflect.DeepEqual(rules[:len(base)], base) {
		t.Fatalf("the actor's egress policy is %+v, want it to start with the rules of every actor %+v", rules, base)
	}
	return rules[len(base):]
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
	outside := issueService("legion-208-out-bbbbb", "uid-208-db", corev1.ServicePort{Port: 443})
	outside.Spec.Type, outside.Spec.ExternalName = corev1.ServiceTypeExternalName, "example.com"
	for _, service := range []*corev1.Service{
		issueService("legion-208-cache-q9w8e", "uid-209-db", corev1.ServicePort{Port: 6379}),
		issueService("legion-208-ghost-aaaaa", "uid-of-no-job", corev1.ServicePort{Port: 7000}),
		outside,
		issueService("legion-208-db-x7k2p", "uid-208-db",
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
		t.Fatalf("the tcp rules are %+v, want only %+v: no rule for a Service that selects another issue's Job or no Job, or that names an outside host", got, want)
	}

	broker := substrate.Rule{Kind: substrate.RuleTCP, Hostnames: []string{"legion-208-broker-zzzzz.builds.svc.cluster.local"}, Ports: []int32{4222}}
	if _, err := services.Create(g.ctx, issueService("legion-208-broker-zzzzz", "uid-208-db", corev1.ServicePort{Port: 4222}), metav1.CreateOptions{}); err != nil {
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
	if _, err := kube.CoreV1().Services(workloadNamespace).Create(g.ctx, issueService("legion-208-db-x7k2p", "uid-208-db", corev1.ServicePort{Port: 5432}), metav1.CreateOptions{}); err != nil {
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

func TestTheRoleDocsKubeconfigSendsThePlaceholderTokenToTheClusterItNames(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile(roleDoc)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(doc), "```sh\n")
	block, _, closed := strings.Cut(rest, "```\n")
	if !found || !closed {
		t.Fatalf("%s holds no fenced sh block", roleDoc)
	}
	for _, named := range []string{"batch.kubernetes.io/controller-uid: $uid", "generateName: <issue key in lower case>-", "$LEGION_WORKLOAD_SERVICE_DOMAIN", "kubectl delete job"} {
		if !strings.Contains(string(doc), named) {
			t.Errorf("%s does not name %q", roleDoc, named)
		}
	}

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
