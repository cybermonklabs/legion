// Package codegraphbases reads and publishes the versioned CodeGraph base store.
package codegraphbases

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Engine identifies the release and settings for a chain of bases.
type Engine struct {
	Hash     string            `json:"hash"`
	Release  string            `json:"release"`
	Settings map[string]string `json:"settings"`
}

// Sources is the published repository list at a given revision.
type Sources struct {
	Revision int64    `json:"revision"`
	Sources  []Source `json:"sources"`
}

// Source identifies a repository and its default branch.
type Source struct {
	RepositoryID  int64  `json:"repositoryId"`
	Repo          string `json:"repo"`
	DefaultBranch string `json:"defaultBranch"`
}

// Index lists generations in publication order and records withdrawals and retirements.
type Index struct {
	Engine    Engine         `json:"engine"`
	Entries   []Entry        `json:"entries"`
	Withdrawn []string       `json:"withdrawn"`
	Retired   []RetiredEntry `json:"retired"`
}

// RetiredEntry keeps a generation's publication identity through index removal.
type RetiredEntry struct {
	Generation  string    `json:"generation"`
	RunSequence int64     `json:"runSequence"`
	Run         string    `json:"run,omitempty"`
	Commit      string    `json:"commit,omitempty"`
	LeftAt      time.Time `json:"leftAt"`
}

// Entry locates one sealed base and the object versions that contain it.
type Entry struct {
	RepositoryID int64     `json:"repositoryId"`
	Generation   string    `json:"generation"`
	Parent       *string   `json:"parent"`
	Commit       string    `json:"commit"`
	Tree         string    `json:"tree"`
	Created      time.Time `json:"created"`
	PublishedAt  time.Time `json:"publishedAt"`
	Run          string    `json:"run"`
	RunSequence  int64     `json:"runSequence"`
	Kind         string    `json:"kind"`
	Manifest     ObjectRef `json:"manifest"`
	Database     ObjectRef `json:"database"`
	Raw          Digest    `json:"raw"`
	Withdrawn    bool      `json:"withdrawn"`
}

// ObjectRef identifies and describes a particular version of a bucket object.
type ObjectRef struct {
	Object           string `json:"object"`
	ObjectGeneration int64  `json:"objectGeneration"`
	Size             int64  `json:"size"`
	SHA256           string `json:"sha256"`
}

// Digest describes both the length and SHA-256 of a byte stream.
type Digest struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest reads the identity and tracked file data from an engine-owned manifest.
type Manifest struct {
	Repo             string          `json:"repo"`
	RepositoryID     int64           `json:"repositoryId"`
	Generation       string          `json:"generation"`
	Parent           *string         `json:"parent"`
	Commit           string          `json:"commit"`
	Tree             string          `json:"tree"`
	Engine           json.RawMessage `json:"engine"`
	ResolutionInputs json.RawMessage `json:"resolutionInputs"`
	Files            []ManifestFile  `json:"files"`
}

// ManifestFile provides a path and optional Git blob ID for base selection.
type ManifestFile struct {
	Path string  `json:"path"`
	Blob *string `json:"blob"`
}

// RunResult records one pod's contribution to a builder attempt.
type RunResult struct {
	RepositoryID             int64                   `json:"repositoryId"`
	Job                      string                  `json:"job"`
	Attempt                  int                     `json:"attempt"`
	Cluster                  string                  `json:"cluster"`
	KubernetesServiceAccount string                  `json:"kubernetesServiceAccount"`
	GoogleAccount            string                  `json:"googleAccount"`
	PodUID                   string                  `json:"podUID"`
	Generation               string                  `json:"generation"`
	Parent                   *RunParent              `json:"parent"`
	Buckets                  map[string]BucketResult `json:"buckets"`
	Outcome                  string                  `json:"outcome,omitempty"`
	Phases                   []RunPhase              `json:"phases"`
	Bytes                    int64                   `json:"bytes"`
	Reason                   string                  `json:"reason"`
	TargetCommit             string                  `json:"targetCommit,omitempty"`
}

// ListRunResult records one pod's publication of a tenant-wide source list.
type ListRunResult struct {
	Run                      string                  `json:"run"`
	ListRevision             int64                   `json:"listRevision"`
	Job                      string                  `json:"job"`
	Attempt                  int                     `json:"attempt"`
	Cluster                  string                  `json:"cluster"`
	KubernetesServiceAccount string                  `json:"kubernetesServiceAccount"`
	GoogleAccount            string                  `json:"googleAccount"`
	PodUID                   string                  `json:"podUID"`
	Buckets                  map[string]BucketResult `json:"buckets"`
	Outcome                  string                  `json:"outcome,omitempty"`
	Phases                   []RunPhase              `json:"phases"`
	Bytes                    int64                   `json:"bytes"`
	Reason                   string                  `json:"reason"`
}

// UnmarshalJSON requires the list receipt's wire fields and rejects unknown members.
func (r *ListRunResult) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := decodeStoreRecord(data, &fields); err != nil {
		return err
	}
	for _, name := range []string{
		"run", "listRevision", "job", "attempt", "cluster", "kubernetesServiceAccount",
		"googleAccount", "podUID", "buckets", "phases", "bytes", "reason",
	} {
		if fields[name] == nil || bytes.Equal(fields[name], []byte("null")) {
			return fmt.Errorf("list pod receipt requires %q", name)
		}
	}
	if bytes.Equal(fields["outcome"], []byte("null")) {
		return fmt.Errorf("list pod receipt outcome must be a string")
	}

	type wire ListRunResult
	var decoded struct {
		wire
		Buckets map[string]struct {
			Result *string `json:"result"`
		} `json:"buckets"`
		Phases []struct {
			Step  *string    `json:"step"`
			Start *time.Time `json:"start"`
			End   *time.Time `json:"end"`
		} `json:"phases"`
	}
	if err := jsonv2.Unmarshal(data, &decoded, jsonv2.RejectUnknownMembers(true)); err != nil {
		return err
	}
	result := ListRunResult(decoded.wire)
	result.Buckets = make(map[string]BucketResult, len(decoded.Buckets))
	for region, bucket := range decoded.Buckets {
		if bucket.Result == nil {
			return fmt.Errorf("list pod receipt bucket %q requires result", region)
		}
		result.Buckets[region] = BucketResult{Result: *bucket.Result}
	}
	result.Phases = make([]RunPhase, 0, len(decoded.Phases))
	for i, phase := range decoded.Phases {
		if phase.Step == nil || phase.Start == nil || phase.End == nil {
			return fmt.Errorf("list pod receipt phase %d requires step, start and end", i)
		}
		result.Phases = append(result.Phases, RunPhase{Step: *phase.Step, Start: *phase.Start, End: *phase.End})
	}
	*r = result
	return nil
}

// RunParent identifies the generation and bucket used to update a base.
type RunParent struct {
	Generation string `json:"generation"`
	Bucket     string `json:"bucket"`
}

// BucketResult records the publication result and any generation written in a bucket.
type BucketResult struct {
	Result string `json:"result"`
	Entry  string `json:"entry,omitempty"`
}

// RunPhase records when a builder step started and ended.
type RunPhase struct {
	Step  string    `json:"step"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// SourcesObjectName is the bucket object for the repository list.
const SourcesObjectName = "v1/sources.json"

var (
	hashPattern       = regexp.MustCompile(`^[a-f0-9]{64}$`)
	generationPattern = regexp.MustCompile(`^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)
	repoPattern       = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]*/[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$`)
	jobPattern        = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
	bucketPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
)

// ValidEngineHash reports whether s is a lowercase SHA-256 digest.
func ValidEngineHash(s string) bool { return hashPattern.MatchString(s) }

// ValidGeneration reports whether s is a lowercase UUID in the engine's store format.
func ValidGeneration(s string) bool { return generationPattern.MatchString(s) }

// ValidRepo reports whether s is a normalized repository origin.
func ValidRepo(s string) bool {
	return ValidateRepo(s) == nil
}

func isEngineStoreEntryHost(host string) bool {
	return slices.Contains([]string{"marks-read", "marks-read.lock", "rebuild.lock", "build.lock"}, host)
}

// ValidateRepo checks a normalized origin before it can identify a repository in the store.
func ValidateRepo(s string) error {
	host, _, _ := strings.Cut(s, "/")
	host = strings.ToLower(host)
	if ValidEngineHash(host) || isEngineStoreEntryHost(host) || slices.Contains([]string{
		"list", "grant-probe", "gc.lock", "shared.json", "sources.lock", pendingDeletions, engineLocksDirectory,
	}, host) {
		return fmt.Errorf("reserved repository host %q", host)
	}
	if !repoPattern.MatchString(s) || strings.Contains(s+"/", "/./") || strings.Contains(s+"/", "/../") {
		return fmt.Errorf("invalid normalized repository %q", s)
	}
	return nil
}

// repositoryMatchKey compares normalized origins without changing their store paths.
func repositoryMatchKey(repo string) string {
	host, name, _ := strings.Cut(repo, "/")
	if strings.EqualFold(host, "github.com") || strings.EqualFold(host, "ssh.github.com") {
		return "github.com/" + strings.ToLower(name)
	}
	return repo
}

func validRepositoryID(id int64) bool {
	return id > 0 && id <= 1<<53-1
}

// EntryWithdrawn reports withdrawal by either mark because buckets can list different entries.
func EntryWithdrawn(index Index, entry Entry) bool {
	return entry.Withdrawn || slices.Contains(index.Withdrawn, entry.Generation)
}

// IndexObjectName returns the v1 index name for a validated repository and engine.
func IndexObjectName(repo string, repositoryID int64, engineHash string) (string, error) {
	prefix, err := engineObjectPrefix(repo, repositoryID, engineHash)
	if err != nil {
		return "", err
	}
	return prefix + "index.json", nil
}

// GenerationsPrefix returns the v1 object prefix for all generations of a chain.
func GenerationsPrefix(repo string, repositoryID int64, engineHash string) (string, error) {
	prefix, err := engineObjectPrefix(repo, repositoryID, engineHash)
	if err != nil {
		return "", err
	}
	return prefix + "generations/", nil
}

// GenerationPrefix returns the v1 object prefix for a generation, including the final slash.
func GenerationPrefix(repo string, repositoryID int64, engineHash, generation string) (string, error) {
	prefix, err := GenerationsPrefix(repo, repositoryID, engineHash)
	if err != nil {
		return "", err
	}
	if !ValidGeneration(generation) {
		return "", fmt.Errorf("invalid base generation %q", generation)
	}
	return prefix + generation + "/", nil
}

// RepositoryObjectPrefix returns the versioned prefix for a verified repository.
func RepositoryObjectPrefix(area, repo string, repositoryID int64) (string, error) {
	if err := ValidateRepo(repo); err != nil {
		return "", fmt.Errorf("invalid repository identity %q/%d: %w", repo, repositoryID, err)
	}
	if !validRepositoryID(repositoryID) {
		return "", fmt.Errorf("invalid repository identity %q/%d", repo, repositoryID)
	}
	switch area {
	case "":
	case "runs", "harness":
		area += "/"
	default:
		return "", fmt.Errorf("invalid repository object area %q", area)
	}
	return area + "v1/" + repo + "/repositories/" + strconv.FormatInt(repositoryID, 10) + "/", nil
}

func engineObjectPrefix(repo string, repositoryID int64, engineHash string) (string, error) {
	prefix, err := RepositoryObjectPrefix("", repo, repositoryID)
	if err != nil {
		return "", err
	}
	if !ValidEngineHash(engineHash) {
		return "", fmt.Errorf("invalid engine hash %q", engineHash)
	}
	return prefix + "engines/" + engineHash + "/", nil
}

// RunResultObjectName returns the terminal receipt key for one pod.
func RunResultObjectName(repo string, repositoryID int64, engineHash, job, podUID string) (string, error) {
	return podObjectName(repo, repositoryID, engineHash, job, podUID, ".json")
}

// ListRunResultsPrefix returns the receipt prefix for a tenant-wide list Job.
func ListRunResultsPrefix(run, job string) (string, error) {
	if !ValidGeneration(run) {
		return "", fmt.Errorf("invalid list run UUID %q", run)
	}
	if !jobPattern.MatchString(job) {
		return "", fmt.Errorf("invalid Job name %q", job)
	}
	return "runs/v1/list/" + run + "/" + job + "/", nil
}

// ListRunResultObjectName returns the tenant-wide list receipt key for one pod.
func ListRunResultObjectName(run, job, podUID string) (string, error) {
	return listPodObjectName(run, job, podUID, ".json")
}

// ListPhaseReceiptObjectName returns the numbered list phase receipt key for one pod.
func ListPhaseReceiptObjectName(run, job, podUID string, sequence int) (string, error) {
	if sequence <= 0 {
		return "", fmt.Errorf("invalid phase sequence %d", sequence)
	}
	return listPodObjectName(run, job, podUID, ".phase-"+strconv.Itoa(sequence)+".json")
}

func listPodObjectName(run, job, podUID, suffix string) (string, error) {
	prefix, err := ListRunResultsPrefix(run, job)
	if err != nil {
		return "", err
	}
	if !ValidGeneration(podUID) {
		return "", fmt.Errorf("invalid pod UID %q", podUID)
	}
	return prefix + podUID + suffix, nil
}

// ParseTraceObjectName returns the compressed parse trace key for one pod.
func ParseTraceObjectName(repo string, repositoryID int64, engineHash, job, podUID string) (string, error) {
	return podObjectName(repo, repositoryID, engineHash, job, podUID, ".parse-trace.zst")
}

// PhaseReceiptObjectName returns the numbered phase receipt key for one pod.
func PhaseReceiptObjectName(repo string, repositoryID int64, engineHash, job, podUID string, sequence int) (string, error) {
	if sequence <= 0 {
		return "", fmt.Errorf("invalid phase sequence %d", sequence)
	}
	return podObjectName(repo, repositoryID, engineHash, job, podUID, ".phase-"+strconv.Itoa(sequence)+".json")
}

// MeasurementsObjectName returns the acceptance measurements key for one generation.
func MeasurementsObjectName(repo string, repositoryID int64, engineHash, job, generation string) (string, error) {
	prefix, err := runJobPrefix(repo, repositoryID, engineHash, job)
	if err != nil {
		return "", err
	}
	if !ValidGeneration(generation) {
		return "", fmt.Errorf("invalid base generation %q", generation)
	}
	return prefix + "." + generation + ".measurements.json", nil
}

func podObjectName(repo string, repositoryID int64, engineHash, job, podUID, suffix string) (string, error) {
	prefix, err := runJobPrefix(repo, repositoryID, engineHash, job)
	if err != nil {
		return "", err
	}
	if !ValidGeneration(podUID) {
		return "", fmt.Errorf("invalid pod UID %q", podUID)
	}
	return prefix + "/" + podUID + suffix, nil
}

func runJobPrefix(repo string, repositoryID int64, engineHash, job string) (string, error) {
	prefix, err := RepositoryObjectPrefix("runs", repo, repositoryID)
	if err != nil {
		return "", err
	}
	if !ValidEngineHash(engineHash) {
		return "", fmt.Errorf("invalid run engine hash %q", engineHash)
	}
	if !jobPattern.MatchString(job) {
		return "", fmt.Errorf("invalid Job name %q", job)
	}
	return prefix + engineHash + "/" + job, nil
}

// ManifestEngineHash hashes compact engine JSON while preserving the engine's property order.
func ManifestEngineHash(engine json.RawMessage) (string, error) {
	var compact bytes.Buffer
	if err := json.Compact(&compact, engine); err != nil {
		return "", fmt.Errorf("compact manifest engine: %w", err)
	}
	if compact.Bytes()[0] != '{' {
		return "", fmt.Errorf("manifest engine must be a JSON object")
	}
	sum := sha256.Sum256(compact.Bytes())
	return hex.EncodeToString(sum[:]), nil
}

func matchManifest(manifest Manifest, repo, engineHash string, entry Entry) error {
	if manifest.Repo != repo || !validRepositoryID(manifest.RepositoryID) || manifest.RepositoryID != entry.RepositoryID ||
		manifest.Generation != entry.Generation || manifest.Commit != entry.Commit || manifest.Tree != entry.Tree {
		return fmt.Errorf("manifest identity does not match index entry for %s/%s", repo, entry.Generation)
	}
	if (manifest.Parent == nil) != (entry.Parent == nil) || (manifest.Parent != nil && *manifest.Parent != *entry.Parent) {
		return fmt.Errorf("manifest parent does not match index entry for %s/%s", repo, entry.Generation)
	}
	hash, err := ManifestEngineHash(manifest.Engine)
	if err != nil {
		return err
	}
	if hash != engineHash {
		return fmt.Errorf("manifest engine hash is %s, expected %s", hash, engineHash)
	}
	return nil
}
