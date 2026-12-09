package sandbox

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var (
	_ runtime.SlotCredentials      = (*Runtime)(nil)
	_ runtime.SlotCredentialChecks = (*Runtime)(nil)
)

// WriteSlotCredential writes token's slot Secret in its issue's live pod as a refresh does: with
// the refresh's writer (writeSlotCredential), the layout the pod's projection serves and the
// slot's launch fence (refreshUpdate). It waits for an in-flight launch or update with no lock
// held, then reads the slot again. A context that ends first is ErrSlotCredentialPending.
// With no live pod it writes nothing. An error reading the Sandbox is returned.
func (r *Runtime) WriteSlotCredential(ctx context.Context, token claim.Token) error {
	if r.newGitHubBundles == nil {
		return nil
	}
	slot, ok := token.Slot()
	if !ok {
		return fmt.Errorf("%s names no slot", token)
	}
	for {
		if ctx.Err() != nil {
			return fmt.Errorf("%w: %w", runtime.ErrSlotCredentialPending, ctx.Err())
		}
		pod, uid, err := r.slotPod(token)
		if err != nil {
			return err
		}
		if pod == nil {
			return nil // The slot's next launch writes its Secret.
		}
		key := slotKey{sandbox: pod.Name, slot: slot}
		r.launchedMu.Lock()
		fence := r.slotFences[key]
		var version uint64
		var blocked <-chan struct{}
		if fence != nil {
			version, blocked = fence.version, fence.updating
			if fence.launches > 0 {
				if fence.ended == nil {
					fence.ended = make(chan struct{})
				}
				blocked = fence.ended
			}
		}
		r.launchedMu.Unlock()
		if blocked != nil {
			select {
			case <-blocked:
				continue
			case <-ctx.Done():
				return fmt.Errorf("%w: %w", runtime.ErrSlotCredentialPending, ctx.Err())
			}
		}
		holders, err := r.slotHolders(ctx)
		if err != nil {
			return err
		}
		repo, _ := fetchRepository(pod)
		_, _, err = r.writeSlotCredential(ctx, pod, uid, slot, repo, r.newGitHubBundles(), slotWrite{
			role: func(secret *corev1.Secret) claim.Role {
				return r.slotAppRole(holders, pod.Name, slot, secret.Annotations[launchedRoleAnnotation])
			},
			commit: func(update func() error) error { return r.refreshUpdate(key, fence, version, update) },
		})
		if !errors.Is(err, errSlotLaunching) {
			return err
		}
	}
}

// SlotHoldsCredential answers nil when the hosts.yml that token's slot reads, for the default
// owner its Secret records, holds the token of role's App. The controller's bundle is asked for by
// that recorded owner (Options.ControllerCredential), as its writer asks (writeSlotCredential). A
// controller whose Secret records no owner has no gh files to hold.
//
// It compares the Secret's hosts.yml with the bundle first. Then it asks the slot's launcher for
// one bounded read of the file its pod projects (shimwire.LauncherCredentialCheck), since the
// kubelet updates a projection after the Secret.
//
// It answers these errors:
//   - ErrSlotCredentialPending where no live pod or connected launcher is there, where the Secret
//     or the projection does not hold the token yet, or where the launcher's answer does not come.
//   - ErrAwaitsPodUpdate for a launcher whose hello offered no credential check.
//   - an error of its own for a Sandbox, Secret or launcher read that fails.
func (r *Runtime) SlotHoldsCredential(ctx context.Context, token claim.Token, role claim.Role) error {
	if r.newGitHubBundles == nil {
		return nil
	}
	pod, _, err := r.slotPod(token)
	if err != nil {
		return err
	}
	if pod == nil {
		return runtime.ErrSlotCredentialPending
	}
	session, checks := r.launchers.credentialChecker(token, string(pod.UID))
	if session == nil {
		return runtime.ErrSlotCredentialPending
	}
	if !checks {
		return runtime.ErrAwaitsPodUpdate
	}
	slot, ok := token.Slot()
	if !ok {
		return fmt.Errorf("%s names no slot", token)
	}
	launcher := launcherOf(slot)
	reading, cancel := call(ctx)
	secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(reading, roleSecretName(pod.Name, launcher), metav1.GetOptions{})
	cancel()
	if err != nil {
		return err
	}
	repo, _ := fetchRepository(pod)
	owner := string(secret.Data[GitHubDefaultKey])
	var bundle ghconfig.Bundle
	if launcher == claim.RoleController {
		if owner == "" {
			return nil
		}
		bundle, err = r.controllerCredential(ctx, owner)
	} else {
		bundle, err = r.newGitHubBundles().Bundle(ctx, secret.Annotations[annotationIssue], role, repo)
	}
	if err != nil {
		return err
	}
	if owner == "" {
		return nil
	}
	want, projected := servedLayout(pod, slot, repo, bundle)[owner]
	if !projected {
		return fmt.Errorf("the credential holds no projected directory for %s", owner)
	}
	wantToken, err := ghconfig.TokenFromHosts([]byte(want.Hosts))
	if err != nil {
		return err
	}
	held, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)])
	if err != nil {
		return err
	}
	if held != wantToken {
		return runtime.ErrSlotCredentialPending
	}
	check := shimwire.LauncherCredentialCheck{ID: "credential-check-" + rand.Text(), HostsFile: owner + "/" + ghconfig.HostsFile,
		TokenDigest: shimwire.GitHubTokenDigest(wantToken)}
	asking, cancel := call(ctx)
	answer, _, err := r.launchers.requestSession(asking, session, check, check.ID)
	cancel()
	if err != nil {
		return fmt.Errorf("%w: %w", runtime.ErrSlotCredentialPending, err)
	}
	result, ok := answer.(shimwire.LauncherCredentialCheckResult)
	if !ok {
		return fmt.Errorf("a credential check of %s got %T", token, answer)
	}
	if result.Error != "" {
		return fmt.Errorf("a credential check of %s failed: %s", token, result.Error)
	}
	if !result.OK {
		return runtime.ErrSlotCredentialPending
	}
	return nil
}

// slotPod is the live pod of token's Sandbox and that Sandbox's uid. It returns nil where none
// runs, and returns any error reading the Sandbox.
func (r *Runtime) slotPod(token claim.Token) (*corev1.Pod, types.UID, error) {
	name := SandboxName(token)
	sandbox, err := r.storedSandbox(name)
	if err != nil || sandbox == nil {
		return nil, "", err
	}
	pod := r.storedPod(name)
	if pod == nil || !r.livePod(sandbox, pod) {
		return nil, "", nil
	}
	return pod, sandbox.UID, nil
}

// SlotChecksCredential is runtime.SlotCredentialChecks over the slot's live pod: a pod whose
// launcher has not connected yet counts as one that checks.
func (r *Runtime) SlotChecksCredential(issue string, slot claim.Agent) (string, bool, error) {
	token, err := r.slotToken(issue, slot)
	if err != nil {
		return "", false, err
	}
	pod, _, err := r.slotPod(token)
	if err != nil {
		return "", false, err
	}
	if pod == nil {
		return "", false, nil
	}
	session, checks := r.launchers.credentialChecker(token, string(pod.UID))
	return string(pod.UID), session == nil || checks, nil
}

// slotToken is the claim token of issue's slot. Options.Project is the legion.dev/project label's
// value and need not be a claim.ProjectToken, so it goes through ProjectToken first, as the
// launcher's hello and issueSandboxName take it.
func (r *Runtime) slotToken(issue string, slot claim.Agent) (claim.Token, error) {
	project, err := claim.ProjectToken(r.project)
	if err != nil {
		return "", err
	}
	return claim.AgentToken(project, issue, slot)
}
