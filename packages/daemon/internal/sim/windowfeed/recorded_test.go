package windowfeed

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func recordedFixture(t *testing.T) window.Window {
	t.Helper()
	w, _, err := window.Read(filepath.Join("..", "testdata", "windows", "recorded-facts.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestFeedSuppliesOnlyRecordedMomentFacts(t *testing.T) {
	t.Parallel()
	w := recordedFixture(t)
	v := viewAt(t, newFeed(t, &w), "11:00:00")
	p := v.PullRequests[0]
	if p.Draft == nil || *p.Draft || p.HeadRef != "legion/ACME-1" || p.BaseRef != "main" || !p.StackKnown || p.Stack == nil || p.Stack.Number != 0 || p.ChecksHead != p.HeadSHA {
		t.Fatalf("recorded pull facts: %+v", p)
	}
	if !slices.Equal(v.RequiredChecks["main"], []string{"unit", "deploy"}) || len(p.CheckRuns) != 1 || p.CheckRuns[0].Conclusion != "success" || len(p.Statuses) != 1 || p.Statuses[0].State != "success" {
		t.Fatalf("head checks or requirements: %+v, %+v", p, v.RequiredChecks)
	}
	if !p.ReviewsRead || len(p.ReviewerPermissions) != 1 || p.ReviewerPermissions[0].Reviewer != "alice" || p.ReviewerPermissions[0].Level != "write" || !p.ReviewerPermissions[0].At.Equal(moment(t, "10:20:00")) {
		t.Fatalf("review-time authority: %+v", p)
	}
	other := v.PullRequests[1]
	if other.Issue == nil || other.Issue.Key != "OTHERA-1" || other.Issue.Project != "OTHERA" || len(other.Issue.BoardRank) != 1 || other.Issue.BoardRank[0].Rank != "a1" || other.Attribution != "recorded_issue" {
		t.Fatalf("linked issue of another project: %+v", other)
	}
	for _, list := range [][]Missing{v.Missing, p.Missing, other.Missing} {
		for _, field := range []string{"draft_course", "head_ref", "base_ref_course", "stack_course", "required_check_context_results", "workflow_status_course", "required_check_contexts_course", "reviewer_permission", "other_project_attribution_rank", "workflow_observations", "review_observations"} {
			if hasMissing(list, field) {
				t.Errorf("supplied %s remains missing: %+v", field, list)
			}
		}
	}
	// A successful empty result is still a read, not an invented passing context.
	r := w.Repositories["acme/repo-1"]
	r.PullRequests[0].Reviews, r.PullRequests[0].CheckRuns, r.PullRequests[0].Statuses = nil, nil, nil
	r.RequiredChecks[0].Contexts = nil
	empty := viewAt(t, newFeed(t, &w), "11:00:00")
	if !empty.PullRequests[0].ReviewsRead || empty.PullRequests[0].ChecksHead == "" || hasMissing(empty.PullRequests[0].Missing, "review_observations") || hasMissing(empty.PullRequests[0].Missing, "workflow_observations") {
		t.Fatalf("empty complete reads became gaps: %+v", empty)
	}
	if _, held := empty.RequiredChecks["main"]; !held {
		t.Fatalf("known empty contexts disappeared: %+v", empty)
	}
}

func TestFeedWithholdsEachUnrecordedOrUnreadFact(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ kind, field, subject string }{
		{"draft", "draft_course", "#10"}, {"head", "head_ref", "#10"},
		{"base", "base_ref_course", "#10"}, {"stack", "stack_course", "#10"},
		{"checks", "required_check_context_results", "#10"}, {"statuses", "workflow_status_course", "#10"},
		{"required-checks", "required_check_contexts_course", "main"}, {"reviewer-permission", "reviewer_permission", "alice"},
	} {
		for _, unread := range []bool{false, true} {
			name := test.kind + "/unrecorded"
			if unread {
				name = test.kind + "/unread"
			}
			t.Run(name, func(t *testing.T) {
				w := recordedFixture(t)
				r := w.Repositories["acme/repo-1"]
				if unread {
					r.UnreadSpans = []window.UnreadSpan{{Kind: test.kind, Subject: test.subject, Why: "synthetic refusal"}}
				} else {
					r.RecordedFacts = slices.DeleteFunc(r.RecordedFacts, func(f window.RecordedFact) bool { return f.Kind == test.kind })
				}
				v := viewAt(t, newFeed(t, &w), "11:00:00")
				p := v.PullRequests[0]
				if !hasMissing(v.Missing, test.field) && !hasMissing(p.Missing, test.field) {
					t.Fatalf("missing %s not named: %+v", test.field, v)
				}
				switch test.kind {
				case "draft":
					if p.Draft != nil {
						t.Fatalf("supplied unread draft: %+v", p)
					}
				case "head":
					if p.HeadRef != "" {
						t.Fatalf("supplied unread head ref: %+v", p)
					}
				case "base":
					if p.BaseRef != "" {
						t.Fatalf("supplied unread base: %+v", p)
					}
				case "stack":
					if p.StackKnown || p.Stack != nil {
						t.Fatalf("supplied unread stack: %+v", p)
					}
				case "checks":
					if len(p.CheckRuns) != 0 || p.ChecksHead != "" {
						t.Fatalf("supplied unread runs: %+v", p)
					}
				case "statuses":
					if len(p.Statuses) != 0 || p.ChecksHead != "" {
						t.Fatalf("supplied unread statuses: %+v", p)
					}
				case "required-checks":
					if _, held := v.RequiredChecks["main"]; held {
						t.Fatalf("supplied unread contexts: %+v", v)
					}
				case "reviewer-permission":
					if slices.ContainsFunc(p.ReviewerPermissions, func(level ReviewPermission) bool { return level.Level != "" }) {
						t.Fatalf("supplied unread permission: %+v", p)
					}
				}
				if unread {
					field := "unread:" + test.kind + ":" + test.subject
					if !slices.ContainsFunc(v.Missing, func(m Missing) bool { return m.Field == field && strings.Contains(m.Reason, "synthetic refusal") }) {
						t.Fatalf("source reason not exported: %+v", v.Missing)
					}
					if test.subject == "#10" && hasMissing(v.PullRequests[1].Missing, test.field) {
						t.Fatalf("scoped gap affected #20: %+v", v.PullRequests[1])
					}
				}
			})
		}
	}
}

func TestFeedRecordedCoursesRespectBoundariesAndHistoricalPermission(t *testing.T) {
	t.Parallel()
	w := recordedFixture(t)
	r := w.Repositories["acme/repo-1"]
	p := &r.PullRequests[0]
	p.Drafts = append(p.Drafts, window.DraftAt{At: moment(t, "10:45:00"), Draft: true})
	p.Bases = append(p.Bases, window.BaseAt{At: moment(t, "10:45:00"), Name: "release"})
	p.Stacks = append(p.Stacks, window.StackAt{At: moment(t, "10:45:00"), Number: 7})
	r.UnreadSpans = []window.UnreadSpan{{Kind: "draft", Subject: "#10", From: moment(t, "10:50:00"), To: moment(t, "11:00:00"), Why: "draft read refused"},
		{Kind: "reviewer-permission", Subject: "alice", From: moment(t, "10:19:00"), To: moment(t, "10:21:00"), Why: "old grant absent"}}
	f := newFeed(t, &w)
	before := viewAt(t, f, "10:44:59").PullRequests[0]
	at := viewAt(t, f, "10:45:00").PullRequests[0]
	if before.Draft == nil || *before.Draft || before.BaseRef != "main" || !before.StackKnown || at.Draft == nil || !*at.Draft || at.BaseRef != "release" || at.StackKnown || at.Stack == nil || at.Stack.Number != 7 {
		t.Fatalf("course boundary or unread trunk: before %+v, at %+v", before, at)
	}
	if p := viewAt(t, f, "10:50:00").PullRequests[0]; p.Draft != nil || !hasMissing(p.Missing, "draft_course") {
		t.Fatalf("span start not applied: %+v", p)
	}
	end := viewAt(t, f, "11:00:00").PullRequests[0]
	if end.Draft == nil || !*end.Draft || hasMissing(end.Missing, "draft_course") {
		t.Fatalf("half-open span did not end: %+v", end)
	}
	if len(end.ReviewerPermissions) != 1 || end.ReviewerPermissions[0].Level != "" || !hasMissing(end.Missing, "unread:reviewer-permission:alice") {
		t.Fatalf("past unread review-time grant disappeared: %+v", end)
	}
	beforeRun := viewAt(t, f, "10:14:59").PullRequests[0]
	if len(beforeRun.CheckRuns) != 1 || beforeRun.CheckRuns[0].Conclusion != "" || !beforeRun.CheckRuns[0].Completed.IsZero() || len(beforeRun.Statuses) != 0 {
		t.Fatalf("future check conclusion or status leaked: %+v", beforeRun)
	}
	complete := viewAt(t, f, "10:15:00").PullRequests[0]
	if complete.CheckRuns[0].Conclusion != "success" || len(complete.Statuses) != 1 {
		t.Fatalf("completion boundary: %+v", complete)
	}
	moments, err := f.Moments(w.From, w.To)
	if err != nil {
		t.Fatal(err)
	}
	for _, clock := range []string{"10:05:00", "10:15:00", "10:45:00", "10:50:00", "11:00:00"} {
		if !slices.ContainsFunc(moments, func(at time.Time) bool { return at.Equal(moment(t, clock)) }) {
			t.Errorf("index omitted %s: %v", clock, moments)
		}
	}
}

func TestFeedOldWindowDoesNotConsumeUnrecordedMembers(t *testing.T) {
	t.Parallel()
	w := fixture(t)
	baseline := viewAt(t, newFeed(t, &w), "11:15:00")
	r := w.Repositories["acme/repo-1"]
	// Plant values without coverage. A consumer that treats a present value as a
	// collected fact would change the encoded view, including its missing list.
	r.RequiredChecks = []window.RequiredChecksAt{{Branch: "main", From: w.From, Contexts: []string{"unit"}, Read: true}}
	r.Permissions = []window.PermissionSpan{{Login: "person-1", From: w.From, To: w.To, Level: "write"}}
	for i := range r.PullRequests {
		p := &r.PullRequests[i]
		p.HeadRef = "topic"
		p.Drafts = []window.DraftAt{{At: w.From, Draft: true}}
		p.Bases = []window.BaseAt{{At: w.From, Name: "release"}}
		p.Stacks = []window.StackAt{{At: w.From, Number: 7, Trunk: "main"}}
		p.CheckRuns = []window.HeadCheckRun{{Head: p.HeadAt(moment(t, "11:15:00")), Name: "unit", Status: "completed", Conclusion: "success", Completed: w.From}}
		p.Statuses = []window.HeadStatus{{Head: p.HeadAt(moment(t, "11:15:00")), Context: "deploy", State: "success", At: w.From}}
	}
	got := viewAt(t, newFeed(t, &w), "11:15:00")
	if !bytes.Equal(encoded(t, baseline), encoded(t, got)) {
		t.Fatalf("unrecorded values changed an old view:\n%+v\n%+v", baseline, got)
	}
	for _, field := range []string{"draft_course", "head_ref", "base_ref_course", "stack_course", "reviewer_permission", "required_check_context_results", "workflow_status_course", "required_check_contexts_course", "other_project_attribution_rank"} {
		if !hasMissing(got.Missing, field) {
			t.Errorf("old window lost %s", field)
		}
	}
}

func TestFeedDoesNotCallAnUnreadReviewTimelineComplete(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"timeline", "pull-request"} {
		t.Run(kind, func(t *testing.T) {
			w := recordedFixture(t)
			w.Unreadable = []window.UnreadableInput{{Kind: kind, Subject: "acme/repo-1#10", Reason: "synthetic refusal"}}
			v := viewAt(t, newFeed(t, &w), "11:00:00")
			if v.PullRequests[0].ReviewsRead || !hasMissing(v.PullRequests[0].Missing, "review_observations") ||
				!v.PullRequests[1].ReviewsRead || hasMissing(v.PullRequests[1].Missing, "review_observations") {
				t.Fatalf("incomplete timeline was called complete or affected another pull: %+v", v.PullRequests)
			}
		})
	}
}
