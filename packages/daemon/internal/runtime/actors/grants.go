package actors

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	"github.com/sjawhar/legion/daemon/internal/config"
)

const grantLabel = "legion.dev/actor-grant"

// grant is one role of runtime.actors.workloads.grants in its cluster, with the client of that
// cluster.
type grant struct {
	cluster string
	client  kubernetes.Interface
	role    config.ActorGrantRole
}

// actorGrants keeps, for each grant, one binding whose subjects are the users of the project's
// live issue actors. One binding for each role, not one for each actor and role, keeps the count
// of cluster-wide bindings, which every request's authorization walks, at one for each role.
type actorGrants struct {
	prefix   string // legion-<project>-actors.
	atespace string
	grants   []grant

	op   sync.Mutex // one add, remove or sweep at a time
	mu   sync.Mutex
	held map[string][]string // grant key -> the subjects last read or written, sorted
}

func newActorGrants(clusters []config.ActorGrantCluster, clients map[string]kubernetes.Interface, project, atespace string) (*actorGrants, error) {
	g := &actorGrants{prefix: "legion-" + strings.ToLower(project) + "-actors.", atespace: atespace, held: map[string][]string{}}
	for _, c := range clusters {
		client := clients[c.Cluster]
		if client == nil {
			return nil, fmt.Errorf("actor runtime: runtime.actors.workloads.grants names cluster %s, and the daemon has no client of it", c.Cluster)
		}
		for _, role := range c.Roles {
			g.grants = append(g.grants, grant{cluster: c.Cluster, client: client, role: role})
		}
	}
	for cluster := range clients {
		if !slices.ContainsFunc(clusters, func(c config.ActorGrantCluster) bool { return c.Cluster == cluster }) {
			return nil, fmt.Errorf("actor runtime: the daemon has a client of cluster %s, which runtime.actors.workloads.grants does not name", cluster)
		}
	}
	return g, nil
}

// name is the binding's name: legion-<project>-actors.<kind>.<role>.
func (g *actorGrants) name(gr grant) string {
	return g.prefix + strings.ToLower(gr.role.Kind) + "." + gr.role.Name
}

func (g *actorGrants) key(gr grant) string {
	return gr.cluster + "/" + gr.role.Namespace + "/" + g.name(gr)
}

func (g *actorGrants) meta(gr grant) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: g.name(gr), Namespace: gr.role.Namespace, Labels: map[string]string{grantLabel: "true", bindingSpaceLabel: g.atespace}}
}

func (g *actorGrants) roleRef(gr grant) rbacv1.RoleRef {
	return rbacv1.RoleRef{APIGroup: rbacGroup, Kind: gr.role.Kind, Name: gr.role.Name}
}

// users returns the sorted User names of subjects, and whether every subject is a User: a binding
// with another subject is written again.
func users(subjects []rbacv1.Subject) ([]string, bool) {
	out := make([]string, 0, len(subjects))
	only := true
	for _, s := range subjects {
		if s.Kind != rbacv1.UserKind || s.APIGroup != rbacGroup || s.Namespace != "" {
			only = false
			continue
		}
		out = append(out, s.Name)
	}
	slices.Sort(out)
	return slices.Compact(out), only && len(out) == len(subjects)
}

func subjectsOf(names []string) []rbacv1.Subject {
	out := make([]rbacv1.Subject, 0, len(names))
	for _, n := range names {
		out = append(out, rbacv1.Subject{Kind: rbacv1.UserKind, APIGroup: rbacGroup, Name: n})
	}
	return out
}

// set makes the binding of gr hold exactly the users that change returns from those it holds: it
// creates the binding when it is missing and change returns a user, writes it again when its role
// differs, and otherwise updates its subjects, retrying on a conflict.
func (g *actorGrants) set(ctx context.Context, gr grant, change func(held []string) []string) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if gr.role.Namespace == "" {
			return g.setCluster(ctx, gr, change)
		}
		return g.setNamespaced(ctx, gr, change)
	})
	if err != nil {
		return fmt.Errorf("the binding %s of %s %s in cluster %s: %w", g.name(gr), gr.role.Kind, gr.role.Name, gr.cluster, err)
	}
	return nil
}

func (g *actorGrants) setNamespaced(ctx context.Context, gr grant, change func([]string) []string) error {
	bindings := gr.client.RbacV1().RoleBindings(gr.role.Namespace)
	held, err := bindings.Get(ctx, g.name(gr), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		want := change(nil)
		if len(want) == 0 {
			g.remember(gr, nil)
			return nil
		}
		_, err = bindings.Create(ctx, &rbacv1.RoleBinding{ObjectMeta: g.meta(gr), RoleRef: g.roleRef(gr), Subjects: subjectsOf(want)}, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			return apierrors.NewConflict(rbacv1.Resource("rolebindings"), g.name(gr), err)
		}
		if err == nil {
			g.remember(gr, want)
		}
		return err
	}
	if err != nil {
		return err
	}
	have, only := users(held.Subjects)
	want := change(have)
	if held.RoleRef != g.roleRef(gr) {
		// roleRef cannot change: delete the binding and write it again.
		uid := held.UID
		if err := bindings.Delete(ctx, held.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		return apierrors.NewConflict(rbacv1.Resource("rolebindings"), g.name(gr), errors.New("its role differed; written again"))
	}
	if only && slices.Equal(have, want) {
		g.remember(gr, want)
		return nil
	}
	held.Subjects = subjectsOf(want)
	if held.Labels == nil {
		held.Labels = map[string]string{}
	}
	held.Labels[grantLabel], held.Labels[bindingSpaceLabel] = "true", g.atespace
	if _, err := bindings.Update(ctx, held, metav1.UpdateOptions{}); err != nil {
		return err
	}
	g.remember(gr, want)
	return nil
}

func (g *actorGrants) setCluster(ctx context.Context, gr grant, change func([]string) []string) error {
	bindings := gr.client.RbacV1().ClusterRoleBindings()
	held, err := bindings.Get(ctx, g.name(gr), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		want := change(nil)
		if len(want) == 0 {
			g.remember(gr, nil)
			return nil
		}
		_, err = bindings.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: g.meta(gr), RoleRef: g.roleRef(gr), Subjects: subjectsOf(want)}, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			return apierrors.NewConflict(rbacv1.Resource("clusterrolebindings"), g.name(gr), err)
		}
		if err == nil {
			g.remember(gr, want)
		}
		return err
	}
	if err != nil {
		return err
	}
	have, only := users(held.Subjects)
	want := change(have)
	if held.RoleRef != g.roleRef(gr) {
		uid := held.UID
		if err := bindings.Delete(ctx, held.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		return apierrors.NewConflict(rbacv1.Resource("clusterrolebindings"), g.name(gr), errors.New("its role differed; written again"))
	}
	if only && slices.Equal(have, want) {
		g.remember(gr, want)
		return nil
	}
	held.Subjects = subjectsOf(want)
	if held.Labels == nil {
		held.Labels = map[string]string{}
	}
	held.Labels[grantLabel], held.Labels[bindingSpaceLabel] = "true", g.atespace
	if _, err := bindings.Update(ctx, held, metav1.UpdateOptions{}); err != nil {
		return err
	}
	g.remember(gr, want)
	return nil
}

func (g *actorGrants) remember(gr grant, subjects []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held[g.key(gr)] = slices.Clone(subjects)
}

func (g *actorGrants) holds(gr grant, user string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, found := slices.BinarySearch(g.held[g.key(gr)], user)
	return found
}

// add puts user into each grant's binding that does not hold it by the daemon's last read or
// write. The first error stops it; the next start or the sweep writes the rest.
func (g *actorGrants) add(ctx context.Context, user string) error {
	g.op.Lock()
	defer g.op.Unlock()
	for _, gr := range g.grants {
		if g.holds(gr, user) {
			continue
		}
		err := g.set(ctx, gr, func(held []string) []string {
			out := append(slices.Clone(held), user)
			slices.Sort(out)
			return slices.Compact(out)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// remove takes user out of each grant's binding; it tries every grant and returns the errors.
func (g *actorGrants) remove(ctx context.Context, user string) error {
	g.op.Lock()
	defer g.op.Unlock()
	var errs []error
	for _, gr := range g.grants {
		err := g.set(ctx, gr, func(held []string) []string {
			return slices.DeleteFunc(slices.Clone(held), func(s string) bool { return s == user })
		})
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// sweep sets each grant's binding to exactly the users that live reads, and deletes each binding
// of the daemon's prefix and labels, in a place a grant names, that no grant names any more. It
// reads live while it holds op, so an add or a remove that waits for it is not undone by it.
func (g *actorGrants) sweep(ctx context.Context, live func(context.Context) ([]string, error)) error {
	g.op.Lock()
	defer g.op.Unlock()
	read, err := live(ctx)
	if err != nil {
		return err
	}
	want := slices.Clone(read)
	slices.Sort(want)
	want = slices.Compact(want)
	var errs []error
	for _, gr := range g.grants {
		errs = append(errs, g.set(ctx, gr, func([]string) []string { return want }))
	}
	errs = append(errs, g.deleteUnnamed(ctx))
	return errors.Join(errs...)
}

func (g *actorGrants) deleteUnnamed(ctx context.Context) error {
	selector := labels.SelectorFromSet(labels.Set{grantLabel: "true", bindingSpaceLabel: g.atespace}).String()
	named := map[string]bool{}
	type place struct {
		cluster, namespace string
		client             kubernetes.Interface
	}
	var places []place
	seen := map[string]bool{}
	for _, gr := range g.grants {
		named[g.key(gr)] = true
		if k := gr.cluster + "/" + gr.role.Namespace; !seen[k] {
			seen[k] = true
			places = append(places, place{gr.cluster, gr.role.Namespace, gr.client})
		}
	}
	var errs []error
	for _, p := range places {
		if p.namespace == "" {
			list, err := p.client.RbacV1().ClusterRoleBindings().List(ctx, metav1.ListOptions{LabelSelector: selector})
			if err != nil {
				errs = append(errs, fmt.Errorf("list the actors' ClusterRoleBindings in cluster %s: %w", p.cluster, err))
				continue
			}
			for _, b := range list.Items {
				if strings.HasPrefix(b.Name, g.prefix) && !named[p.cluster+"//"+b.Name] {
					uid := b.UID
					if err := p.client.RbacV1().ClusterRoleBindings().Delete(ctx, b.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
						errs = append(errs, err)
					}
				}
			}
			continue
		}
		list, err := p.client.RbacV1().RoleBindings(p.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			errs = append(errs, fmt.Errorf("list the actors' RoleBindings of %s in cluster %s: %w", p.namespace, p.cluster, err))
			continue
		}
		for _, b := range list.Items {
			if strings.HasPrefix(b.Name, g.prefix) && !named[p.cluster+"/"+p.namespace+"/"+b.Name] {
				uid := b.UID
				if err := p.client.RbacV1().RoleBindings(p.namespace).Delete(ctx, b.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// sweepGrants sets each grant's binding to the users of the project's live issue actors.
func (r *Runtime) sweepGrants(ctx context.Context) {
	if r.grants == nil {
		return
	}
	err := r.grants.sweep(ctx, func(ctx context.Context) ([]string, error) {
		owners, err := r.owners.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the owner records: %w", err)
		}
		var live []string
		for _, owner := range owners {
			if owner.Kind == OwnerIssue {
				live = append(live, r.workloads.cfg.ActorUser(owner.Atespace, owner.Name))
			}
		}
		return live, nil
	})
	if err != nil && ctx.Err() == nil {
		r.log.Warn("actor runtime: the sweep of the actors' grants of their project's roles", "error", err)
	}
}
