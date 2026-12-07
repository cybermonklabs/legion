package capacity

import (
	"fmt"
	"time"
)

// RunInputs is what `legion-sim capacity run` reads that changes one stream: the SHA-256 of each
// input file, the mode, the arrival multiplicity, the workload revision, the seed and the copy
// conflict scenario, the rules the run plays under, and its spans. It is the run's part of event
// contract v19's canonical immutable input manifest, and the stream's run_identity is its digest
// (RunIdentity); the header's other members join this struct, so a stream has one identity. A
// digest is null where the run read no such input: a run given no request inputs reads no request
// input, background manifest or limit manifest. Its fields are declared in the byte order of their
// JSON names, so one set of inputs has one spelling.
type RunInputs struct {
	AdmissionRule               string    `json:"admission_rule"`
	ArrivalManifestDigest       string    `json:"arrival_manifest_digest"`
	ArrivalMultiplicity         string    `json:"arrival_multiplicity"`
	BackgroundManifestDigest    *string   `json:"background_manifest_digest"`
	CancellationPolicyDigest    string    `json:"cancellation_policy_digest"`
	CapacityInputDigest         string    `json:"capacity_input_digest"`
	CohortEnd                   time.Time `json:"cohort_end"`
	CohortFrom                  time.Time `json:"cohort_from"`
	EventSourceManifestDigest   string    `json:"event_source_manifest_digest"`
	MergeRule                   string    `json:"merge_rule"`
	Mode                        string    `json:"mode"`
	PriorityRule                string    `json:"priority_rule"`
	RecordedWindowDigest        string    `json:"recorded_window_digest"`
	RequestInputDigest          *string   `json:"request_input_digest"`
	ResourceLimitManifestDigest *string   `json:"resource_limit_manifest_digest"`
	RunPurpose                  string    `json:"run_purpose"`
	RunnerPolicyDigest          string    `json:"runner_policy_digest"`
	Scenario                    string    `json:"scenario"`
	Seed                        string    `json:"seed"`
	SelectionInputDigest        string    `json:"selection_input_digest"`
	SimulationEnd               time.Time `json:"simulation_end"`
	SimulationFrom              time.Time `json:"simulation_from"`
	WorkloadRevision            string    `json:"workload_revision"`
}

// RunIdentity is a stream's run_identity: the lower-case hex SHA-256 of r's canonical JSON, the
// bytes WriteDocument would write of it (DocumentDigest), each time in UTC. Identical inputs give
// one identity, and inputs that differ in any member, a seed or a scenario among them, give two.
func RunIdentity(r RunInputs) (string, error) {
	for _, t := range []*time.Time{&r.CohortEnd, &r.CohortFrom, &r.SimulationEnd, &r.SimulationFrom} {
		*t = t.UTC()
	}
	digest, err := DocumentDigest(r)
	if err != nil {
		return "", fmt.Errorf("run identity: %w", err)
	}
	return digest, nil
}
