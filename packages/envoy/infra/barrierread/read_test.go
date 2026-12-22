package barrierread

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

// Each read's pass returns a result of PrerequisitesOnly authority, nothing that claims effective
// protection, and each refusal returns the zero result with its error.
func TestTheReadsReturnPrerequisitesOnly(t *testing.T) {
	for _, name := range sortedRows(both) {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			result, err := both[name](s)
			requirePassed(t, result, err)

			s.rel.compares[floor+"..."+authRevision] = Behind
			result, err = both[name](s)
			requireRefused(t, result, err, Refusal{Rule: RuleAuthBeforeFloor, Commits: []string{authRevision}, Compared: Behind})
		})
	}
}

// The barrier read passes on a stack whose pods rolled onto the render its ConfigMap holds: the
// release render, a step's render after its roll, and the held render after its roll. The release
// render and the held render, whose explicit permissions writers take HeldAPI's denies, each
// refuse while the update revision's template still carries the render before it, since no pod
// has rolled onto its denies; the refusal names no remedy, since a rollout restart keeps that
// template's annotation and only an apply of the hub's render writes it. A step's render keeps
// the release render's deny digest and rolls the pods through the callout annotation, which the
// read does not read, so the read passes on it before that roll too.
func TestTheReadPassesOnADeniedStack(t *testing.T) {
	for _, row := range []struct {
		name            string
		render, earlier func(*testing.T) string
		// denies is whether render holds denies earlier does not, so the read refuses until the pods
		// roll onto it.
		denies bool
	}{
		{"release-render", func(t *testing.T) string { return releaseRender(t) }, mainRender, true},
		{"step-render", func(t *testing.T) string { return stepRender(t) }, func(t *testing.T) string { return releaseRender(t) }, false},
		{"held-render", heldRender, func(t *testing.T) string { return stepRender(t) }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newStack(t, row.render(t), row.earlier(t))
			result, err := s.read()
			requirePassed(t, result, err)

			unrolled := newRolledStack(t, row.render(t), row.earlier(t), row.earlier(t))
			result, err = unrolled.read()
			if !row.denies {
				requirePassed(t, result, err)
				return
			}
			requireRefused(t, result, err, Refusal{Rule: RuleRevisionWithoutDenyRender, Object: updateRev})
		})
	}
}

// The barrier read refuses while the auth service's rollout has not ended, on each render a hub
// can hold: its controller has not observed the Deployment's generation, or its Progressing
// condition is not NewReplicaSetAvailable.
func TestTheBarrierReadRefusesBeforeTheAuthRolloutEnds(t *testing.T) {
	renders := map[string]func(*testing.T) *stack{
		"release-render": releaseStack,
		"step-render":    func(t *testing.T) *stack { return newStack(t, stepRender(t), releaseRender(t)) },
		"held-render":    func(t *testing.T) *stack { return newStack(t, heldRender(t), stepRender(t)) },
	}
	unended := map[string]func(*stack){
		"unobserved-generation": func(s *stack) { set(s.object("deployment", "example-auth"), 8.0, "metadata", "generation") },
		"replica-set-updated": func(s *stack) {
			set(s.object("deployment", "example-auth"), "ReplicaSetUpdated", "status", "conditions", 0, "reason")
		},
	}
	for _, render := range sortedRows(renders) {
		t.Run(render, func(t *testing.T) {
			for _, fault := range sortedRows(unended) {
				t.Run(fault, func(t *testing.T) {
					s := renders[render](t)
					unended[fault](s)
					result, err := s.read()
					requireRefused(t, result, err, Refusal{Rule: RuleAuthRolloutNotEnded})
				})
			}
		})
	}
}

// A rendered static user whose publish admits a barrier subject is refused, naming the user and
// the subjects it admits.
func TestTheReadRefusesAStaticUserThatCanPublishABarrier(t *testing.T) {
	writer := core.User{Name: "example-writer", NKey: operatorKey, HasSeed: true, Kind: core.KindPermissions,
		Publish: &core.Rules{Allow: []string{"notifications.>"}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}}
	s := newStack(t, releaseRender(t, writer), mainRender(t))
	result, err := s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: hubConfigMap,
		Users: []AdmittingUser{{Name: "example-writer", Subjects: []string{holdBarrier, mailboxBarrier}}}})
}

// handWritten is an auth.conf written by hand, as nats-server reads it, with no callout: one user
// whose publish permission is the text given.
func handWritten(publish string) string {
	return "authorization {\n  users = [\n    # example-hand\n    { nkey: " + handKey + ", permissions: { publish: " + publish +
		", subscribe: \"_INBOX.>\" } }\n  ]\n}\n"
}

// A user written by hand whose allow list overlaps none of the four subjects passes, with no
// deny: the read judges the text nats-server reads, in each form it takes.
func TestAHandWrittenUserWhoseAllowOverlapsNonePasses(t *testing.T) {
	for name, publish := range map[string]string{
		"subject": `"notifications.github.>"`,
		"list":    `["notifications.ci.>", "_INBOX.>"]`,
		"map":     `{ allow: "notifications.github.>" }`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newStack(t, handWritten(publish), mainRender(t))
			result, err := s.read()
			requirePassed(t, result, err)
		})
	}
}

// Under --role-lease-keys the barrier read also holds every rendered static user, hand-written
// ones included, to the three role-lease keys, by condition 1's rule. Each fault row's only fault
// is one user that admits exactly one key: a user written by hand for each key, the three in the
// three forms nats-server reads (list, map, string), and one core renders for two of them. With
// the flag it is refused, naming the key and the user; without it the read passes and its result
// names no coverage. A stack where every user refuses the keys passes with the flag, its result
// naming that it covered them.
func TestTheBarrierReadCoversTheRoleLeaseKeysUnderItsFlag(t *testing.T) {
	keyUser := func(allow string) core.User {
		return core.User{Name: "example-lease-writer", NKey: operatorKey, HasSeed: true, Kind: core.KindPermissions,
			Publish: &core.Rules{Allow: []string{allow}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}}
	}
	keys := roleLeaseKeys()
	for _, row := range []struct {
		name, authConf, user, key string
	}{
		{"dropped-rebuilt", releaseRender(t, keyUser("$KV.envoy_role_leases.dropped.>")), "example-lease-writer", keys[0]},
		{"dropped-rebuilt-hand-written", handWritten(`["notifications.github.>", "$KV.envoy_role_leases.dropped.>"]`), "example-hand", keys[0]},
		{"hold-barrier", releaseRender(t, keyUser("$KV.envoy_role_leases.hold.*")), "example-lease-writer", keys[1]},
		{"hold-barrier-hand-written", handWritten(`{ allow: "$KV.envoy_role_leases.hold.*" }`), "example-hand", keys[1]},
		{"accounts-moved", handWritten(`"$KV.envoy_role_leases.accounts.>"`), "example-hand", keys[2]},
		{"every-user-refuses", releaseRender(t, operator(append(requiredSubjects(), keys...)...)), "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Run("with-flag", func(t *testing.T) {
				s := newStack(t, row.authConf, mainRender(t))
				s.in.RoleLeaseKeys = true
				result, err := s.read()
				if row.key == "" {
					requirePassedCovering(t, result, err)
					return
				}
				requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRoleLeaseKey, Object: hubConfigMap,
					Users: []AdmittingUser{{Name: row.user, Subjects: []string{row.key}}}})
			})
			t.Run("without-flag", func(t *testing.T) {
				s := newStack(t, row.authConf, mainRender(t))
				result, err := s.read()
				requirePassed(t, result, err)
			})
		})
	}
}

// A user written by hand whose allow overlaps a protected subject without a deny that covers it is
// refused, naming the user and the subject: a barrier; a flow-control form, whose overlapping allow
// denies only the barriers; and one consumer's flow-control subject, which lies under the first
// form without covering it.
func TestAHandWrittenUserWhoseRulesOverlapADeniedSubjectFails(t *testing.T) {
	for _, row := range []struct {
		name, publish string
		admitted      []string
	}{
		{"barrier", `"notifications.envoy.>"`, []string{holdBarrier, mailboxBarrier}},
		{"flow-control-form", `{ allow: "$JS.FC.>", deny: ["` + holdBarrier + `", "` + mailboxBarrier + `"] }`, []string{firstForm, secondForm}},
		{"one-consumer", `"$JS.FC.KV_envoy_context_records.example-consumer.>"`, []string{firstForm}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newStack(t, handWritten(row.publish), mainRender(t))
			result, err := s.read()
			requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: hubConfigMap,
				Users: []AdmittingUser{{Name: "example-hand", Subjects: row.admitted}}})
		})
	}
}

// A supported custom allow of everything passes with an explicit deny of each of the four
// subjects, and is refused, naming the user and the subject, with any one deny left out, or with a
// deny that covers only part of a form. The users are core's render, which refuses none of them.
func TestABroadCustomAllowPassesOnlyWithCompleteDenies(t *testing.T) {
	t.Run("all-four-denies", func(t *testing.T) {
		s := newStack(t, releaseRender(t, operator(requiredSubjects()...)), mainRender(t))
		result, err := s.read()
		requirePassed(t, result, err)
	})
	for _, name := range sortedRows(missingRows) {
		t.Run(name, func(t *testing.T) {
			s := newStack(t, releaseRender(t, operator(without(missingRows[name])...)), mainRender(t))
			result, err := s.read()
			requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: hubConfigMap,
				Users: []AdmittingUser{{Name: "example-operator", Subjects: []string{missingRows[name]}}}})
		})
	}
	t.Run("partial-first-form-deny", func(t *testing.T) {
		deny := append(without(firstForm), "$JS.FC.KV_envoy_context_records.*")
		s := newStack(t, releaseRender(t, operator(deny...)), mainRender(t))
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: hubConfigMap,
			Users: []AdmittingUser{{Name: "example-operator", Subjects: []string{firstForm}}}})
	})
}

// The barrier read refuses while the auth service runs a release before the floor's commit, which
// holds the deny in the grants it answers.
func TestTheReadRefusesAReleaseBeforeTheDeny(t *testing.T) {
	s := releaseStack(t)
	s.imageOf(firstAuthPod, olderImage)
	s.imageOf(secondAuthPod, olderImage)
	result, err := s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleAuthBeforeFloor, Commits: []string{olderRevision}, Compared: Behind})
}

// One auth pod that still runs the older image, listed first, is refused by its revision.
func TestTheReadRefusesAnAuthPodOfAnOlderImage(t *testing.T) {
	s := releaseStack(t)
	s.imageOf(firstAuthPod, olderImage)
	result, err := s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleAuthPodsDisagree, Pods: []string{firstAuthPod, secondAuthPod},
		Commits: []string{olderRevision, authRevision}})
}

// The update revision's template must carry the deny digest of the render the ConfigMap holds,
// every hub pod must run the update revision, and the StatefulSet's status must be current. Each
// row fails one alone. A pod of another revision names a rollout restart of the hub's pods as its
// remedy; a template without the digest names none, since a restart keeps that template's
// annotation. A grant-only change leaves the digest as it was, so a stack whose pods rolled before
// it passes: that proves only the barrier prerequisites, never that a server took the change.
func TestTheBarrierReadRefusesAPodWithoutTheDenyRender(t *testing.T) {
	t.Run("older-revision", func(t *testing.T) {
		s := releaseStack(t)
		set(s.object("pod", "example-nats-1"), olderRev, "metadata", "labels", "controller-revision-hash")
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleHubPodOfOtherRevision, Pods: []string{"example-nats-1"}, Object: olderRev,
			Remedy: RemedyRestartHubPods})
	})
	t.Run("missing-annotation", func(t *testing.T) {
		s := releaseStack(t)
		set(s.object("controllerrevision", updateRev), nil, "data", "spec", "template", "metadata", "annotations", core.DenyRenderAnnotation)
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleRevisionWithoutDenyRender, Object: updateRev})
	})
	t.Run("earlier-annotation", func(t *testing.T) {
		s := newRolledStack(t, releaseRender(t), mainRender(t), mainRender(t))
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleRevisionWithoutDenyRender, Object: updateRev})
	})
	t.Run("lagging-generation", func(t *testing.T) {
		s := releaseStack(t)
		sts := s.object("statefulset", "example-nats")
		set(sts, 3.0, "metadata", "generation")
		set(sts, olderRev, "status", "updateRevision")
		for _, pod := range []string{"example-nats-0", "example-nats-1", "example-nats-2"} {
			set(s.object("pod", pod), olderRev, "metadata", "labels", "controller-revision-hash")
		}
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleStatefulSetNotCurrent, Object: hubStatefulSet})
	})
	t.Run("grant-only", func(t *testing.T) {
		listener := hubUsers(t)[0]
		grant := *listener.Publish
		grant.Allow = append(grant.Allow, "notifications.example.>")
		a := hubAuthorization(t)
		a.Users[0].Publish = &grant
		s := newRolledStack(t, render(t, a), releaseRender(t), mainRender(t))
		result, err := s.read()
		requirePassed(t, result, err)
	})
}

// On a stack with a callout, every hub pod must have started after the auth service's rollout
// ended: its Progressing condition's lastUpdateTime, which moves at the rollout's end while
// lastTransitionTime stays put, plus the old pod template's grace period, while no pod of an
// older ReplicaSet is listed.
func TestTheReadRefusesAPodThatStartedBeforeTheAuthRollout(t *testing.T) {
	t.Run("inside-the-grace", func(t *testing.T) {
		s := releaseStack(t)
		set(s.object("pod", "example-nats-2"), "2026-11-02T10:01:00Z", "status", "startTime")
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleHubPodStartedBeforeAuthRollout, Pods: []string{"example-nats-2"}, Remedy: RemedyRestartHubPods})
	})
	t.Run("a-terminating-old-pod", func(t *testing.T) {
		s := releaseStack(t)
		old := s.copyOf("pod", firstAuthPod, olderRS+"-t7v9w")
		set(old, olderRS, "metadata", "ownerReferences", 0, "name")
		set(old, "2026-11-02T10:00:00Z", "metadata", "deletionTimestamp")
		set(old, olderImage, "status", "containerStatuses", 0, "imageID")
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleAuthRolloutNotEnded, Pods: []string{olderRS + "-t7v9w"}, Object: olderRS})
	})
	t.Run("a-months-old-transition", func(t *testing.T) {
		s := releaseStack(t)
		set(s.object("pod", "example-nats-0"), "2026-10-01T00:00:00Z", "status", "startTime")
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleHubPodStartedBeforeAuthRollout, Pods: []string{"example-nats-0"}, Remedy: RemedyRestartHubPods})
	})
}

// A hub pod that is not running runs no revision, so the barrier read refuses it, naming the pod
// and no remedy, since no restart is sure to make it run: each phase Kubernetes gives a pod but
// Running, on one pod of a stack that passes otherwise.
func TestTheBarrierReadRefusesAPodThatIsNotRunning(t *testing.T) {
	for _, phase := range []string{"Pending", "Succeeded", "Failed", "Unknown"} {
		t.Run(phase, func(t *testing.T) {
			s := releaseStack(t)
			set(s.object("pod", "example-nats-1"), phase, "status", "phase")
			result, err := s.read()
			requireRefused(t, result, err, Refusal{Rule: RuleHubPodNotRunning, Pods: []string{"example-nats-1"}})
		})
	}
}

// A hub that runs fewer pods than its StatefulSet declares is refused, naming the pod it lacks.
func TestTheReadRefusesFewerPodsThanDeclared(t *testing.T) {
	s := releaseStack(t)
	s.remove("pod", "example-nats-2")
	result, err := s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleFewerHubPods, Object: hubStatefulSet, Pods: []string{"example-nats-2"}})
}

// A hub none of whose pods can be read is refused.
func TestTheReadRefusesAHubWithNoReadablePod(t *testing.T) {
	s := releaseStack(t)
	for _, pod := range []string{"example-nats-0", "example-nats-1", "example-nats-2"} {
		s.remove("pod", pod)
	}
	result, err := s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleNoReadableHubPod, Object: hubStatefulSet})
}

// The barrier read refuses, naming it, each read it cannot make: of the hub, a pod, the
// rollout's end and the release.
func TestTheReadRefusesWhenAReadFails(t *testing.T) {
	cluster := map[string]struct {
		read string
		want Refusal
	}{
		"configmap":          {"configmap example-nats-config", Refusal{Object: hubConfigMap}},
		"statefulset":        {"statefulset example-nats", Refusal{Object: hubStatefulSet}},
		"controllerrevision": {"controllerrevision " + updateRev, Refusal{Object: updateRev}},
		"pod":                {"pod example-nats-1", Refusal{Pods: []string{"example-nats-1"}}},
		"deployment":         {"deployment example-auth", Refusal{Object: authDeployment}},
		"replicasets":        {"replicaset --selector", Refusal{Object: authDeployment}},
		"auth-pods":          {"pod --selector", Refusal{Object: authDeployment}},
	}
	for _, name := range sortedRows(cluster) {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			s.cluster.failing[cluster[name].read] = errRead
			result, err := s.read()
			want := cluster[name].want
			want.Rule, want.Err = RuleUnreadable, errRead
			requireRefused(t, result, err, want)
		})
	}
	t.Run("registry", func(t *testing.T) {
		s := releaseStack(t)
		s.rel.failing["registry "+authImage] = errRead
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleUnreadable, Pods: []string{firstAuthPod}, Object: authImage, Err: errRead})
	})
	t.Run("compare", func(t *testing.T) {
		s := releaseStack(t)
		s.rel.failing["compare "+floor+"..."+authRevision] = errRead
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleUnreadable, Commits: []string{authRevision}, Err: errRead})
	})
}

// noCalloutStack is a stack whose hub has no auth service, and no auth Deployment to read.
func noCalloutStack(t *testing.T, users ...core.User) *stack {
	t.Helper()
	s := newStack(t, noCalloutRender(t, users...), mainRender(t))
	s.remove("deployment", "example-auth")
	return s
}

// On a stack with no callout the barrier read reads the static users and the hub's pods: it
// passes them, and refuses a user that admits a barrier and a pod of another revision.
func TestTheReadOnAStackWithNoCalloutReadsUsersAndPods(t *testing.T) {
	s := noCalloutStack(t)
	result, err := s.read()
	requirePassed(t, result, err)

	s = noCalloutStack(t, operator(without(holdBarrier)...))
	result, err = s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: hubConfigMap,
		Users: []AdmittingUser{{Name: "example-operator", Subjects: []string{holdBarrier}}}})

	s = noCalloutStack(t)
	set(s.object("pod", "example-nats-0"), olderRev, "metadata", "labels", "controller-revision-hash")
	result, err = s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleHubPodOfOtherRevision, Pods: []string{"example-nats-0"}, Object: olderRev,
		Remedy: RemedyRestartHubPods})
}

// With no callout, no callout connection exists, so condition 2 and the floor rule do not apply:
// an auth service behind the floor, an unreadable registry, and hub pods that started long before
// any rollout leave the pass to the static users and the pods.
func TestTheBarrierReadSkipsTheFloorWithNoCallout(t *testing.T) {
	s := newStack(t, noCalloutRender(t), mainRender(t))
	s.imageOf(firstAuthPod, olderImage)
	s.rel.failing["registry "+authImage] = errRead
	s.in.AuthFloor = ""
	set(s.object("pod", "example-nats-0"), "2025-01-01T00:00:00Z", "status", "startTime")
	result, err := s.read()
	requirePassed(t, result, err)
}

// nats-server reads an authorization block's callout under either of two names, auth_callout and
// auth_hook, so each read takes an auth_hook block for the callout: the barrier read holds the
// auth service to the floor on a hub that names one, and the step's read passes such a hub and
// such an expected render.
func TestTheReadReadsAnAuthHookAsTheCallout(t *testing.T) {
	hooked := func(t *testing.T, text string) string {
		t.Helper()
		require.Equal(t, 1, strings.Count(text, "auth_callout"), "the render names its callout once")
		return strings.Replace(text, "auth_callout", "auth_hook", 1)
	}
	t.Run("barrier-read-floor", func(t *testing.T) {
		s := newStack(t, hooked(t, releaseRender(t)), mainRender(t))
		s.imageOf(firstAuthPod, olderImage)
		s.imageOf(secondAuthPod, olderImage)
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleAuthBeforeFloor, Commits: []string{olderRevision}, Compared: Behind})
	})
	t.Run("step-read-hub", func(t *testing.T) {
		s := newStack(t, hooked(t, releaseRender(t)), mainRender(t))
		result, err := s.stepRead()
		requirePassed(t, result, err)
	})
	t.Run("step-read-expected-render", func(t *testing.T) {
		s := releaseStack(t)
		require.NoError(t, os.WriteFile(s.in.ExpectedRender, []byte(hooked(t, stepRender(t))), 0o600))
		result, err := s.stepRead()
		requirePassed(t, result, err)
	})
}

// Every hub's render declares a user, so the barrier read refuses an auth.conf from which it reads
// none, though no user there admits a subject: an empty file, an authorization block whose users
// list is empty, one that holds a callout alone, and an account with no users.
func TestTheReadRefusesAnAuthConfWithNoUser(t *testing.T) {
	for _, row := range []struct{ name, authConf string }{
		{"empty", ""},
		{"empty-users-list", "authorization {\n  users = []\n}\n"},
		{"callout-alone", calloutOnly},
		{"account-without-users", "accounts {\n  CLIENTS {\n    jetstream: enabled\n  }\n}\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newStack(t, row.authConf, mainRender(t))
			result, err := s.read()
			requireRefused(t, result, err, Refusal{Rule: RuleAuthConfNoUser, Object: hubConfigMap})
		})
	}
}

// The step's read refuses while the auth service runs a release behind the floor: an older Cipher
// ignores the step tag.
func TestTheStepReadRefusesAnOlderAuthRelease(t *testing.T) {
	s := releaseStack(t)
	s.imageOf(firstAuthPod, olderImage)
	s.imageOf(secondAuthPod, olderImage)
	result, err := s.stepRead()
	requireRefused(t, result, err, Refusal{Rule: RuleAuthBeforeFloor, Commits: []string{olderRevision}, Compared: Behind})
}

// The step's read refuses a release it cannot read, in the registry or on GitHub.
func TestTheStepReadRefusesAnUnreadableRelease(t *testing.T) {
	t.Run("registry", func(t *testing.T) {
		s := releaseStack(t)
		s.rel.failing["registry "+authImage] = errRead
		result, err := s.stepRead()
		requireRefused(t, result, err, Refusal{Rule: RuleUnreadable, Pods: []string{firstAuthPod}, Object: authImage, Err: errRead})
	})
	t.Run("compare", func(t *testing.T) {
		s := releaseStack(t)
		s.rel.failing["compare "+floor+"..."+renderCommit] = errRead
		result, err := s.stepRead()
		requireRefused(t, result, err, Refusal{Rule: RuleUnreadable, Object: renderTag, Commits: []string{renderCommit}, Err: errRead})
	})
}

// A layout step places every client the callout admits, so the step's read refuses a stack with no
// callout.
func TestTheStepReadRefusesAStackWithNoCallout(t *testing.T) {
	s := releaseStack(t)
	s.setAuthConf(noCalloutRender(t))
	result, err := s.stepRead()
	requireRefused(t, result, err, Refusal{Rule: RuleNoCallout, Object: hubConfigMap})
}

// The step's read passes when the auth service and the render release run the floor's commit
// itself.
func TestTheStepReadPassesOnThisRelease(t *testing.T) {
	s := releaseStack(t)
	s.rel.compares[floor+"..."+authRevision] = Identical
	s.rel.compares[floor+"..."+renderCommit] = Identical
	result, err := s.stepRead()
	requirePassed(t, result, err)
}

// Both reads pass an auth service that runs a release after the floor's commit.
func TestTheReadsPassALaterRelease(t *testing.T) {
	for _, name := range sortedRows(both) {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			s.imageOf(firstAuthPod, laterImage)
			s.imageOf(secondAuthPod, laterImage)
			result, err := both[name](s)
			requirePassed(t, result, err)
		})
	}
}

// Both reads refuse a running pod of an older ReplicaSet of the auth Deployment.
func TestTheReadsRefuseAnOldReplicaSetsPod(t *testing.T) {
	for _, name := range sortedRows(both) {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			old := s.copyOf("pod", secondAuthPod, olderRS+"-t7v9w")
			set(old, olderRS, "metadata", "ownerReferences", 0, "name")
			result, err := both[name](s)
			requireRefused(t, result, err, Refusal{Rule: RuleAuthRolloutNotEnded, Pods: []string{olderRS + "-t7v9w"}, Object: olderRS})
		})
	}
}

// authOf is what checkFloor reads of the stack's auth service, through the stack's own Source.
func authOf(t *testing.T, s *stack) authService {
	t.Helper()
	auth, err := readAuth(context.Background(), jsonSource{reader: s.cluster}, s.in.AuthDeployment)
	require.NoError(t, err)
	return auth
}

// The floor rule, over fake registry and GitHub answers. In each refused row every other part of
// the rule passes, so the row's cause alone refuses it.
func TestTheFloorRule(t *testing.T) {
	short := floor[:12]
	for _, row := range []struct {
		name string
		edit func(s *stack)
		want *Refusal
	}{
		{"identical", func(s *stack) { s.rel.compares[floor+"..."+authRevision] = Identical }, nil},
		{"ahead", func(*stack) {}, nil},
		{"no-running-auth-pod", func(s *stack) {
			s.remove("pod", firstAuthPod)
			s.remove("pod", secondAuthPod)
		}, &Refusal{Rule: RuleNoRunningAuthPod, Object: authDeployment}},
		{"no-floor", func(s *stack) { s.in.AuthFloor = "" }, &Refusal{Rule: RuleNoAuthFloor}},
		{"main-as-floor", func(s *stack) {
			s.in.AuthFloor = "main"
			s.rel.compares["main...main"] = Identical
			s.rel.compares["main..."+authRevision] = Ahead
		}, &Refusal{Rule: RuleFloorNotFullCommit, Commits: []string{"main"}}},
		{"short-floor", func(s *stack) {
			s.in.AuthFloor = short
			s.rel.compares[short+"...main"] = Ahead
			s.rel.compares[short+"..."+authRevision] = Ahead
		}, &Refusal{Rule: RuleFloorNotFullCommit, Commits: []string{short}}},
		{"tag-as-floor", func(s *stack) {
			s.in.AuthFloor = renderTag
			s.rel.compares[renderTag+"...main"] = Ahead
			s.rel.compares[renderTag+"..."+authRevision] = Ahead
		}, &Refusal{Rule: RuleFloorNotFullCommit, Commits: []string{renderTag}}},
		{"floor-off-main", func(s *stack) { s.rel.compares[floor+"...main"] = Diverged },
			&Refusal{Rule: RuleFloorOffMain, Commits: []string{floor}, Compared: Diverged}},
		{"main-as-revision", func(s *stack) { s.rel.revisions[authImage] = []string{"main", "main"} },
			&Refusal{Rule: RuleRevisionNotFullCommit, Pods: []string{firstAuthPod}, Object: authImage, Commits: []string{"main"}}},
		{"tag-as-revision", func(s *stack) {
			s.rel.revisions[authImage] = []string{renderTag, renderTag}
			s.rel.compares[floor+"..."+renderTag] = Ahead
		}, &Refusal{Rule: RuleRevisionNotFullCommit, Pods: []string{firstAuthPod}, Object: authImage, Commits: []string{renderTag}}},
		{"empty-revision", func(s *stack) { s.rel.revisions[authImage] = []string{"", ""} },
			&Refusal{Rule: RuleImageNamesNoRevision, Pods: []string{firstAuthPod}, Object: authImage}},
		{"missing-revision", func(s *stack) { s.rel.revisions[authImage] = nil },
			&Refusal{Rule: RuleImageNamesNoRevision, Pods: []string{firstAuthPod}, Object: authImage}},
		{"platforms-disagree", func(s *stack) { s.rel.revisions[authImage] = []string{authRevision, olderRevision} },
			&Refusal{Rule: RuleImagePlatformsDisagree, Pods: []string{firstAuthPod}, Object: authImage, Commits: []string{authRevision, olderRevision}}},
		{"behind", func(s *stack) { s.rel.compares[floor+"..."+authRevision] = Behind },
			&Refusal{Rule: RuleAuthBeforeFloor, Commits: []string{authRevision}, Compared: Behind}},
		{"diverged", func(s *stack) { s.rel.compares[floor+"..."+authRevision] = Diverged },
			&Refusal{Rule: RuleAuthBeforeFloor, Commits: []string{authRevision}, Compared: Diverged}},
		{"unreadable-registry", func(s *stack) { s.rel.failing["registry "+authImage] = errRead },
			&Refusal{Rule: RuleUnreadable, Pods: []string{firstAuthPod}, Object: authImage, Err: errRead}},
		{"unreadable-compare", func(s *stack) { s.rel.failing["compare "+floor+"..."+authRevision] = errRead },
			&Refusal{Rule: RuleUnreadable, Commits: []string{authRevision}, Err: errRead}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := releaseStack(t)
			row.edit(s)
			_, err := checkFloor(context.Background(), s.rel, s.in.AuthFloor, authOf(t, s))
			if row.want == nil {
				require.NoError(t, err)
				return
			}
			requireRefusal(t, err, *row.want)
		})
	}
}

// Both reads find the hub by its StatefulSet, and refuse a stack that has none, such as a VM hub's,
// where no layout step and no barrier capture runs.
func TestTheReadsRefuseAStackWithNoClusteredHub(t *testing.T) {
	for _, name := range sortedRows(both) {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			s.remove("statefulset", "example-nats")
			result, err := both[name](s)
			requireRefused(t, result, err, Refusal{Rule: RuleNoClusteredHub, Object: hubStatefulSet})
		})
	}
}

// The image is the one each running auth pod runs, never the Deployment's reference: a Deployment
// that names a later image than its pods run is judged by its pods.
func TestTheReadsResolveTheRunningPodsImage(t *testing.T) {
	for _, name := range sortedRows(both) {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			set(s.object("deployment", "example-auth"), laterImage, "spec", "template", "spec", "containers", 0, "image")
			s.rel.compares[floor+"..."+authRevision] = Behind
			result, err := both[name](s)
			requireRefused(t, result, err, Refusal{Rule: RuleAuthBeforeFloor, Commits: []string{authRevision}, Compared: Behind})
		})
	}
}

// One auth pod behind the floor, listed after one at it, is refused.
func TestTheReadsRefuseOnePodBehindTheFloor(t *testing.T) {
	for _, name := range sortedRows(both) {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			s.imageOf(secondAuthPod, olderImage)
			result, err := both[name](s)
			requireRefused(t, result, err, Refusal{Rule: RuleAuthPodsDisagree, Pods: []string{firstAuthPod, secondAuthPod},
				Commits: []string{authRevision, olderRevision}})
		})
	}
}

// Auth pods that run two revisions are refused, though each is at or after the floor, and so is one
// auth pod whose second container runs an image of another revision than its first, each of whose
// platforms names one revision: the refusal names the pods and both revisions.
func TestTheReadsRefusePodsOfDifferentRevisions(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*stack)
		want Refusal
	}{
		{"two-pods", func(s *stack) { s.imageOf(secondAuthPod, laterImage) },
			Refusal{Rule: RuleAuthPodsDisagree, Pods: []string{firstAuthPod, secondAuthPod}, Commits: []string{authRevision, laterRevision}}},
		{"two-containers", func(s *stack) {
			pod := s.object("pod", firstAuthPod)
			statuses, _ := lookup(pod, "status", "containerStatuses").([]any)
			set(pod, append(statuses, map[string]any{"name": "example-sidecar", "imageID": laterImage}), "status", "containerStatuses")
		}, Refusal{Rule: RuleAuthPodsDisagree, Pods: []string{firstAuthPod}, Commits: []string{authRevision, laterRevision}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, name := range sortedRows(both) {
				t.Run(name, func(t *testing.T) {
					s := releaseStack(t)
					row.edit(s)
					result, err := both[name](s)
					requireRefused(t, result, err, row.want)
				})
			}
		})
	}
}

// The step's read refuses while the auth service's rollout has not ended.
func TestTheStepReadRefusesBeforeTheRolloutEnds(t *testing.T) {
	s := releaseStack(t)
	set(s.object("deployment", "example-auth"), "ReplicaSetUpdated", "status", "conditions", 0, "reason")
	result, err := s.stepRead()
	requireRefused(t, result, err, Refusal{Rule: RuleAuthRolloutNotEnded})
}

// The step's read refuses one auth pod behind the floor, listed after one at it.
func TestTheStepReadRefusesOnePodBehindTheFloor(t *testing.T) {
	s := releaseStack(t)
	s.imageOf(secondAuthPod, olderImage)
	result, err := s.stepRead()
	requireRefused(t, result, err, Refusal{Rule: RuleAuthPodsDisagree, Pods: []string{firstAuthPod, secondAuthPod},
		Commits: []string{authRevision, olderRevision}})
}

// The step's read refuses a pod and a rollout's end it cannot read.
func TestTheStepReadRefusesWhenAReadFails(t *testing.T) {
	for name, read := range map[string]string{"auth-pods": "pod --selector", "deployment": "deployment example-auth"} {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			s.cluster.failing[read] = errRead
			result, err := s.stepRead()
			requireRefused(t, result, err, Refusal{Rule: RuleUnreadable, Object: authDeployment, Err: errRead})
		})
	}
}

// The step's read refuses a render release whose tag is behind or diverged from the floor.
func TestTheStepReadRefusesARenderReleaseBeforeTheFloor(t *testing.T) {
	for _, status := range []CompareStatus{Behind, Diverged} {
		t.Run(string(status), func(t *testing.T) {
			s := releaseStack(t)
			s.rel.compares[floor+"..."+renderCommit] = status
			result, err := s.stepRead()
			requireRefused(t, result, err, Refusal{Rule: RuleRenderReleaseBeforeFloor, Object: renderTag, Commits: []string{renderCommit}, Compared: status})
		})
	}
}

// The step's read refuses no render release, the unstamped build's 0.0.0-dev, and a version no
// tag names.
func TestTheStepReadRefusesAnUnusableRenderRelease(t *testing.T) {
	for _, row := range []struct {
		name, version string
		want          Refusal
	}{
		{"none", "", Refusal{Rule: RuleNoRenderRelease}},
		{"unstamped", "0.0.0-dev", Refusal{Rule: RuleUnstampedRenderRelease, Object: "0.0.0-dev"}},
		{"untagged", "9.9.10", Refusal{Rule: RuleUnreadable, Object: "envoy-infra-v9.9.10"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := releaseStack(t)
			s.rel.tags["envoy-infra-v0.0.0-dev"] = renderCommit
			s.in.RenderRelease = row.version
			result, err := s.stepRead()
			requireRefused(t, result, err, row.want)
		})
	}
}

// calloutOnly is an auth.conf, as nats-server reads it, whose authorization block holds an
// auth_callout and no user.
const calloutOnly = "authorization {\n  auth_callout {\n    issuer: AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G\n    auth_users: [ example-auth ]\n  }\n}\n"

// The step's read checks the render its apply writes, from the file --expected-render names, by
// condition 1: an overlapping custom allow with all four denies passes; each deny left out alone
// is refused naming the user and the subject, as is a CLIENTS user of the step's accounts block
// that lacks one; and no file, one it cannot read, text that does not parse, and text that is no
// step's render, with no auth_callout or no user, are refused, naming the cause.
func TestTheStepReadChecksTheExpectedRender(t *testing.T) {
	expected := func(t *testing.T, s *stack, text string) {
		t.Helper()
		require.NoError(t, os.WriteFile(s.in.ExpectedRender, []byte(text), 0o600))
	}
	t.Run("all-four-denies", func(t *testing.T) {
		s := releaseStack(t)
		expected(t, s, stepRender(t, operator(requiredSubjects()...)))
		result, err := s.stepRead()
		requirePassed(t, result, err)
	})
	for _, name := range sortedRows(missingRows) {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			expected(t, s, stepRender(t, operator(without(missingRows[name])...)))
			result, err := s.stepRead()
			requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: s.in.ExpectedRender,
				Users: []AdmittingUser{{Name: "example-operator", Account: "CLIENTS", Subjects: []string{missingRows[name]}}}})
		})
	}
	t.Run("clients-user-missing-deny", func(t *testing.T) {
		s := releaseStack(t)
		text := stepRender(t)
		require.Contains(t, text, "  CLIENTS {\n    users: [\n      # example-listener\n")
		expected(t, s, strings.Replace(text, `"`+holdBarrier+`", `, "", 1))
		result, err := s.stepRead()
		requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: s.in.ExpectedRender,
			Users: []AdmittingUser{{Name: "example-listener", Account: "CLIENTS", Subjects: []string{holdBarrier}}}})
	})
	t.Run("absent", func(t *testing.T) {
		s := releaseStack(t)
		s.in.ExpectedRender = ""
		result, err := s.stepRead()
		requireRefused(t, result, err, Refusal{Rule: RuleNoExpectedRender})
	})
	t.Run("unreadable", func(t *testing.T) {
		s := releaseStack(t)
		s.in.ExpectedRender = filepath.Join(t.TempDir(), "no-such-auth.conf")
		result, err := s.stepRead()
		requireRefused(t, result, err, Refusal{Rule: RuleUnreadable, Object: s.in.ExpectedRender, Err: fs.ErrNotExist})
	})
	t.Run("unparsable", func(t *testing.T) {
		s := releaseStack(t)
		expected(t, s, "authorization {\n  users: [\n")
		result, err := s.stepRead()
		requireRefused(t, result, err, Refusal{Rule: RuleExpectedRenderInvalid, Object: s.in.ExpectedRender})
	})
	t.Run("no-auth-callout", func(t *testing.T) {
		s := releaseStack(t)
		expected(t, s, noCalloutRender(t))
		result, err := s.stepRead()
		requireRefused(t, result, err, Refusal{Rule: RuleExpectedRenderNoCallout, Object: s.in.ExpectedRender})
	})
	t.Run("no-user", func(t *testing.T) {
		s := releaseStack(t)
		expected(t, s, calloutOnly)
		result, err := s.stepRead()
		requireRefused(t, result, err, Refusal{Rule: RuleExpectedRenderNoUser, Object: s.in.ExpectedRender})
	})
}

// rolloutEndOf is the fixture's rollout end: the Progressing condition's lastUpdateTime plus the
// old template's grace period, which the fixture's hub pods start after.
var rolloutEndOf = time.Date(2026, 11, 2, 10, 1, 30, 0, time.UTC)

// checkFloor returns the end of the auth service's rollout, which the hub's pods must postdate.
func TestTheFloorRuleReadsTheRolloutsEnd(t *testing.T) {
	s := releaseStack(t)
	end, err := checkFloor(context.Background(), s.rel, s.in.AuthFloor, authOf(t, s))
	require.NoError(t, err)
	require.True(t, end.Equal(rolloutEndOf), "%s", end)
}

// A refusal whose remedy is a rollout restart of the hub's pods is one that restart clears. Every
// test of the package that reads a fixture stack runs here, and each of its reads that refuses
// with RemedyRestartHubPods is followed, in a subtest of its row, by what `kubectl rollout restart`
// does to that stack (restarted): the same read of the restarted stack must pass whole.
func TestEveryRestartRemedyClearsItsRefusal(t *testing.T) {
	afterRead = func(s *stack, read readFunc, err error) {
		var refusal *Refusal
		if !errors.As(err, &refusal) || refusal.Remedy != RemedyRestartHubPods {
			return
		}
		rule := refusal.Rule
		s.t.Run("after-restart", func(t *testing.T) {
			t.Logf("a rollout restart of the hub's pods after the refusal %s", rule)
			result, err := s.restarted(t).readWith(read)
			if s.in.RoleLeaseKeys {
				requirePassedCovering(t, result, err)
			} else {
				requirePassed(t, result, err)
			}
		})
	}
	t.Cleanup(func() { afterRead = nil })
	for _, test := range []func(*testing.T){
		TestTheReadsReturnPrerequisitesOnly,
		TestTheReadPassesOnADeniedStack,
		TestTheBarrierReadRefusesBeforeTheAuthRolloutEnds,
		TestTheReadRefusesAStaticUserThatCanPublishABarrier,
		TestAHandWrittenUserWhoseAllowOverlapsNonePasses,
		TestTheBarrierReadCoversTheRoleLeaseKeysUnderItsFlag,
		TestAHandWrittenUserWhoseRulesOverlapADeniedSubjectFails,
		TestABroadCustomAllowPassesOnlyWithCompleteDenies,
		TestTheReadRefusesAReleaseBeforeTheDeny,
		TestTheReadRefusesAnAuthPodOfAnOlderImage,
		TestTheBarrierReadRefusesAPodWithoutTheDenyRender,
		TestTheReadRefusesAPodThatStartedBeforeTheAuthRollout,
		TestTheBarrierReadRefusesAPodThatIsNotRunning,
		TestTheReadRefusesFewerPodsThanDeclared,
		TestTheReadRefusesAHubWithNoReadablePod,
		TestTheReadRefusesWhenAReadFails,
		TestTheReadOnAStackWithNoCalloutReadsUsersAndPods,
		TestTheBarrierReadSkipsTheFloorWithNoCallout,
		TestTheReadReadsAnAuthHookAsTheCallout,
		TestTheReadRefusesAnAuthConfWithNoUser,
		TestTheStepReadRefusesAnOlderAuthRelease,
		TestTheStepReadRefusesAnUnreadableRelease,
		TestTheStepReadRefusesAStackWithNoCallout,
		TestTheStepReadPassesOnThisRelease,
		TestTheReadsPassALaterRelease,
		TestTheReadsRefuseAnOldReplicaSetsPod,
		TestTheReadsRefuseAStackWithNoClusteredHub,
		TestTheReadsResolveTheRunningPodsImage,
		TestTheReadsRefuseOnePodBehindTheFloor,
		TestTheReadsRefusePodsOfDifferentRevisions,
		TestTheStepReadRefusesBeforeTheRolloutEnds,
		TestTheStepReadRefusesOnePodBehindTheFloor,
		TestTheStepReadRefusesWhenAReadFails,
		TestTheStepReadRefusesARenderReleaseBeforeTheFloor,
		TestTheStepReadRefusesAnUnusableRenderRelease,
		TestTheStepReadChecksTheExpectedRender,
		TestTheReadsMakeNoKubernetesWrite,
	} {
		name := runtime.FuncForPC(reflect.ValueOf(test).Pointer()).Name()
		t.Run(name[strings.LastIndex(name, ".")+1:], test)
	}
}
