package policygate

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

const judgeLogin = "judge:fixture-model"

// recorded is name of a live grant of one minute, as the broker recorded it while in served it.
func recorded(in Inputs, name, decision, decidedBy string) requests.HeldName {
	seconds := 60
	served := in.Set.Secrets[name]
	return requests.HeldName{Name: name, Source: served.Source, ProfileDigest: served.ProfileDigest, Decision: decision, DecidedBy: decidedBy, Lifetime: &seconds}
}

func withField(h requests.HeldName) requests.HeldName {
	readOnly := false
	h.GitHubAppField, h.GitHubAppReadOnly = true, &readOnly
	return h
}

func heldBy(person string, names ...requests.HeldName) HeldGrant {
	return HeldGrant{Requester: policy.Requester{Person: true, Operator: person}, Names: names}
}

func heldReport(t *testing.T, in Inputs, rows policyrev.Rows, grants ...HeldGrant) Report {
	t.Helper()
	in.HeldGrants = grants
	report := Report{Sources: map[string]Count{}}
	if err := compareHeldGrants(t.Context(), in, decisionSnapshot(t, rows), nil, &report); err != nil {
		t.Fatal(err)
	}
	return report
}

// supersededFixture is an App whose own name is now a profile of another App, with a profile of its own
// that the github_app field was served as.
func supersededFixture(t *testing.T) Inputs {
	t.Helper()
	other := otherApp(decisionOwner)
	in := decisionFixture(t, decisionOwner, policy.TierAgent, map[string]string{policy.TagSupersededBy: "OTHER_APP"},
		policytest.ProfilesFile(decisionProfile, strings.Replace(decisionProfile, `"EXAMPLE_READ","source":"EXAMPLE_APP"`, `"EXAMPLE_APP","source":"OTHER_APP"`, 1)), other)
	in.Legacy.FieldSecrets = []string{decisionApp}
	return in
}

// TestGateComparesAHeldNarrowedGrantApartFromANewOne: today's broker refuses a new request with the field
// for an App whose name another App took, and still releases a grant made before that.
func TestGateComparesAHeldNarrowedGrantApartFromANewOne(t *testing.T) {
	in := supersededFixture(t)
	rows := decisionRows(t, in)
	if fresh := decided(t, in, rows, policy.Requester{Person: true, Operator: decisionOwner}); len(fresh.Differences) != 0 {
		t.Fatalf("new decisions differ, so this fixture does not show the held grant alone: %+v", fresh.Differences)
	}
	ordinary := recorded(in, decisionRead, policy.Automatic, "")
	if quiet := heldReport(t, in, rows, heldBy(decisionOwner, ordinary)); len(quiet.Differences) != 0 || len(quiet.Unknown) != 0 {
		t.Fatalf("an ordinary grant of the same profile: %+v, %q", quiet.Differences, quiet.Unknown)
	}
	for _, off := range []bool{false, true} {
		in.GitHubAppFieldOff = off
		want := Difference{Gate: heldGrantsRoute, Case: Case{Credential: decisionApp, Profile: decisionRead, Operation: string(policy.ActionUse), Variant: heldNarrowedGrant},
			Before: "released, decided by nobody", After: "not released, decided by nobody"}
		if off {
			want.Case.Variant += " " + fieldAsIfOn
		}
		if report := heldReport(t, in, rows, heldBy(decisionOwner, withField(ordinary))); len(report.Differences) != 1 || !reflect.DeepEqual(report.Differences[0], want) || report.ExitCode() != 1 {
			t.Fatalf("field off %t: %+v, want %+v alone", off, report.Differences, want)
		}
	}
}

// A grant whose profile is one of another App now ends at its next release today. The report says nothing
// of it, for one such grant or for five.
func TestGateSaysNothingOfAGrantThatHasEnded(t *testing.T) {
	other := otherApp(decisionOwner)
	before := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(decisionProfile), other)
	moved := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(strings.Replace(decisionProfile, decisionApp, "OTHER_APP", 1)), other)
	rows := decisionRows(t, moved)
	none := heldReport(t, moved, rows)
	ended := heldBy(decisionOwner, recorded(before, decisionRead, policy.Automatic, ""))
	for _, grants := range [][]HeldGrant{{ended}, {ended, ended, ended, ended, ended}} {
		if report := heldReport(t, moved, rows, grants...); !reflect.DeepEqual(report, none) {
			t.Fatalf("%d ended grants show: %+v, want the report of no grant %+v", len(grants), report, none)
		}
	}
	// The same grant, made from today's profile, is compared: its lost permit shows.
	dropPolicy(t, &rows, "converted/OTHER_APP/use/EXAMPLE_READ/1")
	if report := heldReport(t, moved, rows, heldBy(decisionOwner, recorded(moved, decisionRead, policy.Automatic, ""))); len(report.Differences) != 1 {
		t.Fatalf("a live grant of the moved profile was not compared: %+v", report)
	}
	// With another fingerprint alone, the profile changed under the grant, and that ends it too.
	changed := recorded(moved, decisionRead, policy.Automatic, "")
	changed.ProfileDigest = "another fingerprint"
	if report := heldReport(t, moved, rows, heldBy(decisionOwner, changed)); !reflect.DeepEqual(report, none) {
		t.Fatalf("a grant of a changed profile shows: %+v", report)
	}
}

func TestGateAsksAHeldGrantByWhatDecidedIt(t *testing.T) {
	judged := map[string]string{policy.TagJudge: "600"}
	for _, tc := range []struct {
		name, tier, holder  string
		tags                map[string]string
		judge               bool
		decision, decidedBy string
		lose                string
		want                string // who decided the grant that stops, and "" where none does
	}{
		{"a person's grant loses its permit", policy.TierHuman, bob, judged, true, policy.Approval, decisionOwner, "3", "a person"},
		{"a judge's grant loses its permit", policy.TierHuman, bob, judged, true, policy.Approval, judgeLogin, "2", "the judge"},
		{"a judge's grant, and the person's permit is lost", policy.TierHuman, bob, judged, true, policy.Approval, judgeLogin, "3", ""},
		// The permit of the grant's own kind carries it, also after the judge is switched off.
		{"a judge's grant, the person's permit is lost and the judge is off", policy.TierHuman, bob, judged, false, policy.Approval, judgeLogin, "3", ""},
		{"a judge's grant loses its permit and the judge is off", policy.TierHuman, bob, judged, false, policy.Approval, judgeLogin, "2", "the judge"},
		{"a person's grant, and the judge's permit is lost", policy.TierHuman, bob, judged, true, policy.Approval, decisionOwner, "2", ""},
		{"an automatic grant loses its permit", policy.TierAgent, decisionOwner, nil, false, policy.Automatic, "", "1", "nobody"},
		// The policy would serve these two at once today, and the second one's tag is gone, which ends it.
		{"a person's grant of an App served at once", policy.TierAgent, decisionOwner, nil, false, policy.Approval, decisionOwner, "3", ""},
		{"a judge's grant of an App with no judge now", policy.TierAgent, decisionOwner, nil, false, policy.Approval, judgeLogin, "3", ""},
		// Each of the two permits carries a judge's grant of an App that is served at once.
		{"a judge's grant of an App served at once loses the judge's permit", policy.TierAgent, decisionOwner, judged, true, policy.Approval, judgeLogin, "2", ""},
		{"a judge's grant of an App served at once loses the automatic permit", policy.TierAgent, decisionOwner, judged, true, policy.Approval, judgeLogin, "1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := decisionFixture(t, decisionOwner, tc.tier, tc.tags, policytest.ProfilesFile(decisionProfile))
			in.JudgeEnabled = tc.judge
			rows := decisionRows(t, in)
			grant := heldBy(tc.holder, recorded(in, decisionRead, tc.decision, tc.decidedBy))
			if untouched := heldReport(t, in, rows, grant); len(untouched.Differences) != 0 || len(untouched.Unknown) != 0 {
				t.Fatalf("the conversion as it is: %+v, %q", untouched.Differences, untouched.Unknown)
			}
			dropPolicy(t, &rows, usePermit+tc.lose)
			report := heldReport(t, in, rows, grant)
			if tc.want == "" {
				if len(report.Differences) != 0 || len(report.Unknown) != 0 {
					t.Fatalf("a grant that both sides treat alike shows: %+v, %q", report.Differences, report.Unknown)
				}
				return
			}
			if len(report.Differences) != 1 || report.Differences[0].Case.Variant != heldGrant || report.Differences[0].After != "not released, decided by "+tc.want {
				t.Fatalf("got %+v, want one %s that stops, decided by %s", report.Differences, heldGrant, tc.want)
			}
		})
	}
}

// TestGateComparesWhoApprovedAHeldGrant: the release asks whether the App's approver of today admits the
// person who approved. After the conversion that approver is the owner table's.
func TestGateComparesWhoApprovedAHeldGrant(t *testing.T) {
	file := policytest.ProfilesFile(decisionProfile)
	shared := decisionFixture(t, policy.OwnerShared, policy.TierHuman, nil, file)
	shared.Owners[decisionApp] = "group:" + decisionGroup // whose one member is decisionOwner
	moved := decisionFixture(t, bob, policy.TierHuman, nil, file)
	for _, tc := range []struct {
		name, approved string
		in             Inputs
		want           int
	}{
		{"approved by somebody outside the group that will own the App", bob, shared, 1},
		{"approved by a member of that group", decisionOwner, shared, 0},
		{"approved by the App's owner before its owner changed", decisionOwner, moved, 0},
		{"approved by the App's owner of today", bob, moved, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := heldReport(t, tc.in, decisionRows(t, tc.in), heldBy("cy@example.com", recorded(tc.in, decisionRead, policy.Approval, tc.approved)))
			if len(report.Differences) != tc.want || len(report.Unknown) != 0 {
				t.Fatalf("differences %+v, unknown %q; want %d and none", report.Differences, report.Unknown, tc.want)
			}
		})
	}
}

// A token is handed over whole. So where a policy that applies reads the repository, a grant of the token
// is decided at each repository that it reaches, and one that the policy forbids stops the grant. A token
// that stays with the proxy is decided at each request instead, unless the github_app field hands it over.
func TestGateDecidesAHeldGrantAtEachRepositoryOfItsToken(t *testing.T) {
	const listed = `{"name":"EXAMPLE_READ","source":"EXAMPLE_APP","github":{"value":"token","accounts":["acme"],"repositories":["acme/gadgets","acme/widgets"],"permissions":{"metadata":"read"}}}`
	account := record.Target{Account: "acme"}
	first, second := record.Target{Account: "acme", Repositories: []string{"gadgets"}}, record.Target{Account: "acme", Repositories: []string{"widgets"}}
	for _, tc := range []struct {
		name                  string
		target                record.Target
		field, proxied, stops bool // stops is whether a policy that forbids the second repository stops the grant.
	}{
		{name: "a whole token", stops: true},
		{name: "a token for the account", target: account, stops: true},
		{name: "a token for the second repository", target: second, stops: true},
		{name: "a token for the first repository", target: first},
		{name: "a whole token behind a proxy", proxied: true},
		{name: "a token for the account, with the field", target: account, field: true, stops: true},
		{name: "a token for the second repository, with the field", target: second, field: true, stops: true},
		{name: "a token for the first repository, with the field", target: first, field: true},
		{name: "a token for the account behind a proxy, with the field", target: account, field: true, proxied: true, stops: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, tags := policytest.ProfilesFile(listed), map[string]string(nil)
			if tc.proxied {
				file, tags = policytest.KindsFileOf(declaredKinds, listed), map[string]string{policy.TagProxy: "github"}
			}
			in := decisionFixture(t, decisionOwner, policy.TierAgent, tags, file)
			in.Legacy.FieldSecrets = []string{decisionApp}
			rows := decisionRows(t, in)
			held, variant := recorded(in, decisionRead, policy.Automatic, ""), heldGrant
			held.Target = tc.target
			if tc.field {
				held, variant = withField(held), heldNarrowedGrant
			}
			grant := heldBy(decisionOwner, held)
			if untouched := heldReport(t, in, rows, grant); len(untouched.Differences) != 0 || len(untouched.Unknown) != 0 {
				t.Fatalf("the conversion as it is: %+v, %q", untouched.Differences, untouched.Unknown)
			}
			for _, fault := range []struct {
				forbid policyrev.PolicyRow
				stops  bool
			}{
				{forbidRepository(decisionRead, "acme/widgets", ""), tc.stops},
				{forbidField("acme/widgets"), tc.stops && tc.field},
			} {
				faulty := rows
				faulty.Policies = append(slices.Clone(rows.Policies), fault.forbid)
				report := heldReport(t, in, faulty, grant)
				if got := variantsOf(report, heldGrantsRoute); fault.stops != slices.Equal(got, []string{variant}) || !fault.stops && len(got) != 0 || len(report.Unknown) != 0 {
					t.Errorf("with %s the grant shows as %q, unknown %q; want it to stop: %t", fault.forbid.ID, got, report.Unknown, fault.stops)
				}
			}
		})
	}
}

// TestGateHoldsAGrantToTheFingerprintOfItsConvertedRow: a grant ends when the fingerprint of its profile
// is another one. A profile with a proxy block of its own gets another one from its row alone, so the row
// has to keep the one that the grant was made with, and keeps it only while nothing in it changes.
func TestGateHoldsAGrantToTheFingerprintOfItsConvertedRow(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(proxiedProfile, unmovedProfile))
	grant := heldBy(decisionOwner, recorded(in, decisionRead, policy.Automatic, ""))
	for _, tc := range []struct {
		name   string
		change func(*policyrev.ProfileRow)
		want   []string
	}{
		{"as converted", func(*policyrev.ProfileRow) {}, nil},
		{"without its fingerprint", func(row *policyrev.ProfileRow) { row.ConvertedDigest = "" }, []string{heldGrant}},
		{"without what the fingerprint is of", func(row *policyrev.ProfileRow) { row.ConvertedContent = "" }, []string{heldGrant}},
		{"with another permission", func(row *policyrev.ProfileRow) {
			row.GitHub = []byte(strings.Replace(string(row.GitHub), `"pull_requests":"read"`, `"pull_requests":"write"`, 1))
		}, []string{heldGrant}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := decisionRows(t, in)
			changeProfile(t, &rows, decisionRead, tc.change)
			if report := heldReport(t, in, rows, grant); !slices.Equal(variantsOf(report, heldGrantsRoute), tc.want) || len(report.Unknown) != 0 {
				t.Fatalf("got %+v, unknown %q; want differences %q", report.Differences, report.Unknown, tc.want)
			}
		})
	}
}

// TestGateHoldsTheFieldToTheBrokersRuleForAProfile: the broker hands no token past the proxy for an App with
// a channels tag, whatever a policy permits. So a tag that the conversion adds stops the grant, and a permit
// of the field gives nothing where the App has the tag today.
func TestGateHoldsTheFieldToTheBrokersRuleForAProfile(t *testing.T) {
	file := policytest.ProfilesFile(decisionProfile)
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, file)
	in.Legacy.FieldSecrets = []string{decisionApp}
	rows := decisionRows(t, in)
	rows.Credentials[0].Attributes.ProjectChannels = policy.ProjectChannelsSlack
	ordinary := recorded(in, decisionRead, policy.Automatic, "")
	if quiet := heldReport(t, in, rows, heldBy(decisionOwner, ordinary)); len(quiet.Differences) != 0 || len(quiet.Unknown) != 0 {
		t.Fatalf("an ordinary grant shows the tag, so this fixture does not show the field alone: %+v, %q", quiet.Differences, quiet.Unknown)
	}
	if report := heldReport(t, in, rows, heldBy(decisionOwner, withField(ordinary))); !slices.Equal(variantsOf(report, heldGrantsRoute), []string{heldNarrowedGrant}) {
		t.Fatalf("a grant of the field for a profile that it may not narrow: %+v, want one that stops", report.Differences)
	}

	tagged := decisionFixture(t, decisionOwner, policy.TierAgent, map[string]string{policy.TagProjectChannels: policy.ProjectChannelsSlack}, file)
	tagged.Legacy.FieldSecrets = []string{decisionApp}
	rows = decisionRows(t, tagged)
	rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "control/app-field", Effect: "permit",
		Text: `permit (principal in Person::"` + decisionOwner + `", action == Action::"app-field", resource == Credential::"` + decisionApp + `") when { context.decision == "automatic" };`})
	if report := heldReport(t, tagged, rows, heldBy(decisionOwner, withField(recorded(tagged, decisionRead, policy.Automatic, "")))); len(report.Differences) != 0 || len(report.Unknown) != 0 {
		t.Fatalf("a grant that both sides refuse shows: %+v, %q", report.Differences, report.Unknown)
	}
}

// A session that acts for no person has its projects from a setting that the gate does not read, so its
// grant is asked about in the App's project, and the variant says so.
func TestGateAsksTheGrantOfAWorkloadInItsAppsProject(t *testing.T) {
	in := decisionFixture(t, policy.OwnerShared, policy.TierAgent, map[string]string{policy.TagProject: "PRIV"}, policytest.ProfilesFile(decisionProfile))
	in.Projects = func(_ context.Context, r policy.Requester, _ []string) (policy.Requester, error) {
		r.ProjectStates = map[string]policy.ProjectState{"PRIV": policy.ProjectPrivate}
		return r, nil
	}
	grant := HeldGrant{Requester: policy.Requester{Holder: "workload"}, Names: []requests.HeldName{recorded(in, decisionRead, policy.Automatic, "")}}
	rows := decisionRows(t, in)
	if untouched := heldReport(t, in, rows, grant); len(untouched.Differences) != 0 || len(untouched.Unknown) != 0 {
		t.Fatalf("the conversion as it is: %+v, %q", untouched.Differences, untouched.Unknown)
	}
	dropPolicy(t, &rows, usePermit+"1")
	if report := heldReport(t, in, rows, grant); !slices.Equal(variantsOf(report, heldGrantsRoute), []string{heldGrant + " in its App's project"}) || len(report.Unknown) != 0 {
		t.Fatalf("got %+v, unknown %q; want one grant that stops, in its App's project", report.Differences, report.Unknown)
	}
}

// A held grant can have a kind that no new grant of its holder gets, so its requests are asked too. They
// enter no total. The policy forbids what a person decided once a request names a path, which no release
// does, so the grant is still released. It stops no request of a holder whom the App serves at once: the
// automatic permit carries those, whoever decided the grant.
func TestGateAsksTheRequestsOfAHeldGrant(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	forbid := func(rows *policyrev.Rows) {
		rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "control/forbid-path", Effect: "forbid",
			Text: `forbid (principal, action == Action::"use", resource == Profile::"FIRST_APP_READ") when { context.decision == "person" && !context.withheld && context.target has path };`})
	}
	if without := requestGateReport(t, in, forbid, requestPrincipal); without.ExitCode() != 0 {
		t.Fatalf("a new grant shows the fault, so this fixture does not show the held one alone: %+v", without.Differences)
	}
	approved := []requests.HeldName{recorded(in, "FIRST_APP_READ", policy.Approval, requestOwner)}
	for _, tc := range []struct {
		name   string
		holder policy.Requester
		stops  bool
	}{
		{"held by somebody whom a person has to approve", policy.Requester{Person: true, Operator: bob}, true},
		{"held by the owner, whom the App now serves at once", requestPrincipal, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := in
			in.HeldGrants = []HeldGrant{{Requester: tc.holder, Names: approved}}
			if untouched := requestGateReport(t, in, nil, requestPrincipal); untouched.ExitCode() != 0 || untouched.Sources[requestsRoute] != 12 || len(untouched.ExpectedDifferences) != 2 {
				t.Fatalf("a held grant that stays as it is shows: %+v", untouched)
			}
			report := requestGateReport(t, in, forbid, requestPrincipal)
			if (len(report.Differences) != 0) != tc.stops || slices.ContainsFunc(report.Differences, func(d Difference) bool {
				return d.Case.Principal != "" || !strings.HasPrefix(d.Case.Variant, "held-grant/person/")
			}) {
				t.Fatalf("the requests of the held grant: %+v; want some that stop: %t", report.Differences, tc.stops)
			}
		})
	}
}

// A project whose state cannot be read is an unknown input, and the words of a refusal hold no login.
func TestGateReportsAHeldGrantItCannotAnswer(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, map[string]string{policy.TagProject: "PRIV"}, policytest.ProfilesFile(decisionProfile))
	rows := decisionRows(t, in)
	report := heldReport(t, in, rows, heldBy(decisionOwner, recorded(in, decisionRead, policy.Automatic, "")))
	want := []string{"the release of a held grant of EXAMPLE_READ, decided by nobody"}
	if report.ExitCode() != 3 || !slices.Equal(report.Unknown, want) {
		t.Fatalf("exit %d, unknown %q; want 3 and %q", report.ExitCode(), report.Unknown, want)
	}
}

// A group that was not read can name the holder of a grant, and the release then waits for the group. So the
// grant is an unknown. A group that was read answers for itself, whether it names the holder or not.
func TestGateReportsAHeldGrantWhoseRequestersWereNotRead(t *testing.T) {
	unknown := []string{"the release of a held grant of EXAMPLE_READ, decided by nobody"}
	for _, tc := range []struct {
		name   string
		reader record.Directory
		want   []string
	}{
		{"no reader", nil, unknown},
		{"a reader that did not read it", fixtureDirectory{}, unknown},
		{"a group without the holder", fixtureDirectory{groups: map[string][]string{decisionGroup: {bob}}}, nil},
		{"a group with the holder", fixtureDirectory{groups: map[string][]string{decisionGroup: {decisionOwner}}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := groupReadFixture(t, tc.reader, nil)
			report := heldReport(t, in, decisionRows(t, in), heldBy(decisionOwner, recorded(in, decisionRead, policy.Automatic, "")))
			if len(report.Differences) != 0 || !slices.Equal(report.Unknown, tc.want) {
				t.Fatalf("differences %+v, unknown %q; want no difference, and unknown %q", report.Differences, report.Unknown, tc.want)
			}
		})
	}
}

// heldTeam is a group that only a changed policy names, so the tags answer without it.
const heldTeam = "team@example.com"

// giveToTeam gives a converted permit of the App's owner to heldTeam instead.
func giveToTeam(t *testing.T, rows *policyrev.Rows, id string) {
	t.Helper()
	changePolicy(t, rows, id, `Person::"`+decisionOwner+`"`, `Group::"`+heldTeam+`"`)
}

// loseToTeam drops the automatic permit of decisionRead and adds one that lets a person approve for heldTeam.
func loseToTeam(t *testing.T, rows *policyrev.Rows) {
	t.Helper()
	dropPolicy(t, rows, usePermit+"1")
	rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "control/team", Effect: "permit",
		Text: `permit (principal in Group::"` + heldTeam + `", action == Action::"use", resource == Profile::"` + decisionRead + `") when { context.decision == "person" };`})
}

// While a group that a policy names is not read, the converted policy does not say that an automatic grant
// stops: the answer is a person's approval, or a refusal, only until the group is read. A profile that has
// another fingerprint ends the grant whatever the group says, and that is a difference beside the unknown.
func TestGateReportsAHeldGrantThatAnUnreadGroupLeavesOpen(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(decisionProfile))
	grant := heldBy(decisionOwner, recorded(in, decisionRead, policy.Automatic, ""))
	for _, tc := range []struct {
		name           string
		groups         record.Groups
		alone, moved   bool // Nobody else is permitted; the converted profile has another permission.
		other          bool // The automatic permit is lost, and the group is another permit's.
		forbidden      bool // The automatic permit is kept, and a policy forbids it to the group.
		unknown, stops bool
	}{
		{name: "not read", groups: fixtureDirectory{}, unknown: true},
		{name: "not read, and no person may approve", groups: fixtureDirectory{}, alone: true, unknown: true},
		{name: "not read, and another fingerprint", groups: fixtureDirectory{}, moved: true, unknown: true, stops: true},
		{name: "its permit lost, and another permit's group not read", groups: fixtureDirectory{}, other: true, stops: true},
		{name: "its permit kept, and forbidden to a group not read", groups: fixtureDirectory{}, forbidden: true, unknown: true},
		{name: "read, without the holder", groups: fixtureDirectory{groups: map[string][]string{heldTeam: {bob}}}, stops: true},
		{name: "read, with the holder", groups: fixtureDirectory{groups: map[string][]string{heldTeam: {decisionOwner}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := in
			in.Groups = tc.groups
			rows := decisionRows(t, in)
			switch {
			case tc.other:
				loseToTeam(t, &rows)
			case tc.forbidden:
				rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "control/team", Effect: "forbid",
					Text: `forbid (principal in Group::"` + heldTeam + `", action == Action::"use", resource == Profile::"` + decisionRead + `") when { context.decision == "automatic" };`})
			default:
				giveToTeam(t, &rows, usePermit+"1")
			}
			if tc.alone {
				dropPolicy(t, &rows, usePermit+"3")
			}
			if tc.moved {
				changeProfile(t, &rows, decisionRead, func(row *policyrev.ProfileRow) {
					row.GitHub = []byte(strings.Replace(string(row.GitHub), `"pull_requests":"read"`, `"pull_requests":"write"`, 1))
				})
			}
			var unknown, stopped []string
			if tc.unknown {
				unknown = []string{"the release of a held grant of EXAMPLE_READ, decided by nobody"}
			}
			if tc.stops {
				stopped = []string{heldGrant}
			}
			report := heldReport(t, in, rows, grant)
			if !slices.Equal(variantsOf(report, heldGrantsRoute), stopped) || !slices.Equal(report.Unknown, unknown) {
				t.Fatalf("differences %+v, unknown %q; want the grants %q to stop, and unknown %q", report.Differences, report.Unknown, stopped, unknown)
			}
		})
	}
}

// Whether the group that owns an App admits the person who approved is not known before the group is read. The
// tags name that owner today, or the owner table names one for an App that was shared.
func TestGateReportsAHeldGrantWhoseOwnerGroupWasNotRead(t *testing.T) {
	const group = record.GroupPrefix + decisionGroup // whose one member is decisionOwner
	for _, tc := range []struct{ name, owner string }{
		{"a group owns the App today", group},
		{"a group owns the App after the conversion", policy.OwnerShared},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := decisionFixture(t, tc.owner, policy.TierHuman, nil, policytest.ProfilesFile(decisionProfile))
			in.Owners[decisionApp] = group
			directory, ok := in.Groups.(*groupstest.Directory)
			if !ok {
				t.Fatalf("fixture group reader is %T", in.Groups)
			}
			rows := decisionRows(t, in)
			grant := heldBy("cy@example.com", recorded(in, decisionRead, policy.Approval, decisionOwner))
			if read := heldReport(t, in, rows, grant); len(read.Differences) != 0 || len(read.Unknown) != 0 {
				t.Fatalf("with the group read: %+v, %q", read.Differences, read.Unknown)
			}
			directory.MarkStale(decisionGroup)
			want := []string{"the release of a held grant of EXAMPLE_READ, decided by a person"}
			if report := heldReport(t, in, rows, grant); len(report.Differences) != 0 || !slices.Equal(report.Unknown, want) {
				t.Fatalf("differences %+v, unknown %q; want no difference, and unknown %q", report.Differences, report.Unknown, want)
			}
		})
	}
}

// Today's broker waits for a group too: the one that owns an agent-tier App serves its members at once. Above
// that tier an App serves nobody at once, whatever its group says. The converted permit names the holder and
// not the group, so an unknown is today's side alone.
func TestGateReportsAHeldGrantWhoseOwnerGroupServesItsMembers(t *testing.T) {
	const waits = "the release of a held grant of EXAMPLE_READ, decided by nobody"
	for _, tc := range []struct {
		name, tier       string
		read             bool // The group was read, and the holder is not in it.
		unknown, differs []string
	}{
		{"not read", policy.TierAgent, false, []string{waits}, nil},
		{"read, without the holder", policy.TierAgent, true, nil, []string{heldGrant}},
		{"not read, above the agent tier", policy.TierHuman, false, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := decisionFixture(t, record.GroupPrefix+decisionGroup, tc.tier, nil, policytest.ProfilesFile(decisionProfile))
			directory, ok := in.Groups.(*groupstest.Directory)
			if !ok {
				t.Fatalf("fixture group reader is %T", in.Groups)
			}
			rows := decisionRows(t, in)
			changePolicy(t, &rows, usePermit+"1", `Group::"`+decisionGroup+`"`, `Person::"`+decisionOwner+`"`)
			grant := heldBy(decisionOwner, recorded(in, decisionRead, policy.Automatic, ""))
			if tc.read {
				directory.Set(decisionGroup, bob)
			} else {
				directory.MarkStale(decisionGroup)
			}
			if report := heldReport(t, in, rows, grant); !slices.Equal(variantsOf(report, heldGrantsRoute), tc.differs) || !slices.Equal(report.Unknown, tc.unknown) {
				t.Fatalf("differences %+v, unknown %q; want differences %q, and unknown %q", report.Differences, report.Unknown, tc.differs, tc.unknown)
			}
		})
	}
}

// A grant that was approved goes on without its approval where the policy serves its holder at once. So a
// group that decides this leaves the grant open, and a group of another permit does not. A judge's grant of
// an administrator's App is lost whatever the group says, because a release ends it before the group is read.
func TestGateReportsAnApprovedGrantThatAnUnreadGroupLeavesOpen(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, map[string]string{policy.TagJudge: "600"}, policytest.ProfilesFile(decisionProfile))
	in.JudgeEnabled = true
	unread, without := fixtureDirectory{}, fixtureDirectory{groups: map[string][]string{heldTeam: {bob}}}
	ownedByBob := func(rows *policyrev.Rows) { rows.Credentials[0].Attributes.Owner = bob }
	for _, tc := range []struct {
		name, decidedBy string
		groups          record.Groups
		change          func(*testing.T, *policyrev.Rows)
		stops           bool // Whether the grant is lost, and not an unknown.
	}{
		{"a person's, of an App with another owner now", decisionOwner, unread, func(t *testing.T, rows *policyrev.Rows) {
			ownedByBob(rows)
			giveToTeam(t, rows, usePermit+"1")
		}, false},
		{"a person's, of an App with another owner now, the group read without the holder", decisionOwner, without, func(t *testing.T, rows *policyrev.Rows) {
			ownedByBob(rows)
			giveToTeam(t, rows, usePermit+"1")
		}, true},
		{"a person's, of an App with another owner now, and another permit's group not read", decisionOwner, unread, func(t *testing.T, rows *policyrev.Rows) {
			ownedByBob(rows)
			loseToTeam(t, rows)
		}, true},
		{"the judge's, its permit lost", judgeLogin, unread, func(t *testing.T, rows *policyrev.Rows) {
			dropPolicy(t, rows, usePermit+"2")
			giveToTeam(t, rows, usePermit+"1")
		}, false},
		{"the judge's, of an administrator's App now", judgeLogin, unread, func(t *testing.T, rows *policyrev.Rows) {
			rows.Credentials[0].Attributes.Admin = true
			giveToTeam(t, rows, usePermit+"1")
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := in
			in.Groups = tc.groups
			rows := decisionRows(t, in)
			grant := heldBy("cy@example.com", recorded(in, decisionRead, policy.Approval, tc.decidedBy))
			if untouched := heldReport(t, in, rows, grant); len(untouched.Differences) != 0 || len(untouched.Unknown) != 0 {
				t.Fatalf("the conversion as it is: %+v, %q", untouched.Differences, untouched.Unknown)
			}
			tc.change(t, &rows)
			report := heldReport(t, in, rows, grant)
			if stopped := slices.Equal(variantsOf(report, heldGrantsRoute), []string{heldGrant}); stopped != tc.stops || !stopped && len(report.Differences) != 0 || (len(report.Unknown) == 1) == tc.stops {
				t.Fatalf("differences %+v, unknown %q; want the grant lost: %t, and an unknown otherwise", report.Differences, report.Unknown, tc.stops)
			}
		})
	}
}

// A policy that Cedar cannot evaluate gives no answer, and that is an unknown and never a refusal. A row that
// ends or refuses the grant whatever the policy answers is a difference beside it.
func TestGateReportsAHeldGrantWhosePolicyFails(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(decisionProfile))
	in.Legacy.FieldSecrets = []string{decisionApp}
	ordinary := recorded(in, decisionRead, policy.Automatic, "")
	for _, tc := range []struct {
		name    string
		held    requests.HeldName
		variant string
		change  func(*testing.T, *policyrev.Rows)
		stops   bool
	}{
		{"its row kept", ordinary, heldGrant, func(*testing.T, *policyrev.Rows) {}, false},
		{"another fingerprint", ordinary, heldGrant, func(t *testing.T, rows *policyrev.Rows) {
			changeProfile(t, rows, decisionRead, func(row *policyrev.ProfileRow) {
				row.GitHub = []byte(strings.Replace(string(row.GitHub), `"pull_requests":"read"`, `"pull_requests":"write"`, 1))
			})
		}, true},
		{"the field, for a profile that may not have it", withField(ordinary), heldNarrowedGrant, func(_ *testing.T, rows *policyrev.Rows) {
			rows.Credentials[0].Attributes.ProjectChannels = policy.ProjectChannelsSlack
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := decisionRows(t, in)
			tc.change(t, &rows)
			var stopped []string
			if tc.stops {
				stopped = []string{tc.variant}
			}
			grant := heldBy(decisionOwner, tc.held)
			if sound := heldReport(t, in, rows, grant); !slices.Equal(variantsOf(sound, heldGrantsRoute), stopped) || len(sound.Unknown) != 0 {
				t.Fatalf("with every policy sound: %+v, unknown %q; want the grants %q to stop", sound.Differences, sound.Unknown, stopped)
			}
			rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "control/fails", Effect: "forbid",
				Text: `forbid (principal, action == Action::"use", resource == Profile::"` + decisionRead + `") when { 9223372036854775807 + 1 > 0 };`})
			want := []string{"the release of a " + tc.variant + " of EXAMPLE_READ, decided by nobody"}
			if report := heldReport(t, in, rows, grant); !slices.Equal(variantsOf(report, heldGrantsRoute), stopped) || !slices.Equal(report.Unknown, want) {
				t.Fatalf("differences %+v, unknown %q; want the grants %q to stop, and unknown %q", report.Differences, report.Unknown, stopped, want)
			}
		})
	}
}

// A release with the github_app field asks for a permit of the field, and that the profile is served at once.
// A group that was not read leaves each of the two open.
func TestGateReportsAHeldNarrowedGrantThatAnUnreadGroupLeavesOpen(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(decisionProfile))
	in.Legacy.FieldSecrets = []string{decisionApp}
	for _, permit := range []struct{ name, id, decision, decidedBy, by string }{
		{"the permit of the field", "converted/EXAMPLE_APP/app-field/owner", policy.Automatic, "", "nobody"},
		{"the automatic permit, for a grant that a person decided", usePermit + "1", policy.Approval, decisionOwner, "a person"},
	} {
		unknown, stopped := []string{"the release of a held narrowed grant of EXAMPLE_READ, decided by " + permit.by}, []string{heldNarrowedGrant}
		for _, tc := range []struct {
			name             string
			groups           record.Groups
			unknown, stopped []string
		}{
			{"not read", fixtureDirectory{}, unknown, nil},
			{"read, without the holder", fixtureDirectory{groups: map[string][]string{heldTeam: {bob}}}, nil, stopped},
			{"read, with the holder", fixtureDirectory{groups: map[string][]string{heldTeam: {decisionOwner}}}, nil, nil},
		} {
			t.Run(permit.name+", "+tc.name, func(t *testing.T) {
				in := in
				in.Groups = tc.groups
				rows := decisionRows(t, in)
				giveToTeam(t, &rows, permit.id)
				report := heldReport(t, in, rows, heldBy(decisionOwner, withField(recorded(in, decisionRead, permit.decision, permit.decidedBy))))
				if !slices.Equal(variantsOf(report, heldGrantsRoute), tc.stopped) || !slices.Equal(report.Unknown, tc.unknown) {
					t.Fatalf("differences %+v, unknown %q; want the grants %q to stop, and unknown %q", report.Differences, report.Unknown, tc.stopped, tc.unknown)
				}
			})
		}
	}
}

// Without the state of an App's project today's policy cannot answer, and the reason names no project.
func TestGateNamesNoProjectWhoseStateItCannotRead(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, map[string]string{policy.TagProject: "PRIV"}, policytest.ProfilesFile(decisionProfile))
	report, err := Run(t.Context(), in, false)
	missing := func(u string) bool { return strings.HasSuffix(u, policy.ErrNoProjectState.Error()) }
	named := func(u string) bool { return strings.Contains(u, "PRIV") }
	if err != nil || report.ExitCode() != 3 || !slices.ContainsFunc(report.Unknown, missing) || slices.ContainsFunc(report.Unknown, named) {
		t.Fatalf("exit %d, %v, unknown %q; want 3 and the missing state, and not the name of the project", report.ExitCode(), err, report.Unknown)
	}
}
