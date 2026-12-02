package claim

import "testing"

// An issue's branch and the issue of a branch are one rule read in both directions: every branch
// IssueBranch builds names its issue again, and a branch of any other shape is no issue's, so the
// daemon neither records nor acts on a pull request or a push there.
func TestIssueBranchAndBranchIssueAreOneRule(t *testing.T) {
	for _, issue := range []string{"ACME-1", "ACME-208", "A1-9000"} {
		branch := IssueBranch(issue)
		if branch != "legion/"+issue {
			t.Fatalf("IssueBranch(%q) = %q, want legion/%s", issue, branch, issue)
		}
		if got, ok := BranchIssue(branch); !ok || got != issue {
			t.Fatalf("BranchIssue(%q) = %q, %t; want %q, true", branch, got, ok, issue)
		}
	}
	for _, branch := range []string{
		"main",
		"legion",
		"legion/",
		"legion/main",
		"legion/acme-1",
		"legion/ACME-1/x",
		"legion/ACME-",
		"legion/-1",
		"release/legion/ACME-1",
		"",
	} {
		if issue, ok := BranchIssue(branch); ok {
			t.Fatalf("BranchIssue(%q) = %q, true; want no issue", branch, issue)
		}
	}
}

func TestTaskBranchesRoundTripAndReserveNonTaskNames(t *testing.T) {
	for _, want := range []struct {
		branch, part string
	}{
		{"legion/ACME-1", ""},
		{"legion/ACME-1.d", "d"},
		{"legion/ACME-1.t-0123456789ab", "t-0123456789ab"},
		{"legion/ACME-1.d-2", "d-2"},
		{"legion/ACME-1.d.2", "d.2"},
		{"legion/ACME-1.d.10", "d.10"},
		{"legion/ACME-1.dddddddddddddddddddddddddddddddddddddddd", "dddddddddddddddddddddddddddddddddddddddd"},
	} {
		issue, part, ok := BranchTask(want.branch)
		if !ok || issue != "ACME-1" || part != want.part || TaskBranch(issue, part) != want.branch {
			t.Errorf("BranchTask(%q) = (%q, %q, %t), want round trip through TaskBranch", want.branch, issue, part, ok)
		}
		if _, own := BranchIssue(want.branch); own != (want.part == "") {
			t.Errorf("BranchIssue(%q) returned %t; only the issue's own branch counts", want.branch, own)
		}
	}
	for _, branch := range []string{
		"main", "legion/ACME-1.", "legion/ACME-1.D", "legion/ACME-1.-d",
		"legion/ACME-1.d/x", "legion/ACME-1.d.e", "legion/ACME-1.d.1",
		"legion/ACME-1.d.02", "legion/ACME-1.d.2.3", "legion/ACME-1..2",
		"legion/ACME-1.lock", "legion/ACME-1.removing", "legion/ACME-1.removing.2",
		"legion/ACME-1.join", "legion/ACME-1.join.2", "legion/acme-1.d",
		"legion/.d", "release/legion/ACME-1.d",
	} {
		if issue, part, ok := BranchTask(branch); ok || issue != "" || part != "" {
			t.Errorf("BranchTask(%q) = (%q, %q, %t), want no task branch", branch, issue, part, ok)
		}
	}
}

// A Legion head is an issue's or a task's branch that lives in the repository itself. A fork's
// pull request is none, whatever its branch is named: anyone may open one on a public repository,
// at any commit and under any name.
func TestALegionHeadIsALegionBranchOfTheRepositoryItself(t *testing.T) {
	for _, c := range []struct {
		branch       string
		inRepository bool
		issue        string
		ok           bool
	}{
		{"legion/ACME-1", true, "ACME-1", true},
		{"legion/ACME-1.tests", true, "ACME-1", true},
		{"legion/ACME-1", false, "", false},
		{"legion/ACME-1.tests", false, "", false},
		{"feature/faster-builds", true, "", false},
	} {
		if issue, ok := LegionHead(c.branch, c.inRepository); issue != c.issue || ok != c.ok {
			t.Errorf("LegionHead(%q, %t) = %q, %t; want %q, %t", c.branch, c.inRepository, issue, ok, c.issue, c.ok)
		}
	}
}

func TestALaterGiveOfASlugIsANameNoFirstGiveHas(t *testing.T) {
	if got := TaskBranchOfGive("ACME-1", "d", 1); got != "legion/ACME-1.d" {
		t.Fatalf("TaskBranchOfGive(d, 1) = %q, want the slug's own branch", got)
	}
	later := TaskBranchOfGive("ACME-1", "d", 2)
	if later != "legion/ACME-1.d.2" {
		t.Fatalf("TaskBranchOfGive(d, 2) = %q, want legion/ACME-1.d.2", later)
	}
	if first := TaskBranchOfGive("ACME-1", "d-2", 1); first == later {
		t.Fatalf("the first give of slug d-2 and the second of d are both %q", first)
	}
	for _, give := range []int{1, 2, 3, 12} {
		branch := TaskBranchOfGive("ACME-1", "d", give)
		issue, part, ok := BranchTask(branch)
		if !ok || issue != "ACME-1" || TaskBranch(issue, part) != branch {
			t.Errorf("BranchTask(%q) = %q, %q, %v; want the give read back", branch, issue, part, ok)
		}
	}
}
