package cistore

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
)

// A record decodes from the decoder it is handed (State.UnmarshalJSONFrom, Check.UnmarshalJSONFrom)
// under encoding/json's own rules, as its decode from bytes (UnmarshalJSON) did: a key matched
// without regard to case, the last of two equal keys, invalid UTF-8 replaced, a retired updated_at
// read as the observed_at that a null observed_at leaves unset, a check run id written as a
// string, and the retired resettled marker counted as one settlement. A json.Unmarshal of the
// whole record, a check of it alone, and the watch's DecodeState each read it so.
func TestARecordDecodedFromItsDecoderReadsAsEncodingJSONReadsIt(t *testing.T) {
	t.Parallel()
	record := []byte(`{"owner":"acme","Repo":"widgets","number":"7","sha":"abc","resettled":true,` +
		`"checks":{"build":{"URL":"https://a","status":"completed","conclusion":"success",` +
		`"updated_at":"2026-01-01T00:00:00Z","check_run_id":"12","status":"queued"},` +
		`"lint":{"url":"https://b","observed_at":null,"updated_at":"2026-01-02T00:00:00Z","check_run_id":13,"name":"l` + "\xff" + `int"}},` +
		`"runs":{"build":[{"url":"https://c","observed_at":"2026-01-03T00:00:00Z","check_run_id":14}]}}`)
	want := State{Owner: "acme", Repo: "widgets", Number: "7", SHA: "abc", EmittedCount: 1,
		Checks: map[string]Check{
			"build": {URL: "https://a", Status: "queued", Conclusion: "success", ObservedAt: "2026-01-01T00:00:00Z", CheckRunID: 12},
			"lint":  {Name: "l\uFFFDint", URL: "https://b", ObservedAt: "2026-01-02T00:00:00Z", CheckRunID: 13},
		},
		Runs: map[string][]Check{"build": {{URL: "https://c", ObservedAt: "2026-01-03T00:00:00Z", CheckRunID: 14}}},
	}
	var whole State
	if err := json.Unmarshal(record, &whole); err != nil {
		t.Fatalf("json.Unmarshal of the record into a State: %v", err)
	}
	if !reflect.DeepEqual(whole, want) {
		t.Fatalf("json.Unmarshal read the record as\n%+v\nwant\n%+v", whole, want)
	}
	watched, keep, err := DecodeState(kvwatch.Entry{Key: Key("acme", "widgets", "7", "abc"), Value: record})
	if err != nil || !keep {
		t.Fatalf("DecodeState of the record: kept %t, %v", keep, err)
	}
	if !reflect.DeepEqual(watched, want) {
		t.Fatalf("DecodeState read the record as\n%+v\nwant\n%+v", watched, want)
	}
	var check Check
	if err := json.Unmarshal([]byte(`{"URL":"https://a","status":"completed","conclusion":"success","updated_at":"2026-01-01T00:00:00Z","check_run_id":"12","status":"queued"}`), &check); err != nil {
		t.Fatalf("json.Unmarshal of a check alone: %v", err)
	}
	if want := want.Checks["build"]; check != want {
		t.Fatalf("json.Unmarshal read a check alone as %+v, want %+v", check, want)
	}
}
