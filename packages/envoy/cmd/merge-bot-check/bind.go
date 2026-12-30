package main

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"time"
)

// bindOne binds each subject to exactly one event. A subject with no event, or with more than one,
// is a gap scoped to that subject, so it makes UNKNOWN only the conclusions about it.
func bindOne[S, E any](path string, subjects []S, subjectKey func(S) string, events []E, eventKey func(E) string) (map[string]E, gaps) {
	var g gaps
	byKey := map[string][]E{}
	for _, event := range events {
		key := eventKey(event)
		byKey[key] = append(byKey[key], event)
	}
	bound := make(map[string]E, len(subjects))
	for _, subject := range subjects {
		key := subjectKey(subject)
		switch found := byKey[key]; len(found) {
		case 0:
			g.item(path, key, "binds no event to %s", key)
		case 1:
			bound[key] = found[0]
		default:
			g.item(path, key, "binds %d events to %s, so none of them is its event", len(found), key)
		}
	}
	return bound, g
}

// bindPushActivity binds each push of a staging to exactly one update of its ref.
func bindPushActivity[E any](path string, pushes []dispatchStagingPush, events []E, eventKey func(E) string) (map[string]E, gaps) {
	return bindOne(path, pushes, func(p dispatchStagingPush) string { return strconv.Itoa(p.N) }, events, eventKey)
}

// acceptedParts binds the parts of a run to the Jobs that recorded evidence for them: exactly one
// complete part Job per part number, over the part count the plan recorded. A part with no
// complete Job, or with two, proves nothing about that part; a part count that was not read
// leaves the whole run unread.
func acceptedParts(path string, jobs []dispatchBuildJob, parts int) (map[int]dispatchBuildJob, gaps) {
	var g gaps
	if parts <= 0 {
		g.at(path, "names no part count, so the run's parts are unread")
		return nil, g
	}
	complete := map[int][]dispatchBuildJob{}
	for _, job := range jobs {
		if job.Role != "part" || job.End != "complete" {
			continue
		}
		complete[job.Part] = append(complete[job.Part], job)
	}
	accepted := make(map[int]dispatchBuildJob, parts)
	for part := 1; part <= parts; part++ {
		switch found := complete[part]; len(found) {
		case 0:
			g.item(fmt.Sprintf("%s[%d]", path, part), strconv.Itoa(part), "has no complete Job, so the part recorded no evidence")
		case 1:
			accepted[part] = found[0]
		default:
			g.item(fmt.Sprintf("%s[%d]", path, part), strconv.Itoa(part), "has %d complete Jobs, so none of them is the part's evidence", len(found))
		}
	}
	return accepted, g
}

// bindEvidence binds one piece of evidence to the part Job that produced it: the evidence names a
// complete part Job of this run, and the stream it holds was built at the staging's commit.
func bindEvidence(path string, accepted map[int]dispatchBuildJob, part int, runKey, bepCommit, stagingCommit string) gaps {
	var g gaps
	key := strconv.Itoa(part)
	job, bound := accepted[part]
	if !bound {
		g.item(path, key, "names part %d, which has no accepted Job", part)
		return g
	}
	if job.Run != runKey {
		g.item(path, key, "names run %q where part %d's accepted Job is %q", runKey, part, job.Run)
		return g
	}
	switch {
	case bepCommit == "":
		g.item(path, key, "names no commit, so it is not bound to the staging")
	case stagingCommit == "":
		g.at(path, "has no staging commit to bind the evidence to")
	case bepCommit != stagingCommit:
		g.item(path, key, "was built at %s, not at the staging's %s", bepCommit, stagingCommit)
	}
	return g
}

// bindAudit binds each Job to the manager's create of it: the audit row names the server's name
// for the Job and its UID. A row the read could not attribute is not spread over every Job: it
// makes UNKNOWN only a Job that has no attributed create, because that create may be the row.
func bindAudit(path string, jobs []dispatchBuildJob, read auditReads) (map[string]auditCreate, gaps) {
	var g gaps
	bound := make(map[string]auditCreate, len(jobs))
	for _, job := range jobs {
		key := job.Run
		if job.Name == "" {
			g.item(path, key, "has no server name yet, so no create can be bound to it")
			continue
		}
		if job.ManagerUID == "" {
			g.item(path, key, "names no manager UID, so no create can be bound to it")
			continue
		}
		matches := make([]auditCreate, 0, 1)
		for _, create := range read.Creates {
			if create.Name == job.Name && create.UID == job.ManagerUID {
				matches = append(matches, create)
			}
		}
		switch len(matches) {
		case 0:
			if read.Unattributed > 0 {
				g.item(path, key, "has no attributed create, and %d create rows of the read name no Job", read.Unattributed)
				continue
			}
			g.item(path, key, "has no create in the audit read")
		case 1:
			if !matches[0].Succeeded {
				g.item(path, key, "has a create the server refused")
				continue
			}
			bound[key] = matches[0]
		default:
			g.item(path, key, "has %d creates in the audit read, so none of them is its create", len(matches))
		}
	}
	return bound, g
}

// A judgedRun is one check run of a head, as a rule about what stood at a moment reads it.
type judgedRun struct {
	ID          int64      `json:"id"`
	Conclusion  string     `json:"conclusion"`
	StartedAt   time.Time  `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

// standingRun takes the newest run of a head that STARTED no later than the moment given, and
// reports whether a success stood then: the run must have completed no later than the moment and
// be a success. A newer run still in progress, or one that completed after the moment, means no
// success stood, which is a judgment and not a gap. A run whose times cannot be read is a gap
// scoped to the head.
func standingRun(path, head string, runs []judgedRun, at time.Time) (judgedRun, bool, gaps) {
	var g gaps
	started := make([]judgedRun, 0, len(runs))
	for i, run := range runs {
		if run.StartedAt.IsZero() {
			g.item(fmt.Sprintf("%s[%d].started_at", path, i), head, "is absent, so the run cannot be placed against the update")
			continue
		}
		if !run.StartedAt.After(at) {
			started = append(started, run)
		}
	}
	if len(g) > 0 {
		return judgedRun{}, false, g
	}
	if len(started) == 0 {
		g.item(path, head, "has no run that started by %s, so nothing stood", at.UTC().Format(time.RFC3339))
		return judgedRun{}, false, g
	}
	slices.SortFunc(started, func(a, b judgedRun) int {
		if order := a.StartedAt.Compare(b.StartedAt); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	})
	newest := started[len(started)-1]
	if newest.Conclusion != "" && newest.CompletedAt == nil {
		g.item(path, head, "concluded %q with no completion time", newest.Conclusion)
		return newest, false, g
	}
	stood := newest.CompletedAt != nil && !newest.CompletedAt.After(at) && newest.Conclusion == "success"
	return newest, stood, g
}
