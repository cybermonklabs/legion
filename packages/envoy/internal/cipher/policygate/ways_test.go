package policygate

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

const (
	bob = "bob@example.com"
	// usePermit and an index name a use permit of decisionRead: 1 for automatic use, 2 for the judge and 3
	// for a person.
	usePermit = "converted/EXAMPLE_APP/use/EXAMPLE_READ/"

	projectGiven  = ` && principal.projects.contains(resource.project)`
	projectBranch = ` || (resource.projectState == "private"` + projectGiven + `)`
	channelsTerm  = ` && !(resource.projectChannels != "" && !resource.proxied && principal.listsPrivate)`
)

// decided compares the decisions of rows with today's, for principals alone.
func decided(t *testing.T, in Inputs, rows policyrev.Rows, principals ...policy.Requester) Report {
	t.Helper()
	report := Report{Sources: map[string]Count{}}
	if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), principals, &report); err != nil {
		t.Fatal(err)
	}
	return report
}

// TestGateFindsALossThatShowsOnlyLater: each case takes something from one permit that changes no answer
// of today, under the settings, the projects and the sessions of today.
func TestGateFindsALossThatShowsOnlyLater(t *testing.T) {
	judged := map[string]string{policy.TagJudge: "600"}
	inProject := func(state policy.ProjectState, tags map[string]string) (map[string]string, map[string]policy.ProjectState) {
		with := map[string]string{policy.TagProject: "PRIV"}
		for tag, value := range tags {
			with[tag] = value
		}
		return with, map[string]policy.ProjectState{"PRIV": state}
	}
	public, publicState := inProject(policy.ProjectPublic, nil)
	private, privateState := inProject(policy.ProjectPrivate, nil)
	owned, _ := inProject(policy.ProjectPrivate, map[string]string{policy.TagJudge: "600", policy.TagRequesters: decisionOwner})
	lose := func(id string) func(*testing.T, *policyrev.Rows) {
		return func(t *testing.T, rows *policyrev.Rows) { dropPolicy(t, rows, id) }
	}
	cut := func(id, term string) func(*testing.T, *policyrev.Rows) {
		return func(t *testing.T, rows *policyrev.Rows) { changePolicy(t, rows, id, term, "") }
	}
	for _, tc := range []struct {
		name, tier, asks string
		tags             map[string]string
		states           map[string]policy.ProjectState
		judge, fieldOff  bool
		lose             func(*testing.T, *policyrev.Rows)
		with             []string // the variant of each difference holds these
		without          string   // and not this
	}{
		{name: "a person's permit, the judge on", tier: policy.TierHuman, asks: bob, tags: judged, judge: true, lose: lose(usePermit + "3"), with: []string{"without a judge "}},
		{name: "a person's permit, the judge off", tier: policy.TierHuman, asks: bob, tags: judged, lose: lose(usePermit + "3"), without: "a judge "},
		{name: "the judge's permit, the judge on", tier: policy.TierHuman, asks: bob, tags: judged, judge: true, lose: lose(usePermit + "2"), without: "a judge "},
		{name: "the judge's permit, the judge off", tier: policy.TierHuman, asks: bob, tags: judged, lose: lose(usePermit + "2"), with: []string{"with a judge "}},
		{name: "a person's permit of an App whose owner alone may ask", tier: policy.TierAgent, asks: decisionOwner, judge: true,
			tags: map[string]string{policy.TagJudge: "600", policy.TagRequesters: decisionOwner}, lose: lose(usePermit + "3"), with: []string{"without a judge ", "withheld "}},
		{name: "a judge that today's App does not have", tier: policy.TierAgent, asks: bob, with: []string{"with a judge "},
			lose: func(t *testing.T, rows *policyrev.Rows) {
				i := slices.IndexFunc(rows.Policies, func(p policyrev.PolicyRow) bool { return p.ID == usePermit+"3" })
				gained := rows.Policies[i]
				gained.ID = usePermit + "2"
				gained.Text = `@judgeSeconds("600")` + "\n" + strings.Replace(gained.Text, `context.decision == "person"`, `context.decision == "judge" && context.lifetime <= duration("600s")`, 1)
				rows.Policies = append(rows.Policies, gained)
			}},
		{name: "the limit of a public project to its own sessions", tier: policy.TierAgent, asks: bob, tags: public, states: publicState,
			lose: cut(usePermit+"3", projectGiven), with: []string{"in a private project it is not given "}},
		{name: "the private branch of an App whose owner names no project", tier: policy.TierAgent, asks: decisionOwner, tags: private, states: privateState,
			lose: cut(usePermit+"1", projectBranch), with: []string{"in a private project it is given "}},
		{name: "the public branch of a private App whose owner alone may ask", tier: policy.TierAgent, asks: decisionOwner, tags: owned, states: privateState, judge: true,
			lose: cut(usePermit+"3", `resource.projectState == "public" || `), with: []string{"in a public project ", "without a judge ", "withheld "}},
		{name: "the use of an App with no channels tag beside a private project", tier: policy.TierAgent, asks: decisionOwner,
			lose: cut(usePermit+"1", `resource.projectChannels != "" && `), with: []string{"while it names another private project "}},
		{name: "the limit of an App with a channels tag", tier: policy.TierAgent, asks: decisionOwner, tags: map[string]string{policy.TagProjectChannels: policy.ProjectChannelsSlack},
			lose: cut(usePermit+"1", channelsTerm), with: []string{"while it names another private project "}},
		{name: "the github_app field where the deployment has it off", tier: policy.TierAgent, asks: decisionOwner, fieldOff: true,
			lose: lose("converted/EXAMPLE_APP/app-field/owner"), with: []string{fieldAsIfOn}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := decisionFixture(t, decisionOwner, tc.tier, tc.tags, policytest.ProfilesFile(decisionProfile))
			in.JudgeEnabled, in.GitHubAppFieldOff = tc.judge, tc.fieldOff
			in.Legacy.FieldSecrets = []string{decisionApp}
			asks := policy.Requester{Person: true, Operator: tc.asks, ProjectStates: tc.states}
			rows := decisionRows(t, in)
			if untouched := decided(t, in, rows, asks); len(untouched.Differences) != 0 {
				t.Fatalf("the conversion as it is differs: %+v", untouched.Differences)
			}
			tc.lose(t, &rows)
			report := decided(t, in, rows, asks)
			if len(report.Differences) == 0 {
				t.Fatal("the loss changed no answer")
			}
			for _, d := range report.Differences {
				for _, words := range tc.with {
					if !strings.Contains(d.Case.Variant, words) {
						t.Errorf("a difference of variant %q, want one that says %q: %+v", d.Case.Variant, words, d)
					}
				}
				if tc.without != "" && strings.Contains(d.Case.Variant, tc.without) {
					t.Errorf("a difference of variant %q, which the settings of today already show: %+v", d.Case.Variant, d)
				}
			}
		})
	}
}

// An App that the judge cannot decide gets no second way, whatever its tags or the settings say.
func TestGateAsksBothWaysOnlyWhereTheJudgeCanDecide(t *testing.T) {
	for _, tc := range []struct {
		name, tier string
		tags       map[string]string
		want       int
	}{
		{"no judge tag", policy.TierAgent, nil, 1},
		{"a judge tag beside admin", policy.TierHuman, map[string]string{
			policy.TagJudge: "600", policy.TagAdmin: policy.AdminTrue, policy.TagRequesters: decisionOwner, policy.TagMaxGrant: "1h",
		}, 1},
		{"a judge tag", policy.TierAgent, map[string]string{policy.TagJudge: "600"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := decisionFixture(t, decisionOwner, tc.tier, tc.tags, policytest.ProfilesFile(decisionProfile))
			rows := decisionRows(t, in)
			var cases [2]Count
			for i, enabled := range []bool{false, true} {
				in.JudgeEnabled = enabled
				ways := judgeWays(in, decisionSnapshot(t, rows), decisionRead)
				if len(ways) != tc.want || ways[0] != (judgeWay{judge: enabled}) || tc.want == 2 && ways[1].judge == enabled {
					t.Errorf("judge enabled %t: asked %+v, want %d ways with the deployment's own first", enabled, ways, tc.want)
				}
				report := decided(t, in, rows, policy.Requester{Person: true, Operator: bob})
				if cases[i] = report.Sources["by-name cases"]; len(report.Differences) != 0 || cases[i] == 0 {
					t.Errorf("judge enabled %t: %d cases, differences %+v", enabled, cases[i], report.Differences)
				}
			}
			if cases[0] != cases[1] {
				t.Errorf("the setting changes how much is asked: %d cases with the judge off and %d with it on", cases[0], cases[1])
			}
		})
	}
}

// A profile that only the converted side has is asked for each kind by itself: a judge's permit must not
// hide a person's.
func TestGateNamesEachKindARefusedProfileGained(t *testing.T) {
	const refused = `{"name":"EXAMPLE_REFUSED","source":"EXAMPLE_APP","github":{"accounts":["elsewhere"],"permissions":{"metadata":"read"}}}`
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(decisionProfile, refused))
	rows := decisionRows(t, in)
	asks := policy.Requester{Person: true, Operator: bob}
	if untouched := decided(t, in, rows, asks); len(untouched.Differences) != 0 {
		t.Fatalf("the conversion as it is differs: %+v", untouched.Differences)
	}
	permit := `permit (principal, action == Action::"use", resource == Profile::"EXAMPLE_REFUSED") when { context.decision == `
	rows.Policies = append(rows.Policies,
		policyrev.PolicyRow{ID: "control/refused/judge", Effect: "permit", Text: `@judgeSeconds("60")` + "\n" + permit + `"judge" && context.lifetime <= duration("60s") };`},
		policyrev.PolicyRow{ID: "control/refused/person", Effect: "permit", Text: permit + `"person" };`})
	var gained []string
	for _, d := range decided(t, in, rows, asks).Differences {
		if d.Case.Profile != "EXAMPLE_REFUSED" || d.Before != policy.Deny {
			t.Errorf("a difference elsewhere: %+v", d)
		}
		gained = append(gained, d.After)
	}
	slices.Sort(gained)
	if !slices.Equal(gained, []string{"judge", "person"}) {
		t.Fatalf("the refused profile gained %q, want each of its two permits named", gained)
	}
}

// TestGateHoldsEachPermitToOneActionAndOneResource: what a permit covers beyond today's Apps and actions
// changes no answer in a run with one App and one caller.
func TestGateHoldsEachPermitToOneActionAndOneResource(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(`{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",`+scopedGitHub+`}`))
	bindDecisionAppOperation(&in)
	in.Legacy.FieldSecrets = []string{decisionApp}
	in.Principals = []policy.Requester{{Person: true, Operator: decisionOwner}}
	var untouched Report
	if err := comparePermitHeads(decisionRows(t, in), &untouched); err != nil || len(untouched.Differences) != 0 {
		t.Fatalf("the conversion as it is: %+v (%v)", untouched.Differences, err)
	}
	const profile, app = `resource == Profile::"EXAMPLE_READ"`, `resource == Credential::"EXAMPLE_APP"`
	for _, tc := range []struct{ name, id, old, now string }{
		{"a use permit of every profile", usePermit + "1", profile, "resource"},
		{"a use permit of the whole App", usePermit + "1", profile, `resource in Credential::"EXAMPLE_APP"`},
		{"an administer permit of every App", "converted/EXAMPLE_APP/administer", app, "resource"},
		{"an app-field permit of every App", "converted/EXAMPLE_APP/app-field/owner", app, "resource"},
		{"an app-operation permit of every binding", "converted/EXAMPLE_APP/app-operation/" + decisionService + "/1", `resource == Profile::"EXAMPLE_APP.app-operations.` + decisionService + `"`, "resource"},
		{"a person's permit for every action", usePermit + "3", `action == Action::"use"`, "action"},
		{"a person's permit for another action", usePermit + "3", `Action::"use"`, `Action::"administer"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := decisionRows(t, in)
			changePolicy(t, &rows, tc.id, tc.old, tc.now)
			var report Report
			if err := comparePermitHeads(rows, &report); err != nil {
				t.Fatal(err)
			}
			if len(report.Differences) != 1 || report.Differences[0].Case.Variant != "permit "+tc.id || report.Differences[0].Case.Credential != decisionApp {
				t.Fatalf("the changed permit is not named once: %+v", report.Differences)
			}
			whole := in
			whole.Convert = func(cedarconvert.Inputs) (policyrev.PolicyChange, error) { return policyrev.PolicyChange{Put: rows}, nil }
			// The schema can refuse such a permit first, which stops the run as well.
			if got, err := Run(t.Context(), whole, false); err == nil && !slices.ContainsFunc(got.Differences, func(d Difference) bool { return d.Case.Variant == "permit "+tc.id }) {
				t.Fatalf("a whole run does not read the permit's head: exit %d, %+v", got.ExitCode(), got.Differences)
			}
		})
	}
}
