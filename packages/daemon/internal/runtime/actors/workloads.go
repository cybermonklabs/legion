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
	jobNameKey        = "batch.kubernetes.io/job-name"
	rbacGroup         = "rbac.authorization.k8s.io"
	workloadPeriod    = 5 * time.Minute
	workloadBound     = time.Minute
	maxRulePorts      = 16
)

type workloads struct {
	cfg      *config.ActorWorkloads
	client   kubernetes.Interface
	factory  informers.SharedInformerFactory
	synced   []cache.InformerSynced
	jobs     batchlisters.JobLister
	services corelisters.ServiceLister
	changed  chan struct{}
	bound    time.Duration

	mu      sync.Mutex
	written map[string][]substrate.Rule
}

func newWorkloads(cfg *config.ActorWorkloads, client kubernetes.Interface, project string, bound time.Duration) (*workloads, error) {
	factory := informers.NewSharedInformerFactoryWithOptions(client, 0, informers.WithNamespace(cfg.Namespace))
	jobs, services := factory.Batch().V1().Jobs(), factory.Core().V1().Services()
	w := &workloads{
		cfg: cfg, client: client, factory: factory,
		synced: []cache.InformerSynced{jobs.Informer().HasSynced, services.Informer().HasSynced},
		jobs:   jobs.Lister(), services: services.Lister(),
		changed: make(chan struct{}, 1), bound: bound, written: map[string][]substrate.Rule{},
	}
	if w.bound <= 0 {
		w.bound = workloadBound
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
	replaced := func(old, updated any) {
		before, err := meta.Accessor(old)
		after, err2 := meta.Accessor(updated)
		if err != nil || err2 != nil || before.GetUID() != after.GetUID() {
			touch(updated)
		}
	}
	if _, err := jobs.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{AddFunc: touch, DeleteFunc: touch, UpdateFunc: replaced}); err != nil {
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

func (w *workloads) labelled(held *rbacv1.RoleBinding, atespace string) bool {
	return held.Labels[bindingLabel] == "true" && held.Labels[bindingSpaceLabel] == atespace
}

func (w *workloads) owns(held *rbacv1.RoleBinding, atespace string) bool {
	return w.labelled(held, atespace) && reflect.DeepEqual(held.Subjects, w.binding(atespace, held.Name).Subjects)
}

func (w *workloads) tcpRules(issue string, room int) (rules []substrate.Rule, left []string, err error) {
	prefix := strings.ToLower(issue) + "-"
	jobs, err := w.jobs.List(labels.Everything())
	if err != nil {
		return nil, nil, err
	}
	issueJobs := map[types.UID]string{}
	for _, job := range jobs {
		if strings.HasPrefix(job.Name, prefix) && job.UID != "" {
			issueJobs[job.UID] = job.Name
		}
	}
	services, err := w.services.List(labels.Everything())
	if err != nil {
		return nil, nil, err
	}
	var granted [][]substrate.Rule
	for _, service := range services {
		ports := tcpPorts(service)
		job, ok := issueJobs[types.UID(service.Spec.Selector[jobUIDKey])]
		if !ok || !strings.HasPrefix(service.Name, prefix) || service.Spec.Selector[jobNameKey] != job || len(ports) == 0 || !resolvesInCluster(service) {
			continue
		}
		var group []substrate.Rule
		for chunk := range slices.Chunk(ports, maxRulePorts) {
			group = append(group, substrate.Rule{Kind: substrate.RuleTCP, Hostnames: []string{w.cfg.ServiceHost(service.Name)}, Ports: chunk})
		}
		granted = append(granted, group)
	}
	slices.SortFunc(granted, func(a, b []substrate.Rule) int { return strings.Compare(a[0].Hostnames[0], b[0].Hostnames[0]) })
	for _, group := range granted {
		if len(rules)+len(group) > room {
			left = append(left, group[0].Hostnames[0])
			continue
		}
		rules = append(rules, group...)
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
	if owner.Kind == OwnerIssue && r.workloads != nil && !cache.WaitForCacheSync(ctx.Done(), r.workloads.synced...) {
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
	err = r.substrate.PutEgressPolicy(ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}, rules)
	if r.workloads != nil {
		r.workloads.mu.Lock()
		if err != nil {
			delete(r.workloads.written, owner.Name)
		} else {
			r.workloads.written[owner.Name] = rules
		}
		r.workloads.mu.Unlock()
	}
	return err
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
	if !r.workloads.labelled(held, owner.Atespace) {
		return fmt.Errorf("the RoleBinding %s/%s is not the daemon's: it lacks the labels %s=true and %s=%s, so the daemon leaves it and writes none for the actor",
			held.Namespace, held.Name, bindingLabel, bindingSpaceLabel, owner.Atespace)
	}
	if r.workloads.owns(held, owner.Atespace) && reflect.DeepEqual(held.RoleRef, want.RoleRef) {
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
	bindings := r.workloads.client.RbacV1().RoleBindings(r.workloads.cfg.Namespace)
	held, err := bindings.Get(ctx, owner.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the RoleBinding of actor %s: %w", owner.Name, err)
	}
	if !r.workloads.owns(held, owner.Atespace) {
		r.log.Warn("actor runtime: the RoleBinding named for a deleted actor is not the daemon's grant to it, so the daemon leaves it",
			"actor", owner.Name, "labels", held.Labels, "role", held.RoleRef.Name, "subjects", held.Subjects)
		return nil
	}
	err = bindings.Delete(ctx, owner.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &held.UID}})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete the RoleBinding of actor %s: %w", owner.Name, err)
	}
	return nil
}

// RunWorkloads watches the Jobs and Services of runtime.actors.workloads.namespace until ctx ends.
// When a Job or Service of an issue changes, it writes the egress policy of each live issue actor
// whose tcp rules changed, each write on its own and bounded: for each Service of the issue whose
// selector names the UID and the name of a Job of the issue, tcp rules of at most 16 ports each. At
// its start and every five minutes it also writes each changed policy, deletes each of the daemon's
// RoleBindings whose actor has no live owner record or is being deleted, and writes the RoleBinding
// of each live issue actor that has none. It returns at once when the block is not set.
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
			bounded, cancel := context.WithTimeout(ctx, w.bound)
			r.sweepBindings(bounded)
			cancel()
			bounded, cancel = context.WithTimeout(ctx, w.bound)
			r.sweepGrants(bounded)
			cancel()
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
	var writes sync.WaitGroup
	for _, owner := range owners {
		if owner.Kind != OwnerIssue || owner.UID == "" || owner.Deleting() {
			continue
		}
		writes.Go(func() {
			bounded, cancel := context.WithTimeout(ctx, r.workloads.bound)
			defer cancel()
			err := r.writePolicy(bounded, owner, true)
			if err != nil && !errors.Is(err, substrate.ErrGone) && !errors.Is(err, substrate.ErrChanged) && ctx.Err() == nil {
				r.log.Warn("actor runtime: write the egress policy of an issue actor after its workloads changed",
					"issue", owner.Key, "actor", owner.Name, "error", err)
			}
		})
	}
	writes.Wait()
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
	live := map[string]Owner{}
	for _, owner := range owners {
		if owner.Kind == OwnerIssue && !owner.Deleting() {
			live[owner.Name] = owner
		}
	}
	listed := map[string]bool{}
	for _, held := range list.Items {
		listed[held.Name] = true
		if _, ok := live[held.Name]; ok || !w.owns(&held, r.atespace) {
			continue
		}
		err := bindings.Delete(ctx, held.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &held.UID}})
		if err != nil && !apierrors.IsNotFound(err) {
			r.log.Warn("actor runtime: delete the RoleBinding of an actor with no live owner record", "binding", held.Name, "error", err)
			continue
		}
		r.log.Info("actor runtime: deleted the RoleBinding of an actor with no live owner record", "binding", held.Name)
	}
	for name, owner := range live {
		if owner.UID != "" && !listed[name] {
			r.restoreBinding(ctx, owner)
		}
	}
}

func (r *Runtime) restoreBinding(ctx context.Context, owner Owner) {
	unlock, ok := r.tryLock(owner.Key)
	if !ok {
		return
	}
	defer unlock()
	current, ok, err := r.owners.Live(ctx, owner.Kind, owner.Key)
	if err != nil || !ok || current.Name != owner.Name || current.Deleting() {
		return
	}
	bounded, cancel := context.WithTimeout(ctx, r.workloads.bound)
	defer cancel()
	if err := r.bindActor(bounded, current); err != nil {
		r.log.Warn("actor runtime: write the missing RoleBinding of a live issue actor", "issue", owner.Key, "actor", owner.Name, "error", err)
		return
	}
	r.log.Info("actor runtime: wrote the missing RoleBinding of a live issue actor", "issue", owner.Key, "actor", owner.Name)
}
