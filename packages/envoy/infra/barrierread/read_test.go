package barrierread

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
)

// Each read's pass returns PrerequisitesOnly and nothing that claims effective protection, and
// each refusal returns no result with its error.
func TestTheReadsReturnPrerequisitesOnly(t *testing.T) {
	for _, name := range sortedRows(both) {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			result, err := both[name](s)
			requirePassed(t, result, err)

			s.rel.compares[floor+"..."+authRevision] = Behind
			result, err = both[name](s)
			requireRefused(t, result, err)
		})
	}
}

// The barrier read passes on a stack whose pods rolled onto the render its ConfigMap holds: the
// release render, a step's render after its roll, and the held render after its roll. Each
// refuses while the update revision's template still carries the render before it, since no pod
// has rolled onto it; the refusal names a rollout restart of the hub's pods.
func TestTheReadPassesOnADeniedStack(t *testing.T) {
	for _, row := range []struct {
		name            string
		render, earlier func(*testing.T) string
	}{
		{"release-render", func(t *testing.T) string { return releaseRender(t) }, mainRender},
		{"step-render", func(t *testing.T) string { return stepRender(t) }, func(t *testing.T) string { return releaseRender(t) }},
		{"held-render", heldRender, func(t *testing.T) string { return stepRender(t) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newStack(t, row.render(t), row.earlier(t))
			result, err := s.read()
			requirePassed(t, result, err)

			unrolled := newRolledStack(t, row.render(t), row.earlier(t), row.earlier(t))
			result, err = unrolled.read()
			requireRefused(t, result, err, core.DenyRenderAnnotation, "rollout restart")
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
	for _, render := range sortedRows(renders) {
		t.Run(render, func(t *testing.T) {
			s := renders[render](t)
			set(s.object("deployment", "example-auth"), 8.0, "metadata", "generation")
			result, err := s.read()
			requireRefused(t, result, err, "generation 8")

			s = renders[render](t)
			set(s.object("deployment", "example-auth"), "ReplicaSetUpdated", "status", "conditions", 0, "reason")
			result, err = s.read()
			requireRefused(t, result, err, "ReplicaSetUpdated")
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
	requireRefused(t, result, err, `"example-writer"`, holdBarrier, mailboxBarrier)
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
// is one user that admits exactly one key: with the flag it is refused, naming the key and the
// user; without it the read passes as before and its result names no coverage. A stack where
// every user refuses the keys passes with the flag, its result naming that it covered them.
func TestTheBarrierReadCoversTheRoleLeaseKeysUnderItsFlag(t *testing.T) {
	keyUser := func(allow string) core.User {
		return core.User{Name: "example-lease-writer", NKey: operatorKey, HasSeed: true, Kind: core.KindPermissions,
			Publish: &core.Rules{Allow: []string{allow}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}}
	}
	keys := natsgrant.RoleLeaseKeys()
	for _, row := range []struct {
		name, authConf, user, key string
	}{
		{"dropped-rebuilt", releaseRender(t, keyUser("$KV.envoy_role_leases.dropped.>")), "example-lease-writer", keys[0]},
		{"hold-barrier", releaseRender(t, keyUser("$KV.envoy_role_leases.hold.*")), "example-lease-writer", keys[1]},
		{"accounts-moved", handWritten(`"$KV.envoy_role_leases.accounts.>"`), "example-hand", keys[2]},
		{"every-user-refuses", releaseRender(t, operator(append(core.RequiredDenySubjects(), keys...)...)), "", ""},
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
				requireRefused(t, result, err, `"`+row.user+`"`, row.key)
				for _, other := range keys {
					if other != row.key {
						require.NotContains(t, err.Error(), other, "the fixture's user admits one key alone")
					}
				}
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
			requireRefused(t, result, err, append([]string{`"example-hand"`}, row.admitted...)...)
		})
	}
}

// A supported custom allow of everything passes with an explicit deny of each of the four
// subjects, and is refused, naming the user and the subject, with any one deny left out, or with a
// deny that covers only part of a form. The users are core's render, which refuses none of them.
func TestABroadCustomAllowPassesOnlyWithCompleteDenies(t *testing.T) {
	t.Run("all-four-denies", func(t *testing.T) {
		s := newStack(t, releaseRender(t, operator(core.RequiredDenySubjects()...)), mainRender(t))
		result, err := s.read()
		requirePassed(t, result, err)
	})
	for _, name := range sortedRows(missingRows) {
		t.Run(name, func(t *testing.T) {
			s := newStack(t, releaseRender(t, operator(without(missingRows[name])...)), mainRender(t))
			result, err := s.read()
			requireRefused(t, result, err, `"example-operator"`, missingRows[name])
		})
	}
	t.Run("partial-first-form-deny", func(t *testing.T) {
		deny := append(without(firstForm), "$JS.FC.KV_envoy_context_records.*")
		s := newStack(t, releaseRender(t, operator(deny...)), mainRender(t))
		result, err := s.read()
		requireRefused(t, result, err, `"example-operator"`, firstForm)
	})
}

// The barrier read refuses while the auth service runs a release before the floor's commit, which
// holds the deny in the grants it answers.
func TestTheReadRefusesAReleaseBeforeTheDeny(t *testing.T) {
	s := releaseStack(t)
	s.imageOf(firstAuthPod, olderImage)
	s.imageOf(secondAuthPod, olderImage)
	result, err := s.read()
	requireRefused(t, result, err, olderRevision, "behind")
}

// One auth pod that still runs the older image, listed first, is refused by its revision.
func TestTheReadRefusesAnAuthPodOfAnOlderImage(t *testing.T) {
	s := releaseStack(t)
	s.imageOf(firstAuthPod, olderImage)
	result, err := s.read()
	requireRefused(t, result, err, firstAuthPod)
}

// The update revision's template must carry the deny digest of the render the ConfigMap holds,
// every hub pod must run the update revision, and the StatefulSet's status must be current. Each
// row fails one alone. A grant-only change leaves the digest as it was, so a stack whose pods
// rolled before it passes: that proves only the barrier prerequisites, never that a server took
// the change.
func TestTheBarrierReadRefusesAPodWithoutTheDenyRender(t *testing.T) {
	t.Run("older-revision", func(t *testing.T) {
		s := releaseStack(t)
		set(s.object("pod", "example-nats-1"), olderRev, "metadata", "labels", "controller-revision-hash")
		result, err := s.read()
		requireRefused(t, result, err, "example-nats-1", olderRev, "rollout restart")
	})
	t.Run("missing-annotation", func(t *testing.T) {
		s := releaseStack(t)
		set(s.object("controllerrevision", updateRev), nil, "data", "spec", "template", "metadata", "annotations", core.DenyRenderAnnotation)
		result, err := s.read()
		requireRefused(t, result, err, updateRev, core.DenyRenderAnnotation, "rollout restart")
	})
	t.Run("earlier-annotation", func(t *testing.T) {
		s := newRolledStack(t, releaseRender(t), mainRender(t), mainRender(t))
		result, err := s.read()
		requireRefused(t, result, err, updateRev, core.DenyRenderAnnotation, "rollout restart")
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
		requireRefused(t, result, err, "generation 3")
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
		requireRefused(t, result, err, "example-nats-2", "rollout restart")
	})
	t.Run("a-terminating-old-pod", func(t *testing.T) {
		s := releaseStack(t)
		old := s.copyOf("pod", firstAuthPod, olderRS+"-t7v9w")
		set(old, olderRS, "metadata", "ownerReferences", 0, "name")
		set(old, "2026-11-02T10:00:00Z", "metadata", "deletionTimestamp")
		set(old, olderImage, "status", "containerStatuses", 0, "imageID")
		result, err := s.read()
		requireRefused(t, result, err, olderRS+"-t7v9w")
	})
	t.Run("a-months-old-transition", func(t *testing.T) {
		s := releaseStack(t)
		set(s.object("pod", "example-nats-0"), "2026-10-01T00:00:00Z", "status", "startTime")
		result, err := s.read()
		requireRefused(t, result, err, "example-nats-0", "rollout restart")
	})
}

// A hub that runs fewer pods than its StatefulSet declares is refused, naming the pod it lacks.
func TestTheReadRefusesFewerPodsThanDeclared(t *testing.T) {
	s := releaseStack(t)
	s.remove("pod", "example-nats-2")
	result, err := s.read()
	requireRefused(t, result, err, "example-nats-2")
}

// A hub none of whose pods can be read is refused.
func TestTheReadRefusesAHubWithNoReadablePod(t *testing.T) {
	s := releaseStack(t)
	for _, pod := range []string{"example-nats-0", "example-nats-1", "example-nats-2"} {
		s.remove("pod", pod)
	}
	result, err := s.read()
	requireRefused(t, result, err, "no readable pod")
}

// The barrier read refuses, naming it, each read it cannot make: of the hub, a pod, the
// rollout's end and the release.
func TestTheReadRefusesWhenAReadFails(t *testing.T) {
	cluster := map[string]string{
		"configmap":          "configmap example-nats-config",
		"statefulset":        "statefulset example-nats",
		"controllerrevision": "controllerrevision " + updateRev,
		"pod":                "pod example-nats-1",
		"deployment":         "deployment example-auth",
		"replicasets":        "replicaset --selector",
		"auth-pods":          "pod --selector",
	}
	for _, name := range sortedRows(cluster) {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			s.cluster.failing[cluster[name]] = errRead
			result, err := s.read()
			requireRefused(t, result, err, errRead.Error())
		})
	}
	t.Run("registry", func(t *testing.T) {
		s := releaseStack(t)
		s.rel.failing["registry "+authImage] = errRead
		result, err := s.read()
		requireRefused(t, result, err, errRead.Error())
	})
	t.Run("compare", func(t *testing.T) {
		s := releaseStack(t)
		s.rel.failing["compare "+floor+"..."+authRevision] = errRead
		result, err := s.read()
		requireRefused(t, result, err, errRead.Error())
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
	requireRefused(t, result, err, `"example-operator"`, holdBarrier)

	s = noCalloutStack(t)
	set(s.object("pod", "example-nats-0"), olderRev, "metadata", "labels", "controller-revision-hash")
	result, err = s.read()
	requireRefused(t, result, err, "example-nats-0", "rollout restart")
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

// The step's read refuses while the auth service runs a release behind the floor: an older Cipher
// ignores the step tag.
func TestTheStepReadRefusesAnOlderAuthRelease(t *testing.T) {
	s := releaseStack(t)
	s.imageOf(firstAuthPod, olderImage)
	s.imageOf(secondAuthPod, olderImage)
	result, err := s.stepRead()
	requireRefused(t, result, err, olderRevision, "behind")
}

// The step's read refuses a release it cannot read, in the registry or on GitHub.
func TestTheStepReadRefusesAnUnreadableRelease(t *testing.T) {
	t.Run("registry", func(t *testing.T) {
		s := releaseStack(t)
		s.rel.failing["registry "+authImage] = errRead
		result, err := s.stepRead()
		requireRefused(t, result, err, errRead.Error())
	})
	t.Run("compare", func(t *testing.T) {
		s := releaseStack(t)
		s.rel.failing["compare "+floor+"..."+renderCommit] = errRead
		result, err := s.stepRead()
		requireRefused(t, result, err, errRead.Error())
	})
}

// A layout step places every client the callout admits, so the step's read refuses a stack with no
// callout.
func TestTheStepReadRefusesAStackWithNoCallout(t *testing.T) {
	s := releaseStack(t)
	s.setAuthConf(noCalloutRender(t))
	result, err := s.stepRead()
	requireRefused(t, result, err, "callout")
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
			requireRefused(t, result, err, olderRS+"-t7v9w", olderRS)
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
		name  string
		edit  func(s *stack)
		cause []string
	}{
		{"identical", func(s *stack) { s.rel.compares[floor+"..."+authRevision] = Identical }, nil},
		{"ahead", func(*stack) {}, nil},
		{"no-running-auth-pod", func(s *stack) {
			s.remove("pod", firstAuthPod)
			s.remove("pod", secondAuthPod)
		}, []string{"no running auth pod"}},
		{"no-floor", func(s *stack) { s.in.AuthFloor = "" }, []string{"no auth floor"}},
		{"main-as-floor", func(s *stack) {
			s.in.AuthFloor = "main"
			s.rel.compares["main...main"] = Identical
			s.rel.compares["main..."+authRevision] = Ahead
		}, []string{`"main"`, "full commit"}},
		{"short-floor", func(s *stack) {
			s.in.AuthFloor = short
			s.rel.compares[short+"...main"] = Ahead
			s.rel.compares[short+"..."+authRevision] = Ahead
		}, []string{short, "full commit"}},
		{"floor-off-main", func(s *stack) { s.rel.compares[floor+"...main"] = Diverged }, []string{"main", "diverged"}},
		{"main-as-revision", func(s *stack) { s.rel.revisions[authImage] = []string{"main", "main"} }, []string{`"main"`, "full commit"}},
		{"empty-revision", func(s *stack) { s.rel.revisions[authImage] = []string{"", ""} }, []string{authImage, "no revision"}},
		{"missing-revision", func(s *stack) { s.rel.revisions[authImage] = nil }, []string{authImage, "no revision"}},
		{"platforms-disagree", func(s *stack) { s.rel.revisions[authImage] = []string{authRevision, olderRevision} },
			[]string{authRevision, olderRevision}},
		{"behind", func(s *stack) { s.rel.compares[floor+"..."+authRevision] = Behind }, []string{authRevision, "behind"}},
		{"diverged", func(s *stack) { s.rel.compares[floor+"..."+authRevision] = Diverged }, []string{authRevision, "diverged"}},
		{"unreadable-registry", func(s *stack) { s.rel.failing["registry "+authImage] = errRead }, []string{authImage, errRead.Error()}},
		{"unreadable-compare", func(s *stack) { s.rel.failing["compare "+floor+"..."+authRevision] = errRead }, []string{errRead.Error()}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := releaseStack(t)
			row.edit(s)
			_, err := checkFloor(context.Background(), s.rel, s.in.AuthFloor, authOf(t, s))
			if row.cause == nil {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			for _, cause := range row.cause {
				require.Contains(t, err.Error(), cause)
			}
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
			requireRefused(t, result, err, "gcp:NatsHub", "example-nats")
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
			requireRefused(t, result, err, authRevision, "behind")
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
			requireRefused(t, result, err, secondAuthPod)
		})
	}
}

// Auth pods that run two revisions are refused, though each is at or after the floor.
func TestTheReadsRefusePodsOfDifferentRevisions(t *testing.T) {
	for _, name := range sortedRows(both) {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			s.imageOf(secondAuthPod, laterImage)
			result, err := both[name](s)
			requireRefused(t, result, err, authRevision, laterRevision)
		})
	}
}

// The step's read refuses while the auth service's rollout has not ended.
func TestTheStepReadRefusesBeforeTheRolloutEnds(t *testing.T) {
	s := releaseStack(t)
	set(s.object("deployment", "example-auth"), "ReplicaSetUpdated", "status", "conditions", 0, "reason")
	result, err := s.stepRead()
	requireRefused(t, result, err, "ReplicaSetUpdated")
}

// The step's read refuses one auth pod behind the floor, listed after one at it.
func TestTheStepReadRefusesOnePodBehindTheFloor(t *testing.T) {
	s := releaseStack(t)
	s.imageOf(secondAuthPod, olderImage)
	result, err := s.stepRead()
	requireRefused(t, result, err, secondAuthPod, olderRevision)
}

// The step's read refuses a pod and a rollout's end it cannot read.
func TestTheStepReadRefusesWhenAReadFails(t *testing.T) {
	for name, read := range map[string]string{"auth-pods": "pod --selector", "deployment": "deployment example-auth"} {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			s.cluster.failing[read] = errRead
			result, err := s.stepRead()
			requireRefused(t, result, err, errRead.Error())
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
			requireRefused(t, result, err, renderTag, string(status))
		})
	}
}

// The step's read refuses no render release, the unstamped build's 0.0.0-dev, and a version no
// tag names.
func TestTheStepReadRefusesAnUnusableRenderRelease(t *testing.T) {
	for _, row := range []struct{ name, version, cause string }{
		{"none", "", "--render-release"},
		{"unstamped", "0.0.0-dev", "0.0.0-dev"},
		{"untagged", "9.9.10", "envoy-infra-v9.9.10"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := releaseStack(t)
			s.rel.tags["envoy-infra-v0.0.0-dev"] = renderCommit
			s.in.RenderRelease = row.version
			result, err := s.stepRead()
			requireRefused(t, result, err, row.cause)
		})
	}
}

// The step's read checks the render its apply writes, from the file --expected-render names, by
// condition 1: an overlapping custom allow with all four denies passes; each deny left out alone
// is refused naming the user and the subject, as is a CLIENTS user of the step's accounts block
// that lacks one; and no file, one it cannot read and text that does not parse are refused, naming
// the cause.
func TestTheStepReadChecksTheExpectedRender(t *testing.T) {
	expected := func(t *testing.T, s *stack, text string) {
		t.Helper()
		require.NoError(t, os.WriteFile(s.in.ExpectedRender, []byte(text), 0o600))
	}
	t.Run("all-four-denies", func(t *testing.T) {
		s := releaseStack(t)
		expected(t, s, stepRender(t, operator(core.RequiredDenySubjects()...)))
		result, err := s.stepRead()
		requirePassed(t, result, err)
	})
	for _, name := range sortedRows(missingRows) {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			expected(t, s, stepRender(t, operator(without(missingRows[name])...)))
			result, err := s.stepRead()
			requireRefused(t, result, err, `"example-operator"`, missingRows[name])
		})
	}
	t.Run("clients-user-missing-deny", func(t *testing.T) {
		s := releaseStack(t)
		text := stepRender(t)
		require.Contains(t, text, "  CLIENTS {\n    users: [\n      # example-listener\n")
		expected(t, s, strings.Replace(text, `"`+holdBarrier+`", `, "", 1))
		result, err := s.stepRead()
		requireRefused(t, result, err, `"example-listener"`, holdBarrier)
	})
	t.Run("absent", func(t *testing.T) {
		s := releaseStack(t)
		s.in.ExpectedRender = ""
		result, err := s.stepRead()
		requireRefused(t, result, err, "--expected-render")
	})
	t.Run("unreadable", func(t *testing.T) {
		s := releaseStack(t)
		s.in.ExpectedRender = filepath.Join(t.TempDir(), "no-such-auth.conf")
		result, err := s.stepRead()
		requireRefused(t, result, err, "no-such-auth.conf")
	})
	t.Run("unparsable", func(t *testing.T) {
		s := releaseStack(t)
		expected(t, s, "authorization {\n  users: [\n")
		result, err := s.stepRead()
		requireRefused(t, result, err, "parse")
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
