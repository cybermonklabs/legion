// packages/envoy/internal/cipher/requests/grant_end_fence_test.go
// A policy-driven grant end commits only under the fence of the set that decided it: endGrant
// takes the caller's fenced transaction (fencedTx), so a process behind the committed head ends no
// grant the head's policy approved.
package requests

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// policyGrantEnds is every function of the package's own files that ends a grant for the policy,
// by file and function, with how many calls of endGrant, or of endFenced, its own end in a
// transaction of its own, it makes. Each is driven through a process behind the head by a row of
// TestAStaleReplicaCannotEndANewPolicyGrant that names it (staleEndRow.call).
var policyGrantEnds = map[string]int{
	// The restricted member's end and the project rule's, each in a fenced transaction of its own.
	"airlock.go:airlockConnection":  1,
	"airlock.go:airlockProjectRule": 1,
	// Every live grant of a restricted member's enrollment the proxy asks for.
	"airlock.go:proxyGrantsOfEnrollment": 1,
	// The release's own end: the restricted member.
	"machine_read.go:checkRelease": 1,
	// The release's and the reuse's re-check of every granted name, whole-record and per-key
	// alike, under the captured set: a source moved, a requester not listed, a judged admin
	// secret, a project not named, a scoped judge key's tier, max-grant or withholding, over
	// max-grant, a profile changed, a kind narrowed or a target refused (one call).
	"keyed_authority.go:checkGrantedAuthority": 1,
	// The chain's verdict: a judge-tag refusal of a key the set now has a person approve every
	// release of (judgedAdminSecret), and a per-key grant whose aggregate chain the set refuses.
	"machine_read.go:chainVerdict": 2,
	// The judge tag that no longer admits a whole-record judged grant, through the chain's verdict.
	"machine_read.go:endJudgedGrant": 1,
	// The source rule's end once the stored values are read, in the transaction of grant.used.
	"machine_read.go:recheckStoredSources": 1,
	// The reuse's own end: the restricted member.
	"machine_read.go:reuseUnder": 1,
	// endFenced's own end.
	"policy_fence.go:endFenced": 1,
}

// grantEndCalls reads the package's non-test Go files and counts, in each function, the calls of
// endGrant and endFenced, keyed as policyGrantEnds is, and answers the functions that call
// endFenced too, through which a row reaches endFenced's own end.
func grantEndCalls(t *testing.T) (calls map[string]int, fencedCallers map[string]bool) {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls, fencedCallers = map[string]int{}, map[string]bool{}
	fset := token.NewFileSet()
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, path, source, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "endGrant" || sel.Sel.Name == "endFenced") {
					calls[filepath.Base(path)+":"+fn.Name.Name]++
					if sel.Sel.Name == "endFenced" {
						fencedCallers[filepath.Base(path)+":"+fn.Name.Name] = true
					}
				}
				return true
			})
		}
	}
	return calls, fencedCallers
}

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

// staleEndRow is one end of policyGrantEnds, driven through the old process of a roll: scene makes
// a grant the new process's policy approved (or, for recheckStoredSources, one the head moves
// past while the old process reads its value) and answers the old process, the grant, and drive,
// the old process's call that would end it.
type staleEndRow struct {
	name, call string
	scene      func(t *testing.T) (old *Machine, grantID string, drive func(ctx context.Context) error)
}

// releasing is drive for a release of grantID by the session enr on old.
func releasing(old *Machine, grantID, enr string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		_, err := old.Values(ctx, grantID, enr, ReleaseCall{})
		return err
	}
}

// asking is drive for old's Create of compact on the session enr, whose reuse finds the grant.
func asking(old *Machine, enr, compact string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		_, err := old.Create(ctx, enr, compact, "")
		return err
	}
}

// staleEndRows are the rows of TestAStaleReplicaCannotEndANewPolicyGrant, one or more for each
// entry of policyGrantEnds. The old process of a row without a profiles file deploys none; its new
// process deploys an empty one, the next generation of nothing.
func staleEndRows() []staleEndRow {
	plain := policytest.ProfilesFile()
	return []staleEndRow{
		{"release_restricted_member", "machine_read.go:checkRelease", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			young := twoGenerations(t, m, plain, false, nil)
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			asRestricted(t, m)
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_source_moved", "keyed_authority.go:checkGrantedAuthority", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			young := twoGenerations(t, m, plain, false, func() {
				fixtureStore(m).Put(policytest.TypeSecret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
			})
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_old_requesters_list", "keyed_authority.go:checkGrantedAuthority", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			local := fixtureStore(m)
			retag(t, m, retagged(t, local, "AUTO_TOKEN", policy.TagRequesters, "bob@example.com"))
			young := twoGenerations(t, m, plain, false, func() {
				local.Put(retagged(t, local, "AUTO_TOKEN", policy.TagRequesters, fixtureOperator))
			})
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_judged_admin_secret", "machine_read.go:chainVerdict", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key := newJudgeFixture(t)
			local := fixtureStore(m)
			// The old process serves DEEL_API_KEY as an administrator's secret, listed for its
			// owner as such a secret must be (deelAsAdmin), whose every release a person approves;
			// the new one serves it listed and judged, without the admin tag. The old process's
			// chain check refuses the judge's approval of a key that is no judge key there, and
			// its verdict calls for the grant's end as a judged admin secret (chainVerdict).
			retag(t, m, deelAsAdmin())
			young := twoGenerations(t, m, plain, false, func() {
				s := withoutTag(t, local, "DEEL_API_KEY", policy.TagAdmin)
				local.Put(policytest.Judged(s, 900, "ordinary"))
			})
			req := pendingJudgeable(t, young, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			dec := oldWriterGrant(t, young, req)
			if dec.GrantID == "" {
				t.Fatalf("the old-writer fixture produced no grant: %+v", dec)
			}
			return m, dec.GrantID, releasing(m, dec.GrantID, enr)
		}},
		{"release_project_not_named", "keyed_authority.go:checkGrantedAuthority", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newProjectFixture(t, bound(), privateTeam(otherPerson))
			local := fixtureStore(m)
			young := twoGenerations(t, m, rulesProfiles(t, bound()), true, func() { local.Put(withoutTag(t, local, "TEAM_TOKEN", policy.TagProject)) })
			_, grantID := grantOf(t, young, enr, key, "read it", "TEAM_TOKEN")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_lower_max_grant", "keyed_authority.go:checkGrantedAuthority", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			local := fixtureStore(m)
			retag(t, m, retagged(t, local, "AUTO_TOKEN", policy.TagMaxGrant, "1h"))
			young := twoGenerations(t, m, plain, false, func() { local.Put(withoutTag(t, local, "AUTO_TOKEN", policy.TagMaxGrant)) })
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_profile_changed", "keyed_authority.go:checkGrantedAuthority", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key := newAirlockFixture(t, proxied("example", "AUTO_TOKEN"))
			young := twoGenerations(t, m, proxied("slack", "AUTO_TOKEN"), false, nil)
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_kind_narrowed", "keyed_authority.go:checkGrantedAuthority", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key := newAirlockFixture(t, kindFile(exampleKinds(`"api.example.com"`, ""), "AUTO_TOKEN"))
			young := twoGenerations(t, m, kindFile(exampleKinds(`"api.example.com", "uploads.example.com"`, ""), "AUTO_TOKEN"), false, nil)
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_old_judge_tag", "machine_read.go:endJudgedGrant", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key := newJudgeFixture(t)
			local := fixtureStore(m)
			// The old process serves DEEL_API_KEY at judge tier with a max-grant of 300 seconds;
			// the new one with 15 minutes, under which the judge granted 600. The old process's
			// chain check refuses that grant and calls for its end (endJudgedGrant).
			policytest.JudgeTags(t, local, m.Policy, "DEEL_API_KEY", 300, "")
			young := twoGenerations(t, m, plain, false, func() { local.Put(retagged(t, local, "DEEL_API_KEY", policy.TagMaxGrant, "15m")) })
			req := pendingJudgeable(t, young, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			dec := oldWriterGrant(t, young, req)
			if dec.GrantID == "" {
				t.Fatalf("the old-writer fixture produced no grant: %+v", dec)
			}
			return m, dec.GrantID, releasing(m, dec.GrantID, enr)
		}},
		{"release_keyed_judge_tag", "machine_read.go:chainVerdict", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			// The per-key grant's twin of release_old_judge_tag: the old process's judge-tier cap
			// is 300 seconds, the new one's 15 minutes, under which the judge granted 600 through
			// a durable key result. The old process's aggregate chain check refuses the scoped
			// judge, and its verdict calls for the per-key grant's end (chainVerdict).
			m, enr, key := newJudgeFixture(t)
			local := fixtureStore(m)
			policytest.JudgeTags(t, local, m.Policy, "DEEL_API_KEY", 300, "")
			young := twoGenerations(t, m, plain, false, func() { local.Put(retagged(t, local, "DEEL_API_KEY", policy.TagMaxGrant, "15m")) })
			_, grantID := scopedGrant(t, young, enr, key, "DEEL_API_KEY")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_keyed_old_requesters_list", "keyed_authority.go:checkGrantedAuthority", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			// A per-key grant the new process's requesters list admits and the old one's does not:
			// its aggregate chain verifies under both, and the old process's re-check of the
			// scoped key calls for its end (checkGrantedAuthority).
			m, enr, key := newJudgeFixture(t)
			local := fixtureStore(m)
			retag(t, m, retagged(t, local, "DEEL_API_KEY", policy.TagRequesters, "bob@example.com"))
			young := twoGenerations(t, m, plain, false, func() {
				local.Put(retagged(t, local, "DEEL_API_KEY", policy.TagRequesters, fixtureOperator))
			})
			_, grantID := scopedGrant(t, young, enr, key, "DEEL_API_KEY")
			return m, grantID, releasing(m, grantID, enr)
		}},
		{"release_head_moves_during_the_read", "machine_read.go:recheckStoredSources", func(t *testing.T) (*Machine, string, func(context.Context) error) {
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
		{"reuse_restricted_member", "machine_read.go:reuseUnder", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			young := twoGenerations(t, m, plain, false, nil)
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			asRestricted(t, m)
			return m, grantID, asking(m, enr, signRequest(t, m, key, "read it again", "AUTO_TOKEN"))
		}},
		{"reuse_old_requesters_list", "keyed_authority.go:checkGrantedAuthority", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			local := fixtureStore(m)
			retag(t, m, retagged(t, local, "AUTO_TOKEN", policy.TagRequesters, "bob@example.com"))
			young := twoGenerations(t, m, plain, false, func() {
				local.Put(retagged(t, local, "AUTO_TOKEN", policy.TagRequesters, fixtureOperator))
			})
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, asking(m, enr, signRequest(t, m, key, "read it again", "AUTO_TOKEN"))
		}},
		{"reuse_lower_max_grant", "keyed_authority.go:checkGrantedAuthority", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			// The operator approved DEEL_API_KEY for nine hours under the new process's policy,
			// which sets no max-grant; the old one's max-grant of an hour is over the grant's
			// lifetime, while the covering ask's fifteen-minute default is within it.
			m, enr, key, approver := newFixture(t)
			local := fixtureStore(m)
			retag(t, m, retagged(t, local, "DEEL_API_KEY", policy.TagMaxGrant, "1h"))
			young := twoGenerations(t, m, plain, false, func() { local.Put(withoutTag(t, local, "DEEL_API_KEY", policy.TagMaxGrant)) })
			s := personGrant(t, young, enr, key, approver, new(nineHours), nil, "DEEL_API_KEY")
			return m, s.grant, asking(m, enr, signAsk(t, m, key, nil, nil, "DEEL_API_KEY"))
		}},
		{"reuse_profile_changed", "keyed_authority.go:checkGrantedAuthority", func(t *testing.T) (*Machine, string, func(context.Context) error) {
			m, enr, key := newAirlockFixture(t, proxied("example", "AUTO_TOKEN"))
			young := twoGenerations(t, m, proxied("slack", "AUTO_TOKEN"), false, nil)
			_, grantID := grantOf(t, young, enr, key, "read it", "AUTO_TOKEN")
			return m, grantID, asking(m, enr, signRequest(t, m, key, "read it again", "AUTO_TOKEN"))
		}},
		{"connection_restricted_member", "airlock.go:airlockConnection", func(t *testing.T) (*Machine, string, func(context.Context) error) {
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
		{"proxy_grants_restricted_member", "airlock.go:proxyGrantsOfEnrollment", func(t *testing.T) (*Machine, string, func(context.Context) error) {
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
		{"connection_project_not_named", "airlock.go:airlockProjectRule", func(t *testing.T) (*Machine, string, func(context.Context) error) {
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

// TestAStaleReplicaCannotEndANewPolicyGrant first scans the package's non-test files for every call
// of endGrant and endFenced (grantEndCalls) and fails for a function policyGrantEnds does not list,
// or one that makes another number of them, so a new end cannot be added without a row here. Then
// each row drives one end of the table through the old process of a profiles roll, at a
// generation below the head, for a grant the new process's policy approved: the release
// (checkRelease's own end, a restricted member; checkGrantedAuthority's re-check of a source
// moved, an old requesters list, a project not named, a lower max-grant, a changed profile and a
// narrowed kind, for a whole-record grant and a per-key one; the chain's verdict on a judged admin
// secret and on a per-key grant whose judge tag the old process's chain refuses (chainVerdict); an
// old judge tag that refuses a whole-record judge's approval (endJudgedGrant); and the head moving
// past it while it reads, before recheckStoredSources), the reuse (reuseUnder's own end and
// checkGrantedAuthority's) and the proxy's connection and grant reads (AirlockConnection's two
// ends, ProxyGrantsOfEnrollment's). Each answers policy.ErrPolicyStale, writes no grant.revoked
// row and leaves the grant live: the fence comes before every end.
//
// current_invalid_candidate is the current process: its grant's requesters list no longer lists
// the session, and its release, held at its fenced transaction's first read by a transaction of
// the test's that holds the head, ends nothing while it waits, and once the head is let go commits
// the end under the head's lock and answers ErrGrantNotLive. current_valid_reuse is the current
// process reusing a valid grant: it writes no request, record, event, grant, decision or audit row.
func TestAStaleReplicaCannotEndANewPolicyGrant(t *testing.T) {
	t.Parallel()
	rows := staleEndRows()
	calls, fencedCallers := grantEndCalls(t)
	if !maps.Equal(calls, policyGrantEnds) {
		t.Fatalf("the package's grant ends are %v; want the ones policyGrantEnds lists, %v: a function that ends a grant for the policy goes in the table with a row of this test that drives it through a process behind the head", calls, policyGrantEnds)
	}
	for call := range policyGrantEnds {
		// endFenced's own end is reached through each function that calls it.
		drives := func(row staleEndRow) bool {
			return row.call == call || call == "policy_fence.go:endFenced" && fencedCallers[row.call]
		}
		if !slices.ContainsFunc(rows, drives) {
			t.Errorf("no row drives %s through a process behind the head", call)
		}
	}
	for _, row := range rows {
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
		got, err := m.Create(t.Context(), enr, signRequest(t, m, key, "read it again", "AUTO_TOKEN"), "")
		if err != nil || got.ID != requestID || got.GrantID == nil || *got.GrantID != grantID {
			t.Fatalf("the ask = %+v, %v; want request %s's live grant %s back", got, err, requestID, grantID)
		}
		if after := committedOf(t, m); after != before {
			t.Fatalf("the reuse committed rows: %+v before, %+v after; want none", before, after)
		}
	})
}
