package acpview

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Oh My Pi tells its client that background work ended in a message that names no writer, with one line for each job:
// "Background job <id> finished after 31.7s: <label>". The view shows it as the page shows Oh My Pi's background
// results elsewhere: an event whose ID starts with e:omp: and that lists the jobs. The line of a subagent's job also
// ends the subagent, which Oh My Pi reports no other way.
var jobEndLine = regexp.MustCompile(`^Background job (\S+) (finished|failed(?: \(exit code -?\d+\))?|was cancelled)(?: after (\d[0-9.hms]*))?(?:: (.*))?$`)

const (
	jobEndHeading = "Oh My Pi background result:"
	jobEventID    = eventPrefix + "omp:"
)

type shownJob struct {
	ID         string `json:"jobId"`
	Status     string `json:"status"`
	DurationMs int64  `json:"durationMs,omitempty"`
	label      string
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
		// A duration of days, or none, leaves the job without one.
		took, _ := time.ParseDuration(found[3])
		jobs = append(jobs, shownJob{ID: found[1], Status: status, DurationMs: took.Milliseconds(), label: found[4]})
	}
	return jobs
}

func (f *fold) jobsEnded(l line, text string, jobs []shownJob) *row {
	r := f.event(l, "", "", jobEndHeading, text)
	r.id, r.jobs = jobEventID+strconv.FormatInt(l.number, 10), jobs
	changed := false
	for _, job := range jobs {
		// A subagent's job has the subagent's ID as its label, and as its own ID unless that ID was taken.
		kid := f.kid(job.ID)
		if kid == nil && strings.HasPrefix(job.ID, job.label+"-") {
			kid = f.kid(job.label)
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
