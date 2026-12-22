package sandbox

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// guardSessionVolumeReap refuses to delete a Sandbox-owned volume when its pod
// template does not name SQL session storage and a claim whose file sessions
// could be on it records a session. The daemon deliberately has no
// session-database credentials, so the template is the discriminator rather
// than a lookup of the session table.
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

// sessionVolumeKind is the kind of s where s owns a volume whose file sessions
// a claim can record. An issue Sandbox owns such a volume when its pod keeps its
// volume (keptVolume) or when it is of the release before the pod-owned disk. A
// controller Sandbox always owns its working volume. Repository caches and issue
// pods on an ephemeral disk carry no claim session.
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

// sessionVolumeClaims reads the claims whose file sessions could be on s's
// volume, in any state, since a claim's session stays there whatever its state, queued included, until
// the volume is reaped: for an issue Sandbox, the claims of the exact issue key
// its pod template's workspace-init names (provisionedIssue), read by that key
// (Store.IssueClaims); for the controller's, the controller's claim by its
// token. The issue label is that key only up to 63 characters (labelValue), so a
// longer key is read from the template; a template that names no issue, which no
// pod this runtime builds carries, is read by its label.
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

// ownsIssueVolume is whether a Sandbox owns the issue claim template. An issue
// Sandbox owns one when its pod keeps its volume (keptVolume) or when it is of
// the release before the pod-owned disk. Every other issue Sandbox owns none:
// its pod owns an ephemeral disk instead.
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
