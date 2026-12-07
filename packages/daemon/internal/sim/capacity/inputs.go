package capacity

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// InputVersion is independent of both raw.RawFormat and window.Format.
const InputVersion = 1

// Inputs is collection evidence, not a selection, readiness or runner-model
// verdict. Unknown source facts remain absent and are named in Missing.
// CensusRepository is the raw manifest's census repository, the one repository
// PullRequestDiscovery describes; empty, no population was collected. Selection
// is each project repository's facts a selection reads that `capacity inputs`
// prepared with its clone (selection.PrepareFacts): every run's provenance, its
// changed paths and the simulated workloads, under workflow_input_digest; it is
// absent from an input prepared without them. Pools is each runner pool the input
// declares from its repositories' own evidence (PoolDeclaration); absent, it
// declares none, and a runner policy names each repository no pool declares
// incomplete, never a pool with no limit nor cybermonklabs/legion's pool.
type Inputs struct {
	SchemaVersion         int                                `json:"schema_version"`
	SourceDigest          string                             `json:"source_digest"`
	WindowDigest          string                             `json:"window_digest"`
	ProducerRevision      string                             `json:"producer_revision"`
	From                  time.Time                          `json:"from"`
	End                   time.Time                          `json:"end"`
	Repositories          map[string]*raw.CapacityRepository `json:"repositories"`
	OccupancyRepositories []raw.OccupancyRepository          `json:"occupancy_repositories"`
	Missing               []InputGap                         `json:"missing"`
	CensusRepository      string                             `json:"census_repository"`
	PullRequestDiscovery  *PullRequestDiscovery              `json:"pull_request_discovery"`
	Selection             map[string]*selection.Facts        `json:"selection,omitempty"`
	Pools                 []PoolDeclaration                  `json:"pools,omitempty"`
}

// PoolDeclaration is a runner pool: its id, how many jobs it runs at once, the
// repositories whose jobs it runs, the runner labels by which a job of one of
// those repositories is placed in it, and the evidence it is declared from. A
// label places a job only with its repository: the same label of another
// repository is another (repository, label) pair, which this pool does not hold.
// A pool whose capacity the evidence does not show is not declared.
type PoolDeclaration struct {
	Capacity     int      `json:"capacity"`
	Evidence     string   `json:"evidence"`
	Labels       []string `json:"labels"`
	PoolID       string   `json:"pool_id"`
	Repositories []string `json:"repositories"`
}

// validate holds a pool to its id, a capacity of one job or more, its evidence, and
// its labels and repositories, each sorted, named once and none empty.
func (p PoolDeclaration) validate() error {
	if p.PoolID == "" || p.Capacity < 1 || p.Evidence == "" || len(p.Labels) == 0 || len(p.Repositories) == 0 {
		return fmt.Errorf("pool %q lacks its id, a capacity of one job or more, its evidence, its labels or its repositories", p.PoolID)
	}
	if !ascending(p.Labels, strings.Compare) || slices.Contains(p.Labels, "") {
		return fmt.Errorf("pool %s's labels are not sorted, each once, none empty", p.PoolID)
	}
	if !ascending(p.Repositories, strings.Compare) || slices.ContainsFunc(p.Repositories, func(repo string) bool { return !raw.IsRepositoryName(repo) }) {
		return fmt.Errorf("pool %s's repositories are not sorted repository names, each once", p.PoolID)
	}
	return nil
}

type InputGap struct {
	Repository string `json:"repository"`
	Subject    string `json:"subject"`
	Reason     string `json:"reason"`
}

func inputDigest(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// BuildInputs binds verified raw facts to the exact baseline window. No network,
// queue semantics or workflow-revision inference is involved.
func BuildInputs(facts raw.CapacityFacts, w window.Window, windowDigest string) (Inputs, error) {
	m := facts.Manifest
	if w.Format != window.Format || w.Project != m.Project || !w.From.Equal(m.From) || !w.To.Equal(m.To) || w.Before != m.Before || w.After != m.After {
		return Inputs{}, errors.New("capacity inputs: window does not describe the raw directory's span and project")
	}
	// The window must be built from this raw directory and no other: it names each
	// raw file with the same digest and nothing more, beside the one input Build takes
	// from outside the directory (raw.RemovalReasonsInput).
	for name, digest := range m.Files {
		if w.RawFiles[name] != digest {
			return Inputs{}, fmt.Errorf("capacity inputs: window has another or no digest of raw file %s", name)
		}
	}
	for name := range w.RawFiles {
		if _, held := m.Files[name]; !held && name != raw.RemovalReasonsInput {
			return Inputs{}, fmt.Errorf("capacity inputs: window names raw file %s, which this raw directory does not hold", name)
		}
	}
	in := Inputs{SchemaVersion: InputVersion, SourceDigest: facts.SourceDigest, WindowDigest: windowDigest, ProducerRevision: m.Collector,
		From: m.From.Add(-time.Duration(m.Before)), End: m.To.Add(time.Duration(m.After)),
		Repositories: facts.Repositories, OccupancyRepositories: m.OccupancyRepositories, Missing: []InputGap{},
		CensusRepository: m.CensusRepository}
	in.PullRequestDiscovery = discoveryFromFacts(facts)
	if in.Repositories == nil {
		in.Repositories = map[string]*raw.CapacityRepository{}
	}
	gap := func(repo, subject, reason string) { in.Missing = append(in.Missing, InputGap{repo, subject, reason}) }
	for _, unread := range m.Unread {
		gap("", unread.Kind+":"+unread.Subject, unread.Reason)
	}
	if len(in.Repositories) == 0 {
		gap("", "capacity", "capacity files were not collected")
	}
	for _, repo := range slices.Sorted(maps.Keys(in.Repositories)) {
		r := in.Repositories[repo]
		if r == nil {
			return Inputs{}, fmt.Errorf("capacity inputs: null repository %s", repo)
		}
		// A run a trace manifest names is read with its jobs of every attempt, whatever else
		// the collection read of its repository: in a listing of its own, or, for a run the
		// capacity reads already listed, in theirs, which the collection reads once.
		for _, run := range r.TracedRuns {
			_, traced := r.TracedJobs[run.ID]
			if _, listed := r.Jobs[run.ID]; !traced && !listed {
				gap(repo, fmt.Sprintf("traced run %d jobs", run.ID), "not collected")
			}
		}
		if r.Coverage == nil {
			gap(repo, "coverage", "collection did not finish the capacity reads")
			continue
		}
		if !r.Coverage.From.Equal(in.From) || !r.Coverage.End.Equal(in.End) {
			return Inputs{}, fmt.Errorf("capacity inputs: %s coverage differs from the raw reach", repo)
		}
		for _, run := range r.Runs {
			if _, read := r.Jobs[run.ID]; !read {
				gap(repo, fmt.Sprintf("run %d jobs", run.ID), "not collected")
			}
		}
		if r.Coverage.OccupancyOnly {
			continue
		}
		if r.Coverage.CandidateRevision == "" {
			gap(repo, "candidate revision", "no clone supplied an immutable HEAD")
		}
		for _, pull := range r.Census {
			if !pull.Created.Before(in.End) || !pull.Closed.IsZero() && pull.Closed.Before(in.From) {
				continue
			}
			if _, read := r.Pulls[pull.Number]; !read {
				gap(repo, fmt.Sprintf("pull request %d", pull.Number), "not collected")
			}
			if _, read := r.Timelines[pull.Number]; !read {
				gap(repo, fmt.Sprintf("pull request %d timeline", pull.Number), "not collected")
			}
			if _, read := r.Commits[pull.Number]; !read {
				gap(repo, fmt.Sprintf("pull request %d commits", pull.Number), "not collected")
			}
			if _, read := r.CheckRuns[pull.HeadSHA]; !read {
				gap(repo, pull.HeadSHA+" checks", "not collected")
			}
		}
		for _, file := range r.Sources {
			if file.Content == nil {
				gap(file.Repository, file.Revision+":"+file.Path, file.Unavailable)
			}
		}
		// Which act cancelled a cancelled run is evidence the policy reads from these records: a
		// record not read is named, never taken as no cancellation.
		for _, run := range r.Runs {
			jobs, read := r.Jobs[run.ID]
			if !read {
				continue
			}
			for _, job := range jobs {
				if _, actor := raw.CancelActOf(run, job); !actor || !job.Ran() {
					continue
				}
				subject := fmt.Sprintf("job %d cancellation log", job.ID)
				if log, held := r.CancelLogs[job.ID]; !held {
					gap(repo, subject, "not collected")
				} else if log.Unavailable != "" {
					gap(repo, subject, log.Unavailable)
				}
			}
			if run.Conclusion != "cancelled" {
				continue
			}
			subject := fmt.Sprintf("run %d cancellation diagnostics", run.ID)
			if _, found := raw.CancelDiagnosticJob(run, jobs); !found {
				gap(repo, subject, "no job of its attempt ran and concluded cancelled, so no check run's annotations were read")
			} else if d, held := r.CancelDiagnostics[run.ID]; !held {
				gap(repo, subject, "not collected")
			} else if d.Unavailable != "" {
				gap(repo, subject, d.Unavailable)
			}
		}
	}
	for _, occupancy := range in.OccupancyRepositories {
		if r := in.Repositories[occupancy.Repository]; r == nil || r.Coverage == nil {
			gap(occupancy.Repository, "occupancy", "not collected")
		}
	}
	raw.CanonicalizeCapacity(in.Repositories)
	return in, in.validate()
}

func (in Inputs) validate() error {
	if in.SchemaVersion != InputVersion {
		return fmt.Errorf("capacity inputs: schema_version %d, want %d", in.SchemaVersion, InputVersion)
	}
	if !inputDigest(in.SourceDigest) || !inputDigest(in.WindowDigest) || in.ProducerRevision == "" || !in.From.Before(in.End) || in.Repositories == nil || in.Missing == nil {
		return errors.New("capacity inputs: missing input digests, producer revision, span, repositories or missing-evidence list")
	}
	if in.PullRequestDiscovery == nil {
		return errors.New("capacity inputs: discovery has not been normalized")
	}
	if err := in.PullRequestDiscovery.validate(); err != nil {
		return fmt.Errorf("capacity inputs: %w", err)
	}
	// The population is the census repository's alone, and with none named there is none.
	switch d := in.PullRequestDiscovery; {
	case in.CensusRepository == "" && (d.Status != DiscoveryNotCollected || len(d.Repositories) != 0):
		return errors.New("capacity inputs: discovery describes a population no census repository names")
	case in.CensusRepository != "" && (!raw.IsRepositoryName(in.CensusRepository) || d.Status == DiscoveryNotCollected ||
		len(d.Repositories) != 1 || d.Repositories[0] != in.CensusRepository):
		return fmt.Errorf("capacity inputs: discovery is not of the census repository %s alone", in.CensusRepository)
	}
	for _, occupancy := range in.OccupancyRepositories {
		if slices.Contains(in.PullRequestDiscovery.Repositories, occupancy.Repository) {
			return fmt.Errorf("capacity inputs: occupancy-only repository %s is a census source", occupancy.Repository)
		}
	}
	for repo, facts := range in.Selection {
		if facts == nil || in.Repositories[repo] == nil {
			return fmt.Errorf("capacity inputs: selection facts of %s, a repository the input does not hold", repo)
		}
		digest, err := facts.Digest()
		if err != nil || digest != facts.WorkflowInputDigest {
			return fmt.Errorf("capacity inputs: the selection facts of %s do not match their workflow_input_digest", repo)
		}
		// Each listing is of one revision, in revision order, and holds only the workflows of it.
		for i, listing := range facts.WorkflowListings {
			if err := listing.Validate(); err != nil {
				return fmt.Errorf("capacity inputs: the selection facts of %s: %w", repo, err)
			}
			if i > 0 && facts.WorkflowListings[i-1].Revision >= listing.Revision {
				return fmt.Errorf("capacity inputs: the workflow listings of %s are out of revision order, or one is listed twice", repo)
			}
		}
	}
	for repo, r := range in.Repositories {
		if !raw.IsRepositoryName(repo) || r == nil {
			return fmt.Errorf("capacity inputs: invalid repository %q", repo)
		}
		if r.Coverage != nil && (r.Coverage.Repository != repo || r.Coverage.ReadAt.IsZero() || !r.Coverage.From.Equal(in.From) || !r.Coverage.End.Equal(in.End)) {
			return fmt.Errorf("capacity inputs: invalid coverage of %s", repo)
		}
		for _, file := range r.Sources {
			if err := file.Validate(); err != nil {
				return fmt.Errorf("capacity inputs: %w", err)
			}
		}
		for _, jobs := range []map[int64][]raw.Job{r.Jobs, r.TracedJobs} {
			for id, jobs := range jobs {
				for _, job := range jobs {
					if job.ID < 1 || job.RunID != id || job.Attempt < 1 {
						return fmt.Errorf("capacity inputs: invalid job %d of run %d", job.ID, id)
					}
				}
			}
		}
		for id, log := range r.CancelLogs {
			if err := log.Validate(); err != nil {
				return fmt.Errorf("capacity inputs: %w", err)
			}
			if log.JobID != id {
				return fmt.Errorf("capacity inputs: job %d's cancellation log is held as job %d's", log.JobID, id)
			}
		}
		for id, d := range r.CancelDiagnostics {
			if err := d.Validate(); err != nil {
				return fmt.Errorf("capacity inputs: %w", err)
			}
			if d.RunID != id {
				return fmt.Errorf("capacity inputs: run %d's cancellation diagnostic is held as run %d's", d.RunID, id)
			}
		}
	}
	// A pool is named once, and a (repository, label) pair places a job in one pool.
	ids, pairs := map[string]bool{}, map[[2]string]string{}
	for _, pool := range in.Pools {
		if err := pool.validate(); err != nil {
			return fmt.Errorf("capacity inputs: %w", err)
		}
		if ids[pool.PoolID] {
			return fmt.Errorf("capacity inputs: pool %s is declared twice", pool.PoolID)
		}
		ids[pool.PoolID] = true
		for _, repo := range pool.Repositories {
			for _, label := range pool.Labels {
				if other, held := pairs[[2]string{repo, label}]; held {
					return fmt.Errorf("capacity inputs: pools %s and %s both place %s's jobs labelled %s", other, pool.PoolID, repo, label)
				}
				pairs[[2]string{repo, label}] = pool.PoolID
			}
		}
	}
	return nil
}

type inputCounter struct{ count int64 }

func (c *inputCounter) Write(p []byte) (int, error) { c.count += int64(len(p)); return len(p), nil }

// WriteInputs writes deterministic gzip JSON through window.WriteFile's atomic
// replacement. Its digest is the runner_input_digest used by later replay tasks.
func WriteInputs(path string, in Inputs) (string, int64, error) {
	if in.PullRequestDiscovery == nil {
		in.PullRequestDiscovery = notCollectedDiscovery()
	}
	if err := in.validate(); err != nil {
		return "", 0, err
	}
	digest, size := sha256.New(), &inputCounter{}
	err := window.WriteFile("capacity inputs", path, func(file io.Writer) error {
		buffered := bufio.NewWriterSize(file, 1<<20)
		gz := gzip.NewWriter(io.MultiWriter(buffered, digest, size))
		gz.Header = gzip.Header{OS: 255}
		if err := jsonv2.MarshalWrite(gz, in, json.DefaultOptionsV1()); err != nil {
			_ = gz.Close()
			return err
		}
		if _, err := gz.Write([]byte{'\n'}); err != nil {
			_ = gz.Close()
			return err
		}
		if err := gz.Close(); err != nil {
			return err
		}
		return buffered.Flush()
	})
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(digest.Sum(nil)), size.count, nil
}

// ReadInputs accepts only the versioned gzip format. Unknown fields at every
// level, trailing JSON, corrupt gzip trailers and a mismatched digest fail.
func ReadInputs(path, expectedDigest string) (Inputs, string, error) {
	file, err := os.Open(path)
	if err != nil {
		return Inputs{}, "", err
	}
	defer file.Close()
	digest := sha256.New()
	gz, err := gzip.NewReader(io.TeeReader(file, digest))
	if err != nil {
		return Inputs{}, "", err
	}
	defer gz.Close()
	decoder := json.NewDecoder(gz)
	decoder.DisallowUnknownFields()
	var in Inputs
	if err := decoder.Decode(&in); err != nil {
		return Inputs{}, "", fmt.Errorf("capacity inputs: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("trailing JSON value")
		}
		return Inputs{}, "", fmt.Errorf("capacity inputs: %w", err)
	}
	if _, err := io.Copy(io.Discard, file); err != nil {
		return Inputs{}, "", err
	}
	sum := hex.EncodeToString(digest.Sum(nil))
	if expectedDigest != "" && sum != expectedDigest {
		return Inputs{}, "", fmt.Errorf("capacity inputs: sha256 %s, want %s", sum, expectedDigest)
	}
	if in.PullRequestDiscovery == nil {
		in.PullRequestDiscovery = notCollectedDiscovery()
	}
	if err := in.validate(); err != nil {
		return Inputs{}, "", err
	}
	return in, sum, nil
}
