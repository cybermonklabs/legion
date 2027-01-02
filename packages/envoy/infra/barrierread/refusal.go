package barrierread

import (
	"fmt"
	"strings"
)

// Rule is the kind of a read's refusal: a stable value a caller compares, where the refusal's
// message is for the operator to read and may change.
type Rule string

const (
	RuleUnreadable Rule = "unreadable"

	RuleNoClusteredHub         Rule = "no-clustered-hub"
	RuleAuthConfInvalid        Rule = "auth-conf-invalid"
	RuleAuthConfNoUser         Rule = "auth-conf-no-user"
	RuleAuthConfBelowLevel     Rule = "auth-conf-below-level"
	RuleUserAdmitsRequiredDeny Rule = "user-admits-required-deny-subject"
	RuleUserAdmitsRoleLeaseKey Rule = "user-admits-role-lease-key"
	RuleNoCallout              Rule = "no-callout"

	RuleNoLevelRecord    Rule = "no-level-record"
	RuleNoServer         Rule = "no-server"
	RuleOtherHub         Rule = "other-hub"
	RuleHubChanged       Rule = "hub-changed"
	RuleServerSilent     Rule = "server-silent"
	RuleServerUndeclared Rule = "server-undeclared"
	RuleNoLoginLevels    Rule = "no-login-levels"
	RuleServerBelowLevel Rule = "server-below-level"
	RuleOldClient        Rule = "old-client"

	RuleBucketsOutsideHold Rule = "buckets-outside-hold"
	RuleBucketsClientLeft  Rule = "buckets-client-left"

	RuleStatefulSetNotCurrent     Rule = "statefulset-not-current"
	RuleRevisionWithoutDenyRender Rule = "update-revision-without-deny-render"
	RuleHubPodNotRunning          Rule = "hub-pod-not-running"
	RuleHubPodOfOtherRevision     Rule = "hub-pod-of-other-revision"
	RuleCalloutNotInConfigMap     Rule = "callout-not-in-configmap"
	RuleNoReadableHubPod          Rule = "no-readable-hub-pod"
	RuleFewerHubPods              Rule = "fewer-hub-pods-than-declared"

	RuleNoExpectedRender         Rule = "no-expected-render"
	RuleExpectedRenderInvalid    Rule = "expected-render-invalid"
	RuleExpectedRenderNoCallout  Rule = "expected-render-no-callout"
	RuleExpectedRenderNoUser     Rule = "expected-render-no-user"
	RuleExpectedRenderBelowLevel Rule = "expected-render-below-level"
	RuleNoRenderRelease          Rule = "no-render-release"
	RuleUnstampedRenderRelease   Rule = "unstamped-render-release"
	RuleNoReleaseVersion         Rule = "no-release-version"
	RuleRenderTagNotFullCommit   Rule = "render-tag-not-full-commit"
	RuleNoRenderFloor            Rule = "no-render-floor"
	RuleFloorNotFullCommit       Rule = "floor-not-full-commit"
	RuleFloorOffMain             Rule = "floor-off-main"
	RuleRenderReleaseBeforeFloor Rule = "render-release-before-floor"
)

// Remedy is the action a refusal names, which the read never runs.
type Remedy string

// RemedyRestartHubPods is a rollout restart of the hub's pods, the remedy of a hub pod of another
// revision than the update revision, since the restart makes each pod again from the update
// revision's template.
const RemedyRestartHubPods Remedy = "rollout-restart-hub-pods"

// AdmittingUser is a static user a read refuses: its name, its account, "" for the authorization
// block, and each subject its publish rules admit.
type AdmittingUser struct {
	Name, Account string
	Subjects      []string
}

// Refusal is a read's refusal: the rule it applies and what it names. Error is the message the
// command prints. Users are the static users it refuses, Pods the hub pods it names, Servers the hub's
// servers and Clients the clients that a login service below the needed level may have signed in, or
// the buckets clients that can still publish in the caller's hold.
// Object is the one other object it names: the ConfigMap that holds the hub's auth.conf, its
// StatefulSet, a revision of the StatefulSet, a deny or a rule that no level's record holds, a rule
// that a census outside a hold cannot prove, a release tag or version, or the expected render's file.
// Commits are the commits it names: the floor, a release tag's commit. Compared is GitHub's comparison
// it refuses. Err is the error of the read it could not make.
type Refusal struct {
	Rule     Rule
	Users    []AdmittingUser
	Pods     []string
	Servers  []string
	Clients  []OldClient
	Object   string
	Commits  []string
	Compared CompareStatus
	Remedy   Remedy
	Err      error
	message  string
}

func (r *Refusal) Error() string {
	return r.message
}

func (r *Refusal) Unwrap() error {
	return r.Err
}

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
