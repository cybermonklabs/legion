package requests

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// listedRows is pageRows with a token of the profile, handed out as value says, held by GitHub to
// repositories: all of the installation's where none is given.
func listedRows(t *testing.T, value string, repositories []string, texts ...string) policyrev.Rows {
	t.Helper()
	rows := pageRows(t, false, texts...)
	github, err := json.Marshal(policy.GitHubBlock{
		Accounts: []string{"acme"}, Repositories: repositories, Permissions: map[string]string{"metadata": "read"}, Value: value,
	})
	if err != nil {
		t.Fatal(err)
	}
	rows.Profiles[0].GitHub = github
	return rows
}

// rawRows is listedRows with the profile behind no proxy, so a release hands its token to the session.
func rawRows(t *testing.T, repositories []string, texts ...string) policyrev.Rows {
	t.Helper()
	rows := listedRows(t, githubname.ValueToken, repositories, texts...)
	rows.Profiles[0].ProxyKind = ""
	legacy := maps.Clone(rows.Credentials[0].Attributes.Legacy)
	delete(legacy, policy.TagProxy)
	rows.Credentials[0].Attributes.Legacy = legacy
	return rows
}

// rawPermit gives the profile's grant at kind where the token reaches repository.
func rawPermit(kind, repository string) string {
	return `permit (principal, action == Action::"use", resource == Profile::"` + pageProfile + `") when { context.decision == "` + kind +
		`" && context.target has repository && context.target.repository == GitHubRepository::"` + repository + `" };`
}

// TestATokenHeldToRepositoriesIsGrantedByAPolicyOnEach: a session asks for a token that will be its
// own, under policies that permit by repository. It gets the token where each repository the token
// reaches is permitted, waits for a person where one needs a person, and is refused where one is not
// permitted, with that repository named. A token for every repository is given by no such policy.
//
// The grant is held to the same rule at each release: once the policy stops permitting one of the two
// repositories, the next release ends it, and says at which.
//
// It fails under the source mutants requests-token-asked-with-no-repository and
// requests-token-takes-the-loosest-answer.
func TestATokenHeldToRepositoriesIsGrantedByAPolicyOnEach(t *testing.T) {
	t.Parallel()
	const widgets, gadgets = "acme/widgets", "acme/gadgets"
	atWidgets, atGadgets := rawPermit(policy.Automatic, widgets), rawPermit(policy.Automatic, gadgets)
	refusedAtGadgets := pageProfile + ": " + policy.ReasonNoPolicyPermits + " at " + gadgets
	for _, row := range []struct {
		name          string
		repositories  []string
		texts         []string
		state, detail string
	}{
		{"two repositories, both permitted", []string{widgets, gadgets}, []string{atWidgets, atGadgets}, "granted", ""},
		{"two repositories, only one permitted", []string{widgets, gadgets}, []string{atWidgets}, "denied", refusedAtGadgets},
		{"two repositories, a person needed at one", []string{widgets, gadgets}, []string{atWidgets, rawPermit("person", gadgets)}, "pending", ""},
		{"the permitted repository alone", []string{widgets}, []string{atWidgets}, "granted", ""},
		{"another repository alone", []string{gadgets}, []string{atWidgets}, "denied", refusedAtGadgets},
		{"every repository", nil, []string{atWidgets, atGadgets}, "denied", pageProfile + ": " + policy.ReasonNoPolicyPermits},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, source, enrollmentID, key := pageMachine(t, rawRows(t, row.repositories, row.texts...))
			asked, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "WIDGETS-12 reads the metadata", pageProfile), "")
			if err != nil {
				t.Fatal(err)
			}
			if asked.State != row.state || deref(asked.Detail) != row.detail {
				t.Fatalf("the request is %s, %q; want it %s, %q", asked.State, deref(asked.Detail), row.state, row.detail)
			}
			if row.state != "granted" {
				return
			}
			release, err := m.Values(t.Context(), *asked.GrantID, enrollmentID, ReleaseCall{})
			if err != nil || release.Airlock != nil || release.Values[pageProfile] == "" {
				t.Fatalf("the release behind the airlock: %t, holding a token: %t, %v; want the token itself", release.Airlock != nil, release.Values[pageProfile] != "", err)
			}
			if len(row.repositories) != 2 {
				return
			}
			source.commitRows(t, m, rawRows(t, row.repositories, atWidgets))
			if _, err := m.Policy.AtHeadRevision(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, err = m.Values(t.Context(), *asked.GrantID, enrollmentID, ReleaseCall{})
			if !errors.Is(err, ErrGrantNotLive) || !strings.Contains(err.Error(), "at "+gadgets) {
				t.Errorf("the release once %s is no longer permitted = %v; want the grant ended, naming it", gadgets, err)
			}
			var ended bool
			if err := m.Store.Pool.QueryRow(t.Context(), `select revoked_at is not null from grants where id=$1`, *asked.GrantID).Scan(&ended); err != nil || !ended {
				t.Errorf("the grant's row is ended: %t (%v); want it ended for good", ended, err)
			}
		})
	}
}

// mintsFor gives m a GitHub stand-in of its own, and answers a read of the repositories each token
// minted there was asked for, in order.
func mintsFor(t *testing.T, m *Machine) func() [][]string {
	t.Helper()
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(github.Close)
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"acme": 7}, Repositories: map[string][]string{"acme": {"gadgets", "tools", "widgets"}},
		Permissions: map[string]map[string]string{"acme": {"metadata": "read"}},
	})
	github.AnswerWith(stand.Answer)
	app := secrets.GitHubApp{Base: github.URL(), Listings: &secrets.InstallationListings{}}
	m.Minters = map[string]TypeMinter{policy.TypeGitHubApp: {Mint: app.Mint, Metadata: app.Metadata}}
	return func() [][]string {
		var asked [][]string
		for _, call := range stand.Calls() {
			if call.Method == http.MethodPost && strings.HasSuffix(call.Path, "/access_tokens") {
				asked = append(asked, call.AskedRepositories)
			}
		}
		return asked
	}
}

// TestATargetedTokenIsDecidedWhereItReaches: the profile lists two repositories and a policy permits
// one of them. A request that narrows its token to that one is decided there alone. Each token minted
// for it names that repository and no other, at the first release and at a later one, and each release
// is decided at it too: a new forbid on the other repository changes nothing, and the end of the
// permit ends the grant. A request for the other repository, for the account, or for no target is
// refused, with the repository named that the token would reach. A target outside the list is refused
// as a target.
//
// It fails under the source mutants requests-token-release-forgets-its-target, where a release is
// decided and minted for the whole profile, and requests-token-minted-past-its-target, where only the
// mint is.
func TestATargetedTokenIsDecidedWhereItReaches(t *testing.T) {
	t.Parallel()
	const widgets, gadgets, location = "acme/widgets", "acme/gadgets", "https://github.com/"
	atWidgets, atGadgets := rawPermit(policy.Automatic, widgets), rawPermit(policy.Automatic, gadgets)
	both := []string{widgets, gadgets}
	refusedAtGadgets := pageProfile + ": " + policy.ReasonNoPolicyPermits + " at " + gadgets
	for _, row := range []struct {
		name, target string // the target after location, and "" for none
		texts        []string
		state        string // "" for a request refused for its target
		detail       string
	}{
		{"the repository permitted", widgets, []string{atWidgets}, "granted", ""},
		{"its name in another case", "acme/Widgets", []string{atWidgets}, "granted", ""},
		{"the repository where a person decides", widgets, []string{rawPermit("person", widgets)}, "pending", ""},
		{"the other repository", gadgets, []string{atWidgets}, "denied", refusedAtGadgets},
		{"the account alone, whose token reaches both", "acme", []string{atWidgets}, "denied", refusedAtGadgets},
		{"no target", "", []string{atWidgets}, "denied", refusedAtGadgets},
		{"a repository outside the list", "acme/tools", []string{atWidgets, atGadgets}, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, source, enrollmentID, key := pageMachine(t, rawRows(t, both, row.texts...))
			mints := mintsFor(t, m)
			var locations []string
			if row.target != "" {
				locations = []string{location + row.target}
			}
			asked, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signTargetRequest(t, m, key, pageProfile, locations...), "")
			if row.state == "" {
				if !errors.Is(err, ErrTargetRefused) || len(mints()) != 0 {
					t.Fatalf("the request is answered %+v, %v, with %d tokens minted; want %v and none", asked, err, len(mints()), ErrTargetRefused)
				}
				return
			}
			if err != nil || asked.State != row.state || deref(asked.Detail) != row.detail {
				t.Fatalf("the request is %s, %q (%v); want it %s, %q", asked.State, deref(asked.Detail), err, row.state, row.detail)
			}
			if row.state == "denied" {
				if len(mints()) != 0 {
					t.Fatalf("the refused request minted tokens for %v", mints())
				}
				return
			}
			grantID := deref(asked.GrantID)
			if row.state == "pending" {
				target := record.Target{Account: "acme", Repositories: []string{"widgets"}}
				narrowed, _, _, err := m.JudgePolicy(t.Context(), enrollmentID, pageProfile, target)
				whole, _, _, wholeErr := m.JudgePolicy(t.Context(), enrollmentID, pageProfile, record.Target{})
				if err != nil || wholeErr != nil || narrowed.Outcome != policy.Approval || whole.Outcome != policy.Deny {
					t.Fatalf("the judge reads %+v (%v) for the target and %+v (%v) for the whole profile; want an approval and a deny", narrowed, err, whole, wholeErr)
				}
				decision, err := m.ApplyDecision(t.Context(), *asked.RecordID, true, cedarOwner)
				if err != nil || decision.State != "granted" {
					t.Fatalf("the owner's approval = %+v, %v; want a grant", decision, err)
				}
				grantID = decision.GrantID
			}
			release := func(when string) {
				t.Helper()
				before := len(mints())
				released, err := m.Values(t.Context(), grantID, enrollmentID, ReleaseCall{})
				if err != nil || released.Airlock != nil || released.Values[pageProfile] == "" {
					t.Fatalf("%s the release is behind the airlock: %t, holding a token: %t, %v; want the token itself", when, released.Airlock != nil, released.Values[pageProfile] != "", err)
				}
				if minted := mints()[before:]; len(minted) != 1 {
					t.Fatalf("%s the release minted %d tokens; want one of its own", when, len(minted))
				}
			}
			release("at first")
			forbidGadgets := `forbid (principal, action == Action::"use", resource == Profile::"` + pageProfile +
				`") when { context.target has repository && context.target.repository == GitHubRepository::"` + gadgets + `" };`
			source.commitRows(t, m, rawRows(t, both, append(slices.Clone(row.texts), forbidGadgets)...))
			if _, err := m.Policy.AtHeadRevision(t.Context()); err != nil {
				t.Fatal(err)
			}
			release("with a forbid on the repository it does not reach,")
			for _, repositories := range mints() {
				if !slices.Equal(repositories, []string{"widgets"}) {
					t.Errorf("a token was minted for the repositories %v; want widgets alone, in each of %v", repositories, mints())
				}
			}

			source.commitRows(t, m, rawRows(t, both, atGadgets))
			if _, err := m.Policy.AtHeadRevision(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Values(t.Context(), grantID, enrollmentID, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || !strings.Contains(err.Error(), "at "+widgets) {
				t.Errorf("the release once %s is no longer permitted = %v; want the grant ended, naming it", widgets, err)
			}
		})
	}
}

// TestTheFieldIsDecidedWhereItsTokenReaches: an earlier client asks with the github_app field for a
// profile behind the proxy that lists two repositories. The release hands it the token itself, so a
// forbid on one of the two, on the profile's use or on the field, refuses a token that reaches it and
// names it. A token narrowed to the other is handed over and minted for that one alone, until a forbid
// reaches it as well.
//
// Its control is the source mutant requests-field-token-asked-with-no-repository. The last row holds the
// refusals to their repository: a forbid on one the profile does not list changes nothing.
func TestTheFieldIsDecidedWhereItsTokenReaches(t *testing.T) {
	t.Parallel()
	const widgets, gadgets = "acme/widgets", "acme/gadgets"
	onField := `action == Action::"app-field", resource == Credential::"` + pageApp + `"`
	onUse := `action == Action::"use", resource == Profile::"` + pageProfile + `"`
	rows := func(t *testing.T, on, forbidden string) policyrev.Rows {
		t.Helper()
		return listedRows(t, githubname.ValueInstallations, []string{gadgets, widgets}, pagePermit(policy.Automatic),
			`permit (principal, `+onField+`) when { context.decision == "automatic" };`,
			`forbid (principal, `+on+`) when { context.target has repository && context.target.repository == GitHubRepository::"`+forbidden+`" };`)
	}
	for _, action := range []struct{ name, on string }{{"use", onUse}, {"app-field", onField}} {
		for _, row := range []struct {
			name         string
			repositories []string // what the field names of the account, and all of it for none
			forbidden    string
			handed       []string // what the token is minted for, and nil for a refusal
		}{
			{"both repositories", nil, gadgets, nil},
			{"the forbidden repository", []string{"gadgets"}, gadgets, nil},
			{"the other repository", []string{"widgets"}, gadgets, []string{"widgets"}},
			{"both repositories, with a third forbidden", nil, "acme/tools", []string{"gadgets", "widgets"}},
		} {
			t.Run("a forbid on "+action.name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				m, source, enrollmentID, key := pageMachine(t, rows(t, action.on, row.forbidden))
				mints := mintsFor(t, m)
				narrowing := GitHubAppNarrowing{Owner: "acme", Repositories: row.repositories}
				asked, err := m.CreateNarrowed(t.Context(), fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "WIDGETS-12 reads the metadata", pageApp), "", narrowing, "")
				if row.handed == nil {
					if !errors.Is(err, ErrGitHubAppFieldRefused) || !strings.Contains(err.Error(), gadgets) || len(mints()) != 0 {
						t.Fatalf("the field is answered %+v, %v, with %d tokens minted; want it refused, naming %s, and none", asked, err, len(mints()), gadgets)
					}
					return
				}
				if err != nil || asked.GrantID == nil {
					t.Fatalf("the field is answered %+v, %v; want a grant at once", asked, err)
				}
				released, err := m.ValuesNarrowed(t.Context(), *asked.GrantID, enrollmentID, ReleaseCall{}, narrowing)
				if err != nil || released.Airlock != nil || released.Values[pageApp] == "" {
					t.Fatalf("the release is behind the airlock: %t, holding a token: %t, %v; want the token itself", released.Airlock != nil, released.Values[pageApp] != "", err)
				}
				if minted := mints(); len(minted) != 1 || !slices.Equal(minted[0], row.handed) {
					t.Fatalf("the release minted tokens for %v; want one, for %v", minted, row.handed)
				}

				source.commitRows(t, m, rows(t, action.on, widgets))
				if _, err := m.Policy.AtHeadRevision(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err := m.ValuesNarrowed(t.Context(), *asked.GrantID, enrollmentID, ReleaseCall{}, narrowing); err == nil || !strings.Contains(err.Error(), widgets) || len(mints()) != 1 {
					t.Errorf("the release under a forbid on %s = %v, with %d tokens minted; want it refused, naming it, and no second token", widgets, err, len(mints()))
				}
			})
		}
	}
}

// TestEachReleaseOfAPlainTokenFollowsTheCommittedPolicy: a profile that hands out one plain token has no
// decision at each request, so the owner's policy reaches that token where the broker releases it. Another
// process has just committed a change, and this one still publishes the set from before it. The next
// release, to the session or to the airlock proxy, is decided at the committed revision: it is refused
// and ends the grant where the change withdrew the permit, though this process released the same token
// a moment ago, and it is made and recorded at the new revision where the permit stands.
//
// What a session does with a token it was handed is no release. Neither is a call that the proxy carries
// with a value it holds, but that call is a new use of its grant, admitted at the committed policy
// (TestEachProxiedCallIsAdmittedAtTheCommittedPolicy).
//
// One new token is outside this rule: where the proxy trades the federated token of an azure-login for an
// access token (proxy's exchangeToken and azureAccess), it reads no head, as before the policy store. The
// store holds no Azure name yet, so no committed policy speaks of one.
//
// Its control is the source mutant requests-release-ignores-the-head.
func TestEachReleaseOfAPlainTokenFollowsTheCommittedPolicy(t *testing.T) {
	t.Parallel()
	repositories := []string{"acme/widgets"}
	permit := pagePermit(policy.Automatic)
	for _, way := range []struct {
		name string
		rows func(t *testing.T, texts ...string) policyrev.Rows
		// release reports whether it answered the token.
		release func(t *testing.T, m *Machine, grantID, enrollmentID string) (bool, error)
	}{
		{"to the session", func(t *testing.T, texts ...string) policyrev.Rows {
			t.Helper()
			return rawRows(t, repositories, texts...)
		}, func(t *testing.T, m *Machine, grantID, enrollmentID string) (bool, error) {
			t.Helper()
			released, err := m.Values(t.Context(), grantID, enrollmentID, ReleaseCall{})
			return released.Values[pageProfile] != "", err
		}},
		{"to the proxy", func(t *testing.T, texts ...string) policyrev.Rows {
			t.Helper()
			return listedRows(t, githubname.ValueToken, repositories, texts...)
		}, func(t *testing.T, m *Machine, grantID, _ string) (bool, error) {
			t.Helper()
			values, _, err := m.AirlockValues(t.Context(), grantID)
			return values[pageProfile].Slots[SlotValue] != "", err
		}},
	} {
		for _, change := range []struct {
			name  string
			texts []string
			stays bool
		}{
			{"the permit withdrawn", nil, false},
			{"the permit kept beside a new one", []string{permit, pagePermit("person")}, true},
		} {
			t.Run(way.name+", "+change.name, func(t *testing.T) {
				t.Parallel()
				m, source, enrollmentID, key := pageMachine(t, way.rows(t, permit))
				mints := mintsFor(t, m)
				asked, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "WIDGETS-12 reads the metadata", pageProfile), "")
				if err != nil || asked.GrantID == nil {
					t.Fatalf("the request is answered %+v, %v; want a grant at once", asked, err)
				}
				grantID := *asked.GrantID
				if held, err := way.release(t, m, grantID, enrollmentID); err != nil || !held {
					t.Fatalf("the release at the head answers the token: %t, %v; want it", held, err)
				}
				minted := len(mints())

				moved := source.commitRows(t, m, way.rows(t, change.texts...))
				if published := m.Policy.Get().Head.Revision; published == moved {
					t.Fatalf("the process publishes revision %d already; this test rests on it being behind", published)
				}
				// A head nobody has validated refuses a release too. This one is validated, so its revision is
				// the one thing that holds the release back.
				if _, err := m.Store.Pool.Exec(t.Context(), `update policy_head set validated_revision = revision where singleton`); err != nil {
					t.Fatal(err)
				}
				held, err := way.release(t, m, grantID, enrollmentID)
				used := grantUsedDetails(t, m, grantID)
				if change.stays {
					atHead := slices.ContainsFunc(used, func(row map[string]any) bool {
						return row["policy_revision"] == policyrev.Head{Revision: moved}.RevisionString()
					})
					if err != nil || !held || len(used) != 2 || !atHead {
						t.Fatalf("the release answers the token: %t, %v, with grant.used rows %+v; want it, and a second row at revision %d", held, err, used, moved)
					}
					return
				}
				if held || !errors.Is(err, ErrGrantNotLive) {
					t.Fatalf("the release once the committed policy withdrew the permit answers the token: %t, %v; want ErrGrantNotLive and no token", held, err)
				}
				if len(used) != 1 || len(mints()) != minted {
					t.Errorf("the refused release left %d grant.used rows and minted %d tokens; want the first release's one row and none", len(used), len(mints())-minted)
				}
				if by, ends := endedForGood(t, m, grantID); by != GrantEndedActor || ends != 1 {
					t.Errorf("the grant is ended by %q, %d times; want once, by %s", by, ends, GrantEndedActor)
				}
			})
		}
	}
}

// TestEachProxiedCallIsAdmittedAtTheCommittedPolicy: the proxy holds a token of a grant, and another
// process commits a policy change this one is told nothing of. The read that admits the next call, of the
// connection's own grant or of another grant of its session, finds the change in the statement it makes
// anyway and brings this process to the committed revision. The version the held token was read under is
// then no longer the live one, which is what makes the proxy run the release checks before it spends the
// token (its valuesFor): they end the grant where the change withdrew the permit, and pass where it stands.
//
// Where this process cannot use the head, or the database does not answer, the call is refused and the
// grant is left live, since nothing was decided about it. Only the first is said to be stale. Calls that
// find the change at once are all admitted at it, also while the secret store is away and nobody has
// validated the new head: a change of the policy rows is taken from the database alone.
//
// Its controls are the source mutants requests-held-call-ignores-the-head and
// requests-enrollment-read-ignores-the-head.
func TestEachProxiedCallIsAdmittedAtTheCommittedPolicy(t *testing.T) {
	t.Parallel()
	repositories := []string{"acme/widgets"}
	permit := pagePermit(policy.Automatic)
	for _, read := range []struct {
		name string
		// admit answers the grant the read admits a call of.
		admit func(t *testing.T, m *Machine, password, enrollmentID string) (string, error)
	}{
		{"of the connection's own grant", func(t *testing.T, m *Machine, password, _ string) (string, error) {
			t.Helper()
			conn, err := m.AirlockConnection(t.Context(), password)
			return conn.GrantID, err
		}},
		{"of another grant of the session", func(t *testing.T, m *Machine, _, enrollmentID string) (string, error) {
			t.Helper()
			conns, err := m.ProxyGrantsOfEnrollment(t.Context(), enrollmentID, "", []string{pageProfile})
			if err != nil || len(conns) != 1 {
				return "", err
			}
			return conns[0].GrantID, nil
		}},
	} {
		// open is a grant whose token the proxy holds, read under the policy version it answers.
		open := func(t *testing.T) (m *Machine, source *ghrRows, admit func() (string, error), grantID, version string) {
			t.Helper()
			m, source, enrollmentID, key := pageMachine(t, listedRows(t, githubname.ValueToken, repositories, permit))
			asked, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "WIDGETS-12 reads the metadata", pageProfile), "")
			if err != nil || asked.GrantID == nil {
				t.Fatalf("the request is answered %+v, %v; want a grant at once", asked, err)
			}
			release, err := m.Values(t.Context(), *asked.GrantID, enrollmentID, ReleaseCall{})
			if err != nil || release.Airlock == nil {
				t.Fatalf("the release is behind the airlock: %t, %v; want it there", release.Airlock != nil, err)
			}
			if _, version, err = m.AirlockValues(t.Context(), *asked.GrantID); err != nil {
				t.Fatalf("the proxy's read of the token: %v", err)
			}
			admit = func() (string, error) {
				t.Helper()
				return read.admit(t, m, release.Airlock.ProxyPassword, enrollmentID)
			}
			if admitted, err := admit(); err != nil || admitted != *asked.GrantID || m.PolicyVersion() != version {
				t.Fatalf("a call at the head is admitted for grant %q, %v, with the held token's version live: %t; want grant %s and the token usable", admitted, err, m.PolicyVersion() == version, *asked.GrantID)
			}
			return m, source, admit, *asked.GrantID, version
		}
		for _, change := range []struct {
			name  string
			texts []string
			stays bool
		}{
			{"the permit withdrawn", nil, false},
			{"the permit kept beside a new one", []string{permit, pagePermit("person")}, true},
		} {
			t.Run(read.name+", "+change.name, func(t *testing.T) {
				t.Parallel()
				m, source, admit, grantID, version := open(t)
				moved := source.commitRows(t, m, listedRows(t, githubname.ValueToken, repositories, change.texts...))
				if published := m.Policy.Get().Head.Revision; published == moved {
					t.Fatalf("the process publishes revision %d already; this test rests on it being behind", published)
				}
				if _, err := m.Store.Pool.Exec(t.Context(), `update policy_head set validated_revision = revision where singleton`); err != nil {
					t.Fatal(err)
				}
				admitted, err := admit()
				if published := m.Policy.Get().Head.Revision; err != nil || admitted != grantID || published != moved || m.PolicyVersion() == version {
					t.Fatalf("the call after the change is admitted for grant %q, %v, with revision %d published and the held token's version live: %t; want grant %s, revision %d and that version gone",
						admitted, err, published, m.PolicyVersion() == version, grantID, moved)
				}
				_, _, err = m.AirlockValues(t.Context(), grantID)
				if change.stays {
					if err != nil {
						t.Fatalf("the release checks after a change that kept the permit = %v; want them to pass", err)
					}
					return
				}
				if !errors.Is(err, ErrGrantNotLive) {
					t.Fatalf("the release checks after the permit was withdrawn = %v; want ErrGrantNotLive", err)
				}
				if by, ends := endedForGood(t, m, grantID); by != GrantEndedActor || ends != 1 {
					t.Errorf("the grant is ended by %q, %d times; want once, by %s", by, ends, GrantEndedActor)
				}
			})
		}
		t.Run(read.name+", a head this process cannot reach", func(t *testing.T) {
			t.Parallel()
			m, source, admit, grantID, _ := open(t)
			loader := policytest.Loader(m.Secrets.(*memory.Store))
			loader.Profiles, loader.Policies = policytest.Profiles(t, policytest.NextGeneration(t, m.Policy, cedarKindsOnly())), source
			policytest.Bound(t, loader, m.Store, nil)
			if admitted, err := admit(); !errors.Is(err, policy.ErrPolicyStale) || errors.Is(err, ErrGrantNotLive) || admitted != "" {
				t.Errorf("a call behind another process's raise is admitted for grant %q, %v; want ErrPolicyStale, and nothing said of the grant", admitted, err)
			}
			var live bool
			if err := m.Store.Pool.QueryRow(t.Context(), `select revoked_at is null from grants where id=$1`, grantID).Scan(&live); err != nil || !live {
				t.Errorf("the grant is live after that refusal: %t, %v; want it left as it was", live, err)
			}
		})
		t.Run(read.name+", a database that does not answer", func(t *testing.T) {
			t.Parallel()
			m, _, admit, _, _ := open(t)
			m.Store.Pool.Close()
			if admitted, err := admit(); err == nil || errors.Is(err, policy.ErrPolicyStale) || errors.Is(err, ErrGrantNotLive) || admitted != "" {
				t.Errorf("a call with the database away is admitted for grant %q, %v; want an error that says neither stale nor ended", admitted, err)
			}
		})
		t.Run(read.name+", many calls at once with the secret store away", func(t *testing.T) {
			t.Parallel()
			m, source, admit, grantID, _ := open(t)
			moved := source.commitRows(t, m, listedRows(t, githubname.ValueToken, repositories, permit, pagePermit("person")))
			m.Secrets.(*memory.Store).Fail("list", errors.New("fixture: the secret store is away"))
			const calls = 8
			answers := make(chan error, calls)
			for range calls {
				go func() {
					admitted, err := admit()
					if err == nil && admitted != grantID {
						err = errors.New("admitted for grant " + admitted)
					}
					answers <- err
				}()
			}
			for range calls {
				if err := <-answers; err != nil {
					t.Errorf("one of the calls = %v; want it admitted for grant %s", err, grantID)
				}
			}
			if published := m.Policy.Get().Head.Revision; published != moved {
				t.Errorf("the calls left revision %d published; want the committed %d", published, moved)
			}
		})
	}
}

// TestAnAdmissionReadFollowsEveryPolicyChange: another process commits a policy change each time the
// admission read of a proxied call has caught up with the one before. The read runs again under each
// and answers under the last, so no number of changes refuses a call, and none of them lists the
// secret store.
//
// Its control is the source mutant requests-admission-takes-one-change.
func TestAnAdmissionReadFollowsEveryPolicyChange(t *testing.T) {
	t.Parallel()
	permits := []string{pagePermit(policy.Automatic), pagePermit("person")}
	rows := func(texts ...string) policyrev.Rows {
		return listedRows(t, githubname.ValueToken, []string{"acme/widgets"}, texts...)
	}
	m, source, _, _ := pageMachine(t, rows(permits[:1]...))
	const changes = 5
	reads, head, lists := 0, m.Policy.Get().Head.Revision, fixtureStore(m).Calls("list")
	admittedAt, err := admitted(t.Context(), m, func(_ context.Context, set *policy.Set) (int64, error) {
		if reads++; reads <= changes {
			// One permit and two in turn, so that each change is one.
			head = source.commitRows(t, m, rows(permits[:1+reads%2]...))
		}
		if set.Head.Revision != head {
			return 0, errAdmissionBehind
		}
		return set.Head.Revision, nil
	})
	if err != nil || admittedAt != head || reads != changes+1 {
		t.Errorf("after %d changes during the read it answers revision %d in %d reads, %v; want the last, %d, in %d", changes, admittedAt, reads, err, head, changes+1)
	}
	if got := fixtureStore(m).Calls("list") - lists; got != 0 {
		t.Errorf("the read listed the secret store %d times; want none, for changes of the policy rows alone", got)
	}
}

// TestTheCommittedPolicyHoldsOnlyACallItDecides: another revision at the head holds a proxied call back
// only for a name the committed policy decides: one its rows decide, or a GitHub App once the conversion
// that moves them is recorded. Before that conversion, and for a conversion of other names, a raise by
// another process changes nothing for a held value, and a stored value's name keeps the path from
// before the conversion.
//
// Its controls are the source mutants requests-held-call-compared-before-a-conversion,
// requests-held-call-counts-any-conversion and requests-held-call-misses-an-unread-conversion.
func TestTheCommittedPolicyHoldsOnlyACallItDecides(t *testing.T) {
	t.Parallel()
	set := &policy.Set{Head: policyrev.Head{Revision: 4}, Secrets: map[string]policy.Secret{pageProfile: {}, "STORED": {}}}
	app := map[string]AirlockGrantName{pageProfile: {Type: policy.TypeGitHubApp}}
	unread := map[string]AirlockGrantName{"ADDED_SINCE": {}}
	for _, row := range []struct {
		name      string
		committed committedPolicy
		names     map[string]AirlockGrantName
		ahead     bool
	}{
		{"a conversion this process has not read", committedPolicy{revision: 5, conversions: []string{policyrev.AppConversionName}}, app, true},
		{"another revision before any conversion", committedPolicy{revision: 5}, app, false},
		{"a conversion of other names", committedPolicy{revision: 5, conversions: []string{"stored-credentials"}}, app, false},
		{"a stored value's name", committedPolicy{revision: 5, conversions: []string{policyrev.AppConversionName}}, map[string]AirlockGrantName{"STORED": {}}, false},
		{"a name this process does not serve", committedPolicy{revision: 5, conversions: []string{policyrev.AppConversionName}}, unread, true},
		{"a name this process does not serve, before any conversion", committedPolicy{revision: 5}, unread, false},
		{"the revision this process publishes", committedPolicy{revision: 4, conversions: []string{policyrev.AppConversionName}}, app, false},
	} {
		if got := row.committed.ahead(set, row.names); got != row.ahead {
			t.Errorf("%s: ahead = %t; want %t", row.name, got, row.ahead)
		}
		if got := row.committed.covers(set, row.names); got != (row.ahead || row.name == "the revision this process publishes") {
			t.Errorf("%s: covers = %t; want %t", row.name, got, !got)
		}
	}
}
