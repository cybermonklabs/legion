package sandbox

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *Runtime) guardSessionVolumeReap(ctx context.Context, s *sandbox) error {
	kind, ok := r.sessionVolumeKind(s)
	if !ok || sandboxStoresSessionsInDatabase(s) {
		return nil
	}
	claims, err := r.sessionVolumeClaims(ctx, s, kind)
	if err != nil {
		return fmt.Errorf("read claims before reaping volume %s: %w", issueVolume+"-"+s.Name, err)
	}
	for _, c := range claims {
		if c.Session == "" {
			continue
		}
		return fmt.Errorf("refuse to reap volume %s: claim %s records file-store session %s; to keep its contents, run legion sessions import first, then run legion claims retry --claim %s --fresh-session to start it in a new session",
			issueVolume+"-"+s.Name, c.Token, c.Session, c.Token)
	}
	return nil
}

// guardCodexConversation refuses the start of one role that would replace the issue's volume while it holds the only
// copy of another claim's Codex conversation. A claim names the file for as long as that is so: the pod's launcher
// saves the conversation in the session database before Codex runs, and the claim names no file once Codex registers.
func (r *Runtime) guardCodexConversation(ctx context.Context, s *sandbox, issue string, own claim.Token) error {
	if !ownsKeptVolume(s) {
		return nil
	}
	claims, err := r.store.IssueClaims(ctx, r.project, issue)
	if err != nil {
		return fmt.Errorf("read the issue's claims before its volume is replaced: %w", err)
	}
	for _, c := range claims {
		if c.Token == own || c.SessionFile == "" || runtime.Of(c.RecordedSessionBackend()) != runtime.BackendCodex {
			continue
		}
		return fmt.Errorf("the issue's volume holds the only copy of the Codex conversation %s of claim %s. If a setting of the volume changed, put it back. Start that claim first, with its role in acp_roles: that saves the conversation in the session database. If the volume itself failed, or the conversation is not needed, give it up: legion claims retry --claim %s --fresh-session",
			c.Session, c.Token, c.Token)
	}
	return nil
}

func (r *Runtime) sessionVolumeKind(s *sandbox) (podKind, bool) {
	kind, err := podKindOf(s.Labels)
	if err != nil || !ownsIssueVolume(s) {
		return nil, false
	}
	switch kind.(type) {
	case issuePod, controllerPod:
		return kind, true
	default:
		return nil, false
	}
}

func (r *Runtime) sessionVolumeClaims(ctx context.Context, s *sandbox, kind podKind) ([]supervise.Claim, error) {
	if _, controller := kind.(controllerPod); controller {
		c, found, err := r.store.ReadClaim(ctx, claim.ControllerToken(r.project))
		if err != nil || !found {
			return nil, err
		}
		return []supervise.Claim{c}, nil
	}
	issue, provisioned := provisionedIssue(s.Spec.PodTemplate.Spec)
	if !provisioned {
		issue = s.Labels[labelIssue]
	}
	return r.store.IssueClaims(ctx, r.project, issue)
}

func ownsIssueVolume(s *sandbox) bool {
	for _, template := range s.Spec.VolumeClaimTemplates {
		if template.Metadata.Name == issueVolume {
			return true
		}
	}
	return false
}

func sandboxStoresSessionsInDatabase(s *sandbox) bool {
	return sessionStoreInPod(&s.Spec.PodTemplate.Spec) != sessionStoreName(ompsessions.StoreVolume, "", nil)
}
