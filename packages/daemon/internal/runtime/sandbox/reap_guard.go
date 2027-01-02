package sandbox

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
