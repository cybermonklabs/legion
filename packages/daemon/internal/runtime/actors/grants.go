package actors

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	"github.com/sjawhar/legion/daemon/internal/config"
)

const (
	grantLabel = "legion.dev/actor-grant"
	// revokesAnnotation counts the revokes written to a binding.
	revokesAnnotation = "legion.dev/actor-grant-revokes"
	grantWriters      = 8
)

var errNotLive = errors.New("the actor's owner record is closed, or marked for delete")

type grant struct {
	cluster string
	client  kubernetes.Interface
	role    config.ActorGrantRole
}

// actorGrants keeps the subjects of one binding for each grant: the users of the project's live
// issue actors, whose records are open and not marked for delete. One binding for each role, not
// one for each actor and role, keeps the count of cluster-wide bindings, which every request's
// authorization walks, at one for each role. The deployment declares each binding, and the daemon
// only reads and updates it.
type actorGrants struct {
	prefix   string // legion-<project>-actors.
	atespace string
	grants   []grant
	bound    time.Duration
	op       chan struct{} // one add, remove or sweep at a time
}

func newActorGrants(clusters []config.ActorGrantCluster, clients map[string]kubernetes.Interface, project, atespace string, bound time.Duration) (*actorGrants, error) {
	g := &actorGrants{prefix: "legion-" + strings.ToLower(project) + "-actors.", atespace: atespace, bound: bound, op: make(chan struct{}, 1)}
	if g.bound <= 0 {
		g.bound = workloadBound
	}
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

func (g *actorGrants) roleRef(gr grant) rbacv1.RoleRef {
	return rbacv1.RoleRef{APIGroup: rbacGroup, Kind: gr.role.Kind, Name: gr.role.Name}
}

// A subject that is no User makes set write the binding again without it.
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

func sortedUsers(names []string) []string {
	out := slices.Clone(names)
	slices.Sort(out)
	return slices.Compact(out)
}

type declared struct {
	labels   map[string]string
	roleRef  rbacv1.RoleRef
	subjects []rbacv1.Subject
	update   func(ctx context.Context, subjects []rbacv1.Subject, revoke bool) error
}

func counted(annotations map[string]string) map[string]string {
	out := maps.Clone(annotations)
	if out == nil {
		out = map[string]string{}
	}
	n, _ := strconv.Atoi(out[revokesAnnotation])
	out[revokesAnnotation] = strconv.Itoa(n + 1)
	return out
}

func (g *actorGrants) read(ctx context.Context, gr grant) (declared, error) {
	if gr.role.Namespace == "" {
		bindings := gr.client.RbacV1().ClusterRoleBindings()
		b, err := bindings.Get(ctx, g.name(gr), metav1.GetOptions{})
		if err != nil {
			return declared{}, err
		}
		return declared{b.Labels, b.RoleRef, b.Subjects, func(ctx context.Context, subjects []rbacv1.Subject, revoke bool) error {
			b.Subjects = subjects
			if revoke {
				b.Annotations = counted(b.Annotations)
			}
			_, err := bindings.Update(ctx, b, metav1.UpdateOptions{})
			return err
		}}, nil
	}
	bindings := gr.client.RbacV1().RoleBindings(gr.role.Namespace)
	b, err := bindings.Get(ctx, g.name(gr), metav1.GetOptions{})
	if err != nil {
		return declared{}, err
	}
	return declared{b.Labels, b.RoleRef, b.Subjects, func(ctx context.Context, subjects []rbacv1.Subject, revoke bool) error {
		b.Subjects = subjects
		if revoke {
			b.Annotations = counted(b.Annotations)
		}
		_, err := bindings.Update(ctx, b, metav1.UpdateOptions{})
		return err
	}}, nil
}

// set writes into the binding of gr the users that change returns from those it holds, at the
// resourceVersion it read; a conflict reads the binding again and calls change again. A binding
// that is missing, holds another role or lacks the labels of this daemon's atespace is left as it
// is. A revoke counts a missing binding as done, and always writes: an add or a sweep that read
// the actor live before the revoke then fails its update, and its retry reads the actor again.
func (g *actorGrants) set(ctx context.Context, gr grant, revoke bool, change func(ctx context.Context, held []string) ([]string, error)) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		b, err := g.read(ctx, gr)
		if apierrors.IsNotFound(err) && revoke {
			return nil
		}
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("the deployment declares no such binding: %w", err)
		}
		if err != nil {
			return err
		}
		if b.roleRef != g.roleRef(gr) {
			return fmt.Errorf("it is declared with %s %s, not the grant's role; the daemon leaves it as it is", b.roleRef.Kind, b.roleRef.Name)
		}
		if b.labels[grantLabel] != "true" || b.labels[bindingSpaceLabel] != g.atespace {
			return fmt.Errorf("it lacks the labels %s=true and %s=%s; the daemon leaves it as it is", grantLabel, bindingSpaceLabel, g.atespace)
		}
		have, only := users(b.subjects)
		want, err := change(ctx, have)
		if err != nil {
			return err
		}
		if !revoke && only && slices.Equal(have, want) {
			return nil
		}
		return b.update(ctx, subjectsOf(want), revoke)
	})
	if err != nil {
		return fmt.Errorf("the binding %s of %s %s in cluster %s: %w", g.name(gr), gr.role.Kind, gr.role.Name, gr.cluster, err)
	}
	return nil
}

// each writes the grants of each cluster on their own, grantWriters at once, and returns at the
// deadline of ctx while a write still runs: client-go runs a kubeconfig's credential helper without
// ctx, and a write that gets past it later finds ctx done and sends nothing.
func (g *actorGrants) each(ctx context.Context, write func(context.Context, grant) error) error {
	done := make(chan error, len(g.grants))
	slots := map[string]chan struct{}{}
	for _, gr := range g.grants {
		if slots[gr.cluster] == nil {
			slots[gr.cluster] = make(chan struct{}, grantWriters)
		}
		cluster := slots[gr.cluster]
		go func() {
			select {
			case cluster <- struct{}{}:
				defer func() { <-cluster }()
				done <- write(ctx, gr)
			case <-ctx.Done():
				done <- ctx.Err()
			}
		}()
	}
	var errs []error
	for range g.grants {
		select {
		case err := <-done:
			errs = append(errs, err)
		case <-ctx.Done():
			return errors.Join(append(errs, fmt.Errorf("a grant write has not ended: %w", ctx.Err()))...)
		}
	}
	return errors.Join(errs...)
}

// begin bounds one add, remove or sweep together with its wait for the one before it, so that a
// grant cluster that stops answering holds no start, delete or sweep past the bound.
func (g *actorGrants) begin(ctx context.Context) (context.Context, func(), error) {
	bounded, cancel := context.WithTimeout(ctx, g.bound)
	select {
	case g.op <- struct{}{}:
		return bounded, func() { <-g.op; cancel() }, nil
	case <-bounded.Done():
		cancel()
		return nil, nil, fmt.Errorf("wait for the daemon's other write of the grants: %w", bounded.Err())
	}
}

// add puts user into each grant's binding, reading live in each update after the binding: a revoke
// always writes the binding, so an update that read the actor live before a revoke fails and
// reads it again. A record that cannot be read writes nothing.
func (g *actorGrants) add(ctx context.Context, user string, live func(context.Context) (bool, error)) error {
	ctx, end, err := g.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	return g.each(ctx, func(ctx context.Context, gr grant) error {
		return g.set(ctx, gr, false, func(ctx context.Context, held []string) ([]string, error) {
			switch ok, err := live(ctx); {
			case err != nil:
				return nil, err
			case !ok:
				return nil, errNotLive
			}
			return sortedUsers(append(held, user)), nil
		})
	})
}

func (g *actorGrants) remove(ctx context.Context, user string) error {
	ctx, end, err := g.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	return g.each(ctx, func(ctx context.Context, gr grant) error {
		return g.set(ctx, gr, true, func(_ context.Context, held []string) ([]string, error) {
			return slices.DeleteFunc(slices.Clone(held), func(s string) bool { return s == user }), nil
		})
	})
}

func (g *actorGrants) sweep(ctx context.Context, live func(context.Context) ([]string, error)) error {
	ctx, end, err := g.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	return g.each(ctx, func(ctx context.Context, gr grant) error {
		return g.set(ctx, gr, false, func(ctx context.Context, _ []string) ([]string, error) {
			users, err := live(ctx)
			return sortedUsers(users), err
		})
	})
}

func (r *Runtime) grantLive(owner Owner) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		current, ok, err := r.owners.Live(ctx, owner.Kind, owner.Key)
		if err != nil {
			return false, fmt.Errorf("read the owner record of %s: %w", owner.Key, err)
		}
		return ok && current.UID == owner.UID && !current.Deleting(), nil
	}
}

// grantActor puts an issue actor's user into its project's grants before a role starts in it or an
// operator resumes it. A delete that finishes a recorded resume does not, so a grant cluster that
// does not answer holds no delete.
func (r *Runtime) grantActor(ctx context.Context, owner Owner) error {
	if r.grants == nil || owner.Kind != OwnerIssue {
		return nil
	}
	if err := r.grants.add(ctx, r.workloads.cfg.ActorUser(owner.Atespace, owner.Name), r.grantLive(owner)); err != nil {
		return fmt.Errorf("grant actor %s its project's roles: %w", owner.Name, err)
	}
	return nil
}

// revokeGrants runs once the actor's record is marked for delete: no role then starts in the
// actor, and the daemon refuses its launchers' hellos and its requests. A failure leaves the user
// to the next sweep.
func (r *Runtime) revokeGrants(ctx context.Context, owner Owner) {
	if r.grants == nil || owner.Kind != OwnerIssue {
		return
	}
	if err := r.grants.remove(ctx, r.workloads.cfg.ActorUser(owner.Atespace, owner.Name)); err != nil && ctx.Err() == nil {
		r.log.Warn("actor runtime: take an actor marked for delete out of its project's roles; the next sweep does it", "actor", owner.Name, "error", err)
	}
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
