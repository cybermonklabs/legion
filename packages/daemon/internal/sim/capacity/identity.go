package capacity

import (
	"encoding/json"
	"fmt"
	"time"
)

// The event contract a capacity run's stream is written to, as its header names it: the contract
// artifact by its name and version, and the SHA-256 of its content.
const (
	ContractArtifactRef   = "event-contract-md@v19"
	ContractContentDigest = "f42a77e3c3616e34947c1e08fea414fe08a1f4494a9de7f8f542f28b702f1990"
)

// StreamSchemaVersion is the schema_version of a capacity run's stream, its header's and each of
// its events'.
const StreamSchemaVersion = 1

// RunInputs is event contract v19's canonical immutable input manifest of one capacity run's
// stream: every digest, revision, rule, setting, seed, scenario and time bound that changes the
// stream, the run's purpose, its API projection, the repository whose queue it plays, its runner
// pools, its fit split, its merger rules, its validation reference, its flake scenario and the
// contract the stream is written to, each under the name the stream's header gives it. The stream's
// run_identity is its digest (RunIdentity), so one set of inputs has one identity and the header
// holds each member as written here; no wall-clock time is a member. A member v19 makes explicit
// null where a purpose does not read it is a nil pointer: a capacity run reads no fit split, no
// held-out span, no other-day fit and no validation reference, and plays the record's own merger
// rules. Its fields are declared in the byte order of their JSON names, so one set of inputs has
// one spelling.
type RunInputs struct {
	APIProjection               string          `json:"api_projection"`
	ArrivalManifestDigest       string          `json:"arrival_manifest_digest"`
	ArrivalManifestRef          string          `json:"arrival_manifest_ref"`
	ArrivalMultiplicity         string          `json:"arrival_multiplicity"`
	BackgroundManifestDigest    *string         `json:"background_manifest_digest"`
	CancellationPolicyDigest    string          `json:"cancellation_policy_digest"`
	CohortEnd                   time.Time       `json:"cohort_end"`
	CohortFrom                  time.Time       `json:"cohort_from"`
	ConflictModelDigest         *string         `json:"conflict_model_digest"`
	ContractArtifactRef         string          `json:"contract_artifact_ref"`
	ContractContentDigest       string          `json:"contract_content_digest"`
	CopyConflictScenario        string          `json:"copy_conflict_scenario"`
	DurationModelDigest         *string         `json:"duration_model_digest"`
	EventSourceManifestDigest   string          `json:"event_source_manifest_digest"`
	FitWindowDigests            []string        `json:"fit_window_digests"`
	FlakeScenario               string          `json:"flake_scenario"`
	HeldoutFrom                 *time.Time      `json:"heldout_from"`
	HeldoutTo                   *time.Time      `json:"heldout_to"`
	MergerRules                 json.RawMessage `json:"merger_rules"`
	Mode                        string          `json:"mode"`
	OutcomeModelDigest          *string         `json:"outcome_model_digest"`
	Pools                       []StreamPool    `json:"pools"`
	RecordedWindowDigest        string          `json:"recorded_window_digest"`
	ReentryModelDigest          string          `json:"reentry_model_digest"`
	Repository                  string          `json:"repository"`
	RequestInputDigest          *string         `json:"request_input_digest"`
	RequiredCheckManifestDigest *string         `json:"required_check_manifest_digest"`
	ResourceLimitManifestDigest *string         `json:"resource_limit_manifest_digest"`
	RuleIDs                     RuleIDs         `json:"rule_ids"`
	RunPurpose                  string          `json:"run_purpose"`
	RunnerInputDigest           string          `json:"runner_input_digest"`
	RunnerPolicyDigest          string          `json:"runner_policy_digest"`
	SchemaVersion               int             `json:"schema_version"`
	Seed                        string          `json:"seed"`
	SelectionInputDigest        string          `json:"selection_input_digest"`
	SimulationEnd               time.Time       `json:"simulation_end"`
	SimulationFrom              time.Time       `json:"simulation_from"`
	SimulatorBinaryDigest       string          `json:"simulator_binary_digest"`
	SimulatorCommit             string          `json:"simulator_commit"`
	TimeUnit                    string          `json:"time_unit"`
	TracesWorkloadHead          *string         `json:"traces_workload_head"`
	ValidationRef               []string        `json:"validation_ref"`
	WorkflowInputDigest         string          `json:"workflow_input_digest"`
	WorkloadRevision            string          `json:"workload_revision"`
}

// RuleIDs is the rules a capacity run plays under: the admission rule, the merge rule and the
// priority rule, each by its registered identity.
type RuleIDs struct {
	Admission string `json:"admission"`
	Merge     string `json:"merge"`
	Priority  string `json:"priority"`
}

// StreamPool is one runner pool a capacity run declares, as its header names it: its identity,
// its capacity, the repositories whose jobs it runs, and the SHA-256 of the competing occupancy it
// includes, the canonical JSON of its runner policy's competing occupancy (DocumentDigest).
type StreamPool struct {
	Capacity                 int      `json:"capacity"`
	CompetingOccupancyDigest string   `json:"competing_occupancy_digest"`
	PoolID                   string   `json:"pool_id"`
	Repositories             []string `json:"repositories"`
}

// RunIdentity is a stream's run_identity: the lower-case hex SHA-256 of r's canonical JSON, the
// bytes WriteDocument would write of it (DocumentDigest), each time in UTC. Identical inputs give
// one identity, and inputs that differ in any member, a seed or a scenario among them, give two.
func RunIdentity(r RunInputs) (string, error) {
	for _, t := range []*time.Time{&r.CohortEnd, &r.CohortFrom, &r.SimulationEnd, &r.SimulationFrom} {
		*t = t.UTC()
	}
	for _, t := range []**time.Time{&r.HeldoutFrom, &r.HeldoutTo} {
		if *t != nil {
			*t = new((*t).UTC())
		}
	}
	digest, err := DocumentDigest(r)
	if err != nil {
		return "", fmt.Errorf("run identity: %w", err)
	}
	return digest, nil
}
