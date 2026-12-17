package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// entriesPoll is how often entries reads again a group ahead whose run has not finished.
var entriesPoll = 20 * time.Second

// entriesRecord is what `merge-bot-check entries` reads of a failed merge group: the run's own
// jobs and failed-target files, each entry of the group, and the run of the group of each entry
// ahead of the group's own.
type entriesRecord struct {
	Repo string `json:"repo"`
	Run  int64  `json:"run"`
	Self int64  `json:"self"`
	Base string `json:"base"`
	Head string `json:"head"`
	attemptEvidence
	// Entries is each entry of the group from Base to Head, oldest first: one commit of the queue's
	// chain each, the group's own last. EntriesUnread says why they were not read.
	Entries       []groupEntry `json:"entries"`
	EntriesUnread string       `json:"entries_unread,omitempty"`
}

// groupEntry is one entry of a merge group: the queue's commit of it, the pull request its subject
// names (0 when it names none), its own change (the commit before it to it), and, for an entry
// ahead of the group's own, what was read of the merge-group run that tested its commit.
type groupEntry struct {
	Commit string      `json:"commit"`
	Number int         `json:"number"`
	Change groupChange `json:"change"`
	Group  *aheadGroup `json:"group,omitempty"`
}

// aheadGroup is the merge-group run of ci.yaml that tested an entry ahead's commit. Done says its
// ci-ok was listed and completed when it was last read; Unread says why it was not read.
type aheadGroup struct {
	Run  int64 `json:"run"`
	Done bool  `json:"done"`
	attemptEvidence
	Unread string `json:"unread,omitempty"`
}

var pullRequestOfSubject = regexp.MustCompile(`\(#([0-9]+)\)$`)

func collectEntries(ctx context.Context, c *apiClient, o options, r *entriesRecord) error {
	r.Repo, r.Run, r.Self, r.Base = o.repo, o.run, o.self, o.base
	dir := workspaceDir()
	head, err := exec.Command("git", "-C", dir, "rev-parse", "--verify", o.head+"^{commit}").Output()
	if err != nil {
		return fmt.Errorf("git rev-parse %s: %w", o.head, err)
	}
	r.Head = strings.TrimSpace(string(head))
	if r.attemptEvidence, err = readAttemptEvidence(ctx, c, o.repo, o.run); err != nil {
		return err
	}
	entries, err := chainEntries(dir, r.Base, r.Head)
	if err != nil {
		r.EntriesUnread = err.Error()
		return nil
	}
	r.Entries = entries
	readAhead(ctx, c, o.repo, r.Entries[:len(r.Entries)-1], o.wait)
	return nil
}

// chainEntries lists the queue's chain from base to head: each commit on head's first-parent line
// after base, with its own change.
func chainEntries(dir, base, head string) ([]groupEntry, error) {
	if err := exec.Command("git", "-C", dir, "merge-base", "--is-ancestor", base, head).Run(); err != nil {
		return nil, fmt.Errorf("the checkout does not hold %s as an ancestor of %s (%v), so the entries between them are not known", base, head, err)
	}
	out, err := exec.Command("git", "-C", dir, "log", "--first-parent", "--reverse", "--format=%H %s", base+".."+head).Output()
	if err != nil {
		return nil, fmt.Errorf("git log %s..%s: %w", base, head, err)
	}
	var entries []groupEntry
	previous := base
	for line := range strings.Lines(strings.TrimSpace(string(out))) {
		commit, subject, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		e := groupEntry{Commit: commit}
		if m := pullRequestOfSubject.FindStringSubmatch(subject); m != nil {
			e.Number, _ = strconv.Atoi(m[1])
		}
		if e.Change, err = diffChange(dir, previous, commit); err != nil {
			return nil, err
		}
		entries = append(entries, e)
		previous = commit
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("no commit lies between %s and %s", base, head)
	}
	return entries, nil
}

// readAhead reads the run of each entry ahead's group, reading again every entriesPoll a run whose
// ci-ok has not completed, until each has or wait has passed. A read that fails leaves that group
// unread; it never fails the reading of the others.
func readAhead(ctx context.Context, c *apiClient, repo string, ahead []groupEntry, wait time.Duration) {
	deadline := time.Now().Add(wait)
	for {
		pending := false
		for i := range ahead {
			if ahead[i].Group == nil {
				ahead[i].Group = &aheadGroup{}
			}
			g := ahead[i].Group
			if g.Done || g.Unread != "" {
				continue
			}
			if g.Run == 0 {
				run, err := mergeGroupRun(ctx, c, repo, ahead[i].Commit)
				if err != nil {
					g.Unread = err.Error()
					continue
				}
				g.Run = run
			}
			jobs, err := attemptJobs(ctx, c, repo, g.Run)
			if err != nil {
				g.Unread = err.Error()
				continue
			}
			if !verdictPosted(jobs) {
				g.Jobs = jobs
				pending = true
				continue
			}
			e, err := attemptEvidenceOf(ctx, c, repo, g.Run, jobs)
			if err != nil {
				g.Unread = err.Error()
				continue
			}
			g.attemptEvidence, g.Done = e, true
		}
		if !pending || !time.Now().Before(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(entriesPoll):
		}
	}
}

// mergeGroupRun is the one merge-group run of ci.yaml whose head is commit.
func mergeGroupRun(ctx context.Context, c *apiClient, repo, commit string) (int64, error) {
	var page struct {
		Runs []struct {
			ID int64 `json:"id"`
		} `json:"workflow_runs"`
	}
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/workflows/ci.yaml/runs?event=merge_group&head_sha=%s&per_page=10", repo, commit), &page); err != nil {
		return 0, err
	}
	if len(page.Runs) != 1 {
		return 0, fmt.Errorf("%d merge-group runs of ci.yaml tested %s, not one", len(page.Runs), commit)
	}
	return page.Runs[0].ID, nil
}

// verdictPosted is whether the run's ci-ok is listed and completed. GitHub lists a job only once
// its needs have ended, so every listed job can be completed while the legs are not listed yet; ci-ok
// needs every job of the run but group-entries, so its completion is the end of all of them.
func verdictPosted(jobs []runJob) bool {
	return slices.ContainsFunc(jobs, func(j runJob) bool { return j.Name == mergebot.CIOKCheck && j.Status == "completed" })
}

// entryName is how the summary names an entry: its pull request, or its commit.
func entryName(e groupEntry) string {
	if e.Number > 0 {
		return "#" + strconv.Itoa(e.Number)
	}
	return short(e.Commit)
}

// aheadFailures is what a group ahead's run says of its failed targets: the labels its failed-target
// files name, or why a target missing from them is not known to have passed there.
type aheadFailures struct {
	label   string
	failed  map[string]bool
	unknown string
}

func aheadFailuresOf(e groupEntry) aheadFailures {
	f := aheadFailures{label: entryName(e) + "'s group"}
	g := e.Group
	if g == nil {
		f.unknown = "not read"
		return f
	}
	if g.Run != 0 {
		f.label += fmt.Sprintf(" (run %d)", g.Run)
	}
	switch {
	case g.Unread != "":
		f.unknown = g.Unread
		return f
	case !g.Done:
		f.unknown = "still running when last read"
		return f
	}
	failures, _, err := g.failures(0, false)
	if err != nil {
		f.unknown = err.Error()
		return f
	}
	f.failed = map[string]bool{}
	for _, job := range failures.Jobs {
		if job.TargetsFile == nil {
			f.unknown = fmt.Sprintf("its job %s failed with no failed-target file", job.Name)
			continue
		}
		var file mergebot.FailedTargetsFile
		if err := json.Unmarshal(job.TargetsFile, &file); err != nil {
			f.unknown = fmt.Sprintf("its job %s's failed-target file: %v", job.Name, err)
			continue
		}
		for _, t := range file.Targets {
			f.failed[t.Label] = true
		}
		// An incomplete file names the targets that failed before its leg stopped; the rest of the
		// leg's targets have no result there, so they are not known to have passed.
		if !file.Complete {
			reason := file.Reason
			if reason == "" {
				reason = "it gives no reason"
			}
			f.unknown = fmt.Sprintf("its job %s's failed-target file is incomplete: %s", job.Name, reason)
		}
	}
	if failures.Cancelled && f.unknown == "" {
		f.unknown = "a job of it was cancelled"
	}
	return f
}

// firstFailed names the earliest group on the chain whose run failed label, with every group
// before it whose result for label is not known.
func firstFailed(label string, ahead []aheadFailures) string {
	var notKnown []string
	for _, g := range ahead {
		if g.failed[label] {
			return withNotKnown(g.label, notKnown)
		}
		if g.unknown != "" {
			notKnown = append(notKnown, g.label+": "+g.unknown)
		}
	}
	return withNotKnown("this group: no group ahead failed it", notKnown)
}

func withNotKnown(text string, notKnown []string) string {
	if len(notKnown) == 0 {
		return text
	}
	return text + " (not known for " + strings.Join(notKnown, "; ") + ")"
}

func checkEntries(r *entriesRecord, _ options) result {
	var out result
	if len(r.Jobs) == 0 {
		out.unread("run %d's attempt-1 jobs enumerated nothing", r.Run)
		return out
	}
	failures, self, err := r.failures(r.Self, false)
	if !self {
		out.unread("the entries job's own check run %d is not among run %d's jobs", r.Self, r.Run)
		return out
	}
	if err != nil {
		out.unread("%v", err)
		return out
	}
	if len(failures.Jobs) == 0 {
		out.summary = append(out.summary, fmt.Sprintf("no job of run %d failed", r.Run))
		return out
	}
	members := make([]mergebot.MemberChange, len(r.Entries))
	ahead := make([]aheadFailures, 0, len(r.Entries))
	for i, e := range r.Entries {
		members[i] = mergebot.MemberChange{Number: i + 1, Files: e.Change.Files, Added: e.Change.Added, Removed: e.Change.Removed}
		if i < len(r.Entries)-1 {
			ahead = append(ahead, aheadFailuresOf(e))
		}
	}
	cause := mergebot.FindCause(failures.Jobs, members)
	if len(r.Entries) > 0 {
		names := make([]string, len(r.Entries))
		for i, e := range r.Entries {
			names[i] = entryName(e)
		}
		out.summary = append(out.summary, fmt.Sprintf("The group's entries, from %s: %s (this group's own entry).", short(r.Base), strings.Join(names, ", ")), "")
	}
	if len(cause.Targets) > 0 {
		out.summary = append(out.summary, "| Failed target | Status | Entries whose change reaches it | First failed in |", "| --- | --- | --- | --- |")
	}
	for _, t := range cause.Targets {
		status := t.Status
		if status == "" {
			status = "no result"
		}
		out.summary = append(out.summary, fmt.Sprintf("| %s | %s | %s | %s |", t.Label, status, reachedBy(r, t), firstFailedIn(r, t.Label, ahead)))
	}
	for _, job := range failures.Jobs {
		if job.TargetsFile == nil {
			out.summary = append(out.summary, fmt.Sprintf("Failed job %s wrote no failed-target file, so its failed targets are not known: a lost runner, a failure outside its verdict step, or a job that runs no tests.", job.Name))
		}
	}
	if len(cause.Targets) == 0 && cause.Unknown != "" {
		out.summary = append(out.summary, "No failed target is named: "+cause.Unknown+".")
	}
	if r.EntriesUnread != "" {
		out.unread("the group's entries were not read: %s", r.EntriesUnread)
	}
	return out
}

func reachedBy(r *entriesRecord, t mergebot.CauseTarget) string {
	if r.EntriesUnread != "" {
		return "not read"
	}
	if len(t.Members) == 0 {
		return "none"
	}
	names := make([]string, len(t.Members))
	for i, m := range t.Members {
		names[i] = entryName(r.Entries[m-1])
		if m == len(r.Entries) {
			names[i] += " (this group's)"
		}
	}
	return strings.Join(names, ", ")
}

func firstFailedIn(r *entriesRecord, label string, ahead []aheadFailures) string {
	if r.EntriesUnread != "" {
		return "not read"
	}
	return firstFailed(label, ahead)
}

func short(commit string) string {
	return commit[:min(8, len(commit))]
}
