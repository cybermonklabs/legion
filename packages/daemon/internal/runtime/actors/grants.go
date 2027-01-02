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
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	"github.com/sjawhar/legion/daemon/internal/config"
)

// grant is one role of runtime.actors.workloads.grants in its cluster, with the client of that
// cluster.
type grant struct {
	cluster string
	client  kubernetes.Interface
	role    config.ActorGrantRole
}

// actorGrants keeps the subjects of one binding for each grant: the users of the project's live
// issue actors. One binding for each role, not one for each actor and role, keeps the count of
// cluster-wide bindings, which every request's authorization walks, at one for each role. The
// deployment declares each binding, and the daemon may only read and update it.
type actorGrants struct {
	prefix string // legion-<project>-actors.
	grants []grant

	op   sync.Mutex // one add, remove or sweep at a time
	mu   sync.Mutex
	held map[string][]string // grant key -> the subjects last read or written, sorted
}

func newActorGrants(clusters []config.ActorGrantCluster, clients map[string]kubernetes.Interface, project string) (*actorGrants, error) {
	g := &actorGrants{prefix: "legion-" + strings.ToLower(project) + "-actors.", held: map[string][]string{}}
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

func (g *actorGrants) name(gr grant) string {
	return g.prefix + strings.ToLower(gr.role.Kind) + "." + gr.role.Name
}

func (g *actorGrants) key(gr grant) string {
	return gr.cluster + "/" + gr.role.Namespace + "/" + g.name(gr)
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

// declared is a binding as read, with the update of its subjects at the resourceVersion read.
type declared struct {
	roleRef  rbacv1.RoleRef
	subjects []rbacv1.Subject
	update   func(context.Context, []rbacv1.Subject) error
}

func (g *actorGrants) read(ctx context.Context, gr grant) (declared, error) {
	if gr.role.Namespace == "" {
		bindings := gr.client.RbacV1().ClusterRoleBindings()
		b, err := bindings.Get(ctx, g.name(gr), metav1.GetOptions{})
		if err != nil {
			return declared{}, err
		}
		return declared{b.RoleRef, b.Subjects, func(ctx context.Context, subjects []rbacv1.Subject) error {
			b.Subjects = subjects
			_, err := bindings.Update(ctx, b, metav1.UpdateOptions{})
			return err
		}}, nil
	}
	bindings := gr.client.RbacV1().RoleBindings(gr.role.Namespace)
	b, err := bindings.Get(ctx, g.name(gr), metav1.GetOptions{})
	if err != nil {
		return declared{}, err
	}
	return declared{b.RoleRef, b.Subjects, func(ctx context.Context, subjects []rbacv1.Subject) error {
		b.Subjects = subjects
		_, err := bindings.Update(ctx, b, metav1.UpdateOptions{})
		return err
	}}, nil
}

// set writes into the binding of gr the users that change returns from those it holds. A conflict
// reads the binding, and calls change, again.
func (g *actorGrants) set(ctx context.Context, gr grant, change func(held []string) ([]string, error)) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		b, err := g.read(ctx, gr)
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("the deployment declares no such binding: %w", err)
		}
		if err != nil {
			return err
		}
		if b.roleRef != g.roleRef(gr) {
			return fmt.Errorf("it is declared with %s %s, not the grant's role; the daemon leaves it as it is", b.roleRef.Kind, b.roleRef.Name)
		}
		have, only := users(b.subjects)
		want, err := change(have)
		if err != nil {
			return err
		}
		if !only || !slices.Equal(have, want) {
			if err := b.update(ctx, subjectsOf(want)); err != nil {
				return err
			}
		}
		g.remember(gr, want)
		return nil
	})
	if err != nil {
		return fmt.Errorf("the binding %s of %s %s in cluster %s: %w", g.name(gr), gr.role.Kind, gr.role.Name, gr.cluster, err)
	}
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
		err := g.set(ctx, gr, func(held []string) ([]string, error) {
			out := append(slices.Clone(held), user)
			slices.Sort(out)
			return slices.Compact(out), nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (g *actorGrants) remove(ctx context.Context, user string) error {
	g.op.Lock()
	defer g.op.Unlock()
	var errs []error
	for _, gr := range g.grants {
		errs = append(errs, g.set(ctx, gr, func(held []string) ([]string, error) {
			return slices.DeleteFunc(slices.Clone(held), func(s string) bool { return s == user }), nil
		}))
	}
	return errors.Join(errs...)
}

// sweep sets each grant's binding to the users that live returns. A binding that differs from the
// first read of live makes it read live again after that binding's read: another daemon process,
// as in a rollout, may have started or ended an actor in between, and the update at that read's
// resourceVersion keeps its write.
func (g *actorGrants) sweep(ctx context.Context, live func(context.Context) ([]string, error)) error {
	g.op.Lock()
	defer g.op.Unlock()
	read := func() ([]string, error) {
		got, err := live(ctx)
		if err != nil {
			return nil, err
		}
		got = slices.Clone(got)
		slices.Sort(got)
		return slices.Compact(got), nil
	}
	first, err := read()
	if err != nil {
		return err
	}
	var errs []error
	for _, gr := range g.grants {
		errs = append(errs, g.set(ctx, gr, func(held []string) ([]string, error) {
			if slices.Equal(held, first) {
				return held, nil
			}
			return read()
		}))
	}
	return errors.Join(errs...)
}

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
			// A record marked for delete is out: its delete takes the actor out, and the
			// sweep must not put it back before the record closes.
			if owner.Kind == OwnerIssue && owner.UID != "" && !owner.Deleting() {
				live = append(live, r.workloads.cfg.ActorUser(owner.Atespace, owner.Name))
			}
		}
		return live, nil
	})
	if err != nil && ctx.Err() == nil {
		r.log.Warn("actor runtime: the sweep of the actors' grants of their project's roles", "error", err)
	}
}
