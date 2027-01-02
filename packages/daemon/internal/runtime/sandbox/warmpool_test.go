package sandbox

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// warmRepo is the repository of the tests' issues, whose warm pool the tests configure.
var warmRepo = ghrepo.MustParse("sjawhar/legion-smoke")

// withWarmPool is a microVM project whose virtual block names warmRepo, with a warm pool of size.
func withWarmPool(size int) rigOption {
	return withOptions(func(o *Options) {
		o.Sandbox = virtualSandbox(&Virtual{
			Repositories: []string{warmRepo.String()}, DiskSize: resource.MustParse("64Gi"), GitCache: testVirtualGitCache,
			WarmPool: map[string]int{warmRepo.String(): size}, MetadataDenialLabel: goldenMetadataDenialLabel,
		})
	})
}

// newWarmRig is a rig of a warm pool of size, whose cluster holds the git cache's CA.
func newWarmRig(t *testing.T, size int, options ...rigOption) *rig {
	t.Helper()
	ca := gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})
	return newRig(t, []k8sruntime.Object{ca}, append([]rigOption{withWarmPool(size)}, options...)...)
}

// awaitReadyGuests waits until at least n warm pods of warmRepo an issue may adopt (readyGuests)
// are there, none of uid not, and answers them.
func (g *rig) awaitReadyGuests(n int, not ...types.UID) []*sandbox {
	g.t.Helper()
	var ready []*sandbox
	g.eventually(fmt.Sprintf("%d ready warm pods beside %v", n, not), func() bool {
		ready = slices.DeleteFunc(g.r.readyGuests(warmRepo), func(s *sandbox) bool { return slices.Contains(not, s.UID) })
		return len(ready) >= n
	})
	return ready
}

// The previous daemon's last issue-label request can still reach storage
// after Recreate. It used the guest's UID and version even before launches
// recorded a reservation. A successful restart must invalidate that request.
func TestWarmRestartFencesThePriorLabelBeforeLaunch(t *testing.T) {
	for _, marker := range []string{"unmarked", "pod", "issue"} {
		for _, remove := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/remove=%t", marker, remove), func(t *testing.T) {
				g := newWarmRig(t, 1)
				guest := g.awaitReadyGuests(1)[0]
				pod := g.pod(guest.Name)
				g.stop()
				ctx := t.Context()
				db := g.dyn.Resource(sandboxGVR).Namespace(testNamespace)
				obj, err := db.Get(ctx, guest.Name, metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if marker != "unmarked" {
					reservation := string(pod.UID)
					if marker == "issue" {
						reservation = testTree + "/" + reservation
					}
					annotations := obj.GetAnnotations()
					annotations[launcherImageAnnotation] = "provisioning/" + reservation
					obj.SetAnnotations(annotations)
					if _, err := db.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
						t.Fatal(err)
					}
				}
				pending, err := sandboxPatchBody(obj.GetUID(), adoptionLabelOps(obj.GetResourceVersion(), testTree))
				if err != nil {
					t.Fatal(err)
				}
				g.dyn.PrependReactor("delete", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
					return true, nil, errors.New("deletion unavailable")
				})
				o := g.opts
				if remove {
					v := *o.Sandbox.Virtual
					v.WarmPool = nil
					o.Sandbox.Virtual = &v
				}
				g.clearActions()
				if err := rejectLegacyIssueSandboxes(ctx, db, testProject, o.IssueDisks(), o.Log); err != nil {
					t.Errorf("startup refused a waiting pool guest: %v", err)
				}
				if len(g.writes()) != 0 {
					t.Fatal("the preflight changed the previous daemon's guest")
				}
				r, err := configure(o)
				if err != nil {
					t.Fatal(err)
				}
				if err := r.start(ctx, g.clients); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Patch(ctx, guest.Name, types.JSONPatchType, pending, metav1.PatchOptions{}); !apierrors.IsInvalid(err) {
					t.Fatalf("the previous daemon's issue label was not fenced: %v", err)
				}
				current := g.sandbox(guest.Name)
				if current.UID != guest.UID || current.Labels[labelIssue] != "" || current.Spec.PodTemplate.Metadata.Labels[labelIssue] != "" || !reflect.DeepEqual(current.Spec, guest.Spec) {
					t.Fatal("restart changed the waiting guest or assigned its issue")
				}
			})
		}
	}
}

func TestWarmRestartFencesAReservationAfterPodLoss(t *testing.T) {
	for _, named := range []bool{false, true} {
		for _, replacement := range []bool{false, true} {
			for _, remove := range []bool{false, true} {
				t.Run(fmt.Sprintf("named=%t/replacement=%t/remove=%t", named, replacement, remove), func(t *testing.T) {
					old := newWarmRig(t, 1)
					guest := old.awaitReadyGuests(1)[0]
					pod := old.pod(guest.Name)
					var pending []byte
					old.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
						body := a.(k8stesting.PatchAction).GetPatch()
						if strings.Contains(string(body), guestProgressPath()) {
							return false, nil, nil
						}
						pending = slices.Clone(body)
						return true, nil, errors.New("label still pending")
					})
					reserved, err := old.r.labelGuest(old.ctx, guest, testTree)
					if err == nil || reserved == nil || pending == nil || reserved.Annotations[launcherImageAnnotation] != provisioningGuest+testTree+"/"+string(pod.UID) {
						t.Fatal("did not interrupt a real reservation before its label")
					}
					if !named {
						reserved.Annotations[launcherImageAnnotation] = provisioningGuest + string(pod.UID)
					}
					obj, err := encodeSandbox(*reserved)
					if err != nil {
						t.Fatal(err)
					}
					secret := old.secret(poolSecretName(guest.Name))
					old.stop()
					items := []k8sruntime.Object{obj, secret}
					if replacement {
						pod.UID = "replacement"
						items = append(items, pod)
					} else {
						pod = nil
					}
					g := newRig(t, items, withoutController(), withWarmPool(1), func(g *rig, o *Options) {
						if remove {
							o.Sandbox.Virtual.WarmPool = nil
						}
						g.dyn.PrependReactor("delete", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
							return true, nil, errors.New("cleanup delayed")
						})
					})
					db := g.dyn.Resource(sandboxGVR).Namespace(testNamespace)
					if _, err := db.Patch(g.ctx, guest.Name, types.JSONPatchType, pending, metav1.PatchOptions{}); !apierrors.IsInvalid(err) {
						t.Fatalf("late issue label was not fenced: %v", err)
					}
					current := g.sandbox(guest.Name)
					if current.UID != reserved.UID || current.ResourceVersion == reserved.ResourceVersion || current.Annotations[launcherImageAnnotation] != "" || !current.waitingGuest(testProject) || !reflect.DeepEqual(current.Spec, reserved.Spec) {
						t.Fatal("restart did not cancel only the waiting reservation")
					}
					if !reflect.DeepEqual(g.pod(guest.Name), pod) || !reflect.DeepEqual(g.secret(secret.Name), secret) {
						t.Fatal("restart changed the Pod or its pool credential")
					}
				})
			}
		}
	}
}

func TestWarmRestartRefusesUnprovenGuests(t *testing.T) {
	for _, fault := range []string{"role", "tree", "template issue", "template project", "not a pool launcher", "foreign account", "address", "bound", "wrong pod", "missing UID", "empty marker", "empty UID", "extra component", "whitespace", "other owner", "foreign issue", "empty issue", "foreign token", "foreign launcher", "mismatched owner", "read failed", "patch failed"} {
		t.Run(fault, func(t *testing.T) {
			g := newWarmRig(t, 1)
			guest := g.awaitReadyGuests(1)[0]
			pod := g.pod(guest.Name)
			g.stop()
			ctx := t.Context()
			db := g.dyn.Resource(sandboxGVR).Namespace(testNamespace)
			s := g.sandbox(guest.Name)
			switch fault {
			case "role":
				s.Labels[labelRole] = "controller"
			case "tree":
				s.Labels[labelTree] = testTree
			case "template issue":
				s.Spec.PodTemplate.Metadata.Labels[labelIssue] = testTree
			case "template project":
				s.Spec.PodTemplate.Metadata.Labels[labelProject] = "another"
			case "not a pool launcher":
				s.Spec.PodTemplate.Spec.Containers[0].Command = []string{"launcher"}
			case "foreign account":
				s.Spec.PodTemplate.Spec.ServiceAccountName = "another"
			case "address":
				s.Annotations[addressesAnnotation(claim.RoleArchitect)] = "prior"
			case "bound":
				s.Annotations[launcherImageAnnotation] = "bound/" + string(pod.UID)
			case "wrong pod", "missing UID":
				s.Annotations[launcherImageAnnotation] = "provisioning/another-pod"
				if fault == "wrong pod" {
					pod.Name = "unrelated"
				} else {
					pod.UID = ""
				}
				g.kube.PrependReactor("get", "pods", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
					return true, pod, nil
				})
			case "empty marker":
				s.Annotations[launcherImageAnnotation] = provisioningGuest
			case "empty UID":
				s.Annotations[launcherImageAnnotation] = provisioningGuest + testTree + "/"
			case "extra component":
				s.Annotations[launcherImageAnnotation] = provisioningGuest + testTree + "/uid/extra"
			case "whitespace":
				s.Annotations[launcherImageAnnotation] = provisioningGuest + "bad uid"
			case "foreign issue":
				s.Annotations[launcherImageAnnotation] = "provisioning/OTHER-4/" + string(pod.UID)
			case "empty issue":
				s.Annotations[launcherImageAnnotation] = "provisioning//" + string(pod.UID)
			case "foreign token":
				for _, volume := range s.Spec.PodTemplate.Spec.Volumes {
					if volume.Name == poolTokenVolume {
						volume.Secret.SecretName = "unrelated"
					}
				}
			case "foreign launcher":
				args := s.Spec.PodTemplate.Spec.Containers[0].Command
				args[slices.Index(args, "--sandbox")+1] = "unrelated"
			case "mismatched owner":
				pod.OwnerReferences[0].Name = "unrelated"
				if _, err := g.kube.CoreV1().Pods(testNamespace).Update(ctx, pod, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			case "other owner":
				pod.OwnerReferences[0].UID = "unrelated"
				if _, err := g.kube.CoreV1().Pods(testNamespace).Update(ctx, pod, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			obj, err := encodeSandbox(*s)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			if fault == "read failed" || fault == "patch failed" {
				verb := "patch"
				if fault == "read failed" {
					verb = "list"
				}
				g.dyn.PrependReactor(verb, "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if verb == "list" && !strings.Contains(a.(k8stesting.ListAction).GetListRestrictions().Labels.String(), labelPool) {
						return false, nil, nil
					}
					return true, nil, errors.New("pool unavailable")
				})
			}
			g.clearActions()
			r, err := configure(g.opts)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.start(ctx, g.clients); err == nil {
				t.Fatal("a launcher could elect a spare despite uncertain ownership")
			}
			if len(g.writes()) != 0 {
				t.Fatal("startup wrote an unproven guest")
			}
		})
	}
}

func interruptedGuest(t *testing.T, named, removed bool) (*rig, *sandbox, *corev1.Pod) {
	t.Helper()
	old := newWarmRig(t, 1, withTestBootTimeout())
	idle := old.awaitReadyGuests(1)[0]
	assigned, err := old.r.labelGuest(old.ctx, idle, testTree)
	if err != nil {
		t.Fatal(err)
	}
	original := old.pod(idle.Name)
	if !named {
		assigned.Annotations[launcherImageAnnotation] = provisioningGuest + string(original.UID)
	}
	return replacementRig(t, old, idle, assigned, original, removed, nil)
}

func replacementRig(t *testing.T, old *rig, idle, assigned *sandbox, original *corev1.Pod, removed bool, saved []k8sruntime.Object) (*rig, *sandbox, *corev1.Pod) {
	t.Helper()
	obj, err := encodeSandbox(*assigned)
	if err != nil {
		t.Fatal(err)
	}
	items := []k8sruntime.Object{obj, old.secret(poolSecretName(idle.Name)), gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})}
	items = append(items, saved...)
	old.stop()
	g := newRig(t, items, withWarmPool(1), withTestBootTimeout(), func(g *rig, o *Options) {
		g.uids.Store(1000)
		if removed {
			o.Sandbox.Virtual.WarmPool = nil
		}
		if err := rejectLegacyIssueSandboxes(t.Context(), g.dyn.Resource(sandboxGVR).Namespace(testNamespace), o.Project, o.IssueDisks(), o.Log); err != nil {
			t.Fatal(err)
		}
	})
	g.eventually("the controller to recreate the assigned Pod", func() bool {
		p := g.r.storedPod(idle.Name)
		return p != nil && p.UID != original.UID && p.Labels[labelIssue] == testTree && g.r.pool.session(idle.Name, string(p.UID)) != nil
	})
	pod := g.pod(idle.Name)
	token := g.secret(poolSecretName(idle.Name)).Data[LauncherTokenFile]
	hello := shimwire.LauncherHello{Token: string(token), Sandbox: idle.Name, PodUID: string(pod.UID), LauncherID: "recreated", Pool: true}
	handler, _, why := g.r.LauncherResolver()(hello)
	if handler == nil {
		t.Fatal(why)
	}
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	g.eventually("the authenticated replacement pool launcher", func() bool { return g.r.pool.session(idle.Name, string(pod.UID)) != nil })
	if !removed {
		g.awaitReadyGuests(1, assigned.UID)
	}
	g.commandsMu.Lock()
	g.wanted = map[claim.Token]bool{rootToken: true}
	g.commandsMu.Unlock()
	g.clearActions()
	return g, assigned, pod
}

func provisionedReplacement(t *testing.T, roles int, removed bool) (*rig, *sandbox, *corev1.Pod) {
	t.Helper()
	return cutProvision(t, roles, 0, removed)
}

func cutProvision(t *testing.T, roles, bound int, removed bool) (*rig, *sandbox, *corev1.Pod) {
	t.Helper()
	old := newWarmRig(t, 1, withTestBootTimeout())
	idle := old.awaitReadyGuests(1)[0]
	original := old.pod(idle.Name)
	stopped := false
	old.kube.PrependReactor("*", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if stopped {
			return false, nil, nil
		}
		if bound > 0 {
			if a.Matches("update", "secrets") {
				v := a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
				if v.Name == roleSecretName(idle.Name, templateRoles(idle)[bound-1]) && v.Annotations[launcherPodUIDAnnotation] == string(original.UID) {
					if err := old.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), v, testNamespace); err != nil {
						t.Fatal(err)
					}
					stopped = true
					return true, nil, errors.New("interrupted binding")
				}
			}
			return false, nil, nil
		}
		if roles == 0 && a.Matches("update", "secrets") && a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret).Name == secretName(idle.Name) || roles > 0 && a.Matches("create", "secrets") && a.(k8stesting.CreateAction).GetObject().(*corev1.Secret).Name == roleSecretName(idle.Name, templateRoles(idle)[roles]) {
			stopped = true
			return true, nil, errors.New("interrupted provision")
		}
		return false, nil, nil
	})
	if _, err := old.r.Spawn(old.ctx, rootSpec(t)); err == nil || !stopped || len(old.adoptionsOf(idle.Name)) != 0 || startsTo(old, rootToken) != 0 {
		t.Fatalf("unexpected first attempt: %v", err)
	}
	assigned := old.sandbox(idle.Name)
	if !provisioningFor(assigned.Annotations[launcherImageAnnotation], string(original.UID), testTree) {
		t.Fatal("missing reservation")
	}
	boot := old.secret(secretName(idle.Name))
	if boot == nil || (boot.Annotations[adoptionRecordAnnotation] != "") != (roles > 0) {
		t.Fatal("wrong provisioning cut")
	}
	var saved []k8sruntime.Object
	boot.ResourceVersion = nextRigVersion()
	saved = append(saved, boot)
	for i, role := range templateRoles(assigned) {
		s := old.secret(roleSecretName(idle.Name, role))
		if (s != nil) != (i < roles) {
			t.Fatal("wrong role cut")
		}
		if s != nil {
			want := ""
			if i < bound {
				want = string(original.UID)
			}
			if s.Annotations[launcherPodUIDAnnotation] != want {
				t.Fatal("unexpected original pod binding")
			}
			s.ResourceVersion = nextRigVersion()
			saved = append(saved, s)
		}
	}
	t.Logf("interrupted before adoption: boot=1 roles=%d deliveries=0 starts=0", roles)
	return replacementRig(t, old, idle, assigned, original, removed, saved)
}

func TestWarmRestartAfterPartialProvision(t *testing.T) {
	for _, roles := range []int{0, 2} {
		for _, removed := range []bool{false, true} {
			t.Run(fmt.Sprintf("roles=%d/removed=%t", roles, removed), func(t *testing.T) {
				g, s, pod := provisionedReplacement(t, roles, removed)
				before := map[string]string{}
				for _, role := range templateRoles(s) {
					if secret := g.secret(roleSecretName(s.Name, role)); secret != nil {
						before[secret.Name] = string(secret.Data[LauncherTokenFile])
					}
				}
				loc, err := g.r.Spawn(g.ctx, rootSpec(t))
				if err != nil {
					t.Logf("first retry: %v", err)
					loc, err = g.r.Spawn(g.ctx, rootSpec(t))
				}
				if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != s.Name || loc.Sandbox.PodUID == string(pod.UID) || g.sandbox(s.Name).UID != s.UID || g.sandbox(SandboxName(rootToken)) != nil || startsTo(g, rootToken) != 1 || len(g.adoptionsOf(s.Name)) != 0 || poolGuestSpec(g.pod(s.Name).Spec) {
					t.Fatalf("partial provisioning recovery: %v starts=%d", err, startsTo(g, rootToken))
				}
				for name, token := range before {
					if string(g.secret(name).Data[LauncherTokenFile]) == token {
						t.Fatal("old launcher token retained")
					}
				}
				if g.secret(secretName(s.Name)).Annotations[adoptionRecordAnnotation] != "" {
					t.Fatal("retained the warm adoption in a cold boot Secret")
				}
				wantBound(t, g, s.Name, loc.Sandbox.PodUID, claim.Roles...)
			})
		}
	}
}

func TestWarmRestartRecoversTheCommittedGuestAfterPodLoss(t *testing.T) {
	for _, named := range []bool{false, true} {
		for _, removed := range []bool{false, true} {
			t.Run(fmt.Sprintf("named=%t/removed=%t", named, removed), func(t *testing.T) {
				g, assigned, recreated := interruptedGuest(t, named, removed)
				spec := rootSpec(t)
				loc, err := g.r.Spawn(g.ctx, spec)
				if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != assigned.Name || loc.Sandbox.PodUID == string(recreated.UID) || startsTo(g, spec.Claim) != 1 {
					t.Fatalf("assigned guest did not recover: %v, %d starts, %v", loc.Sandbox, startsTo(g, spec.Claim), err)
				}
				current := g.sandbox(assigned.Name)
				if current.UID != assigned.UID || current.Labels[labelIssue] != testTree || g.sandbox(SandboxName(rootToken)) != nil || len(g.adoptionsOf(assigned.Name)) != 0 || poolGuestSpec(g.pod(assigned.Name).Spec) {
					t.Fatal("recovery moved the issue or reused the replacement pool Pod")
				}
				for _, a := range g.writes() {
					if secret, ok := a.object.(*corev1.Secret); ok && secret.Annotations[launcherPodUIDAnnotation] == string(recreated.UID) {
						t.Fatal("recovery rebound credentials to the replacement pool Pod")
					}
				}
				wantBound(t, g, assigned.Name, loc.Sandbox.PodUID, claim.Roles...)
			})
		}
	}
}

func TestWarmRestartHoldsAnUncertainCommittedGuest(t *testing.T) {
	for _, state := range []string{"record", "bound", "foreign issue", "missing", "bad uid", "foreign pod", "foreign account", "read failed", "conflicting cold owner", "enrollment", "old token", "changed version", "lost owner", "sibling", "watch", "expired", "wrong label", "earlier Pod", "stale writer"} {
		t.Run(state, func(t *testing.T) {
			g, assigned, pod := interruptedGuest(t, true, true)
			name := assigned.Name
			ctx := g.ctx
			db := g.dyn.Resource(sandboxGVR).Namespace(testNamespace)
			patch := func(key, value string) {
				t.Helper()
				if _, err := g.r.annotate(ctx, g.sandbox(name), map[string]*string{key: &value}); err != nil {
					t.Fatal(err)
				}
			}
			var rejected bool
			switch state {
			case "record":
				patch(addressesAnnotation(claim.RoleReviewer), "unreadable")
			case "bound":
				patch(launcherImageAnnotation, boundGuest+"original")
			case "foreign issue":
				patch(launcherImageAnnotation, provisioningGuest+"OTHER-2/original")
			case "bad uid":
				patch(launcherImageAnnotation, provisioningGuest+testTree+"/one/two")
			case "missing":
				if _, err := g.r.annotate(ctx, g.sandbox(name), map[string]*string{launcherImageAnnotation: nil}); err != nil {
					t.Fatal(err)
				}
			case "foreign pod":
				g.update(pod, func(p *corev1.Pod) { p.OwnerReferences[0].UID = "foreign" })
			case "foreign account":
				g.update(pod, func(p *corev1.Pod) { p.Spec.ServiceAccountName = "foreign" })
			case "conflicting cold owner":
				if _, err := db.Create(ctx, sandboxObject(t, SandboxName(rootToken), "uid-cold", modeRunning, claimLabels(claim.RoleArchitect)), metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			case "watch":
				g.r.join(runtime.Locator{Claim: rootToken})
			case "expired":
				patch(secretsReleasedAnnotation, "true")
			case "wrong label":
				g.update(pod, func(p *corev1.Pod) { delete(p.Labels, labelIssue) })
			case "earlier Pod":
				patch(launcherImageAnnotation, provisioningGuest+"OTHER-9/"+string(pod.UID))
			case "stale writer":
				g.connectPoolWithToken(name, pod.UID, "stale-writer")
			case "sibling":
				g.connectRunning(workerToken, 1)
				g.eventually("the current sibling", func() bool { s, ok := g.r.launchers.State(workerToken, string(pod.UID)); return ok && s.Child != nil })
			case "old token":
				secret := g.secret(poolSecretName(name))
				secret.Data[LauncherTokenFile] = []byte("rotated")
				if _, err := g.kube.CoreV1().Secrets(testNamespace).Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			case "enrollment":
				if err := g.kube.Tracker().Add(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: roleSecretName(name, claim.RoleReviewer), Namespace: testNamespace}}); err != nil {
					t.Fatal(err)
				}
			case "read failed":
				g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if a.(k8stesting.GetAction).GetName() == secretName(name) {
						return true, nil, errors.New("unavailable")
					}
					return false, nil, nil
				})
			case "changed version", "lost owner":
				g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					p := a.(k8stesting.PatchAction)
					if !strings.Contains(string(p.GetPatch()), modeSuspended) {
						return false, nil, nil
					}
					u, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
					if err != nil {
						t.Fatal(err)
					}
					v, err := metaOf(u)
					if err != nil {
						t.Fatal(err)
					}
					if state == "lost owner" {
						v.SetUID("different")
					} else {
						v.SetResourceVersion(nextRigVersion())
					}
					if err := g.dyn.Tracker().Update(sandboxGVR, u, testNamespace); err != nil {
						t.Fatal(err)
					}
					ok, vv, applyErr := applySandboxPatches(generationTracker{g.dyn.Tracker()})(a)
					rejected = apierrors.IsInvalid(applyErr)
					return ok, vv, applyErr
				})
			}
			g.clearActions()
			if _, err := g.r.Spawn(ctx, rootSpec(t)); err == nil || startsTo(g, rootToken) != 0 || len(g.adoptionsOf(name)) != 0 || g.pod(name) == nil || g.pod(name).UID != pod.UID || g.sandbox(name).mode() != modeRunning {
				t.Fatalf("uncertain assignment changed: %v", err)
			}
			if rejected != (state == "changed version" || state == "lost owner") {
				t.Fatal("expected the server to reject the stale patch")
			}
			if state == "watch" {
				g.r.mu.Lock()
				_, ok := g.r.watch[rootToken]
				g.r.mu.Unlock()
				if !ok {
					t.Fatal("forgot the watched claim")
				}
			}
			for _, w := range g.writes() {
				if w.resource != "sandboxes" || w.verb != "patch" || !strings.Contains(w.patch, labelPatchPath(labelTree)) {
					t.Fatalf("unsafe write: %v", w)
				}
			}
		})
	}
}

func TestWarmRestartRechecksOwnerAfterSuspension(t *testing.T) {
	for _, state := range []string{"address", "second owner", "changed reservation", "read failed", "enrolled", "released", "release after confirmation"} {
		t.Run(state, func(t *testing.T) {
			g, assigned, _ := interruptedGuest(t, true, true)
			hold := false
			g.r.projectReleaseHolds = func() bool { return hold }
			fired := false
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				p := a.(k8stesting.PatchAction)
				if fired && state == "release after confirmation" && p.GetName() == assigned.Name && strings.Contains(string(p.GetPatch()), labelPatchEscape.Replace(guestRebuild)) {
					hold = true
				}
				if p.GetName() != assigned.Name || !strings.Contains(string(p.GetPatch()), modeSuspended) || fired {
					return false, nil, nil
				}
				ok, obj, err := applySandboxPatches(generationTracker{g.dyn.Tracker()})(a)
				if err != nil {
					t.Fatal(err)
				}
				fired = true
				switch state {
				case "second owner":
					if err := g.dyn.Tracker().Create(sandboxGVR, sandboxObject(t, SandboxName(rootToken), "other", modeRunning, claimLabels(claim.RoleArchitect)), testNamespace); err != nil {
						t.Fatal(err)
					}
					if g.sandbox(SandboxName(rootToken)) == nil {
						t.Fatal("failed to create the competing owner")
					}
				case "address", "changed reservation":
					u := obj.DeepCopyObject()
					v, err := metaOf(u)
					if err != nil {
						t.Fatal(err)
					}
					a := v.GetAnnotations()
					if state == "address" {
						a[addressesAnnotation(claim.RoleTester)] = "earlier"
					} else {
						a[launcherImageAnnotation] = provisioningGuest + testTree + "/changed"
					}
					v.SetAnnotations(a)
					v.SetResourceVersion(nextRigVersion())
					if err := g.dyn.Tracker().Update(sandboxGVR, u, testNamespace); err != nil {
						t.Fatal(err)
					}
				case "enrolled":
					if err := g.kube.Tracker().Add(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secretName(assigned.Name), Namespace: testNamespace}}); err != nil {
						t.Fatal(err)
					}
				case "released":
					hold = true
				}
				return ok, obj, nil
			})
			g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if state == "read failed" && fired && a.(k8stesting.GetAction).GetName() == assigned.Name {
					return true, nil, errors.New("unavailable")
				}
				return false, nil, nil
			})
			_, err := g.r.Spawn(g.ctx, rootSpec(t))
			if err == nil || !fired || startsTo(g, rootToken) != 0 || g.sandbox(assigned.Name).mode() != modeSuspended || strings.HasPrefix(state, "release") && (!errors.Is(err, runtime.ErrProjectReleased) || errors.Is(err, runtime.ErrSiblingInUse)) {
				t.Fatalf("launch passed an uncertain suspension: %v, fired=%t", err, fired)
			}
			for _, w := range g.writes() {
				if w.resource == "secrets" {
					t.Fatalf("uncertain owner received credentials: %v", w)
				}
			}
		})
	}
}

func TestWarmRestartRequiresTheSuspensionWriteToAdvance(t *testing.T) {
	g, s, _ := interruptedGuest(t, true, true)
	fired := false
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		p := a.(k8stesting.PatchAction)
		body := string(p.GetPatch())
		if p.GetName() != s.Name || !strings.Contains(body, labelPatchEscape.Replace(guestRebuild)) || strings.Contains(body, modeSuspended) {
			return false, nil, nil
		}
		fired = true
		obj, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, s.Name)
		return true, obj, err
	})
	if _, err := g.r.Spawn(g.ctx, rootSpec(t)); err == nil || !fired || startsTo(g, rootToken) != 0 || g.secret(secretName(s.Name)) != nil || g.sandbox(s.Name).mode() != modeSuspended {
		t.Fatalf("unconfirmed write let the launch through: %v, fired=%t", err, fired)
	}
}

func TestWarmRestartResumesAnInterruptedRebuild(t *testing.T) {
	for _, cut := range []string{"suspend", "confirmed", "partial suspend", "partial confirmed"} {
		t.Run(cut, func(t *testing.T) {
			partial := strings.HasPrefix(cut, "partial ")
			var old *rig
			var s *sandbox
			var previous *corev1.Pod
			if partial {
				old, s, previous = provisionedReplacement(t, 2, true)
			} else {
				old, s, previous = interruptedGuest(t, true, true)
			}
			fired := false
			old.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				p := a.(k8stesting.PatchAction)
				body := string(p.GetPatch())
				if fired || p.GetName() != s.Name || !strings.Contains(body, labelPatchEscape.Replace(guestRebuild)) || strings.Contains(body, modeSuspended) != strings.HasSuffix(cut, "suspend") {
					return false, nil, nil
				}
				_, _, err := applySandboxPatches(generationTracker{old.dyn.Tracker()})(a)
				if err != nil {
					t.Fatal(err)
				}
				fired = true
				return true, nil, errors.New("lost the applied write")
			})
			if _, err := old.r.Spawn(old.ctx, rootSpec(t)); err == nil || !fired || startsTo(old, rootToken) != 0 || (old.secret(secretName(s.Name)) != nil) != partial {
				t.Fatalf("did not stop after the lost result: %v", err)
			}
			old.eventually("the controller to confirm the suspension", func() bool { return old.pod(s.Name) == nil && old.sandbox(s.Name).condition(conditionSuspended) != nil })
			obj, err := old.dyn.Tracker().Get(sandboxGVR, testNamespace, s.Name)
			if err != nil {
				t.Fatal(err)
			}
			items := []k8sruntime.Object{obj, old.secret(poolSecretName(s.Name)), gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})}
			if partial {
				items = append(items, old.secret(secretName(s.Name)))
				for _, role := range templateRoles(s)[:2] {
					items = append(items, old.secret(roleSecretName(s.Name, role)))
				}
			}
			old.stop()
			g := newRig(t, items, withWarmPool(1), withTestBootTimeout(), func(g *rig, o *Options) {
				g.uids.Store(5000)
				o.Sandbox.Virtual.WarmPool = nil
				if err := rejectLegacyIssueSandboxes(t.Context(), g.dyn.Resource(sandboxGVR).Namespace(testNamespace), o.Project, o.IssueDisks(), o.Log); err != nil {
					t.Fatal(err)
				}
			})
			loc := g.spawn(rootSpec(t))
			after := g.sandbox(s.Name)
			if after.UID != s.UID || loc.Sandbox.Name != s.Name || loc.Sandbox.PodUID == string(previous.UID) || startsTo(g, rootToken) != 1 || after.Annotations[guestRebuild] != "" || g.sandbox(SandboxName(rootToken)) != nil {
				t.Fatal("the rebuild lost the sole assigned owner")
			}
		})
	}
}

func TestWarmRestartRejectsALauncherFromAnEarlierAdoption(t *testing.T) {
	for _, alreadyBound := range []bool{false, true} {
		t.Run(fmt.Sprintf("alreadyBound=%t", alreadyBound), func(t *testing.T) {
			g, s, pod := interruptedGuest(t, true, true)
			for _, role := range templateRoles(s) {
				secret := g.secret(poolSecretName(s.Name)).DeepCopy()
				secret.Name = roleSecretName(s.Name, role)
				secret.Annotations = map[string]string{launcherPodUIDAnnotation: "earlier", annotationIssue: testTree}
				if alreadyBound {
					secret.Annotations[launcherPodUIDAnnotation] = string(pod.UID)
				}
				secret.Data[LauncherTokenFile] = []byte("earlier-" + string(role))
				secret.UID = types.UID("earlier-" + string(role))
				if err := g.kube.Tracker().Add(secret); err != nil {
					t.Fatal(err)
				}
			}
			g.clearActions()
			handler, _, reason := g.r.LauncherResolver()(rigLauncherHello(g, s.Name, string(pod.UID), claim.RoleTester))
			if updates := secretUpdates(g.writes()); handler != nil || reason == "" || len(updates) != 0 {
				t.Fatalf("old launch token accepted=%t, credentials changed=%d", handler != nil, len(updates))
			}
		})
	}
}

func TestWarmRestartKeepsTheCommittedOwner(t *testing.T) {
	for _, other := range []string{"spare", "warm", "cold"} {
		t.Run(other, func(t *testing.T) {
			g := newWarmRig(t, 1)
			first := g.awaitReadyGuests(1)[0]
			g.spawn(rootSpec(t))
			spare := g.awaitReadyGuests(1, first.UID)[0]
			g.stop()
			ctx := t.Context()
			db := g.dyn.Resource(sandboxGVR).Namespace(testNamespace)
			if other == "warm" {
				_, err := g.r.patch(ctx, spare, adoptionLabelOps(spare.ResourceVersion, testTree)...)
				if err != nil {
					t.Fatal(err)
				}
			}
			if other == "cold" {
				cold := sandboxObject(t, SandboxName(rootToken), "uid-cold", modeRunning, claimLabels(claim.RoleArchitect))
				if _, err := db.Create(ctx, cold, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			before := g.sandbox(first.Name)
			g.clearActions()
			r, err := configure(g.opts)
			if err != nil {
				t.Fatal(err)
			}
			err = r.start(ctx, g.clients)
			if other == "spare" {
				if err != nil || r.sandboxOf(rootToken) != first.Name {
					t.Fatalf("the assigned guest did not survive startup with a spare: %v", err)
				}
			} else {
				if err != nil {
					t.Fatalf("one disputed issue blocked boot: %v", err)
				}
				if _, err = r.Spawn(ctx, rootSpec(t)); !errors.Is(err, runtime.ErrSiblingInUse) {
					t.Fatalf("launch passed conflicting owners: %v", err)
				}

			}
			if !reflect.DeepEqual(g.sandbox(first.Name), before) {
				t.Fatal("startup changed the serving Sandbox")
			}
		})
	}
}

func TestWarmRestartSkipsAHelloThatCannotReceiveAdoption(t *testing.T) {
	g := newWarmRig(t, 2, withTestBootTimeout())
	guests := g.awaitReadyGuests(2)
	first, spare := guests[0], guests[1]
	secondRuntime(t, g, func(o *Options) { o.Sandbox = g.opts.Sandbox })()
	hello := shimwire.LauncherHello{
		Token:   string(g.secret(poolSecretName(first.Name)).Data[LauncherTokenFile]),
		Sandbox: first.Name, PodUID: string(g.pod(first.Name).UID), LauncherID: "pending", Pool: true,
	}
	if handler, _, reason := g.r.LauncherResolver()(hello); handler == nil {
		t.Fatalf("refused the first guest's pool hello: %s", reason)
	}
	g.connectPool(spare.Name, g.pod(spare.Name).UID)
	g.awaitReadyGuests(1, first.UID)
	before := g.sandbox(first.Name)
	loc := g.spawn(rootSpec(t))
	if loc.Sandbox.Name != spare.Name || startsTo(g, rootToken) != 1 || !reflect.DeepEqual(g.sandbox(first.Name), before) {
		t.Fatal("a pending hello displaced the guest that could accept the assignment")
	}
}

func TestWarmRestartCanUseAnIdleGuestBeforeItsWatchCatchesUp(t *testing.T) {
	old := newWarmRig(t, 1)
	guest := old.awaitReadyGuests(1)[0]
	object, err := old.dyn.Tracker().Get(sandboxGVR, testNamespace, guest.Name)
	if err != nil {
		t.Fatal(err)
	}
	pod := old.pod(guest.Name)
	items := []k8sruntime.Object{object, pod, old.secret(poolSecretName(guest.Name)), gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})}
	old.stop()
	hold, release := make(chan struct{}), make(chan struct{})
	close(hold)
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	g := newRig(t, items, withWarmPool(1), withTestBootTimeout(), withHeldSandboxInformer(hold, release), func(g *rig, _ *Options) {
		g.uids.Store(1000)
		g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			body := string(a.(k8stesting.PatchAction).GetPatch())
			if strings.Contains(body, guestProgressPath()) {
				resume()
			}
			return false, nil, nil
		})
	})
	g.connectPool(guest.Name, pod.UID)
	g.awaitReadyGuests(1)
	location := g.spawn(rootSpec(t))
	if location.Sandbox.Name != guest.Name || location.Sandbox.PodUID != string(pod.UID) {
		t.Fatalf("startup left a usable warm Pod behind: got %s, want %s", location.Sandbox.Name, guest.Name)
	}
}

func TestWarmPoolRefusesGuestsWithoutTheMetadataDenialLabel(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	pod := g.pod(guest.Name).DeepCopy()
	delete(pod.Labels, goldenMetadataDenialLabel)
	if err := g.r.pods.GetStore().Update(pod); err != nil {
		t.Fatal(err)
	}
	for _, ready := range g.r.readyGuests(warmRepo) {
		if ready.UID == guest.UID {
			t.Fatal("a warm guest without the metadata denial label is eligible for adoption")
		}
	}
}

func TestAnAdoptedPodsStartNamesTheOwnersItReceives(t *testing.T) {
	t.Parallel()
	installs := &slotOwnerInstallations{owners: map[appauth.AppRole][]string{
		appauth.Implement: {"sjawhar"}, appauth.Review: {"acme", "sjawhar"},
	}}
	g := newWarmRig(t, 1, slotOwnerRig(installs))
	warm := g.awaitReadyGuests(1)[0]
	spec := workerSpec(t)
	loc := g.spawn(spec)
	if loc.Sandbox.Name != warm.Name {
		t.Fatalf("started in %s, want adopted pod %s", loc.Sandbox.Name, warm.Name)
	}
	frames := g.adoptionsOf(warm.Name)
	if len(frames) == 0 || len(frames[len(frames)-1].Roles[string(spec.Role)].GH) == 0 {
		t.Fatal("the adopted pod received no GitHub files for its tester slot")
	}
	if got, want := startedGitHubOwners(t, g, spec.Claim, spec.Role, "acme", "sjawhar"), []string{"acme", "sjawhar"}; !slices.Equal(got, want) {
		t.Errorf("adopted pod start names %q, want %q", got, want)
	}
}

func TestRepeatedAdoptionReadsCurrentCredentialsAfterTakingTheSendTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		server, peer := net.Pipe()
		defer peer.Close()
		pool := &warmPool{sessions: map[string]*poolSession{}}
		session := pool.accept("warm-pod", shimwire.LauncherHello{PodUID: "pod", LauncherID: "pool"})
		go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		session.sending <- struct{}{}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := session.adopt(ctx, false, func() (shimwire.LauncherAdopt, error) {
			t.Error("an adoption waiting on its sending lock read the slot before its deadline")
			return shimwire.LauncherAdopt{}, nil
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the held adoption did not honor the deadline: %v", err)
		}
		before := "before-retirement"
		after := "after-retirement"
		file := before
		done := make(chan error, 1)
		go func() {
			_, err := session.adopt(t.Context(), false, func() (shimwire.LauncherAdopt, error) {
				return shimwire.LauncherAdopt{Issue: testTree, Provision: map[string]string{"fixture": file}}, nil
			})
			done <- err
		}()
		synctest.Wait()
		file = after
		<-session.sending
		line, err := shimwire.NewReader(peer).ReadLine()
		if err != nil {
			t.Fatal(err)
		}
		frame, err := shimwire.Decode(line)
		adoption, ok := frame.(shimwire.LauncherAdopt)
		if err != nil || !ok || adoption.Provision["fixture"] != after {
			t.Fatal("the delayed adoption replayed files read before it could publish")
		}
		if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherAdoptResult{ID: adoption.ID, Issue: testTree, OK: true}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

// The Sandbox that an issue adopted is deleted before the end of its process was recorded. The issue's
// pod of today then has another name, and the pod's UID still tells whose process it was.
func TestAProcessInAnAdoptedPodThatIsGoneHasEnded(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	name := g.awaitReadyGuests(1)[0].Name
	loc := g.spawn(workerSpec(t))
	if loc.Sandbox.Name != name {
		t.Fatalf("started in %s, want the adopted pod %s", loc.Sandbox.Name, name)
	}
	if observed, err := g.r.Probe(g.ctx, loc); err != nil || observed.Kind != runtime.Alive {
		t.Fatalf("control: the process in the adopted pod is %s, %v, want alive", observed.Kind, err)
	}
	if err := errors.Join(g.dyn.Tracker().Delete(sandboxGVR, testNamespace, name), g.kube.Tracker().Delete(podsGVR, testNamespace, name)); err != nil {
		t.Fatal(err)
	}
	g.eventually("the issue to have a pod of another name", func() bool { return g.r.sandboxOf(loc.Claim) != name })
	if observed, err := g.r.Probe(g.ctx, loc); err != nil || observed.Kind != runtime.Gone {
		t.Errorf("the adopted pod is gone, and its process is %s, %v, want gone", observed.Kind, err)
	}
	if err := g.r.Stop(g.ctx, loc); err != nil {
		t.Errorf("the adopted pod is gone, and the stop of its process says %v", err)
	}
	// The connection of a pod's launcher ends with the pod.
	if session := launcherSessionOf(g, loc.Claim); session != nil && session.PodUID == loc.Sandbox.PodUID {
		session.Close()
	}
	if ended, err := g.r.TaskScopeEnd(g.ctx, loc, loc.Sandbox.Generation); err != nil || !ended {
		t.Errorf("the adopted pod is gone, and the end of its task scope is %t, %v, want ended", ended, err)
	}
	if err := g.r.StopTaskScope(g.ctx, loc, loc.Sandbox.Generation); err != nil {
		t.Errorf("the adopted pod is gone, and the stop of its task scope says %v", err)
	}
}

// A new issue of a repository with a warm pool takes a ready warm pod rather than making a pod of
// its own, and the pool makes another in its place at once, before its next timed pass. The
// adopted warm pod's Sandbox carries the issue's label and its tree, and keeps the pool's
// marker. The control: the issue's own Sandbox is never made.
func TestPoolRefillsAfterAdoption(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	first := g.awaitReadyGuests(1)[0]
	loc := g.spawn(rootSpec(t))
	if loc.Sandbox.Name != first.Name || loc.Sandbox.PodUID != string(g.pod(first.Name).UID) {
		t.Fatalf("the root's launch runs in %s pod %s, want the warm pod %s", loc.Sandbox.Name, loc.Sandbox.PodUID, first.Name)
	}
	if own := g.sandbox(SandboxName(rootToken)); own != nil {
		t.Errorf("control: the issue made its own Sandbox %s beside the warm pod it adopted", own.Name)
	}
	refill := g.awaitReadyGuests(1, first.UID)[0]
	if refill.Name == first.Name {
		t.Errorf("the refill %s took the adopted warm pod's name", refill.Name)
	}
	other := *loc.Sandbox
	other.Name, other.PodUID = refill.Name, string(g.pod(refill.Name).UID)
	wrong := loc
	wrong.Sandbox = &other
	wrong.Incarnation = runtime.SandboxIncarnation(other.PodUID, other.Generation)
	if err := wrong.Validate(); err != nil {
		t.Fatalf("invalid control locator: %v", err)
	}
	if err := g.r.checkLocator(wrong); err == nil {
		t.Fatal("accepted a locator for a different warm pod")
	}
	if err := g.r.checkLocator(loc); err != nil {
		t.Fatalf("refused the issue's adopted pod: %v", err)
	}
	adopted := g.sandbox(first.Name)
	if adopted.Labels[labelIssue] != testTree || adopted.Labels[labelTree] != testTree || adopted.Labels[labelPool] != poolGuest {
		t.Errorf("the adopted warm pod's labels are %v, want its issue, its tree and the pool's marker", adopted.Labels)
	}
	if got := adopted.Spec.PodTemplate.Metadata.Labels[labelIssue]; got != testTree {
		t.Errorf("the adopted warm pod's template carries issue %q, want %s", got, testTree)
	}
}

// A warm pod that a make which did not finish left Suspended (its pool Secret or its start failed
// after the create) is deleted by the next pass of the pool, which makes a ready one in its place,
// so one failure does not shrink the pool for good. The red run is the pass before this rule, which
// counted the Suspended pod as held and made none.
func TestPoolReplacesAWarmPodLeftSuspended(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	if _, err := g.r.mergePatch(g.ctx, guest, modeSuspended, map[string]*string{}, false); err != nil {
		t.Fatal(err)
	}
	g.eventually("the warm pod shown Suspended", func() bool {
		s, err := g.r.storedSandbox(guest.Name)
		return err == nil && s != nil && s.mode() == modeSuspended
	})
	g.r.pool.refill()
	g.awaitReadyGuests(1, guest.UID)
	g.eventually("the Suspended warm pod deleted", func() bool {
		s := g.sandbox(guest.Name)
		return s == nil || s.UID != guest.UID
	})
}

// The first launch into an adopted warm pod writes the gateway-class mark that the issue's record
// asks for onto the warm pod's template, which Agent Sandbox copies onto the running pod: a warm
// pod is built before any issue's record is read, at counter 0 and no label. The write is a patch
// of the template's metadata alone, which names no issue label. The control is the warm pod's
// template before the adoption, which carries counter 0 and no label, so what the test reads
// afterwards is the adoption's write.
func TestAdoptionWritesTheIssuesGatewayClassMark(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	before := g.sandbox(guest.Name).Spec.PodTemplate.Metadata
	if _, labelled := before.Labels[labelGatewayClass]; labelled || before.Annotations[gatewayClassSeqAnnotation] != "0" {
		t.Fatalf("control: the warm pod's template before adoption carries label %q and counter %q, want none and 0",
			before.Labels[labelGatewayClass], before.Annotations[gatewayClassSeqAnnotation])
	}
	g.store.setGatewayClass(testTree, p0(2))
	g.clearActions()
	g.spawn(rootSpec(t))
	after := g.sandbox(guest.Name).Spec.PodTemplate.Metadata
	if after.Labels[labelGatewayClass] != gatewayClassHigh || after.Annotations[gatewayClassSeqAnnotation] != "2" {
		t.Errorf("after the adoption the warm pod's template carries label %q and counter %q, want %q and 2",
			after.Labels[labelGatewayClass], after.Annotations[gatewayClassSeqAnnotation], gatewayClassHigh)
	}
	issueKey := labelPatchEscape.Replace(labelIssue)
	for _, a := range g.requests() {
		if a.verb == "patch" && a.resource == "sandboxes" && markPatched(a.patch) && strings.Contains(a.patch, issueKey) {
			t.Errorf("the mark's patch %s names the issue label", a.patch)
		}
	}
}

// The daemon labels the warm pod for its issue, its Sandbox (metadata and pod template) and then
// its pod, and only after the API server has accepted both does it send the pod's launcher the
// adoption with the issue's secrets. The order is read off the one sequence of requests the rig's
// fakes saw, into which the fake pool launcher writes each launcher_adopt it reads.
func TestAdoptionLabelsBeforeLauncherAdopt(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	g.clearActions()
	g.spawn(rootSpec(t))
	requests := g.requests()
	first := func(match func(action) bool) int { return slices.IndexFunc(requests, match) }
	issueKey := labelPatchEscape.Replace(labelIssue)
	sandboxLabel := first(func(a action) bool {
		return a.verb == "patch" && a.resource == "sandboxes" && a.name == guest.Name && strings.Contains(a.patch, issueKey)
	})
	podLabel := first(func(a action) bool {
		return a.verb == "patch" && a.resource == "pods" && a.name == guest.Name && strings.Contains(a.patch, issueKey)
	})
	adopt := first(func(a action) bool { return a.verb == "launcher_adopt" && a.name == guest.Name })
	if sandboxLabel < 0 || podLabel < 0 || adopt < 0 || sandboxLabel >= podLabel || podLabel >= adopt {
		t.Fatalf("the Sandbox's label patch is request %d, the pod's %d and the first launcher_adopt %d; want all three, in that order: %v",
			sandboxLabel, podLabel, adopt, requests)
	}
}

// adoptionSecretsHeld fails unless every secret of frame is what a Secret the Sandbox s owns
// holds: the store-token files its provisioning Secret's, and each role's launcher token and gh
// files that role's Secret's, each at the path the issue pod's projection would give it. It is the
// check that a warm pod is given only its own issue's secrets.
func adoptionSecretsHeld(g *rig, s *sandbox, frame shimwire.LauncherAdopt) error {
	owned := func(name string) (*corev1.Secret, error) {
		secret := g.secret(name)
		if secret == nil || !ownedBySandbox(secret.OwnerReferences, s.UID) {
			return nil, fmt.Errorf("no Secret %s owned by %s", name, s.Name)
		}
		return secret, nil
	}
	boot, err := owned(secretName(s.Name))
	if err != nil {
		return err
	}
	if frame.Provision[provisionTokenKey] != string(boot.Data[provisionTokenKey]) || frame.Provision[gitCacheCAKey] != string(boot.Data[gitCacheCASecretKey]) ||
		frame.Provision[gitCacheCASecretKey] != string(boot.Data[gitCacheCASecretKey]) {
		return fmt.Errorf("the store-token files are not what %s holds", boot.Name)
	}
	for role, files := range frame.Roles {
		secret, err := owned(roleSecretName(s.Name, claim.Role(role)))
		if err != nil {
			return err
		}
		if files.LauncherToken != string(secret.Data[LauncherTokenFile]) {
			return fmt.Errorf("role %s's launcher token is not %s's", role, secret.Name)
		}
		for path, body := range files.GH {
			var dirs []string
			for key := range secret.Data {
				if dir, ok := GitHubHostsDir(key); ok {
					dirs = append(dirs, dir)
				}
			}
			held := false
			for _, item := range ghItemsOf(dirs) {
				held = held || (item.Path == path && string(secret.Data[item.Key]) == body)
			}
			if !held {
				return fmt.Errorf("role %s's gh file %s is not what %s holds", role, path, secret.Name)
			}
		}
	}
	return nil
}

// Two issues of one repository each adopt a warm pod, and each pod's launcher is sent its own
// issue's secrets alone: every adoption a warm pod's launcher reads names its issue and holds what
// the Secrets of that warm pod's Sandbox hold, no launcher token of one reaches the other, and an
// adoption of one warm pod's Secrets cannot be sent to the other's pod, whose pool launcher is
// another connection. The control: the check refuses each warm pod's adoption measured against the
// other's Secrets.
func TestAdoptionWritesNoSecretToAnotherIssue(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 2)
	g.awaitReadyGuests(2)
	root := g.spawn(rootSpec(t))
	child := g.spawn(childSpec(t))
	if root.Sandbox.Name == child.Sandbox.Name || !strings.HasPrefix(root.Sandbox.Name, poolNamePrefix) || !strings.HasPrefix(child.Sandbox.Name, poolNamePrefix) {
		t.Fatalf("the two issues run in %s and %s, want two warm pods", root.Sandbox.Name, child.Sandbox.Name)
	}
	issues := map[string]string{root.Sandbox.Name: testTree, child.Sandbox.Name: "LEGION-209"}
	tokens := map[string][]string{}
	for name, issue := range issues {
		s := g.sandbox(name)
		frames := g.adoptionsOf(name)
		if len(frames) == 0 {
			t.Fatalf("warm pod %s's launcher was sent no adoption", name)
		}
		for _, frame := range frames {
			if frame.Issue != issue {
				t.Errorf("warm pod %s's launcher was sent an adoption of %s, want %s alone", name, frame.Issue, issue)
			}
			if err := adoptionSecretsHeld(g, s, frame); err != nil {
				t.Errorf("warm pod %s's adoption: %v", name, err)
			}
			for _, files := range frame.Roles {
				tokens[name] = append(tokens[name], files.LauncherToken)
			}
		}
	}
	for _, token := range tokens[root.Sandbox.Name] {
		if slices.Contains(tokens[child.Sandbox.Name], token) {
			t.Errorf("a launcher token of %s reached %s too", root.Sandbox.Name, child.Sandbox.Name)
		}
	}
	rootSandbox, childPod := g.sandbox(root.Sandbox.Name), g.pod(child.Sandbox.Name)
	if err := g.r.pushAdoption(g.ctx, rootSandbox, childPod); err == nil {
		t.Errorf("%s's adoption was sent to %s's pod", root.Sandbox.Name, child.Sandbox.Name)
	}
	if err := adoptionSecretsHeld(g, g.sandbox(child.Sandbox.Name), g.adoptionsOf(root.Sandbox.Name)[0]); err == nil {
		t.Error("control: the check took one warm pod's adoption for the other's Secrets")
	}
}

func TestAdoptedPodClosesAsAnIssuePod(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	first := g.awaitReadyGuests(1)[0]
	g.spawn(rootSpec(t))
	if name, held := g.r.IssueSandbox(testTree); !held || name != first.Name {
		t.Fatalf("control: the issue's Sandbox is %q (%t), want the warm pod %s it adopted", name, held, first.Name)
	}
	if err := g.r.SuspendIssue(g.ctx, testTree, testTree, authorized); err != nil {
		t.Fatalf("SuspendIssue = %v; want the adopted warm pod closed", err)
	}
	g.eventually("the adopted warm pod's Sandbox deleted", func() bool {
		s := g.sandbox(first.Name)
		return s == nil || s.UID != first.UID
	})
	g.awaitReadyGuests(1, first.UID)
	for _, guest := range g.r.storedGuests() {
		if guest.UID == first.UID {
			t.Errorf("the closed warm pod %s returned to the pool", guest.Name)
		}
	}
}

// issueKeyShape is an issue key of the tests' project as the issue label's admission policy holds
// the label value to it: LEGION-<number>, the number in Dispatch's form.
var issueKeyShape = regexp.MustCompile(`^LEGION-[1-9][0-9]*$`)

// daemonPodWriteAdmitted is the namespace's admission policy of the issue label
// (legion-issue-label-pods) read for an update of a pod by its own project's daemon, from
// old to updated: the pod runs as the daemon's own project's pod or controller account, its spec,
// every other label, its annotations, finalizers and owner references are as they were, and the
// issue label it carries, if any, is an issue key of the project.
func daemonPodWriteAdmitted(old, updated *corev1.Pod, accounts []string) error {
	switch {
	case !slices.Contains(accounts, old.Spec.ServiceAccountName):
		return fmt.Errorf("the pod runs as %q, no account of the daemon's project", old.Spec.ServiceAccountName)
	case !reflect.DeepEqual(old.Spec, updated.Spec):
		return fmt.Errorf("the write changes the pod's spec")
	case !reflect.DeepEqual(old.Annotations, updated.Annotations) || !reflect.DeepEqual(old.Finalizers, updated.Finalizers) ||
		!reflect.DeepEqual(old.OwnerReferences, updated.OwnerReferences):
		return fmt.Errorf("the write changes the pod's annotations, finalizers or owner references")
	}
	for key, value := range updated.Labels {
		if key != labelIssue && old.Labels[key] != value {
			return fmt.Errorf("the write sets label %s", key)
		}
	}
	for key := range old.Labels {
		if _, kept := updated.Labels[key]; key != labelIssue && !kept {
			return fmt.Errorf("the write removes label %s", key)
		}
	}
	if issue, held := updated.Labels[labelIssue]; held && !issueKeyShape.MatchString(issue) {
		return fmt.Errorf("the pod's issue label %q is no issue key of the project", issue)
	}
	return nil
}

// sandboxIssueLabelAdmitted is the same policy's rule for a Sandbox a daemon writes
// (legion-issue-label-sandboxes): its issue label and its pod template's, where it holds one,
// are issue keys of the project whose account the template runs as.
func sandboxIssueLabelAdmitted(s *sandbox, accounts []string) error {
	if !slices.Contains(accounts, s.Spec.PodTemplate.Spec.ServiceAccountName) {
		return fmt.Errorf("the template runs as %q, no account of the daemon's project", s.Spec.PodTemplate.Spec.ServiceAccountName)
	}
	for _, labels := range []map[string]string{s.Labels, s.Spec.PodTemplate.Metadata.Labels} {
		if issue, held := labels[labelIssue]; held && !issueKeyShape.MatchString(issue) {
			return fmt.Errorf("the issue label %q is no issue key of the project", issue)
		}
	}
	return nil
}

// applyPodPatch is pod with the JSON patch body applied, as the API server applies a daemon's
// patch of it.
func applyPodPatch(t *testing.T, pod *corev1.Pod, body string) *corev1.Pod {
	t.Helper()
	patch, err := jsonpatch.DecodePatch([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(pod)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := patch.Apply(encoded)
	if err != nil {
		t.Fatalf("apply %s: %v", body, err)
	}
	var updated corev1.Pod
	if err := json.Unmarshal(applied, &updated); err != nil {
		t.Fatal(err)
	}
	return &updated
}

// Every write the daemon makes to an adopted warm pod's pod and Sandbox during its adoption is one
// the namespace's issue-label admission policy admits from the project's daemon: the pod patch
// changes the issue label alone, to an issue key of the project, on a pod of the project's account; each
// Sandbox patch that names the issue label adds the issue's key on the Sandbox and its pod
// template and touches nothing else; and every other Sandbox patch, the tree label's and the
// gateway-class mark's, names no issue label and replaces no whole labels map, template metadata
// or template, which could drop the label, so the policy's match condition, a change of the issue
// label, does not select it. The issue's record asks for a mark, so the mark's patch is among
// them. The check reads each patch body the daemon sent. The controls: the same pod patch with the
// tree label added, and a Sandbox whose template carries another project's key, are each refused
// by the check.
func TestAdoptionPatchesChangeOnlyTheIssueLabel(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	before := g.pod(guest.Name).DeepCopy()
	g.store.setGatewayClass(testTree, p0(2))
	g.clearActions()
	g.spawn(rootSpec(t))
	accounts := []string{g.r.pod.ServiceAccount}
	issueKey, treeKey := labelPatchEscape.Replace(labelIssue), labelPatchEscape.Replace(labelTree)
	var podPatches, sandboxPatches []string
	for _, a := range g.requests() {
		switch {
		case a.verb == "patch" && a.resource == "pods" && a.name == guest.Name:
			podPatches = append(podPatches, a.patch)
		case a.verb == "patch" && a.resource == "sandboxes" && a.name == guest.Name && a.patch != "" && a.patch[0] == '[':
			sandboxPatches = append(sandboxPatches, a.patch)
		}
	}
	if len(podPatches) == 0 || len(sandboxPatches) == 0 {
		t.Fatalf("the adoption sent pod patches %v and Sandbox JSON patches %v, want both", podPatches, sandboxPatches)
	}
	pod := before
	for _, body := range podPatches {
		updated := applyPodPatch(t, pod, body)
		if err := daemonPodWriteAdmitted(pod, updated, accounts); err != nil {
			t.Errorf("pod patch %s: %v", body, err)
		}
		pod = updated
	}
	if pod.Labels[labelIssue] != testTree {
		t.Errorf("after the daemon's pod patches the pod's issue label is %q, want %s", pod.Labels[labelIssue], testTree)
	}
	var wroteTree, wroteMark bool
	for _, body := range sandboxPatches {
		var ops []jsonPatchOp
		if err := json.Unmarshal([]byte(body), &ops); err != nil {
			t.Fatal(err)
		}
		namesIssue := slices.ContainsFunc(ops, func(op jsonPatchOp) bool { return strings.HasSuffix(op.Path, "/"+issueKey) })
		for _, op := range ops {
			switch {
			case op.Op == "test":
			case strings.HasSuffix(op.Path, "/"+issueKey):
				if op.Op != "add" || op.Value != testTree ||
					(op.Path != "/metadata/labels/"+issueKey && op.Path != "/spec/podTemplate/metadata/labels/"+issueKey) {
					t.Errorf("Sandbox patch %s: %s %s = %v is no add of the issue's key on the Sandbox or its template", body, op.Op, op.Path, op.Value)
				}
			case op.Path == "/metadata/labels/"+treeKey && !namesIssue:
				wroteTree = true
			case (op.Path == markLabelPath || op.Path == markCounterPath) && !namesIssue:
				wroteMark = true
			default:
				whole := op.Path == "/spec/podTemplate" || op.Path == "/spec/podTemplate/metadata" || op.Path == "/metadata/labels" || op.Path == templateLabelsPath
				if namesIssue || whole {
					t.Errorf("Sandbox patch %s also writes %s %s", body, op.Op, op.Path)
				}
			}
		}
	}
	if !wroteTree || !wroteMark {
		t.Errorf("no Sandbox patch of its own wrote the tree label (%t) or the gateway-class mark (%t): %v", wroteTree, wroteMark, sandboxPatches)
	}
	if err := sandboxIssueLabelAdmitted(g.sandbox(guest.Name), accounts); err != nil {
		t.Errorf("the adopted Sandbox: %v", err)
	}
	withTree := `[{"op":"test","path":"/metadata/uid","value":"` + string(before.UID) + `"},` +
		`{"op":"add","path":"/metadata/labels/` + issueKey + `","value":"` + testTree + `"},` +
		`{"op":"add","path":"/metadata/labels/` + treeKey + `","value":"` + testTree + `"}]`
	if err := daemonPodWriteAdmitted(before, applyPodPatch(t, before, withTree), accounts); err == nil {
		t.Error("control: the check admitted a pod patch that also sets the tree label")
	}
	other := g.sandbox(guest.Name)
	other.Spec.PodTemplate.Metadata.Labels[labelIssue] = "OTHER-7"
	if err := sandboxIssueLabelAdmitted(other, accounts); err == nil {
		t.Error("control: the check admitted a template that carries another project's key")
	}
}

// storeTokenMountsOutsideVws are the mounts of the store-token volume in spec that neither the vws
// sidecar makes nor sit under the roles directory, which role-init covers in every role's
// namespace.
func storeTokenMountsOutsideVws(spec corev1.PodSpec) []string {
	var outside []string
	for _, c := range slices.Concat(spec.InitContainers, spec.Containers) {
		for _, m := range c.VolumeMounts {
			if m.Name != storeTokenVolume || c.Name == vwsContainer {
				continue
			}
			if !strings.HasPrefix(m.MountPath, RolesDir+"/") {
				outside = append(outside, c.Name+":"+m.MountPath)
			}
		}
	}
	return outside
}

// A warm pod's store-token volume, a small memory volume, is mounted read-only in the vws sidecar
// at the two directories its vwsd reads the git cache's token and CA from, and in the roles
// container under the roles directory alone, where the launcher writes them and role-init hides
// them from every role; the pod projects no issue's Secret at all, only its own pool token. The
// adoption the daemon sends the launcher carries the token and the CA, at the names the sidecar
// reads, from the issue's provisioning Secret. The control: the same pod with the volume mounted
// in the roles container at the provisioning directory, outside the roles directory, is refused
// by the check.
func TestAdoptionWritesTheStoreTokenForVwsOnly(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	spec := g.pod(guest.Name).Spec
	volume := slices.IndexFunc(spec.Volumes, func(v corev1.Volume) bool { return v.Name == storeTokenVolume })
	if volume < 0 || spec.Volumes[volume].EmptyDir == nil || spec.Volumes[volume].EmptyDir.Medium != corev1.StorageMediumMemory ||
		spec.Volumes[volume].EmptyDir.SizeLimit == nil {
		t.Fatalf("the warm pod's store-token volume is %+v, want a sized memory emptyDir", spec.Volumes)
	}
	for _, v := range spec.Volumes {
		if v.Secret != nil && v.Secret.SecretName != poolSecretName(guest.Name) && v.Secret.SecretName != ProvidersSecretName(testProject) {
			t.Errorf("the warm pod projects Secret %s, which no warm pod holds", v.Secret.SecretName)
		}
	}
	vws := spec.InitContainers[slices.IndexFunc(spec.InitContainers, func(c corev1.Container) bool { return c.Name == vwsContainer })]
	var vwsMounts []string
	for _, m := range vws.VolumeMounts {
		if m.Name == storeTokenVolume {
			if !m.ReadOnly {
				t.Errorf("the vws sidecar mounts the store-token volume at %s writable", m.MountPath)
			}
			vwsMounts = append(vwsMounts, m.MountPath)
		}
	}
	if !slices.Equal(vwsMounts, []string{ProvisionDir, vwsGitCacheCADir}) {
		t.Errorf("the vws sidecar mounts the store-token volume at %v, want %s and %s", vwsMounts, ProvisionDir, vwsGitCacheCADir)
	}
	if token, _ := flagValue(vws.Command, "--git-token-file"); token != ProvisionDir+"/"+provisionTokenKey {
		t.Errorf("vwsd reads its token from %s", token)
	}
	if outside := storeTokenMountsOutsideVws(spec); len(outside) != 0 {
		t.Errorf("the store-token volume is mounted outside the vws sidecar and the roles directory: %v", outside)
	}
	roles := spec.Containers[0]
	if !slices.ContainsFunc(roles.VolumeMounts, func(m corev1.VolumeMount) bool {
		return m.Name == storeTokenVolume && m.MountPath == RolesDir+"/"+launcher.StoreTokenDirName && !m.ReadOnly
	}) {
		t.Errorf("the roles container does not mount the store-token volume writable at %s/%s", RolesDir, launcher.StoreTokenDirName)
	}
	loc := g.spawn(rootSpec(t))
	boot := g.secret(secretName(loc.Sandbox.Name))
	for _, frame := range g.adoptionsOf(loc.Sandbox.Name) {
		if frame.Provision[provisionTokenKey] != string(boot.Data[provisionTokenKey]) || frame.Provision[gitCacheCAKey] != string(boot.Data[gitCacheCASecretKey]) {
			t.Errorf("the adoption's store-token files are %v, want the provisioning Secret's token and CA", frame.Provision)
		}
	}
	unmasked := *spec.DeepCopy()
	unmasked.Containers[0].VolumeMounts = append(unmasked.Containers[0].VolumeMounts, corev1.VolumeMount{Name: storeTokenVolume, MountPath: ProvisionDir})
	if outside := storeTokenMountsOutsideVws(unmasked); len(outside) == 0 {
		t.Error("control: the check passed the store-token volume mounted in the roles container outside the roles directory")
	}
}

// A warm pod's name is `pool-<project>-<owner>-<name>-<8 hex>-<index>`, at most a DNS label's 63
// characters: every project's daemon shares the namespace, and two repositories whose slugs
// coincide (acme/widgets-x and acme-widgets/x) still name two warm pods.
func TestWarmPodNames(t *testing.T) {
	t.Parallel()
	a, b := poolSandboxName("legion", ghrepo.MustParse("acme/widgets-x"), 0), poolSandboxName("legion", ghrepo.MustParse("acme-widgets/x"), 0)
	if a == b || !strings.HasPrefix(a, poolNamePrefix+"legion-acme-widgets-x-") || !strings.HasSuffix(a, "-0") {
		t.Errorf("names %q and %q, want two pool names that differ", a, b)
	}
	long := poolSandboxName("legion", ghrepo.MustParse("an-owner-with-a-long-name/a-repository-with-a-longer-name-still"), 12)
	if len(long) > maxNameLength || !strings.HasSuffix(long, "-12") {
		t.Errorf("long name %q (%d characters), want at most %d ending in its index", long, len(long), maxNameLength)
	}
}

// A pool launcher's hello, whose connection carries an issue's secrets at adoption, is accepted
// only with the warm pod's own pool token, from the pod the warm pod's Sandbox owns now, and only
// for a warm pod: a hello with another token, from another pod, or naming an issue's own Sandbox
// with that Sandbox's role token is refused. The control is the warm pod's own hello, which is
// accepted, so each refusal is the check's and not a resolver that refuses everything.
func TestPoolHelloNeedsTheWarmPodsOwnToken(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	pod := g.pod(guest.Name)
	token := string(g.secret(poolSecretName(guest.Name)).Data[LauncherTokenFile])
	if token == "" {
		t.Fatalf("warm pod %s's pool Secret holds no token", guest.Name)
	}
	own := shimwire.LauncherHello{Token: token, Sandbox: guest.Name, PodUID: string(pod.UID), LauncherID: "pool-hello-test", Pool: true}
	wrongToken, wrongPod := own, own
	wrongToken.Token = "not-" + token
	wrongPod.PodUID = "uid-of-another-pod"

	plain := newRig(t, []k8sruntime.Object{gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})},
		withOptions(func(o *Options) {
			o.Sandbox = virtualSandbox(&Virtual{Repositories: []string{warmRepo.String()}, DiskSize: resource.MustParse("64Gi"), GitCache: testVirtualGitCache, MetadataDenialLabel: goldenMetadataDenialLabel})
		}))
	loc := plain.spawn(rootSpec(t))
	roleToken := string(plain.secret(roleSecretName(loc.Sandbox.Name, claim.RoleArchitect)).Data[LauncherTokenFile])
	issueOwn := shimwire.LauncherHello{Token: roleToken, Sandbox: loc.Sandbox.Name, PodUID: loc.Sandbox.PodUID, LauncherID: "pool-hello-test", Pool: true}

	for name, tc := range map[string]struct {
		r     *Runtime
		hello shimwire.LauncherHello
	}{
		"another token":          {g.r, wrongToken},
		"another pod":            {g.r, wrongPod},
		"an issue's own Sandbox": {plain.r, issueOwn},
	} {
		if handler, _, refused := tc.r.LauncherResolver()(tc.hello); handler != nil || refused == "" {
			t.Errorf("%s: the pool hello was accepted (refusal %q)", name, refused)
		}
	}
	if handler, _, refused := g.r.LauncherResolver()(own); handler == nil || refused != "" {
		t.Errorf("control: the warm pod's own pool hello was refused: %q", refused)
	}
}

func TestWarmRestartRechecksAnInterruptedRebuild(t *testing.T) {
	for _, change := range []string{"new uid", "missing receipt", "missing reservation", "prior launch", "wrong issue", "changed reservation", "prior release", "new role"} {
		t.Run(change, func(t *testing.T) {
			old, s, _ := interruptedGuest(t, true, true)
			fired := false
			old.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				p := a.(k8stesting.PatchAction)
				if p.GetName() != s.Name || !strings.Contains(string(p.GetPatch()), modeSuspended) {
					return false, nil, nil
				}
				_, _, err := applySandboxPatches(generationTracker{old.dyn.Tracker()})(a)
				if err != nil {
					t.Fatal(err)
				}
				fired = true
				return true, nil, errors.New("lost the write")
			})
			if _, err := old.r.Spawn(old.ctx, rootSpec(t)); err == nil || !fired || startsTo(old, rootToken) != 0 {
				t.Fatalf("unexpected before restart: %v", err)
			}
			old.eventually("observed", func() bool { return old.pod(s.Name) == nil && old.sandbox(s.Name).condition(conditionSuspended) != nil })
			state := old.sandbox(s.Name)
			token := old.secret(poolSecretName(s.Name))
			old.stop()
			switch change {
			case "new uid":
				state.UID = "recreated-owner"
			case "missing receipt":
				delete(state.Annotations, guestRebuild)
			case "missing reservation":
				delete(state.Annotations, launcherImageAnnotation)
			case "prior launch":
				state.Annotations[addressesAnnotation(claim.RoleReviewer)] = "earlier"
			case "wrong issue":
				state.Annotations[launcherImageAnnotation] = provisioningGuest + "OTHER-2/other"
			case "changed reservation":
				state.Annotations[launcherImageAnnotation] = provisioningGuest + testTree + "/other"
			case "prior release":
				state.Annotations[secretsReleasedAnnotation] = "true"
			}
			obj, err := encodeSandbox(*state)
			if err != nil {
				t.Fatal(err)
			}
			items := []k8sruntime.Object{obj, token, gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})}
			if change == "new role" {
				items = append(items, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: roleSecretName(s.Name, claim.RoleReviewer), Namespace: testNamespace}})
			}
			g := newRig(t, items, withWarmPool(1), withTestBootTimeout(), func(g *rig, o *Options) { g.uids.Store(5000); o.Sandbox.Virtual.WarmPool = nil })
			g.launcher(rootToken)
			g.clearActions()
			if _, err := g.r.Spawn(g.ctx, rootSpec(t)); err == nil || startsTo(g, rootToken) != 0 || g.secret(secretName(s.Name)) != nil || g.sandbox(s.Name).mode() != modeSuspended {
				t.Fatalf("restarted without proof: %v", err)
			}
		})
	}
}

func TestWarmRestartWithANewerGatewayMark(t *testing.T) {
	old, s, _ := interruptedGuest(t, true, true)
	fired := false
	old.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		p := a.(k8stesting.PatchAction)
		if fired || p.GetName() != s.Name || !strings.Contains(string(p.GetPatch()), modeSuspended) {
			return false, nil, nil
		}
		_, _, err := applySandboxPatches(generationTracker{old.dyn.Tracker()})(a)
		if err != nil {
			t.Fatal(err)
		}
		fired = true
		return true, nil, errors.New("lost suspension")
	})
	if _, err := old.r.Spawn(old.ctx, rootSpec(t)); err == nil || !fired || startsTo(old, rootToken) != 0 {
		t.Fatalf("unexpected suspension: %v", err)
	}
	old.eventually("observed", func() bool { return old.pod(s.Name) == nil && old.sandbox(s.Name).condition(conditionSuspended) != nil })
	before := old.sandbox(s.Name)
	old.store.setGatewayClass(testTree, p0(18))
	got, err := old.r.WriteGatewayClass(old.ctx, runtime.GatewayClassTarget{Issue: testTree, SandboxUID: string(s.UID)})
	if err != nil || got.Outcome != runtime.GatewayClassWritten {
		t.Fatalf("gateway: %+v %v", got, err)
	}
	updated := old.sandbox(s.Name)
	if updated.Generation != before.Generation+1 || updated.mode() != modeSuspended || !markOf(updated).high() {
		t.Fatal("mark did not advance suspension")
	}
	t.Logf("gateway moved generation %d to %d", before.Generation, updated.Generation)
	updated.Status = before.Status
	stale, err := encodeSandbox(*updated)
	if err != nil {
		t.Fatal(err)
	}
	missing := newRig(t, []k8sruntime.Object{stale, old.secret(poolSecretName(s.Name)), gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})}, withoutController(), withWarmPool(1), withMeasuredBootTimeout(200*time.Millisecond), func(g *rig, o *Options) {
		o.Sandbox.Virtual.WarmPool = nil
		o.Store.(*fakeStore).setGatewayClass(testTree, p0(18))
	})
	if missing.sandbox(s.Name).condition(conditionSuspended) != nil {
		t.Fatal("expected an old observation")
	}
	if _, err := missing.r.Spawn(missing.ctx, rootSpec(t)); err == nil || missing.secret(secretName(s.Name)) != nil || startsTo(missing, rootToken) != 0 || !missing.sandbox(s.Name).rebuildingGuest() {
		t.Fatalf("old confirmation allowed recovery: %v", err)
	}
	missing.stop()
	for i := range updated.Status.Conditions {
		c := &updated.Status.Conditions[i]
		if c.Type == conditionSuspended {
			c.ObservedGeneration = updated.Generation
		}
	}
	obj, err := encodeSandbox(*updated)
	if err != nil {
		t.Fatal(err)
	}
	items := []k8sruntime.Object{obj, old.secret(poolSecretName(s.Name)), gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})}
	old.stop()
	g := newRig(t, items, withWarmPool(1), withTestBootTimeout(), func(g *rig, o *Options) {
		g.uids.Store(5000)
		o.Sandbox.Virtual.WarmPool = nil
		o.Store.(*fakeStore).setGatewayClass(testTree, p0(18))
	})
	g.launcher(rootToken)
	loc, err := g.r.Spawn(g.ctx, rootSpec(t))
	if err != nil {
		t.Logf("first retry: %v", err)
		loc, err = g.r.Spawn(g.ctx, rootSpec(t))
	}
	if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != s.Name || g.sandbox(s.Name).UID != s.UID || startsTo(g, rootToken) != 1 || !markOf(g.sandbox(s.Name)).high() {
		t.Fatalf("new gateway mark blocked recovery: %v", err)
	}
}

func lateColdCreate(t *testing.T) k8sruntime.Object {
	t.Helper()
	o := newWarmRig(t, 1, withTestBootTimeout(), func(g *rig, opts *Options) { opts.Sandbox.Virtual.WarmPool = nil })
	ctx, cancel := context.WithCancel(o.ctx)
	defer cancel()
	var delayed k8sruntime.Object
	o.dyn.PrependReactor("create", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		delayed = a.(k8stesting.CreateAction).GetObject().DeepCopyObject()
		cancel()
		return true, nil, context.Canceled
	})
	if _, err := o.r.Spawn(ctx, rootSpec(t)); err == nil || delayed == nil || o.sandbox(SandboxName(rootToken)) != nil {
		t.Fatalf("cold Create did not stop: %v", err)
	}
	o.stop()
	meta, err := metaOf(delayed)
	if err != nil {
		t.Fatal(err)
	}
	if meta.GetName() != SandboxName(rootToken) || meta.GetLabels()[labelIssue] != testTree || meta.GetUID() != "" {
		t.Fatal("wrong cold manifest")
	}
	meta.SetUID("late-cold")
	meta.SetResourceVersion(nextRigVersion())
	meta.SetGeneration(1)
	return delayed
}

func TestWarmRestartAfterDelayedColdCreate(t *testing.T) {
	for _, when := range []string{"label", "bound", "after start"} {
		t.Run(when, func(t *testing.T) {
			delayed := lateColdCreate(t)
			g := newWarmRig(t, 1, withTestBootTimeout())
			warm := g.awaitReadyGuests(1)[0]
			g.launcher(rootToken)
			sent := false
			send := func() {
				if err := g.dyn.Tracker().Create(sandboxGVR, delayed, testNamespace); err != nil {
					t.Fatal(err)
				}
				sent = true
				cur := g.sandbox(SandboxName(rootToken))
				if cur == nil || cur.mode() != modeSuspended || cur.UID != "late-cold" || len(cur.Spec.VolumeClaimTemplates) != 0 {
					t.Fatal("did not commit a never-started cold Create")
				}
			}
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				p := a.(k8stesting.PatchAction)
				body := string(p.GetPatch())
				if !sent && p.GetName() == warm.Name && (when == "label" && strings.Contains(body, labelPatchPath(labelIssue)) || when == "bound" && strings.Contains(body, boundGuest)) {
					send()
				}
				return false, nil, nil
			})
			loc, err := g.r.Spawn(g.ctx, rootSpec(t))
			if when == "after start" {
				if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != warm.Name || startsTo(g, rootToken) != 1 {
					t.Fatalf("first launch: %v", err)
				}
				send()
			} else if err == nil || loc.Sandbox != nil || startsTo(g, rootToken) != 0 || len(g.adoptionsOf(warm.Name)) != 0 {
				t.Fatalf("delayed Create permitted new work: starts=%d err=%v", startsTo(g, rootToken), err)
			}
			if !sent {
				t.Fatal("no delayed Create")
			}
			g.awaitReadyGuests(1, warm.UID)
			g.stop()
			r, err := configure(g.opts)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.start(t.Context(), g.clients); err != nil {
				t.Fatalf("cold Create blocked restart: %v", err)
			}
			cold := g.sandbox(SandboxName(rootToken))
			if cold == nil || cold.UID != "late-cold" || cold.mode() != modeSuspended || g.sandbox(warm.Name).UID != warm.UID || g.pod(SandboxName(rootToken)) != nil || g.secret(secretName(SandboxName(rootToken))) != nil {
				t.Fatal("changed the late or warm owner")
			}
			if _, err := r.Spawn(t.Context(), rootSpec(t)); !errors.Is(err, runtime.ErrSiblingInUse) {
				t.Fatalf("did not hold only the ambiguous issue: %v", err)
			}
		})
	}
}

func TestWarmRestartRefusesUnprovedProvision(t *testing.T) {
	for _, state := range []string{"foreign boot", "foreign role", "empty token", "bound", "lost role", "wrong issue", "missing record", "unavailable", "lost boot", "late uid", "late version", "partial delivery", "late role", "invalid token", "wrong workspace"} {
		t.Run(state, func(t *testing.T) {
			g, s, pod := provisionedReplacement(t, 2, true)
			role := templateRoles(s)[0]
			name := roleSecretName(s.Name, role)
			boot := secretName(s.Name)
			mutate := func(n string, edit func(*corev1.Secret)) {
				t.Helper()
				v := g.secret(n)
				if v == nil {
					t.Fatal("missing cut secret")
				}
				edit(v)
				if err := g.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), v, testNamespace); err != nil {
					t.Fatal(err)
				}
			}
			var changed bool
			switch state {
			case "foreign boot":
				mutate(boot, func(v *corev1.Secret) { v.OwnerReferences[0].UID = "other" })
			case "foreign role":
				mutate(name, func(v *corev1.Secret) { v.OwnerReferences[0].Name = "other" })
			case "empty token":
				mutate(name, func(v *corev1.Secret) { delete(v.Data, LauncherTokenFile) })
			case "bound":
				mutate(name, func(v *corev1.Secret) { v.Annotations[launcherPodUIDAnnotation] = "earlier" })
			case "wrong issue":
				mutate(boot, func(v *corev1.Secret) { v.Annotations[annotationIssue] = "OTHER-1" })
			case "missing record":
				mutate(boot, func(v *corev1.Secret) { delete(v.Annotations, adoptionRecordAnnotation) })
			case "lost boot", "lost role":
				n := name
				if state == "lost boot" {
					n = boot
				}
				if err := g.kube.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("secrets"), testNamespace, n); err != nil {
					t.Fatal(err)
				}
			case "unavailable":
				g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if a.(k8stesting.GetAction).GetName() == name {
						return true, nil, errors.New("unavailable")
					}
					return false, nil, nil
				})
			case "partial delivery":
				if _, err := g.r.patch(g.ctx, g.sandbox(s.Name), jsonPatchOp{Op: "replace", Path: guestProgressPath(), Value: boundGuest + "original"}); err != nil {
					t.Fatal(err)
				}
			case "invalid token":
				mutate(name, func(v *corev1.Secret) { v.Data[LauncherTokenFile] = []byte("corrupt") })
			case "wrong workspace":
				mutate(boot, func(v *corev1.Secret) {
					var record adoptionRecord
					if err := json.Unmarshal([]byte(v.Annotations[adoptionRecordAnnotation]), &record); err != nil {
						t.Fatal(err)
					}
					record.Workspace = "/another/workspace"
					raw, err := json.Marshal(record)
					if err != nil {
						t.Fatal(err)
					}
					v.Annotations[adoptionRecordAnnotation] = string(raw)
				})
			case "late uid", "late role", "late version":
				g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					p := a.(k8stesting.PatchAction)
					if changed || p.GetName() != s.Name || !strings.Contains(string(p.GetPatch()), modeSuspended) {
						return false, nil, nil
					}
					ok, obj, err := applySandboxPatches(generationTracker{g.dyn.Tracker()})(a)
					if err != nil {
						t.Fatal(err)
					}
					changed = true
					if state == "late version" {
						mutate(name, func(v *corev1.Secret) { v.ResourceVersion = nextRigVersion() })
					} else if state == "late uid" {
						mutate(boot, func(v *corev1.Secret) { v.UID = "another" })
					} else {
						mutate(name, func(v *corev1.Secret) { v.Annotations[launcherPodUIDAnnotation] = string(pod.UID) })
					}
					return ok, obj, nil
				})
			}
			g.clearActions()
			_, err := g.r.Spawn(g.ctx, rootSpec(t))
			if err == nil || startsTo(g, rootToken) != 0 || len(g.adoptionsOf(s.Name)) != 0 || changed != strings.HasPrefix(state, "late ") {
				t.Fatalf("unverified partial provisioning: %v changed=%t", err, changed)
			}
			for _, a := range g.writes() {
				if a.resource == "secrets" {
					t.Fatalf("unverified write: %v", a)
				}
			}
			if !changed && (g.sandbox(s.Name).mode() != modeRunning || g.pod(s.Name) == nil || g.pod(s.Name).UID != pod.UID) {
				t.Fatal("replaced an unproved Pod")
			}
		})
	}
}

func TestWarmRestartDoesNotDiscardAnAmbiguousColdOwner(t *testing.T) {
	for _, state := range []string{"lookalike", "other generation", "issued", "record", "owner", "account", "role", "release", "dependent", "read failed", "other tree", "retained", "mounted", "live pod", "missing proof", "orphan"} {
		t.Run(state, func(t *testing.T) {
			delayed := lateColdCreate(t)
			meta, err := metaOf(delayed)
			if err != nil {
				t.Fatal(err)
			}
			name := meta.GetName()
			g := newWarmRig(t, 1, withTestBootTimeout())
			warm := g.awaitReadyGuests(1)[0]
			g.launcher(rootToken)
			sent, hold := false, false
			g.r.projectReleaseHolds = func() bool { return hold }
			if state == "dependent" {
				pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "other-dependent", Namespace: testNamespace, UID: "another", OwnerReferences: []metav1.OwnerReference{{Name: name, UID: meta.GetUID(), Kind: "Sandbox", APIVersion: sandboxGVR.GroupVersion().String()}}}}
				if err := g.kube.Tracker().Add(pod); err != nil {
					t.Fatal(err)
				}
			}
			if state == "other generation" {
				meta.SetGeneration(2)
			}
			if state == "record" {
				meta.SetAnnotations(map[string]string{addressesAnnotation(claim.RoleReviewer): "prior"})
			}
			if state == "owner" {
				meta.SetOwnerReferences([]metav1.OwnerReference{{UID: "other"}})
			}
			if state == "other tree" {
				labels := meta.GetLabels()
				labels[labelTree] = "OTHER"
				meta.SetLabels(labels)
			}
			if state == "live pod" {
				if err := g.kube.Tracker().Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace, UID: "other"}}); err != nil {
					t.Fatal(err)
				}
			}
			if state == "account" || state == "retained" || state == "mounted" || state == "missing proof" || state == "orphan" {
				v := new(sandbox)
				raw, err := json.Marshal(delayed)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, v); err != nil {
					t.Fatal(err)
				}
				switch state {
				case "account":
					v.Spec.PodTemplate.Spec.ServiceAccountName = "foreign"
				case "retained":
					v.Spec.VolumeClaimTemplates = []volumeClaimTemplate{{}}
				case "mounted":
					v.Spec.PodTemplate.Spec.Volumes = append(v.Spec.PodTemplate.Spec.Volumes, corev1.Volume{VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "existing"}}})
				case "missing proof":
					v.Spec.PodTemplate.Spec.InitContainers = nil
				case "orphan":
					v.Finalizers = []string{"example.test/held"}
				}
				delayed, err = encodeSandbox(*v)
				if err != nil {
					t.Fatal(err)
				}
			}
			if state == "issued" || state == "role" {
				n := secretName(name)
				if state == "role" {
					n = roleSecretName(name, claim.RoleReviewer)
				}
				if err := g.kube.Tracker().Add(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: testNamespace}}); err != nil {
					t.Fatal(err)
				}
			}
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				p := a.(k8stesting.PatchAction)
				if !sent && p.GetName() == warm.Name && strings.Contains(string(p.GetPatch()), labelPatchPath(labelIssue)) {
					if err := g.dyn.Tracker().Create(sandboxGVR, delayed, testNamespace); err != nil {
						t.Fatal(err)
					}
					sent = true
					hold = state == "release"
				}
				return false, nil, nil
			})
			g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if sent && a.(k8stesting.GetAction).GetName() == name {
					if state == "read failed" {
						return true, nil, errors.New("unavailable")
					}

				}
				return false, nil, nil
			})
			g.dyn.PrependReactor("delete", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				del := a.(k8stesting.DeleteAction)
				if del.GetName() != name {
					return false, nil, nil
				}
				t.Fatal("attempted to delete an ambiguous owner")
				return true, nil, errors.New("ambiguous owner")
			})
			g.clearActions()
			_, err = g.r.Spawn(g.ctx, rootSpec(t))
			if !sent || err == nil || g.sandbox(name) == nil || len(g.adoptionsOf(warm.Name)) != 0 || startsTo(g, rootToken) != 0 {
				t.Fatalf("uncertain cold owner: sent=%t err=%v", sent, err)
			}
			if g.secret(secretName(warm.Name)) != nil {
				t.Fatal("provisioned despite a second owner")
			}
		})
	}
}

func TestWarmRestartFencesAnInFlightGatewayMark(t *testing.T) {
	g, s, _ := interruptedGuest(t, true, true)
	before := g.sandbox(s.Name)
	m := markOf(before)
	if !m.counted {
		t.Fatal("no original gateway counter")
	}
	ops := markOps(before, m, markWrite{op: markSet, high: true, seq: m.seq + 1})
	fired := false
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		p := a.(k8stesting.PatchAction)
		if fired || p.GetName() != s.Name || !strings.Contains(string(p.GetPatch()), modeSuspended) {
			return false, nil, nil
		}
		_, _, err := applySandboxPatches(generationTracker{g.dyn.Tracker()})(a)
		if err != nil {
			t.Fatal(err)
		}
		fired = true
		return true, nil, errors.New("lost suspension")
	})
	if _, err := g.r.Spawn(g.ctx, rootSpec(t)); err == nil || !fired || startsTo(g, rootToken) != 0 {
		t.Fatalf("suspend: %v", err)
	}
	if _, err := g.r.sendMark(g.ctx, before, ops); !apierrors.IsInvalid(err) {
		t.Fatalf("in-flight mark crossed suspension: %v", err)
	}
	if startsTo(g, rootToken) != 0 || markOf(g.sandbox(s.Name)).high() {
		t.Fatal("stale mark advanced the interrupted guest")
	}
}

func TestWarmRestartAfterEveryBinding(t *testing.T) {
	for count := 1; count <= len(claim.Roles); count++ {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			g, s, p := cutProvision(t, len(claim.Roles), count, true)
			loc, err := g.r.Spawn(g.ctx, rootSpec(t))
			if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != s.Name || loc.Sandbox.PodUID == string(p.UID) || g.sandbox(s.Name).UID != s.UID || poolGuestSpec(g.pod(s.Name).Spec) || startsTo(g, rootToken) != 1 || len(g.adoptionsOf(s.Name)) != 0 {
				t.Fatalf("binding cut %d: starts=%d adoption=%d err=%v", count, startsTo(g, rootToken), len(g.adoptionsOf(s.Name)), err)
			}
			wantBound(t, g, s.Name, loc.Sandbox.PodUID, claim.Roles...)
			for _, a := range g.writes() {
				if v, ok := a.object.(*corev1.Secret); ok && v.Annotations[launcherPodUIDAnnotation] == string(p.UID) {
					t.Fatal("credential bound to replacement guest")
				}
			}
		})
	}
}

func TestWarmRestartChecksTheCredentialAtHandoff(t *testing.T) {
	for _, change := range []string{"uid", "version", "bind", "missing", "appeared", "late version"} {
		t.Run(change, func(t *testing.T) {
			g, s, _ := provisionedReplacement(t, 2, true)
			role := templateRoles(s)[0]
			name := roleSecretName(s.Name, role)
			v := g.secret(name)
			prior := strings.TrimPrefix(s.Annotations[launcherImageAnnotation], provisioningGuest+testTree+"/")
			resource := corev1.SchemeGroupVersion.WithResource("secrets")
			confirmed, changed := false, false
			edit := func() {
				changed = true
				switch change {
				case "uid":
					v.UID = "other"
				case "version", "late version":
					v.ResourceVersion = nextRigVersion()
				case "bind":
					v.Annotations[launcherPodUIDAnnotation] = prior
				case "missing":
					if err := g.kube.Tracker().Delete(resource, testNamespace, name); err != nil {
						t.Fatal(err)
					}
					v = nil
					return
				case "appeared":
					name = roleSecretName(s.Name, templateRoles(s)[2])
					v.Name = name
					v.UID = "late"
					if err := g.kube.Tracker().Add(v); err != nil {
						t.Fatal(err)
					}
					return
				}
				if err := g.kube.Tracker().Update(resource, v, testNamespace); err != nil {
					t.Fatal(err)
				}
			}
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				p := a.(k8stesting.PatchAction)
				body := string(p.GetPatch())
				if !confirmed && p.GetName() == s.Name && strings.Contains(body, labelPatchEscape.Replace(guestRebuild)) && !strings.Contains(body, modeSuspended) {
					confirmed = true
					if change != "late version" {
						edit()
					}
				}
				return false, nil, nil
			})
			g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if confirmed && !changed && a.(k8stesting.GetAction).GetName() == name {
					edit()
				}
				return false, nil, nil
			})
			_, err := g.r.Spawn(g.ctx, rootSpec(t))
			if !changed || err == nil || !reflect.DeepEqual(v, g.secret(name)) || startsTo(g, rootToken) != 0 || len(g.adoptionsOf(s.Name)) != 0 {
				t.Fatalf("handoff changed=%t overwritten=%t starts=%d err=%v", changed, !reflect.DeepEqual(v, g.secret(name)), startsTo(g, rootToken), err)
			}
			if _, err = g.r.Spawn(g.ctx, rootSpec(t)); err == nil || !reflect.DeepEqual(v, g.secret(name)) || startsTo(g, rootToken) != 0 {
				t.Fatalf("reopened on retry: %v", err)
			}
		})
	}
}

func TestWarmRestartChecksAuthorityBeforeFirstStart(t *testing.T) {
	for _, at := range []string{"absent", "record", "written", "send"} {
		for _, loss := range []string{"release", "issue", "pool", "template"} {
			t.Run(at+"/"+loss, func(t *testing.T) {
				hold, events := make(chan struct{}), make(chan struct{})
				defer close(events)
				g := newWarmRig(t, 1, withHeldSandboxInformer(hold, events), withTestBootTimeout())
				w := g.awaitReadyGuests(1)[0]
				g.launcher(rootToken)
				fired, released := false, false
				g.r.projectReleaseHolds = func() bool { return released }
				alter := func() {
					if fired {
						return
					}
					close(hold)
					fired = true
					if loss == "release" {
						released = true
						return
					}
					s := g.sandbox(w.Name)
					switch loss {
					case "issue":
						delete(s.Labels, labelIssue)
					case "pool":
						delete(s.Labels, labelPool)
					case "template":
						delete(s.Spec.PodTemplate.Metadata.Labels, labelIssue)
					}
					s.ResourceVersion = nextRigVersion()
					obj, err := encodeSandbox(*s)
					if err != nil {
						t.Fatal(err)
					}
					if err := g.dyn.Tracker().Update(sandboxGVR, obj, testNamespace); err != nil {
						t.Fatal(err)
					}
				}
				g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if at == "absent" && a.(k8stesting.GetAction).GetName() == SandboxName(rootToken) && len(g.adoptionsOf(w.Name)) > 0 {
						alter()
					}
					return false, nil, nil
				})
				g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					p := a.(k8stesting.PatchAction)
					if (at == "record" || at == "written") && p.GetName() == w.Name && strings.Contains(string(p.GetPatch()), "addresses-") {
						if at == "written" {
							ok, obj, err := applySandboxPatches(generationTracker{g.dyn.Tracker()})(a)
							if err != nil {
								t.Fatal(err)
							}
							alter()
							return ok, obj, nil
						}
						alter()
					}
					return false, nil, nil
				})
				if at == "send" {
					g.r.launchers.beforeStart = func(context.Context, claim.Token) { alter() }
				}
				loc, err := g.r.Spawn(g.ctx, rootSpec(t))
				if !fired || err == nil || loc.Sandbox != nil || startsTo(g, rootToken) != 0 || released && !errors.Is(err, runtime.ErrProjectReleased) {
					t.Fatalf("authority lost: fired=%t starts=%d err=%v", fired, startsTo(g, rootToken), err)
				}
				if loss != "release" && at != "written" && at != "send" && g.sandbox(w.Name).Annotations[addressesAnnotation(claim.RoleArchitect)] != "" {
					t.Fatal("published addresses after owner change")
				}
			})
		}
	}
}

func TestWarmRestartLeavesAColdConflictLocal(t *testing.T) {
	for _, when := range []string{"foreign template", "finalizing", "in flight", "delayed Secret", "expired"} {
		t.Run(when, func(t *testing.T) {
			g := newWarmRig(t, 1, withTestBootTimeout())
			w := g.awaitReadyGuests(1)[0]
			live := g.spawn(rootSpec(t))
			g.awaitReadyGuests(1, w.UID)
			delayed := lateColdCreate(t)
			raw, err := json.Marshal(delayed)
			if err != nil {
				t.Fatal(err)
			}
			var other sandbox
			if err := json.Unmarshal(raw, &other); err != nil {
				t.Fatal(err)
			}
			name := other.Name
			switch when {
			case "foreign template":
				other.Spec.PodTemplate.Spec.Volumes = append(other.Spec.PodTemplate.Spec.Volumes, corev1.Volume{VolumeSource: corev1.VolumeSource{CSI: &corev1.CSIVolumeSource{Driver: "example.test"}}})
				other.Status.Conditions = []metav1.Condition{{Type: conditionReady, Status: metav1.ConditionTrue, ObservedGeneration: 1, Reason: reasonMultiplePods}}
			case "finalizing":
				now := metav1.Now()
				other.DeletionTimestamp = &now
				other.Finalizers = []string{"agents.x-k8s.io/sandbox"}
			case "in flight":
				other.Finalizers = []string{"agents.x-k8s.io/sandbox"}
			case "expired":
				other.CreationTimestamp = metav1.NewTime(g.r.now().Add(-time.Hour))
			}
			obj, err := encodeSandbox(other)
			if err != nil {
				t.Fatal(err)
			}
			g.stop()
			if err := g.dyn.Tracker().Create(sandboxGVR, obj, testNamespace); err != nil {
				t.Fatal(err)
			}
			deletes := 0
			g.dyn.PrependReactor("delete", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if n := a.(k8stesting.DeleteAction).GetName(); n == name || n == w.Name {
					deletes++
					return true, nil, nil
				}
				return false, nil, nil
			})
			if when == "delayed Secret" {
				if err := g.kube.Tracker().Add(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secretName(name), Namespace: testNamespace, UID: "credential"}}); err != nil {
					t.Fatal(err)
				}
			}
			r, err := configure(g.opts)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.start(t.Context(), g.clients); err != nil {
				t.Fatalf("one conflict blocked restart: deletes=%d err=%v", deletes, err)
			}
			if when == "expired" {
				if err := r.ReconcileOrphans(t.Context(), nil, 0); err != nil {
					t.Fatal(err)
				}
			}
			if deletes != 0 || g.sandbox(name) == nil || g.sandbox(w.Name) == nil || string(g.pod(w.Name).UID) != live.Sandbox.PodUID {
				t.Fatalf("conflicting resource not preserved: attempted deletes=%d", deletes)
			}
			if _, err := r.Spawn(t.Context(), rootSpec(t)); !errors.Is(err, runtime.ErrSiblingInUse) {
				t.Fatalf("disputed owner was usable: %v", err)
			}
		})
	}
}

func TestWarmRestartAfterLosingAnAppliedCredentialReply(t *testing.T) {
	for _, cut := range []string{"boot", "role", "new role", "last binding"} {
		t.Run(cut, func(t *testing.T) {
			var g *rig
			var s *sandbox
			if cut == "last binding" {
				g, s, _ = cutProvision(t, len(claim.Roles), len(claim.Roles), true)
			} else {
				g, s, _ = provisionedReplacement(t, 2, true)
			}
			role := templateRoles(s)[0]
			name := roleSecretName(s.Name, role)
			if cut == "boot" {
				name = secretName(s.Name)
			} else if cut == "new role" {
				name = roleSecretName(s.Name, templateRoles(s)[2])
			}
			fired := false
			g.kube.PrependReactor("*", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if fired || !a.Matches("create", "secrets") && !a.Matches("update", "secrets") {
					return false, nil, nil
				}
				v := a.(interface{ GetObject() k8sruntime.Object }).GetObject().(*corev1.Secret)
				if v.Name != name {
					return false, nil, nil
				}
				fired = true
				v.ResourceVersion = nextRigVersion()
				if v.UID == "" {
					v.UID = "created"
				}
				_, _, err := k8stesting.ObjectReaction(g.kube.Tracker())(a)
				if err != nil {
					t.Fatal(err)
				}
				return true, nil, errors.New("lost Secret reply")
			})
			if _, err := g.r.Spawn(g.ctx, rootSpec(t)); err == nil || !fired || startsTo(g, rootToken) != 0 {
				t.Fatalf("unexpected first result %t %v", fired, err)
			}
			obj, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, s.Name)
			if err != nil {
				t.Fatal(err)
			}
			items := []k8sruntime.Object{obj, g.secret(poolSecretName(s.Name)), g.secret(secretName(s.Name)), gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})}
			for _, role := range templateRoles(s) {
				if v := g.secret(roleSecretName(s.Name, role)); v != nil {
					items = append(items, v)
				}
			}
			g.stop()
			g = newRig(t, items, withWarmPool(1), withTestBootTimeout(), func(g *rig, o *Options) { g.uids.Store(5000); o.Sandbox.Virtual.WarmPool = nil })
			g.launcher(rootToken)
			loc, err := g.r.Spawn(g.ctx, rootSpec(t))
			if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != s.Name || startsTo(g, rootToken) != 1 || len(g.adoptionsOf(s.Name)) != 0 {
				t.Fatalf("lost reply blocked recovery: %v", err)
			}
		})
	}
}

func TestWarmRestartRefusesConflictingBindings(t *testing.T) {
	for _, kind := range []string{"bound", "gap", "different pod"} {
		t.Run(kind, func(t *testing.T) {
			g, s, p := cutProvision(t, len(claim.Roles), len(claim.Roles), true)
			first := g.secret(roleSecretName(s.Name, templateRoles(s)[0]))
			before := first.Annotations[launcherPodUIDAnnotation]
			if before == "" || before == string(p.UID) {
				t.Fatal("missing prior binding")
			}
			if kind == "bound" {
				marker := boundGuest + before
				if _, err := g.r.annotate(g.ctx, s, map[string]*string{launcherImageAnnotation: &marker}); err != nil {
					t.Fatal(err)
				}
			} else {
				if kind == "gap" {
					delete(first.Annotations, launcherPodUIDAnnotation)
				} else {
					first.Annotations[launcherPodUIDAnnotation] = string(p.UID)
				}
				if err := g.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), first, testNamespace); err != nil {
					t.Fatal(err)
				}
			}
			g.clearActions()
			if _, err := g.r.Spawn(g.ctx, rootSpec(t)); !errors.Is(err, runtime.ErrSiblingInUse) || startsTo(g, rootToken) != 0 || len(g.adoptionsOf(s.Name)) != 0 || g.pod(s.Name).UID != p.UID || !reflect.DeepEqual(g.secret(first.Name), first) {
				t.Fatalf("overrode %s: %v", kind, err)
			}
		})
	}
}
func TestWarmRestartSeesTheOwnerBeyondTheWatch(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprint(existing), func(t *testing.T) {
			hold, events := make(chan struct{}), make(chan struct{})
			defer close(events)
			g := newWarmRig(t, 1, withHeldSandboxInformer(hold, events), withOptions(func(o *Options) { o.Sandbox.Virtual.WarmPool = nil }), withTestBootTimeout())
			if existing {
				if err := g.dyn.Tracker().Create(sandboxGVR, lateColdCreate(t), testNamespace); err != nil {
					t.Fatal(err)
				}
				g.eventually("the cold Sandbox", func() bool { s, _ := g.r.storedSandbox(SandboxName(rootToken)); return s != nil })
			}
			close(hold)
			guest := g.r.guestManifest(warmRepo, poolSandboxName(testProject, warmRepo, 7))
			guest.UID = "older"
			guest.ResourceVersion = nextRigVersion()
			guest.Labels[labelIssue] = testTree
			guest.Spec.PodTemplate.Metadata.Labels[labelIssue] = testTree
			obj, err := encodeSandbox(guest)
			if err != nil {
				t.Fatal(err)
			}
			if err := g.dyn.Tracker().Create(sandboxGVR, obj, testNamespace); err != nil {
				t.Fatal(err)
			}
			g.clearActions()
			if _, err := g.r.Spawn(g.ctx, rootSpec(t)); !errors.Is(err, runtime.ErrSiblingInUse) || startsTo(g, rootToken) != 0 || len(g.writes()) != 0 {
				t.Fatalf("launch crossed an unseen owner: writes=%d starts=%d err=%v", len(g.writes()), startsTo(g, rootToken), err)
			}
		})
	}
}

func TestWarmRestartChecksFreshPodAuthority(t *testing.T) {
	for _, point := range []string{"before running", "before binding", "second owner", "release"} {
		t.Run(point, func(t *testing.T) {
			g, s, _ := provisionedReplacement(t, 2, true)
			target := roleSecretName(s.Name, templateRoles(s)[0])
			var changed *corev1.Secret
			var fired bool
			change := func() {
				fired = true
				changed = g.secret(target)
				changed.UID = "substituted"
				changed.ResourceVersion = nextRigVersion()
				if err := g.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), changed, testNamespace); err != nil {
					t.Fatal(err)
				}
			}
			switch point {
			case "before running":
				g.r.launchBeforeRunning = func(context.Context, runtime.GatewayClassTarget) { change() }
			case "before binding":
				g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if !fired && a.(k8stesting.GetAction).GetName() == target && g.sandbox(s.Name).mode() == modeRunning && !poolGuestSpec(g.sandbox(s.Name).Spec.PodTemplate.Spec) {
						change()
					}
					return false, nil, nil
				})
			case "second owner":
				delayed := lateColdCreate(t)
				g.r.launchers.beforeStart = func(context.Context, claim.Token) {
					fired = true
					if err := g.dyn.Tracker().Create(sandboxGVR, delayed, testNamespace); err != nil {
						t.Fatal(err)
					}
				}
			case "release":
				g.r.projectReleaseHolds = func() bool { return fired }
				g.r.launchers.beforeStart = func(context.Context, claim.Token) { fired = true }
			}
			loc, err := g.r.Spawn(g.ctx, rootSpec(t))
			if !fired || err == nil || loc.Sandbox != nil || startsTo(g, rootToken) != 0 || changed != nil && !reflect.DeepEqual(changed, g.secret(target)) || point == "release" && !errors.Is(err, runtime.ErrProjectReleased) {
				t.Fatalf("fresh pod authority: fired=%t starts=%d err=%v", fired, startsTo(g, rootToken), err)
			}
		})
	}
}

func restartAssigned(t *testing.T, g *rig, s *sandbox) *rig {
	t.Helper()
	obj, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, s.Name)
	if err != nil {
		t.Fatal(err)
	}
	items := []k8sruntime.Object{obj, g.secret(poolSecretName(s.Name)), g.secret(secretName(s.Name)), gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})}
	for _, role := range templateRoles(s) {
		if v := g.secret(roleSecretName(s.Name, role)); v != nil {
			items = append(items, v)
		}
	}
	if p := g.pod(s.Name); p != nil {
		items = append(items, p)
	}
	g.stop()
	g = newRig(t, items, withWarmPool(1), withTestBootTimeout(), func(g *rig, o *Options) { g.uids.Store(5000); o.Sandbox.Virtual.WarmPool = nil })
	if p := g.pod(s.Name); p != nil && poolGuestSpec(p.Spec) {
		g.connectPool(s.Name, p.UID)
		g.eventually("pool after restart", func() bool { return g.r.pool.session(s.Name, string(p.UID)) != nil })
		g.connect(rootToken)
		g.eventually("role on its original pod", func() bool { _, ok := g.r.launchers.State(rootToken, string(p.UID)); return ok })
		return g
	}
	g.launcher(rootToken)
	return g
}
func TestWarmRestartChecksEveryAddressRetry(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		for _, restart := range []bool{false, true} {
			for _, change := range []string{"release", "cold", "boot", "role", "current"} {
				t.Run(fmt.Sprintf("fresh=%t/restart=%t/%s", fresh, restart, change), func(t *testing.T) {
					var g *rig
					var s *sandbox
					if fresh {
						g, s, _ = provisionedReplacement(t, 2, true)
					} else {
						g = newWarmRig(t, 1, withTestBootTimeout())
						s = g.awaitReadyGuests(1)[0]
						g.launcher(rootToken)
					}
					var released bool
					g.r.projectReleaseHolds = func() bool { return released }
					g.r.launchers.beforeStart = func(context.Context, claim.Token) { released = true }
					if _, err := g.r.Spawn(g.ctx, rootSpec(t)); !errors.Is(err, runtime.ErrProjectReleased) || startsTo(g, rootToken) != 0 || g.sandbox(s.Name).Annotations[addressesAnnotation(claim.RoleArchitect)] == "" {
						t.Fatalf("missing accepted address cut: %v", err)
					}
					uid := g.pod(s.Name).UID
					if restart {
						g = restartAssigned(t, g, s)
					}
					released = false
					delayed := lateColdCreate(t)
					fired := false
					g.r.projectReleaseHolds = func() bool { return released }
					g.r.launchers.beforeStart = func(context.Context, claim.Token) {
						fired = true
						switch change {
						case "boot", "role":
							name := secretName(s.Name)
							if change == "role" {
								name = roleSecretName(s.Name, claim.RoleArchitect)
							}
							v := g.secret(name)
							v.ResourceVersion = nextRigVersion()
							if err := g.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), v, testNamespace); err != nil {
								t.Fatal(err)
							}
						case "release":
							released = true
						case "cold":
							if err := g.dyn.Tracker().Create(sandboxGVR, delayed, testNamespace); err != nil {
								t.Fatal(err)
							}
						}
					}
					loc, err := g.r.Spawn(g.ctx, rootSpec(t))
					if change == "current" {
						if err != nil || !fired || loc.Sandbox == nil || loc.Sandbox.PodUID != string(uid) || startsTo(g, rootToken) != 1 {
							t.Fatalf("authorized retry: fired=%t err=%v", fired, err)
						}
						return
					}
					if !fired || err == nil || startsTo(g, rootToken) != 0 || loc.Sandbox != nil || released && !errors.Is(err, runtime.ErrProjectReleased) {
						t.Fatalf("retry allowed after address write: fired=%t starts=%d err=%v", fired, startsTo(g, rootToken), err)
					}
				})
			}
		}
	}
}
func TestWarmRestartKeepsTheInstalledCredentialProof(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, loss := range []string{"new uid", "new version", "late binding", "missing", "current"} {
			t.Run(fmt.Sprintf("restart=%t/%s", restart, loss), func(t *testing.T) {
				g, s, _ := provisionedReplacement(t, 2, true)
				var released bool
				g.r.projectReleaseHolds = func() bool { return released }
				g.r.launchAfterTemplate = func(context.Context, runtime.GatewayClassTarget) { released = true }
				if _, err := g.r.Spawn(g.ctx, rootSpec(t)); !errors.Is(err, runtime.ErrProjectReleased) || !released || startsTo(g, rootToken) != 0 || g.pod(s.Name) != nil || poolGuestSpec(g.sandbox(s.Name).Spec.PodTemplate.Spec) {
					t.Fatalf("missed template cut: %v", err)
				}
				role := templateRoles(s)[0]
				name := roleSecretName(s.Name, role)
				v := g.secret(name)
				resource := corev1.SchemeGroupVersion.WithResource("secrets")
				switch loss {
				case "new uid":
					v.UID = "other"
				case "new version":
					v.ResourceVersion = nextRigVersion()
				case "late binding":
					v.Annotations[launcherPodUIDAnnotation] = "earlier"
				case "missing":
					if err := g.kube.Tracker().Delete(resource, testNamespace, name); err != nil {
						t.Fatal(err)
					}
					v = nil
				}
				if v != nil && loss != "current" {
					if err := g.kube.Tracker().Update(resource, v, testNamespace); err != nil {
						t.Fatal(err)
					}
				}
				released = false
				g.r.launchAfterTemplate = nil
				if restart {
					g = restartAssigned(t, g, s)
				}
				g.clearActions()
				loc, err := g.r.Spawn(g.ctx, rootSpec(t))
				if loss == "current" {
					if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != s.Name || startsTo(g, rootToken) != 1 {
						t.Fatalf("verified template retry: %v", err)
					}
					return
				}
				if err == nil || startsTo(g, rootToken) != 0 || !reflect.DeepEqual(v, g.secret(name)) {
					t.Fatalf("template proof lost: overwritten=%t starts=%d err=%v", !reflect.DeepEqual(v, g.secret(name)), startsTo(g, rootToken), err)
				}
			})
		}
	}
}
func TestWarmRestartStopsBeforeDeliveringCredentials(t *testing.T) {
	for _, point := range []string{"fresh wait", "fresh binding", "warm binding", "warm label", "warm frame"} {
		t.Run(point, func(t *testing.T) {
			var g *rig
			var s *sandbox
			if strings.HasPrefix(point, "fresh") {
				g, s, _ = provisionedReplacement(t, 2, true)
			} else {
				g = newWarmRig(t, 1, withTestBootTimeout())
				s = g.awaitReadyGuests(1)[0]
				g.launcher(rootToken)
			}
			var released atomic.Bool
			g.r.projectReleaseHolds = released.Load
			var bindings atomic.Int32
			var late atomic.Int32
			prefix := s.Name + "-"
			var armed atomic.Bool
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				p := a.(k8stesting.PatchAction)
				if p.GetName() != s.Name {
					return false, nil, nil
				}
				body := string(p.GetPatch())
				if point == "warm label" && strings.Contains(body, labelPatchPath(labelIssue)) {
					released.Store(true)
				}
				if point == "warm frame" && strings.Contains(body, boundGuest) {
					armed.Store(true)
				}
				return false, nil, nil
			})
			g.kube.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if point == "fresh wait" && a.(k8stesting.GetAction).GetName() == s.Name && g.sandbox(s.Name).mode() == modeRunning && !poolGuestSpec(g.sandbox(s.Name).Spec.PodTemplate.Spec) {
					released.Store(true)
				}
				return false, nil, nil
			})
			g.kube.PrependReactor("*", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.GetVerb() == "get" && armed.Load() && a.(k8stesting.GetAction).GetName() == roleSecretName(s.Name, templateRoles(s)[len(templateRoles(s))-1]) {
					released.Store(true)
				}
				if a.GetVerb() != "update" && a.GetVerb() != "create" {
					return false, nil, nil
				}
				v := a.(interface{ GetObject() k8sruntime.Object }).GetObject().(*corev1.Secret)
				if !strings.HasPrefix(v.Name, prefix) {
					return false, nil, nil
				}
				if released.Load() {
					late.Add(1)
				}
				if v.Annotations[launcherPodUIDAnnotation] != "" && bindings.Add(1) == 1 && strings.HasSuffix(point, "binding") {
					released.Store(true)
				}
				return false, nil, nil
			})
			_, err := g.r.Spawn(g.ctx, rootSpec(t))
			if !released.Load() || !errors.Is(err, runtime.ErrProjectReleased) || late.Load() != 0 || len(g.adoptionsOf(s.Name)) != 0 || startsTo(g, rootToken) != 0 {
				t.Fatalf("after hold: fired=%t writes=%d bindings=%d deliveries=%d starts=%d err=%v", released.Load(), late.Load(), bindings.Load(), len(g.adoptionsOf(s.Name)), startsTo(g, rootToken), err)
			}
		})
	}
}
func TestWarmRestartClosesTheLaterReadWindow(t *testing.T) {
	for _, point := range []string{"list", "pod", "owner"} {
		t.Run(point, func(t *testing.T) {
			g := newWarmRig(t, 1, withTestBootTimeout())
			s := g.awaitReadyGuests(1)[0]
			g.launcher(rootToken)
			delayed := lateColdCreate(t)
			var armed, fired atomic.Bool
			arrive := func() {
				if armed.Load() && fired.CompareAndSwap(false, true) {
					if err := g.dyn.Tracker().Create(sandboxGVR, delayed, testNamespace); err != nil {
						t.Error(err)
					}
				}
			}
			g.r.launchers.beforeStart = func(context.Context, claim.Token) { armed.Store(true) }
			g.dyn.PrependReactor("list", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if point == "list" {
					arrive()
				}
				return false, nil, nil
			})
			g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if point == "owner" && a.(k8stesting.GetAction).GetName() == s.Name {
					arrive()
				}
				return false, nil, nil
			})
			g.kube.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if point == "pod" && a.(k8stesting.GetAction).GetName() == s.Name {
					arrive()
				}
				return false, nil, nil
			})
			_, err := g.r.Spawn(g.ctx, rootSpec(t))
			_, again := g.r.Spawn(g.ctx, workerSpec(t))
			if !fired.Load() || !errors.Is(err, runtime.ErrSiblingInUse) || !errors.Is(again, runtime.ErrSiblingInUse) || startsTo(g, rootToken)+startsTo(g, workerToken) != 0 || g.sandbox(s.Name) == nil || g.sandbox(SandboxName(rootToken)) == nil {
				t.Fatalf("late Create: fired=%t starts=%d second=%d err=%v second err=%v", fired.Load(), startsTo(g, rootToken), startsTo(g, workerToken), err, again)
			}
		})
	}
}
func TestWarmRestartBindsOnlyTheIssuedPod(t *testing.T) {
	for _, when := range []string{"binding", "addresses"} {
		for _, loss := range []string{"boot", "bound role", "last role", "changed token", "current"} {
			t.Run(when+"/"+loss, func(t *testing.T) {
				g, s, _ := provisionedReplacement(t, 2, true)
				var released atomic.Bool
				g.r.projectReleaseHolds = released.Load
				if when == "binding" {
					g.kube.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
						v := a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
						if v.Annotations[launcherPodUIDAnnotation] != "" && !released.Swap(true) {
							v.ResourceVersion = nextRigVersion()
							if err := g.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), v, testNamespace); err != nil {
								t.Fatal(err)
							}
							return true, nil, errors.New("lost bound reply")
						}
						return false, nil, nil
					})
				} else {
					g.r.launchers.beforeStart = func(context.Context, claim.Token) { released.Store(true) }
				}
				if _, err := g.r.Spawn(g.ctx, rootSpec(t)); err == nil || !released.Load() || startsTo(g, rootToken) != 0 {
					t.Fatalf("missed stop: %v", err)
				}
				uid := g.pod(s.Name).UID
				roles := templateRoles(s)
				name := roleSecretName(s.Name, roles[0])
				if loss == "boot" {
					name = secretName(s.Name)
				} else if loss == "last role" {
					name = roleSecretName(s.Name, roles[len(roles)-1])
				}
				v := g.secret(name)
				if loss != "current" {
					if loss == "changed token" {
						v.Data[LauncherTokenFile] = []byte(strings.Repeat("7", 64))
					} else {
						v.UID = "substitution"
					}
					v.ResourceVersion = nextRigVersion()
					if err := g.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), v, testNamespace); err != nil {
						t.Fatal(err)
					}
				}
				g = restartAssigned(t, g, s)
				loc, err := g.r.Spawn(g.ctx, rootSpec(t))
				if loss == "current" {
					if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != string(uid) || startsTo(g, rootToken) != 1 {
						t.Fatalf("same Pod retry: replaced=%t starts=%d err=%v", g.pod(s.Name).UID != uid, startsTo(g, rootToken), err)
					}
					return
				}
				if err == nil || startsTo(g, rootToken) != 0 || !reflect.DeepEqual(g.secret(name), v) || g.pod(s.Name).UID != uid {
					t.Fatalf("reopened after %s: starts=%d overwritten=%t err=%v", when, startsTo(g, rootToken), !reflect.DeepEqual(g.secret(name), v), err)
				}
			})
		}
	}
}

func TestWarmRestartSerializesBothOwnerNames(t *testing.T) {
	g := newWarmRig(t, 1, withTestBootTimeout())
	g.awaitReadyGuests(1)
	loc := g.spawn(rootSpec(t))
	if loc.Sandbox.Name == SandboxName(rootToken) {
		t.Fatal("expected a warm owner")
	}
	var checked atomic.Bool
	g.r.launchers.beforeStart = func(_ context.Context, token claim.Token) {
		if token != workerToken {
			return
		}
		checked.Store(true)
		for _, name := range []string{SandboxName(rootToken), loc.Sandbox.Name} {
			if unlock, ok := g.r.tryLockPod(name); ok {
				unlock()
				t.Errorf("launch left %s available", name)
			}
		}
	}
	next := g.spawn(workerSpec(t))
	if !checked.Load() || loc.Sandbox.PodUID != next.Sandbox.PodUID || startsTo(g, rootToken) != 1 || startsTo(g, workerToken) != 1 {
		t.Fatal("roles did not share the owner")
	}
}

func interruptedGuestCleanup(t *testing.T, fresh bool) (*rig, *sandbox, func() bool, func()) {
	t.Helper()
	var g *rig
	var s *sandbox
	if fresh {
		g, s, _ = provisionedReplacement(t, 2, true)
	} else {
		g = newWarmRig(t, 1, withTestBootTimeout())
		s = g.awaitReadyGuests(1)[0]
		g.launcher(rootToken)
	}
	var refused, allow atomic.Bool
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		p := a.(k8stesting.PatchAction)
		if allow.Load() || p.GetName() != s.Name || startsTo(g, rootToken) == 0 {
			return false, nil, nil
		}
		var ops []jsonPatchOp
		if json.Unmarshal(p.GetPatch(), &ops) == nil {
			for _, op := range ops {
				if op.Op == "remove" && strings.HasSuffix(op.Path, labelPatchEscape.Replace(guestRebuild)) {
					refused.Store(true)
					return true, nil, errors.New("receipt not cleared")
				}
			}
		}
		return false, nil, nil
	})
	loc, err := g.r.Spawn(g.ctx, rootSpec(t))
	if err != nil || loc.Sandbox == nil {
		t.Fatal(err)
	}
	live := func() bool {
		state, ok := g.r.launchers.State(rootToken, loc.Sandbox.PodUID)
		return ok && state.Child != nil && state.Child.Generation == 1 && state.Child.PID == 42
	}
	g.eventually("reported child", live)
	g.eventually("assigned Pod and receipt", func() bool {
		p := g.r.storedPod(s.Name)
		observed, err := g.r.storedSandbox(s.Name)
		return err == nil && observed != nil && observed.UID == s.UID && observed.Annotations[guestRebuild] == g.sandbox(s.Name).Annotations[guestRebuild] && p != nil && string(p.UID) == loc.Sandbox.PodUID && p.Labels[labelIssue] == testTree && p.Status.Phase == corev1.PodRunning
	})
	if !refused.Load() || g.sandbox(s.Name).Annotations[guestRebuild] == "" {
		t.Fatal("cleanup was not interrupted")
	}
	return g, s, live, func() { allow.Store(true) }
}

func TestWarmRestartDoesNotReissueAStartedRole(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprint(fresh), func(t *testing.T) {
			g, _, live, _ := interruptedGuestCleanup(t, fresh)
			_, err := g.r.Spawn(g.ctx, rootSpec(t))
			if err == nil || startsTo(g, rootToken) != 1 || !live() {
				t.Fatalf("issued again: starts=%d live=%t err=%v", startsTo(g, rootToken), live(), err)
			}
		})
	}
}

func TestWarmRestartKeepsPendingCredentialsDuringRefresh(t *testing.T) {
	g, s, _ := provisionedReplacement(t, 2, true)
	var held atomic.Bool
	g.r.projectReleaseHolds = held.Load
	g.r.launchers.beforeStart = func(context.Context, claim.Token) { held.Store(true) }
	if _, err := g.r.Spawn(g.ctx, rootSpec(t)); !errors.Is(err, runtime.ErrProjectReleased) {
		t.Fatal(err)
	}
	g = restartAssigned(t, g, s)
	name := secretName(s.Name)
	before := g.secret(name)
	g.r.refreshGitHubCredentials(g.ctx)
	if !reflect.DeepEqual(before, g.secret(name)) {
		t.Fatal("credential refresh replaced the pending boot Secret")
	}
	if _, err := g.r.Spawn(g.ctx, rootSpec(t)); err != nil || startsTo(g, rootToken) != 1 {
		t.Fatalf("launch after refresh: %v", err)
	}
	g.r.refreshGitHubCredentials(g.ctx)
	if reflect.DeepEqual(before, g.secret(name)) {
		t.Fatal("the serving role never received the changed cache CA")
	}
}

func TestWarmRestartRefusesAnInstalledTemplateWithoutItsReceipt(t *testing.T) {
	g, s, _ := provisionedReplacement(t, 2, true)
	var held atomic.Bool
	g.r.projectReleaseHolds = held.Load
	g.r.launchAfterTemplate = func(context.Context, runtime.GatewayClassTarget) { held.Store(true) }
	if _, err := g.r.Spawn(g.ctx, rootSpec(t)); !errors.Is(err, runtime.ErrProjectReleased) {
		t.Fatal(err)
	}
	pending := g.sandbox(s.Name)
	delete(pending.Annotations, guestRebuild)
	pending.ResourceVersion = nextRigVersion()
	obj, err := encodeSandbox(*pending)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.dyn.Tracker().Update(sandboxGVR, obj, testNamespace); err != nil {
		t.Fatal(err)
	}
	g = restartAssigned(t, g, s)
	g.clearActions()
	_, err = g.r.Spawn(g.ctx, rootSpec(t))
	if !errors.Is(err, runtime.ErrSiblingInUse) || len(g.writes()) != 0 || startsTo(g, rootToken) != 0 {
		t.Fatalf("reissued without recorded credential identities: writes=%d starts=%d err=%v", len(g.writes()), startsTo(g, rootToken), err)
	}
}

func TestWarmRestartCannotSubstituteAnEarlierBinding(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprint(fresh), func(t *testing.T) {
			var g *rig
			var s *sandbox
			if fresh {
				g, s, _ = provisionedReplacement(t, 2, true)
			} else {
				g = newWarmRig(t, 1, withTestBootTimeout())
				s = g.awaitReadyGuests(1)[0]
				g.launcher(rootToken)
			}
			roles := templateRoles(s)
			last := roleSecretName(s.Name, roles[len(roles)-1])
			first := roleSecretName(s.Name, roles[0])
			var changed *corev1.Secret
			g.kube.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				v := a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
				if changed == nil && v.Name == last && v.Annotations[launcherPodUIDAnnotation] != "" {
					changed = g.secret(first)
					changed.UID = "replacement-first"
					changed.ResourceVersion = nextRigVersion()
					if err := g.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), changed, testNamespace); err != nil {
						t.Fatal(err)
					}
				}
				return false, nil, nil
			})
			_, err := g.r.Spawn(g.ctx, rootSpec(t))
			if changed == nil || !errors.Is(err, runtime.ErrSiblingInUse) || !reflect.DeepEqual(g.secret(first), changed) || len(g.adoptionsOf(s.Name)) != 0 || startsTo(g, rootToken) != 0 {
				t.Fatalf("first binding lost: injected=%t deliveries=%d starts=%d err=%v", changed != nil, len(g.adoptionsOf(s.Name)), startsTo(g, rootToken), err)
			}
		})
	}
}

func TestWarmRestartRefreshesAnAcknowledgedStart(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprint(fresh), func(t *testing.T) {
			g, s, live, allow := interruptedGuestCleanup(t, fresh)
			ca := newGitCacheCA(t)
			if _, err := g.kube.CoreV1().ConfigMaps(testNamespace).Update(g.ctx, gitCacheClient(map[string]string{gitCacheCAKey: string(ca)}), metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			before := g.secret(secretName(s.Name))
			pending := func() bool { return g.sandbox(s.Name).Annotations[guestRebuild] != "" }
			keep := func() {
				t.Helper()
				g.r.refreshGitHubCredentials(g.ctx)
				if !reflect.DeepEqual(before, g.secret(secretName(s.Name))) || !pending() || !live() {
					t.Fatal("refresh ignored the outstanding receipt")
				}
			}
			g.r.projectReleaseHolds = func() bool { return true }
			keep()
			allow()
			g.r.projectReleaseHolds = nil
			record := addressesAnnotation(claim.RoleArchitect)
			original := g.sandbox(s.Name).Annotations[record]
			var addr addressRecord
			if json.Unmarshal([]byte(original), &addr) != nil || addr.Generation != 1 {
				t.Fatal("no first-generation receipt")
			}
			set := func(text string) {
				t.Helper()
				if _, err := g.r.patch(g.ctx, s, jsonPatchOp{Op: "replace", Path: "/metadata/annotations/" + labelPatchEscape.Replace(record), Value: text}); err != nil {
					t.Fatal(err)
				}
			}
			wrong := addr
			wrong.Generation++
			updated, _ := json.Marshal(wrong)
			set(string(updated))
			keep()
			wrong = addr
			wrong.PodUID = "not-this-pod"
			updated, _ = json.Marshal(wrong)
			set(string(updated))
			keep()
			set(original)
			g.r.refreshGitHubCredentials(g.ctx)
			after := g.secret(secretName(s.Name))
			if pending() || fresh && !reflect.DeepEqual(after.Data[gitCacheCASecretKey], ca) || !live() || startsTo(g, rootToken) != 1 {
				t.Fatalf("held acknowledged Start: pending=%t refreshed=%t live=%t starts=%d", pending(), reflect.DeepEqual(after.Data[gitCacheCASecretKey], ca), live(), startsTo(g, rootToken))
			}
		})
	}
}

func TestWarmRestartServesDuringCleanupRefusal(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprint(fresh), func(t *testing.T) {
			g, s, live, _ := interruptedGuestCleanup(t, fresh)
			for i := range 2 {
				ca := newGitCacheCA(t)
				if _, err := g.kube.CoreV1().ConfigMaps(testNamespace).Update(g.ctx, gitCacheClient(map[string]string{gitCacheCAKey: string(ca)}), metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
				before := len(g.adoptionsOf(s.Name))
				g.r.refreshGitHubCredentials(g.ctx)
				g.r.pushAdoptions(g.ctx)
				frames := g.adoptionsOf(s.Name)
				rotated := reflect.DeepEqual(g.secret(secretName(s.Name)).Data[gitCacheCASecretKey], ca)
				if !live() || !rotated || startsTo(g, rootToken) != 1 || !fresh && (len(frames) <= before || frames[len(frames)-1].Provision[gitCacheCAKey] != string(ca)) {
					t.Fatalf("persistent refusal %d: Secret rotated=%t deliveries=%d live=%t starts=%d", i, rotated, len(frames)-before, live(), startsTo(g, rootToken))
				}
			}
		})
	}
}

func issuedBeforeStart(t *testing.T, fresh bool) (*rig, *sandbox) {
	t.Helper()
	var g *rig
	var s *sandbox
	if fresh {
		g, s, _ = provisionedReplacement(t, 2, true)
	} else {
		g = newWarmRig(t, 1, withTestBootTimeout())
		s = g.awaitReadyGuests(1)[0]
		g.launcher(rootToken)
	}
	g.prepareHarness = func(string, shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		return shimwire.LauncherPrepareHarnessResult{}
	}
	var released atomic.Bool
	g.r.projectReleaseHolds = released.Load
	g.r.launchers.beforeStart = func(context.Context, claim.Token) { released.Store(true) }
	if _, err := g.r.Spawn(g.ctx, rootSpec(t)); !errors.Is(err, runtime.ErrProjectReleased) || startsTo(g, rootToken) != 0 || g.sandbox(s.Name).Annotations[guestRebuild] == "" {
		t.Fatalf("before first Start: %v", err)
	}
	g.r.launchers.beforeStart = nil
	released.Store(false)
	return g, g.sandbox(s.Name)
}

func TestWarmRestartRecoversAnInterruptedSlotUpdate(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		for _, cut := range []string{"update reply", "receipt refused", "before update", "unrelated data", "other role", "other pod", "new uid", "other record", "old bytes", "missing stamp"} {
			t.Run(fmt.Sprintf("fresh=%t/%s", fresh, cut), func(t *testing.T) {
				g, s := issuedBeforeStart(t, fresh)
				uid := g.pod(s.Name).UID
				g.r.prepushRepositories = "rotated"
				name := roleSecretName(s.Name, claim.RoleArchitect)
				before := g.secret(name)
				secretGVR := corev1.SchemeGroupVersion.WithResource("secrets")
				var fired, failed atomic.Bool
				g.kube.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					v := a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
					if v.Name != name || string(v.Data[PrepushRepositoriesKey]) != "rotated" || !fired.CompareAndSwap(false, true) {
						return false, nil, nil
					}
					if cut == "receipt refused" {
						return false, nil, nil
					}
					if cut != "before update" {
						v.ResourceVersion = nextRigVersion()
						if err := g.kube.Tracker().Update(secretGVR, v, testNamespace); err != nil {
							t.Error(err)
						}
					}
					failed.Store(true)
					return true, nil, errors.New("slot Update interrupted")
				})
				g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if cut == "receipt refused" && fired.Load() && a.(k8stesting.PatchAction).GetName() == s.Name && strings.Contains(string(a.(k8stesting.PatchAction).GetPatch()), labelPatchEscape.Replace(guestRebuild)) {
						failed.Store(true)
						return true, nil, errors.New("receipt refused")
					}
					return false, nil, nil
				})
				if _, err := g.r.Spawn(g.ctx, rootSpec(t)); err == nil || !fired.Load() || !failed.Load() || startsTo(g, rootToken) != 0 {
					t.Fatalf("missed slot cut: update=%t failed=%t starts=%d err=%v", fired.Load(), failed.Load(), startsTo(g, rootToken), err)
				}
				if (string(g.secret(name).Data[PrepushRepositoriesKey]) == "rotated") != (cut != "before update") {
					t.Fatal("unexpected update outcome")
				}
				if cut == "other role" {
					name = roleSecretName(s.Name, claim.RoleTester)
				}
				v := g.secret(name)
				refuse := true
				switch cut {
				case "other role", "unrelated data":
					v.Data[PrepushRepositoriesKey] = []byte("unrelated")
				case "other pod":
					v.Annotations[launcherPodUIDAnnotation] = "different"
				case "new uid":
					v.UID = "substitution"
				case "old bytes":
					v.Data = before.Data
				case "missing stamp":
					delete(v.Annotations, "legion.dev/guest-rotation")
				case "other record":
					v.Annotations[launchedRoleAnnotation] = launchedRecord(2, claim.RoleTester)
				default:
					refuse = false
				}
				if refuse {
					v.ResourceVersion = nextRigVersion()
					if err := g.kube.Tracker().Update(secretGVR, v, testNamespace); err != nil {
						t.Fatal(err)
					}
				}
				g = restartAssigned(t, g, s)
				g.r.prepushRepositories = "rotated"
				g.prepareHarness = func(string, shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
					return shimwire.LauncherPrepareHarnessResult{}
				}
				g.connect(rootToken)
				g.eventually("updated launcher", func() bool { _, ok := g.r.launchers.State(rootToken, string(uid)); return ok })
				loc, err := g.r.Spawn(g.ctx, rootSpec(t))
				if refuse {
					if err == nil || startsTo(g, rootToken) != 0 || !reflect.DeepEqual(v, g.secret(name)) {
						t.Fatalf("substitute accepted: starts=%d err=%v", startsTo(g, rootToken), err)
					}
					return
				}
				if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != string(uid) || startsTo(g, rootToken) != 1 || string(g.secret(name).Data[PrepushRepositoriesKey]) != "rotated" {
					t.Fatalf("accepted slot recovery: starts=%d err=%v", startsTo(g, rootToken), err)
				}
			})
		}
	}
}

func TestWarmRestartRechecksTheProjectedDelivery(t *testing.T) {
	for _, loss := range []string{"release", "owner", "current"} {
		t.Run(loss, func(t *testing.T) {
			g, s := issuedBeforeStart(t, true)
			var armed, fired, released atomic.Bool
			delayed := lateColdCreate(t)
			g.r.projectReleaseHolds = released.Load
			g.r.newGitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
				armed.Store(true)
				return staticCredential(ctx, issue, role, repo)
			})
			g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if armed.Load() && a.(k8stesting.GetAction).GetName() == roleSecretName(s.Name, claim.RoleArchitect) && fired.CompareAndSwap(false, true) {
					switch loss {
					case "release":
						released.Store(true)
					case "owner":
						if err := g.dyn.Tracker().Create(sandboxGVR, delayed, testNamespace); err != nil {
							t.Error(err)
						}
					}
				}
				return false, nil, nil
			})
			count := func() int {
				g.commandsMu.Lock()
				defer g.commandsMu.Unlock()
				n := 0
				for _, f := range g.commands[rootToken] {
					if _, ok := f.(shimwire.LauncherRefreshGitHub); ok {
						n++
					}
				}
				return n
			}
			before := count()
			_, err := g.r.Spawn(g.ctx, rootSpec(t))
			sent := count() - before
			if !fired.Load() || loss == "current" && (err != nil || sent != 1 || startsTo(g, rootToken) != 1) || loss != "current" && (err == nil || sent != 0 || startsTo(g, rootToken) != 0) || loss == "release" && !errors.Is(err, runtime.ErrProjectReleased) {
				t.Fatalf("projected slot: fired=%t sent=%d starts=%d err=%v", fired.Load(), sent, startsTo(g, rootToken), err)
			}
		})
	}
}

func TestWarmRestartChecksBeforeStoppingAnIncumbent(t *testing.T) {
	for _, loss := range []string{"release", "owner", "current"} {
		t.Run(loss, func(t *testing.T) {
			g := newWarmRig(t, 1, withTestBootTimeout())
			s := g.awaitReadyGuests(1)[0]
			spec := rootSpec(t)
			old := g.spawn(spec)
			delayed := lateColdCreate(t)
			var fired, released atomic.Bool
			g.r.projectReleaseHolds = released.Load
			g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.(k8stesting.GetAction).GetName() == roleSecretName(s.Name, claim.RoleArchitect) && fired.CompareAndSwap(false, true) {
					switch loss {
					case "release":
						released.Store(true)
					case "owner":
						if err := g.dyn.Tracker().Create(sandboxGVR, delayed, testNamespace); err != nil {
							t.Error(err)
						}
					}
				}
				return false, nil, nil
			})
			spec = nextGeneration(spec, 2)
			spec.ResumeSessionFile = resumeSession
			_, err := g.r.Resume(g.ctx, &old, spec)
			state, live := g.r.launchers.State(rootToken, old.Sandbox.PodUID)
			g.commandsMu.Lock()
			got := commandsOf(g.commands[rootToken])
			g.commandsMu.Unlock()
			if !fired.Load() || !live || state.Child == nil || loss == "current" && (err != nil || state.Child.Generation != 2) || loss != "current" && (err == nil || state.Child.Generation != 1 || got != "start 1") {
				t.Fatalf("incumbent: fired=%t commands=%q child=%v err=%v", fired.Load(), got, state.Child, err)
			}
		})
	}
}

func TestWarmRestartUsesChangingSecretVersions(t *testing.T) {
	g, s := issuedBeforeStart(t, false)
	v := g.secret(secretName(s.Name))
	before := v.ResourceVersion
	v.Annotations["example.com/control"] = "updated"
	next, err := g.kube.CoreV1().Secrets(testNamespace).Update(g.ctx, v, metav1.UpdateOptions{})
	if err != nil || next.ResourceVersion == "" || before == next.ResourceVersion {
		t.Fatalf("Update before=%s after=%s err=%v", before, next.ResourceVersion, err)
	}
}

func TestWarmRestartRefreshesOnlyAReconnectedChild(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		for _, change := range []string{"disconnected", "wrong role", "wrong generation", "ack only", "release", "competitor", "rotated token", "older", "current"} {
			t.Run(fmt.Sprintf("fresh=%t/%s", fresh, change), func(t *testing.T) {
				old, s, live, _ := interruptedGuestCleanup(t, fresh)
				if startsTo(old, rootToken) != 1 || !live() {
					t.Fatal("first Start not observed")
				}
				g := restartAssigned(t, old, s)
				g.commandsMu.Lock()
				g.wanted = nil
				g.commandsMu.Unlock()
				uid := string(g.pod(s.Name).UID)
				g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					p := a.(k8stesting.PatchAction)
					if p.GetName() == s.Name && strings.Contains(string(p.GetPatch()), "remove") && strings.Contains(string(p.GetPatch()), labelPatchEscape.Replace(guestRebuild)) {
						return true, nil, errors.New("cleanup still unavailable")
					}
					return false, nil, nil
				})
				launcherSessionOf(g, rootToken).Close()
				role := claim.RoleArchitect
				token := rootToken
				if change == "wrong role" {
					role = claim.RoleTester
					token = workerToken
				}
				hello := rigLauncherHello(g, s.Name, uid, role)
				if change != "older" {
					hello.CredentialWait = true
					hello.GitHubFileHandoff = true
					hello.PreparesHarnesses = true
				}
				peer := &redialedLauncher{}
				if change != "disconnected" {
					handler, _, reason := g.r.LauncherResolver()(hello)
					if handler == nil {
						t.Fatal(reason)
					}
					server, client := net.Pipe()
					t.Cleanup(func() { _ = client.Close() })
					go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
					generation := uint64(1)
					if change == "wrong generation" {
						generation = 2
					}
					if change == "ack only" {
						if err := shimwire.NewWriter(client).WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: generation}}); err != nil {
							t.Fatal(err)
						}
					} else {
						go peer.serve(client, generation, false)
					}
					g.eventually("authenticated role", func() bool {
						state, ok := g.r.launchers.State(token, uid)
						return ok && state.Child != nil && state.Child.Generation == generation
					})
				}
				name := roleSecretName(s.Name, claim.RoleArchitect)
				switch change {
				case "release":
					g.r.projectReleaseHolds = func() bool { return true }
				case "competitor":
					if err := g.dyn.Tracker().Create(sandboxGVR, lateColdCreate(t), testNamespace); err != nil {
						t.Fatal(err)
					}
				case "rotated token":
					v := g.secret(name)
					v.Data[LauncherTokenFile] = []byte("changed")
					if _, err := g.kube.CoreV1().Secrets(testNamespace).Update(g.ctx, v, metav1.UpdateOptions{}); err != nil {
						t.Fatal(err)
					}
				}
				for i := range 2 {
					before := g.secret(name)
					boot := g.secret(secretName(s.Name))
					rotated := fmt.Sprintf("ghs_example_renewed_%d", i)
					g.r.newGitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
						bundle, err := staticCredential(ctx, issue, role, repo)
						if err == nil && role == claim.RoleArchitect {
							bundle.Dirs[bundle.Default] = ghconfig.Render(rotated, string(legionApp(role)), staticCredentialExpiry)
						}
						return bundle, err
					})
					g.r.refreshGitHubCredentials(g.ctx)
					g.r.pushAdoptions(g.ctx)
					v := g.secret(name)
					frames := g.adoptionsOf(s.Name)
					peer.mu.Lock()
					received := slices.Clone(peer.got)
					peer.mu.Unlock()
					if startsTo(g, rootToken) != 0 || commandsOf(received) != "" {
						t.Fatal("extra role command")
					}
					if change != "current" && change != "older" {
						if !reflect.DeepEqual(v, before) || !reflect.DeepEqual(boot, g.secret(secretName(s.Name))) || len(frames) > 0 || len(received) > 0 || g.sandbox(s.Name).Annotations[guestRebuild] == "" {
							t.Fatalf("unproved grant: changed=%t pool=%d role=%d", !reflect.DeepEqual(v, before), len(frames), len(received))
						}
						return
					}
					var delivered map[string]string
					if fresh && len(received) > 0 {
						if frame, ok := received[len(received)-1].(shimwire.LauncherRefreshGitHub); ok {
							delivered = frame.GH
						}
					} else if !fresh && len(frames) > 0 {
						delivered = frames[len(frames)-1].Roles[string(claim.RoleArchitect)].GH
					}
					hosts := string(v.Data[GitHubHostsKey("sjawhar")])
					state, ok := g.r.launchers.State(rootToken, uid)
					if !ok || state.Child == nil || state.Child.Generation != 1 || state.Child.PID != 42 || !strings.Contains(hosts, rotated) || delivered["sjawhar/"+ghconfig.HostsFile] != hosts || string(v.Data[LauncherTokenFile]) != hello.Token {
						t.Fatalf("credential refresh %d: updated=%t projected=%d adoptions=%d child=%v", i, strings.Contains(hosts, rotated), len(received), len(frames), state.Child)
					}
				}
			})
		}
	}
}

func TestWarmRestartKeepsOneStartAfterTheLastOwnerRead(t *testing.T) {
	g := newWarmRig(t, 1, withTestBootTimeout())
	s := g.awaitReadyGuests(1)[0]
	g.launcher(rootToken)
	delayed := lateColdCreate(t)
	canonical := SandboxName(rootToken)
	var armed, admitted atomic.Bool
	g.r.launchers.beforeStart = func(context.Context, claim.Token) { armed.Store(true) }
	g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if !armed.Load() || a.(k8stesting.GetAction).GetName() != canonical || !admitted.CompareAndSwap(false, true) {
			return false, nil, nil
		}
		obj, absent := g.dyn.Tracker().Get(sandboxGVR, testNamespace, canonical)
		if !apierrors.IsNotFound(absent) || startsTo(g, rootToken) != 0 {
			t.Error("canonical absence not observed before Start")
		}
		if err := g.dyn.Tracker().Create(sandboxGVR, delayed, testNamespace); err != nil {
			t.Error(err)
		}
		return true, obj, absent
	})
	first, err := g.r.Spawn(g.ctx, rootSpec(t))
	if !admitted.Load() || err != nil || first.Sandbox == nil {
		t.Fatalf("late POST: admitted=%t start=%v", admitted.Load(), err)
	}
	_, again := g.r.Spawn(g.ctx, workerSpec(t))
	_, retry := g.r.Spawn(g.ctx, rootSpec(t))
	cold := g.sandbox(canonical)
	warm := g.sandbox(s.Name)
	state, ok := g.r.launchers.State(rootToken, first.Sandbox.PodUID)
	if !errors.Is(again, runtime.ErrSiblingInUse) || !errors.Is(retry, runtime.ErrSiblingInUse) || !ok || state.Child == nil || state.Child.Generation != 1 || startsTo(g, rootToken) != 1 || startsTo(g, workerToken) != 0 || cold == nil || cold.UID != "late-cold" || cold.mode() != modeSuspended || g.pod(canonical) != nil || warm == nil || warm.UID != s.UID || warm.mode() != modeRunning {
		t.Fatalf("late owner: other=%v retry=%v starts=%d/%d child=%v", again, retry, startsTo(g, rootToken), startsTo(g, workerToken), state.Child)
	}
	t.Log("canonical GET observed absence, late POST accepted before Start, warm generation 1 running, cold suspended, both retries refused")
}

func TestWarmRestartChecksDuringServingRotation(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		for _, point := range []string{"after intent", "after Update", "after receipt", "during delivery"} {
			t.Run(fmt.Sprintf("fresh=%t/%s", fresh, point), func(t *testing.T) {
				g, s, live, _ := interruptedGuestCleanup(t, fresh)
				name := roleSecretName(s.Name, claim.RoleArchitect)
				previous := g.secret(name)
				var held, updated, armed atomic.Bool
				g.r.projectReleaseHolds = held.Load
				g.r.prepushRepositories = "after-start"
				count := func() int {
					if !fresh {
						return len(g.adoptionsOf(s.Name))
					}
					g.commandsMu.Lock()
					defer g.commandsMu.Unlock()
					n := 0
					for _, f := range g.commands[rootToken] {
						if _, ok := f.(shimwire.LauncherRefreshGitHub); ok {
							n++
						}
					}
					return n
				}
				before := count()
				g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					p := a.(k8stesting.PatchAction)
					if p.GetName() != s.Name {
						return false, nil, nil
					}
					var ops []jsonPatchOp
					if json.Unmarshal(p.GetPatch(), &ops) == nil {
						for _, op := range ops {
							if op.Op == "replace" && strings.HasSuffix(op.Path, labelPatchEscape.Replace(guestRebuild)) {
								if point == "after intent" && strings.Contains(fmt.Sprint(op.Value), "|"+name+"|") || point == "after receipt" && updated.Load() {
									held.Store(true)
								}
							}
						}
					}
					return false, nil, nil
				})
				g.kube.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					v := a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
					if v.Name == name && string(v.Data[PrepushRepositoriesKey]) == "after-start" {
						updated.Store(true)
						if point == "after Update" {
							held.Store(true)
						}
					}
					return false, nil, nil
				})
				g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if armed.Load() && point == "during delivery" && a.(k8stesting.GetAction).GetName() == name {
						held.Store(true)
					}
					return false, nil, nil
				})
				g.r.refreshGitHubCredentials(g.ctx)
				armed.Store(true)
				g.r.pushAdoptions(g.ctx)
				if !held.Load() || count() != before || !live() || startsTo(g, rootToken) != 1 || point == "after intent" && !reflect.DeepEqual(previous, g.secret(name)) {
					t.Fatalf("serving hold: held=%t updated=%t delivered=%d starts=%d", held.Load(), updated.Load(), count()-before, startsTo(g, rootToken))
				}
				armed.Store(false)
				held.Store(false)
				g.r.projectReleaseHolds = nil
				g.r.refreshGitHubCredentials(g.ctx)
				g.r.pushAdoptions(g.ctx)
				if count() == before || !live() || startsTo(g, rootToken) != 1 || string(g.secret(name).Data[PrepushRepositoriesKey]) != "after-start" {
					t.Fatalf("serving recovery: updated=%t delivered=%d live=%t", updated.Load(), count()-before, live())
				}
			})
		}
	}
}

func servingAfterCleanup(t *testing.T, fresh bool) (*rig, *sandbox, string) {
	t.Helper()
	var g *rig
	var s *sandbox
	if fresh {
		g, s, _ = provisionedReplacement(t, 2, true)
	} else {
		g = newWarmRig(t, 1, withTestBootTimeout())
		s = g.awaitReadyGuests(1)[0]
	}
	if !fresh {
		g.launcher(rootToken)
	}
	loc, err := g.r.Spawn(g.ctx, rootSpec(t))
	if err != nil || loc.Sandbox == nil {
		t.Fatalf("first launch: %v", err)
	}
	uid := loc.Sandbox.PodUID
	g.eventually("the authenticated child and completed assignment", func() bool {
		pod := g.r.storedPod(s.Name)
		current, err := g.r.storedSandbox(s.Name)
		state, ok := g.r.launchers.State(rootToken, uid)
		return err == nil && current != nil && current.UID == s.UID && current.Annotations[guestRebuild] == "" &&
			current.Annotations[addressesAnnotation(claim.RoleArchitect)] != "" && pod != nil && string(pod.UID) == uid &&
			poolGuestSpec(pod.Spec) != fresh && pod.Labels[labelIssue] == testTree && ok && state.Child != nil &&
			state.Child.PID == 42 && state.Child.Generation == 1
	})
	if g.sandbox(s.Name).Annotations[guestRebuild] != "" || startsTo(g, rootToken) != 1 {
		t.Fatal("first Start or receipt removal missing")
	}
	return g, g.sandbox(s.Name), uid
}

func servingTick(t *testing.T, g *rig) {
	t.Helper()
	clock := clocktest.New(rigNow)
	tick := clock.NewTimer(gitHubRefreshInterval)
	ctx, cancel := context.WithCancel(g.ctx)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); g.r.refreshGitHubCredentialsEvery(ctx, tick, gitHubRefreshInterval) }()
	clock.Advance(gitHubRefreshInterval)
	clock.AwaitArmedAt(t, "the next serving refresh", rigNow.Add(2*gitHubRefreshInterval))
	cancel()
	<-done
}

func TestWarmRestartRefreshAfterSuccessfulCleanup(t *testing.T) {
	for _, fresh := range []bool{true, false} {
		for _, loss := range []string{"release", "cold", "current"} {
			t.Run(fmt.Sprintf("fresh=%t/%s", fresh, loss), func(t *testing.T) {
				g, s, uid := servingAfterCleanup(t, fresh)
				name := roleSecretName(s.Name, claim.RoleArchitect)
				g.store.mu.Lock()
				g.store.claims = append(g.store.claims, supervise.Claim{Token: implementerToken, Project: testProject, Issue: testTree, Role: claim.RoleTester, Generation: 3, State: supervise.StateQueued})
				g.store.mu.Unlock()
				g.r.newGitHubBundles = appauth.BundlesOf(namedAppBundle("renewed"))
				ca := newGitCacheCA(t)
				if _, err := g.kube.CoreV1().ConfigMaps(testNamespace).Update(g.ctx, gitCacheClient(map[string]string{gitCacheCAKey: string(ca)}), metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
				var held atomic.Bool
				g.r.projectReleaseHolds = held.Load
				if loss == "release" {
					held.Store(true)
				} else if loss == "cold" {
					if err := g.dyn.Tracker().Create(sandboxGVR, lateColdCreate(t), testNamespace); err != nil {
						t.Fatal(err)
					}
				}
				before := g.secret(name)
				boot := g.secret(secretName(s.Name))
				n := len(g.sent(rootToken))
				adoptions := len(g.adoptionsOf(s.Name))
				g.clearActions()
				g.store.claimsReads()
				frames := func() int {
					if fresh {
						return len(g.sent(rootToken)) - n
					}
					return len(g.adoptionsOf(s.Name)) - adoptions
				}
				for i := range 2 {
					servingTick(t, g)
					if loss == "current" {
						break
					}
					updates := secretUpdates(g.writes())
					if len(updates) != 0 || !reflect.DeepEqual(before, g.secret(name)) || !reflect.DeepEqual(boot, g.secret(secretName(s.Name))) || frames() != 0 {
						t.Fatalf("tick %d after cleanup: updates=%d role=%t boot=%t frames=%d starts=%d", i, len(updates), !reflect.DeepEqual(before, g.secret(name)), !reflect.DeepEqual(boot, g.secret(secretName(s.Name))), frames(), startsTo(g, rootToken))
					}
				}
				if loss != "current" {
					if loss == "cold" {
						if c := g.sandbox(SandboxName(rootToken)); c == nil || c.UID != "late-cold" || c.mode() != modeSuspended || g.pod(c.Name) != nil {
							t.Fatal("cold rival was changed")
						}
						if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, SandboxName(rootToken)); err != nil {
							t.Fatal(err)
						}
					}
					held.Store(false)
					g.store.claimsReads()
					servingTick(t, g)
				}
				reads := g.store.claimsReads()
				state, ok := g.r.launchers.State(rootToken, uid)
				if !slices.Contains(reads, "IssuesClaims("+testProject+", "+testTree+")") || !ok || state.Child == nil ||
					state.Child.PID != 42 || state.Child.Generation != 1 || startsTo(g, rootToken) != 1 || frames() != 1 ||
					!reflect.DeepEqual(g.secret(secretName(s.Name)).Data[gitCacheCASecretKey], ca) ||
					slotHostsToken(t, g, s.Name, claim.RoleArchitect) != "ghs_review_renewed" ||
					slotHostsToken(t, g, s.Name, claim.RoleImplementer) != "ghs_review_renewed" {
					t.Fatalf("eligible refresh: reads=%v child=%v frames=%d role=%t boot=%t implementer=%s", reads, state.Child, frames(), !reflect.DeepEqual(before, g.secret(name)), !reflect.DeepEqual(boot, g.secret(secretName(s.Name))), slotHostsToken(t, g, s.Name, claim.RoleImplementer))
				}
				var files map[string]string
				if fresh {
					files = g.sent(rootToken)[n].(shimwire.LauncherRefreshGitHub).GH
				} else {
					files = g.adoptionsOf(s.Name)[adoptions].Roles[string(claim.RoleArchitect)].GH
				}
				if files["sjawhar/"+ghconfig.HostsFile] != string(g.secret(name).Data[GitHubHostsKey("sjawhar")]) {
					t.Fatal("wrong role files")
				}
			})
		}
	}
}

func redialServingGuest(t *testing.T, g *rig, s *sandbox, uid string, role claim.Role, generation uint64) *redialedLauncher {
	t.Helper()
	return redialServingGuestWithReceipt(t, g, s, uid, role, generation, nil)
}

func redialServingGuestWithReceipt(t *testing.T, g *rig, s *sandbox, uid string, role claim.Role, generation uint64, last *shimwire.LauncherStartResult) *redialedLauncher {
	t.Helper()
	hello := rigLauncherHello(g, s.Name, uid, role)
	handler, _, reason := g.r.LauncherResolver()(hello)
	if handler == nil {
		t.Fatal(reason)
	}
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	peer := &redialedLauncher{}
	session := handler.(*launcherconn.Session)
	writer := shimwire.NewWriter(client)
	g.roleWriters.Store(session, writer)
	go func() {
		defer g.roleWriters.Delete(session)
		peer.serveWithReceipt(client, writer, generation, false, last)
	}()
	token := rootToken
	if role == claim.RoleTester {
		token = workerToken
	}
	g.eventually("authenticated child after cleanup", func() bool {
		state, ok := g.r.launchers.State(token, uid)
		return ok && state.Child != nil && state.Child.Generation == generation && state.Child.PID == 42
	})
	return peer
}

func TestWarmRestartChecksTheServingRead(t *testing.T) {
	for _, point := range []string{"role", "boot", "frame"} {
		for _, loss := range []string{"release", "rival", "recreated", "session", "new generation", "unbound", "current"} {
			t.Run(point+"/"+loss, func(t *testing.T) {
				old, s, uid := servingAfterCleanup(t, true)
				g := restartAssigned(t, old, s)
				peer := redialServingGuest(t, g, s, uid, claim.RoleArchitect, 1)
				g.r.newGitHubBundles = appauth.BundlesOf(namedAppBundle("afterrestart"))
				name := roleSecretName(s.Name, claim.RoleArchitect)
				if point == "boot" {
					name = secretName(s.Name)
				}
				original := g.secret(name)
				delayed := lateColdCreate(t)
				pod := g.pod(s.Name)
				session := launcherSessionOf(g, rootToken)
				var held, fired atomic.Bool
				g.r.projectReleaseHolds = held.Load
				g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if a.(k8stesting.GetAction).GetName() != name || !fired.CompareAndSwap(false, true) {
						return false, nil, nil
					}
					switch loss {
					case "release":
						held.Store(true)
					case "rival":
						if err := g.dyn.Tracker().Create(sandboxGVR, delayed, testNamespace); err != nil {
							t.Error(err)
						}
					case "recreated":
						next := pod.DeepCopy()
						next.UID = "substituted"
						if err := g.kube.Tracker().Update(podsGVR, next, testNamespace); err != nil {
							t.Error(err)
						}
					case "session":
						g.connectRunning(rootToken, 1)
					case "new generation":
						g.reportGeneration(session, 2)
						if state, current := session.CurrentState(); !current || state.Child == nil || state.Child.Generation != 2 {
							t.Fatal("serving child did not advance on the redialed session")
						}
					case "unbound":
						v := original.DeepCopy()
						v.Annotations[launcherPodUIDAnnotation] = "other-pod"
						if err := g.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), v, testNamespace); err != nil {
							t.Error(err)
						}
					}
					return false, nil, nil
				})
				if point == "frame" {
					g.r.pushAdoptions(g.ctx)
				} else {
					g.r.refreshGitHubCredentials(g.ctx)
				}
				peer.mu.Lock()
				received := slices.Clone(peer.got)
				peer.mu.Unlock()
				changed := !reflect.DeepEqual(original.Data, g.secret(name).Data)
				if !fired.Load() || startsTo(g, rootToken) != 0 || commandsOf(received) != "" || changed != (point != "frame" &&
					loss == "current") || (len(received) == 1) != (point == "frame" && loss == "current") || len(received) > 1 {
					t.Fatalf("serving read: fired=%t changed=%t sent=%d starts=%d", fired.Load(), changed, len(received), startsTo(g, rootToken))
				}
				if loss == "session" {
					if len(g.sent(rootToken)) != 0 {
						t.Fatal("replacement used the previous authorization")
					}
					return
				}
				if loss != "current" {
					return
				}
				servingTick(t, g)
				peer.mu.Lock()
				defer peer.mu.Unlock()
				if len(peer.got) != len(received)+1 {
					t.Fatalf("recovered delivery count = %d, want %d", len(peer.got), len(received)+1)
				}
				last, ok := peer.got[len(received)].(shimwire.LauncherRefreshGitHub)
				if !ok || !strings.Contains(last.GH["sjawhar/"+ghconfig.HostsFile], "ghs_review_afterrestart") || commandsOf(peer.got) != "" {
					t.Fatal("current peer never received its renewed credential")
				}
			})
		}
	}
}

func TestWarmRestartKeepsServingRefreshLocal(t *testing.T) {
	for _, point := range []string{"competitor", "unowned", "wrong role", "wrong generation", "wrong token", "busy", "healthy"} {
		t.Run(point, func(t *testing.T) {
			old, s, uid := servingAfterCleanup(t, true)
			g := restartAssigned(t, old, s)
			role := claim.RoleArchitect
			gen := uint64(1)
			if point == "wrong role" {
				role = claim.RoleTester
			}
			if point == "wrong generation" {
				gen = 2
			}
			peer := redialServingGuest(t, g, s, uid, role, gen)
			neighbor := g.spawn(childSpec(t))
			name := roleSecretName(s.Name, claim.RoleArchitect)
			if neighbor.Sandbox.PodUID == uid || neighbor.Sandbox.Name == s.Name {
				t.Fatal("shared fixture neighbor")
			}
			if point == "competitor" {
				if err := g.dyn.Tracker().Create(sandboxGVR, lateColdCreate(t), testNamespace); err != nil {
					t.Fatal(err)
				}
			}
			if point == "unowned" {
				p := g.pod(s.Name)
				p.OwnerReferences = nil
				if err := g.kube.Tracker().Update(podsGVR, p, testNamespace); err != nil {
					t.Fatal(err)
				}
			}
			if point == "wrong token" {
				v := g.secret(name)
				v.Data[LauncherTokenFile] = []byte("substituted")
				if _, err := g.kube.CoreV1().Secrets(testNamespace).Update(g.ctx, v, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			if point == "busy" {
				unlock, ok := g.r.tryLockPod(s.Name)
				if !ok {
					t.Fatal("turn already held")
				}
				defer unlock()
			}
			before := g.secret(name)
			boot := g.secret(secretName(s.Name))
			n := len(g.sent(childToken))
			g.r.newGitHubBundles = appauth.BundlesOf(namedAppBundle("neighbor"))
			servingTick(t, g)
			peer.mu.Lock()
			received := slices.Clone(peer.got)
			peer.mu.Unlock()
			if len(g.sent(childToken)) != n+1 || slotHostsToken(t, g, neighbor.Sandbox.Name, claim.RoleImplementer) != "ghs_implement_neighbor" || startsTo(g, childToken) != 1 {
				t.Fatalf("neighbor: frames=%d starts=%d token=%s", len(g.sent(childToken))-n, startsTo(g, childToken), slotHostsToken(t, g, neighbor.Sandbox.Name, claim.RoleImplementer))
			}
			updated := !reflect.DeepEqual(before, g.secret(name))
			renewed := !reflect.DeepEqual(boot, g.secret(secretName(s.Name)))
			if updated != (point == "healthy") || renewed != (point == "healthy") || len(received) > 1 ||
				(len(received) == 1) != (point == "healthy") || commandsOf(received) != "" || startsTo(g, rootToken) != 0 {
				t.Fatalf("after restart: role=%t boot=%t frames=%d starts=%d", updated, renewed, len(received), startsTo(g, rootToken))
			}
		})
	}
}

func TestWarmRestartBoundsServingAuthority(t *testing.T) {
	for _, stage := range []string{"write", "send"} {
		for _, change := range []string{"release", "disconnect", "late owner", "current"} {
			t.Run(stage+"/"+change, func(t *testing.T) {
				g, s, uid := servingAfterCleanup(t, true)
				role := roleSecretName(s.Name, claim.RoleArchitect)
				delayed := lateColdCreate(t)
				canonical := SandboxName(rootToken)
				g.r.newGitHubBundles = appauth.BundlesOf(namedAppBundle("renewed"))
				session := launcherSessionOf(g, rootToken)
				var held, fired atomic.Bool
				g.r.projectReleaseHolds = held.Load
				g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if a.(k8stesting.GetAction).GetName() != canonical || !fired.CompareAndSwap(false, true) {
						return false, nil, nil
					}
					obj, absent := g.dyn.Tracker().Get(sandboxGVR, testNamespace, canonical)
					if !apierrors.IsNotFound(absent) {
						t.Error("canonical owner already present")
					}
					switch change {
					case "release":
						held.Store(true)
					case "disconnect":
						session.Close()
					case "late owner":
						if err := g.dyn.Tracker().Create(sandboxGVR, delayed, testNamespace); err != nil {
							t.Error(err)
						}
					}
					return true, obj, absent
				})
				if stage == "send" {
					editSecret(g, role, func(v *corev1.Secret) {
						v.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_review_renewed"))
					})
				}
				n := len(g.sent(rootToken))
				g.clearActions()
				if stage == "write" {
					g.r.refreshGitHubCredentials(g.ctx)
				} else {
					g.r.pushAdoptions(g.ctx)
				}
				updates := len(secretUpdates(g.writes()))
				sent := len(g.sent(rootToken)) - n
				want := 0
				if change == "current" || change == "late owner" {
					want = 1
				}
				if !fired.Load() || stage == "send" && (updates != 0 || sent != want) || stage == "write" && (sent != 0 ||
					updates < want || change != "current" && updates != want) || startsTo(g, rootToken) != 1 {
					t.Fatalf("owner read: fired=%t updates=%d frames=%d starts=%d", fired.Load(), updates, sent, startsTo(g, rootToken))
				}
				if change == "late owner" {
					g.clearActions()
					servingTick(t, g)
					state, ok := g.r.launchers.State(rootToken, uid)
					cold := g.sandbox(canonical)
					if len(secretUpdates(g.writes())) != 0 || len(g.sent(rootToken)) != n+sent || !ok || state.Child == nil ||
						state.Child.PID != 42 || state.Child.Generation != 1 || cold == nil || cold.mode() != modeSuspended ||
						cold.UID != "late-cold" || g.pod(canonical) != nil {
						t.Fatal("the conflicting owner did not fence the next operation")
					}
					t.Logf("after the last owner lookup: updates=%d frames=%d next tick blocked, retained generation 1 and suspended rival", updates, sent)
				}
			})
		}
	}
}

func TestWarmRestartOnlySendsToTheServingRole(t *testing.T) {
	for _, point := range []string{"idle", "wrong generation", "matching"} {
		t.Run(point, func(t *testing.T) {
			g, s, uid := servingAfterCleanup(t, true)
			if point != "idle" {
				other := g.spawn(workerSpec(t))
				if other.Sandbox.PodUID != uid {
					t.Fatal("sibling not on the issue pod")
				}
			}
			generation := uint64(1)
			if point == "wrong generation" {
				generation++
			}
			peer := redialServingGuest(t, g, s, uid, claim.RoleTester, generation)
			g.r.newGitHubBundles = appauth.BundlesOf(namedAppBundle("sibling"))
			before := len(g.sent(rootToken))
			servingTick(t, g)
			peer.mu.Lock()
			defer peer.mu.Unlock()
			if len(g.sent(rootToken)) != before+1 || slotHostsToken(t, g, s.Name, claim.RoleTester) != "ghs_review_sibling" ||
				len(peer.got) > 1 || (len(peer.got) == 1) != (point == "matching") || commandsOf(peer.got) != "" ||
				startsTo(g, rootToken) != 1 {
				t.Fatalf("sibling: serving=%d sent=%d starts=%d", len(g.sent(rootToken))-before, len(peer.got), startsTo(g, rootToken))
			}
		})
	}
}

func TestWarmRestartKeepsAColdServingOwnerExclusive(t *testing.T) {
	for _, point := range []string{"release", "rival", "ownerless", "current"} {
		t.Run(point, func(t *testing.T) {
			g := newWarmRig(t, 1, withTestBootTimeout(), withOptions(func(o *Options) { o.Sandbox.Virtual.WarmPool = nil }))
			loc := g.spawn(rootSpec(t))
			name := loc.Sandbox.Name
			if name != SandboxName(rootToken) {
				t.Fatal("not the canonical issue owner")
			}
			g.r.newGitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
			g.r.projectReleaseHolds = func() bool { return point == "release" }
			before := g.secret(roleSecretName(name, claim.RoleArchitect))
			n := len(g.sent(rootToken))
			var fired atomic.Bool
			g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.(k8stesting.GetAction).GetName() != before.Name || !fired.CompareAndSwap(false, true) {
					return false, nil, nil
				}
				switch point {
				case "rival":
					guest := g.r.guestManifest(warmRepo, poolSandboxName(testProject, warmRepo, 7))
					guest.UID = "rival"
					guest.ResourceVersion = nextRigVersion()
					guest.Labels[labelIssue] = testTree
					guest.Spec.PodTemplate.Metadata.Labels[labelIssue] = testTree
					obj, err := encodeSandbox(guest)
					if err != nil {
						t.Error(err)
					} else if err := g.dyn.Tracker().Create(sandboxGVR, obj, testNamespace); err != nil {
						t.Error(err)
					}
				case "ownerless":
					p := g.pod(name)
					p.OwnerReferences = nil
					if err := g.kube.Tracker().Update(podsGVR, p, testNamespace); err != nil {
						t.Error(err)
					}
				}
				return false, nil, nil
			})
			servingTick(t, g)
			updated := !reflect.DeepEqual(before, g.secret(before.Name))
			frames := len(g.sent(rootToken)) - n
			if !fired.Load() || updated != (point == "current") || (frames == 1) != (point == "current") || frames > 1 || startsTo(g, rootToken) != 1 {
				t.Fatalf("cold owner: read=%t updated=%t frames=%d starts=%d", fired.Load(), updated, frames, startsTo(g, rootToken))
			}
		})
	}
}

func TestWarmRestartKeepsAuthorityThroughDeferredCleanup(t *testing.T) {
	for _, loss := range []string{"pool label", "release", "current"} {
		t.Run(loss, func(t *testing.T) {
			g, s, live, allow := interruptedGuestCleanup(t, true)
			g.r.newGitHubBundles = appauth.BundlesOf(namedAppBundle("deferred"))
			var fired, held atomic.Bool
			g.r.projectReleaseHolds = held.Load
			g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.(k8stesting.GetAction).GetName() != s.Name {
					return false, nil, nil
				}
				current := g.sandbox(s.Name)
				if current == nil || current.issuedGuest() || !fired.CompareAndSwap(false, true) {
					return false, nil, nil
				}
				switch loss {
				case "pool label":
					delete(current.Labels, labelPool)
					obj, err := encodeSandbox(*current)
					if err != nil {
						t.Error(err)
					} else if err := g.dyn.Tracker().Update(sandboxGVR, obj, testNamespace); err != nil {
						t.Error(err)
					}
				case "release":
					held.Store(true)
				}
				return false, nil, nil
			})
			allow()
			g.clearActions()
			n := len(g.sent(rootToken))
			servingTick(t, g)
			updates := len(secretUpdates(g.writes()))
			sent := len(g.sent(rootToken)) - n
			if !fired.Load() || g.sandbox(s.Name).issuedGuest() || !live() || startsTo(g, rootToken) != 1 || loss == "current" &&
				(updates == 0 || sent != 1) || loss != "current" && (updates != 0 || sent != 0) {
				t.Fatalf("deferred cleanup: observed=%t updates=%d frames=%d live=%t starts=%d", fired.Load(), updates, sent, live(), startsTo(g, rootToken))
			}
		})
	}
}

func TestColdRefreshRequiresTheServingCredential(t *testing.T) {
	for _, change := range []string{"token", "generation", "current"} {
		t.Run(change, func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(rootSpec(t))
			name, uid := loc.Sandbox.Name, loc.Sandbox.PodUID
			role := claim.RoleArchitect
			key := addressesAnnotation(role)
			before := g.sandbox(name)
			var initial addressRecord
			if name != SandboxName(rootToken) || json.Unmarshal([]byte(before.Annotations[key]), &initial) != nil || initial.Generation != 1 || initial.PodUID != uid {
				t.Fatal("missing cold serving record")
			}
			g.eventually("the serving generation", func() bool {
				state, ok := g.r.launchers.State(rootToken, uid)
				return ok && state.Child != nil && state.Child.PID == 42 && state.Child.Generation == 1
			})
			slot := roleSecretName(name, role)
			editSecret(g, slot, func(v *corev1.Secret) {
				v.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_review_replacement"))
				if change == "token" {
					v.Data[LauncherTokenFile] = []byte("replacement")
				}
			})
			if change == "generation" {
				initial.Generation++
				text, err := json.Marshal(initial)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := g.r.patch(g.ctx, before, jsonPatchOp{Op: "replace", Path: "/metadata/annotations/" + labelPatchEscape.Replace(key), Value: string(text)}); err != nil {
					t.Fatal(err)
				}
			}
			n := len(g.sent(rootToken))
			g.r.pushAdoptions(g.ctx)
			frames := g.sent(rootToken)[n:]
			if g.sandbox(name).UID != before.UID || string(g.pod(name).UID) != uid || startsTo(g, rootToken) != 1 {
				t.Fatal("the serving owner changed")
			}
			if change != "current" {
				if len(frames) != 0 {
					t.Fatalf("stale cold recipient got %d frames after %s changed", len(frames), change)
				}
				return
			}
			if len(frames) != 1 {
				t.Fatalf("current cold recipient got %d frames", len(frames))
			}
			got, ok := frames[0].(shimwire.LauncherRefreshGitHub)
			if !ok || !strings.Contains(got.GH["sjawhar/"+ghconfig.HostsFile], "ghs_review_replacement") {
				t.Fatal("missing refreshed credential")
			}
		})
	}
}

func TestPoolRefreshRequiresTheReceivingCredential(t *testing.T) {
	for _, loss := range []string{"pool token", "role token", "release", "current"} {
		t.Run(loss, func(t *testing.T) {
			old, s, uid := servingAfterCleanup(t, false)
			g := restartAssigned(t, old, s)
			redialServingGuest(t, g, s, uid, claim.RoleArchitect, 1)
			neighbor := g.spawn(childSpec(t))
			if neighbor.Sandbox.Name != SandboxName(childToken) || neighbor.Sandbox.PodUID == uid {
				t.Fatal("expected a separate canonical neighbor")
			}
			poolName := poolSecretName(s.Name)
			roleName := roleSecretName(s.Name, claim.RoleArchitect)
			secret := g.secret(poolName)
			hello := shimwire.LauncherHello{Sandbox: s.Name, PodUID: uid, LauncherID: "renewing-pool", Pool: true, Token: string(secret.Data[LauncherTokenFile])}
			handler, _, reason := g.r.LauncherResolver()(hello)
			if handler == nil {
				t.Fatal(reason)
			}
			server, client := net.Pipe()
			t.Cleanup(func() { _ = client.Close() })
			go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			frames := make(chan shimwire.LauncherAdopt, 2)
			go func() {
				reader := bufio.NewReader(client)
				writer := shimwire.NewWriter(client)
				for {
					raw, err := reader.ReadBytes('\n')
					if err != nil {
						return
					}
					frame, err := shimwire.Decode(raw)
					adopt, ok := frame.(shimwire.LauncherAdopt)
					if err != nil || !ok {
						return
					}
					frames <- adopt
					if writer.WriteFrame(shimwire.LauncherAdoptResult{ID: adopt.ID, Issue: adopt.Issue, OK: true}) != nil {
						return
					}
				}
			}()
			g.eventually("the authenticated pool connection", func() bool {
				session := g.r.pool.session(s.Name, uid)
				return session != nil && session.id == hello.LauncherID
			})
			original := g.r.pool.session(s.Name, uid)
			role := launcherSessionOf(g, rootToken)
			switch loss {
			case "pool token":
				editSecret(g, poolName, func(v *corev1.Secret) { v.Data[LauncherTokenFile] = []byte("changed-pool") })
			case "role token":
				editSecret(g, roleName, func(v *corev1.Secret) { v.Data[LauncherTokenFile] = []byte("changed-role") })
			case "release":
				g.r.projectReleaseHolds = func() bool { return true }
			}
			before := len(g.sent(childToken))
			g.r.newGitHubBundles = appauth.BundlesOf(namedAppBundle("poolrenewal"))
			servingTick(t, g)
			if original != g.r.pool.session(s.Name, uid) || role != launcherSessionOf(g, rootToken) || startsTo(g, rootToken) != 0 || startsTo(g, childToken) != 1 {
				t.Fatal("the assignment changed")
			}
			if loss != "release" && (len(g.sent(childToken)) != before+1 || slotHostsToken(t, g, neighbor.Sandbox.Name, claim.RoleImplementer) != "ghs_implement_poolrenewal") {
				t.Fatal("the independent worker did not renew")
			}
			if len(frames) == 0 && loss == "pool token" {
				if slotHostsToken(t, g, s.Name, claim.RoleArchitect) != "ghs_review_poolrenewal" {
					t.Fatal("no changed role files to withhold")
				}
				editSecret(g, poolName, func(v *corev1.Secret) { v.Data[LauncherTokenFile] = []byte(hello.Token) })
				g.r.pushAdoptions(g.ctx)
				if original != g.r.pool.session(s.Name, uid) || len(frames) != 1 {
					t.Fatal("the held bundle was not delivered after restoring the same recipient")
				}
			} else if len(frames) == 0 {
				if loss == "current" {
					t.Fatal("the current pool launcher did not renew")
				}
				return
			}
			authorized := loss == "current" || loss == "pool token" && string(g.secret(poolName).Data[LauncherTokenFile]) == hello.Token
			sent := <-frames
			tokens := 0
			for slot, files := range sent.Roles {
				if files.LauncherToken != "" && files.LauncherToken == string(g.secret(roleSecretName(s.Name, claim.Role(slot))).Data[LauncherTokenFile]) {
					tokens++
				}
			}
			renewed := strings.Contains(sent.Roles[string(claim.RoleArchitect)].GH["sjawhar/"+ghconfig.HostsFile], "ghs_review_poolrenewal")
			if !authorized || len(frames) != 0 || sent.Issue != testTree || tokens != len(templateRoles(s)) || tokens == 0 || !renewed || len(sent.Provision) == 0 {
				t.Fatalf("pool recipient after %s: matching role tokens=%d renewed=%t provisioning files=%d", loss, tokens, renewed, len(sent.Provision))
			}
		})
	}
}

func TestServingRefreshUsesTheAuthenticatedLegacyReceipt(t *testing.T) {
	for _, kind := range []string{"cold", "warm", "rebuilt"} {
		for _, change := range []string{"missing", "wrong generation", "failed", "prepared", "wrong Pod", "current"} {
			t.Run(kind+"/"+change, func(t *testing.T) {
				var g *rig
				var s *sandbox
				var uid string
				if kind == "cold" {
					g = newRig(t, nil)
					loc := g.spawn(rootSpec(t))
					s = g.sandbox(loc.Sandbox.Name)
					uid = loc.Sandbox.PodUID
				} else {
					original, owner, podUID := servingAfterCleanup(t, kind == "rebuilt")
					s, uid = owner, podUID
					g = restartAssigned(t, original, s)
				}
				key := addressesAnnotation(claim.RoleArchitect)
				var record addressRecord
				if json.Unmarshal([]byte(s.Annotations[key]), &record) != nil || record.PodUID != uid || record.Generation != 1 {
					t.Fatal("missing stored addresses")
				}
				record.PodUID = ""
				record.Prepared = false
				last := &shimwire.LauncherStartResult{ID: "start-1", OK: true, RunningGeneration: 1}
				switch change {
				case "missing":
					last = nil
				case "wrong generation":
					last.RunningGeneration = 2
				case "failed":
					last.OK = false
					last.RunningGeneration = 0
					last.Error = "not started"
				case "prepared":
					last.ID = "start-1-prepared"
				case "wrong Pod":
					record.PodUID = "other"
				}
				raw, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := g.r.patch(g.ctx, s, jsonPatchOp{Op: "replace", Path: "/metadata/annotations/" + labelPatchEscape.Replace(key), Value: string(raw)}); err != nil {
					t.Fatal(err)
				}
				g.eventually("the historical address record", func() bool {
					seen, err := g.r.storedSandbox(s.Name)
					return err == nil && seen != nil && seen.Annotations[key] == string(raw)
				})
				peer := redialServingGuestWithReceipt(t, g, s, uid, claim.RoleArchitect, 1, last)
				g.r.newGitHubBundles = appauth.BundlesOf(namedAppBundle("historical"))
				n := len(g.adoptionsOf(s.Name))
				servingTick(t, g)
				peer.mu.Lock()
				defer peer.mu.Unlock()
				frames := len(peer.got) + len(g.adoptionsOf(s.Name)) - n
				if frames > 1 || (frames == 1) != (change == "current") || commandsOf(peer.got) != "" || g.sandbox(s.Name).Annotations[key] != string(raw) {
					t.Fatalf("legacy %s: deliveries=%d", kind, frames)
				}
				if change == "current" && slotHostsToken(t, g, s.Name, claim.RoleArchitect) != "ghs_review_historical" {
					t.Fatal("the historical serving role did not renew")
				}
			})
		}
	}
}

func TestColdRefreshChecksTheExactRecipientAfterItsRead(t *testing.T) {
	for _, change := range []string{"token", "generation", "other slot", "session", "revoked", "current"} {
		t.Run(change, func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(rootSpec(t))
			name, uid := loc.Sandbox.Name, loc.Sandbox.PodUID
			s := g.sandbox(name)
			peer := redialServingGuest(t, g, s, uid, claim.RoleArchitect, 1)
			sibling := redialServingGuest(t, g, s, uid, claim.RoleTester, 1)
			role := roleSecretName(name, claim.RoleArchitect)
			var fired atomic.Bool
			g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.(k8stesting.GetAction).GetName() != role || !fired.CompareAndSwap(false, true) {
					return false, nil, nil
				}
				read := g.secret(role).DeepCopy()
				switch change {
				case "token":
					changed := read.DeepCopy()
					changed.Data[LauncherTokenFile] = []byte("changed-after-read")
					if err := g.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), changed, testNamespace); err != nil {
						t.Error(err)
					}
				case "generation", "other slot", "revoked":
					current := g.sandbox(name)
					key := addressesAnnotation(claim.RoleArchitect)
					if change == "generation" {
						current.Annotations[key] = "{\"generation\":2,\"podUID\":\"" + uid + "\"}"
					} else if change == "other slot" {
						delete(current.Annotations, key)
					} else {
						current.Annotations[secretsReleasedAnnotation] = "true"
					}
					obj, err := encodeSandbox(*current)
					if err != nil {
						t.Error(err)
					} else if err := g.dyn.Tracker().Update(sandboxGVR, obj, testNamespace); err != nil {
						t.Error(err)
					}
				case "session":
					g.connectRunning(rootToken, 1)
				}
				return true, read, nil
			})
			g.r.pushAdoptions(g.ctx)
			peer.mu.Lock()
			defer peer.mu.Unlock()
			sibling.mu.Lock()
			defer sibling.mu.Unlock()
			if !fired.Load() || len(sibling.got) != 0 || len(peer.got) > 1 || (len(peer.got) == 1) != (change == "current") || commandsOf(peer.got) != "" || startsTo(g, rootToken) != 1 {
				t.Fatalf("current=%s read=%t architect=%d tester=%d", change, fired.Load(), len(peer.got), len(sibling.got))
			}
		})
	}
}

func TestLaunchChecksTheIdleRecipientsCredential(t *testing.T) {
	for _, change := range []string{"token", "wrong issue", "wrong Pod", "child appeared", "current"} {
		t.Run(change, func(t *testing.T) {
			g := newRig(t, nil)
			owner := g.spawn(rootSpec(t))
			name, uid := owner.Sandbox.Name, owner.Sandbox.PodUID
			g.launcher(workerToken)
			session := launcherSessionOf(g, workerToken)
			secret := roleSecretName(name, claim.RoleTester)
			current := g.secret(secret)
			if name != SandboxName(workerToken) || session == nil || session.PodUID != uid || !session.MatchesCredential(credentialFromSecret(current).hash) || current.Annotations[launcherPodUIDAnnotation] != uid || current.Annotations[annotationIssue] != testTree {
				t.Fatal("expected a bound idle tester beside the architect")
			}
			if state, ok := g.r.launchers.State(workerToken, uid); !ok || state.Child != nil {
				t.Fatal("tester was not idle")
			}
			g.r.newGitHubBundles = appauth.BundlesOf(namedAppBundle("beforelaunch"))
			editSecret(g, secret, func(v *corev1.Secret) {
				v.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_review_beforelaunch"))
				switch change {
				case "token":
					v.Data[LauncherTokenFile] = []byte("new-recipient")
				case "wrong issue":
					v.Annotations[annotationIssue] = "OTHER-2"
				case "wrong Pod":
					v.Annotations[launcherPodUIDAnnotation] = "other-pod"
				}
			})
			if change == "child appeared" {
				g.reportGeneration(session, 1)
			}
			n := len(g.sent(workerToken))
			loc, err := g.r.Spawn(g.ctx, workerSpec(t))
			delivered := 0
			for _, f := range g.sent(workerToken)[n:] {
				if files, ok := f.(shimwire.LauncherRefreshGitHub); ok {
					if !strings.Contains(files.GH["sjawhar/"+ghconfig.HostsFile], "ghs_review_beforelaunch") {
						t.Fatal("unexpected files")
					}
					delivered++
				}
			}
			if session != launcherSessionOf(g, workerToken) || string(g.pod(name).UID) != uid || startsTo(g, rootToken) != 1 {
				t.Fatal("recipient or serving sibling changed")
			}
			if change == "current" {
				if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != uid || delivered != 1 || startsTo(g, workerToken) != 1 {
					t.Fatalf("current tester got %d frames and %d starts: %v", delivered, startsTo(g, workerToken), err)
				}
				return
			}
			if err == nil || delivered != 0 || startsTo(g, workerToken) != 0 {
				t.Fatalf("stale tester got %d frames and %d starts: %v", delivered, startsTo(g, workerToken), err)
			}
		})
	}
}

func TestWarmRenewalSeparatesTwoServingRecipients(t *testing.T) {
	for _, change := range []string{"first", "second", "generation", "payload", "current"} {
		t.Run(change, func(t *testing.T) {
			g, s, uid := servingAfterCleanup(t, false)
			second := g.spawn(workerSpec(t))
			name := s.Name
			if second.Sandbox.PodUID != uid || !poolGuestSpec(g.pod(name).Spec) {
				t.Fatal("expected both roles in one pool Pod")
			}
			roles := slices.DeleteFunc(templateRoles(s), func(role claim.Role) bool { return role != claim.RoleTester && role != claim.RoleArchitect })
			if len(roles) != 2 {
				t.Fatal("missing role")
			}
			tokens := map[claim.Role]claim.Token{claim.RoleArchitect: rootToken, claim.RoleTester: workerToken}
			g.eventually("both recorded live children", func() bool {
				seen, err := g.r.storedSandbox(name)
				if err != nil || seen == nil {
					return false
				}
				for _, role := range roles {
					state, ok := g.r.launchers.State(tokens[role], uid)
					if !ok || state.Child == nil || state.Child.Generation != 1 || state.Child.PID != 42 || seen.Annotations[addressesAnnotation(role)] == "" {
						return false
					}
				}
				return true
			})
			stale := roles[0]
			if change == "second" || change == "generation" {
				stale = roles[1]
			}
			roleName := roleSecretName(name, stale)
			sessions := map[claim.Role]*launcherconn.Session{}
			for _, role := range roles {
				sessions[role] = launcherSessionOf(g, tokens[role])
				if !sessions[role].MatchesCredential(credentialFromSecret(g.secret(roleSecretName(name, role))).hash) {
					t.Fatal("unexpected credential before the change")
				}
			}
			switch change {
			case "first", "second":
				editSecret(g, roleName, func(v *corev1.Secret) { v.Data[LauncherTokenFile] = []byte("changed-recipient") })
			case "generation":
				session := sessions[stale]
				g.reportGeneration(session, 2)
			}
			initial := g.adoptionsOf(name)
			if len(initial) == 0 {
				t.Fatal("missing initial adoption")
			}
			baseline := initial[len(initial)-1]
			g.r.newGitHubBundles = appauth.BundlesOf(namedAppBundle("tworoles"))
			var fired atomic.Bool
			before := map[claim.Role]int{}
			for _, role := range roles {
				before[role] = len(g.sent(tokens[role]))
			}
			if change == "payload" {
				g.r.refreshGitHubCredentials(g.ctx)
				g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if a.(k8stesting.GetAction).GetName() != roleName || !fired.CompareAndSwap(false, true) {
						return false, nil, nil
					}
					v := g.secret(roleName).DeepCopy()
					v.Data[LauncherTokenFile] = []byte("temporary-role-token")
					return true, v, nil
				})
				g.r.pushAdoptions(g.ctx)
			} else {
				servingTick(t, g)
			}
			bundles := g.adoptionsOf(name)[len(initial):]
			if change == "payload" && !fired.Load() {
				t.Fatal("the changed payload was not read")
			}
			direct := map[claim.Role][]shimwire.LauncherRefreshGitHub{}
			for _, role := range roles {
				for _, msg := range g.sent(tokens[role])[before[role]:] {
					f, ok := msg.(shimwire.LauncherRefreshGitHub)
					if !ok {
						t.Fatalf("unexpected frame to %s: %T", role, msg)
					}
					direct[role] = append(direct[role], f)
				}
			}
			for _, role := range roles {
				expected := role != stale || change == "current" || change == "payload"
				files := baseline.Roles[string(role)]
				for _, bundle := range bundles {
					files = bundle.Roles[string(role)]
				}
				for _, frame := range direct[role] {
					files.GH = frame.GH
				}
				updated := strings.Contains(files.GH["sjawhar/"+ghconfig.HostsFile], "ghs_review_tworoles")
				if updated != expected || files.LauncherToken != baseline.Roles[string(role)].LauncherToken || sessions[role] != launcherSessionOf(g, tokens[role]) || startsTo(g, tokens[role]) != 1 {
					t.Errorf("%s with %s changed: pool=%d direct=%d renewed=%t token changed=%t starts=%d", role, change, len(bundles), len(direct[role]), updated, files.LauncherToken != baseline.Roles[string(role)].LauncherToken, startsTo(g, tokens[role]))
				}
			}
		})
	}
}

func TestRelaunchRequiresTheServingCredentialBeforeStop(t *testing.T) {
	for _, warm := range []bool{false, true} {
		for _, change := range []string{"token", "generation", "current"} {
			t.Run(fmt.Sprintf("warm=%t/%s", warm, change), func(t *testing.T) {
				g := newWarmRig(t, 1, withTestBootTimeout(), withOptions(func(o *Options) {
					if !warm {
						o.Sandbox.Virtual.WarmPool = nil
					}
				}))
				if warm {
					g.awaitReadyGuests(1)
				}
				spec := rootSpec(t)
				old := g.spawn(spec)
				name, uid := old.Sandbox.Name, old.Sandbox.PodUID
				if poolGuestSpec(g.pod(name).Spec) != warm {
					t.Fatal("wrong pod shape")
				}
				session := launcherSessionOf(g, rootToken)
				g.eventually("active architect", func() bool {
					state, ok := g.r.launchers.State(rootToken, uid)
					return ok && state.Child != nil && state.Child.PID == 42 && state.Child.Generation == 1
				})
				if change == "token" {
					editSecret(g, roleSecretName(name, spec.Role), func(v *corev1.Secret) { v.Data[LauncherTokenFile] = []byte("new-recipient") })
				}
				if change == "generation" {
					g.reportGeneration(session, 2)
				}
				n, m := len(g.sent(rootToken)), len(g.adoptionsOf(name))
				spec = nextGeneration(spec, 2)
				spec.ResumeSessionFile = resumeSession
				_, err := g.r.Resume(g.ctx, &old, spec)
				frames := g.sent(rootToken)[n:]
				got := commandsOf(frames)
				if change == "current" {
					if err != nil || got != "stop 1, start 2" {
						t.Fatalf("current role: %s %v", got, err)
					}
					return
				}
				if err == nil || got != "" || len(g.adoptionsOf(name)) != m || session != launcherSessionOf(g, rootToken) {
					t.Fatalf("unexpected handoff: %s pool=%d err=%v", got, len(g.adoptionsOf(name))-m, err)
				}
				for _, frame := range frames {
					if _, ok := frame.(shimwire.LauncherRefreshGitHub); ok {
						t.Fatal("sent credentials to the wrong recipient")
					}
				}
			})
		}
	}
}
