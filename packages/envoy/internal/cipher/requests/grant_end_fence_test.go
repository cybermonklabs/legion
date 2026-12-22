// packages/envoy/internal/cipher/requests/grant_end_fence_test.go
// A policy-driven grant end commits only under the fence of the set that decided it: endGrant
// takes the caller's fenced transaction (fencedTx), so a process behind the committed head ends no
// grant the head's policy approved.
package requests

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// twoGenerations makes m the old process of a profiles roll over its database and store: m keeps
// the generation its fixture loads and the set it last loaded. change then edits the store, and the
// answer is the new process: a replica of m (replicaOf) deploying file, a profiles file's text, at
// the next generation (policytest.NextGeneration), with projectChecks as m's fixture sets it,
// whose first load commits the head. No load of the old process's immutable profile file reaches
// that head, so every fence of the old process refuses policy.ErrPolicyStale without a load.
func twoGenerations(t *testing.T, m *Machine, file string, projectChecks bool, change func()) *Machine {
	t.Helper()
	if change != nil {
		change()
	}
	loader := fenceLoader(t, fixtureStore(m), policytest.NextGeneration(t, m.Policy, file))
	loader.Configuration.ProjectChecks = projectChecks
	young := replicaOf(m, policytest.Bound(t, loader, m.Store, m.Clock))
	if got, old := young.Policy.Get().Head.ProfileGeneration, m.Policy.Get().Head.ProfileGeneration; got <= old {
		t.Fatalf("the new process is at generation %d, the old one at %d; want it higher", got, old)
	}
	return young
}

// asRestricted has m ask a fresh Dispatch stand-in, which calls the fixture's operator a
// restricted member, about the session's person (restrictedOperator).
func asRestricted(t *testing.T, m *Machine) {
	t.Helper()
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{fixtureOperator: projectaccess.MemberRestricted})
	m.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
}

// withoutTag is the secret local holds as name with tag taken off, ready to Put back.
func withoutTag(t *testing.T, local *memory.Store, name, tag string) memory.Secret {
	t.Helper()
	s, ok := local.Get(policytest.ID(name))
	if !ok {
		t.Fatalf("the store holds no %s", name)
	}
	s.Tags = maps.Clone(s.Tags)
	delete(s.Tags, tag)
	return s
}

// placeholderOf is a placeholder release minted for name, which opens an airlock connection.
func placeholderOf(t *testing.T, release Release, name string) string {
	t.Helper()
	if release.Airlock == nil || len(release.Airlock.Names[name].Slots) == 0 {
		t.Fatalf("the release %+v holds no placeholder of %s", release, name)
	}
	slots := release.Airlock.Names[name].Slots
	return slots[slices.Sorted(maps.Keys(slots))[0]]
}

// staleEndRow creates a grant under the current policy, then calls an operation
// on a replica whose policy is stale.
type staleEndRow struct {
	name  string
	scene func(t *testing.T) (old *Machine, grantID string, drive func(ctx context.Context) error)
}

// releasing is drive for a release of grantID by the session enr on old.
func releasing(old *Machine, grantID, enr string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		_, err := old.Values(ctx, grantID, enr, ReleaseCall{})
		return err
	}
}

// asking is drive for old's Create of compact on the session enr, whose reuse finds the grant,
// with enr's principal read before the drive, as its authentication reads it before Create.
func asking(t testing.TB, old *Machine, enr, compact string) func(ctx context.Context) error {
	principal := fixturePrincipal(t, old, enr)
	return func(ctx context.Context) error {
		_, err := old.Create(ctx, principal, compact, "")
		return err
	}
}

// staleEndRows covers release, reuse, and proxy access during a policy change.
func staleEndRows() []staleEndRow {
	plain := policytest.ProfilesFile()
	return []staleEndRow{
		{"release_restricted_member", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			young := twoGenerations(t, m, plain, false, nil)
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			asRestricted(t, m)
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_source_moved", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			young := twoGenerations(t, m, plain, false, func() {
				fixtureStore(m).Put(policytest.TypeSecret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
			})
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_old_requesters_list", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			local := fixtureStore(m)
			retag(t, m, retagged(t, local, "AUTO_TOKEN", policy.TagRequesters, "bob@example.com"))
			young := twoGenerations(t, m, plain, false, func() {
				local.Put(retagged(t, local, "AUTO_TOKEN", policy.TagRequesters, fixtureOperator))
			})
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_judged_admin_secret", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key := newJudgeFixture(t)
			local := fixtureStore(m)
			// The old process serves DEEL_API_KEY as an administrator's secret, listed for its
			// owner as such a secret must be (deelAsAdmin), whose every release a person approves;
			// the new one serves it listed and judged, without the admin tag.
			retag(t, m, deelAsAdmin())
			young := twoGenerations(t, m, plain, false, func() { local.Put(withoutTag(t, local, "DEEL_API_KEY", policy.TagAdmin)) })
			req := pendingJudgeable(t, young, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			dec, err := young.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "grant"}, young.scopeForDecision(t.Context(), *req.RecordID))
			if err != nil || dec.GrantID == "" {
				t.Fatalf("the new process's judge approval = %+v, %v; want a grant", dec, err)
			}
			return m, dec.GrantID, releasing(m, dec.GrantID, enr)
		}},
		{"release_project_not_named", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newProjectFixture(t, bound(), privateTeam(otherPerson))
			local := fixtureStore(m)
			young := twoGenerations(t, m, rulesProfiles(t, bound()), true, func() { local.Put(withoutTag(t, local, "TEAM_TOKEN", policy.TagProject)) })
			_, grantID := grantOf(t, young, enr, key, "read it", "TEAM_TOKEN")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_lower_max_grant", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			local := fixtureStore(m)
			retag(t, m, retagged(t, local, "AUTO_TOKEN", policy.TagMaxGrant, "1h"))
			young := twoGenerations(t, m, plain, false, func() { local.Put(withoutTag(t, local, "AUTO_TOKEN", policy.TagMaxGrant)) })
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_profile_changed", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key := newAirlockFixture(t, proxied("example", "AUTO_TOKEN"))
			young := twoGenerations(t, m, proxied("slack", "AUTO_TOKEN"), false, nil)
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_kind_narrowed", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key := newAirlockFixture(t, kindFile(exampleKinds(`"api.example.com"`, ""), "AUTO_TOKEN"))
			young := twoGenerations(t, m, kindFile(exampleKinds(`"api.example.com", "uploads.example.com"`, ""), "AUTO_TOKEN"), false, nil)
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_old_judge_tag", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key := newJudgeFixture(t)
			local := fixtureStore(m)
			// The old process's judge tag gives the judge 300 seconds; the new one's 900, under
			// which the judge granted 600. The old process's chain check refuses that grant and
			// calls for its end (endJudgedGrant).
			policytest.JudgeTags(t, local, m.Policy, "DEEL_API_KEY", 300, "")
			young := twoGenerations(t, m, plain, false, func() { local.Put(retagged(t, local, "DEEL_API_KEY", policy.TagJudge, "900")) })
			req := pendingJudgeable(t, young, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			dec, err := young.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "grant"}, young.scopeForDecision(t.Context(), *req.RecordID))
			if err != nil || dec.GrantID == "" {
				t.Fatalf("the new process's judge approval = %+v, %v; want a grant", dec, err)
			}
			return m, dec.GrantID, releasing(m, dec.GrantID, enr)
		}},
		{"release_head_moves_during_the_read", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			// The old process is at the head when its release starts, and its preflight passes;
			// while it reads the stored value, the new process starts at the next generation with
			// the name typed, a source the grant's does not count as. The transaction that would
			// write grant.used, and recheck the stored sources, finds that head first.
			m, enr, key, _ := newFixture(t)
			local := fixtureStore(m)
			_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			file := policytest.NextGeneration(t, m.Policy, plain)
			var once sync.Once
			var rolled error
			m.Secrets = readHook{Reader: m.Secrets, source: memory.Source(policytest.ID("AUTO_TOKEN")), during: func(ctx context.Context) {
				once.Do(func() {
					local.Put(policytest.TypeSecret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
					loader := policytest.Loader(local, fixtureService)
					profiles, err := policy.ParseProfiles([]byte(file))
					if err != nil {
						rolled = err
						return
					}
					loader.Profiles = profiles
					_, rolled = policy.NewCurrentOn(ctx, policytest.Bind(loader, m.Store), 24*time.Hour, nil)
				})
			}}
			return m, grantID, func(ctx context.Context) error {
				err := releasing(m, grantID, enr)(ctx)
				if rolled != nil {
					t.Fatalf("the new process's start during the read: %v", rolled)
				}
				return err
			}
		}},
		{"reuse_restricted_member", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			young := twoGenerations(t, m, plain, false, nil)
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			asRestricted(t, m)
			return m, grantID, asking(t, m, enr, signRequest(t, m, key, "read it again", "AUTO_TOKEN"))
		}},
		{"reuse_old_requesters_list", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			local := fixtureStore(m)
			retag(t, m, retagged(t, local, "AUTO_TOKEN", policy.TagRequesters, "bob@example.com"))
			young := twoGenerations(t, m, plain, false, func() {
				local.Put(retagged(t, local, "AUTO_TOKEN", policy.TagRequesters, fixtureOperator))
			})
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, asking(t, m, enr, signRequest(t, m, key, "read it again", "AUTO_TOKEN"))
		}},
		{"reuse_lower_max_grant", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			// The operator approved DEEL_API_KEY for nine hours under the new process's policy,
			// which sets no max-grant; the old one's max-grant of an hour is over the grant's
			// lifetime, while the covering ask's fifteen-minute default is within it.
			m, enr, key, approver := newFixture(t)
			local := fixtureStore(m)
			retag(t, m, retagged(t, local, "DEEL_API_KEY", policy.TagMaxGrant, "1h"))
			young := twoGenerations(t, m, plain, false, func() { local.Put(withoutTag(t, local, "DEEL_API_KEY", policy.TagMaxGrant)) })
			s := personGrant(t, young, enr, key, approver, new(nineHours), nil, "DEEL_API_KEY")
			return m, s.grant, asking(t, m, enr, signAsk(t, m, key, nil, nil, "DEEL_API_KEY"))
		}},
		{"reuse_profile_changed", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key := newAirlockFixture(t, proxied("example", "AUTO_TOKEN"))
			young := twoGenerations(t, m, proxied("slack", "AUTO_TOKEN"), false, nil)
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, asking(t, m, enr, signRequest(t, m, key, "read it again", "AUTO_TOKEN"))
		}},
		{"connection_restricted_member", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, file := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
			young := twoGenerations(t, m, file, false, nil)
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			release, err := young.Values(t.Context(), grantID, enr, ReleaseCall{})
			if err != nil {
				t.Fatalf("the new process's release: %v", err)
			}
			placeholder := placeholderOf(t, release, "AUTO_TOKEN")
			asRestricted(t, m)
			return m, grantID, func(ctx context.Context) error {
				_, err := m.AirlockConnection(ctx, placeholder)
				return err
			}
		}},
		{"proxy_grants_restricted_member", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, file := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
			young := twoGenerations(t, m, file, false, nil)
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			if _, err := young.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil {
				t.Fatalf("the new process's release: %v", err)
			}
			asRestricted(t, m)
			return m, grantID, func(ctx context.Context) error {
				_, err := m.ProxyGrantsOfEnrollment(ctx, enr, "", []string{"AUTO_TOKEN"})
				return err
			}
		}},
		{"connection_project_not_named", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			rules := bound(rule("TEAM_TOKEN", "example"))
			m, enr, key, dispatch := newProjectFixture(t, rules, publicTeam)
			young := twoGenerations(t, m, rulesProfiles(t, rules), true, nil)
			_, grantID := grantOf(t, young, enr, key, "read it", "TEAM_TOKEN")
			release, err := young.Values(t.Context(), grantID, enr, ReleaseCall{})
			if err != nil {
				t.Fatalf("the new process's release: %v", err)
			}
			placeholder := placeholderOf(t, release, "TEAM_TOKEN")
			// TEAM turns private with a list that does not name the session, and the old process
			// asks a fresh client, so no answer the new process's release cached stands in.
			dispatch.SetRow(teamProject, privateTeam(otherPerson))
			m.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
			return m, grantID, func(ctx context.Context) error {
				_, err := m.AirlockConnection(ctx, placeholder)
				return err
			}
		}},
	}
}

// readHook is a secretstore.Reader that runs during at each read of source, before it reads.
type readHook struct {
	secretstore.Reader
	source string
	during func(ctx context.Context)
}

func (h readHook) Read(ctx context.Context, source string, options secretstore.ReadOptions) (string, error) {
	if source == h.source {
		h.during(ctx)
	}
	return h.Reader.Read(ctx, source, options)
}

// TestAStaleReplicaCannotEndANewPolicyGrant verifies that a stale replica refuses
// the operation without ending or using a live grant. The current-policy cases
// check that an invalid grant ends once its transaction can proceed, and that
// reusing a valid grant writes nothing.
func TestAStaleReplicaCannotEndANewPolicyGrant(t *testing.T) {
	t.Parallel()
	for _, row := range staleEndRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			old, grantID, drive := row.scene(t)
			used := len(grantUsedDetails(t, old, grantID))
			err := drive(t.Context())
			if by, audits := endedForGood(t, old, grantID); by != "" || audits != 0 {
				t.Fatalf("the old process's %s (answering %v) ended grant %s, the new policy's: revoked by %q with %d grant.revoked rows; want it live with none", row.name, err, grantID, by, audits)
			}
			requireGrantLive(t, old, grantID)
			if !errors.Is(err, policy.ErrPolicyStale) {
				t.Fatalf("the old process's %s answered %v; want policy.ErrPolicyStale", row.name, err)
			}
			// The new process's own release, which made an airlock row's placeholders, is its
			// grant.used row; the old process adds none.
			if after := grantUsedDetails(t, old, grantID); len(after) != used {
				t.Fatalf("grant %s has grant.used rows %+v, %d before the old process's call; want no new one", grantID, after, used)
			}
		})
	}
	t.Run("current_invalid_candidate", func(t *testing.T) {
		t.Parallel()
		m, enr, key, _ := newFixture(t)
		_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
		retag(t, m, retagged(t, fixtureStore(m), "AUTO_TOKEN", policy.TagRequesters, "bob@example.com"))
		holder, _ := heldHead(t, m)
		answered := onItsOwn(func() (Release, error) { return m.Values(t.Context(), grantID, enr, ReleaseCall{}) })
		// The wait ends at whichever comes first, the release queued behind the head or its
		// answer, so a release that never takes the head lock fails here rather than wait.
		var early *callAnswer[Release]
		testwait.Until(t, "the release to wait on the head the test holds, or to answer", func() ([]int32, bool) {
			select {
			case got := <-answered:
				early = &got
				return nil, true
			default:
			}
			waiters := storetest.LockWaitersBehind(t, m.Store.Pool, holder.Conn().PgConn().PID())
			return waiters, len(waiters) > 0
		})
		if early != nil {
			t.Fatalf("the release answered %+v, %v before it waited on the head the test holds", early.value, early.err)
		}
		requireGrantLive(t, m, grantID)
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatalf("let the head go: %v", err)
		}
		got := testwait.Receive(t, "the release the head held", answered)
		if !errors.Is(got.err, ErrGrantNotLive) || !errors.Is(got.err, errRequesterNotListed) {
			t.Fatalf("the release = %+v, %v; want the current requesters list's end of the grant", got.value, got.err)
		}
		requireEndedByTheHead(t, m, grantID)
	})
	t.Run("current_valid_reuse", func(t *testing.T) {
		t.Parallel()
		m, enr, key, _ := newFixture(t)
		requestID, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
		before := committedOf(t, m)
		got, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "read it again", "AUTO_TOKEN"), "")
		if err != nil || got.ID != requestID || got.GrantID == nil || *got.GrantID != grantID {
			t.Fatalf("the ask = %+v, %v; want request %s's live grant %s back", got, err, requestID, grantID)
		}
		if after := committedOf(t, m); after != before {
			t.Fatalf("the reuse committed rows: %+v before, %+v after; want none", before, after)
		}
	})
}
