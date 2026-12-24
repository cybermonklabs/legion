package engineevent

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"testing"
)

func TestEngineContractRoundTrip(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"requests", "records", "answers"} {
		t.Run(file, func(t *testing.T) {
			raw, err := os.ReadFile("../../contracts/fixtures/engine-requests/" + file + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var fixtures map[string][]json.RawMessage
			if err := json.Unmarshal(raw, &fixtures); err != nil {
				t.Fatal(err)
			}
			if len(fixtures) == 0 {
				t.Fatal("no contract fixtures")
			}
			for name, rows := range fixtures {
				t.Run(name, func(t *testing.T) {
					if len(rows) == 0 {
						t.Fatal("empty fixture set")
					}
					for i, wire := range rows {
						t.Run(strconv.Itoa(i), func(t *testing.T) {
							value := newEngineContractFixture(name)
							if value == nil {
								t.Fatalf("no Go type for %s", name)
							}
							decoder := json.NewDecoder(bytes.NewReader(wire))
							decoder.DisallowUnknownFields()
							if err := decoder.Decode(value); err != nil {
								t.Fatal(err)
							}
							got, err := json.Marshal(value)
							if err != nil {
								t.Fatal(err)
							}
							if !reflect.DeepEqual(engineFixtureJSON(t, got), engineFixtureJSON(t, wire)) {
								t.Fatalf("round trip changed the contract:\n got %s\nwant %s", got, wire)
							}
						})
					}
				})
			}
		})
	}
}

func TestWorkDecisionRequestValidatorCheckoutCommit(t *testing.T) {
	t.Parallel()
	validate, err := RequestValidator(reflect.TypeFor[EngineWorkDecisionRequest]())
	if err != nil {
		t.Fatal(err)
	}
	if validate == nil {
		t.Fatal("no validator for EngineWorkDecisionRequest")
	}
	const pinned = `"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	for _, row := range []struct {
		role, form, commit string
		valid              bool
	}{
		{"reviewer", "null", "null", false},
		{"reviewer", "absent", "", false},
		{"reviewer", "pinned", pinned, true},
		{"tester", "null", "null", false},
		{"tester", "absent", "", false},
		{"tester", "pinned", pinned, true},
		{"implementer", "null", "null", true},
		{"implementer", "absent", "", false},
	} {
		t.Run(row.role+"/"+row.form, func(t *testing.T) {
			checkout := map[string]any{
				"repo": "example/project", "ref": "main", "base": nil, "copy_key": nil, "pod_key": nil,
			}
			if row.commit != "" {
				checkout["commit"] = json.RawMessage(row.commit)
			}
			wire, err := json.Marshal(map[string]any{
				"request_id": "10000000-0000-4000-8000-000000000001",
				"run_epoch":  1, "mode_epoch": 1, "expected_revision": 1,
				"authority_epoch": 1, "expected_record_revision": 0,
				"obligation_ids": []string{}, "defer": []any{},
				"actions": []any{map[string]any{
					"action_id": "50000000-0000-4000-8000-000000000001", "kind": "session_request", "task_id": "ship",
					"role": row.role, "model": nil, "work_label": "Check", "agent_key": nil,
					"brief": "Check this task.", "inputs": []string{}, "checkout": checkout,
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := validate(wire); (err == nil) != row.valid {
				t.Fatalf("validate checkout commit: %v; want accepted=%t", err, row.valid)
			}
		})
	}
}

func newEngineContractFixture(name string) any {
	switch name {
	case "EngineArchitectAuthorityRequest":
		return new(EngineArchitectAuthorityRequest)
	case "EngineAdmissionGrantRequest":
		return new(EngineAdmissionGrantRequest)
	case "EngineObligationRequest":
		return new(EngineObligationRequest)
	case "EngineSessionFactRequest":
		return new(EngineSessionFactRequest)
	case "EngineCloseRequest":
		return new(EngineCloseRequest)
	case "EngineWorkDecisionRequest":
		return new(EngineWorkDecisionRequest)
	case "EngineDeliverySetRequest":
		return new(EngineDeliverySetRequest)
	case "EngineWorkReportRequest":
		return new(EngineWorkReportRequest)
	case "EngineAcceptanceRequest":
		return new(EngineAcceptanceRequest)
	case "EngineDefectRequest":
		return new(EngineDefectRequest)
	case "EngineDefectWithdrawRequest":
		return new(EngineDefectWithdrawRequest)
	case "EngineProtectedBasesRequest":
		return new(EngineProtectedBasesRequest)
	case "EngineModeSwitchRequest":
		return new(EngineModeSwitchRequest)
	case "EngineModeDispositionRequest":
		return new(EngineModeDispositionRequest)
	case "EngineModeDrainedRequest":
		return new(EngineModeDrainedRequest)
	case "EngineModeAbortRequest":
		return new(EngineModeAbortRequest)
	case "EngineHTTPAnswer":
		return new(EngineHTTPAnswer)
	case "EngineSnapshot":
		return new(EngineSnapshot)
	case "EngineEventsPage":
		return new(EngineEventsPage)
	case "EngineWorkRecord":
		return new(EngineWorkRecord)
	case "EngineRuntimeHandle":
		return new(EngineRuntimeHandle)
	case "EngineAcceptanceStanding":
		return new(EngineAcceptanceStanding)
	case "EngineReviewStanding":
		return new(EngineReviewStanding)
	case "EngineFinishedWork":
		return new(EngineFinishedWork)
	default:
		return nil
	}
}
