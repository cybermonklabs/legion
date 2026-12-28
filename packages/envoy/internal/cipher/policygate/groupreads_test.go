package policygate

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// groupReadFixture is an App only the members of decisionGroup may ask for, in a deployment whose
// one group reader is reader, nil for none. Both sides of the gate read that one.
func groupReadFixture(t *testing.T, reader record.Directory, tags map[string]string) Inputs {
	t.Helper()
	stored := policytest.TypeSecret(decisionApp, decisionOwner, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS))
	stored.Tags[policy.TagGitHubOwners] = "acme"
	stored.Tags[policy.TagRequesters] = record.GroupPrefix + decisionGroup
	stored.Tags[policy.TagMaxGrant] = "1h"
	maps.Copy(stored.Tags, tags)
	// An empty list stands for no tag: the loader refuses a requesters tag that names nobody.
	if stored.Tags[policy.TagRequesters] == "" {
		delete(stored.Tags, policy.TagRequesters)
	}
	// The table names the tag's person or group, and a person for a service's App.
	owner := stored.Tags[policy.TagOwner]
	if !policy.ValidPersonOwner(owner) && !policy.ValidGroupOwner(owner) {
		owner = decisionOwner
	}
	loader := policytest.Loader(memory.New(stored), decisionService)
	loader.Groups = reader
	loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(`{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",`+scopedGitHub+`}`))
	loader.Configuration.ProjectChecks = true
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	in := Inputs{
		Inputs: cedarconvert.Inputs{
			Set: loader.ApplyProfiles(raw), Profiles: loader.Profiles, Sources: raw.Secrets,
			AppIDs: map[string]string{decisionApp: "123456"}, Owners: map[string]string{decisionApp: owner},
		},
		Served: func(name string) bool { return name == decisionApp },
	}
	if reader != nil {
		in.Groups = reader
	}
	if _, served := in.Set.Secrets[decisionRead]; !served {
		t.Fatalf("the fixture does not serve %s: %+v", decisionRead, raw.Refused)
	}
	return in
}

// TestGateKeepsAnUnreadGroupApartFromAnEmptyOne asks the same principals of each deployment. A
// grant pauses while its group is unread and ends once it is known to name nobody, so a converted
// side that took the one for the other would end grants today's broker keeps.
func TestGateKeepsAnUnreadGroupApartFromAnEmptyOne(t *testing.T) {
	const unread, unlisted = "deny: " + policy.ReasonRequesterGroupUnread, "deny: " + policy.ReasonNoPolicyPermits
	const bob = "bob@example.com"
	principals := []policy.Requester{
		{Person: true, Operator: bob}, {Holder: "bob-session", Operator: bob},
		{Person: true, Operator: decisionOwner}, {Holder: "nobodys-session"},
	}
	var cases, wholeCases Count
	for _, tc := range []struct {
		name   string
		reader record.Directory
		want   string // today's answer to Bob, and so the converted one
	}{
		{"no reader", nil, unread},
		{"a reader that did not read it", fixtureDirectory{}, unread},
		{"a group of nobody", fixtureDirectory{groups: map[string][]string{decisionGroup: {}}}, unlisted},
		{"a group of another person", fixtureDirectory{groups: map[string][]string{decisionGroup: {decisionOwner}}}, unlisted},
		{"a group of Bob", fixtureDirectory{groups: map[string][]string{decisionGroup: {bob}}}, "person by " + decisionOwner + " for 1s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := groupReadFixture(t, tc.reader, nil)
			snapshot := decisionSnapshot(t, decisionRows(t, in))
			secret := in.Set.Secrets[decisionRead]
			for _, r := range principals[:2] {
				before, err := legacyDecision(in.Set, secret, r, decisionLifetime{seconds: 1}, false)
				if err != nil || before.String() != tc.want {
					t.Fatalf("today = %s, %v; want %s", before, err, tc.want)
				}
				after, err := convertedDecision(snapshot, in.Groups, secret, r, decisionLifetime{seconds: 1}, false)
				if err != nil || after != before {
					t.Fatalf("converted = %s, %v; want %s", after, err, before)
				}
			}
			report := Report{Sources: map[string]Count{}}
			if err := compareDecisions(t.Context(), in, snapshot, principals, &report); err != nil || len(report.Differences) != 0 {
				t.Fatalf("differences %+v, %v; want none", report.Differences, err)
			}
			if cases == 0 {
				cases = report.Sources["by-name cases"]
			}
			if cases == 0 || report.Sources["by-name cases"] != cases {
				t.Fatalf("compared %d cases, and %d with another reader", report.Sources["by-name cases"], cases)
			}
			// The whole gate, over principals no reader adds to, with its controls and without.
			in.Principals = principals
			for _, controls := range []bool{false, true} {
				whole, err := Run(t.Context(), in, controls)
				if err != nil || len(whole.Differences) != 0 {
					t.Fatalf("gate with controls %t: %+v, %v; want no difference", controls, whole.Differences, err)
				}
				if unknown := slices.Contains(whole.Unknown, record.GroupPrefix+decisionGroup); unknown != (tc.want == unread) {
					t.Errorf("gate with controls %t reports the group unknown: %t; unknown %v", controls, unknown, whole.Unknown)
				}
				if wholeCases == 0 {
					wholeCases = whole.Sources["by-name cases"]
				}
				if wholeCases == 0 || whole.Sources["by-name cases"] != wholeCases {
					t.Errorf("gate with controls %t compared %d cases, and %d before", controls, whole.Sources["by-name cases"], wholeCases)
				}
			}
		})
	}
}

// TestGateNamesTheRequesterBeforeTheProject: today's evaluator reads who may ask before it reads
// the App's project, so somebody no rule names is told that, whatever the project is.
func TestGateNamesTheRequesterBeforeTheProject(t *testing.T) {
	const bob = "bob@example.com"
	closed := map[string]string{policy.TagProject: "PRIVATE"}
	slack := map[string]string{policy.TagProjectChannels: policy.ProjectChannelsSlack}
	states := map[string]policy.ProjectState{"PRIVATE": policy.ProjectPrivate, "OTHER": policy.ProjectPrivate}
	outside := policy.Requester{Person: true, Operator: bob, ProjectStates: states}
	inside, listing := outside, outside
	inside.Projects, inside.Named = []string{"PRIVATE"}, []string{"PRIVATE"}
	service := policy.Requester{Holder: "service-runner", Service: decisionService, ProjectStates: states}
	inService := service
	inService.Projects, inService.Named = []string{"PRIVATE"}, []string{"PRIVATE"}
	serviceOwned := map[string]string{
		policy.TagOwner: decisionService, policy.TagProject: "PRIVATE", policy.TagRequesters: record.GroupPrefix + decisionGroup + " " + decisionService,
	}
	// No list says who may ask, so the unread group only decides whether a person must approve.
	groupOwned := map[string]string{
		policy.TagOwner: record.GroupPrefix + decisionGroup, policy.TagProject: "PRIVATE", policy.TagRequesters: "",
	}
	session := policy.Requester{Holder: "bob-session", Operator: bob, ProjectStates: states}
	inSession := session
	inSession.Projects, inSession.Named = []string{"PRIVATE"}, []string{"PRIVATE"}
	listing.Projects, listing.Named = []string{"OTHER"}, []string{"OTHER"}
	member := fixtureDirectory{groups: map[string][]string{decisionGroup: {bob}}}
	empty := fixtureDirectory{groups: map[string][]string{decisionGroup: {}}}
	for _, tc := range []struct {
		name      string
		reader    record.Directory
		tags      map[string]string
		requester policy.Requester
		want      string
	}{
		{"unlisted, project closed to him", empty, closed, outside, "deny: " + policy.ReasonNoPolicyPermits},
		{"unread, project closed to him", nil, closed, outside, "deny: " + policy.ReasonRequesterGroupUnread},
		{"listed, project closed to him", member, closed, outside, "deny: " + policy.ReasonProjectNotNamed},
		{"listed, project open to him", member, closed, inside, "person by " + decisionOwner + " for 1s"},
		{"unlisted, channels need the proxy", empty, slack, listing, "deny: " + policy.ReasonNoPolicyPermits},
		{"unread, channels need the proxy", nil, slack, listing, "deny: " + policy.ReasonRequesterGroupUnread},
		{"listed, channels need the proxy", member, slack, listing, "deny: " + policy.ReasonProjectChannelsNeedAirlock},
		// A service's own App, whose list also names Bob's group: only the service is served.
		{"a service's App, unlisted, project closed", empty, serviceOwned, outside, "deny: " + policy.ReasonNoPolicyPermits},
		{"a service's App, unread, project closed", nil, serviceOwned, outside, "deny: " + policy.ReasonRequesterGroupUnread},
		{"a service's App, unread, project open", nil, serviceOwned, inside, "deny: " + policy.ReasonRequesterGroupUnread},
		{"a service's App, listed, project closed", member, serviceOwned, outside, "deny: " + policy.ReasonProjectNotNamed},
		{"a service's App, listed, project open", member, serviceOwned, inside, "deny: " + policy.ReasonNoPolicyPermits},
		{"a service's App, the service, project closed", empty, serviceOwned, service, "deny: " + policy.ReasonProjectNotNamed},
		{"a service's App, the service, project open", empty, serviceOwned, inService, "automatic for 1s"},
		// A group's App anybody may ask for: its unread owner group could only make the answer freer.
		{"a group's App, its group unread, project closed", nil, groupOwned, session, "deny: " + policy.ReasonProjectNotNamed},
		{"a group's App, its group unread, project open", nil, groupOwned, inSession, "person by " + record.GroupPrefix + decisionGroup + " for 1s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := groupReadFixture(t, tc.reader, tc.tags)
			snapshot := decisionSnapshot(t, decisionRows(t, in))
			before, err := legacyDecision(in.Set, in.Set.Secrets[decisionRead], tc.requester, decisionLifetime{seconds: 1}, false)
			if err != nil || before.String() != tc.want {
				t.Fatalf("today = %s, %v; want %s", before, err, tc.want)
			}
			report := Report{Sources: map[string]Count{}}
			if err := compareDecisions(t.Context(), in, snapshot, []policy.Requester{tc.requester}, &report); err != nil || len(report.Differences) != 0 || report.Sources["by-name cases"] == 0 {
				t.Fatalf("differences %+v over %d cases, %v; want none", report.Differences, report.Sources["by-name cases"], err)
			}
		})
	}
}
