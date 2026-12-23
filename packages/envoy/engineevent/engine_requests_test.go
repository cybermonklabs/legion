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
	case "EngineReviewVerdictRequest":
		return new(EngineReviewVerdictRequest)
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
