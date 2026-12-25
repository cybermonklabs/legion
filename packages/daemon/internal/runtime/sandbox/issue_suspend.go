package sandbox

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var (
	_ runtime.IssueSuspender = (*Runtime)(nil)
	_ runtime.IssueReleaser  = (*Runtime)(nil)
)

func (r *Runtime) SuspendIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return fmt.Errorf("suspend issue %s: %w", issue, err)
	}
	return r.SuspendIssueSandbox(ctx, name, issue, tree, authorize, settle...)
}

// SuspendIssueSandbox ends the pod of the Sandbox the caller named among the Sandboxes of issue and
// tree: the issue's own pod, or one of its task pods, which issueSandbox does not resolve.
func (r *Runtime) SuspendIssueSandbox(ctx context.Context, name, issue, tree string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	_, err := r.endIssuePod(ctx, name, issue, tree, authorize, settle, false)
	return err
}

func (r *Runtime) ReleaseIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
	writing func(context.Context) error) (bool, error) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return false, fmt.Errorf("release issue %s: %w", issue, err)
	}
	var hooks []func(context.Context, runtime.ActRead) error
	if writing != nil {
		hooks = append(hooks, func(ctx context.Context, _ runtime.ActRead) error { return writing(ctx) })
	}
	return r.endIssuePod(ctx, name, issue, tree, authorize, hooks, true)
}

func (r *Runtime) endIssuePod(ctx context.Context, name, issue, tree string, authorize func(context.Context) (bool, error),
	hooks []func(context.Context, runtime.ActRead) error, keep bool) (bool, error) {
	act := "suspend"
	if keep {
		act = "release"
	}
	endTurn, err := r.lockPod(ctx, name)
	if err != nil {
		return false, err
	}
	defer endTurn()
	object, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
	if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
		_, err = authorize(ctx)
		return false, err
	}
	if err != nil {
		return false, fmt.Errorf("%s issue %s: read Sandbox: %w", act, issue, err)
	}
	s, err := decodeSandbox(object)
	if err != nil {
		return false, err
	}
	if s.Labels[labelProject] != r.project || s.Labels[labelIssue] != labelValue(issue) || s.Labels[labelTree] != labelValue(tree) {
		return false, fmt.Errorf("%s issue %s: Sandbox %s does not belong to this issue and tree", act, issue, s.Name)
	}
	authorized, err := authorize(ctx)
	if err != nil || !authorized {
		return false, err
	}
	if keep && releasedKept(object) {
		return false, nil
	}
	var pod *corev1.Pod
	if keep {
		pod = r.storedPod(name)
	}
	if len(hooks) > 0 {
		read := func(ctx context.Context, recorded runtime.RecordedAct) (runtime.ActState, error) {
			return r.actState(ctx, name, recorded)
		}
		for _, hook := range hooks {
			if err := hook(ctx, read); err != nil {
				return false, fmt.Errorf("%s issue %s: %w", act, issue, err)
			}
		}
	}
	if _, err := r.suspendOver(ctx, s, pod, daemonEnd{}); err != nil {
		return false, fmt.Errorf("%s issue %s: %w", act, issue, err)
	}
	if _, err := r.awaitPodGone(ctx, s, false); err != nil {
		return false, err
	}
	if keep && ownsKeptVolume(s) {
		if err := r.deleteIssueSecrets(ctx, s); err != nil {
			return false, fmt.Errorf("%s issue %s: %w", act, issue, err)
		}
		uid := string(s.UID)
		if _, err := r.annotate(ctx, s, map[string]*string{secretsReleasedAnnotation: &uid}); err != nil {
			return false, fmt.Errorf("%s issue %s: record that its Secrets are deleted: %w", act, issue, err)
		}
		r.noteTaken(name, sandboxTaken{uid: s.UID, released: true})
		r.log.Info("sandbox runtime: released the issue's pod and kept its Sandbox, which owns the issue's kept volume, Suspended; deleted the Secrets that the next launch writes again",
			"issue", issue, "sandbox", name, "uid", s.UID, "claim", issueClaimName(name))
		return true, nil
	}
	if err := r.deleteStoredSandbox(ctx, name); err != nil {
		return false, fmt.Errorf("%s issue %s: %w", act, issue, err)
	}
	if keep {
		r.log.Info("sandbox runtime: deleted the released issue's Sandbox and the role Secrets it owned", "issue", issue, "sandbox", name, "uid", s.UID)
		return true, nil
	}
	r.log.Info("sandbox runtime: deleted the closed issue's Sandbox and the role Secrets it owned", "issue", issue, "sandbox", name, "uid", s.UID)
	return true, nil
}

func (r *Runtime) deleteIssueSecrets(ctx context.Context, s *sandbox) error {
	if err := r.kube.CoreV1().Secrets(r.namespace).Delete(ctx, secretName(s.Name), metav1.DeleteOptions{}); err != nil && fault.Kubernetes(fault.KubeSecretDelete, err).Class != fault.Gone {
		return fmt.Errorf("delete Secret %s: %w", secretName(s.Name), err)
	}
	return r.deleteRoleSecrets(ctx, s, r.sandboxRoles(s))
}

func (r *Runtime) deleteRoleSecrets(ctx context.Context, s *sandbox, roles []claim.Role) error {
	secrets := r.kube.CoreV1().Secrets(r.namespace)
	for _, role := range roles {
		name := roleSecretName(s.Name, role)
		if err := secrets.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && fault.Kubernetes(fault.KubeSecretDelete, err).Class != fault.Gone {
			return fmt.Errorf("delete Secret %s: %w", name, err)
		}
		r.forgetSlotHeld(s.Name, role)
	}
	return nil
}
