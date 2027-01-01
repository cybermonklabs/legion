package contracts

import (
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

const pullRequestRunSubject = "notifications.github.example-org.example-repo.pr_workflow.42.ci_yml."

func pullRequestRun(t *testing.T, edit func(body, run map[string]any)) map[string]any {
	t.Helper()
	body := githubFixture(t, "workflow-run-with-pr")
	run := mapValue(body["workflow_run"])
	run["run_attempt"] = float64(3)
	if edit != nil {
		edit(body, run)
	}
	return body
}

func TestAPullRequestsWorkflowRunIsPublishedOnItsPullRequestWorkflowSubject(t *testing.T) {
	t.Parallel()
	for _, state := range []struct {
		action, status string
		conclusion     any
		want           string
	}{
		{action: "requested", status: "queued"},
		{action: "in_progress", status: "in_progress"},
		{action: "completed", status: "completed", conclusion: "success", want: "success"},
		{action: "completed", status: "completed", conclusion: "failure", want: "failure"},
	} {
		t.Run(state.action+" "+state.want, func(t *testing.T) {
			t.Parallel()
			items := workflowRunEnvelopes(pullRequestRun(t, func(body, run map[string]any) {
				body["action"] = state.action
				run["status"], run["conclusion"] = state.status, state.conclusion
			}))
			if got, want := envelopeTopics(items), []string{pullRequestRunSubject + state.action}; !slices.Equal(got, want) {
				t.Fatalf("topics = %q, want %q", got, want)
			}
			if err := items[0].Validate(); err != nil {
				t.Fatalf("the envelope does not validate: %v", err)
			}
			payload := decodePayload(t, items[0].Payload)
			for field, want := range map[string]string{
				"run_id":      "3001",
				"run_attempt": "3",
				"head_sha":    "2222222222222222222222222222222222222222",
				"conclusion":  state.want,
				"status":      state.status,
				"action":      state.action,
				"pr_numbers":  "42",
				"path":        ".github/workflows/ci.yml",
			} {
				if got := payload[field]; got != want {
					t.Errorf("payload %s = %q, want %q", field, got, want)
				}
			}
			if _, present := payload["conclusion"]; present != (state.want != "") {
				t.Errorf("payload conclusion present = %t, want %t", present, state.want != "")
			}
			if items[0].DedupeKey != "github.d-run" || items[0].SourceEventID != "d-run" {
				t.Errorf("dedupe key %q and source event %q, want github.d-run and d-run", items[0].DedupeKey, items[0].SourceEventID)
			}
		})
	}
}

func TestAPullRequestCopyCarriesTheWorkflowEnvelopesPayload(t *testing.T) {
	t.Parallel()
	body := pullRequestRun(t, nil)
	items := workflowRunEnvelopes(body)
	if len(items) != 1 {
		t.Fatalf("published %d envelopes, want 1", len(items))
	}
	unassociated := pullRequestRun(t, func(_, run map[string]any) { run["pull_requests"] = []any{} })
	workflow := workflowRunEnvelopes(unassociated)
	if got, want := envelopeTopics(workflow), []string{"notifications.github.example-org.example-repo.workflow.ci_yml.completed"}; !slices.Equal(got, want) {
		t.Fatalf("the run with no pull request published on %q, want %q", got, want)
	}
	copied := items[0]
	if copied.Topic != pullRequestRunSubject+"completed" {
		t.Fatalf("topic = %q, want %q", copied.Topic, pullRequestRunSubject+"completed")
	}
	copiedPayload, workflowPayload := decodePayload(t, copied.Payload), decodePayload(t, workflow[0].Payload)
	if copiedPayload["pr_numbers"] != "42" || workflowPayload["pr_numbers"] != "" {
		t.Fatalf("pr_numbers = %q and %q, want 42 on the copy and none on the run with no pull request", copiedPayload["pr_numbers"], workflowPayload["pr_numbers"])
	}
	delete(copiedPayload, "pr_numbers")
	if !reflect.DeepEqual(copiedPayload, workflowPayload) {
		t.Fatalf("the copy's payload differs from the workflow envelope's in more than pr_numbers:\ncopy     %v\nworkflow %v", copiedPayload, workflowPayload)
	}
}

func TestARunIsPublishedForEachOfItsFirstTwoPullRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		prs   []any
		want  []string
		prIDs string
	}{
		{name: "two pull requests", prs: []any{map[string]any{"number": float64(42)}, map[string]any{"number": float64(43)}}, want: []string{"42", "43"}, prIDs: "42,43"},
		{
			name:  "three pull requests keep the first two",
			prs:   []any{map[string]any{"number": float64(42)}, map[string]any{"number": float64(43)}, map[string]any{"number": float64(44)}},
			want:  []string{"42", "43"},
			prIDs: "42,43,44",
		},
		{
			name:  "the first two in GitHub's order, not the lowest two",
			prs:   []any{map[string]any{"number": float64(99)}, map[string]any{"number": float64(7)}, map[string]any{"number": float64(50)}},
			want:  []string{"99", "7"},
			prIDs: "99,7,50",
		},
		{
			name: "entries with no pull request number count for nothing",
			prs: []any{
				map[string]any{"number": "x"}, map[string]any{"number": float64(-1)}, map[string]any{"number": 1.5}, map[string]any{},
				map[string]any{"number": "43"}, map[string]any{"number": float64(44)}, map[string]any{"number": float64(45)},
			},
			want:  []string{"43", "44"},
			prIDs: "not-a-number,-1,1.5,43,44,45",
		},
		{name: "no entry with a pull request number", prs: []any{map[string]any{"number": "x"}, map[string]any{}}, prIDs: "not-a-number"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			items := workflowRunEnvelopes(pullRequestRun(t, func(_, run map[string]any) { run["pull_requests"] = tc.prs }))
			want := make([]string, 0, len(tc.want))
			for _, number := range tc.want {
				want = append(want, "notifications.github.example-org.example-repo.pr_workflow."+number+".ci_yml.completed")
			}
			if got := envelopeTopics(items); !slices.Equal(got, want) {
				t.Fatalf("topics = %q, want %q", got, want)
			}
			for _, item := range items {
				if got := decodePayload(t, item.Payload)["pr_numbers"]; got != tc.prIDs || item.DedupeKey != "github.d-run" {
					t.Errorf("the envelope on %s has pr_numbers %q and dedupe key %q, want %q and github.d-run", item.Topic, got, item.DedupeKey, tc.prIDs)
				}
			}
		})
	}
}

func TestAPullRequestWorkflowSubjectWritesItsFileAndActionAsOneSegmentEach(t *testing.T) {
	t.Parallel()
	items := workflowRunEnvelopes(pullRequestRun(t, func(body, run map[string]any) {
		body["repository"] = map[string]any{"full_name": "acme.co/site.io", "name": "site.io", "owner": map[string]any{"login": "acme.co"}}
		run["path"] = ".github/workflows/pr checks.v2.yml"
	}))
	want := []string{"notifications.github.acme_co.site_io.pr_workflow.42.pr_checks_v2_yml.completed"}
	if got := envelopeTopics(items); !slices.Equal(got, want) {
		t.Fatalf("topics = %q, want %q", got, want)
	}
	if got := GithubPullRequestWorkflowSubject("acme.co", "site.io", "42", "pr checks.v2.yml", "in progress"); got != "notifications.github.acme_co.site_io.pr_workflow.42.pr_checks_v2_yml.in_progress" {
		t.Fatalf("GithubPullRequestWorkflowSubject = %q", got)
	}
}

func TestAPullRequestRunWithNoWorkflowFileOrActionIsPublishedNowhere(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(body, run map[string]any){
		"no path":   func(_, run map[string]any) { delete(run, "path") },
		"no action": func(body, _ map[string]any) { delete(body, "action") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if items := workflowRunEnvelopes(pullRequestRun(t, edit)); len(items) != 0 {
				t.Fatalf("published on %q, want nothing", envelopeTopics(items))
			}
		})
	}
}

func TestOnlyATopicThatNamesThePullRequestWorkflowKindTakesIt(t *testing.T) {
	t.Parallel()
	subject := pullRequestRunSubject + "completed"
	if !slices.Contains(GithubTopicKinds, "pr_workflow") {
		t.Fatalf("GithubTopicKinds %v holds no pr_workflow", GithubTopicKinds)
	}
	if !IsGithubNamedOnlySubject(subject) {
		t.Fatalf("%s is not a named-only subject", subject)
	}
	for _, topic := range []string{
		"notifications.github.example-org.example-repo.pr_workflow.>",
		"notifications.github.*.*.pr_workflow.42.ci_yml.completed",
	} {
		if !NamesGithubNamedOnlyKind(topic) {
			t.Errorf("%s does not name the pr_workflow kind", topic)
		}
		if got := GithubSessionTopics(topic); !slices.Equal(got, []string{topic}) {
			t.Errorf("GithubSessionTopics(%s) = %q, want the topic as spelled", topic, got)
		}
	}
	for _, topic := range []string{
		"notifications.github.example-org.example-repo.>",
		"notifications.github.example-org.>",
		"notifications.github.>",
		"notifications.github.example-org.example-repo.*.>",
		"notifications.github.*.*.*.42.ci_yml.completed",
	} {
		filters := GithubSessionTopics(topic)
		if len(filters) == 0 {
			t.Fatalf("UNKNOWN: GithubSessionTopics(%s) expanded to nothing", topic)
		}
		if slices.ContainsFunc(filters, func(filter string) bool { return strings.Contains(filter, ".pr_workflow") }) {
			t.Errorf("GithubSessionTopics(%s) = %q, which takes the pr_workflow kind", topic, filters)
		}
		if left := GithubNamedOnlyFromWildcard(topic); !slices.ContainsFunc(left, func(filter string) bool { return strings.Contains(filter, ".pr_workflow") }) {
			t.Errorf("GithubNamedOnlyFromWildcard(%s) = %q, which does not name the pr_workflow kind it leaves out", topic, left)
		}
	}
	if got := GithubFiltersWithoutNamedOnly("notifications.github.*.*"); slices.ContainsFunc(got, func(filter string) bool { return strings.Contains(filter, "pr_workflow") }) {
		t.Errorf("GithubFiltersWithoutNamedOnly = %q, which takes the pr_workflow kind", got)
	}
}

func TestTheEnvelopeContractTableNamesThePullRequestWorkflowSubjectAndCap(t *testing.T) {
	t.Parallel()
	table, err := os.ReadFile("envelope-contracts.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Subject: `notifications.github.<owner>.<repo>." + GithubPullRequestWorkflowKind + ".<n>.<file>.<action>`",
		fmt.Sprintf("the first %d pull requests", maxWorkflowRunPullRequests),
	} {
		if !strings.Contains(string(table), want) {
			t.Errorf("envelope-contracts.md holds no %q", want)
		}
	}
}

func TestADefaultBranchRunKeepsItsPullRequestCopyWhenItsCopyIsPastTheSubjectBound(t *testing.T) {
	t.Parallel()
	shortest := len(GithubDefaultBranchWorkflowSubject("cybermonklabs", "legion", "", "completed", "schedule"))
	file := strings.Repeat("a", SubjectMaxBytes+1-shortest)
	body := githubFixture(t, "workflow-run-default-branch-schedule")
	run := mapValue(body["workflow_run"])
	run["path"] = ".github/workflows/" + file
	run["pull_requests"] = []any{map[string]any{"number": float64(7)}}
	want := []string{
		GithubPullRequestWorkflowSubject("cybermonklabs", "legion", "7", file, "completed"),
		GithubWorkflowSubject("cybermonklabs", "legion", file, "completed"),
	}
	if got := envelopeTopics(workflowRunEnvelopes(body)); !slices.Equal(got, want) {
		t.Fatalf("published on %d topics of %v bytes, want the pull request copy and the workflow envelope", len(got), topicLengths(got))
	}
}

//nolint:paralleltest // it reads what the default logger writes (logtest.SetDefault).
func TestAPullRequestCopyPastTheSubjectBoundIsLoggedAndDropped(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	shortest := len(GithubPullRequestWorkflowSubject("example-org", "example-repo", "42", "", "completed"))
	for _, tc := range []struct {
		name    string
		bytes   int
		dropped bool
	}{
		{name: "a copy of exactly SubjectMaxBytes", bytes: SubjectMaxBytes},
		{name: "a copy one byte past SubjectMaxBytes", bytes: SubjectMaxBytes + 1, dropped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := logged.Len()
			file := strings.Repeat("a", tc.bytes-shortest)
			topic := GithubPullRequestWorkflowSubject("example-org", "example-repo", "42", file, "completed")
			if len(topic) != tc.bytes {
				t.Fatalf("the copy's topic is %d bytes, want %d", len(topic), tc.bytes)
			}
			items := workflowRunEnvelopes(pullRequestRun(t, func(_, run map[string]any) { run["path"] = ".github/workflows/" + file }))
			written := logged.String()[before:]
			if !tc.dropped {
				if got := envelopeTopics(items); !slices.Equal(got, []string{topic}) || written != "" {
					t.Fatalf("published on %d topics of %v bytes and logged %q, want the copy and no line", len(got), topicLengths(got), written)
				}
				return
			}
			if len(items) != 0 {
				t.Fatalf("published on %d topics of %v bytes, want none", len(items), topicLengths(envelopeTopics(items)))
			}
			for _, want := range []string{"example-org/example-repo", "run_id=3001", "pr=42", fmt.Sprintf("subject_bytes=%d", SubjectMaxBytes+1)} {
				if !strings.Contains(written, want) {
					t.Errorf("logged %q, want a line naming %q", written, want)
				}
			}
		})
	}
}

//nolint:paralleltest // it reads what the default logger writes (logtest.SetDefault).
func TestTheCopiesPastTheCapAreLoggedByPullRequestNumber(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	for _, tc := range []struct {
		name    string
		prs     []any
		dropped string
	}{
		{name: "two pull requests", prs: []any{map[string]any{"number": float64(42)}, map[string]any{"number": float64(43)}}},
		{
			name:    "four pull requests",
			prs:     []any{map[string]any{"number": float64(42)}, map[string]any{"number": float64(43)}, map[string]any{"number": "x"}, map[string]any{"number": float64(44)}, map[string]any{"number": float64(45)}},
			dropped: "dropped_prs=44,45",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := logged.Len()
			workflowRunEnvelopes(pullRequestRun(t, func(_, run map[string]any) { run["pull_requests"] = tc.prs }))
			written := logged.String()[before:]
			if tc.dropped == "" {
				if written != "" {
					t.Fatalf("logged %q, want no line", written)
				}
				return
			}
			for _, want := range []string{"example-org/example-repo", "run_id=3001", fmt.Sprintf("more than %d pull requests", maxWorkflowRunPullRequests), tc.dropped} {
				if !strings.Contains(written, want) {
					t.Errorf("logged %q, want a line naming %q", written, want)
				}
			}
		})
	}
}

func TestADefaultBranchRunWhoseCopiesArePastTheSubjectBoundKeepsItsWorkflowEnvelope(t *testing.T) {
	t.Parallel()
	shortest := len(GithubPullRequestWorkflowSubject("cybermonklabs", "legion", "7", "", "completed"))
	file := strings.Repeat("a", SubjectMaxBytes+1-shortest)
	body := githubFixture(t, "workflow-run-default-branch-schedule")
	run := mapValue(body["workflow_run"])
	run["path"] = ".github/workflows/" + file
	run["pull_requests"] = []any{map[string]any{"number": float64(7)}}
	want := []string{GithubWorkflowSubject("cybermonklabs", "legion", file, "completed")}
	if got := envelopeTopics(workflowRunEnvelopes(body)); !slices.Equal(got, want) {
		t.Fatalf("published on %d topics of %v bytes, want the workflow envelope alone", len(got), topicLengths(got))
	}
}
