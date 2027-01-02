package actors

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	rbacclient "k8s.io/client-go/kubernetes/typed/rbac/v1"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/config"
)

// versionedKube is a fake cluster whose role bindings keep the API server's optimistic
// concurrency, which the fake's own store does not: each write stamps a new resourceVersion, and
// an update that carries another resourceVersion than the stored one is refused with a Conflict.
// An update that carries none is unconditional, as on the API server.
func versionedKube(t *testing.T) *fake.Clientset {
	t.Helper()
	kube := fake.NewClientset()
	var mu sync.Mutex
	next := 0
	stamp := func(obj runtime.Object) {
		m, err := meta.Accessor(obj)
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		next++
		m.SetResourceVersion(strconv.Itoa(next))
		mu.Unlock()
	}
	for _, resource := range []string{"rolebindings", "clusterrolebindings"} {
		kube.PrependReactor("create", resource, func(action k8stesting.Action) (bool, runtime.Object, error) {
			stamp(action.(k8stesting.CreateAction).GetObject())
			return false, nil, nil
		})
		kube.PrependReactor("update", resource, func(action k8stesting.Action) (bool, runtime.Object, error) {
			obj := action.(k8stesting.UpdateAction).GetObject()
			m, err := meta.Accessor(obj)
			if err != nil {
				return true, nil, err
			}
			stored, err := kube.Tracker().Get(action.GetResource(), action.GetNamespace(), m.GetName())
			if err != nil {
				return true, nil, err
			}
			held, err := meta.Accessor(stored)
			if err != nil {
				return true, nil, err
			}
			if m.GetResourceVersion() != "" && m.GetResourceVersion() != held.GetResourceVersion() {
				return true, nil, apierrors.NewConflict(action.GetResource().GroupResource(), m.GetName(), errStale)
			}
			stamp(obj)
			return false, nil, nil
		})
	}
	return kube
}

var errStale = errors.New("the object has been modified; read it again")

// interleaved is a client of one cluster that runs other, once, just before its first update of a
// RoleBinding reaches the cluster: after this writer read the binding and before it writes it, as
// a second daemon process does during a rollout.
type interleaved struct {
	kubernetes.Interface
	once  *sync.Once
	other func()
}

func (k interleaved) RbacV1() rbacclient.RbacV1Interface {
	return interleavedRbac{k.Interface.RbacV1(), k}
}

type interleavedRbac struct {
	rbacclient.RbacV1Interface
	k interleaved
}

func (r interleavedRbac) RoleBindings(namespace string) rbacclient.RoleBindingInterface {
	return interleavedBindings{r.RbacV1Interface.RoleBindings(namespace), r.k}
}

type interleavedBindings struct {
	rbacclient.RoleBindingInterface
	k interleaved
}

func (b interleavedBindings) Update(ctx context.Context, rb *rbacv1.RoleBinding, opts metav1.UpdateOptions) (*rbacv1.RoleBinding, error) {
	b.k.once.Do(b.k.other)
	return b.RoleBindingInterface.Update(ctx, rb, opts)
}

func evalSiteGrant() []config.ActorGrantCluster {
	return []config.ActorGrantCluster{{Cluster: "dispatch", Roles: []config.ActorGrantRole{{Namespace: "eval-site", Kind: "Role", Name: "legion-eval-site-token"}}}}
}

// twoWriters returns two daemons' grant writers on one cluster: first's write of the binding runs
// second's whole operation between its read and its write.
func twoWriters(t *testing.T, kube *fake.Clientset, second func(*actorGrants)) *actorGrants {
	t.Helper()
	other, err := newActorGrants(evalSiteGrant(), map[string]kubernetes.Interface{"dispatch": kube}, testProject, "legion-legion")
	if err != nil {
		t.Fatal(err)
	}
	first, err := newActorGrants(evalSiteGrant(), map[string]kubernetes.Interface{
		"dispatch": interleaved{Interface: kube, once: &sync.Once{}, other: func() { second(other) }},
	}, testProject, "legion-legion")
	if err != nil {
		t.Fatal(err)
	}
	return first
}

func alive(context.Context) (bool, error) { return true, nil }

func holding(t *testing.T, kube *fake.Clientset, names ...string) {
	t.Helper()
	declare(t, kube, "eval-site", evalSiteBinding, "Role", "legion-eval-site-token", names...)
}

func TestTwoActorsThatStartAtOnceOnOneBindingBothStayInIt(t *testing.T) {
	t.Parallel()
	first, second := actorUserPrefix+"legion-208-aaaaaaaa", actorUserPrefix+"legion-209-bbbbbbbb"
	for name, held := range map[string][]string{"a declared binding with no subject": nil, "a binding that holds another actor": {actorUserPrefix + "legion-207-cccccccc"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kube := versionedKube(t)
			holding(t, kube, held...)
			var secondErr error
			writer := twoWriters(t, kube, func(other *actorGrants) { secondErr = other.add(context.Background(), second, alive) })
			if err := writer.add(context.Background(), first, alive); err != nil {
				t.Fatalf("the first start's write, which the second start's write overtook: %v", err)
			}
			if secondErr != nil {
				t.Fatalf("the second start's write: %v", secondErr)
			}
			want := append(slices.Clone(held), first, second)
			slices.Sort(want)
			if got := subjectNames(t, kube, "eval-site", evalSiteBinding); !slices.Equal(got, want) {
				t.Fatalf("the binding holds %q, want both started actors and the one it held: %q", got, want)
			}
		})
	}
}

func TestAnEndThatRacesAStartLeavesOnlyTheStartedActor(t *testing.T) {
	t.Parallel()
	ended, started := actorUserPrefix+"legion-208-aaaaaaaa", actorUserPrefix+"legion-209-bbbbbbbb"
	kube := versionedKube(t)
	holding(t, kube, ended)
	var startErr error
	writer := twoWriters(t, kube, func(other *actorGrants) { startErr = other.add(context.Background(), started, alive) })
	if err := writer.remove(context.Background(), ended); err != nil {
		t.Fatalf("the end's write, which the start's write overtook: %v", err)
	}
	if startErr != nil {
		t.Fatalf("the start's write: %v", startErr)
	}
	if got := subjectNames(t, kube, "eval-site", evalSiteBinding); !slices.Equal(got, []string{started}) {
		t.Fatalf("the binding holds %q, want only the started actor %q: the ended one gone, the started one kept", got, started)
	}
}

// A sweep reads the live actors after it reads a binding, so a start or an end that another daemon
// process writes between the sweep's read of the binding and its update fails the update, and the
// sweep reads both again. A sweep whose reads of the records fail from then on leaves that write.
func TestASweepKeepsAStartAndAnEndThatAnotherDaemonWritesDuringIt(t *testing.T) {
	t.Parallel()
	gone, ended, started := actorUserPrefix+"legion-206-dddddddd", actorUserPrefix+"legion-208-aaaaaaaa", actorUserPrefix+"legion-209-bbbbbbbb"
	for name, tc := range map[string]struct {
		held, live, unread []string
		other              func(context.Context, *actorGrants, *[]string) error
	}{
		"a start": {[]string{gone}, nil, []string{gone, started}, func(ctx context.Context, other *actorGrants, live *[]string) error {
			*live = []string{started}
			return other.add(ctx, started, alive)
		}},
		"an end": {[]string{ended, gone}, []string{ended}, []string{gone}, func(ctx context.Context, other *actorGrants, live *[]string) error {
			*live = nil
			return other.remove(ctx, ended)
		}},
	} {
		for _, failing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the sweep's later reads of the records failing %t", name, failing), func(t *testing.T) {
				t.Parallel()
				kube := versionedKube(t)
				holding(t, kube, tc.held...)
				var mu sync.Mutex
				live := slices.Clone(tc.live)
				var otherErr error
				wrote := false
				writer := twoWriters(t, kube, func(other *actorGrants) {
					mu.Lock()
					defer mu.Unlock()
					otherErr = tc.other(context.Background(), other, &live)
					wrote = true
				})
				err := writer.sweep(context.Background(), func(context.Context) ([]string, error) {
					mu.Lock()
					defer mu.Unlock()
					if failing && wrote {
						return nil, errors.New("the rig fails this read of the owner records")
					}
					return slices.Clone(live), nil
				})
				if otherErr != nil || (err != nil) != failing {
					t.Fatalf("the sweep: %v, want an error %t; the other daemon's write: %v", err, failing, otherErr)
				}
				want := slices.Clone(live)
				if failing {
					want = tc.unread
				}
				if got := subjectNames(t, kube, "eval-site", evalSiteBinding); !slices.Equal(got, want) {
					t.Fatalf("after the sweep the binding holds %q, want %q: the other daemon's write kept", got, want)
				}
			})
		}
	}
}

// A delete whose removal finds no user writes nothing, so a sweep that read the actor live before
// it updates the binding at the version it read. The sweep reads the records again after its
// writes and takes that actor out.
func TestASweepTakesOutAnActorWhoseDeleteFoundNoUserDuringIt(t *testing.T) {
	t.Parallel()
	user := actorUserPrefix + "legion-208-aaaaaaaa"
	kube := versionedKube(t)
	holding(t, kube)
	var mu sync.Mutex
	live := []string{user}
	var removeErr error
	writer := twoWriters(t, kube, func(other *actorGrants) {
		mu.Lock()
		live = nil
		mu.Unlock()
		removeErr = other.remove(context.Background(), user)
	})
	err := writer.sweep(context.Background(), func(context.Context) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(live), nil
	})
	if err != nil || removeErr != nil {
		t.Fatalf("the sweep: %v; the delete's remove: %v", err, removeErr)
	}
	if got := subjectNames(t, kube, "eval-site", evalSiteBinding); len(got) != 0 {
		t.Fatalf("after the sweep the binding holds %q, want no one: the actor's delete began during the sweep", got)
	}
}

// A start whose actor's delete closes the record between the start's writes and its second read of
// the record takes its user out again: that delete's remove read the binding before the start
// wrote it, so it had no user to take out. The second read and the undo run when the start's
// context ended after its write reached the cluster.
func TestAStartThatRacesItsActorsDeleteLeavesItsUserOut(t *testing.T) {
	t.Parallel()
	for _, ends := range []bool{false, true} {
		t.Run(fmt.Sprintf("the start's context ends after its write %t", ends), func(t *testing.T) {
			t.Parallel()
			user := actorUserPrefix + "legion-208-aaaaaaaa"
			kube := versionedKube(t)
			holding(t, kube)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var mu sync.Mutex
			open := true
			var removeErr error
			writer := twoWriters(t, kube, func(other *actorGrants) {
				mu.Lock()
				open = false
				mu.Unlock()
				removeErr = other.remove(context.Background(), user)
				if ends {
					cancel()
				}
			})
			err := writer.add(ctx, user, func(ctx context.Context) (bool, error) {
				if err := ctx.Err(); err != nil {
					return false, err
				}
				mu.Lock()
				defer mu.Unlock()
				return open, nil
			})
			if !errors.Is(err, errNotLive) || removeErr != nil {
				t.Fatalf("the start = %v, want errNotLive; the delete's remove = %v", err, removeErr)
			}
			if got := subjectNames(t, kube, "eval-site", evalSiteBinding); len(got) != 0 {
				t.Fatalf("the binding holds %q after the start that raced its actor's delete, want no one", got)
			}
		})
	}
}

// A start of an actor that holds its grants, as a resume does, leaves them when it cannot read the
// record again after its writes: it cannot tell a live actor from a deleted one, and the sweep can.
func TestAStartKeepsTheGrantsWhenItCannotReadItsActorsRecordAgain(t *testing.T) {
	t.Parallel()
	user := actorUserPrefix + "legion-208-aaaaaaaa"
	kube := versionedKube(t)
	holding(t, kube, user)
	writer, err := newActorGrants(evalSiteGrant(), map[string]kubernetes.Interface{"dispatch": kube}, testProject, "legion-legion")
	if err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int32
	err = writer.add(context.Background(), user, func(context.Context) (bool, error) {
		if reads.Add(1) == 1 {
			return true, nil
		}
		return false, errors.New("the rig fails this read of the owner record")
	})
	if err == nil {
		t.Fatal("the start = nil, want an error")
	}
	if got := subjectNames(t, kube, "eval-site", evalSiteBinding); !slices.Equal(got, []string{user}) {
		t.Fatalf("the binding holds %q, want the actor's grant %q kept", got, user)
	}
}

// The fake of the cluster must refuse a stale write, or the tests above could not fail.
func TestTheVersionedFakeRefusesAStaleUpdate(t *testing.T) {
	t.Parallel()
	kube := versionedKube(t)
	holding(t, kube, actorUserPrefix+"legion-208-aaaaaaaa")
	bindings := kube.RbacV1().RoleBindings("eval-site")
	read, err := bindings.Get(context.Background(), evalSiteBinding, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bindings.Update(context.Background(), read.DeepCopy(), metav1.UpdateOptions{}); err != nil {
		t.Fatalf("an update at the read's resourceVersion: %v", err)
	}
	if _, err := bindings.Update(context.Background(), read, metav1.UpdateOptions{}); !apierrors.IsConflict(err) {
		t.Fatalf("an update at a resourceVersion that another write replaced: %v, want a Conflict", err)
	}
}
