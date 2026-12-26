package policygate

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

const (
	gateOwnerGroup  = "owners@example.com"
	gatePolicyGroup = "policy@example.com"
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
