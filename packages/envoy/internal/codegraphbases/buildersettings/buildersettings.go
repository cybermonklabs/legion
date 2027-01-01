// Package buildersettings holds the rules for the values of the CodeGraph scheduler's builder
// settings: the regional bucket pairs, the measured disk profiles, the probe workers and the
// builder broker's URL. Dispatch's startup and the deployment component hold the settings to these
// rules, so both refuse the same values.
package buildersettings

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
	strictjson "sigs.k8s.io/json"

	"github.com/sjawhar/envoy/internal/settingurl"
)

// The builder settings whose values this package reads.
const (
	BucketsSetting      = "DISPATCH_CODEGRAPH_BUCKETS"
	TestBucketsSetting  = "DISPATCH_CODEGRAPH_TEST_BUCKETS"
	DiskProfilesSetting = "DISPATCH_CODEGRAPH_DISK_PROFILES"
	ProbeWorkersSetting = "DISPATCH_CODEGRAPH_PROBE_WORKERS"
	BrokerURLSetting    = "DISPATCH_CODEGRAPH_BROKER_URL"
)

// EngineHashPattern is the form of an engine hash: 64 lowercase hexadecimal digits.
var EngineHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ParseBucketPair decodes a comma-separated region=bucket pair.
func ParseBucketPair(text string) (map[string]string, error) {
	pair := make(map[string]string, 2)
	seen := make(map[string]bool, 2)
	for _, part := range strings.Split(text, ",") {
		region, bucket, ok := strings.Cut(part, "=")
		if !ok || region == "" || bucket == "" || strings.ContainsAny(part, " /\\\r\n\t") || pair[region] != "" || seen[bucket] {
			return nil, errors.New("buckets must be a pair of distinct region=bucket values")
		}
		pair[region] = bucket
		seen[bucket] = true
	}
	if len(pair) != 2 {
		return nil, errors.New("buckets must be a pair of distinct region=bucket values")
	}
	return pair, nil
}

// BucketPair reads raw, the value of the bucket pair setting named setting: a us-west1 bucket and
// a us-central1 bucket.
func BucketPair(setting, raw string) (map[string]string, error) {
	pair, err := ParseBucketPair(raw)
	if err == nil && (pair["us-west1"] == "" || pair["us-central1"] == "") {
		err = fmt.Errorf("expected us-west1 and us-central1")
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", setting, err)
	}
	return pair, nil
}

// TestBucketsRefusal is the rule that test, the test bucket pair, breaks beside production, or
// nil: with either pair set, ValidateTargets holds test to itself and to production.
func TestBucketsRefusal(production, test map[string]string) error {
	if production == nil && test == nil {
		return nil
	}
	if err := ValidateTargets(test, test, production); err != nil {
		return fmt.Errorf("%s: %w", TestBucketsSetting, err)
	}
	return nil
}

// ValidateTargets checks the configured sets before connecting to storage.
func ValidateTargets(targets, test, production map[string]string) error {
	if len(test) != 2 || len(production) != 2 || len(targets) == 0 {
		return errors.New("test tooling requires configured test and production pairs and a target")
	}
	for _, pair := range []map[string]string{targets, test, production} {
		if err := DistinctBuckets(pair); err != nil {
			return err
		}
	}
	allowed := make(map[string]bool, 2)
	for _, bucket := range test {
		allowed[bucket] = true
	}
	for _, bucket := range production {
		if allowed[bucket] {
			return fmt.Errorf("test and production buckets overlap at %q", bucket)
		}
	}
	for _, bucket := range targets {
		if !allowed[bucket] {
			return fmt.Errorf("bucket %q is outside the configured test pair", bucket)
		}
	}
	return nil
}

// DistinctBuckets checks that pair names one or two buckets, each by a region and each once.
func DistinctBuckets(pair map[string]string) error {
	if len(pair) == 0 || len(pair) > 2 {
		return errors.New("expected one or two regional buckets")
	}
	names := make(map[string]bool, len(pair))
	for region, name := range pair {
		if region == "" || name == "" || names[name] {
			return errors.New("expected distinct region=bucket values")
		}
		names[name] = true
	}
	return nil
}

// JobKind is the mode of a builder Job.
type JobKind string

const (
	KindUpdate          JobKind = "update"
	KindFull            JobKind = "full"
	KindInitializeIndex JobKind = "initialize-index"
	KindList            JobKind = "list"
	KindWithdraw        JobKind = "withdraw"
	KindBucketGC        JobKind = "bucket-gc"
	KindRetire          JobKind = "retire"
	KindFetchProbe      JobKind = "fetch-probe"
)

// DiskProfile describes a measured ephemeral storage allocation for one builder mode and compute class.
type DiskProfile struct {
	Version        int     `json:"version"`
	RepositoryID   int64   `json:"repositoryId,omitempty"`
	EngineHash     string  `json:"engineHash,omitempty"`
	Mode           JobKind `json:"mode"`
	ComputeClass   string  `json:"computeClass"`
	RequiredBytes  int64   `json:"requiredBytes"`
	RequestBytes   int64   `json:"requestBytes"`
	LimitBytes     int64   `json:"limitBytes"`
	AvailableBytes int64   `json:"availableBytes"`
}

type diskProfileKey struct {
	repositoryID int64
	engineHash   string
	mode         JobKind
	computeClass string
}

// ParseDiskProfiles validates a JSON array of measured disk profiles before any profile can be
// used, and returns them in order. No two profiles share a repository, engine, mode and compute
// class.
func ParseDiskProfiles(raw string) ([]DiskProfile, error) {
	var entries []struct {
		DiskProfile
		RepositoryID json.RawMessage `json:"repositoryId"`
		EngineHash   json.RawMessage `json:"engineHash"`
	}
	strictErrors, err := strictjson.UnmarshalStrict([]byte(raw), &entries)
	if err != nil {
		return nil, fmt.Errorf("read CodeGraph disk profiles: %w", err)
	}
	if len(strictErrors) != 0 {
		return nil, fmt.Errorf("read CodeGraph disk profiles: %w", errors.Join(strictErrors...))
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("expected a nonempty array of CodeGraph disk profiles")
	}
	profiles := make([]DiskProfile, 0, len(entries))
	seen := make(map[diskProfileKey]bool, len(entries))
	for i, entry := range entries {
		profile := entry.DiskProfile
		if profile.Mode == KindList {
			if entry.RepositoryID != nil || entry.EngineHash != nil {
				return nil, fmt.Errorf("CodeGraph disk profile %d: list must omit repositoryId and engineHash", i+1)
			}
		} else if json.Unmarshal(entry.RepositoryID, &profile.RepositoryID) != nil || json.Unmarshal(entry.EngineHash, &profile.EngineHash) != nil {
			return nil, fmt.Errorf("CodeGraph disk profile %d: expected integer repositoryId and string engineHash", i+1)
		}
		if err := validateDiskProfile(profile); err != nil {
			return nil, fmt.Errorf("CodeGraph disk profile %d: %w", i+1, err)
		}
		key := diskProfileKey{profile.RepositoryID, profile.EngineHash, profile.Mode, profile.ComputeClass}
		if seen[key] {
			return nil, fmt.Errorf("CodeGraph disk profile %d: duplicate repository, engine, mode and compute class", i+1)
		}
		seen[key] = true
		profiles = append(profiles, profile)
	}
	return profiles, nil
}

func validateDiskProfile(profile DiskProfile) error {
	if profile.Version != 1 {
		return fmt.Errorf("expected version 1, got %d", profile.Version)
	}
	switch profile.Mode {
	case KindList:
	case KindUpdate, KindFull, KindInitializeIndex, KindWithdraw, KindBucketGC, KindRetire, KindFetchProbe:
		if profile.RepositoryID <= 0 || !EngineHashPattern.MatchString(profile.EngineHash) {
			return fmt.Errorf("%s needs a positive repositoryId and a lowercase 64-digit engineHash", profile.Mode)
		}
	default:
		return fmt.Errorf("unknown mode %q", profile.Mode)
	}
	if profile.ComputeClass == "" || len(validation.IsValidLabelValue(profile.ComputeClass)) != 0 {
		return fmt.Errorf("computeClass must be a nonempty Kubernetes label value")
	}
	if profile.RequiredBytes <= 0 || profile.RequestBytes < profile.RequiredBytes ||
		profile.LimitBytes < profile.RequestBytes || profile.AvailableBytes < profile.LimitBytes {
		return fmt.Errorf("expected 0 < requiredBytes <= requestBytes <= limitBytes <= availableBytes")
	}
	return nil
}

// ProbeWorker is one worker of DISPATCH_CODEGRAPH_PROBE_WORKERS: a worker name, its cluster and
// its pinned compute class.
type ProbeWorker struct {
	Worker       string `json:"worker"`
	Cluster      string `json:"cluster"`
	ComputeClass string `json:"computeClass"`
}

// ProbeWorkers reads value, a nonempty JSON array of probe workers, each named once and pinned to
// spotClass, into the workers by name. With a worker on another class it returns the workers and
// the refusal.
func ProbeWorkers(value, spotClass string) (map[string]ProbeWorker, error) {
	var workers []ProbeWorker
	if err := json.Unmarshal([]byte(value), &workers); err != nil {
		return nil, fmt.Errorf("read CodeGraph probe worker inventory: %w", err)
	}
	if len(workers) == 0 {
		return nil, fmt.Errorf("the CodeGraph probe worker inventory is empty")
	}
	inventory := make(map[string]ProbeWorker, len(workers))
	for _, worker := range workers {
		if worker.Worker == "" || worker.Cluster == "" || worker.ComputeClass == "" {
			return nil, fmt.Errorf("each CodeGraph probe worker requires a worker, cluster and compute class")
		}
		if _, exists := inventory[worker.Worker]; exists {
			return nil, fmt.Errorf("duplicate CodeGraph probe worker %q", worker.Worker)
		}
		inventory[worker.Worker] = worker
	}
	for _, worker := range inventory {
		if worker.ComputeClass != spotClass {
			return inventory, fmt.Errorf("probe worker %q must use the configured spot compute class %q", worker.Worker, spotClass)
		}
	}
	return inventory, nil
}

// BrokerURLRefusal is the rule that raw, the builder broker's URL, breaks, or nil: an absolute
// http(s) URL with no user, password, query or fragment.
func BrokerURLRefusal(raw string) error {
	_, err := settingurl.HTTP(BrokerURLSetting, "builder broker", raw)
	return err
}
