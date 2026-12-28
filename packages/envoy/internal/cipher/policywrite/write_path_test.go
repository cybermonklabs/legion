package policywrite

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// profileName is the converted profile the recorded request decisions were made under.
const profileName = app + ".read"

// usePermit admits every principal to the profile at the automatic kind, as a converted use
// permit does.
const usePermit = `permit (principal, action == Action::"use", resource == Profile::"` + profileName + `") when { context.decision == "automatic" };`

// widgetsForbid refuses the profile on one repository and leaves every other request alone.
const widgetsForbid = `forbid (principal, action == Action::"use", resource == Profile::"` + profileName + `") when { context.target has repository && context.target.repository == GitHubRepository::"acme/widgets" };`

// profileRows is the fixture with a converted profile of Ada's credential and its use permit.
func profileRows() policyrev.Rows {
	rows := appRows(permitRow("converted/"+app+"/use/"+profileName+"/1", []string{app}, usePermit))
	rows.Profiles = []policyrev.ProfileRow{{Name: profileName, Credential: app,
		GitHub: json.RawMessage(`{"accounts":["acme"],"permissions":{"metadata":"read"},"value":"installations"}`)}}
	return rows
}

// TestConfirmNeedsItsOwnCurrentReport refuses a confirmation with no report hash, with the hash of
// another report, and after another change moved the revision, and requires that each writes
// nothing.
func TestConfirmNeedsItsOwnCurrentReport(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows())
	r.signIn(ada)
	first := r.propose(ada, "api", policyFile(policyfile.Policy{ID: "team/first", Text: validLifetime}))
	second := r.propose(ada, "api", policyFile(policyfile.Policy{ID: "team/second", Text: validFloor}))

	_, err := r.service.Confirm(t.Context(), first.ID, ada, "")
	if refusal := refusalOf(t, "a confirm with no report hash", err); refusal.Code != "POLICY_REPORT_STALE" {
		t.Fatalf("a confirm with no report hash was refused %s; want POLICY_REPORT_STALE", refusal.Code)
	}
	r.wroteNothing("a confirm with no report hash")

	_, err = r.service.Confirm(t.Context(), first.ID, ada, second.ReportHash)
	if refusal := refusalOf(t, "a confirm with another report's hash", err); refusal.Code != "POLICY_REPORT_STALE" {
		t.Fatalf("a confirm with another report's hash was refused %s; want POLICY_REPORT_STALE", refusal.Code)
	}
	r.wroteNothing("a confirm with another report's hash")
	if first.ReportHash == second.ReportHash {
		t.Fatal("two changes of different content were given one report hash, so the case above proves nothing")
	}

	r.confirm(second)
	r.wrote("the second change", 2, 1)
	revisions, audits := r.counts()
	_, err = r.service.Confirm(t.Context(), first.ID, ada, first.ReportHash)
	if refusal := refusalOf(t, "a confirm after the revision moved", err); refusal.Code != "POLICY_REPORT_STALE" {
		t.Fatalf("a confirm after the revision moved was refused %s; want POLICY_REPORT_STALE", refusal.Code)
	}
	if nowRevisions, nowAudits := r.counts(); nowRevisions != revisions || nowAudits != audits {
		t.Fatalf("a confirm after the revision moved wrote %d revisions and %d audit rows over %d and %d", nowRevisions, nowAudits, revisions, audits)
	}
}

// TestEachSurfaceWritesOneRevisionAndOneRowPerItem confirms a change from the API, from the
// command and as a file of two items, each with its own current report.
func TestEachSurfaceWritesOneRevisionAndOneRowPerItem(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows())
	r.signIn(ada)
	for i, surface := range []struct {
		via   string
		items []policyfile.Policy
	}{
		{"api", []policyfile.Policy{{ID: "team/api", Text: validLifetime}}},
		{"command", []policyfile.Policy{{ID: "team/command", Text: validFloor}}},
		{"file", []policyfile.Policy{
			{ID: "team/file-one", Text: strings.Replace(validLifetime, `"900s"`, `"600s"`, -1)},
			{ID: "team/file-two", Text: `permit (principal == Person::"` + bob + `", action == Action::"use", resource == Credential::"` + app + `") when { context.decision == "person" };`},
		}},
	} {
		change := r.propose(ada, surface.via, policyFile(surface.items...))
		if change.Via != surface.via {
			t.Fatalf("a change proposed via %s records %q", surface.via, change.Via)
		}
		head := r.confirm(change)
		if head.Revision != int64(i+2) {
			t.Fatalf("the %s change committed revision %d; want %d", surface.via, head.Revision, i+2)
		}
		for _, item := range surface.items {
			if !r.holdsPolicy(item.ID) {
				t.Fatalf("the %s change did not store %s", surface.via, item.ID)
			}
		}
	}
	r.wrote("the three surfaces", 4, 4)
}

// TestFaultAfterTheRevisionWriteWritesNothing injects a failure between the revision write and
// the item rows, and requires the whole transaction to leave nothing.
func TestFaultAfterTheRevisionWriteWritesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows())
	r.signIn(ada)
	change := r.propose(ada, "api", policyFile(policyfile.Policy{ID: "team/lifetime", Text: validLifetime}))
	injected := errors.New("injected after the revision write")
	r.st.PolicyChangeFault = func(stage string) error {
		if stage == "after-revision" {
			return injected
		}
		return nil
	}
	if _, err := r.service.Confirm(t.Context(), change.ID, ada, change.ReportHash); !errors.Is(err, injected) {
		t.Fatalf("the injected fault answered %v; want it to fail the confirm", err)
	}
	r.wroteNothing("a confirm that failed after the revision write")
	if r.holdsPolicy("team/lifetime") {
		t.Fatal("the policy row landed although the transaction failed")
	}
	r.st.PolicyChangeFault = nil
	r.confirm(change)
	r.wrote("the same change with no fault", 2, 1)
}

// TestDryRunListsTheAlteredRequestDecision records two request decisions on one profile and
// proposes a change that alters the first and not the second. Its two controls are in the same
// test: a report that omits the recorded decisions lists neither, and one that lists each lists
// both, and the test fails on either.
func TestDryRunListsTheAlteredRequestDecision(t *testing.T) {
	t.Parallel()
	r := newRig(t, profileRows())
	r.signIn(ada)
	r.recordDecision("acme/widgets")
	r.recordDecision("acme/gadgets")
	file := policyFile(policyfile.Policy{ID: "team/no-widgets", Text: widgetsForbid})

	changed := r.changedRepositories(r.propose(ada, "api", file))
	if !slices.Equal(changed, []string{"acme/widgets"}) {
		t.Fatalf("the report lists the repositories %v; want acme/widgets alone", changed)
	}

	r.service.hooks.OmitRequestDecisions = true
	if omitted := r.changedRepositories(r.propose(ada, "api", file)); len(omitted) != 0 {
		t.Fatalf("the report builder that omits request decisions still listed %v", omitted)
	}
	r.service.hooks.OmitRequestDecisions = false

	r.service.hooks.ListEveryRequestDecision = true
	if listed := r.changedRepositories(r.propose(ada, "api", file)); !slices.Equal(listed, []string{"acme/gadgets", "acme/widgets"}) {
		t.Fatalf("the report builder that lists every request decision listed %v; want both repositories", listed)
	}
}

// TestDryRunUnknownWhenRecordsDropped requires a window that dropped a record to read UNKNOWN and
// never clean, and a window with no drop to read complete. The control is in the same test: a
// report builder that ignores the drop counts reads the first window complete, and the test fails
// on it.
func TestDryRunUnknownWhenRecordsDropped(t *testing.T) {
	t.Parallel()
	r := newRig(t, profileRows())
	r.signIn(ada)
	r.recordDecision("acme/widgets")
	dropped := time.Now().Add(-2 * time.Hour)
	if err := r.st.RecordRequestDecisions(t.Context(), nil, []store.DecisionDrop{{Replica: "pod-a", Minute: dropped, Dropped: 1}}); err != nil {
		t.Fatal(err)
	}
	file := policyFile(policyfile.Policy{ID: "team/no-widgets", Text: widgetsForbid})

	proposed := r.propose(ada, "api", file)
	// The page reads the replay out of this member by name (approval.policyReplayOf). A report
	// that writes it under another name leaves every page showing a clean replay for a window
	// that dropped records, which is the one state it must never invent.
	if !strings.Contains(string(proposed.Report), `"request_decision_replay"`) {
		t.Fatalf("the report writes no request_decision_replay member: %s", proposed.Report)
	}
	first := r.replayOf(proposed)
	if first.State != ReplayUnknown || first.Dropped != 1 {
		t.Fatalf("the window that dropped a record reads %+v; want UNKNOWN with 1 dropped", first)
	}

	r.service.Window = time.Hour
	if clean := r.replayOf(r.propose(ada, "api", file)); clean.State != ReplayComplete || clean.Dropped != 0 {
		t.Fatalf("a window with no drop reads %+v; want complete with none dropped", clean)
	}
	r.service.Window = 0

	r.service.hooks.IgnoreDropCounts = true
	if ignored := r.replayOf(r.propose(ada, "api", file)); ignored.State != ReplayComplete {
		t.Fatalf("the report builder that ignores the drop counts reads %+v; want it to read the dropped window clean, which is what this test must fail on", ignored)
	}
}

// TestNoteOnAConvertedPolicySaves puts an existing converted policy again with an added note, by
// the credential's owner.
func TestNoteOnAConvertedPolicySaves(t *testing.T) {
	t.Parallel()
	r := newRig(t, profileRows())
	r.signIn(ada)
	id := "converted/" + app + "/use/" + profileName + "/1"
	change := r.propose(ada, "command", policyFile(policyfile.Policy{ID: id, Text: `@note("widened by its owner on review") ` + usePermit}))
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("the note committed revision %d; want 2", head.Revision)
	}
	r.wrote("a note added to a converted policy", 2, 1)
}

// recordDecision records one allowed proxy decision of the fixture profile on repository.
func (r *rig) recordDecision(repository string) {
	r.t.Helper()
	if err := r.st.RecordRequestDecisions(r.t.Context(), []store.RequestDecision{{
		Revision: r.head.Revision, Route: "proxy", Principal: "person:" + ada, Profile: profileName,
		Kind: "automatic", LifetimeSeconds: 60, Repositories: []string{repository},
		RequestType: []string{"metadata:read"}, Host: "api.github.com", Method: "GET",
		Path: "/repos/" + repository, Allowed: true, Policies: []string{"converted/" + app + "/use/" + profileName + "/1"},
	}}, nil); err != nil {
		r.t.Fatal(err)
	}
}

// reportOf is the dry run a change carries.
func (r *rig) reportOf(change policyfile.Change) report {
	r.t.Helper()
	var out report
	if err := json.Unmarshal(change.Report, &out); err != nil {
		r.t.Fatalf("read the report of %s: %v", change.ID, err)
	}
	return out
}

// changedRepositories is each repository the report names in a request-decision entry, sorted.
func (r *rig) changedRepositories(change policyfile.Change) []string {
	r.t.Helper()
	var named []string
	for _, entry := range r.reportOf(change).Entries {
		if entry.Case != "proxy" {
			continue
		}
		_, repository, found := strings.Cut(entry.Detail, " on ")
		if !found {
			r.t.Fatalf("a request-decision entry names no repository: %+v", entry)
		}
		named = append(named, repository)
	}
	slices.Sort(named)
	return slices.Compact(named)
}

// replayOf is the report's request-decision replay state.
func (r *rig) replayOf(change policyfile.Change) replay {
	r.t.Helper()
	return r.reportOf(change).Counts.Replay
}
