package actors

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	batchlisters "k8s.io/client-go/listers/batch/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

const (
	bindingLabel      = "legion.dev/actor-binding"
	bindingSpaceLabel = "legion.dev/atespace"
	jobUIDKey         = "batch.kubernetes.io/controller-uid"
	rbacGroup         = "rbac.authorization.k8s.io"
	workloadPeriod    = 5 * time.Minute
)

type workloads struct {
	cfg      *config.ActorWorkloads
	client   kubernetes.Interface
	factory  informers.SharedInformerFactory
	synced   []cache.InformerSynced
	jobs     batchlisters.JobLister
	services corelisters.ServiceLister
	changed  chan struct{}

	mu      sync.Mutex
	written map[string][]substrate.Rule
}

func newWorkloads(cfg *config.ActorWorkloads, client kubernetes.Interface, project string) (*workloads, error) {
	factory := informers.NewSharedInformerFactoryWithOptions(client, 0, informers.WithNamespace(cfg.Namespace))
	jobs, services := factory.Batch().V1().Jobs(), factory.Core().V1().Services()
	w := &workloads{
		cfg: cfg, client: client, factory: factory,
		synced: []cache.InformerSynced{jobs.Informer().HasSynced, services.Informer().HasSynced},
		jobs:   jobs.Lister(), services: services.Lister(),
		changed: make(chan struct{}, 1), written: map[string][]substrate.Rule{},
	}
	prefix := strings.ToLower(project) + "-"
	touch := func(obj any) {
		if tombstone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
			obj = tombstone.Obj
		}
		if object, err := meta.Accessor(obj); err == nil && strings.HasPrefix(object.GetName(), prefix) {
			select {
			case w.changed <- struct{}{}:
			default:
			}
		}
	}
	if _, err := jobs.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{AddFunc: touch, DeleteFunc: touch}); err != nil {
		return nil, fmt.Errorf("actor runtime: watch the Jobs of %s: %w", cfg.Namespace, err)
	}
	if _, err := services.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: touch, DeleteFunc: touch, UpdateFunc: func(_, updated any) { touch(updated) },
	}); err != nil {
		return nil, fmt.Errorf("actor runtime: watch the Services of %s: %w", cfg.Namespace, err)
	}
	return w, nil
}

func (w *workloads) binding(atespace, name string) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: w.cfg.Namespace, Labels: map[string]string{bindingLabel: "true", bindingSpaceLabel: atespace}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacGroup, Kind: "Role", Name: w.cfg.Role},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.UserKind, APIGroup: rbacGroup, Name: w.cfg.ActorUser(atespace, name)}},
	}
}

func (w *workloads) tcpRules(issue string, room int) (rules []substrate.Rule, left []string, err error) {
	prefix := strings.ToLower(issue) + "-"
	jobs, err := w.jobs.List(labels.Everything())
	if err != nil {
		return nil, nil, err
	}
	issueJobs := map[types.UID]bool{}
	for _, job := range jobs {
		if strings.HasPrefix(job.Name, prefix) && job.UID != "" {
			issueJobs[job.UID] = true
		}
	}
	services, err := w.services.List(labels.Everything())
	if err != nil {
		return nil, nil, err
	}
	for _, service := range services {
		ports := tcpPorts(service)
		if !strings.HasPrefix(service.Name, prefix) || !issueJobs[types.UID(service.Spec.Selector[jobUIDKey])] || len(ports) == 0 || !resolvesInCluster(service) {
			continue
		}
		rules = append(rules, substrate.Rule{Kind: substrate.RuleTCP, Hostnames: []string{w.cfg.ServiceHost(service.Name)}, Ports: ports})
	}
	slices.SortFunc(rules, func(a, b substrate.Rule) int { return strings.Compare(a.Hostnames[0], b.Hostnames[0]) })
	if room = max(room, 0); len(rules) > room {
		for _, rule := range rules[room:] {
			left = append(left, rule.Hostnames[0])
		}
		rules = rules[:room]
	}
	return rules, left, nil
}

func tcpPorts(service *corev1.Service) []int32 {
	var ports []int32
	for _, port := range service.Spec.Ports {
		if port.Protocol == "" || port.Protocol == corev1.ProtocolTCP {
			ports = append(ports, port.Port)
		}
	}
	slices.Sort(ports)
	return slices.Compact(ports)
}

func resolvesInCluster(service *corev1.Service) bool {
	return service.Spec.Type == "" || service.Spec.Type == corev1.ServiceTypeClusterIP
}

func workloadEnv(cfg *config.ActorWorkloads) []string {
	return []string{
		"LEGION_WORKLOAD_SERVER=" + cfg.APIEndpoint.Origin(),
		"LEGION_WORKLOAD_CA_FILE=" + cfg.CAFile,
		"LEGION_WORKLOAD_NAMESPACE=" + cfg.Namespace,
		"LEGION_WORKLOAD_SERVICE_DOMAIN=" + cfg.ServiceDomain(),
	}
}

func (r *Runtime) roleEnv(kind OwnerKind) []string {
	if kind != OwnerIssue || r.workloads == nil {
		return slices.Clone(r.start.Operator)
	}
	return slices.Concat(r.start.Operator, workloadEnv(r.workloads.cfg))
}

func (r *Runtime) rulesOf(owner Owner) ([]substrate.Rule, error) {
	rules := slices.Clone(r.rules)
	if owner.Kind != OwnerIssue || r.workloads == nil {
		return rules, nil
	}
	tcp, left, err := r.workloads.tcpRules(owner.Key, maxRules-len(rules))
	if err != nil {
		return nil, fmt.Errorf("read the workloads of %s: %w", owner.Key, err)
	}
	if len(left) > 0 {
		r.log.Warn("actor runtime: the Services of an issue are over Agent Substrate's rule limit, so these get no tcp rule",
			"issue", owner.Key, "actor", owner.Name, "services", left)
	}
	return append(rules, tcp...), nil
}

func (r *Runtime) writePolicy(ctx context.Context, owner Owner, onlyChanged bool) error {
	defer r.lock("policy " + owner.Name)()
	if r.workloads != nil && !cache.WaitForCacheSync(ctx.Done(), r.workloads.synced...) {
		return fmt.Errorf("the Jobs and Services of %s are not read yet: %w", r.workloads.cfg.Namespace, context.Cause(ctx))
	}
	rules, err := r.rulesOf(owner)
	if err != nil {
		return err
	}
	if r.workloads != nil && onlyChanged {
		r.workloads.mu.Lock()
		last, ok := r.workloads.written[owner.Name]
		r.workloads.mu.Unlock()
		if ok && reflect.DeepEqual(last, rules) {
			return nil
		}
	}
	if err := r.substrate.PutEgressPolicy(ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}, rules); err != nil {
		return err
	}
	if r.workloads != nil {
		r.workloads.mu.Lock()
		r.workloads.written[owner.Name] = rules
		r.workloads.mu.Unlock()
	}
	return nil
}

func (r *Runtime) bindActor(ctx context.Context, owner Owner) error {
	if owner.Kind != OwnerIssue || r.workloads == nil {
		return nil
	}
	if r.grants != nil {
		if err := r.grants.add(ctx, r.workloads.cfg.ActorUser(owner.Atespace, owner.Name)); err != nil {
			return fmt.Errorf("grant actor %s its project's roles: %w", owner.Name, err)
		}
	}
	want := r.workloads.binding(owner.Atespace, owner.Name)
	bindings := r.workloads.client.RbacV1().RoleBindings(want.Namespace)
	_, err := bindings.Create(ctx, want, metav1.CreateOptions{})
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	held, err := bindings.Get(ctx, want.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if reflect.DeepEqual(held.RoleRef, want.RoleRef) && reflect.DeepEqual(held.Subjects, want.Subjects) {
		return nil
	}
	r.log.Warn("actor runtime: an actor's RoleBinding grants another Role or subject; the daemon writes it again",
		"actor", owner.Name, "role", held.RoleRef.Name, "subjects", held.Subjects)
	err = bindings.Delete(ctx, want.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &held.UID}})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	_, err = bindings.Create(ctx, want, metav1.CreateOptions{})
	return err
}

func (r *Runtime) unbindActor(ctx context.Context, owner Owner) error {
	if owner.Kind != OwnerIssue || r.workloads == nil {
		return nil
	}
	if r.grants != nil {
		if err := r.grants.remove(ctx, r.workloads.cfg.ActorUser(owner.Atespace, owner.Name)); err != nil {
			return fmt.Errorf("take actor %s out of its project's roles: %w", owner.Name, err)
		}
	}
	r.workloads.mu.Lock()
	delete(r.workloads.written, owner.Name)
	r.workloads.mu.Unlock()
	err := r.workloads.client.RbacV1().RoleBindings(r.workloads.cfg.Namespace).Delete(ctx, owner.Name, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete the RoleBinding of actor %s: %w", owner.Name, err)
	}
	return nil
}

// RunWorkloads watches the Jobs and Services of runtime.actors.workloads.namespace until ctx ends.
// When a Job or Service of an issue changes, it writes the egress policy of each live issue actor
// whose tcp rules changed: one rule for each Service of the issue whose selector names the UID of
// a Job of the issue. At its start and every five minutes it also writes each changed policy, and
// deletes each of the daemon's RoleBindings whose actor has no live owner record. It returns at
// once when the block is not set.
func (r *Runtime) RunWorkloads(ctx context.Context) error {
	w := r.workloads
	if w == nil {
		return nil
	}
	w.factory.Start(ctx.Done())
	defer w.factory.Shutdown()
	if !cache.WaitForCacheSync(ctx.Done(), w.synced...) {
		return context.Cause(ctx)
	}
	period := time.NewTicker(workloadPeriod)
	defer period.Stop()
	sweep := true
	for {
		if sweep {
			r.sweepBindings(ctx)
			r.sweepGrants(ctx)
		}
		r.refreshPolicies(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-w.changed:
			sweep = false
		case <-period.C:
			sweep = true
		}
	}
}

func (r *Runtime) refreshPolicies(ctx context.Context) {
	owners, err := r.owners.List(ctx)
	if err != nil {
		r.log.Warn("actor runtime: read the owner records for the tcp rules of their workloads", "error", err)
		return
	}
	for _, owner := range owners {
		if owner.Kind != OwnerIssue || owner.UID == "" || owner.Deleting() {
			continue
		}
		err := r.writePolicy(ctx, owner, true)
		if err != nil && !errors.Is(err, substrate.ErrGone) && !errors.Is(err, substrate.ErrChanged) && ctx.Err() == nil {
			r.log.Warn("actor runtime: write the egress policy of an issue actor after its workloads changed",
				"issue", owner.Key, "actor", owner.Name, "error", err)
		}
	}
}

func (r *Runtime) sweepBindings(ctx context.Context) {
	w := r.workloads
	selector := labels.SelectorFromSet(labels.Set{bindingLabel: "true", bindingSpaceLabel: r.atespace}).String()
	bindings := w.client.RbacV1().RoleBindings(w.cfg.Namespace)
	list, err := bindings.List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		r.log.Warn("actor runtime: list the actor RoleBindings", "namespace", w.cfg.Namespace, "error", err)
		return
	}
	owners, err := r.owners.List(ctx)
	if err != nil {
		r.log.Warn("actor runtime: read the owner records for the sweep of actor RoleBindings", "error", err)
		return
	}
	live := map[string]bool{}
	for _, owner := range owners {
		if owner.Kind == OwnerIssue {
			live[owner.Name] = true
		}
	}
	for _, held := range list.Items {
		own := len(held.Subjects) == 1 && held.Subjects[0].Kind == rbacv1.UserKind && held.Subjects[0].Name == w.cfg.ActorUser(r.atespace, held.Name)
		if live[held.Name] || !own {
			continue
		}
		err := bindings.Delete(ctx, held.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &held.UID}})
		if err != nil && !apierrors.IsNotFound(err) {
			r.log.Warn("actor runtime: delete the RoleBinding of an actor with no live owner record", "binding", held.Name, "error", err)
			continue
		}
		r.log.Info("actor runtime: deleted the RoleBinding of an actor with no live owner record", "binding", held.Name)
	}
}
