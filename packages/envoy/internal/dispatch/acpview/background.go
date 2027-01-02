package acpview

import (
	"cmp"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Oh My Pi tells its client that background work ended in a message that names no writer, with one line for each job:
// "Background job <id> finished after 31.7s: <label>". The view shows it as the page shows Oh My Pi's background
// results elsewhere: an event whose ID starts with e:omp: and that lists the jobs. The line of a subagent's job also
// ends the subagent, which Oh My Pi reports no other way.
var jobEndLine = regexp.MustCompile(`^Background job (\S+) (finished|failed(?: \(exit code -?\d+\))?|was cancelled)(?: after (\d[0-9.dhms]*))?(?:: (.*))?$`)

const (
	jobEndHeading  = "Oh My Pi background result:"
	jobEventID     = eventPrefix + "omp:"
	taskEndHeading = "Claude Code task notification:"
)

type shownJob struct {
	ID         string `json:"jobId"`
	Tool       string `json:"toolName,omitempty"`
	Status     string `json:"status"`
	DurationMs int64  `json:"durationMs,omitempty"`
	label      string
}

const subagentTool = "task"

type job struct {
	tool   string
	ended  int64
	output string
	took   int64
}

func (f *fold) jobSaid(l line, c *call, output toolOutput) {
	said := output.Details.Async
	if said.JobID == "" {
		return
	}
	known := job{tool: said.Type}
	ended := said.State == "completed" || said.State == "failed" || said.State == "cancelled"
	if ended && said.Type != subagentTool {
		known.ended, known.output, known.took = l.number, c.output, int64(math.Round(output.Details.WallTimeMs))
	}
	if f.jobs == nil {
		f.jobs = map[string]job{}
	}
	f.jobs[said.JobID] = known
}

func jobTook(words string) time.Duration {
	days, rest, found := strings.Cut(words, "d")
	if !found {
		days, rest = "0", words
	}
	count, _ := strconv.Atoi(days)
	took, _ := time.ParseDuration(rest)
	return time.Duration(count)*24*time.Hour + took
}

// endedJobs reads the jobs that a message reports as ended, or nil unless every line of it reports one.
func endedJobs(text string) []shownJob {
	var jobs []shownJob
	for line := range strings.SplitSeq(text, "\n") {
		found := jobEndLine.FindStringSubmatch(line)
		if found == nil {
			return nil
		}
		status := "completed"
		switch {
		case strings.HasPrefix(found[2], "failed"):
			status = "failed"
		case found[2] == "was cancelled":
			status = "cancelled"
		}
		jobs = append(jobs, shownJob{ID: found[1], Status: status, DurationMs: jobTook(found[3]).Milliseconds(), label: found[4]})
	}
	return jobs
}

func (f *fold) jobsEnded(l line, text string, jobs []shownJob) *row {
	lines := strings.Split(text, "\n")
	for i := range jobs {
		known := f.jobs[jobs[i].ID]
		delete(f.jobs, jobs[i].ID)
		jobs[i].Tool, jobs[i].DurationMs = known.tool, cmp.Or(known.took, jobs[i].DurationMs)
		if known.output != "" {
			lines[i] += "\n" + known.output
		}
	}
	r := f.event(l, "", "", jobEndHeading, strings.Join(lines, "\n"))
	r.id, r.jobs = jobEventID+strconv.FormatInt(l.number, 10), jobs
	changed := false
	for i, job := range jobs {
		// A subagent's job has the subagent's ID as its label, and as its own ID unless that ID was taken.
		kid := f.kid(job.ID)
		if kid == nil && strings.HasPrefix(job.ID, job.label+"-") {
			kid = f.kid(job.label)
		}
		if kid != nil && !kid.own {
			jobs[i].Tool = cmp.Or(jobs[i].Tool, subagentTool)
		}
		if kid == nil || kid.own || kid.ended() {
			continue
		}
		kid.set(map[string]string{"completed": "completed", "failed": "failed", "cancelled": "incomplete"}[job.Status], l.at)
		changed = true
	}
	if changed {
		f.subagents(l.number)
	}
	return r
}
