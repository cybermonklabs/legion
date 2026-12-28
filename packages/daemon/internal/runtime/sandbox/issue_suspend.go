package sandbox

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.IssueSuspender = (*Runtime)(nil)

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
	endTurn, err := r.lockPod(ctx, name)
	if err != nil {
		return err
	}
	defer endTurn()
	object, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
	if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
		_, err = authorize(ctx)
		return err
	}
	if err != nil {
		return fmt.Errorf("suspend issue %s: read Sandbox: %w", issue, err)
	}
	s, err := decodeSandbox(object)
	if err != nil {
		return err
	}
	if s.Labels[labelProject] != r.project || s.Labels[labelIssue] != labelValue(issue) || s.Labels[labelTree] != labelValue(tree) {
		return fmt.Errorf("suspend issue %s: Sandbox %s does not belong to this issue and tree", issue, s.Name)
	}
	authorized, err := authorize(ctx)
	if err != nil || !authorized {
		return err
	}
	if len(settle) > 0 {
		read := func(ctx context.Context, recorded runtime.RecordedAct) (runtime.ActState, error) {
			return r.actState(ctx, name, recorded)
		}
		for _, hook := range settle {
			if err := hook(ctx, read); err != nil {
				return fmt.Errorf("suspend issue %s: %w", issue, err)
			}
		}
	}
	if _, err := r.suspendOver(ctx, s, nil, daemonEnd{}); err != nil {
		return fmt.Errorf("suspend issue %s: %w", issue, err)
	}
	if _, err := r.awaitPodGone(ctx, s, false); err != nil {
		return err
	}
	if err := r.deleteStoredSandbox(ctx, name, "", false); err != nil {
		return fmt.Errorf("suspend issue %s: %w", issue, err)
	}
	r.log.Info("sandbox runtime: deleted the closed issue's Sandbox and the role Secrets it owned", "issue", issue, "sandbox", name, "uid", s.UID)
	return nil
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
