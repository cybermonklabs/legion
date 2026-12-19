package record

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

type jsonLeafStep struct {
	key   string
	index int
	array bool
}

type jsonStringLeaf struct {
	steps []jsonLeafStep
}

func collectStringLeaves(value any, steps []jsonLeafStep, into *[]jsonStringLeaf) {
	switch value := value.(type) {
	case map[string]any:
		for key, item := range value {
			collectStringLeaves(item, append(steps, jsonLeafStep{key: key}), into)
		}
	case []any:
		for index, item := range value {
			collectStringLeaves(item, append(steps, jsonLeafStep{index: index, array: true}), into)
		}
	case string:
		*into = append(*into, jsonStringLeaf{steps: slices.Clone(steps)})
	}
}

// leafKeys is kind's key of leaf, followed by each key with one object member replaced by `*`, so
// a check of every value of a map is named once (`task_branch:$.heads.*`).
func leafKeys(kind OutboxKind, leaf jsonStringLeaf) []string {
	path := func(wild int) string {
		var built strings.Builder
		built.WriteString("$")
		for i, step := range leaf.steps {
			switch {
			case step.array:
				built.WriteString("[*]")
			case i == wild:
				built.WriteString(".*")
			default:
				built.WriteString("." + step.key)
			}
		}
		return string(kind) + ":" + built.String()
	}
	keys := []string{path(-1)}
	for i, step := range leaf.steps {
		if !step.array {
			keys = append(keys, path(i))
		}
	}
	return keys
}

func replaceStringLeaf(t *testing.T, raw []byte, leaf jsonStringLeaf, replacement string) json.RawMessage {
	t.Helper()
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	cursor := root
	for i, step := range leaf.steps {
		last := i == len(leaf.steps)-1
		if step.array {
			items := cursor.([]any)
			if last {
				items[step.index] = replacement
			} else {
				cursor = items[step.index]
			}
		} else {
			object := cursor.(map[string]any)
			if last {
				object[step.key] = replacement
			} else {
				cursor = object[step.key]
			}
		}
	}
	result, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func enumeratedSamples(t *testing.T, at time.Time) map[OutboxKind][]OutboxRow {
	t.Helper()
	payloads := OnePayloadOfEachKind("LEGION-208", at)
	samples := make(map[OutboxKind][]OutboxRow, len(payloads))
	add := func(payload OutboxPayload) {
		kind := payload.OutboxKind()
		row, err := NewOutboxRow(exampleRowIssue(kind), payload, at)
		if err != nil {
			t.Fatalf("%s enumeration fixture: %v", kind, err)
		}
		samples[kind] = append(samples[kind], row)
	}
	for _, payload := range predicateSamples(at) {
		add(payload)
	}
	add(SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Task: "inspect checks", WakeKind: pods.WakeChecks})
	step := payloads[OutboxKindStepRecord].(StepRecord)
	result := steprecord.ResultPassed
	step.Result = &result
	add(step)
	add(MergeRead{Issue: "LEGION-208", Generation: 3, Requester: claim.RoleController, Request: "set_status todo",
		Progress: MergeReadProgress{Stage: MergeReadStageCandidates, State: MergeReadStateUnread,
			Bases:      []MergeReadBase{{Repo: "acme/widgets", SHA: "c0de", Source: MergeReadSourceResults}},
			Candidates: []MergeReadCandidate{{Repo: "acme/widgets", Number: 41, Source: MergeReadSourceLink}}}})
	return samples
}

func TestEveryEnumeratedPayloadValueTheBuildDoesNotKnowLeavesTheRowUnread(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	samples := enumeratedSamples(t, at)
	const unknown = "probe-unknown-word"
	minimum := map[OutboxKind][]string{
		OutboxKindDispatchStatus:     {"$.kind"},
		OutboxKindNotice:             {"$.kind"},
		OutboxKindControllerNotice:   {"$.kind", "$.decision", "$.pause.by.kind"},
		OutboxKindSupervise:          {"$.op", "$.wakeKind"},
		OutboxKindMergeForward:       {"$.step", "$.why"},
		OutboxKindStepRecord:         {"$.result"},
		OutboxKindPendingBasisSeed:   {"$.step"},
		OutboxKindGatedStepsPublish:  {"$.steps[*]"},
		OutboxKindDesignGatesPublish: {"$.gates[*].step"},
		OutboxKindMergeRead:          {"$.requester", "$.progress.stage", "$.progress.state", "$.progress.bases[*].source", "$.progress.candidates[*].source"},
		OutboxKindStateChange:        {"$.changes[*].field"},
	}
	entries := map[string]enumeratedField{}
	for _, entry := range enumeratedFields {
		key := string(entry.Kind) + ":" + entry.Path
		if _, exists := entries[key]; exists {
			t.Errorf("duplicate enumerated field %s", key)
		}
		if slices.Contains(entry.Values, unknown) {
			t.Errorf("enumeration %s contains test sentinel", key)
		}
		entries[key] = entry
	}
	for kind, paths := range minimum {
		for _, path := range paths {
			if _, ok := entries[string(kind)+":"+path]; !ok {
				t.Errorf("missing enumerated field %s:%s", kind, path)
			}
		}
	}
	if len(entries) == 0 {
		t.Fatal("no enumerated fields")
	}
	seen := map[string]int{}
	leavesChecked := 0
	inTx(t, st, func(tx pgx.Tx) {
		for kind, rows := range samples {
			for _, row := range rows {
				var value any
				if err := json.Unmarshal(row.Payload, &value); err != nil {
					t.Fatal(err)
				}
				var leaves []jsonStringLeaf
				collectStringLeaves(value, nil, &leaves)
				for _, leaf := range leaves {
					candidate := row
					candidate.Payload = replaceStringLeaf(t, row.Payload, leaf, unknown)
					_, unreadable := DecodeOutboxPayload(candidate)
					if unreadable == nil || unreadable.Why != UnreadableValue {
						continue
					}
					leavesChecked++
					keys := leafKeys(kind, leaf)
					key := keys[0]
					if _, enumerated := entries[key]; enumerated {
						seen[key]++
						if sqlReadable(t, tx, candidate) {
							t.Errorf("%s admits unknown enumerated value: %s", key, candidate.Payload)
						}
					} else if !slices.ContainsFunc(keys, func(key string) bool { return slices.Contains(sqlCannotCheck, key) }) {
						t.Errorf("%s rejects the sentinel but is neither enumerated nor named as a SQL-inexpressible check", key)
					}
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(row.Payload, &fields); err != nil {
					t.Fatal(err)
				}
				names := make([]string, 0, len(fields))
				for key := range fields {
					names = append(names, key)
				}
				slices.Sort(names)
				for _, key := range names {
					original := fields[key]
					delete(fields, key)
					encoded, err := json.Marshal(fields)
					if err != nil {
						t.Fatal(err)
					}
					candidate := row
					candidate.Payload = encoded
					if _, unreadable := DecodeOutboxPayload(candidate); unreadable != nil {
						accounted := slices.Contains(sqlCannotCheck, string(kind)+":$."+key)
						for scope, keys := range requiredKeys {
							if scope.Kind != kind || !slices.Contains(keys, key) {
								continue
							}
							if scope.Discriminator != "" {
								var value string
								encodedValue := fields[scope.Discriminator]
								if scope.Discriminator == key {
									encodedValue = original
								}
								if err := json.Unmarshal(encodedValue, &value); err != nil || value != scope.Value {
									continue
								}
							}
							accounted = true
						}
						if !accounted {
							t.Errorf("%s:$.%s is rejected when absent but is neither required for this branch nor listed as a conditional check", kind, key)
						}
					}
					fields[key] = original
				}
			}
		}
	})
	for key := range entries {
		if seen[key] == 0 {
			t.Errorf("enumerated field %s has no exercised rejecting fixture", key)
		}
	}
	if leavesChecked == 0 {
		t.Fatal("no rejecting string leaves were exercised")
	}
	t.Run("required-key-inventory", TestRequiredKeysAreWitnessedWithinTheirDiscriminatorBranch)
	t.Logf("exercised %d rejecting string leaves and %d enumerated field paths", leavesChecked, len(seen))
}
