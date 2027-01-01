package barrierread

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func TestTheReadsReturnPrerequisitesOnly(t *testing.T) {
	t.Parallel()
	for name, read := range both {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			result, err := read(s)
			requirePassed(t, result, err)
			s.census.Servers[1].Login.Level = 0
			result, err = read(s)
			requireRefused(t, result, err, Refusal{Rule: RuleServerBelowLevel, Servers: []string{"example-nats-1"}})
		})
	}
}

func TestTheReadsJudgeTheFileThatTheHubsTemplateNames(t *testing.T) {
	t.Parallel()
	hooked := strings.Replace(releaseRender(t), "auth_callout", "auth_hook", 1)
	for name, read := range both {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			own := s.mountOwnFile(releaseRender(t))
			s.setAuthConf(hooked)
			result, err := read(s)
			requirePassed(t, result, err)

			set(s.object("configmap", hubConfigMap), nil, "data", "auth.conf")
			result, err = read(s)
			requirePassed(t, result, err)

			s.remove("configmap", own)
			result, err = read(s)
			requireRefused(t, result, err, Refusal{Rule: RuleUnreadable, Object: hubStatefulSet})
			require.ErrorContains(t, err, own)

			s.setAuthConf(releaseRender(t))
			own = s.mountOwnFile(hooked)
			result, err = read(s)
			requireRefused(t, result, err, Refusal{Rule: RuleAuthConfInvalid, Object: own})
		})
	}
}

func TestARefusalNamesTheConfigMapThatTheHubMounts(t *testing.T) {
	t.Parallel()
	below := hubAuthorization(t)
	below.LoginLevel = new(0)
	for _, row := range []struct {
		name, authConf string
		want           Refusal
	}{
		{"a low level", render(t, below), Refusal{Rule: RuleAuthConfBelowLevel}},
		{"no user", "authorization {\n  users: [\n  ]\n}\n", Refusal{Rule: RuleAuthConfNoUser}},
		{"a user that can publish a barrier", handWritten(`{ allow: ["notifications.envoy.hold.>"] }`),
			Refusal{Rule: RuleUserAdmitsRequiredDeny, Users: []AdmittingUser{{Name: "example-hand", Subjects: []string{holdBarrier}}}}},
		{"a user that can publish a role-lease key", handWritten(`{ allow: ["$KV.envoy_role_leases.hold.*"] }`),
			Refusal{Rule: RuleUserAdmitsRoleLeaseKey, Users: []AdmittingUser{{Name: "example-hand", Subjects: []string{roleLeaseKeys()[1]}}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := releaseStack(t)
			s.in.RoleLeaseKeys = true
			row.want.Object = s.mountOwnFile(row.authConf)
			result, err := s.read()
			requireRefused(t, result, err, row.want)
		})
	}
}

func TestTheReadPassesOnADeniedStack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		render, earlier func(*testing.T) string
		denies          bool
	}{
		{"release-render", func(t *testing.T) string { return releaseRender(t) }, mainRender, true},
		{"step-render", func(t *testing.T) string { return stepRender(t) }, func(t *testing.T) string {
			a := hubAuthorization(t)
			a.StaticPublishDeny = fanoutDenies()
			return render(t, a)
		}, false},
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

func TestTheReadRefusesAStaticUserThatCanPublishABarrier(t *testing.T) {
	t.Parallel()
	writer := core.User{Name: "example-writer", NKey: operatorKey, HasSeed: true, Kind: core.KindPermissions,
		Publish: &core.Rules{Allow: []string{"notifications.>"}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}}
	s := newStack(t, releaseRender(t, writer), mainRender(t))
	result, err := s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: hubConfigMap,
		Users: []AdmittingUser{{Name: "example-writer", Subjects: []string{holdBarrier, mailboxBarrier}}}})
}

func handWritten(publish string) string {
	return "authorization {\n  users: [\n    # example-hand\n    { nkey: \"" + handKey + "\", permissions: { publish: " + publish +
		", subscribe: { allow: [\"_INBOX.>\"] } } }\n  ]\n}\n"
}

func TestAHandWrittenUserWhoseAllowOverlapsNonePasses(t *testing.T) {
	t.Parallel()
	s := newStack(t, handWritten(`{ allow: ["notifications.ci.>", "_INBOX.>"] }`), mainRender(t))
	result, err := s.read()
	requirePassed(t, result, err)
}

func TestTheBarrierReadCoversTheRoleLeaseKeysUnderItsFlag(t *testing.T) {
	t.Parallel()
	keyUser := func(allow string) core.User {
		return core.User{Name: "example-lease-writer", NKey: operatorKey, HasSeed: true, Kind: core.KindPermissions,
			Publish: &core.Rules{Allow: []string{allow}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}}
	}
	keys := roleLeaseKeys()
	for _, row := range []struct{ name, authConf, user, key string }{
		{"dropped-rebuilt", releaseRender(t, keyUser("$KV.envoy_role_leases.dropped.>")), "example-lease-writer", keys[0]},
		{"dropped-rebuilt-hand-written", handWritten(`{ allow: ["notifications.github.>", "$KV.envoy_role_leases.dropped.>"] }`), "example-hand", keys[0]},
		{"hold-barrier", releaseRender(t, keyUser("$KV.envoy_role_leases.hold.*")), "example-lease-writer", keys[1]},
		{"hold-barrier-hand-written", handWritten(`{ allow: ["$KV.envoy_role_leases.hold.*"] }`), "example-hand", keys[1]},
		{"accounts-moved", handWritten(`{ allow: ["$KV.envoy_role_leases.accounts.>"] }`), "example-hand", keys[2]},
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
				requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRoleLeaseKey, Object: hubConfigMap, Users: []AdmittingUser{{Name: row.user, Subjects: []string{row.key}}}})
			})
			t.Run("without-flag", func(t *testing.T) {
				s := newStack(t, row.authConf, mainRender(t))
				result, err := s.read()
				requirePassed(t, result, err)
			})
		})
	}
}

func TestAHandWrittenUserWhoseRulesOverlapADeniedSubjectFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, publish string
		admitted      []string
	}{
		{"barrier", `{ allow: ["notifications.envoy.>"] }`, []string{holdBarrier, mailboxBarrier}},
		{"flow-control-form", `{ allow: ["$JS.FC.>"], deny: ["` + holdBarrier + `", "` + mailboxBarrier + `"] }`, []string{firstForm, secondForm}},
		{"one-consumer", `{ allow: ["$JS.FC.KV_envoy_context_records.example-consumer.>"] }`, []string{firstForm}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newStack(t, handWritten(row.publish), mainRender(t))
			result, err := s.read()
			requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: hubConfigMap, Users: []AdmittingUser{{Name: "example-hand", Subjects: row.admitted}}})
		})
	}
}

func TestABroadCustomAllowPassesOnlyWithCompleteDenies(t *testing.T) {
	t.Parallel()
	t.Run("all-four-denies", func(t *testing.T) {
		s := newStack(t, releaseRender(t, operator(requiredSubjects()...)), mainRender(t))
		result, err := s.read()
		requirePassed(t, result, err)
	})
	for _, name := range sortedRows(missingRows) {
		t.Run(name, func(t *testing.T) {
			s := newStack(t, releaseRender(t, operator(without(missingRows[name])...)), mainRender(t))
			result, err := s.read()
			requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: hubConfigMap, Users: []AdmittingUser{{Name: "example-operator", Subjects: []string{missingRows[name]}}}})
		})
	}
	t.Run("partial-first-form-deny", func(t *testing.T) {
		s := newStack(t, releaseRender(t, operator(append(without(firstForm), "$JS.FC.KV_envoy_context_records.*")...)), mainRender(t))
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: hubConfigMap, Users: []AdmittingUser{{Name: "example-operator", Subjects: []string{firstForm}}}})
	})
}

func TestTheBarrierReadRefusesAPodWithoutTheDenyRender(t *testing.T) {
	t.Parallel()
	for _, keys := range []bool{false, true} {
		name := "older-revision"
		if keys {
			name += "-with-role-lease-keys"
		}
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			s.in.RoleLeaseKeys = keys
			set(s.object("pod", "example-nats-1"), olderRev, "metadata", "labels", revisionLabel)
			result, err := s.read()
			requireRefused(t, result, err, Refusal{Rule: RuleHubPodOfOtherRevision, Pods: []string{"example-nats-1"}, Object: olderRev, Remedy: RemedyRestartHubPods})
		})
	}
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
		set(s.object("statefulset", hubStatefulSet), 3.0, "metadata", "generation")
		s.census.Hub.Generation = 3
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleStatefulSetNotCurrent, Object: hubStatefulSet})
	})
	t.Run("grant-only", func(t *testing.T) {
		a := hubAuthorization(t)
		grant := *a.Users[0].Publish
		grant.Allow = append(grant.Allow, "notifications.example.>")
		a.Users[0].Publish = &grant
		s := newRolledStack(t, render(t, a), releaseRender(t), mainRender(t))
		result, err := s.read()
		requirePassed(t, result, err)
	})
}

func TestTheBarrierReadRefusesAPodThatIsNotRunning(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"Pending", "Succeeded", "Failed", "Unknown"} {
		t.Run(phase, func(t *testing.T) {
			s := releaseStack(t)
			set(s.object("pod", "example-nats-1"), phase, "status", "phase")
			result, err := s.read()
			requireRefused(t, result, err, Refusal{Rule: RuleHubPodNotRunning, Pods: []string{"example-nats-1"}})
		})
	}
}

func TestTheReadRefusesFewerPodsThanDeclared(t *testing.T) {
	t.Parallel()
	s := releaseStack(t)
	s.remove("pod", "example-nats-2")
	result, err := s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleFewerHubPods, Object: hubStatefulSet, Pods: []string{"example-nats-2"}})
}

func TestTheReadRefusesAHubWithNoReadablePod(t *testing.T) {
	t.Parallel()
	s := releaseStack(t)
	for _, pod := range []string{"example-nats-0", "example-nats-1", "example-nats-2"} {
		s.remove("pod", pod)
	}
	result, err := s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleNoReadableHubPod, Object: hubStatefulSet})
}

func TestTheReadRefusesWhenAReadFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, read string
		want       Refusal
	}{
		{"configmap", "configmap " + hubConfigMap, Refusal{Object: hubStatefulSet}},
		{"statefulset", "statefulset " + hubStatefulSet, Refusal{Object: hubStatefulSet}},
		{"controllerrevision", "controllerrevision " + updateRev, Refusal{Object: updateRev}},
		{"pod", "pod example-nats-1", Refusal{Pods: []string{"example-nats-1"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := releaseStack(t)
			s.cluster.failing[row.read] = errRead
			result, err := s.read()
			row.want.Rule = RuleUnreadable
			requireRefused(t, result, err, row.want)
		})
	}
}

func noCalloutStack(t *testing.T, users ...core.User) *stack {
	t.Helper()
	return newStack(t, noCalloutRender(t, users...), mainRender(t))
}

func TestTheReadOnAStackWithNoCalloutReadsUsersAndPods(t *testing.T) {
	t.Parallel()
	s := noCalloutStack(t)
	s.census.Servers = nil
	result, err := s.read()
	requirePassed(t, result, err)
	s = noCalloutStack(t, operator(without(holdBarrier)...))
	result, err = s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: hubConfigMap, Users: []AdmittingUser{{Name: "example-operator", Subjects: []string{holdBarrier}}}})
	s = noCalloutStack(t)
	s.in.Rules = []string{"no such rule"}
	result, err = s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleNoLevelRecord, Object: "no such rule"})
	s = noCalloutStack(t)
	set(s.object("pod", "example-nats-0"), olderRev, "metadata", "labels", revisionLabel)
	result, err = s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleHubPodOfOtherRevision, Pods: []string{"example-nats-0"}, Object: olderRev, Remedy: RemedyRestartHubPods})
}

func TestTheReadRefusesAConfigMapWithoutTheCalloutThatTheHubRuns(t *testing.T) {
	t.Parallel()
	s := noCalloutStack(t)
	revision := s.object("controllerrevision", updateRev)
	set(revision, "example", "data", "spec", "template", "metadata", "annotations", core.AuthCalloutAnnotation)
	for i := range s.census.Servers {
		s.census.Servers[i].Login.Level = 0
	}
	result, err := s.read()
	requireRefused(t, result, err, Refusal{Rule: RuleCalloutNotInConfigMap, Object: hubConfigMap})
}

func TestTheReadsRefuseAnAuthHook(t *testing.T) {
	t.Parallel()
	hooked := func(text string) string { return strings.Replace(text, "auth_callout", "auth_hook", 1) }
	requireInvalid := func(err error, rule Rule) {
		t.Helper()
		var refused *Refusal
		require.ErrorAs(t, err, &refused)
		require.Equal(t, rule, refused.Rule)
		require.ErrorContains(t, err, "authorization holds the key auth_hook")
	}
	s := newRolledStack(t, hooked(releaseRender(t)), releaseRender(t), mainRender(t))
	_, err := s.read()
	requireInvalid(err, RuleAuthConfInvalid)
	_, err = s.stepRead()
	requireInvalid(err, RuleAuthConfInvalid)
	s = releaseStack(t)
	require.NoError(t, os.WriteFile(s.in.ExpectedRender, []byte(hooked(stepRender(t))), 0600))
	_, err = s.stepRead()
	requireInvalid(err, RuleExpectedRenderInvalid)
}

func TestTheReadRefusesAnAuthConfWithNoUser(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, authConf string }{
		{"empty", "# no user\n"}, {"empty-users-list", "authorization {\n  users: []\n}\n"}, {"callout-alone", calloutOnly}, {"account-without-users", "accounts {\n  CLIENTS {\n    jetstream: enabled\n  }\n}\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newStack(t, row.authConf, mainRender(t))
			result, err := s.read()
			requireRefused(t, result, err, Refusal{Rule: RuleAuthConfNoUser, Object: hubConfigMap})
		})
	}
}

func TestTheStepReadRefusesAnUnreadableRelease(t *testing.T) {
	t.Parallel()
	s := releaseStack(t)
	s.rel.failing["compare "+floor+"..."+renderCommit] = errRead
	result, err := s.stepRead()
	requireRefused(t, result, err, Refusal{Rule: RuleUnreadable, Object: renderTag, Commits: []string{renderCommit}, Err: errRead})
}

func TestTheStepReadRefusesAStackWithNoCallout(t *testing.T) {
	t.Parallel()
	s := releaseStack(t)
	s.setAuthConf(noCalloutRender(t))
	result, err := s.stepRead()
	requireRefused(t, result, err, Refusal{Rule: RuleNoCallout, Object: hubConfigMap})
}

func TestTheStepReadPassesOnThisRelease(t *testing.T) {
	t.Parallel()
	s := releaseStack(t)
	s.rel.compares[floor+"..."+renderCommit] = Identical
	result, err := s.stepRead()
	requirePassed(t, result, err)
}

func TestTheRenderFloorRule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit func(*stack)
		want *Refusal
	}{
		{"identical", func(s *stack) { s.rel.compares[floor+"...main"] = Identical }, nil},
		{"ahead", func(*stack) {}, nil},
		{"no-floor", func(s *stack) { s.in.RenderFloor = "" }, &Refusal{Rule: RuleNoRenderFloor}},
		{"main-as-floor", func(s *stack) { s.in.RenderFloor = "main" }, &Refusal{Rule: RuleFloorNotFullCommit, Commits: []string{"main"}}},
		{"short-floor", func(s *stack) { s.in.RenderFloor = floor[:12] }, &Refusal{Rule: RuleFloorNotFullCommit, Commits: []string{floor[:12]}}},
		{"tag-as-floor", func(s *stack) { s.in.RenderFloor = renderTag }, &Refusal{Rule: RuleFloorNotFullCommit, Commits: []string{renderTag}}},
		{"floor-off-main", func(s *stack) { s.rel.compares[floor+"...main"] = Diverged }, &Refusal{Rule: RuleFloorOffMain, Commits: []string{floor}, Compared: Diverged}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := releaseStack(t)
			row.edit(s)
			err := checkRenderFloor(t.Context(), s.rel, s.in.RenderFloor)
			if row.want == nil {
				require.NoError(t, err)
			} else {
				requireRefusal(t, err, *row.want)
			}
		})
	}
}

func TestTheReadsRefuseAStackWithNoClusteredHub(t *testing.T) {
	t.Parallel()
	for name, read := range both {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			s.remove("statefulset", hubStatefulSet)
			result, err := read(s)
			requireRefused(t, result, err, Refusal{Rule: RuleNoClusteredHub, Object: hubStatefulSet})
		})
	}
}

func TestTheStepReadRefusesARenderReleaseBeforeTheFloor(t *testing.T) {
	t.Parallel()
	for _, status := range []CompareStatus{Behind, Diverged} {
		t.Run(string(status), func(t *testing.T) {
			s := releaseStack(t)
			s.rel.compares[floor+"..."+renderCommit] = status
			result, err := s.stepRead()
			requireRefused(t, result, err, Refusal{Rule: RuleRenderReleaseBeforeFloor, Object: renderTag, Commits: []string{renderCommit}, Compared: status})
		})
	}
}

func TestTheStepReadRefusesAnUnusableRenderRelease(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, version string
		want          Refusal
	}{
		{"none", "", Refusal{Rule: RuleNoRenderRelease}}, {"unstamped", "0.0.0-dev", Refusal{Rule: RuleUnstampedRenderRelease, Object: "0.0.0-dev"}}, {"untagged", "9.9.10", Refusal{Rule: RuleUnreadable, Object: "envoy-infra-v9.9.10"}},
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

const calloutOnly = "authorization {\n  auth_callout {\n    issuer: \"AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G\"\n    auth_users: [ \"example-auth\" ]\n  }\n}\n"

func TestTheStepReadChecksTheExpectedRender(t *testing.T) {
	t.Parallel()
	expected := func(s *stack, text string) {
		t.Helper()
		require.NoError(t, os.WriteFile(s.in.ExpectedRender, []byte(text), 0600))
	}
	t.Run("all-four-denies", func(t *testing.T) {
		s := releaseStack(t)
		expected(s, stepRender(t, operator(append(requiredSubjects(), bus.CatchupSessionSubjects)...)))
		result, err := s.stepRead()
		requirePassed(t, result, err)
	})
	for _, name := range sortedRows(missingRows) {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			expected(s, stepRender(t, operator(append(without(missingRows[name]), bus.CatchupSessionSubjects)...)))
			result, err := s.stepRead()
			requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: s.in.ExpectedRender, Users: []AdmittingUser{{Name: "example-operator", Account: "CLIENTS", Subjects: []string{missingRows[name]}}}})
		})
	}
	t.Run("clients-user-missing-deny", func(t *testing.T) {
		s := releaseStack(t)
		expected(s, strings.Replace(stepRender(t), `"`+holdBarrier+`", `, "", 1))
		result, err := s.stepRead()
		requireRefused(t, result, err, Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: s.in.ExpectedRender, Users: []AdmittingUser{{Name: "example-listener", Account: "CLIENTS", Subjects: []string{holdBarrier}}}})
	})
	for _, row := range []struct {
		name, text string
		rule       Rule
	}{
		{"unparsable", "authorization {\n  users: [\n", RuleExpectedRenderInvalid}, {"no-auth-callout", noCalloutRender(t), RuleExpectedRenderNoCallout}, {"no-user", calloutOnly, RuleExpectedRenderNoUser},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := releaseStack(t)
			expected(s, row.text)
			result, err := s.stepRead()
			requireRefused(t, result, err, Refusal{Rule: row.rule, Object: s.in.ExpectedRender})
		})
	}
	for _, row := range []struct {
		name  string
		level *int
		pass  bool
	}{
		{"at-the-needed-level", new(hubLevel), true}, {"below-the-needed-level", new(hubLevel - 1), false}, {"without-a-level", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := releaseStack(t)
			expected(s, stepRenderAt(t, row.level))
			result, err := s.stepRead()
			if row.pass {
				requirePassed(t, result, err)
				return
			}
			requireRefused(t, result, err, Refusal{Rule: RuleExpectedRenderBelowLevel, Object: s.in.ExpectedRender})
		})
	}
	t.Run("absent", func(t *testing.T) {
		s := releaseStack(t)
		s.in.ExpectedRender = ""
		result, err := s.stepRead()
		requireRefused(t, result, err, Refusal{Rule: RuleNoExpectedRender})
	})
	t.Run("unreadable", func(t *testing.T) {
		s := releaseStack(t)
		s.in.ExpectedRender = filepath.Join(t.TempDir(), "absent")
		result, err := s.stepRead()
		requireRefused(t, result, err, Refusal{Rule: RuleUnreadable, Object: s.in.ExpectedRender, Err: fs.ErrNotExist})
	})
}
