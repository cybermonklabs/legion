package barrierread

import (
	"fmt"
	"strings"
)

// Rule is the kind of a read's refusal: a stable value a caller compares, where the refusal's
// message is for the operator to read and may change.
type Rule string

// The rules of the two reads' refusals. The fields of a Refusal each fills are those its message
// names.
const (
	// A read it cannot make, of the cluster, the registry, GitHub or the expected render's file:
	// the object it read, and the read's error.
	RuleUnreadable Rule = "unreadable"

	// The hub and its static users.
	RuleNoClusteredHub         Rule = "no-clustered-hub"
	RuleAuthConfInvalid        Rule = "auth-conf-invalid"
	RuleAuthConfNoUser         Rule = "auth-conf-no-user"
	RuleUserAdmitsRequiredDeny Rule = "user-admits-required-deny-subject"
	RuleUserAdmitsRoleLeaseKey Rule = "user-admits-role-lease-key"
	RuleNoCallout              Rule = "no-callout"

	// The auth service and the floor rule.
	RuleAuthDeploymentNotNamespaced Rule = "auth-deployment-not-namespace-name"
	RuleNoAuthFloor                 Rule = "no-auth-floor"
	RuleFloorNotFullCommit          Rule = "floor-not-full-commit"
	RuleFloorOffMain                Rule = "floor-off-main"
	RuleAuthRolloutNotEnded         Rule = "auth-rollout-not-ended"
	RuleAuthRolloutEndUnknown       Rule = "auth-rollout-end-unknown"
	RuleNoRunningAuthPod            Rule = "no-running-auth-pod"
	RuleAuthPodsDisagree            Rule = "auth-pods-disagree"
	RuleAuthPodNamesNoImage         Rule = "auth-pod-names-no-image"
	RuleImageNotDigestPinned        Rule = "image-not-digest-pinned"
	RuleImageNamesNoRevision        Rule = "image-names-no-revision"
	RuleRevisionNotFullCommit       Rule = "revision-not-full-commit"
	RuleImagePlatformsDisagree      Rule = "image-platforms-disagree"
	RuleAuthBeforeFloor             Rule = "auth-before-floor"

	// The hub's pods.
	RuleStatefulSetNotCurrent          Rule = "statefulset-not-current"
	RuleRevisionWithoutDenyRender      Rule = "update-revision-without-deny-render"
	RuleHubPodNotRunning               Rule = "hub-pod-not-running"
	RuleHubPodOfOtherRevision          Rule = "hub-pod-of-other-revision"
	RuleHubPodStartedBeforeAuthRollout Rule = "hub-pod-started-before-auth-rollout-end"
	RuleNoReadableHubPod               Rule = "no-readable-hub-pod"
	RuleFewerHubPods                   Rule = "fewer-hub-pods-than-declared"

	// The step's expected render and its render release.
	RuleNoExpectedRender         Rule = "no-expected-render"
	RuleExpectedRenderInvalid    Rule = "expected-render-invalid"
	RuleExpectedRenderNoCallout  Rule = "expected-render-no-callout"
	RuleExpectedRenderNoUser     Rule = "expected-render-no-user"
	RuleNoRenderRelease          Rule = "no-render-release"
	RuleUnstampedRenderRelease   Rule = "unstamped-render-release"
	RuleNoReleaseVersion         Rule = "no-release-version"
	RuleRenderTagNotFullCommit   Rule = "render-tag-not-full-commit"
	RuleRenderReleaseBeforeFloor Rule = "render-release-before-floor"
)

// Remedy is the action a refusal names, which the read never runs.
type Remedy string

// RemedyRestartHubPods is a rollout restart of the hub's pods, once the auth service's rollout
// has ended: the remedy of a hub pod of another revision than the update revision, and of one
// that started before that rollout ended, since the restart makes each pod again from the update
// revision's template after it.
const RemedyRestartHubPods Remedy = "rollout-restart-hub-pods"

// AdmittingUser is a static user a read refuses: its name, its account, "" for the authorization
// block, and each subject its publish rules admit.
type AdmittingUser struct {
	Name, Account string
	Subjects      []string
}

// Refusal is a read's refusal: the rule it applies and what it names. Error is the message the
// command prints.
type Refusal struct {
	Rule Rule
	// Users are the static users it refuses.
	Users []AdmittingUser
	// Pods are the hub or auth pods it names.
	Pods []string
	// Object is the one other object it names: the hub's ConfigMap or StatefulSet, a revision of
	// the StatefulSet, the auth Deployment, as <namespace>/<name>, or a ReplicaSet of it, an image,
	// a release tag or version, or the expected render's file.
	Object string
	// Commits are the commits it names: the floor, a revision, a release tag's commit.
	Commits []string
	// Compared is GitHub's comparison it refuses.
	Compared CompareStatus
	Remedy   Remedy
	// Err is the error of the read it could not make.
	Err     error
	message string
}

func (r *Refusal) Error() string {
	return r.message
}

func (r *Refusal) Unwrap() error {
	return r.Err
}

// describeUsers names each of users and the subjects it admits, as a refusal prints them.
func describeUsers(users []AdmittingUser) string {
	described := make([]string, len(users))
	for i, u := range users {
		name := fmt.Sprintf("user %q", u.Name)
		if u.Account != "" {
			name += fmt.Sprintf(" of account %q", u.Account)
		}
		described[i] = name + " admits " + strings.Join(u.Subjects, ", ")
	}
	return strings.Join(described, "; ")
}
