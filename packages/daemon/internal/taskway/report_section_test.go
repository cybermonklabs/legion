package taskway

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
)

// shownReport runs the command that section shows, in a shell whose dispatch prints its --body, and
// reads the body as Dispatch does. It gives the names of the body's fields and the text below the command.
func shownReport(t *testing.T, section string) (report.Facts, []string, string) {
	t.Helper()
	parts := strings.Split(section, "```")
	if len(parts) != 3 || !strings.HasPrefix(parts[1], "sh\n"+ReportCommand+" --body ") {
		t.Fatalf("the section shows %d code blocks, want one shell block that starts with %q:\n%s", len(parts)/2, ReportCommand+" --body", section)
	}
	program, operation, _ := strings.Cut(ReportCommand, " ")
	shell := exec.Command("sh", "-c", program+`() { test "$#:$1:$2" = "3:`+operation+`:--body" && printf %s "$3"; }`+strings.TrimPrefix(parts[1], "sh"))
	body, err := shell.CombinedOutput()
	if err != nil {
		t.Fatalf("the shell refuses the shown command: %v\n%s", err, body)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("the shown body is no JSON object: %v\n%s", err, body)
	}
	names := slices.Sorted(maps.Keys(fields))
	fields["launch"], fields["binding_id"] = json.RawMessage(`3`), json.RawMessage(`"binding-9"`)
	sent, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(sent))
	decoder.DisallowUnknownFields()
	var submission report.Submission
	if err := decoder.Decode(&submission); err != nil {
		t.Fatalf("Dispatch's report type refuses the shown body: %v\n%s", err, sent)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Errorf("the shown body goes on after its object: %v", err)
	}
	return submission.Facts, names, parts[2]
}

func TestTheShownReportCommandSendsAReportThatDispatchTakesFromTheRole(t *testing.T) {
	t.Parallel()
	const head, merge = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"
	for name, tc := range map[string]struct {
		task Task
		// commit is the one commit that Dispatch takes. Empty: any that the agent gives.
		commit  string
		verdict bool
		// noCommit says that the role's work is no commit.
		noCommit bool
		// rates says that the role rates the plan.
		rates bool
	}{
		"an implementer":                        {task: Task{Role: "implementer"}},
		"a planner that the plan defines":       {task: Task{Role: "scout", Type: "planning"}, noCommit: true},
		"an implementer that the plan defines":  {task: Task{Role: "porter", Type: "implementation"}},
		"a tester that the repository defines":  {task: Task{Role: "prober", RoleType: "testing", Revision: head}, commit: head, verdict: true},
		"a planner that the repository defines": {task: Task{Role: "scout", RoleType: "planning"}, noCommit: true},
		"a tester that the plan defines":        {task: Task{Role: "prober", Type: "testing", Revision: head}, commit: head, verdict: true},
		"a reviewer that the plan defines":      {task: Task{Role: "checker", Type: "review", Revision: head}, commit: head, verdict: true},
		// Its role has the type of a review, and its task has none.
		"a retro that Dispatch makes": {task: Task{Role: "retro", RoleType: "review", Revision: head, Repository: "acme/gears", PullRequest: 31},
			noCommit: true, rates: true},
		"a retro that the plan makes a review":     {task: Task{Role: "retro", Type: "review", Revision: head}, commit: head, verdict: true, rates: true},
		"a retro that checks another task":         {task: Task{Role: "retro", Revision: head, Judges: []string{"retry"}}, commit: head, verdict: true, rates: true},
		"a retro that changes the repository":      {task: Task{Role: "retro", Type: "implementation"}, rates: true},
		"a retro that the plan makes a test":       {task: Task{Role: "retro", Type: "testing", Revision: head}, commit: head, verdict: true, rates: true},
		"a joiner":                                 {task: Task{Role: "joiner"}},
		"a planner":                                {task: Task{Role: "planner"}, noCommit: true},
		"an implementer whose task checks another": {task: Task{Role: "implementer", Judges: []string{"retry"}}, verdict: true},
		"a planner whose task checks another":      {task: Task{Role: "planner", Judges: []string{"retry"}}, noCommit: true, verdict: true},
		"a tester of a pull request": {commit: head, verdict: true,
			task: Task{Role: "tester", Revision: head, Repository: "acme/gears", PullRequest: 31, Judges: []string{"retry"}}},
		"a tester with no commit of its launch": {task: Task{Role: "tester", Judges: []string{"retry"}}, verdict: true},
		"a reviewer": {commit: head, verdict: true,
			task: Task{Role: "reviewer", Revision: head, Repository: "acme/gears", PullRequest: 31, Judges: []string{"retry"}}},
		"a merger of delivered work":   {task: Task{Role: "merger", Revision: head, Repository: "acme/gears", PullRequest: 31, Delivers: true}},
		"a merger that the plan names": {task: Task{Role: "merger", Revision: head, Repository: "acme/gears", PullRequest: 31}},
		"a merger that the plan names and that checks another task": {commit: head, verdict: true,
			task: Task{Role: "merger", Revision: head, Repository: "acme/gears", Judges: []string{"retry"}}},
		"a merger of work with no pull request": {task: Task{Role: "merger", Revision: head, Repository: "acme/gears", Delivers: true}},
		"a check in production": {commit: merge, verdict: true,
			task: Task{Role: "tester", Type: "production", Production: true, Revision: merge, Repository: "acme/gears", PullRequest: 31}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			section := tc.task.ReportSection()
			facts, names, prose := shownReport(t, section)
			for _, name := range []string{"launch", "binding_id", "session", "start"} {
				if slices.Contains(names, name) || strings.Contains(section, "`"+name+"`") {
					t.Errorf("the section asks for %s, which the command or the login gives", name)
				}
			}
			for _, name := range names {
				if !strings.Contains(prose, "- `"+name+"`: ") {
					t.Errorf("the section does not say what %s holds", name)
				}
			}
			if facts.Summary == "" {
				t.Error("the shown report has no summary, and Dispatch takes none without one")
			}
			if takes := report.HandoffPhase(tc.task.Role) != ""; (facts.Body != "") != takes {
				t.Errorf("the shown report has the body %q, and Dispatch takes a body from the %s: %t", facts.Body, tc.task.Role, takes)
			}
			if facts.Body != "" {
				if refusal := report.ValidateBody(facts.Body); refusal != nil {
					t.Errorf("Dispatch refuses the shown body: %+v", refusal)
				}
			}
			if (facts.Verdict == "pass" || facts.Verdict == "fail") != tc.verdict || facts.Verdict != "" && !tc.verdict {
				t.Errorf("the shown verdict is %q, want one: %t", facts.Verdict, tc.verdict)
			}
			switch valid := commitid.Valid(facts.Commit) && !commitid.Zero(facts.Commit); {
			case tc.noCommit && facts.Commit != "":
				t.Errorf("the shown report names the commit %q, and the role makes none", facts.Commit)
			case !tc.noCommit && !valid, tc.commit != "" && facts.Commit != tc.commit:
				t.Errorf("the shown commit is %q, want a full commit ID, and %q where the launch is bound to one", facts.Commit, tc.commit)
			}
			if refusal := report.ValidateRating(tc.rates, facts); refusal != nil || tc.rates != (facts.Rating != nil) {
				t.Errorf("the shown report rates the plan with %v, want a rating that Dispatch takes: %t (%+v)", facts.Rating, tc.rates, refusal)
			}
			if facts.ReturnTo != nil || len(facts.FailedTasks) != 0 {
				t.Errorf("the shown report is %+v, want no field that a passing task does not have", facts)
			}
		})
	}
}

func TestTheShownPullRequestIsTheOneThatTheRoleReports(t *testing.T) {
	t.Parallel()
	opened, _, _ := shownReport(t, Task{Role: "implementer"}.ReportSection())
	if pull := opened.PullRequest; pull == nil || pull.Repository == "" || pull.Number < 1 || pull.RepositoryID < 1 || pull.PullID < 1 || pull.MergeCommit != "" {
		t.Errorf("an implementer's shown pull request is %+v, want an opened one with its repository, number and both IDs", pull)
	}
	merged, _, prose := shownReport(t, Task{Role: "merger", Repository: "acme/gears", PullRequest: 31, Delivers: true}.ReportSection())
	if pull := merged.PullRequest; pull == nil || pull.Repository != "acme/gears" || pull.Number != 31 || !commitid.Valid(pull.MergeCommit) {
		t.Errorf("a merger's shown pull request is %+v, want the one of its task with the commit of its merge", pull)
	}
	if !strings.Contains(prose, `"verdict": "fail"`) {
		t.Error("the merger's section does not say how it returns work that it cannot merge")
	}
	for name, other := range map[string]Task{
		"that the plan names":            {Role: "merger", Repository: "acme/gears", PullRequest: 31},
		"whose work has no pull request": {Role: "merger", Repository: "acme/gears", Delivers: true},
	} {
		if facts, _, _ := shownReport(t, other.ReportSection()); facts.PullRequest != nil {
			t.Errorf("a merger %s is shown the pull request %+v, and Dispatch takes no merge from it", name, facts.PullRequest)
		}
	}
	for _, role := range []string{"planner", "tester", "reviewer"} {
		if facts, _, _ := shownReport(t, (Task{Role: role, Repository: "acme/gears", PullRequest: 31}).ReportSection()); facts.PullRequest != nil {
			t.Errorf("the %s's shown report names the pull request %+v, which it did not open", role, facts.PullRequest)
		}
	}
}

func TestACheckOfSeveralTasksIsAskedWhichOfThemFailed(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"planner", "implementer", "tester", "reviewer"} {
		one := Task{Role: role, Judges: []string{"retry"}}.ReportSection()
		if strings.Contains(one, "failed_tasks") || strings.Contains(one, "`retry`") {
			t.Errorf("the %s of one task is asked which one failed:\n%s", role, one)
		}
		two := Task{Role: role, Judges: []string{"retry", "backoff"}}.ReportSection()
		for _, want := range []string{"`failed_tasks`", "`retry`", "`backoff`"} {
			if !strings.Contains(two, want) {
				t.Errorf("the %s of two tasks is not told of %s:\n%s", role, want, two)
			}
		}
	}
}

// v-own-work: a tester judges the implementer's results as their author left them. Its report says that a pass
// whose negative control its author did not run and capture is rejected even when the tester's own run passes,
// and the shown judgment verifies results only on what their negative control printed.
func TestATestersOwnRunClosesNoGapInTheImplementersResults(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	facts, _, prose := shownReport(t, Task{Role: "tester", Revision: head, Repository: "acme/gears", PullRequest: 31, Judges: []string{"retry"}}.ReportSection())
	for _, sentence := range []string{
		"They never count as your result.",
		"A result with a gap that its author could close, such as a pass whose negative control its author did not run and capture, is `rejected`, even when your own run of that check passes.",
	} {
		if !strings.Contains(prose, sentence) {
			t.Errorf("the tester's report section does not say %q:\n%s", sentence, prose)
		}
	}
	var body struct {
		ImplementerProof struct {
			Verdict string `json:"verdict"`
			How     string `json:"how"`
		} `json:"implementerProof"`
	}
	if err := json.Unmarshal([]byte(facts.Body), &body); err != nil {
		t.Fatalf("the shown body is no test handoff: %v\n%s", err, facts.Body)
	}
	switch proof := body.ImplementerProof; {
	case proof.Verdict != "verified" && proof.Verdict != "rejected", strings.TrimSpace(proof.How) == "":
		t.Errorf("the shown implementerProof is %+v, want the verdict verified or rejected and the reason in how", proof)
	case proof.Verdict == "verified" && !(strings.Contains(proof.How, "negative control") && strings.Contains(proof.How, "printed")):
		t.Errorf("the shown report verifies the implementer's results because %q, which names nothing that their negative control printed", proof.How)
	}
}

// Dispatch has no type for a task of a role that the repository defines. It takes a body from no such role,
// and from one that checks another task it takes only the commit of its launch, with a verdict.
func TestARepositorysRoleIsAskedForWhatDispatchTakesFromATaskWithoutAType(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	for _, typ := range []string{"planning", "implementation", "testing", "review"} {
		for _, judges := range [][]string{nil, {"retry"}} {
			section := Task{Role: "prober", RoleType: typ, Revision: head, Repository: "acme/gears", PullRequest: 31, Judges: judges}.ReportSection()
			facts, _, _ := shownReport(t, section)
			if facts.Body != "" {
				t.Errorf("a role of the type %s that checks %v is asked for a body", typ, judges)
			}
			if len(judges) != 0 && (facts.Verdict == "" || facts.Commit != "" && facts.Commit != head) {
				t.Errorf("a role of the type %s that checks %v is shown the verdict %q and the commit %q, want a verdict and no other commit than %s",
					typ, judges, facts.Verdict, facts.Commit, head)
			}
			if strings.Contains(section, "`dispatch result` decide the task") {
				t.Errorf("a role of the type %s is told that its recorded results decide the task, and its verdict does", typ)
			}
		}
	}
}

// A plan may give any role any type, and Dispatch decides what a report needs by both.
func TestEachRoleIsAskedForWhatDispatchNeedsFromATaskOfItsType(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	for _, role := range []string{"planner", "implementer", "joiner", "tester", "reviewer", "merger"} {
		for _, typ := range []string{"", "planning", "implementation", "testing", "review", "reviewing", "joining"} {
			for _, judges := range [][]string{nil, {"retry"}} {
				task := Task{Role: role, Type: typ, Revision: head, Repository: "acme/gears", PullRequest: 31, Judges: judges}
				facts, _, _ := shownReport(t, task.ReportSection())
				reviews := role == "reviewer" || typ == "review" || typ == "reviewing"
				if (reviews || len(judges) != 0) && facts.Verdict == "" {
					t.Errorf("a %s whose task has the type %q and checks %v is not asked for its verdict", role, typ, judges)
				}
				works := role == "implementer" || role == "joiner" || role == "merger" || typ == "implementation" || typ == "joining"
				if (reviews || works) && !commitid.Valid(facts.Commit) {
					t.Errorf("a %s whose task has the type %q and checks %v is shown the commit %q, want a full ID", role, typ, judges, facts.Commit)
				}
				if checks := reviews || len(judges) != 0; checks && !works && facts.Commit != "" && facts.Commit != head {
					t.Errorf("a %s whose task has the type %q and checks %v is shown the commit %s, and its launch is bound to %s", role, typ, judges, facts.Commit, head)
				}
				if report.HandoffPhase(role) == "" && facts.Body != "" {
					t.Errorf("a %s whose task has the type %q is asked for a body, and Dispatch takes none from it", role, typ)
				}
			}
		}
	}
}

// An acceptance decides by its verdict, and a failing one returns the tasks that it names.
func TestTheArchitectIsAskedForTheVerdictOfAnAcceptance(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	for _, judges := range [][]string{nil, {"retry"}, {"retry", "limits"}} {
		section := Task{Role: "acceptance", Revision: head, Repository: "acme/gears", Judges: judges}.ReportSection()
		facts, names, after := shownReport(t, section)
		if facts.Verdict != "pass" || facts.Summary == "" || facts.Commit != head {
			t.Errorf("an acceptance that checks %v is shown %+v, want a summary, a verdict and the commit %s", judges, facts, head)
		}
		if facts.Body != "" || slices.Contains(names, "body") {
			t.Errorf("an acceptance that checks %v is asked for a body, and Dispatch takes none from it", judges)
		}
		if named := strings.Contains(after, "failed_tasks"); named != (len(judges) > 1) {
			t.Errorf("an acceptance that checks %v is told of failed_tasks: %t, want it where more than one task can have failed:\n%s", judges, named, after)
		}
	}
}
