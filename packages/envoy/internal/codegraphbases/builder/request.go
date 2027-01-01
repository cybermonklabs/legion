package builder

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

var (
	commitID    = regexp.MustCompile(`^[a-f0-9]{40}$`)
	sha256ID    = regexp.MustCompile(`^[a-f0-9]{64}$`)
	bundleRunID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
)

// SourceBundle identifies one shallow Git bundle staged for the Job.
type SourceBundle struct {
	Bucket       string `json:"bucket"`
	Object       string `json:"object"`
	RepositoryID int64  `json:"repositoryId"`
	Generation   int64  `json:"generation,omitempty"`
	Size         int64  `json:"size,omitempty"`
	CRC32C       uint32 `json:"crc32c,omitempty"`
}

// Request is the non-secret Job payload passed from the scheduler to the builder.
type Request struct {
	Repo               string                    `json:"repo,omitempty"`
	RepositoryID       int64                     `json:"repositoryId,omitempty"`
	Attempt            int                       `json:"attempt"`
	Engine             codegraphbases.Engine     `json:"engine,omitzero"`
	Sources            codegraphbases.Sources    `json:"sources"`
	Buckets            codegraphbases.BucketPair `json:"buckets"`
	Test               bool                      `json:"test,omitempty"`
	TestBuckets        codegraphbases.BucketPair `json:"testBuckets"`
	ProductionBuckets  codegraphbases.BucketPair `json:"productionBuckets"`
	DefaultBranch      string                    `json:"defaultBranch,omitempty"`
	Commit             string                    `json:"commit,omitempty"`
	Run                string                    `json:"run,omitempty"`
	RunSequence        int64                     `json:"runSequence,omitempty"`
	Predecessor        string                    `json:"predecessor,omitempty"`
	WithdrawGeneration string                    `json:"withdrawGeneration,omitempty"`
	ArchiveSHA256      string                    `json:"archiveSHA256,omitempty"`
	ReleaseBaseURL     string                    `json:"releaseBaseURL,omitempty"`
	Bundle             *SourceBundle             `json:"bundle,omitempty"`
	BrokerURL          string                    `json:"brokerURL,omitempty"`
	BrokerProfile      string                    `json:"brokerProfile,omitempty"`
	MeasureCompression bool                      `json:"measureCompression,omitempty"`
	RequiredDiskBytes  int64                     `json:"-"`
}

// Validate checks the inputs needed by kind before any builder client starts.
func (r Request) Validate(kind jobspec.Kind) error {
	switch {
	case !slices.Contains(jobspec.Kinds(), kind):
		return fmt.Errorf("unknown builder kind %q", kind)
	case kind == jobspec.List:
		if r.Repo != "" || r.RepositoryID != 0 || r.Engine.Hash != "" || r.Engine.Release != "" || r.Engine.Settings != nil {
			return errors.New("list is tenant-wide and requires no repository or engine")
		}
		if !canonicalUUID(r.Run) || r.Sources.Revision < 0 {
			return errors.New("list needs a canonical run UUID and a nonnegative source list revision")
		}
	default:
		if _, err := codegraphbases.IndexObjectName(r.Repo, r.RepositoryID, r.Engine.Hash); err != nil {
			return fmt.Errorf("repository and engine: %w", err)
		}
	}
	if r.Attempt < 1 {
		return errors.New("attempt must be positive")
	}
	if err := validateBrokerProfile(r.BrokerProfile); err != nil {
		return err
	}
	if err := r.validateBucketPairs(r.Test || kind == jobspec.FetchProbe); err != nil {
		return err
	}

	switch kind {
	case jobspec.InitializeIndex:
		if !canonicalUUID(r.Run) || r.RunSequence != 0 || r.Commit != "" || r.Predecessor != "" ||
			r.WithdrawGeneration != "" || r.Bundle != nil || r.BrokerURL != "" || r.BrokerProfile != "" {
			return errors.New("initialize-index needs a canonical run UUID and no build, withdrawal, or source transport inputs")
		}
		if r.Engine.Release == "" || r.Engine.Settings == nil {
			return errors.New("initialize-index needs the engine release and settings")
		}
		if err := checkEngineSettings(r.Engine.Settings); err != nil {
			return err
		}
		return r.validateSource(true)
	case jobspec.Update, jobspec.Full:
		if r.DefaultBranch == "" || r.Run == "" || r.RunSequence < 1 {
			return errors.New("build needs a default branch, run and positive run sequence")
		}
		if (r.Bundle != nil || r.Commit != "") && !commitID.MatchString(r.Commit) {
			return errors.New("build needs a full commit id on the bundle route, and a full commit id or none on the direct route")
		}
		if r.Engine.Release == "" || !sha256ID.MatchString(r.ArchiveSHA256) {
			return errors.New("build needs a release and pinned SHA-256 digest")
		}
		if r.Predecessor != "" && !canonicalUUID(r.Predecessor) {
			return errors.New("predecessor must be a canonical UUID")
		}
		if err := r.validateSource(true); err != nil {
			return err
		}
	case jobspec.FetchProbe:
		if !r.Test || !commitID.MatchString(r.Commit) || (r.BrokerURL == "") == (r.Bundle == nil) ||
			r.Bundle != nil && r.BrokerProfile != "" {
			return errors.New("fetch probe needs a test Job, full commit id and exactly one source transport")
		}
		if err := r.validateSource(false); err != nil {
			return err
		}
	case jobspec.Withdraw:
		if !canonicalUUID(r.WithdrawGeneration) {
			return errors.New("withdrawal needs a canonical generation UUID")
		}
	}
	return r.validateSourceBundle()
}

func (r Request) validateBucketPairs(test bool) error {
	regions := r.Buckets.Regions()
	if len(regions) != 2 || regions[0] == "" {
		return errors.New("a Job needs two bucket targets in named regions")
	}
	if len(r.TestBuckets) != 2 || len(r.ProductionBuckets) != 2 {
		return errors.New("a Job needs exactly two configured test buckets and two configured production buckets")
	}
	targets, role := r.ProductionBuckets, "production"
	if test {
		targets, role = r.TestBuckets, "test"
	}
	seen := make(map[string]bool, 4)
	for _, region := range regions {
		configured := [2]string{r.TestBuckets[region], r.ProductionBuckets[region]}
		for _, bucket := range configured {
			if bucket == "" {
				return fmt.Errorf("region %q needs a configured test bucket and production bucket", region)
			}
			if seen[bucket] {
				return fmt.Errorf("configured bucket %q is repeated across the test and production pairs", bucket)
			}
			seen[bucket] = true
		}
		if r.Buckets[region] != targets[region] {
			return fmt.Errorf("region %q must target its configured %s bucket %q, got %q", region, role, targets[region], r.Buckets[region])
		}
	}
	return nil
}

func (r Request) validateSource(checkBranch bool) error {
	if _, err := sourceRepository(r.Repo); err != nil {
		return err
	}
	found := false
	for _, source := range r.Sources.Sources {
		if source.Repo != r.Repo || source.RepositoryID != r.RepositoryID {
			continue
		}
		if checkBranch && source.DefaultBranch != r.DefaultBranch {
			return fmt.Errorf("default branch %q differs from sealed source branch %q", r.DefaultBranch, source.DefaultBranch)
		}
		found = true
	}
	if !found {
		return fmt.Errorf("sealed source list does not contain repository %q with ID %d", r.Repo, r.RepositoryID)
	}
	return nil
}

func (r Request) validateSourceBundle() error {
	if r.Bundle == nil {
		return nil
	}
	if r.Bundle.RepositoryID != r.RepositoryID {
		return fmt.Errorf("source bundle repository ID %d differs from request repository ID %d", r.Bundle.RepositoryID, r.RepositoryID)
	}
	if r.Bundle.Bucket == "" {
		return errors.New("a source bundle needs a bucket")
	}
	if !bundleRunID.MatchString(r.Run) {
		return errors.New("source bundle run must be one safe object name component")
	}
	prefix, err := codegraphbases.RepositoryObjectPrefix("", r.Repo, r.RepositoryID)
	if err != nil {
		return err
	}
	accepted := "acceptance/" + r.Run + "/" + prefix + "source.bundle"
	if r.Bundle.Object == accepted {
		if !r.Test {
			return errors.New("acceptance bundles can only target the verified test pair")
		}
		return nil
	}
	attemptPrefix := "codegraph-source/" + prefix + r.Run + "/" + strconv.Itoa(r.Attempt) + "/"
	leaf, inAttempt := strings.CutPrefix(r.Bundle.Object, attemptPrefix)
	digest, isBundle := strings.CutSuffix(leaf, ".bundle")
	if !inAttempt || !isBundle || !sha256ID.MatchString(digest) || !canonicalUUID(r.Run) {
		return errors.New("source bundle key does not match the sealed repository and attempt")
	}
	if r.Bundle.Generation <= 0 || r.Bundle.Size <= 0 {
		return errors.New("scheduler source bundle needs a positive object generation and size")
	}
	return nil
}

func canonicalUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}
