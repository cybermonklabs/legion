package raw

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RawCapacityDir holds legacy optional replay inputs read locally from committed or previously
// collected directories. Native collection writes none; new capacity facts come from the
// ci-reading.py bundle. None feeds the baseline window's workflow-level timing or queue settings.
const RawCapacityDir = "capacity"

// The two listings of a head's check runs, each in a directory of its own under the
// repository's capacity directory. CheckRunsDir holds GitHub's filter=all listing, every
// report of every check: the only one a capacity input takes. LatestCheckRunsDir holds the
// default filter=latest listing an earlier collector wrote, which keeps only the newest
// report of each name; it is verified and kept as it is, and supplies no input.
const (
	CheckRunsDir       = "checks-all"
	LatestCheckRunsDir = "checks"
)

// The cancellation evidence of a repository, each in a directory of its own under the
// repository's capacity directory: CancelLogsDir holds the kept lines of each actor job's log
// (CancelLog, `<job id>.json`), and CancelDiagnosticsDir the kept annotations of one job's check
// run of each cancelled run (CancelDiagnostics, `<run id>.json`).
const (
	CancelLogsDir        = "cancel-logs"
	CancelDiagnosticsDir = "cancel-diagnostics"
)

// The legacy source runs a trace manifest names, each in a directory of its own under the
// repository's capacity directory: TracedRunsDir holds each run as GitHub's single-run read
// served it (`<run id>.json`), and TracedJobsDir that run's filter=all jobs of every attempt with
// their steps (`<run id>.jsonl`). The local reader keeps them apart from the all-event listing's
// runs: a traced run is a trace's source, never a run the window's record replays.
const (
	TracedRunsDir = "traced-runs"
	TracedJobsDir = "traced-jobs"
)

type OccupancyRepository struct {
	Repository string    `json:"repository"`
	From       time.Time `json:"from"`
	End        time.Time `json:"end"`
}

type CapacityCoverage struct {
	Repository        string    `json:"repository"`
	From              time.Time `json:"from"`
	End               time.Time `json:"end"`
	ReadAt            time.Time `json:"read_at"`
	OccupancyOnly     bool      `json:"occupancy_only"`
	CandidateRevision string    `json:"candidate_revision"`
}

// CapacityRepository retains source facts, not workflow-selection or readiness
// verdicts. A missing map entry differs from a successfully read empty listing.
// CheckRuns holds each head's filter=all listing (CheckRunsDir) and nothing else.
// CancelLogs holds each actor job's kept log lines by job id, and CancelDiagnostics
// each cancelled run's kept check-run annotations by run id. TracedRuns and TracedJobs
// hold each run a trace manifest names, with its jobs of every attempt by run id: a
// trace's source, apart from Runs, which the window's record replays.
type CapacityRepository struct {
	Coverage          *CapacityCoverage           `json:"coverage"`
	DefaultBranch     string                      `json:"default_branch"`
	Census            []PullRequest               `json:"census"`
	Inventory         *CensusInventory            `json:"-"`
	Pulls             map[int]PullRequest         `json:"pulls"`
	Timelines         map[int][]TimelineEvent     `json:"timelines"`
	Runs              []Run                       `json:"runs"`
	Jobs              map[int64][]Job             `json:"jobs"`
	CheckRuns         map[string][]CheckRun       `json:"check_runs"`
	Commits           map[int][]PullCommit        `json:"commits"`
	Permissions       map[string]PermissionRead   `json:"permissions"`
	Activity          []Activity                  `json:"activity"`
	Workflows         []Workflow                  `json:"workflows"`
	Sources           []SourceFile                `json:"sources"`
	CheckoutLogs      map[int64]CheckoutLog       `json:"checkout_logs"`
	CancelLogs        map[int64]CancelLog         `json:"cancel_logs"`
	CancelDiagnostics map[int64]CancelDiagnostics `json:"cancel_diagnostics"`
	TracedRuns        []Run                       `json:"traced_runs,omitempty"`
	TracedJobs        map[int64][]Job             `json:"traced_jobs,omitempty"`
}

type CapacityFacts struct {
	Manifest          RawManifest
	SourceDigest      string
	Repositories      map[string]*CapacityRepository
	DiscoveryScope    *DiscoveryScope
	DiscoveryPresent  bool
	DiscoveryProblems []DiscoveryProblem
}

// ReadCapacity verifies the same raw manifest and optional files Build reads.
// It never opens a network connection or obtains missing evidence elsewhere.
func ReadCapacity(dir string) (CapacityFacts, error) {
	d, err := readRawDirectory(dir, true)
	if err != nil {
		return CapacityFacts{}, err
	}
	if _, err := d.foldRenamed(); err != nil {
		return CapacityFacts{}, err
	}
	for name, base := range d.repos {
		r := d.capacityRepo(name)
		r.Pulls, r.Timelines = base.pulls, base.timelines
	}
	return CapacityFacts{Manifest: d.manifest, SourceDigest: d.manifestDigest, Repositories: d.capacity,
		DiscoveryScope: d.discoveryScope, DiscoveryPresent: d.discoveryPresent, DiscoveryProblems: d.discoveryProblems}, nil
}

func (d *rawDirData) capacityRepo(name string) *CapacityRepository {
	if d.capacity == nil {
		d.capacity = map[string]*CapacityRepository{}
	}
	r := d.capacity[name]
	if r == nil {
		r = &CapacityRepository{Jobs: map[int64][]Job{}, CheckRuns: map[string][]CheckRun{}, Commits: map[int][]PullCommit{},
			Permissions: map[string]PermissionRead{}, CheckoutLogs: map[int64]CheckoutLog{}, CancelLogs: map[int64]CancelLog{},
			CancelDiagnostics: map[int64]CancelDiagnostics{}}
		d.capacity[name] = r
	}
	return r
}

// CapacityFileKind describes the optional raw file's encoding to both Build and
// resume, so accepting a partial or unknown kind cannot diverge between readers.
func CapacityFileKind(name string) (lines bool, known bool) {
	if name == RawDiscoveryFile {
		return false, true
	}
	parts := strings.Split(name, "/")
	if len(parts) < 3 || parts[0] != RawCapacityDir {
		return false, false
	}
	if _, ok := unsplitRepo(parts[1]); !ok {
		return false, false
	}
	if len(parts) == 3 {
		switch parts[2] {
		case "runs.jsonl", "workflows.jsonl", "inventory.jsonl":
			return true, true
		case "coverage.json", "repository.json":
			return false, true
		}
	}
	if len(parts) != 4 {
		return false, false
	}
	switch parts[2] {
	case "census", "jobs", CheckRunsDir, LatestCheckRunsDir, "commits", "activity", TracedJobsDir:
		return true, strings.HasSuffix(parts[3], ".jsonl")
	case "permissions", "sources", "checkout", CancelLogsDir, CancelDiagnosticsDir, TracedRunsDir:
		return false, strings.HasSuffix(parts[3], ".json")
	}
	return false, false
}

// ParseCapacityFileValue validates one page or persisted record of the named kind.
func ParseCapacityFileValue(name string, body []byte) error {
	d := &rawDirData{}
	return d.loadCapacityValue(name, body)
}

func (d *rawDirData) loadCapacityValue(name string, body []byte) error {
	if _, known := CapacityFileKind(name); !known {
		return fmt.Errorf("unknown capacity input file %q", name)
	}
	if name == RawDiscoveryFile {
		scope, err := ParseDiscoveryScope(body)
		if err != nil {
			return err
		}
		d.discoveryScope = &scope
		return nil
	}
	parts := strings.Split(name, "/")
	repo, _ := unsplitRepo(parts[1])
	if parts[2] == "repository.json" {
		canonical, err := ParseRepositoryName(body)
		if err != nil {
			return err
		}
		var metadata struct {
			DefaultBranch string `json:"default_branch"`
		}
		if err := json.Unmarshal(body, &metadata); err != nil {
			return err
		}
		d.capacityRepo(canonical).DefaultBranch = metadata.DefaultBranch
		return nil
	}
	r := d.capacityRepo(repo)
	stem := strings.TrimSuffix(path.Base(name), path.Ext(name))
	switch parts[2] {
	case "inventory.jsonl":
		record, pulls, err := ParseCensusPageRecord(body)
		if err != nil {
			return err
		}
		return r.appendInventory(record, pulls)
	case "coverage.json":
		var c CapacityCoverage
		if err := decodeStrict(body, &c); err != nil {
			return err
		}
		if c.Repository != repo || !c.From.Before(c.End) || c.ReadAt.IsZero() {
			return fmt.Errorf("invalid capacity coverage of %s", repo)
		}
		r.Coverage = &c
	case "runs.jsonl":
		_, runs, err := ParseRuns(body)
		if err != nil {
			return err
		}
		r.Runs = append(r.Runs, runs...)
	case "workflows.jsonl":
		_, workflows, err := ParseWorkflows(body)
		if err != nil {
			return err
		}
		r.Workflows = append(r.Workflows, workflows...)
	case "census":
		pulls, err := ParsePulls(body)
		if err != nil {
			return err
		}
		r.Census = append(r.Census, pulls...)
	case "jobs":
		id, err := strconv.ParseInt(stem, 10, 64)
		if err != nil || id < 1 {
			return fmt.Errorf("invalid run id %q", stem)
		}
		_, jobs, err := ParseJobs(body)
		if err != nil {
			return err
		}
		for _, j := range jobs {
			if j.RunID != id {
				return fmt.Errorf("job %d belongs to run %d, not %d", j.ID, j.RunID, id)
			}
		}
		r.Jobs[id] = append(r.Jobs[id], jobs...)
		if r.Jobs[id] == nil {
			r.Jobs[id] = []Job{}
		}
	case TracedRunsDir:
		run, err := ParseRun(body)
		if err != nil {
			return err
		}
		if id, err := strconv.ParseInt(stem, 10, 64); err != nil || id != run.ID {
			return fmt.Errorf("traced run file %q holds run %d", name, run.ID)
		}
		r.TracedRuns = append(r.TracedRuns, run)
	case TracedJobsDir:
		id, err := strconv.ParseInt(stem, 10, 64)
		if err != nil || id < 1 {
			return fmt.Errorf("invalid traced run id %q", stem)
		}
		_, jobs, err := ParseJobs(body)
		if err != nil {
			return err
		}
		for _, j := range jobs {
			if j.RunID != id {
				return fmt.Errorf("job %d belongs to run %d, not %d", j.ID, j.RunID, id)
			}
		}
		if r.TracedJobs == nil {
			r.TracedJobs = map[int64][]Job{}
		}
		r.TracedJobs[id] = append(r.TracedJobs[id], jobs...)
		if r.TracedJobs[id] == nil {
			r.TracedJobs[id] = []Job{}
		}
	case CheckRunsDir, LatestCheckRunsDir:
		if !IsCommitSHA(stem) {
			return fmt.Errorf("invalid check head %q", stem)
		}
		_, checks, err := ParseCheckRuns(body)
		if err != nil {
			return err
		}
		if parts[2] == LatestCheckRunsDir {
			// A listing of the newest report of each name is no history of the head's checks.
			return nil
		}
		r.CheckRuns[stem] = append(r.CheckRuns[stem], checks...)
		if r.CheckRuns[stem] == nil {
			r.CheckRuns[stem] = []CheckRun{}
		}
	case "commits":
		n, err := strconv.Atoi(stem)
		if err != nil || n < 1 {
			return fmt.Errorf("invalid pull request number %q", stem)
		}
		commits, err := ParsePullCommits(body)
		if err != nil {
			return err
		}
		r.Commits[n] = append(r.Commits[n], commits...)
		if r.Commits[n] == nil {
			r.Commits[n] = []PullCommit{}
		}
	case "activity":
		entries, err := ParseActivity(body)
		if err != nil {
			return err
		}
		source, _, held := strings.Cut(stem, "@")
		if !held {
			return fmt.Errorf("activity file %q lacks its source repository", name)
		}
		sourceRepo, valid := unsplitRepo(source)
		if !valid {
			return fmt.Errorf("invalid activity source repository %q", source)
		}
		for i := range entries {
			entries[i].SourceRepository = sourceRepo
		}
		r.Activity = append(r.Activity, entries...)
	case "permissions":
		p, err := ParsePermissionRead(body)
		if err != nil {
			return err
		}
		r.Permissions[p.User.Login] = p
	case "sources":
		f, err := ParseSourceFile(body)
		if err != nil {
			return err
		}
		r.Sources = append(r.Sources, f)
	case "checkout":
		log, err := ParseCheckoutLog(body)
		if err != nil {
			return err
		}
		id, err := strconv.ParseInt(stem, 10, 64)
		if err != nil || id < 1 {
			return fmt.Errorf("invalid checkout run %q", stem)
		}
		r.CheckoutLogs[id] = log
	case CancelLogsDir:
		log, err := ParseCancelLog(body)
		if err != nil {
			return err
		}
		if id, err := strconv.ParseInt(stem, 10, 64); err != nil || id != log.JobID {
			return fmt.Errorf("cancellation log file %q holds job %d's log", name, log.JobID)
		}
		r.CancelLogs[log.JobID] = log
	case CancelDiagnosticsDir:
		d, err := ParseCancelDiagnostics(body)
		if err != nil {
			return err
		}
		if id, err := strconv.ParseInt(stem, 10, 64); err != nil || id != d.RunID {
			return fmt.Errorf("cancellation diagnostic file %q holds run %d's diagnostic", name, d.RunID)
		}
		r.CancelDiagnostics[d.RunID] = d
	}
	return nil
}

// CanonicalizeCapacity orders source sets for stable input bytes. The page order
// of timelines, job steps and activity entries remains the source's order.
func CanonicalizeCapacity(repos map[string]*CapacityRepository) {
	for _, name := range slices.Sorted(maps.Keys(repos)) {
		r := repos[name]
		slices.SortFunc(r.Runs, func(a, b Run) int {
			if a.ID < b.ID {
				return -1
			}
			if a.ID > b.ID {
				return 1
			}
			return a.Attempt - b.Attempt
		})
		r.Runs = slices.CompactFunc(r.Runs, func(a, b Run) bool { return a.ID == b.ID && a.Attempt == b.Attempt })
		slices.SortFunc(r.TracedRuns, func(a, b Run) int { return cmp.Compare(a.ID, b.ID) })
		slices.SortStableFunc(r.Census, func(a, b PullRequest) int { return a.Number - b.Number })
		slices.SortFunc(r.Sources, func(a, b SourceFile) int {
			if order := strings.Compare(a.Repository, b.Repository); order != 0 {
				return order
			}
			if order := strings.Compare(a.Revision, b.Revision); order != 0 {
				return order
			}
			return strings.Compare(a.Path, b.Path)
		})
	}
}
