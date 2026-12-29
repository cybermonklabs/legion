package builder

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/codegraphbases/testguard"
)

var (
	commitID = regexp.MustCompile(`^[a-f0-9]{40}$`)
	sha256ID = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// SourceBundle identifies one shallow Git bundle staged for the Job.
type SourceBundle struct {
	Bucket string `json:"bucket"`
	Object string `json:"object"`
}

// Request is the non-secret Job payload passed from the scheduler to the builder.
type Request struct {
	Repo               string                    `json:"repo"`
	Attempt            int                       `json:"attempt"`
	Engine             codegraphbases.Engine     `json:"engine"`
	Sources            codegraphbases.Sources    `json:"sources"`
	Buckets            codegraphbases.BucketPair `json:"buckets"`
	Test               bool                      `json:"test,omitempty"`
	TestBuckets        codegraphbases.BucketPair `json:"testBuckets,omitempty"`
	ProductionBuckets  codegraphbases.BucketPair `json:"productionBuckets,omitempty"`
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
}

// Validate checks the inputs needed by kind before any builder client starts.
func (r Request) Validate(kind jobspec.Kind) error {
	if _, err := codegraphbases.IndexObjectName(r.Repo, r.Engine.Hash); err != nil {
		return fmt.Errorf("repository and engine: %w", err)
	}
	if r.Attempt < 1 {
		return errors.New("attempt must be positive")
	}
	if err := validateBrokerProfile(r.BrokerProfile); err != nil {
		return err
	}
	regions := r.Buckets.Regions()
	if len(regions) != 2 || regions[0] == "" || r.Buckets[regions[0]] == "" ||
		r.Buckets[regions[1]] == "" || r.Buckets[regions[0]] == r.Buckets[regions[1]] {
		return errors.New("a Job needs two distinct buckets in named regions")
	}
	if r.Test || kind == jobspec.FetchProbe {
		if err := testguard.ValidateTargets(r.Buckets, r.TestBuckets, r.ProductionBuckets); err != nil {
			return err
		}
		if r.ProductionBuckets[regions[0]] == r.ProductionBuckets[regions[1]] {
			return errors.New("the configured production pair needs two distinct buckets")
		}
		for _, region := range regions {
			if r.Buckets[region] != r.TestBuckets[region] || r.ProductionBuckets[region] == "" {
				return fmt.Errorf("region %q must use its configured test bucket and have a configured production bucket", region)
			}
		}
	}
	if r.Bundle != nil && (r.Bundle.Bucket == "" || r.Bundle.Object == "") {
		return errors.New("a source bundle needs a bucket and object name")
	}

	switch kind {
	case jobspec.Update, jobspec.Full:
		if r.DefaultBranch == "" || !commitID.MatchString(r.Commit) || r.Run == "" || r.RunSequence < 1 {
			return errors.New("build needs a default branch, full commit id, run and positive run sequence")
		}
		if r.Engine.Release == "" || !sha256ID.MatchString(r.ArchiveSHA256) {
			return errors.New("build needs a release and pinned SHA-256 digest")
		}
		if r.Predecessor != "" && !canonicalUUID(r.Predecessor) {
			return errors.New("predecessor must be a canonical UUID")
		}
	case jobspec.FetchProbe:
		if !r.Test || !commitID.MatchString(r.Commit) || (r.BrokerURL == "") == (r.Bundle == nil) ||
			r.Bundle != nil && r.BrokerProfile != "" {
			return errors.New("fetch probe needs a test Job, full commit id and exactly one source transport")
		}
	case jobspec.Withdraw:
		if !canonicalUUID(r.WithdrawGeneration) {
			return errors.New("withdrawal needs a canonical generation UUID")
		}
	case jobspec.List, jobspec.BucketGC, jobspec.Retire:
	default:
		return fmt.Errorf("unknown builder kind %q", kind)
	}
	return nil
}

func canonicalUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}
