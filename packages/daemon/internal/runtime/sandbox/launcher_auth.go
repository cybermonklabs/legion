package sandbox

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

type launcherCredential struct {
	podUID, issue string
	hash          [sha256.Size]byte
}

type launcherCredentials struct {
	mu      sync.Mutex
	secrets map[string]map[types.UID]launcherCredential
	reads   heldOffCalls
	binds   heldOffCalls
}

const credentialRetry = 10 * time.Second

type heldOffCalls struct {
	mu     sync.Mutex
	failed map[string]time.Time
	calls  singleflight.Group
}

func (c *heldOffCalls) do(ctx context.Context, now func() time.Time, key, flight string, call func() (any, error)) (any, error) {
	if from := c.heldOffUntil(key); now().Before(from) {
		return nil, fmt.Errorf("its last try failed; it is tried again from %s", from.UTC().Format(time.RFC3339))
	}
	result := c.calls.DoChan(flight, func() (any, error) {
		value, err := call()
		c.settle(key, now(), err)
		return value, err
	})
	select {
	case done := <-result:
		return done.Val, done.Err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *heldOffCalls) heldOffUntil(key string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	failed, ok := c.failed[key]
	if !ok {
		return time.Time{}
	}
	return failed.Add(credentialRetry)
}

func (c *heldOffCalls) settle(key string, at time.Time, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case errors.Is(err, errDeclined):
		return
	case err == nil:
		delete(c.failed, key)
		return
	}
	for held, failed := range c.failed {
		if !at.Before(failed.Add(credentialRetry)) {
			delete(c.failed, held)
		}
	}
	if c.failed == nil {
		c.failed = make(map[string]time.Time)
	}
	c.failed[key] = at
}

var errDeclined = errors.New("declined")

var (
	errNotBindable     = fmt.Errorf("the pod is not its Sandbox's current live pod: %w", errDeclined)
	errTokenNotCurrent = fmt.Errorf("the token is not the one its role's Secret holds: %w", errDeclined)
	errTurnHeld        = fmt.Errorf("its pod's launch turn is held: %w", errDeclined)
)

func (r *Runtime) LauncherResolver() stream.LauncherResolver {
	return func(hello shimwire.LauncherHello) (stream.LauncherHandler, shimwire.LauncherHelloAck, string) {
		if hello.Pool {
			return r.poolHello(hello)
		}
		role := claim.Role(hello.Role)
		view, err := r.view(hello.Sandbox)
		if err != nil || view.sandbox == nil || view.pod == nil || string(view.pod.UID) != hello.PodUID {
			return nil, shimwire.LauncherHelloAck{}, "launcher pod is not the current controller-owned pod"
		}
		kind, err := podKindOf(view.sandbox.Labels)
		if err != nil {
			return nil, shimwire.LauncherHelloAck{}, "launcher role is not one of its pod's roles"
		}
		if !slices.Contains(r.sandboxRoles(view.sandbox), role) {
			return nil, shimwire.LauncherHelloAck{}, "launcher role is not one of its pod's roles"
		}
		ctx, cancel := context.WithTimeout(context.Background(), apiTimeout)
		defer cancel()
		credential, err := r.launcherCredential(ctx, view.sandbox, role)
		if err != nil {
			return nil, shimwire.LauncherHelloAck{}, "launcher credential is unavailable"
		}
		hash := sha256.Sum256([]byte(hello.Token))
		if subtle.ConstantTimeCompare(credential.hash[:], hash[:]) != 1 {
			return nil, shimwire.LauncherHelloAck{}, "launcher token is not current"
		}
		if poolGuestSpec(view.pod.Spec) {
			owner, err := r.warmRoleOwner(ctx, view.sandbox, credential.issue)
			if err != nil || credential.podUID != hello.PodUID || firstAdoption(owner) && owner.Annotations[launcherImageAnnotation] != boundGuest+hello.PodUID {
				return nil, shimwire.LauncherHelloAck{}, "launcher pod is not the assigned warm pod"
			}
		}
		if credential.podUID != hello.PodUID {
			switch err := r.bindAtHello(ctx, view.sandbox, view.pod, role, hash); {
			case errors.Is(err, errTokenNotCurrent):
				return nil, shimwire.LauncherHelloAck{}, "launcher token is not current"
			case errors.Is(err, errDeclined):
				return nil, shimwire.LauncherHelloAck{}, "launcher pod UID is not bound to its Secret epoch"
			case err != nil:
				return nil, shimwire.LauncherHelloAck{}, "launcher pod could not be bound to its Secret epoch"
			}
			credential, err = r.launcherCredential(ctx, view.sandbox, role)
			if err != nil || subtle.ConstantTimeCompare(credential.hash[:], hash[:]) != 1 || credential.podUID != hello.PodUID {
				return nil, shimwire.LauncherHelloAck{}, "launcher pod UID is not bound to its Secret epoch"
			}
		}
		project, err := claim.ProjectToken(r.project)
		if err != nil {
			return nil, shimwire.LauncherHelloAck{}, "launcher credential does not name this pod's role"
		}
		token, err := kind.claimToken(project, credential.issue, claim.Agent(role))
		if err != nil || r.sandboxOf(token) != hello.Sandbox {
			return nil, shimwire.LauncherHelloAck{}, "launcher credential does not name this pod's role"
		}
		return r.launchers.Accept(token, credential.issue, keptVolumeSince(view.sandbox), hello), r.launcherHelloAck(kind, hello), ""
	}
}

func keptVolumeSince(s *sandbox) time.Time {
	if !ownsKeptVolume(s) {
		return time.Time{}
	}
	return s.CreationTimestamp.Time
}

func (r *Runtime) launcherHelloAck(kind podKind, hello shimwire.LauncherHello) shimwire.LauncherHelloAck {
	ack := shimwire.LauncherHelloAck{KernelKills: true, AgentRuns: r.launchers.AgentRuns != nil}
	switch kind.(type) {
	case issuePod:
		ack.MemoryGuard = r.earlierMemoryGuard
		if hello.ActsAfterGiveUp {
			ack.MemoryGuard = r.memoryGuard
		}
		ack.VolumeTrim = r.volumeTrim
		ack.AgentKills = true
	case controllerPod:
		ack.MemoryGuard = r.controllerMemoryGuard
	}
	return ack
}

func (r *Runtime) launcherCredential(ctx context.Context, s *sandbox, role claim.Role) (launcherCredential, error) {
	return r.secretCredential(ctx, s, roleSecretName(s.Name, role))
}

// secretCredential is the credential the launcher Secret name of s holds, as launcherCredential
// reads a role's: a role Secret, or a warm pod's pool Secret (poolHello).
func (r *Runtime) secretCredential(ctx context.Context, s *sandbox, name string) (launcherCredential, error) {
	if credential, held := r.launcherAuth.lookup(name, s.UID); held {
		return credential, nil
	}
	key := credentialKey(name, s.UID)
	read, err := r.launcherAuth.reads.do(ctx, r.now, key, key, func() (any, error) { return r.readLauncherCredential(s, name) })
	if err != nil {
		return launcherCredential{}, fmt.Errorf("launcher Secret %s: %w", name, err)
	}
	return read.(launcherCredential), nil
}

func credentialKey(name string, uid types.UID) string { return name + "/" + string(uid) }

func (r *Runtime) readLauncherCredential(s *sandbox, name string) (launcherCredential, error) {
	if credential, held := r.launcherAuth.lookup(name, s.UID); held {
		return credential, nil
	}
	secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(r.lifetime, name, metav1.GetOptions{})
	credential := launcherCredential{}
	if err == nil {
		credential, err = credentialOf(secret, s)
	}
	if err != nil {
		r.log.Warn("sandbox runtime: a launcher Secret could not be read; its launcher's hellos are refused until it is read again",
			"secret", name, "sandbox", s.Name, "readAgainAfter", credentialRetry, "err", err)
		return launcherCredential{}, err
	}
	return r.launcherAuth.store(name, s.UID, credential), nil
}

func credentialOf(secret *corev1.Secret, s *sandbox) (launcherCredential, error) {
	if !ownedBySandbox(secret.OwnerReferences, s.UID) || len(secret.Data[LauncherTokenFile]) == 0 {
		return launcherCredential{}, fmt.Errorf("launcher Secret %s is not a credential of Sandbox %s", secret.Name, s.Name)
	}
	return credentialFromSecret(secret), nil
}

func credentialFromSecret(secret *corev1.Secret) launcherCredential {
	return launcherCredential{podUID: secret.Annotations[launcherPodUIDAnnotation],
		issue: secret.Annotations[annotationIssue], hash: sha256.Sum256(secret.Data[LauncherTokenFile])}
}

func (r *Runtime) warmRoleOwner(ctx context.Context, s *sandbox, issue string) (*sandbox, error) {
	current, err := r.assignedGuest(ctx, issue)
	if err != nil || !current.ownsGuest(s, issue) || current.mode() != modeRunning || current.rebuildingGuest() {
		return nil, errNotBindable
	}
	return current, nil
}

func bindable(s *sandbox, pod *corev1.Pod) bool {
	return s.mode() != modeSuspended && pod.DeletionTimestamp == nil && !terminal(pod) && !poolGuestSpec(pod.Spec)
}

func (r *Runtime) bindAtHello(ctx context.Context, s *sandbox, pod *corev1.Pod, role claim.Role, hash [sha256.Size]byte) error {
	if !bindable(s, pod) {
		return errNotBindable
	}
	key := string(s.UID) + "/" + string(pod.UID)
	_, err := r.launcherAuth.binds.do(ctx, r.now, key, fmt.Sprintf("%s/%s/%x", key, role, hash), func() (any, error) {
		return nil, r.bindCurrentPod(s.Name, s.UID, pod.UID, role, hash)
	})
	return err
}

func (r *Runtime) bindCurrentPod(name string, sandboxUID, podUID types.UID, role claim.Role, hash [sha256.Size]byte) error {
	release, free := r.tryLockPod(name)
	if !free {
		return errTurnHeld
	}
	defer release()
	ctx, cancel := context.WithTimeout(r.lifetime, r.helloBindBound)
	defer cancel()
	failed := func(err error) error {
		r.log.Warn("sandbox runtime: binding the role launchers of a pod made outside a launch failed; its launchers' hellos are refused until a binding lands",
			"sandbox", name, "pod", podUID, "bindAgainAfter", credentialRetry, "err", err)
		return err
	}
	v, err := r.view(name)
	if err != nil {
		return failed(fmt.Errorf("read sandbox %s and its pod from the stores: %w", name, err))
	}
	if v.sandbox == nil || v.sandbox.UID != sandboxUID || v.pod == nil || v.pod.UID != podUID || !bindable(v.sandbox, v.pod) {
		return errNotBindable
	}
	if _, err := podKindOf(v.sandbox.Labels); err != nil {
		return failed(fmt.Errorf("sandbox %s's pod: %w", name, err))
	}
	secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(ctx, roleSecretName(name, role), metav1.GetOptions{})
	if err != nil {
		return failed(fmt.Errorf("read launcher secret %s: %w", roleSecretName(name, role), err))
	}
	current, err := credentialOf(secret, v.sandbox)
	if err != nil {
		return failed(err)
	}
	r.cacheLauncherCredential(v.sandbox, secret)
	if subtle.ConstantTimeCompare(current.hash[:], hash[:]) != 1 {
		return errTokenNotCurrent
	}
	if v.sandbox.Labels[labelIssue] != "" {
		owner, err := r.issueSandbox(current.issue)
		if err != nil || owner != name {
			return errNotBindable
		}
		if v.sandbox.Labels[labelPool] == poolGuest {
			assigned, err := r.warmRoleOwner(ctx, v.sandbox, current.issue)
			if err != nil || firstAdoption(assigned) || assigned.issuedGuest() || poolGuestSpec(assigned.Spec.PodTemplate.Spec) {
				return errNotBindable
			}
		}
	}
	var unbound []claim.Role
	for _, each := range templateRoles(v.sandbox) {
		if credential, held := r.launcherAuth.lookup(roleSecretName(name, each), sandboxUID); !held || credential.podUID != string(podUID) {
			unbound = append(unbound, each)
		}
	}
	if len(unbound) == 0 {
		return nil
	}
	if err := r.bindLauncherSecrets(ctx, v.sandbox, unbound, string(podUID)); err != nil {
		return failed(err)
	}
	r.log.Info("sandbox runtime: bound the role launchers of a pod made outside a launch to that pod",
		"sandbox", name, "pod", podUID, "roles", unbound)
	return nil
}

func (c *launcherCredentials) lookup(name string, uid types.UID) (credential launcherCredential, held bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	credential, held = c.secrets[name][uid]
	return credential, held
}

func (c *launcherCredentials) bind(name string, uid types.UID, credential launcherCredential) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.secrets == nil {
		c.secrets = make(map[string]map[types.UID]launcherCredential)
	}
	c.secrets[name] = map[types.UID]launcherCredential{uid: credential}
}

func (c *launcherCredentials) store(name string, uid types.UID, credential launcherCredential) launcherCredential {
	c.mu.Lock()
	defer c.mu.Unlock()
	if held, ok := c.secrets[name][uid]; ok {
		return held
	}
	if c.secrets == nil {
		c.secrets = make(map[string]map[types.UID]launcherCredential)
	}
	if c.secrets[name] == nil {
		c.secrets[name] = make(map[types.UID]launcherCredential)
	}
	c.secrets[name][uid] = credential
	return credential
}

func (c *launcherCredentials) forget(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.secrets, name)
}

func (r *Runtime) cacheLauncherCredential(s *sandbox, secret *corev1.Secret) {
	r.launcherAuth.bind(secret.Name, s.UID, credentialFromSecret(secret))
}

func (r *Runtime) forgetSlotHeld(name string, role claim.Role) {
	r.launcherAuth.forget(roleSecretName(name, role))
	r.forgetSlot(slotKey{sandbox: name, slot: slotOf(role)})
}

func (r *Runtime) forgetLauncherCredentials(s *sandbox) {
	for _, role := range r.sandboxRoles(s) {
		r.forgetSlotHeld(s.Name, role)
	}
}
