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
	return r.suspendIssueSandbox(ctx, runtime.ProjectSandbox{Name: name, Issue: issue, Tree: tree}, authorize, settle...)
}

// SuspendIssueSandbox acts on the named issue Sandbox from the release inventory.
func (r *Runtime) SuspendIssueSandbox(ctx context.Context, target runtime.ProjectSandbox, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	if target.SandboxUID == "" {
		return fmt.Errorf("suspend issue %s: Sandbox %s has no recorded UID", target.Issue, target.Name)
	}
	return r.suspendIssueSandbox(ctx, target, authorize, settle...)
}

func (r *Runtime) suspendIssueSandbox(ctx context.Context, target runtime.ProjectSandbox, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	name, issue, tree := target.Name, target.Issue, target.Tree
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
	if target.SandboxUID != "" {
		if string(s.UID) != target.SandboxUID {
			return fmt.Errorf("suspend issue %s: Sandbox %s now has UID %s, expected %s", issue, name, s.UID, target.SandboxUID)
		}
		if err := r.checkReleasePod(ctx, target, s); err != nil {
			return err
		}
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
	if target.SandboxUID != "" {
		if err := r.checkReleasePod(ctx, target, s); err != nil {
			return err
		}
	}
	if _, err := r.suspendOver(ctx, s, nil, daemonEnd{}); err != nil {
		return fmt.Errorf("suspend issue %s: %w", issue, err)
	}
	if _, err := r.awaitPodGone(ctx, s, false); err != nil {
		return err
	}
	if err := r.deleteStoredSandbox(ctx, name, s.UID, true); err != nil {
		return fmt.Errorf("suspend issue %s: %w", issue, err)
	}
	r.log.Info("sandbox runtime: deleted the closed issue's Sandbox and the role Secrets it owned", "issue", issue, "sandbox", name, "uid", s.UID)
	return nil
}

func (r *Runtime) checkReleasePod(ctx context.Context, target runtime.ProjectSandbox, s *sandbox) error {
	pod, err := r.apiPod(ctx, target.Name)
	if err != nil {
		return err
	}
	if pod != nil && (!ownedBy(pod, s.UID) || string(pod.UID) != target.PodUID) {
		return fmt.Errorf("suspend issue %s: Sandbox %s now has pod UID %s, expected %q", target.Issue, target.Name, pod.UID, target.PodUID)
	}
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
