package windowjudge

import (
	"slices"
	"strings"
	"testing"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Exercise the registered rule through its observer and queue-step API. The
// synthetic answers settle conflicts only; the rule must derive readiness from
// the window. No clone, network or evaluator-shaped snapshot supplies the facts.
func recordedRows(t *testing.T, w window.Window, at time.Time, work map[int]time.Time, carries bool) map[int]sim.EntryVerdict {
	t.Helper()
	r := recordedRule(t)
	defer func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := r.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	repo := w.Repositories[repository]
	base := repo.BaseSHA(repo.BaseAt(repo.BaseBranch, at))
	answers := bridge.AnswerFile{Repo: repository, Method: bridge.MethodVersion}
	var pulls []sim.QueuePull
	var waiting []sim.QueueEntry
	for _, p := range repo.PullRequests {
		reached := at
		if !work[p.Number].IsZero() {
			reached = work[p.Number]
		}
		pulls = append(pulls, sim.QueuePull{Number: p.Number, Head: p.HeadAt(reached), WorkAt: work[p.Number]})
		waiting = append(waiting, sim.QueueEntry{PullRequest: p.Number, RecordedEntered: at})
	}
	answers.Conflicts = cleanConflicts(base, pulls)
	if carries {
		for _, p := range repo.PullRequests {
			for _, from := range append([]window.Review{{Head: base}}, p.Reviews...) {
				answers.Carries = append(answers.Carries, bridge.BaseCarryAnswer{Base: base, Answer: bridge.ForwardMergeAnswer{
					Pair: bridge.ForwardMergePair{From: from.Head, To: p.HeadAt(at)}, ForwardMergeOnly: true, ConflictMerges: []string{},
				}})
			}
		}
	}
	if err := r.LoadAnswers(repository, answers); err != nil {
		t.Fatal(err)
	}
	r.Step(sim.Queue{Repo: repository, Record: repo, Waiting: waiting,
		Pulls: func() []sim.QueuePull { return pulls }, Run: func() (time.Duration, bool) { return time.Hour, false }}, at)
	if err := r.ObservationErr(); err != nil {
		t.Fatal(err)
	}
	rows := make(map[int]sim.EntryVerdict)
	for _, row := range r.EntryVerdicts() {
		rows[row.Entry] = row
	}
	if len(rows) != len(waiting) {
		t.Fatalf("rows %+v; want one per waiting pull", rows)
	}
	return rows
}

// cleanConflicts answers every directional question between pulls' heads clean at base.
func cleanConflicts(base string, pulls []sim.QueuePull) []bridge.BaseAnswer {
	var answers []bridge.BaseAnswer
	for _, p := range pulls {
		for _, other := range pulls {
			if p.Number != other.Number {
				answers = append(answers, bridge.BaseAnswer{Base: base, Answer: bridge.Answer{
					Question: bridge.Question{Head: p.Head, Protected: other.Head}, Verdict: bridge.VerdictClean,
				}})
			}
		}
	}
	return answers
}

func requireRecordedRow(t *testing.T, row sim.EntryVerdict, kind, text string) {
	t.Helper()
	if row.Kind != kind || text != "" && !strings.Contains(row.Line, text) {
		t.Fatalf("row %+v; want %s containing %q", row, kind, text)
	}
}

func TestRecordedFactsGiveJudgedReadinessRows(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, kind, line string
		change           func(*window.PullRequest)
	}{
		{"failed required check", "free", "not ready: the required check unit failed", func(*window.PullRequest) {}},
		{"draft", noVerdict, "", func(p *window.PullRequest) { p.Drafts[0].Draft = true }},
		{"reader approval", noVerdict, "", func(p *window.PullRequest) { p.Reviews[0].Actor = "bob" }},
		{"no approval", noVerdict, "", func(p *window.PullRequest) { p.Reviews = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := fixture(t, "recorded-facts")
			test.change(&w.Repositories[repository].PullRequests[1])
			rows := recordedRows(t, w, moment(t, "11:00:00"), nil, false)
			requireRecordedRow(t, rows[10], "free", "; approved at bbbbbbb)")
			requireRecordedRow(t, rows[20], test.kind, test.line)
			for _, field := range []string{"draft_course", "head_ref", "base_ref_course", "stack_course", "reviewer_permission",
				"required_check_context_results", "workflow_status_course", "required_check_contexts_course", "other_project_attribution_rank", "forward_merge_carry"} {
				if slices.Contains(rows[10].Missing, field) || slices.Contains(rows[20].Missing, field) {
					t.Errorf("supplied fact %s remains missing: %+v", field, rows)
				}
			}
			w.Repositories[repository].RecordedFacts = nil
			old := recordedRows(t, w, moment(t, "11:00:00"), nil, false)
			for _, number := range []int{10, 20} {
				requireRecordedRow(t, old[number], "not-judged", "not judged")
			}
		})
	}
}

func TestRecordedFactsKeepEachUnreadKindNamedAndScoped(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ kind, field, subject string }{
		{"draft", "draft_course", "#10"}, {"head", "head_ref", "#10"},
		{"base", "base_ref_course", "#10"}, {"stack", "stack_course", "#10"},
		{"checks", "required_check_context_results", "#10"}, {"statuses", "workflow_status_course", "#10"},
		{"required-checks", "required_check_contexts_course", "main"}, {"reviewer-permission", "reviewer_permission", "alice"},
	} {
		for _, absent := range []bool{false, true} {
			name := test.kind + "/unread"
			if absent {
				name = test.kind + "/unrecorded"
			}
			t.Run(name, func(t *testing.T) {
				w := fixture(t, "recorded-facts")
				r := w.Repositories[repository]
				if absent {
					r.RecordedFacts = slices.DeleteFunc(r.RecordedFacts, func(f window.RecordedFact) bool { return f.Kind == test.kind })
				} else {
					from, to := moment(t, "10:30:00"), moment(t, "11:30:00")
					if test.kind == "reviewer-permission" {
						// The unread interval has ended at the projection moment, but
						// covers submission and still leaves this approval unread.
						from, to = moment(t, "10:10:00"), moment(t, "10:25:00")
					}
					r.UnreadSpans = []window.UnreadSpan{{Kind: test.kind, Subject: test.subject, From: from, To: to, Why: "synthetic refusal"}}
				}
				rows := recordedRows(t, w, moment(t, "11:00:00"), nil, false)
				if !slices.Contains(rows[10].Missing, test.field) {
					t.Fatalf("unread %s not named: %+v", test.kind, rows[10])
				}
				if !absent && !slices.Contains(rows[10].Missing, "unread:"+test.kind+":"+test.subject) {
					t.Fatalf("source unread span not named: %+v", rows[10])
				}
				want := "not-judged"
				if test.kind == "stack" || test.kind == "head" && absent {
					// The evaluator can judge a standalone default-based pull
					// without its branch name or native-stack read.
					want = "free"
				}
				requireRecordedRow(t, rows[10], want, "")
				if !absent && test.subject == "#10" && slices.Contains(rows[20].Missing, test.field) {
					t.Fatalf("#10's gap widened to #20: %+v", rows[20])
				}
			})
		}
	}
}

// A queued pull request whose recorded head is unread at the moment keeps the queue place
// the run read at its entry, as an old window's timeline gap leaves a queued pull request
// queued: the queued basis needs neither its state nor its stack. Its state stays unread,
// its stack unknown and its head missing; it is never dropped from the snapshot.
func TestRecordedFactsQueuedPullWithAnUnreadHeadKeepsItsQueuePlace(t *testing.T) {
	t.Parallel()
	w := fixture(t, "recorded-facts")
	repo := w.Repositories[repository]
	repo.UnreadSpans = []window.UnreadSpan{{Kind: "head", Subject: "#10",
		From: moment(t, "10:45:00"), To: moment(t, "11:30:00"), Why: "synthetic refusal"}}
	entered, at := moment(t, "10:30:00"), moment(t, "11:00:00")
	r := recordedRule(t)
	defer func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	}()
	var snapshot bridge.SnapshotPullRequest
	var verdict bridge.PullRequestVerdict
	inSnapshot, judged := false, false
	r.plant = func(in bridge.SnapshotInput, when time.Time, e bridge.Evaluation) bridge.Evaluation {
		if !when.Equal(at) {
			return e
		}
		for _, p := range in.PullRequests {
			if p.Number == 10 {
				snapshot, inSnapshot = p, true
			}
		}
		for _, head := range e.Heads {
			for _, v := range head.PullRequests {
				if v.Number == 10 {
					verdict, judged = v, true
				}
			}
		}
		return e
	}
	if err := r.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	var pulls []sim.QueuePull
	for _, p := range repo.PullRequests {
		pulls = append(pulls, sim.QueuePull{Number: p.Number, Head: p.HeadAt(at)})
	}
	base := repo.BaseSHA(repo.BaseAt(repo.BaseBranch, at))
	if err := r.LoadAnswers(repository, bridge.AnswerFile{Repo: repository, Method: bridge.MethodVersion, Conflicts: cleanConflicts(base, pulls)}); err != nil {
		t.Fatal(err)
	}
	queue := func(entries, waiting []sim.QueueEntry) sim.Queue {
		return sim.Queue{Repo: repository, Record: repo, Entries: entries, Waiting: waiting,
			Pulls: func() []sim.QueuePull { return pulls }, Run: func() (time.Duration, bool) { return time.Hour, false }}
	}
	r.Step(queue(nil, []sim.QueueEntry{{PullRequest: 10, RecordedEntered: entered}}), entered)
	r.Step(queue([]sim.QueueEntry{{PullRequest: 10, Entered: entered, RecordedEntered: entered}},
		[]sim.QueueEntry{{PullRequest: 20, RecordedEntered: at}}), at)
	if err := r.ObservationErr(); err != nil {
		t.Fatal(err)
	}
	if !inSnapshot || !judged {
		t.Fatalf("#10 left the snapshot or its verdict: in snapshot %t, judged %t", inSnapshot, judged)
	}
	if verdict.Kind != bridge.Queued {
		t.Fatalf("#10's verdict %+v; want queued by the queue place the run read", verdict)
	}
	if snapshot.FactsHead != "" || snapshot.StackKnown || !slices.Contains(snapshot.Unread, bridge.UnreadState) ||
		slices.Contains(snapshot.Unread, bridge.UnreadQueue) || snapshot.QueueHead != snapshot.Head {
		t.Fatalf("#10 in the snapshot %+v; want its state unread, its stack unknown and its queue place read", snapshot)
	}
}

func TestRecordedFactsReadApprovalsAtSubmission(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, clock, kind string
		change            func(*window.Repository)
	}{
		{"before dismissal", "10:29:59", "free", func(r *window.Repository) { r.PullRequests[0].Reviews[0].Dismissed = moment(t, "10:30:00") }},
		{"at dismissal", "10:30:00", noVerdict, func(r *window.Repository) { r.PullRequests[0].Reviews[0].Dismissed = moment(t, "10:30:00") }},
		{"superseded by changes requested", "11:00:00", noVerdict, func(r *window.Repository) {
			p := &r.PullRequests[0]
			p.Reviews = append(p.Reviews, window.Review{ID: 3, At: moment(t, "10:30:00"), Actor: "alice", Head: p.Heads[0].SHA, State: "CHANGES_REQUESTED"})
		}},
		{"a comment does not supersede", "11:00:00", "free", func(r *window.Repository) {
			p := &r.PullRequests[0]
			p.Reviews = append(p.Reviews, window.Review{ID: 3, At: moment(t, "10:30:00"), Actor: "alice", Head: p.Heads[0].SHA, State: "COMMENTED"})
		}},
		{"write grant after review", "11:00:00", noVerdict, func(r *window.Repository) {
			r.Permissions[0].To = moment(t, "10:30:00")
			r.Permissions[0].Level = "read"
			r.Permissions = append(r.Permissions, window.PermissionSpan{Login: "alice", From: moment(t, "10:30:00"), To: moment(t, "12:01:00"), Level: "write"})
		}},
		{"permission unread at review", "11:00:00", "not-judged", func(r *window.Repository) {
			r.UnreadSpans = []window.UnreadSpan{{Kind: "reviewer-permission", Subject: "alice", From: moment(t, "10:19:00"), To: moment(t, "10:21:00"), Why: "old grant absent"}}
		}},
		{"same-time opinion uses id", "11:00:00", noVerdict, func(r *window.Repository) {
			p := &r.PullRequests[0]
			p.Reviews = append([]window.Review{{ID: 3, At: p.Reviews[0].At, Actor: "alice", Head: p.Heads[0].SHA, State: "CHANGES_REQUESTED"}}, p.Reviews...)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := fixture(t, "recorded-facts")
			test.change(w.Repositories[repository])
			rows := recordedRows(t, w, moment(t, test.clock), nil, false)
			requireRecordedRow(t, rows[10], test.kind, "")
			if test.kind == "not-judged" && (!slices.Contains(rows[10].Unread, "the reviews of #10") || !slices.Contains(rows[10].Missing, "unread:reviewer-permission:alice")) {
				t.Fatalf("unread permission became absent approval: %+v", rows[10])
			}
		})
	}
	for _, level := range []string{"none", "read", "triage", "write", "maintain", "admin"} {
		t.Run(level, func(t *testing.T) {
			w := fixture(t, "recorded-facts")
			w.Repositories[repository].Permissions[0].Level = level
			want := noVerdict
			if level == "write" || level == "maintain" || level == "admin" {
				want = "free"
			}
			requireRecordedRow(t, recordedRows(t, w, moment(t, "11:00:00"), nil, false)[10], want, "")
		})
	}
}

func TestRecordedFactsSelectHeadChecksAndNewestAttempts(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, clock, basis string
		change             func(*window.Repository)
	}{
		{"success and status", "11:00:00", "; approved at bbbbbbb)", func(*window.Repository) {}},
		{"failed", "11:00:00", "unit failed", func(r *window.Repository) { r.PullRequests[0].CheckRuns[0].Conclusion = "failure" }},
		{"cancelled", "11:00:00", "unit failed", func(r *window.Repository) { r.PullRequests[0].CheckRuns[0].Conclusion = "cancelled" }},
		{"neutral", "11:00:00", "; approved at bbbbbbb)", func(r *window.Repository) { r.PullRequests[0].CheckRuns[0].Conclusion = "neutral" }},
		{"skipped before start", "11:00:00", "; approved at bbbbbbb)", func(r *window.Repository) {
			r.PullRequests[0].CheckRuns[0].Conclusion = "skipped"
			r.PullRequests[0].CheckRuns[0].Started = moment(t, "11:01:00")
		}},
		{"running with future failure", "11:00:00", "unit is still running", func(r *window.Repository) {
			r.PullRequests[0].CheckRuns[0].Completed = moment(t, "11:01:00")
			r.PullRequests[0].CheckRuns[0].Conclusion = "failure"
		}},
		{"absent context", "11:00:00", "unit has no passing run", func(r *window.Repository) { r.PullRequests[0].CheckRuns = nil }},
		{"wrong head", "11:00:00", "unit has no passing run", func(r *window.Repository) { r.PullRequests[0].CheckRuns[0].Head = r.PullRequests[1].Heads[0].SHA }},
		{"rerun before success", "10:40:00", "unit is still running", addRecordedRerun},
		{"rerun success", "11:00:00", "; approved at bbbbbbb)", addRecordedRerun},
		{"status pending", "11:00:00", "deploy is still running", func(r *window.Repository) { r.PullRequests[0].Statuses[0].State = "pending" }},
		{"status error", "11:00:00", "deploy failed", func(r *window.Repository) { r.PullRequests[0].Statuses[0].State = "error" }},
		{"later status replaces failure", "11:00:00", "; approved at bbbbbbb)", func(r *window.Repository) {
			p := &r.PullRequests[0]
			old := p.Statuses[0]
			old.State = "failure"
			p.Statuses[0].At = moment(t, "10:45:00")
			p.Statuses = append([]window.HeadStatus{old}, p.Statuses...)
		}},
		{"run pass plus status failure", "11:00:00", "unit failed", func(r *window.Repository) {
			p := &r.PullRequests[0]
			p.Statuses = append(p.Statuses, window.HeadStatus{Head: p.Heads[0].SHA, Context: "unit", State: "failure", At: moment(t, "10:45:00")})
		}},
		{"run failure plus status pending", "11:00:00", "unit failed", func(r *window.Repository) {
			p := &r.PullRequests[0]
			p.CheckRuns[0].Conclusion = "failure"
			p.Statuses = append(p.Statuses, window.HeadStatus{Head: p.Heads[0].SHA, Context: "unit", State: "pending", At: moment(t, "10:45:00")})
		}},
		{"run pass plus status pending", "11:00:00", "unit is still running", func(r *window.Repository) {
			p := &r.PullRequests[0]
			p.Statuses = append(p.Statuses, window.HeadStatus{Head: p.Heads[0].SHA, Context: "unit", State: "pending", At: moment(t, "10:45:00")})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := fixture(t, "recorded-facts")
			test.change(w.Repositories[repository])
			row := recordedRows(t, w, moment(t, test.clock), nil, false)[10]
			requireRecordedRow(t, row, "free", test.basis)
			if len(row.Unread) != 0 {
				t.Fatalf("a complete check read became unread: %+v", row)
			}
		})
	}
}

func addRecordedRerun(r *window.Repository) {
	p := &r.PullRequests[0]
	old := p.CheckRuns[0]
	old.Conclusion = "failure"
	p.CheckRuns[0].ID++
	p.CheckRuns[0].Started = old.Started.Add(25 * time.Minute)
	p.CheckRuns[0].Completed = old.Completed.Add(40 * time.Minute)
	// The older failure comes last in storage. Attempt id, not slice order, wins.
	p.CheckRuns = append(p.CheckRuns, old)
}

func TestRecordedFactsReadStackMembershipAndTrunkIndependently(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"none", "head", "stack", "trunk"} {
		t.Run(missing, func(t *testing.T) {
			w := fixture(t, "recorded-facts")
			r := w.Repositories[repository]
			for i := range r.PullRequests {
				r.PullRequests[i].Stacks[0].Number = 7
				r.PullRequests[i].Stacks[0].Trunk = "main"
			}
			r.PullRequests[1].Bases[0].Name = r.PullRequests[0].HeadRef
			switch missing {
			case "head", "stack":
				r.RecordedFacts = slices.DeleteFunc(r.RecordedFacts, func(f window.RecordedFact) bool { return f.Kind == missing })
			case "trunk":
				r.PullRequests[1].Stacks[0].Trunk = ""
			}
			rows := recordedRows(t, w, moment(t, "11:00:00"), nil, false)
			if missing == "none" {
				requireRecordedRow(t, rows[20], "free", "unit failed")
			} else {
				requireRecordedRow(t, rows[20], "not-judged", "the stack of #20")
			}
		})
	}
}

func TestRecordedFactsFollowEachPullsReachedClock(t *testing.T) {
	t.Parallel()
	w := fixture(t, "recorded-facts")
	r := w.Repositories[repository]
	r.PullRequests[0].Drafts = append(r.PullRequests[0].Drafts, window.DraftAt{At: moment(t, "10:45:00"), Draft: true})
	for i := range r.RecordedFacts {
		r.RecordedFacts[i].To = moment(t, "10:59:00")
	}
	// Repository requirements remain at 11:00, but #10's work is at 10:40,
	// where its courses, approval and head checks have all been read.
	r.RecordedFacts = append(r.RecordedFacts, window.RecordedFact{Kind: "required-checks", From: w.From, To: w.To})
	rows := recordedRows(t, w, moment(t, "11:00:00"), map[int]time.Time{10: moment(t, "10:40:00")}, false)
	requireRecordedRow(t, rows[10], "free", "; approved at bbbbbbb)")
}

func TestRecordedFactsKeepTheFirstApprovalAfterDismissalAndProveCarry(t *testing.T) {
	t.Parallel()
	for _, answered := range []bool{false, true} {
		name := "unanswered"
		if answered {
			name = "proved"
		}
		t.Run(name, func(t *testing.T) {
			w := fixture(t, "recorded-facts")
			p := &w.Repositories[repository].PullRequests[0]
			p.Reviews = append([]window.Review{{ID: 4, At: moment(t, "10:10:00"), Actor: "alice",
				Head: strings.Repeat("d", 40), State: "APPROVED", Dismissed: moment(t, "10:15:00")}}, p.Reviews...)
			row := recordedRows(t, w, moment(t, "11:00:00"), nil, answered)[10]
			if answered {
				requireRecordedRow(t, row, "free", "; approved at bbbbbbb)")
				if slices.Contains(row.Missing, "forward_merge_carry") {
					t.Fatalf("proved carry remains missing: %+v", row)
				}
			} else {
				requireRecordedRow(t, row, "not-judged", "the approval carry of #10")
				if !slices.Contains(row.Missing, "forward_merge_carry") || slices.Contains(row.Unread, "the reviews of #10") {
					t.Fatalf("unproved carry became unread opinions or disappeared: %+v", row)
				}
			}
		})
	}
}

func TestRecordedFactsLegacyQueueSettingsGapsDoNotOverrideReconstructedContexts(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ kind, subject string }{
		{"branch-rules", repository + ":main"},
		{"branch-rules", repository + ":release"},
		{"ruleset-history", repository + ":main"},
		{"ruleset", repository + ":7"},
	} {
		t.Run(test.kind+"/"+test.subject, func(t *testing.T) {
			w := fixture(t, "recorded-facts")
			w.Unreadable = []window.UnreadableInput{{Kind: test.kind, Subject: test.subject, Reason: "synthetic refusal"}}
			row := recordedRows(t, w, moment(t, "11:00:00"), nil, false)[10]
			requireRecordedRow(t, row, "free", "; approved at bbbbbbb)")
		})
	}
}

func TestRecordedFactsUseTheRepositoryRequirementsAtTheJudgedMoment(t *testing.T) {
	t.Parallel()
	w := fixture(t, "recorded-facts")
	r := w.Repositories[repository]
	r.RequiredChecks = append(r.RequiredChecks, window.RequiredChecksAt{
		Branch: "main", From: moment(t, "10:45:00"), Contexts: []string{"new-context"}, Read: true,
	})
	row := recordedRows(t, w, moment(t, "11:00:00"), map[int]time.Time{10: moment(t, "10:40:00")}, false)[10]
	requireRecordedRow(t, row, "free", "new-context has no passing run")
}

func TestRecordedFactsKeepHistoricalPermissionUnreadSeparateFromOpinions(t *testing.T) {
	t.Parallel()
	w := fixture(t, "recorded-facts")
	r := w.Repositories[repository]
	p := &r.PullRequests[0]
	p.Reviews = append([]window.Review{{ID: 4, At: moment(t, "10:10:00"), Actor: "alice",
		Head: strings.Repeat("d", 40), State: "APPROVED"}}, p.Reviews...)
	r.UnreadSpans = []window.UnreadSpan{{Kind: "reviewer-permission", Subject: "alice",
		From: moment(t, "10:09:00"), To: moment(t, "10:11:00"), Why: "old grant absent"}}
	row := recordedRows(t, w, moment(t, "11:00:00"), nil, true)[10]
	requireRecordedRow(t, row, "not-judged", "the approval carry of #10")
	if slices.Contains(row.Unread, "the reviews of #10") || !slices.Contains(row.Missing, "reviewer_permission") ||
		!slices.Contains(row.Missing, "unread:reviewer-permission:alice") {
		t.Fatalf("historical authority was counted, discarded or widened to current opinions: %+v", row)
	}
}

func TestRecordedCheckNamesHaveExactlyOneOutcome(t *testing.T) {
	t.Parallel()
	failed, passed, running := recordedChecks([]window.HeadCheckRun{
		{ID: 2, Name: "rerun", Status: "completed", Conclusion: "success"},
		{ID: 1, Name: "rerun", Status: "completed", Conclusion: "failure"},
		{ID: 3, Name: "mixed", Status: "completed", Conclusion: "success"},
		{ID: 4, Name: "active", Status: "in_progress"},
		{ID: 5, Name: "future-conclusion", Status: "completed", Conclusion: "unrecognized"},
	}, []window.HeadStatus{
		{Context: "mixed", State: "failure"},
		{Context: "active", State: "success"},
		{Context: "status-only", State: "success"},
		{Context: "unknown-status", State: "unrecognized"},
	})
	if !slices.Equal(failed, []string{"future-conclusion", "mixed"}) ||
		!slices.Equal(passed, []string{"rerun", "status-only"}) || !slices.Equal(running, []string{"active"}) {
		t.Fatalf("failed=%v passed=%v running=%v; want disjoint newest-attempt outcomes", failed, passed, running)
	}
}

func TestRecordedFactsKeepUnreadLinkedIssueFactsUnknown(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, field string
		change      func(*window.Window)
	}{
		{"link", "other_project_attribution_rank", func(w *window.Window) {
			w.Repositories[repository].PullRequests[1].LinkedIssue = ""
		}},
		{"project", "project", func(w *window.Window) { w.Issues["OTHERA-1"].Project = "" }},
		{"priority", "resolved_priority", func(w *window.Window) {
			w.Issues["OTHERA-1"].ResolvedPriority[0].At = moment(t, "11:01:00")
		}},
		{"board rank", "board_rank", func(w *window.Window) {
			w.Issues["OTHERA-1"].Rank[0].At = moment(t, "11:01:00")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := fixture(t, "recorded-facts")
			test.change(&w)
			rows := recordedRows(t, w, moment(t, "11:00:00"), nil, false)
			requireRecordedRow(t, rows[20], "not-judged", "the Dispatch issue of #20")
			requireRecordedRow(t, rows[10], "free", "; approved at bbbbbbb)")
			if !slices.Contains(rows[20].Missing, test.field) {
				t.Fatalf("unread linked issue field not named: %+v", rows[20])
			}
		})
	}
}
