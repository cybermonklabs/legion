package policygate

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const (
	gateOwnerGroup  = "owners@example.com"
	gatePolicyGroup = "policy@example.com"
	gateRosterGroup = "roster@example.com"
	gateTeamGroup   = "sre@example.com"
)

// groupsOnlyFixture is the records-only gate (BROKER_POLICY_GATE_PERSONS=records): no directory
// account, so cmd/cipherd leaves Inputs.Groups nil and no reader answers, while a group owns the
// App and the converted policy names a second group.
func groupsOnlyFixture(t *testing.T) Inputs {
	t.Helper()
	in := requestFixture(t, "FIRST_APP")
	in.Owners["FIRST_APP"] = record.GroupPrefix + gateOwnerGroup
	in.Groups = nil
	return in
}

func TestNamedGroupsWithoutAReaderAreUnknown(t *testing.T) {
	in := groupsOnlyFixture(t)
	report := Report{Sources: map[string]Count{}}
	people := readGroups(t.Context(), in, []string{record.GroupPrefix + gatePolicyGroup}, &report)
	if len(people) != 0 {
		t.Fatalf("a gate with no reader knows no member: %v", people)
	}
	for _, want := range []string{"group:" + gateOwnerGroup, "group:" + gatePolicyGroup} {
		if !slices.Contains(report.Unknown, want) {
			t.Fatalf("unknown = %v, want %s among them", report.Unknown, want)
		}
	}
	if len(report.Unknown) != 2 || report.Sources["groups"] != 0 {
		t.Fatalf("unknown = %v, groups read = %d", report.Unknown, report.Sources["groups"])
	}
}

// A database that holds a request decision or a live grant gets no bootstrap allowance
// (cmd/cipherd/policygate.go sets AllowUnknown from both counts), so a group whose members the
// gate could not read blocks it.
func TestANonemptyDatabaseBlocksOnAnUnreadNamedGroup(t *testing.T) {
	in := groupsOnlyFixture(t)
	report := Report{Sources: map[string]Count{}}
	readGroups(t.Context(), in, nil, &report)
	if report.ExitCode() != 3 {
		t.Fatalf("exit = %d, want 3 for unknown group members: %v", report.ExitCode(), report.Unknown)
	}
}

// P20: the empty-database bootstrap still passes while the report carries the unread group. The
// allowance survives because an unread group is unavailable evidence, not a missing population.
func TestTheEmptyDatabaseBootstrapKeepsItsAllowanceAndReportsTheGroup(t *testing.T) {
	in := groupsOnlyFixture(t)
	report := Report{Sources: map[string]Count{}, AllowUnknown: true}
	readGroups(t.Context(), in, nil, &report)
	if !report.AllowUnknown {
		t.Fatal("an unread group cleared the empty-database allowance, as a missing population would")
	}
	if report.ExitCode() != 0 || !slices.Contains(report.Unknown, "group:"+gateOwnerGroup) {
		t.Fatalf("bootstrap exit = %d, unknown = %v", report.ExitCode(), report.Unknown)
	}
}

func TestRecordsModeWithoutANamedGroupStaysSupported(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	in.Groups = nil
	report := Report{Sources: map[string]Count{}}
	if people := readGroups(t.Context(), in, nil, &report); len(people) != 0 {
		t.Fatalf("people = %v", people)
	}
	if len(report.Unknown) != 0 || report.Sources["groups"] != 0 || report.ExitCode() != 0 {
		t.Fatalf("a records-only gate that names no group: exit %d, %+v", report.ExitCode(), report)
	}
}

// fixtureDirectory is a configured directory: the gate reads each group it holds, with the
// members given, and reports any other name as one it could not read.
type fixtureDirectory struct{ groups map[string][]string }

func (d fixtureDirectory) Membership(group, login string) (bool, bool) {
	members, read := d.groups[group]
	return slices.Contains(members, login), read
}

func (d fixtureDirectory) GroupsOf(login string) []string { return d.groupsOf(login) }

func (d fixtureDirectory) GroupsListing(login string) []string { return d.groupsOf(login) }

func (d fixtureDirectory) groupsOf(login string) []string {
	var names []string
	for name, members := range d.groups {
		if slices.Contains(members, login) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (d fixtureDirectory) Want([]string) {}

func (d fixtureDirectory) ReadAll(context.Context) {}

func (d fixtureDirectory) WaitReads(context.Context) {}

func (d fixtureDirectory) Members(group string) ([]string, bool) {
	members, read := d.groups[group]
	return members, read
}

// The gate reports as unknown the groups its own comparison uses: a group a converted policy
// references, the roster's, and the owner and requester paths of the App secrets it compares. A
// records-mode deployment also serves group-owned secrets of other kinds, whose groups the
// serving broker reads and this gate never asks about: one of those must not turn records mode
// permanently red. The App here carries a token-value profile, so no installations path is
// exercised by this fixture.
func TestRecordsModeBlocksOnlyOnAGroupTheComparisonUses(t *testing.T) {
	const requesterGroup = "requesters@example.com"
	app := policytest.TypeSecret("FIRST_APP", requestOwner, policy.TierAgent, policy.TypeGitHubAppKMS, requestAppValue)
	app.Tags[policy.TagGitHubOwners] = "acme"
	app.Tags[policy.TagRequesters] = record.GroupPrefix + requesterGroup
	app.Tags[policy.TagMaxGrant] = "1h"
	stored := []memory.Secret{app, policytest.Secret("TEAM_TOKEN", record.GroupPrefix+gateTeamGroup, policy.TierAgent, "team-value")}
	loader := policytest.Loader(memory.New(stored...))
	loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(
		`{"name":"FIRST_APP_READ","source":"FIRST_APP","github":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read"},"value":"token"}}`))
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	set := loader.ApplyProfiles(raw)
	if !slices.Contains(set.GroupNames(), gateTeamGroup) || !slices.Contains(set.GroupNames(), requesterGroup) {
		t.Fatalf("fixture serves %v; want the non-App group and the App's requester group, refused %+v", set.GroupNames(), raw.Refused)
	}
	in := Inputs{
		Inputs:       cedarconvert.Inputs{Set: set, Sources: raw.Secrets, Owners: map[string]string{"FIRST_APP": record.GroupPrefix + gateOwnerGroup}},
		RosterGroups: []string{gateRosterGroup},
	}
	report := Report{Sources: map[string]Count{}}
	readGroups(t.Context(), in, []string{record.GroupPrefix + gatePolicyGroup}, &report)
	for _, want := range []string{gatePolicyGroup, gateRosterGroup, gateOwnerGroup, requesterGroup} {
		if !slices.Contains(report.Unknown, "group:"+want) {
			t.Fatalf("the comparison uses %s and did not report it: %v", want, report.Unknown)
		}
	}
	if slices.Contains(report.Unknown, "group:"+gateTeamGroup) {
		t.Fatalf("a group only a non-App secret names blocked the gate: %v", report.Unknown)
	}
	if !slices.Contains(report.UnreadGroups, "group:"+gateTeamGroup) {
		t.Fatalf("a group the gate read no member of was recorded nowhere: %+v", report.UnreadGroups)
	}
	if slices.Contains(report.UnreadGroups, "group:"+gateOwnerGroup) {
		t.Fatalf("a group the comparison consults was listed as one that does not block: %+v", report.UnreadGroups)
	}
	if report.ExitCode() != 3 {
		t.Fatalf("a nonempty database with a required unknown must exit 3, got %d", report.ExitCode())
	}
}

// The same inputs with a directory configured: the reader branch, which no test drove until now.
// A group the comparison consults and the directory could not read still blocks. A group only a
// non-App secret names does not block — the ruling — but it is recorded in UnreadGroups, because
// the members it would have supplied are principals of this comparison and are now absent from
// it. Without that the census simply enumerates fewer principals and says nothing.
func TestAnUnreadParityGroupIsRecordedWithoutBlocking(t *testing.T) {
	const requesterGroup = "requesters@example.com"
	app := policytest.TypeSecret("FIRST_APP", requestOwner, policy.TierAgent, policy.TypeGitHubAppKMS, requestAppValue)
	app.Tags[policy.TagGitHubOwners] = "acme"
	app.Tags[policy.TagRequesters] = record.GroupPrefix + requesterGroup
	app.Tags[policy.TagMaxGrant] = "1h"
	stored := []memory.Secret{app, policytest.Secret("TEAM_TOKEN", record.GroupPrefix+gateTeamGroup, policy.TierAgent, "team-value")}
	loader := policytest.Loader(memory.New(stored...))
	loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(
		`{"name":"FIRST_APP_READ","source":"FIRST_APP","github":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read"},"value":"token"}}`))
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	in := Inputs{
		Inputs:       cedarconvert.Inputs{Set: loader.ApplyProfiles(raw), Sources: raw.Secrets, Owners: map[string]string{"FIRST_APP": record.GroupPrefix + gateOwnerGroup}},
		RosterGroups: []string{gateRosterGroup},
		// The directory holds the roster group alone, so every other name comes back unread.
		Groups: fixtureDirectory{groups: map[string][]string{gateRosterGroup: {requestOwner}}},
	}
	report := Report{Sources: map[string]Count{}}
	people := readGroups(t.Context(), in, []string{record.GroupPrefix + gatePolicyGroup}, &report)
	if !slices.Contains(people, requestOwner) || report.Sources["groups"] != 1 {
		t.Fatalf("the group the directory holds was not read: people %v, groups read %d", people, report.Sources["groups"])
	}
	for _, want := range []string{gatePolicyGroup, gateOwnerGroup, requesterGroup} {
		if !slices.Contains(report.Unknown, "group:"+want) {
			t.Fatalf("the comparison uses %s and its failed read was not reported: %v", want, report.Unknown)
		}
	}
	if slices.Contains(report.Unknown, "group:"+gateTeamGroup) {
		t.Fatalf("a group only a non-App secret names blocked the gate: %v", report.Unknown)
	}
	if !slices.Contains(report.UnreadGroups, "group:"+gateTeamGroup) {
		t.Fatalf("a parity group the directory could not read was recorded nowhere: %+v", report.UnreadGroups)
	}
	if report.ExitCode() != 3 {
		t.Fatalf("a nonempty database with a required unknown must exit 3, got %d", report.ExitCode())
	}
}

// The near miss: with no group the comparison consults, a parity group that stays unread is
// recorded and the gate still exits 0. A rule that blocked on UnreadGroups would fail here.
func TestAnUnreadParityGroupAloneDoesNotBlock(t *testing.T) {
	stored := []memory.Secret{policytest.Secret("TEAM_TOKEN", record.GroupPrefix+gateTeamGroup, policy.TierAgent, "team-value")}
	loader := policytest.Loader(memory.New(stored...))
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	in := Inputs{
		Inputs: cedarconvert.Inputs{Set: loader.ApplyProfiles(raw), Sources: raw.Secrets},
		Groups: fixtureDirectory{groups: map[string][]string{}},
	}
	report := Report{Sources: map[string]Count{}}
	readGroups(t.Context(), in, nil, &report)
	if len(report.Unknown) != 0 || report.ExitCode() != 0 {
		t.Fatalf("a parity group alone must not block: exit %d, unknown %v", report.ExitCode(), report.Unknown)
	}
	if !slices.Contains(report.UnreadGroups, "group:"+gateTeamGroup) {
		t.Fatalf("it must still be recorded: %+v", report.UnreadGroups)
	}
}

// The control witness's owner group must be one no input and no converted policy names, so the
// wrapper that answers for it answers for no group the deployment configured. A group a converted
// policy names reaches that choice through the one union readGroups reads: dropping those names,
// as a nil argument would, leaves the witness holding the base address itself.
func TestTheControlWitnessAvoidsAGroupOnlyAConvertedPolicyNames(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	out, witness, _, err := addControlWitness(t.Context(), in, nil, []string{record.GroupPrefix + controlGroupBase})
	if err != nil {
		t.Fatal(err)
	}
	if owner := out.Owners[witness]; owner == "" || owner == record.GroupPrefix+controlGroupBase {
		t.Fatalf("the control witness %s owns %q; want a group no converted policy names", witness, owner)
	}
}
