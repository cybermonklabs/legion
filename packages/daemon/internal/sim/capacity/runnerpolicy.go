package capacity

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// StandardHostedLabels are the workflow labels of GitHub's standard hosted runners, for public and
// private repositories alike, as GitHub's "GitHub-hosted runners reference" listed them when read
// on 2026-12-07 (https://docs.github.com/en/actions/reference/runners/github-hosted-runners,
// "Standard GitHub-hosted runners"), sorted. A larger runner's or a self-hosted runner's label is
// none of them.
var StandardHostedLabels = []string{
	"macos-15", "macos-15-intel", "macos-26", "macos-26-intel", "macos-latest",
	"ubuntu-22.04", "ubuntu-22.04-arm", "ubuntu-24.04", "ubuntu-24.04-arm", "ubuntu-26.04", "ubuntu-26.04-arm",
	"ubuntu-latest", "ubuntu-slim",
	"windows-11-arm", "windows-11-vs2026-arm", "windows-2022", "windows-2025", "windows-2025-vs2026", "windows-latest",
	"xcode-27",
}

// StandardHostedPool is the pool cybermonklabs/legion's jobs run in: the 360 standard
// GitHub-hosted runner slots it shares with cybermonklabs/oh-my-pi, whose recorded jobs are the
// competing occupancy (the spec's shared 360-slot pool; event contract v19). It is the one pool
// this build declares itself; every other repository's pool is a capacity input's own declaration.
var StandardHostedPool = PoolDeclaration{
	Capacity: 360,
	Evidence: "the spec's shared 360-slot pool of GitHub's standard hosted runners that cybermonklabs/legion and cybermonklabs/oh-my-pi run in " +
		"(event contract v19), with the standard labels GitHub's hosted-runner reference listed on 2026-12-07",
	Labels:       StandardHostedLabels,
	PoolID:       "cybermonklabs-standard-hosted",
	Repositories: []string{"cybermonklabs/legion", "cybermonklabs/oh-my-pi"},
}

// The kinds of a pool decision: a pool that runs the jobs of more than one repository (shared), a
// pool of one repository's alone (separate), or no pool, with the reason (incomplete).
const (
	PoolShared     = "shared"
	PoolSeparate   = "separate"
	PoolIncomplete = "incomplete"
)

// PoolDecision is where a job of a repository with a runner label runs: its pool and the pool's
// capacity, or no pool and why.
type PoolDecision struct {
	Kind     string
	PoolID   string
	Capacity int
	Reason   string
}

// declaredPools is the pools a runner policy reads from in: StandardHostedPool and the input's own
// declarations, in pool order. It refuses a declaration of StandardHostedPool's id, or one that
// places a (repository, label) pair StandardHostedPool places: no input moves those jobs.
func declaredPools(in Inputs) ([]PoolDeclaration, error) {
	pools := []PoolDeclaration{StandardHostedPool}
	for _, pool := range in.Pools {
		if pool.PoolID == StandardHostedPool.PoolID {
			return nil, fmt.Errorf("the capacity input declares pool %s, which is this build's own", pool.PoolID)
		}
		for _, repo := range pool.Repositories {
			for _, label := range pool.Labels {
				if decision := PoolDecisionFor([]PoolDeclaration{StandardHostedPool}, repo, label); decision.Kind != PoolIncomplete {
					return nil, fmt.Errorf("the capacity input's pool %s places %s's jobs labelled %s, which %s runs", pool.PoolID, repo, label, decision.PoolID)
				}
			}
		}
		pools = append(pools, pool)
	}
	slices.SortFunc(pools, func(a, b PoolDeclaration) int { return strings.Compare(a.PoolID, b.PoolID) })
	return pools, nil
}

// PoolDecisionFor is the pool of pools that runs a job of repository labelled label: the one pool
// that declares both the repository and the label. A label alone moves no job into a pool, so the
// same label of another repository is decided by that repository's own pool; a pair no pool
// declares is incomplete, never a pool with no limit nor StandardHostedPool.
func PoolDecisionFor(pools []PoolDeclaration, repository, label string) PoolDecision {
	for _, pool := range pools {
		if !slices.Contains(pool.Repositories, repository) || !slices.Contains(pool.Labels, label) {
			continue
		}
		kind := PoolSeparate
		if len(pool.Repositories) > 1 {
			kind = PoolShared
		}
		return PoolDecision{Kind: kind, PoolID: pool.PoolID, Capacity: pool.Capacity, Reason: pool.Evidence}
	}
	return PoolDecision{Kind: PoolIncomplete, Reason: fmt.Sprintf("no pool declares runner label %q for %s's jobs", label, repository)}
}

// The orders and states of a runner policy's parts.
var assignmentOrder = []string{"ready_time", "job_identity"}

const (
	OccupancyCovered      = "covered"
	OccupancyNotCollected = "not_collected"
)

// RunnerPolicy is the runner policy of a workload: each pool its jobs and their competitors run in,
// with its capacity, the repositories whose jobs it runs, the (repository, label) pairs of the
// recorded jobs it takes, and the competing occupancy it includes; the labels no pool takes; the
// order in which a pool's ready jobs take free slots (ready time, then job identity); and the
// release of a slot at the job's effective end. RecordFrom and RecordEnd are the span of the
// capacity input it was written from.
type RunnerPolicy struct {
	AssignmentOrder     []string     `json:"assignment_order"`
	BackgroundDigest    *string      `json:"background_digest"`
	CapacityInputDigest string       `json:"capacity_input_digest"`
	Incomplete          []PolicyGap  `json:"incomplete"`
	Pools               []RunnerPool `json:"pools"`
	ProducerRevision    string       `json:"producer_revision"`
	RecordEnd           time.Time    `json:"record_end"`
	RecordFrom          time.Time    `json:"record_from"`
	Release             string       `json:"release"`
	SchemaVersion       int          `json:"schema_version"`
	Status              string       `json:"status"`
	Workload            string       `json:"workload"`
	WorkloadRevisions   []string     `json:"workload_revisions"`
}

// RunnerPool is one pool of a runner policy. CompetingOccupancy is each repository whose jobs share
// the pool but which the replay does not simulate, with the span its recorded jobs cover or the
// reason they are not held; Decisions is each (repository, label) of the input's recorded jobs that
// the pool takes. A pool any of whose competing occupancy is not held is incomplete.
type RunnerPool struct {
	Capacity           int                 `json:"capacity"`
	CompetingOccupancy []OccupancyCoverage `json:"competing_occupancy"`
	Decisions          []LabelDecision     `json:"decisions"`
	Evidence           string              `json:"evidence"`
	Labels             []string            `json:"labels"`
	PoolID             string              `json:"pool_id"`
	Repositories       []string            `json:"repositories"`
	Status             string              `json:"status"`
}

// LabelDecision is one (repository, runner label) pair a pool takes.
type LabelDecision struct {
	Label      string `json:"label"`
	Repository string `json:"repository"`
}

// OccupancyCoverage is a competing repository's occupancy: covered over [From, End), the span its
// recorded runs and jobs were read for, or not collected, with the reason and no span.
type OccupancyCoverage struct {
	End        *time.Time `json:"end"`
	From       *time.Time `json:"from"`
	Reason     string     `json:"reason"`
	Repository string     `json:"repository"`
	Status     string     `json:"status"`
}

// BuildRunnerPolicy writes the runner policy of workload from in, whose file's digest is
// inputDigest, the background manifest's digest where one was read, and producer, the commit of the
// build. A pool is listed where it runs a repository the input holds, or where the input declares
// it. Each label of each repository's recorded jobs is decided by
// PoolDecisionFor; a label no pool takes, a project repository no pool runs, and a pool whose
// competing occupancy the input does not hold are each a gap, and the policy is then incomplete.
func BuildRunnerPolicy(in Inputs, inputDigest string, background *string, workload, producer string) (RunnerPolicy, error) {
	placement, err := placeWorkload(in, workload)
	if err != nil {
		return RunnerPolicy{}, err
	}
	pools, err := declaredPools(in)
	if err != nil {
		return RunnerPolicy{}, err
	}
	p := RunnerPolicy{AssignmentOrder: slices.Clone(assignmentOrder), BackgroundDigest: background, CapacityInputDigest: inputDigest,
		Incomplete: []PolicyGap{}, Pools: []RunnerPool{}, ProducerRevision: producer, RecordEnd: in.End.UTC(), RecordFrom: in.From.UTC(),
		Release: ReleaseAtEffectiveEnd, SchemaVersion: RunnerPolicyVersion, Workload: workload, WorkloadRevisions: placement.revisions}
	projects := projectRepositories(in)
	occupancy := map[string]*OccupancyCoverage{}
	for _, o := range in.OccupancyRepositories {
		if r := in.Repositories[o.Repository]; r != nil && r.Coverage != nil {
			from, end := o.From.UTC(), o.End.UTC()
			occupancy[o.Repository] = &OccupancyCoverage{End: &end, From: &from, Repository: o.Repository, Status: OccupancyCovered}
		}
	}
	listed := map[string]int{}
	for _, pool := range pools {
		declared := slices.ContainsFunc(in.Pools, func(d PoolDeclaration) bool { return d.PoolID == pool.PoolID })
		if !declared && !slices.ContainsFunc(pool.Repositories, func(repo string) bool { return in.Repositories[repo] != nil }) {
			continue
		}
		rp := RunnerPool{Capacity: pool.Capacity, CompetingOccupancy: []OccupancyCoverage{}, Decisions: []LabelDecision{}, Evidence: pool.Evidence,
			Labels: slices.Clone(pool.Labels), PoolID: pool.PoolID, Repositories: slices.Clone(pool.Repositories), Status: PolicyComplete}
		for _, repo := range pool.Repositories {
			if slices.Contains(projects, repo) {
				continue
			}
			coverage := occupancy[repo]
			if coverage == nil {
				coverage = &OccupancyCoverage{Reason: "the capacity input holds no occupancy read of its runs and jobs", Repository: repo, Status: OccupancyNotCollected}
				rp.Status = PolicyIncomplete
				p.Incomplete = append(p.Incomplete, PolicyGap{Reason: coverage.Reason, Repository: repo, Subject: "pool " + pool.PoolID + " competing occupancy"})
			}
			rp.CompetingOccupancy = append(rp.CompetingOccupancy, *coverage)
		}
		listed[pool.PoolID] = len(p.Pools)
		p.Pools = append(p.Pools, rp)
	}
	for _, repo := range slices.Sorted(maps.Keys(in.Repositories)) {
		r := in.Repositories[repo]
		if r == nil {
			continue
		}
		labels := map[string]bool{}
		for _, jobs := range r.Jobs {
			for _, job := range jobs {
				for _, label := range job.Labels {
					labels[label] = true
				}
			}
		}
		runs := false
		for _, label := range slices.Sorted(maps.Keys(labels)) {
			decision := PoolDecisionFor(pools, repo, label)
			i, held := listed[decision.PoolID]
			if decision.Kind == PoolIncomplete || !held {
				p.Incomplete = append(p.Incomplete, PolicyGap{Reason: decision.Reason, Repository: repo, Subject: "runner label " + label})
				continue
			}
			p.Pools[i].Decisions = append(p.Pools[i].Decisions, LabelDecision{Label: label, Repository: repo})
			runs = true
		}
		if slices.Contains(projects, repo) && !runs && !slices.ContainsFunc(pools, func(pool PoolDeclaration) bool { return slices.Contains(pool.Repositories, repo) }) {
			p.Incomplete = append(p.Incomplete, PolicyGap{Reason: "no pool declares the repository", Repository: repo, Subject: "runner pool"})
		}
	}
	slices.SortFunc(p.Incomplete, comparePolicyGaps)
	p.Status = PolicyComplete
	if len(p.Incomplete) > 0 {
		p.Status = PolicyIncomplete
	}
	return p, p.validate()
}

func compareLabelDecisions(a, b LabelDecision) int {
	if c := strings.Compare(a.Repository, b.Repository); c != 0 {
		return c
	}
	return strings.Compare(a.Label, b.Label)
}

// validate holds a runner policy to its version, its inputs' digests and producer, its span and
// workload, its fixed orders, and each pool to a declaration's shape, its decisions to its own
// repositories and labels, and its status to its occupancy; the policy is complete exactly where it
// names no gap.
func (p RunnerPolicy) validate() error {
	if p.SchemaVersion != RunnerPolicyVersion {
		return fmt.Errorf("runner policy: schema_version %d, want %d", p.SchemaVersion, RunnerPolicyVersion)
	}
	if !validDigests(p.CapacityInputDigest, p.BackgroundDigest) || p.ProducerRevision == "" || !isUTC(p.RecordFrom) || !isUTC(p.RecordEnd) || !p.RecordFrom.Before(p.RecordEnd) {
		return errors.New("runner policy: no digest of its capacity input, an invalid background digest, no producer revision or no span")
	}
	if !validWorkload(p.Workload, p.WorkloadRevisions) {
		return errors.New("runner policy: no workload revision, or revisions its workload does not have, sorted and each once")
	}
	if !slices.Equal(p.AssignmentOrder, assignmentOrder) || p.Release != ReleaseAtEffectiveEnd {
		return errors.New("runner policy: the assignment order is not ready time then job identity, or a slot is released before the job's effective end")
	}
	if !validGaps(p.Incomplete) {
		return errors.New("runner policy: a gap without its subject or reason, or gaps out of their order")
	}
	if !ascending(p.Pools, func(a, b RunnerPool) int { return strings.Compare(a.PoolID, b.PoolID) }) {
		return errors.New("runner policy: pools out of their order, or one named twice")
	}
	complete := len(p.Incomplete) == 0
	for _, pool := range p.Pools {
		declared := PoolDeclaration{Capacity: pool.Capacity, Evidence: pool.Evidence, Labels: pool.Labels, PoolID: pool.PoolID, Repositories: pool.Repositories}
		if err := declared.validate(); err != nil {
			return fmt.Errorf("runner policy: %w", err)
		}
		if !ascending(pool.Decisions, compareLabelDecisions) || slices.ContainsFunc(pool.Decisions, func(d LabelDecision) bool {
			return !slices.Contains(pool.Repositories, d.Repository) || !slices.Contains(pool.Labels, d.Label)
		}) {
			return fmt.Errorf("runner policy: pool %s takes a label or repository it does not declare, or its decisions are out of their order", pool.PoolID)
		}
		status := PolicyComplete
		if !ascending(pool.CompetingOccupancy, func(a, b OccupancyCoverage) int { return strings.Compare(a.Repository, b.Repository) }) {
			return fmt.Errorf("runner policy: pool %s's competing occupancy is out of its order", pool.PoolID)
		}
		for _, o := range pool.CompetingOccupancy {
			switch {
			case !slices.Contains(pool.Repositories, o.Repository):
				return fmt.Errorf("runner policy: pool %s names the occupancy of %s, a repository it does not run", pool.PoolID, o.Repository)
			case o.Status == OccupancyCovered && o.From != nil && o.End != nil && isUTC(*o.From) && isUTC(*o.End) && o.From.Before(*o.End) && o.Reason == "":
			case o.Status == OccupancyNotCollected && o.From == nil && o.End == nil && o.Reason != "":
				status = PolicyIncomplete
			default:
				return fmt.Errorf("runner policy: pool %s's occupancy of %s is neither covered over a span nor not collected with its reason", pool.PoolID, o.Repository)
			}
		}
		if pool.Status != status {
			return fmt.Errorf("runner policy: pool %s is %s, but its occupancy makes it %s", pool.PoolID, pool.Status, status)
		}
		complete = complete && status == PolicyComplete
	}
	if want := map[bool]string{true: PolicyComplete, false: PolicyIncomplete}[complete]; p.Status != want {
		return fmt.Errorf("runner policy: status %q, but its gaps and pools make it %s", p.Status, want)
	}
	return nil
}

// WriteRunnerPolicy writes p to path in canonical JSON, through window.WriteFile's atomic
// replacement, and answers its SHA-256, the run header's runner_policy_digest, and its size.
func WriteRunnerPolicy(path string, p RunnerPolicy) (string, int64, error) {
	if err := p.validate(); err != nil {
		return "", 0, err
	}
	return writeDocument("runner policy", path, p)
}

// ReadRunnerPolicy reads the runner policy path holds, strictly (readDocument), and answers it with
// its SHA-256. It refuses an unknown or a missing member, a null where a value is due, and a policy
// with no workload revision, a pool of no capacity, or a status its gaps do not give.
func ReadRunnerPolicy(path string) (RunnerPolicy, string, error) {
	var p RunnerPolicy
	digest, err := readDocument("runner policy", path, &p)
	if err != nil {
		return RunnerPolicy{}, "", err
	}
	if err := p.validate(); err != nil {
		return RunnerPolicy{}, "", err
	}
	return p, digest, nil
}
