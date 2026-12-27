package projection

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// withStoredWait is issue with wait as its stored wait (issues.close_wait).
func withStoredWait(t *testing.T, issue record.Issue, wait record.StoredWait) record.Issue {
	t.Helper()
	encoded, err := json.Marshal(wait)
	if err != nil {
		t.Fatalf("encode the stored wait of %s: %v", issue.Key, err)
	}
	issue.CloseWait = encoded
	return issue
}

// The state names what each issue's close waits for (D11): an issue in verifying carries
// `closeWait` with each item of its stored wait and since when it stands, since when the issue
// waits and how many next changes it started, and its `why` reads `waiting`, naming the first thing
// the close waits for. An issue in retro or merging that holds a reported defect carries
// `closeWait` with its defects alone, whatever else an earlier wait left in its record, since
// nothing else of the close is read before the merge. An issue in retro with no stored wait, and
// one in merging whose wait holds no defect, carry none.
func TestTheStateNamesWhatTheCloseWaitsFor(t *testing.T) {
	merged := projectedAt.Add(-3 * time.Hour)
	entered := merged.Add(time.Minute)
	read := merged.Add(time.Hour)
	reported := merged.Add(2 * time.Hour)
	nextLook := projectedAt.Add(time.Hour)
	reason := record.WaitReason{ID: 7, Kind: record.DefectKindDefect, Text: "the retry never stops", Role: claim.RoleMerger,
		Head: "4d2f6a0c8e1b3d5f7a9c0e2b4d6f8a1c3e5b7d90", Since: reported}

	verifying := lineIssue("LEGION-800", "LEGION-800", "testing", phase.Verifying, "A")
	verifying.CloseWaitSince = &merged
	verifying.NextChanges = 2
	verifying = withStoredWait(t, verifying, record.StoredWait{
		Entered:      entered,
		Checks:       []record.WaitCheck{{ID: "c-after", When: "after_merge", Answer: "no", Reason: "fail", Since: read}},
		Production:   &record.WaitProduction{State: "open", Generation: 1, MergeSHA: "c0ffee", NextLookAt: &nextLook, Since: entered},
		OpenChildren: []record.WaitIssue{{Key: "LEGION-850", Status: "backlog", Since: read}},
		Defects:      []record.WaitReason{reason},
	})
	retro := lineIssue("LEGION-801", "LEGION-801", "retro", phase.Retro, "B")
	retro.NextChanges = 1
	retro = withStoredWait(t, retro, record.StoredWait{
		Entered: entered,
		Checks:  []record.WaitCheck{{ID: "c-old", When: "after_merge", Answer: "no", Reason: "fail", Since: read}},
		Defects: []record.WaitReason{reason},
	})
	store := projectionStore{
		issues: []record.Issue{
			verifying,
			retro,
			lineIssue("LEGION-802", "LEGION-802", "retro", phase.Retro, "C"),
			withStoredWait(t, lineIssue("LEGION-803", "LEGION-803", "retro", phase.Merging, "D"), record.StoredWait{Entered: entered}),
		},
		lifecycles: []string{"LEGION-800", "LEGION-801", "LEGION-802", "LEGION-803"},
	}

	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}

	want := &api.CloseWaitView{
		Since:        &merged,
		Checks:       []api.CloseWaitCheckView{{ID: "c-after", When: "after_merge", Answer: "no", Reason: "fail", Since: read}},
		Production:   &api.CloseWaitProductionView{State: "open", Generation: 1, Merge: "c0ffee", NextLookAt: &nextLook, Since: entered},
		OpenChildren: []api.CloseWaitIssueView{{Key: "LEGION-850", Status: "backlog", Since: read}},
		Defects: []api.CloseWaitDefectView{{ID: "7", Kind: "defect", Role: "merger", Text: "the retry never stops",
			Head: "4d2f6a0c8e1b3d5f7a9c0e2b4d6f8a1c3e5b7d90", Since: reported}},
		NextChanges: 2,
	}
	if got := got.Issues["LEGION-800"].CloseWait; !reflect.DeepEqual(got, want) {
		t.Errorf("LEGION-800's closeWait = %+v, want %+v", got, want)
	}
	why := got.Issues["LEGION-800"].Why
	if why == nil || why.State != api.WhyWaiting || !strings.Contains(why.Reason, "c-after") {
		t.Errorf("LEGION-800's why = %+v, want waiting, naming c-after, the first thing its close waits for", why)
	}

	wantRetro := &api.CloseWaitView{Defects: want.Defects, NextChanges: 1}
	if got := got.Issues["LEGION-801"].CloseWait; !reflect.DeepEqual(got, wantRetro) {
		t.Errorf("LEGION-801's closeWait = %+v, want its reported defect alone, %+v", got, wantRetro)
	}
	for _, key := range []string{"LEGION-802", "LEGION-803"} {
		if got := got.Issues[key].CloseWait; got != nil {
			t.Errorf("%s's closeWait = %+v, want none", key, got)
		}
	}
}

func TestTheStateNamesAnApprovedCheckMissingFromTheRead(t *testing.T) {
	since := projectedAt.Add(-time.Hour).UTC()
	issue := lineIssue("LEGION-820", "LEGION-820", "testing", phase.Verifying, "A")
	issue.CloseWaitSince = &since
	var err error
	issue.CloseWait, err = json.Marshal(map[string]any{"unlisted": record.WaitUnapproved{
		Checks: []string{"c-unlisted"}, Since: since,
	}})
	if err != nil {
		t.Fatal(err)
	}
	store := projectionStore{issues: []record.Issue{issue}, lifecycles: []string{issue.Key}}
	state, err := Project(t.Context(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatal(err)
	}
	got := state.Issues[issue.Key]
	if got.CloseWait == nil || len(got.CloseWait.Checks) != 1 {
		t.Fatalf("closeWait = %+v, want the unlisted check", got.CloseWait)
	}
	check := got.CloseWait.Checks[0]
	if check.ID != "c-unlisted" || check.Answer != "" || !check.Since.Equal(since) {
		t.Fatalf("check = %+v, want c-unlisted with no answer since %s", check, since)
	}
	if got.Why == nil || got.Why.State != api.WhyWaiting || !strings.Contains(got.Why.Reason, "c-unlisted") {
		t.Fatalf("why = %+v, want the unlisted check named in the wait", got.Why)
	}
}

// A close wait whose unapproved checks are nil marshals no `null` at the keys the contracts' schema
// reads: `api.CloseWaitUnapprovedView.Checks` carries `omitempty`, so the projection leaves a nil
// list off the wire rather than writing `"checks":null`, which legion-api.ts reads as a
// `z.array(z.string())` and refuses, and with it the whole state body.
func TestACloseWaitWithNilChecksMarshalsNoNull(t *testing.T) {
	since := projectedAt.Add(-time.Hour)
	issue := lineIssue("LEGION-820", "LEGION-820", "testing", phase.Verifying, "A")
	issue.CloseWaitSince = &since
	issue = withStoredWait(t, issue, record.StoredWait{Entered: since, Unapproved: &record.WaitUnapproved{Since: since}})
	store := projectionStore{issues: []record.Issue{issue}, lifecycles: []string{"LEGION-820"}}

	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	wait := got.Issues["LEGION-820"].CloseWait
	if wait == nil || wait.Unapproved == nil {
		t.Fatalf("LEGION-820's closeWait = %+v, want an unapproved wait", wait)
	}
	encoded, err := json.Marshal(wait)
	if err != nil {
		t.Fatalf("marshal the close wait: %v", err)
	}
	if strings.Contains(string(encoded), "null") {
		t.Errorf("the close wait marshals %s, want no null at any key the contracts read", encoded)
	}
}

// closeWaitReason reads a whole sentence for every stored wait, including one whose words the
// daemon wrote empty: each item's clause is left off when its value is empty (closeWaitItem), so
// an unread cause, an unapproved check list, a production state, an issue's status or a defect's
// role that is empty drops its clause rather than trailing a bare "." or ": .".
func TestCloseWaitReasonReadsWholeWithEmptyFields(t *testing.T) {
	const prefix = "It waits in verifying, and its close waits for "
	for _, tc := range []struct {
		name string
		wait *api.CloseWaitView
		want string
	}{
		{
			name: "a defect with no role",
			wait: &api.CloseWaitView{Defects: []api.CloseWaitDefectView{{ID: "7"}}},
			want: prefix + "defect 7, which its next change carries.",
		},
		{
			name: "a check with no answer and no reason",
			wait: &api.CloseWaitView{Checks: []api.CloseWaitCheckView{{ID: "c-after"}}},
			want: prefix + "check c-after, which has no answer yet.",
		},
		{
			name: "a check with no answer but a reason",
			wait: &api.CloseWaitView{Checks: []api.CloseWaitCheckView{{ID: "c-after", Reason: "the run did not finish"}}},
			want: prefix + "check c-after, which has no answer yet: the run did not finish.",
		},
		{
			name: "an unread cause that is empty",
			wait: &api.CloseWaitView{Unread: &api.CloseWaitUnreadView{}},
			want: prefix + "a read of its checks that counts.",
		},
		{
			name: "an unapproved wait with no checks",
			wait: &api.CloseWaitView{Unapproved: &api.CloseWaitUnapprovedView{}},
			want: prefix + "a person's approval of its Verification document.",
		},
		{
			name: "a production check with no state",
			wait: &api.CloseWaitView{Production: &api.CloseWaitProductionView{Generation: 3}},
			want: prefix + "its production check of generation 3.",
		},
		{
			name: "an issue beneath with no status",
			wait: &api.CloseWaitView{Beneath: []api.CloseWaitIssueView{{Key: "LEGION-9"}}},
			want: prefix + "LEGION-9 beneath it.",
		},
		{
			name: "an open child with no status",
			wait: &api.CloseWaitView{OpenChildren: []api.CloseWaitIssueView{{Key: "LEGION-9"}}},
			want: prefix + "its open child LEGION-9.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := closeWaitReason(tc.wait); got != tc.want {
				t.Errorf("closeWaitReason = %q, want %q", got, tc.want)
			}
		})
	}
}

// A verifying issue under a parked tree reads its tree's held word, not what its close waits for:
// the park holds every member of the tree, so that nothing of it will move is what a reader of
// such an issue asks about, and the verifying arm of `why` that names the close stands after the
// held and blocked arms, so a tree or link word wins over it (why.go).
func TestAVerifyingIssueUnderAParkedTreeReadsItsHeldWord(t *testing.T) {
	expired := projectedAt.Add(-time.Hour)
	parkedRoot := treeRoot("LEGION-100", "backlog", phase.Admitted)
	parkedRoot.LingerUntil = &expired
	child := treeMember("LEGION-101", "LEGION-100", "LEGION-100", "testing", phase.Verifying)
	store := projectionStore{issues: []record.Issue{parkedRoot, child}}

	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	want := &api.WhyView{State: api.WhyUnlisted,
		Reason: "Its tree is parked: LEGION-100 stands in backlog or icebox, and the daemon starts no issue of that tree until that root is put back at todo."}
	if why := got.Issues["LEGION-101"].Why; why == nil || *why != *want {
		t.Errorf("LEGION-101's why = %+v, want %+v", got.Issues["LEGION-101"].Why, want)
	}
}

// A verifying issue of a tree whose root's request for new work waits for the read of its earlier
// merge reads that tree's held word, root_merge_read, in place of what its close waits for (why.go's
// treeStopped): nothing of the tree moves while the read stands. The control is the same member
// under a root a person closed whose linger runs and that nobody asked new work of, which reads
// tree_closed.
func TestAVerifyingIssueOfATreeWhoseRootWaitsForItsMergeReadReadsItsHeldWord(t *testing.T) {
	lingering := projectedAt.Add(time.Hour)
	for _, tc := range []struct {
		name      string
		status    string
		mergeRead bool
		want      string
	}{
		{name: "a root whose request waits for its merge read", status: "todo", mergeRead: true,
			want: "Its tree's root, LEGION-100, has a request for new work that waits for the daemon's read of its earlier merge, " +
				"and the daemon starts no issue of that tree until that read places the root, or, where Legion cannot tell whether that merge happened, until a person ends the wait."},
		{name: "a closed root whose linger runs", status: "done",
			want: "Its tree is closed: LEGION-100 has finished, or lingers after leaving the workflow, " +
				"or waits in the line for the promotion that opens its tree again, and the daemon starts no issue of that tree; " +
				"in the last case that root's promotion ends this hold."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := treeRoot("LEGION-100", tc.status, phase.Done)
			root.LingerUntil, root.MergeReadWaits = &lingering, tc.mergeRead
			child := treeMember("LEGION-101", "LEGION-100", "LEGION-100", "testing", phase.Verifying)
			got, err := Project(context.Background(), Inputs{Store: projectionStore{issues: []record.Issue{root, child}},
				Project: "LEGION", Now: projectedAt})
			if err != nil {
				t.Fatalf("Project: %v", err)
			}
			want := &api.WhyView{State: api.WhyUnlisted, Reason: tc.want}
			if why := got.Issues["LEGION-101"].Why; why == nil || *why != *want {
				t.Errorf("LEGION-101's why = %+v, want %+v", got.Issues["LEGION-101"].Why, want)
			}
		})
	}
}
