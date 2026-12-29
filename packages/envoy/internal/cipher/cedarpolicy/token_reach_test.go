package cedarpolicy_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

const (
	widgetsRepository = "acme/widgets"
	gadgetsRepository = "acme/gadgets"
)

// listing is rows with the profile's token held to repositories, all of its installation's where none
// is given, and with texts for its policies where any is given.
func listing(t *testing.T, rows policyrev.Rows, repositories []string, texts ...string) policyrev.Rows {
	t.Helper()
	github, err := json.Marshal(policy.GitHubBlock{
		Accounts: []string{"acme"}, Repositories: repositories, Permissions: map[string]string{"metadata": "read"}, Value: "token",
	})
	if err != nil {
		t.Fatal(err)
	}
	rows.Profiles = slices.Clone(rows.Profiles)
	rows.Profiles[0].GitHub = github
	if len(texts) == 0 {
		return rows
	}
	rows.Policies = nil
	for i, text := range texts {
		effect := "permit"
		if text[:6] == "forbid" {
			effect = "forbid"
		}
		rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "team/" + string(rune('a'+i)), Effect: effect, Text: text})
	}
	return rows
}

// useAt is one policy on the profile's use, at kind where one is given, for requests of repository. A
// permit of the judge's carries the bound the annotation rules ask of it.
func useAt(effect, kind, repository string) string {
	condition, annotation := `context.target has repository && context.target.repository == GitHubRepository::"`+repository+`"`, ""
	if kind != "" {
		condition = `context.decision == "` + kind + `" && ` + condition
	}
	if kind == "judge" {
		condition, annotation = `context.lifetime <= duration("900s") && `+condition, `@judgeSeconds("900") `
	}
	return annotation + effect + ` (principal, action == Action::"use", resource == Profile::"WIDGETS_READ") when { ` + condition + ` };`
}

// TestAListedTokenIsDecidedAtEachRepository: the grant of a token that goes to the session, and that
// GitHub holds to listed repositories, gets the strictest answer of those repositories, and a refusal
// names the repository it is for. The github_app field hands over the token of a profile behind the
// proxy too, so its grant is decided the same way. Where GitHub holds the token to no list, or the proxy
// holds it, the grant is one question with an empty target, which a policy on a repository does not
// answer.
func TestAListedTokenIsDecidedAtEachRepository(t *testing.T) {
	t.Parallel()
	const automatic, judge, person = policy.Automatic, "judge", "person"
	both, whole := []string{widgetsRepository, gadgetsRepository}, policy.Token{}
	everywhere := `permit (principal, action == Action::"use", resource == Profile::"WIDGETS_READ") when { context.decision == "automatic" };`
	atWidgets, notGadgets := useAt("permit", automatic, widgetsRepository), useAt("forbid", "", gadgetsRepository)
	narrowed := func(handed bool, repositories ...string) policy.Token {
		return policy.Token{Narrowed: record.Target{Account: "acme", Repositories: repositories}, Handed: handed}
	}
	for _, row := range []struct {
		name         string
		repositories []string
		kind         string // the proxy kind the profile is behind
		token        policy.Token
		texts        []string
		want         string // the kind that gives the grant, and "" for a refusal
		at           string // the repository a refusal names
		policies     []string
	}{
		{"two repositories, both permitted", both, "", whole, []string{atWidgets, useAt("permit", automatic, gadgetsRepository)}, automatic, "", []string{"team/a", "team/b"}},
		{"two repositories, only one permitted", both, "", whole, []string{atWidgets}, "", gadgetsRepository, nil},
		{"two repositories, a person needed at one", both, "", whole, []string{atWidgets, useAt("permit", person, gadgetsRepository)}, person, "", []string{"team/b"}},
		{"two repositories, the judge needed at one", both, "", whole, []string{atWidgets, useAt("permit", judge, gadgetsRepository)}, judge, "", []string{"team/b"}},
		{"two repositories, the judge at one and a person at the other", both, "", whole,
			[]string{useAt("permit", judge, widgetsRepository), useAt("permit", person, gadgetsRepository)}, person, "", []string{"team/b"}},
		{"the permitted repository alone", []string{widgetsRepository}, "", whole, []string{atWidgets}, automatic, "", []string{"team/a"}},
		{"another repository alone", []string{gadgetsRepository}, "", whole, []string{atWidgets}, "", gadgetsRepository, nil},
		{"a forbid on one of two that a wide permit gives", both, "", whole, []string{everywhere, notGadgets}, "", gadgetsRepository, []string{"team/b"}},
		{"a forbid on a repository the token does not reach", []string{widgetsRepository}, "", whole, []string{everywhere, notGadgets}, automatic, "", []string{"team/a"}},
		{"every repository of the installation", nil, "", whole, []string{atWidgets}, "", "", nil},

		{"two repositories, narrowed to the one permitted", both, "", narrowed(false, "Widgets"), []string{atWidgets}, automatic, "", []string{"team/a"}},
		{"two repositories, narrowed to the other", both, "", narrowed(false, "gadgets"), []string{atWidgets}, "", gadgetsRepository, nil},
		{"two repositories, narrowed to their account alone", both, "", narrowed(false), []string{atWidgets}, "", gadgetsRepository, nil},
		{"two repositories, narrowed to one outside the list, which narrows nothing", both, "", narrowed(false, "tools"), []string{atWidgets}, "", gadgetsRepository, nil},

		{"behind the proxy, permitted by repository alone", both, "github", whole, []string{atWidgets}, "", "", nil},
		{"behind the proxy, one of two forbidden", both, "github", whole, []string{everywhere, notGadgets}, automatic, "", []string{"team/a"}},
		{"behind the proxy, handed over by the field, one of two forbidden", both, "github", narrowed(true), []string{everywhere, notGadgets}, "", gadgetsRepository, []string{"team/b"}},
		{"behind the proxy, handed over by the field for the other", both, "github", narrowed(true, "widgets"), []string{everywhere, notGadgets}, automatic, "", []string{"team/a"}},
		{"behind the proxy, handed over by the field for every repository", nil, "github", narrowed(true), []string{everywhere, notGadgets}, automatic, "", []string{"team/a"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rows := listing(t, convertedWidgets(t, 0, 0), row.repositories, row.texts...)
			rows.Profiles[0].ProxyKind = row.kind
			snapshot, err := cedarpolicy.NewSnapshot(1, rows)
			if err != nil {
				t.Fatal(err)
			}
			got, err := snapshot.Decide(policy.ActionUse, "WIDGETS_READ", widgetsOwnerSession, policy.Lifetime{Seconds: 600}, policy.Target{Token: row.token}, true, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.Kind != row.want || got.Repository != row.at || (got.Outcome == policy.Deny) != (row.want == "") || !slices.Equal(got.Policies, row.policies) {
				t.Errorf("the grant is answered %+v; want kind %q by %v, refused at %q", got, row.want, row.policies, row.at)
			}
		})
	}
}

// TestAListedTokenIsWithheldByItsOwnCredential: WIDGETS_APP is superseded, so its name is now a profile
// of NEW_APP. The token of its own profile is decided at each repository that it reaches, and there it is
// withheld with that profile, and not with a name of NEW_APP.
func TestAListedTokenIsWithheldByItsOwnCredential(t *testing.T) {
	t.Parallel()
	both := []string{gadgetsRepository, widgetsRepository}
	unlessWithheld := func(repository string) string {
		return strings.Replace(useAt("permit", policy.Automatic, repository), " };", " && !context.withheld };", 1)
	}
	rows := listing(t, convertedWidgets(t, 0, 0), both, unlessWithheld(gadgetsRepository), unlessWithheld(widgetsRepository))
	rows.Credentials = append(rows.Credentials, policyrev.CredentialRow{Name: "NEW_APP", StoreID: "store/new", Attributes: rows.Credentials[0].Attributes})
	rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{Name: "WIDGETS_APP", Credential: "NEW_APP"})
	snapshot, err := cedarpolicy.NewSnapshot(1, rows)
	if err != nil {
		t.Fatal(err)
	}
	if at := snapshot.DecidedAtForTest(policy.ActionUse, "WIDGETS_READ", policy.Target{}); !slices.Equal(at, both) {
		t.Fatalf("the token is decided at %v; want %v", at, both)
	}
	for withheld, want := range map[string]string{"WIDGETS_READ": policy.Deny, "WIDGETS_APP": policy.Automatic, "NEW_APP": policy.Automatic} {
		requester := widgetsOwnerSession
		requester.Withheld = []string{withheld}
		got, err := snapshot.Decide(policy.ActionUse, "WIDGETS_READ", requester, policy.Lifetime{Seconds: 600}, policy.Target{}, true, nil)
		if err != nil || got.Outcome != want {
			t.Errorf("withholding %s, the token is answered %+v, %v; want %s", withheld, got, err, want)
		}
	}
}

// TestAConvertedTokenIsAskedAboutOnce: no policy the conversion writes reads a repository. So for a
// converted profile that lists two repositories, each decision that hands its token to the session is
// still one question with an empty target: the use of a profile behind no proxy, the use the github_app
// field makes of one behind the proxy, and the app-field decision. Each answer is the one that question
// gets, for the owner and for a stranger, for a set time and until the session ends. The control is the
// same rows with one policy more on each action, which does read a repository.
func TestAConvertedTokenIsAskedAboutOnce(t *testing.T) {
	t.Parallel()
	handed := policy.Token{Handed: true}
	for _, ask := range []struct {
		name, kind string // kind is the proxy kind the profile is behind
		action     policy.Action
		resource   string
		target     policy.Target
		limit      string // the policy that reads a repository
	}{
		{"a profile behind no proxy", "", policy.ActionUse, "WIDGETS_READ", policy.Target{}, useAt("forbid", "", gadgetsRepository)},
		{"the field, for a profile behind the proxy", "github", policy.ActionUse, "WIDGETS_READ", policy.Target{Token: handed}, useAt("forbid", "", gadgetsRepository)},
		{"the app-field decision", "github", policy.ActionAppField, "WIDGETS_APP", policy.Target{Profile: "WIDGETS_READ", Token: handed},
			`forbid (principal, action == Action::"app-field", resource == Credential::"WIDGETS_APP") when { context.target has repository && context.target.repository == GitHubRepository::"` + gadgetsRepository + `" };`},
	} {
		t.Run(ask.name, func(t *testing.T) {
			t.Parallel()
			rows := listing(t, convertedWidgets(t, 0, 0), []string{gadgetsRepository, widgetsRepository})
			rows.Profiles[0].ProxyKind = ask.kind
			snapshot, err := cedarpolicy.NewSnapshot(1, rows)
			if err != nil {
				t.Fatal(err)
			}
			if at := snapshot.DecidedAtForTest(ask.action, ask.resource, ask.target); at != nil {
				t.Errorf("a converted token is decided at %v; want one question", at)
			}
			for _, requester := range []policy.Requester{widgetsOwnerSession, widgetsStranger} {
				for _, lifetime := range []policy.Lifetime{{Seconds: 3600}, untilSessionEnds} {
					one := snapshot.Compiled().Authorize(cedarpolicy.Request{Action: ask.action, Name: ask.resource, Requester: requester, Lifetime: lifetime})
					got, err := snapshot.Decide(ask.action, ask.resource, requester, lifetime, ask.target, false, nil)
					if err != nil || one.Err != nil || got.Kind != one.Kind || !reflect.DeepEqual(got.Policies, one.Policies) {
						t.Errorf("%s for %+v is answered %+v (%v); one question answers %+v", requester.Holder, lifetime, got, err, one)
					}
					if requester.Person && got.Kind != policy.Automatic {
						t.Errorf("the owner is answered %+v for %+v; want the token at once, or no permit was asked", got, lifetime)
					}
				}
			}

			rows.Policies = append(slices.Clone(rows.Policies), policyrev.PolicyRow{ID: "team/gadgets", Effect: "forbid", Text: ask.limit})
			limited, err := cedarpolicy.NewSnapshot(2, rows)
			if err != nil {
				t.Fatal(err)
			}
			if at := limited.DecidedAtForTest(ask.action, ask.resource, ask.target); !slices.Equal(at, []string{gadgetsRepository, widgetsRepository}) {
				t.Errorf("with a policy on a repository the token is decided at %v; want both that the profile lists", at)
			}
		})
	}
}

const widgetsOwner = "ada@example.com"

var (
	widgetsOwnerSession = policy.Requester{Holder: "person:" + widgetsOwner, Operator: widgetsOwner, Person: true}
	widgetsStranger     = policy.Requester{Holder: "enrollment:stranger"}
	untilSessionEnds    = policy.Lifetime{Session: true}
)

// convertedWidgets is what the conversion writes for WIDGETS_APP and its profile WIDGETS_READ, with
// the max-grant and judge tags given, on a deployment that answered the github_app field for that
// credential.
func convertedWidgets(t *testing.T, maxGrant time.Duration, judge uint32) policyrev.Rows {
	t.Helper()
	app := policy.Secret{Name: "WIDGETS_APP", Source: policy.TypeSource(policy.TypeGitHubApp, "store/widgets"), Owner: widgetsOwner, Tier: policy.TierAgent, GitHubOwners: "acme"}
	read := app
	read.Name, read.MaxGrant, read.Judge = "WIDGETS_READ", maxGrant, judge
	read.Profile = &policy.Profile{Name: read.Name, Source: app.Name, GitHub: &policy.GitHubBlock{
		Accounts: []string{"acme"}, Permissions: map[string]string{"pull_requests": "write"}, Value: "token",
	}}
	inputs := cedarconvert.Inputs{
		Set: policy.NewSet(map[string]policy.Secret{read.Name: read}), Sources: map[string]policy.Secret{app.Name: app},
		Owners: map[string]string{app.Name: widgetsOwner}, AppIDs: map[string]string{app.Name: "321"},
	}
	inputs.Legacy.FieldSecrets = []string{app.Name}
	change, err := cedarconvert.Convert(inputs)
	if err != nil {
		t.Fatal(err)
	}
	return change.Put
}
