package actors

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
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
	// grantWriters bounds the bindings that one start writes at once.
	grantWriters = 8
	// grantCheckBound bounds a start's second read of its actor's record and the undo of its
	// writes, which outlive the start's context.
	grantCheckBound = time.Minute
)

var errNotLive = errors.New("the actor's owner record is closed, or marked for delete")

// ownerState is what an actor's owner record says of the actor.
type ownerState int

const (
	ownerGone     ownerState = iota // the record is closed, or holds another actor
	ownerDeleting                   // open and marked for delete: the actor may still run
	ownerLive
)

type grant struct {
	cluster string
	client  kubernetes.Interface
	role    config.ActorGrantRole
}

// actorGrants keeps the subjects of one binding for each grant: the users of the project's live
// issue actors. One binding for each role, not one for each actor and role, keeps the count of
// cluster-wide bindings, which every request's authorization walks, at one for each role. The
// deployment declares each binding, and the daemon only reads and updates it.
type actorGrants struct {
	prefix   string // legion-<project>-actors.
	atespace string
	grants   []grant
	op       sync.Mutex // one add, remove or sweep at a time
}

func newActorGrants(clusters []config.ActorGrantCluster, clients map[string]kubernetes.Interface, project, atespace string) (*actorGrants, error) {
	g := &actorGrants{prefix: "legion-" + strings.ToLower(project) + "-actors.", atespace: atespace}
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

// users returns the sorted User names of subjects, and false when a subject is no User, so that
// the binding is written again without it.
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
	update   func(context.Context, []rbacv1.Subject) error
}

func (g *actorGrants) read(ctx context.Context, gr grant) (declared, error) {
	if gr.role.Namespace == "" {
		bindings := gr.client.RbacV1().ClusterRoleBindings()
		b, err := bindings.Get(ctx, g.name(gr), metav1.GetOptions{})
		if err != nil {
			return declared{}, err
		}
		return declared{b.Labels, b.RoleRef, b.Subjects, func(ctx context.Context, subjects []rbacv1.Subject) error {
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
	return declared{b.Labels, b.RoleRef, b.Subjects, func(ctx context.Context, subjects []rbacv1.Subject) error {
		b.Subjects = subjects
		_, err := bindings.Update(ctx, b, metav1.UpdateOptions{})
		return err
	}}, nil
}

// set writes into the binding of gr the users that change returns from those it holds, at the
// resourceVersion it read; a conflict reads the binding again and calls change again. A binding
// that is missing, holds another role or lacks the labels of this daemon's atespace is left as it is.
func (g *actorGrants) set(ctx context.Context, gr grant, missingIsDone bool, change func(ctx context.Context, held []string) ([]string, error)) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		b, err := g.read(ctx, gr)
		if apierrors.IsNotFound(err) && missingIsDone {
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
		if only && slices.Equal(have, want) {
			return nil
		}
		return b.update(ctx, subjectsOf(want))
	})
	if err != nil {
		return fmt.Errorf("the binding %s of %s %s in cluster %s: %w", g.name(gr), gr.role.Kind, gr.role.Name, gr.cluster, err)
	}
	return nil
}

func (g *actorGrants) each(ctx context.Context, write func(context.Context, grant) error) error {
	errs := make([]error, len(g.grants))
	var wg sync.WaitGroup
	slots := make(chan struct{}, grantWriters)
	for i, gr := range g.grants {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			errs[i] = write(ctx, gr)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// add puts user into each grant's binding while its actor is live. A delete that another daemon
// process finished during the writes may have found no user to take out, so add reads the record
// again after them and takes user out if the record closed. A record marked for delete keeps the
// grants: its delete takes them out once it closes. An unread record leaves them to the sweep.
func (g *actorGrants) add(ctx context.Context, user string, state func(context.Context) (ownerState, error)) error {
	g.op.Lock()
	defer g.op.Unlock()
	switch s, err := state(ctx); {
	case err != nil:
		return err
	case s != ownerLive:
		return errNotLive
	}
	err := g.each(ctx, func(ctx context.Context, gr grant) error {
		return g.set(ctx, gr, false, func(_ context.Context, held []string) ([]string, error) {
			return sortedUsers(append(held, user)), nil
		})
	})
	after, cancel := context.WithTimeout(context.WithoutCancel(ctx), grantCheckBound)
	defer cancel()
	var s ownerState
	checkErr := retry.OnError(retry.DefaultBackoff, func(error) bool { return after.Err() == nil }, func() error {
		var err error
		s, err = state(after)
		return err
	})
	switch {
	case checkErr != nil:
		return errors.Join(err, fmt.Errorf("read the actor's record after its grants were written: %w", checkErr))
	case s == ownerLive:
		return err
	case s == ownerDeleting:
		return errors.Join(err, errNotLive)
	}
	return errors.Join(err, errNotLive, g.each(after, func(ctx context.Context, gr grant) error { return g.setOut(ctx, gr, user) }))
}

func (g *actorGrants) setOut(ctx context.Context, gr grant, user string) error {
	return g.set(ctx, gr, true, func(_ context.Context, held []string) ([]string, error) {
		return slices.DeleteFunc(slices.Clone(held), func(s string) bool { return s == user }), nil
	})
}

// remove takes user out of each grant's binding. A binding that the deployment no longer
// declares holds no one, so its absence counts as done.
func (g *actorGrants) remove(ctx context.Context, user string) error {
	g.op.Lock()
	defer g.op.Unlock()
	return g.each(ctx, func(ctx context.Context, gr grant) error { return g.setOut(ctx, gr, user) })
}

// sweep sets each grant's binding to the users that live returns, read after the binding: a start
// or an end that another daemon process writes after that read makes the update a conflict, and
// set reads both again.
func (g *actorGrants) sweep(ctx context.Context, live func(context.Context) ([]string, error)) error {
	g.op.Lock()
	defer g.op.Unlock()
	return g.each(ctx, func(ctx context.Context, gr grant) error {
		return g.set(ctx, gr, false, func(ctx context.Context, _ []string) ([]string, error) {
			users, err := live(ctx)
			return sortedUsers(users), err
		})
	})
}

func (r *Runtime) grantState(owner Owner) func(context.Context) (ownerState, error) {
	return func(ctx context.Context) (ownerState, error) {
		current, ok, err := r.owners.Live(ctx, owner.Kind, owner.Key)
		switch {
		case err != nil:
			return ownerGone, fmt.Errorf("read the owner record of %s: %w", owner.Key, err)
		case !ok || current.UID != owner.UID:
			return ownerGone, nil
		case current.Deleting():
			return ownerDeleting, nil
		}
		return ownerLive, nil
	}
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

// revokeGrants runs after the owner record of a deleted actor closes: a sweep keeps the grants of
// each open record, one marked for delete included, whose actor may still run. A failure leaves
// the user to the next sweep.
func (r *Runtime) revokeGrants(ctx context.Context, owner Owner) {
	if r.grants == nil || owner.Kind != OwnerIssue {
		return
	}
	if err := r.grants.remove(ctx, r.workloads.cfg.ActorUser(owner.Atespace, owner.Name)); err != nil && ctx.Err() == nil {
		r.log.Warn("actor runtime: take a deleted actor out of its project's roles; the next sweep does it", "actor", owner.Name, "error", err)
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
			if owner.Kind == OwnerIssue && owner.UID != "" {
				live = append(live, r.workloads.cfg.ActorUser(owner.Atespace, owner.Name))
			}
		}
		return live, nil
	})
	if err != nil && ctx.Err() == nil {
		r.log.Warn("actor runtime: the sweep of the actors' grants of their project's roles", "error", err)
	}
}
