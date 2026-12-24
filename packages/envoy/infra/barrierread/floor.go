package barrierread

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// fullCommit is a full commit id as GitHub names one: 40 lower-case hex digits. GitHub's compare
// resolves any ref, so a branch or tag name, `main` among them, would compare as wherever it points
// now, not as a commit an image was built from.
var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// digestPinned is an image id that names its image by digest, as the kubelet reports the image a
// container runs, in printable ASCII, since a refusal prints it.
var digestPinned = regexp.MustCompile(`^[!-?A-~]+@sha256:[0-9a-f]{64}$`)

// authService is what the floor rule reads of the auth service: its Deployment, the Deployment's
// ReplicaSets, and the pods its selector selects.
type authService struct {
	namespace, name string
	deployment      Deployment
	replicaSets     []ReplicaSet
	pods            []Pod
}

// readAuth reads the auth service that deployment names as <namespace>/<name>.
func readAuth(ctx context.Context, src Source, deployment string) (authService, error) {
	namespace, name, ok := strings.Cut(deployment, "/")
	if !ok || namespace == "" || name == "" || strings.Contains(name, "/") {
		return authService{}, &Refusal{Rule: RuleAuthDeploymentNotNamespaced, Object: deployment,
			message: fmt.Sprintf("--auth-deployment %q is not <namespace>/<name>", deployment)}
	}
	unreadable := func(format string, err error) error {
		return &Refusal{Rule: RuleUnreadable, Object: deployment, Err: err, message: fmt.Sprintf(format, deployment, err)}
	}
	auth := authService{namespace: namespace, name: name}
	var err error
	if auth.deployment, err = src.Deployment(ctx, namespace, name); err != nil {
		return authService{}, unreadable("cannot read the auth service's Deployment %s, so the end of its rollout is not known: %v", err)
	}
	if auth.replicaSets, err = src.ReplicaSets(ctx, namespace, auth.deployment.Selector); err != nil {
		return authService{}, unreadable("cannot read the ReplicaSets of the auth service's Deployment %s, so the end of its rollout is not known: %v", err)
	}
	if auth.pods, err = src.Pods(ctx, namespace, auth.deployment.Selector); err != nil {
		return authService{}, unreadable("cannot read the pods of the auth service's Deployment %s: %v", err)
	}
	return auth, nil
}

// checkFloor is the floor rule both reads hold the auth service to, and returns when its rollout
// ended. The floor is a full commit of main; the rollout has ended; and the image every running
// auth pod runs, from its containers' image ids, never the Deployment's reference, names one
// revision on every platform, a full commit, the same for every pod, which GitHub compares as at or
// after the floor. It trusts the floor beyond that.
func checkFloor(ctx context.Context, rel Release, floor string, auth authService) (time.Time, error) {
	if floor == "" {
		return time.Time{}, &Refusal{Rule: RuleNoAuthFloor,
			message: "no auth floor: --auth-floor names the full commit of main the auth service must run, or a later one"}
	}
	if !fullCommit.MatchString(floor) {
		return time.Time{}, &Refusal{Rule: RuleFloorNotFullCommit, Commits: []string{floor},
			message: fmt.Sprintf("the auth floor %q is no full commit: it names 40 lower-case hex digits, never a branch or a tag", floor)}
	}
	switch status, err := rel.Compare(ctx, floor, "main"); {
	case err != nil:
		return time.Time{}, &Refusal{Rule: RuleUnreadable, Commits: []string{floor}, Err: err,
			message: fmt.Sprintf("cannot compare the auth floor %s with main: %v", floor, err)}
	case status != Ahead && status != Identical:
		return time.Time{}, &Refusal{Rule: RuleFloorOffMain, Commits: []string{floor}, Compared: status,
			message: fmt.Sprintf("the auth floor %s is no commit of main: main is %s it", floor, describe(status))}
	}
	ended, err := rolloutEnd(auth)
	if err != nil {
		return time.Time{}, err
	}
	revision, first := "", ""
	for _, pod := range auth.pods {
		if pod.Phase != "Running" {
			continue
		}
		got, err := podRevision(ctx, rel, pod)
		if err != nil {
			return time.Time{}, err
		}
		if revision == "" {
			revision, first = got, pod.Name
		} else if got != revision {
			return time.Time{}, &Refusal{Rule: RuleAuthPodsDisagree, Pods: []string{first, pod.Name}, Commits: []string{revision, got},
				message: fmt.Sprintf("the auth pods run different revisions: %s runs %s and %s runs %s", first, revision, pod.Name, got)}
		}
	}
	if revision == "" {
		return time.Time{}, &Refusal{Rule: RuleNoRunningAuthPod, Object: auth.namespace + "/" + auth.name,
			message: fmt.Sprintf("no running auth pod: the auth service's Deployment %s/%s runs none", auth.namespace, auth.name)}
	}
	if err := atOrAfterFloor(ctx, rel, floor, revision, RuleAuthBeforeFloor, "", "the auth service's revision "+revision); err != nil {
		return time.Time{}, err
	}
	return ended, nil
}

// podRevision is the one revision every image the pod runs names, on every platform of it.
func podRevision(ctx context.Context, rel Release, pod Pod) (string, error) {
	if len(pod.ImageIDs) == 0 {
		return "", &Refusal{Rule: RuleAuthPodNamesNoImage, Pods: []string{pod.Name}, message: fmt.Sprintf("the auth pod %s names no image it runs", pod.Name)}
	}
	revision, first := "", ""
	for _, image := range pod.ImageIDs {
		if !digestPinned.MatchString(image) {
			return "", &Refusal{Rule: RuleImageNotDigestPinned, Pods: []string{pod.Name}, Object: image,
				message: fmt.Sprintf("the auth pod %s runs the image %q, which names no digest", pod.Name, image)}
		}
		revisions, err := rel.Revisions(ctx, image)
		if err != nil {
			return "", &Refusal{Rule: RuleUnreadable, Pods: []string{pod.Name}, Object: image, Err: err,
				message: fmt.Sprintf("cannot read the revision of the image %s that the auth pod %s runs: %v", image, pod.Name, err)}
		}
		if len(revisions) == 0 {
			return "", &Refusal{Rule: RuleImageNamesNoRevision, Pods: []string{pod.Name}, Object: image,
				message: fmt.Sprintf("the image %s that the auth pod %s runs names no revision", image, pod.Name)}
		}
		got := ""
		for _, r := range revisions {
			switch {
			case r == "":
				return "", &Refusal{Rule: RuleImageNamesNoRevision, Pods: []string{pod.Name}, Object: image,
					message: fmt.Sprintf("the image %s that the auth pod %s runs names no revision on one of its platforms", image, pod.Name)}
			case !fullCommit.MatchString(r):
				return "", &Refusal{Rule: RuleRevisionNotFullCommit, Pods: []string{pod.Name}, Object: image, Commits: []string{r},
					message: fmt.Sprintf("the image %s that the auth pod %s runs names the revision %q, which is no full commit", image, pod.Name, r)}
			case got == "":
				got = r
			case r != got:
				return "", &Refusal{Rule: RuleImagePlatformsDisagree, Pods: []string{pod.Name}, Object: image, Commits: revisions,
					message: fmt.Sprintf("the platforms of the image %s that the auth pod %s runs name different revisions: %s", image, pod.Name, strings.Join(revisions, ", "))}
			}
		}
		if revision == "" {
			revision, first = got, image
		} else if got != revision {
			return "", &Refusal{Rule: RuleAuthPodsDisagree, Pods: []string{pod.Name}, Commits: []string{revision, got},
				message: fmt.Sprintf("the auth pod %s runs images of different revisions: %s names %s and %s names %s", pod.Name, first, revision, image, got)}
		}
	}
	return revision, nil
}

// atOrAfterFloor refuses commit, which what names, by rule, unless GitHub compares it as ahead of
// the floor or identical to it. The refusal names object, the release tag of a render release's
// commit, "" for the auth service's revision.
func atOrAfterFloor(ctx context.Context, rel Release, floor, commit string, rule Rule, object, what string) error {
	status, err := rel.Compare(ctx, floor, commit)
	if err != nil {
		return &Refusal{Rule: RuleUnreadable, Object: object, Commits: []string{commit}, Err: err,
			message: fmt.Sprintf("cannot compare %s with the auth floor %s: %v", what, floor, err)}
	}
	if status != Ahead && status != Identical {
		return &Refusal{Rule: rule, Object: object, Commits: []string{commit}, Compared: status,
			message: fmt.Sprintf("%s is %s the auth floor %s", what, describe(status), floor)}
	}
	return nil
}

func describe(status CompareStatus) string {
	switch status {
	case Behind:
		return "behind"
	case Diverged:
		return "diverged from"
	}
	return fmt.Sprintf("compared as %q with", status)
}

// progressingDone is the reason of a Deployment's Progressing condition once its new ReplicaSet is
// available.
const progressingDone = "NewReplicaSetAvailable"

// rolloutEnd is when the auth service's rollout ended: once its controller has observed its
// generation, its Progressing condition is True with reason NewReplicaSetAvailable, and no pod of
// another ReplicaSet is listed but one whose containers have ended, it ended at that condition's
// lastUpdateTime, which moves at the rollout's end while its lastTransitionTime stays put, plus the
// longest termination grace period of its templates, within which the last old pod stopped.
func rolloutEnd(auth authService) (time.Time, error) {
	d := auth.deployment
	if d.ObservedGeneration < d.Generation {
		return time.Time{}, &Refusal{Rule: RuleAuthRolloutNotEnded,
			message: fmt.Sprintf("the auth service's rollout has not ended: its Deployment is at generation %d and its controller has observed generation %d",
				d.Generation, d.ObservedGeneration)}
	}
	if d.Progressing.Status != "True" || d.Progressing.Reason != progressingDone {
		return time.Time{}, &Refusal{Rule: RuleAuthRolloutNotEnded,
			message: fmt.Sprintf("the auth service's rollout has not ended: its Deployment's Progressing condition is %q with reason %q, not \"True\" with reason %q",
				d.Progressing.Status, d.Progressing.Reason, progressingDone)}
	}
	if d.Progressing.LastUpdateTime.IsZero() {
		return time.Time{}, &Refusal{Rule: RuleAuthRolloutEndUnknown,
			message: "the auth service's Deployment's Progressing condition names no lastUpdateTime, so the end of its rollout is not known"}
	}
	current, grace := "", d.GracePeriod
	for _, rs := range auth.replicaSets {
		if rs.Controller != (Owner{Kind: "Deployment", Name: auth.name}) {
			continue
		}
		if rs.Revision == d.Revision {
			current = rs.Name
		}
		grace = max(grace, rs.GracePeriod)
	}
	if current == "" {
		return time.Time{}, &Refusal{Rule: RuleAuthRolloutEndUnknown,
			message: fmt.Sprintf("the auth service's Deployment is at revision %q and no ReplicaSet of it is", d.Revision)}
	}
	for _, pod := range auth.pods {
		if pod.Phase == "Succeeded" || pod.Phase == "Failed" {
			continue
		}
		if pod.Controller != (Owner{Kind: "ReplicaSet", Name: current}) {
			return time.Time{}, &Refusal{Rule: RuleAuthRolloutNotEnded, Pods: []string{pod.Name}, Object: pod.Controller.Name,
				message: fmt.Sprintf("the auth service's rollout has not ended: the pod %s of %s %s, not of its current ReplicaSet %s, is still listed",
					pod.Name, pod.Controller.Kind, pod.Controller.Name, current)}
		}
	}
	return d.Progressing.LastUpdateTime.Add(grace), nil
}
