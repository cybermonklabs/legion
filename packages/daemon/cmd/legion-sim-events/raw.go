package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type rawJob struct {
	id, run, repo, name, runner string
	attempt                     int64
	start, end                  *int64
	steps                       []rawStep
}
type rawStep struct {
	name       string
	start, end *int64
}
type reach struct {
	repo      string
	from, end int64
}
type rawData struct {
	jobs        map[string]rawJob
	runs        map[string]object
	reaches     []reach
	cancels     map[string]object
	diagnostics map[string]object
}

func rawKey(repo, id string) string { return repo + "/" + id }
func optionalTime(v any, at string) *int64 {
	if v == nil {
		return nil
	}
	n := stamp(v, at)
	return &n
}
func rawNumber(v any, at string) string {
	n := integer(v, at)
	require(n > 0, "%s: nonpositive identity", at)
	return strconv.FormatInt(n, 10)
}
func readRaw(dir string) rawData {
	m, _ := readObject(filepath.Join(dir, "raw.json"), "raw.json")
	m.fields("format project from to parts tickInterval files", "before after caps p0Bounds gateSteps defaultAssignee collector collectors lines missingAncestors skipped unread renamed occupancy_repositories census_repository")
	require(integer(m["format"], "raw.format") == 1, "raw.json: unsupported format")
	m.s("project")
	require(stamp(m["from"], "raw.from") < stamp(m["to"], "raw.to"), "raw.json: invalid reach")
	d := rawData{jobs: map[string]rawJob{}, runs: map[string]object{}, cancels: map[string]object{}, diagnostics: map[string]object{}}
	if m["occupancy_repositories"] != nil {
		for _, x := range list(m["occupancy_repositories"], "occupancy_repositories") {
			r := asObject(x, "reach")
			r.fields("repository from end", "")
			lo, hi := stamp(r["from"], "from"), stamp(r["end"], "end")
			require(lo < hi, "raw occupancy reach is empty")
			d.reaches = append(d.reaches, reach{r.s("repository"), lo, hi})
		}
	}
	files := asObject(m["files"], "raw files")
	for _, name := range sortedKeys(files) {
		require(filepath.IsLocal(name) && filepath.ToSlash(filepath.Clean(name)) == name && !strings.Contains(name, "\\"), "raw.json: non-local path %s", name)
		want := digestText(files[name], "raw file digest")
		path := filepath.Join(dir, filepath.FromSlash(name))
		f, err := os.Open(path)
		if err != nil {
			reject("raw file %s: %v", name, err)
		}
		// Retain only the independently parsed facts used by this command. Other collected files
		// are still streamed through a hash, so a large unrelated log is not buffered.
		parts := strings.Split(name, "/")
		interesting := len(parts) >= 3 && parts[0] == "capacity" && (parts[2] == "jobs" || parts[2] == "traced-jobs" || parts[2] == "traced-runs" || parts[2] == "cancel-logs" || parts[2] == "cancel-diagnostics" || parts[2] == "runs.jsonl" || parts[2] == "coverage.json")
		if !interesting {
			got, err := hashReader(f)
			f.Close()
			require(err == nil && got == want, "raw file %s: sha256 mismatch or read error (%v)", name, err)
			continue
		}
		body, err := io.ReadAll(f)
		f.Close()
		require(err == nil && digest(body) == want, "raw file %s: sha256 mismatch or read error", name)
		repo := strings.Replace(parts[1], "__", "/", 1)
		require(repository.MatchString(repo), "raw repository path %s", parts[1])
		switch parts[2] {
		case "jobs", "traced-jobs":
			require(len(parts) == 4, "raw jobs path malformed")
			run := strings.TrimSuffix(parts[3], ".jsonl")
			sc := bufio.NewScanner(bytes.NewReader(body))
			sc.Buffer(make([]byte, 65536), 16*1024*1024)
			total := -int64(1)
			seen := map[string]bool{}
			for sc.Scan() {
				p := asObject(parseJSON(sc.Bytes(), name), name)
				n := natural(p["total_count"], "total_count")
				if total < 0 {
					total = n
				} else {
					require(total == n, "raw jobs: total_count changes between pages")
				}
				for _, x := range list(p["jobs"], "jobs") {
					j := parseRawJob(asObject(x, "raw job"), repo)
					require(j.run == run, "raw source job %s belongs to run %s not %s", j.id, j.run, run)
					require(!seen[j.id], "raw jobs: duplicate job %s", j.id)
					seen[j.id] = true
					k := rawKey(repo, j.id)
					if old, ok := d.jobs[k]; ok {
						require(old.run == j.run && old.attempt == j.attempt && sameTime(old.start, j.start) && sameTime(old.end, j.end), "raw source job %s has conflicting pages", j.id)
					}
					d.jobs[k] = j
				}
			}
			require(sc.Err() == nil && total == int64(len(seen)), "raw jobs %s: missing page: total_count %d, read %d", name, total, len(seen))
		case "traced-runs":
			p := asObject(parseJSON(body, name), name)
			d.runs[rawKey(repo, rawNumber(p["id"], "run id"))] = p
		case "runs.jsonl":
			sc := bufio.NewScanner(bytes.NewReader(body))
			sc.Buffer(make([]byte, 65536), 16*1024*1024)
			for sc.Scan() {
				p := asObject(parseJSON(sc.Bytes(), name), name)
				for _, x := range list(p["workflow_runs"], "workflow_runs") {
					r := asObject(x, "raw run")
					d.runs[rawKey(repo, rawNumber(r["id"], "run id"))] = r
				}
			}
			require(sc.Err() == nil, "raw runs: read error")
		case "coverage.json":
			p := asObject(parseJSON(body, name), name)
			require(p.s("repository") == repo, "raw coverage repository mismatch")
			stamp(p["from"], "coverage.from")
			stamp(p["end"], "coverage.end")
		case "cancel-logs":
			p := asObject(parseJSON(body, name), name)
			d.cancels[repo+"/"+strings.TrimSuffix(parts[3], ".json")] = p
		case "cancel-diagnostics":
			p := asObject(parseJSON(body, name), name)
			d.diagnostics[repo+"/"+strings.TrimSuffix(parts[3], ".json")] = p
		}
	}
	return d
}
func parseRawJob(m object, repo string) rawJob {
	j := rawJob{id: rawNumber(m["id"], "job id"), run: rawNumber(m["run_id"], "job run"), repo: repo, name: m.s("name"), attempt: integer(m["run_attempt"], "run_attempt"), start: optionalTime(m["started_at"], "started_at"), end: optionalTime(m["completed_at"], "completed_at")}
	if m["runner_name"] != nil {
		j.runner = str(m["runner_name"], "runner_name")
	}
	require(j.attempt > 0, "raw job: nonpositive attempt")
	m.s("status")
	if m["steps"] != nil {
		for _, x := range list(m["steps"], "raw job steps") {
			s := asObject(x, "step")
			j.steps = append(j.steps, rawStep{s.s("name"), optionalTime(s["started_at"], "step.started_at"), optionalTime(s["completed_at"], "step.completed_at")})
		}
	}
	return j
}
func sameTime(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
func (d rawData) job(repo, id string) rawJob {
	j, ok := d.jobs[rawKey(repo, id)]
	require(ok, "raw directory lacks source_job_id %s of %s", id, repo)
	return j
}

func (v *validator) policies(o options) {
	r, _ := readObject(o.runner, "runner-policy")
	require(digest(readBytes(o.runner, "runner-policy")) == v.h.m.s("runner_policy_digest"), "runner_policy_digest mismatch")
	r.fields("assignment_order background_digest capacity_input_digest incomplete pools producer_revision record_end record_from release schema_version status workload workload_revisions", "")
	require(integer(r["schema_version"], "runner schema_version") == 1 && r.s("release") == "effective_end", "runner policy: schema/release must preserve effective_end")
	require(r["capacity_input_digest"] == v.h.m["runner_input_digest"], "runner policy capacity input mismatch")
	for _, x := range list(r["pools"], "runner pools") {
		p := asObject(x, "runner pool")
		p.fields("capacity competing_occupancy decisions evidence labels pool_id repositories status", "")
		id := p.s("pool_id")
		hp := v.h.pools[id]
		require(hp != nil, "runner policy pool %s undeclared in header", id)
		require(equal(hp["capacity"], p["capacity"]) && equal(hp["repositories"], p["repositories"]), "runner policy pool %s capacity or repository differs", id)
		require(digest(canonical(p["competing_occupancy"])) == hp.s("competing_occupancy_digest"), "pool %s competing_occupancy_digest mismatch", id)
	}
	c, _ := readObject(o.cancellation, "cancellation-policy")
	require(digest(readBytes(o.cancellation, "cancellation-policy")) == v.h.m.s("cancellation_policy_digest"), "cancellation_policy_digest mismatch")
	c.fields("acts attempts background_digest canceller_caller capacity_input_digest incomplete producer_revision record_end record_from revisions schema_version status targets trace_bindings_digest trace_manifest_digest workload workload_revisions", "")
	require(integer(c["schema_version"], "cancellation schema_version") == 1, "cancellation policy: stale schema_version")
	require(c["capacity_input_digest"] == v.h.m["runner_input_digest"], "cancellation policy capacity input mismatch")
	v.cancellation = c
	v.validateCancellationEvidence()
	for _, p := range []object{r, c} {
		require(p["workload"] == v.h.m["workload_revision"], "policy workload differs from header")
		for _, gap := range list(p["incomplete"], "policy incomplete") {
			v.missing = append(v.missing, fmt.Sprint(gap))
		}
	}
}
