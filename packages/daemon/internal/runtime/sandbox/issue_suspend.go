package sandbox

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const issueSuspensionReceiptAnnotation = "legion.dev/issue-suspension-receipt"

var _ runtime.IssueSuspenderWithReceipt = (*Runtime)(nil)

func (r *Runtime) SuspendIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	_, err := r.SuspendIssueWithReceipt(ctx, issue, tree, runtime.IssueSuspensionReceipt{}, authorize, settle...)
	return err
}

// SuspendIssueWithReceipt writes the receipt with the suspension so a later attempt can finish that same cleanup.
func (r *Runtime) SuspendIssueWithReceipt(ctx context.Context, issue, tree string, receipt runtime.IssueSuspensionReceipt, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) (bool, error) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return false, fmt.Errorf("suspend issue %s: %w", issue, err)
	}
	endTurn, err := r.lockPod(ctx, name)
	if err != nil {
		return false, err
	}
	defer endTurn()
	object, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
	if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
		if receipt.SandboxUID != "" {
			return receipt.Reauthorize(ctx)
		}
		_, err = authorize(ctx)
		return false, err
	}
	if err != nil {
		return false, fmt.Errorf("suspend issue %s: read Sandbox: %w", issue, err)
	}
	s, err := decodeSandbox(object)
	if err != nil {
		return false, err
	}
	if receipt.SandboxUID != "" && string(s.UID) != receipt.SandboxUID {
		return false, runtime.ErrSandboxChanged
	}
	if s.Labels[labelProject] != r.project || s.Labels[labelIssue] != labelValue(issue) || s.Labels[labelTree] != labelValue(tree) {
		// A row that no longer applies ends here, so that the suspension of a tree its issue left is not tried
		// again for as long as the Sandbox stands under its new tree's label. Reauthorize only reads; authorize,
		// where a release commits, is not asked.
		if receipt.Reauthorize != nil {
			if applies, err := receipt.Reauthorize(ctx); err != nil || !applies {
				return false, err
			}
		}
		return false, fmt.Errorf("suspend issue %s: Sandbox %s does not belong to this issue and tree", issue, s.Name)
	}
	if receipt.SandboxUID != "" && s.mode() == modeSuspended &&
		s.Annotations[issueSuspensionReceiptAnnotation] == fmt.Sprintf("%s/%s/%d", receipt.Key, s.UID, s.Generation) {
		act, err := receipt.Reauthorize(ctx)
		if err != nil || !act {
			return false, err
		}
		return true, r.finishIssueSuspension(ctx, issue, s, receipt.Reauthorize)
	}
	if receipt.SandboxUID != "" && s.Generation != receipt.SandboxGeneration {
		return false, runtime.ErrSandboxChanged
	}
	authorized, err := authorize(ctx)
	if err != nil || !authorized {
		return false, err
	}
	if len(settle) > 0 {
		read := func(ctx context.Context, recorded runtime.RecordedAct) (runtime.ActState, error) {
			return r.actState(ctx, name, recorded)
		}
		for _, hook := range settle {
			if err := hook(ctx, read); err != nil {
				return false, fmt.Errorf("suspend issue %s: %w", issue, err)
			}
		}
	}
	end := daemonEnd{}
	if receipt.Key != "" {
		if receipt.SandboxUID == "" {
			if err := receipt.BindSandbox(ctx, string(s.UID), s.Generation); err != nil {
				return false, err
			}
		}
		generation := s.Generation
		if s.mode() != modeSuspended {
			generation++
		}
		end.issueSuspensionReceipt = fmt.Sprintf("%s/%s/%d", receipt.Key, s.UID, generation)
	}
	s, err = r.suspendOver(ctx, s, nil, end)
	if err != nil {
		return false, fmt.Errorf("suspend issue %s: %w", issue, err)
	}
	return false, r.finishIssueSuspension(ctx, issue, s, receipt.Reauthorize)
}

func (r *Runtime) finishIssueSuspension(ctx context.Context, issue string, s *sandbox, authorize func(context.Context) (bool, error)) error {
	if _, err := r.awaitPodGone(ctx, s, false); err != nil {
		return err
	}
	deleted, err := r.deleteStoredSandbox(ctx, s, authorize)
	if err != nil {
		return fmt.Errorf("suspend issue %s: %w", issue, err)
	}
	if deleted {
		r.log.Info("sandbox runtime: deleted the closed issue's Sandbox and the role Secrets it owned", "issue", issue, "sandbox", s.Name, "uid", s.UID)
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
