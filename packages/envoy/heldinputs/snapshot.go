package heldinputs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
)

// ObjectVersion binds values to a Kubernetes object's identity and observed revision.
type ObjectVersion struct {
	Namespace       string `json:"namespace"`
	Name            string `json:"name"`
	UID             string `json:"uid"`
	ResourceVersion string `json:"resourceVersion"`
	Digest          string `json:"digest"`
}

// JobIdentity is obtained by checking the named Job and its controller-owned pod.
type JobIdentity struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
	PodUID    string `json:"podUID"`
	Image     string `json:"image"`
}

// BuildIdentity is supplied by the running binary, never by a deployment report.
type BuildIdentity struct {
	Release string `json:"release"`
	Commit  string `json:"commit"`
}

// SnapshotSpec contains original nonsecret inputs before the first held mutation.
type SnapshotSpec struct {
	Operation         Operation         `json:"operation"`
	Args              []string          `json:"args"`
	Source            ObjectVersion     `json:"source"`
	Claim             ObjectVersion     `json:"claim"`
	Report            map[string]string `json:"report"`
	ClaimData         map[string]string `json:"claimData"`
	Template          map[string]string `json:"template"`
	Job               JobIdentity       `json:"job"`
	Build             BuildIdentity     `json:"build"`
	Hold              string            `json:"hold"`
	PrepareGeneration uint64            `json:"prepareGeneration"`
}

type snapshotWire struct {
	SchemaVersion int          `json:"schemaVersion"`
	Original      SnapshotSpec `json:"original"`
	Digest        string       `json:"digest"`
}

// Snapshot has no exported mutable inputs; its JSON is suitable for the existing journal header.
type Snapshot struct {
	original SnapshotSpec
	digest   string
}

// DataDigest identifies one complete data map without replacing the retained values.
func DataDigest(data map[string]string) string {
	encoded, _ := json.Marshal(data)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// ValidateOriginal refuses invalid original inputs before their version is claimed.
func (spec SnapshotSpec) ValidateOriginal() error {
	report, err := ParseReport(spec.Report)
	if err != nil {
		return err
	}
	if _, err := report.Project(spec.Operation); err != nil {
		return err
	}
	if !operationMatchesArgs(spec.Operation, spec.Args) {
		return errors.New("snapshot operation and arguments differ")
	}
	if spec.Operation == StreamsUpdateLanes && spec.Report["lanes"] != spec.Args[3] {
		return errors.New("snapshot lane operand differs from deployment report")
	}
	if !validObjectVersion(spec.Source) || !validObjectVersion(spec.Claim) || spec.Source.Digest != DataDigest(spec.Report) || spec.Claim.Digest != DataDigest(spec.ClaimData) {
		return errors.New("snapshot source identity or digest is invalid")
	}
	if spec.Source.Namespace != spec.Claim.Namespace || spec.Source.Name != "envoy-deploy-report" || spec.Claim.Name != "envoy-topology-report" {
		return errors.New("snapshot source objects do not match the maintenance contract")
	}
	if !validJob(spec.Job) || !validRelease(spec.Build.Release) || !validCommit(spec.Build.Commit) {
		return errors.New("snapshot runtime identity is invalid")
	}
	if err := ValidateTemplate(spec.Template, spec.Operation); err != nil {
		return err
	}
	if spec.Template["ENVOY_HUB_NAMESPACE"] != spec.Source.Namespace || spec.Template["ENVOY_TOPOLOGY_REPORT"] != spec.Claim.Namespace+"/"+spec.Claim.Name || spec.Template["ENVOY_MAINTENANCE_RELEASE"] != spec.Build.Release {
		return errors.New("snapshot template does not match its sources or binary release")
	}
	return nil
}

// NewSnapshot validates and detaches the original inputs after broker prepare.
func NewSnapshot(spec SnapshotSpec) (*Snapshot, error) {
	if err := spec.ValidateOriginal(); err != nil {
		return nil, err
	}
	if spec.Hold == "" || spec.PrepareGeneration == 0 {
		return nil, errors.New("snapshot prepare fence is invalid")
	}
	spec.Args = slices.Clone(spec.Args)
	spec.Report = maps.Clone(spec.Report)
	spec.ClaimData = maps.Clone(spec.ClaimData)
	spec.Template = maps.Clone(spec.Template)
	encoded, err := json.Marshal(spec)
	if err != nil {
		return nil, errors.New("cannot encode original inputs")
	}
	sum := sha256.Sum256(encoded)
	return &Snapshot{original: spec, digest: hex.EncodeToString(sum[:])}, nil
}

// ParseSnapshot refuses a changed payload, unsupported schema or incomplete original inputs.
func ParseSnapshot(data []byte) (*Snapshot, error) {
	var wire snapshotWire
	if err := strictJSON(data, &wire); err != nil {
		return nil, err
	}
	if wire.SchemaVersion != 1 {
		return nil, errors.New("unsupported input snapshot schema")
	}
	snapshot, err := NewSnapshot(wire.Original)
	if err != nil {
		return nil, err
	}
	if !validDigest(wire.Digest) || snapshot.digest != wire.Digest {
		return nil, errors.New("original input snapshot digest changed")
	}
	return snapshot, nil
}

// MarshalJSON emits the versioned complete original snapshot.
func (s Snapshot) MarshalJSON() ([]byte, error) {
	return json.Marshal(snapshotWire{SchemaVersion: 1, Original: s.original, Digest: s.digest})
}

// UnmarshalJSON uses the same strict parser as an explicit journal read.
func (s *Snapshot) UnmarshalJSON(data []byte) error {
	parsed, err := ParseSnapshot(data)
	if err != nil {
		return err
	}
	*s = *parsed
	return nil
}

// ReportValue returns original declared deploy input text and its original presence.
func (s *Snapshot) ReportValue(name string) (string, bool) {
	if s == nil {
		return "", false
	}
	for _, declaration := range declarations {
		if declaration.Name == name {
			value, present := s.original.Report[name]
			return value, present
		}
	}
	return "", false
}

// CommandValue returns a recorded effective value from the commands' report, without a fallback.
func (s *Snapshot) CommandValue(name string) (string, bool) {
	if s == nil {
		return "", false
	}
	value, present := s.original.ClaimData[name]
	return value, present
}

// SameOriginal rejects any later journal header that replaces an original input or provenance.
func (s *Snapshot) SameOriginal(other *Snapshot) error {
	if s == nil || other == nil || s.digest == "" || s.digest != other.digest {
		return errors.New("original maintenance inputs changed")
	}
	return nil
}

// CheckFence binds the first journal insertion to its prepared hold generation.
func (s *Snapshot) CheckFence(hold string, prepareGeneration uint64) error {
	if s == nil || s.original.Hold != hold || s.original.PrepareGeneration != prepareGeneration {
		return errors.New("original input prepare fence does not match")
	}
	return nil
}

// CheckOperation refuses a supplied operation identity that differs from the first journal.
func (s *Snapshot) CheckOperation(op Operation, args []string) error {
	if s == nil || s.original.Operation != op || !slices.Equal(s.original.Args, args) {
		return errors.New("operation differs from original maintenance inputs")
	}
	return nil
}

// ResumeIdentity distinguishes a replacement of the same Job from explicit compatible recovery.
type ResumeIdentity struct {
	Operation        Operation
	Args             []string
	Job              JobIdentity
	Build            BuildIdentity
	ExplicitRecovery bool
}

// ResumedInputs uses original endpoints and references, with the current committed verification anchor.
type ResumedInputs struct {
	Operation Operation
	Args      []string
	Report    *Report
	Template  map[string]string
}

// Resume reads no deployment record and never takes trusted verification keys from the journal.
func (s *Snapshot) Resume(current map[string]string, identity ResumeIdentity) (ResumedInputs, error) {
	if s == nil || !validRelease(identity.Build.Release) || !validCommit(identity.Build.Commit) {
		return ResumedInputs{}, errors.New("missing original inputs or runtime build identity")
	}
	if current["ENVOY_HOLD_VERIFY_KEYS"] == "" {
		return ResumedInputs{}, errors.New("missing committed template verification keys")
	}
	if identity.ExplicitRecovery {
		if identity.Operation != HoldRecover {
			return ResumedInputs{}, errors.New("explicit recovery must use hold recover")
		}
		old, _ := releaseParts(s.original.Build.Release)
		now, _ := releaseParts(identity.Build.Release)
		if slices.Compare(now, old) < 0 {
			return ResumedInputs{}, errors.New("recovery build is older than the original build")
		}
	} else {
		if err := s.CheckOperation(identity.Operation, identity.Args); err != nil {
			return ResumedInputs{}, err
		}
		original := s.original.Job
		if identity.Job.Namespace != original.Namespace || identity.Job.Name != original.Name || identity.Job.UID != original.UID || identity.Job.Image != original.Image || identity.Build != s.original.Build {
			return ResumedInputs{}, errors.New("replacement Job or binary differs from original inputs")
		}
	}
	report, err := ParseReport(s.original.Report)
	if err != nil {
		return ResumedInputs{}, err
	}
	template := maps.Clone(s.original.Template)
	template["ENVOY_HOLD_VERIFY_KEYS"] = current["ENVOY_HOLD_VERIFY_KEYS"]
	return ResumedInputs{Operation: s.original.Operation, Args: slices.Clone(s.original.Args), Report: report, Template: template}, nil
}

func validObjectVersion(v ObjectVersion) bool {
	return validName(v.Namespace) && validDNS(v.Name) && v.UID != "" && v.ResourceVersion != "" && validDigest(v.Digest)
}

func validJob(job JobIdentity) bool {
	_, digest, ok := strings.Cut(job.Image, "@sha256:")
	return validName(job.Namespace) && validDNS(job.Name) && strings.HasPrefix(job.Name, "envoy-maintenance-") && job.UID != "" && job.PodUID != "" && ok && validDigest(digest)
}

func operationMatchesArgs(op Operation, args []string) bool {
	if op == StreamsUpdateLanes {
		return len(args) == 4 && slices.Equal(args[:3], []string{"streams", "update", "--lanes"}) && args[3] != "" && validLanes(args[3])
	}
	if op == StreamsUpdate {
		return slices.Equal(args, []string{"streams", "update"}) || (len(args) == 4 && slices.Equal(args[:3], []string{"streams", "update", "--retention-row"}) && args[3] != "")
	}
	if op == HoldBootstrap {
		return slices.Equal(args, []string{"hold", "restore", "--bootstrap"})
	}
	return len(args) >= 2 && string(op) == strings.Join(args[:2], " ")
}
