package census

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/commitid"
	"github.com/stretchr/testify/require"
)

func givenValue(text string) GateValue { return GateValue{Text: text, Given: true} }

var unknownValue = GateValue{Given: true, Unknown: true}

func outputGateFields() GateFields {
	return GateFields{Source: givenValue(GateSourceOutput), DropUsers: GateList{Items: []GateValue{givenValue("members")}}}
}

func withRunProvenance(fields GateFields) GateFields {
	fields.RunID, fields.Attempt, fields.Commit = givenValue("9007199254740993"), givenValue("2"), givenValue(strings.Repeat("a", 40))
	return fields
}

func liveGateFields() GateFields {
	return GateFields{Source: givenValue(GateSourceLive), DropUsers: GateList{Items: []GateValue{givenValue("members")}}, Live: GateLive{
		Given: true, Kubeconfig: givenValue("not parsed until apply"), HubNamespace: givenValue("hub"), CensusNamespace: givenValue("census"),
		StatefulSetName: givenValue("hub"), BrokerURL: givenValue("https://broker.example"), CredentialsFile: givenValue("/not-opened/credentials.json"),
		ReaderServiceAccount: givenValue("reader@example.iam.gserviceaccount.com"), BrokerAudience: givenValue("example-broker"),
	}}
}

func liveFields(live *GateLive) map[string]*GateValue {
	return map[string]*GateValue{
		"kubeconfig": &live.Kubeconfig, "hubNamespace": &live.HubNamespace, "censusNamespace": &live.CensusNamespace,
		"statefulSetName": &live.StatefulSetName, "brokerUrl": &live.BrokerURL, "credentialsFile": &live.CredentialsFile,
		"readerServiceAccount": &live.ReaderServiceAccount, "brokerAudience": &live.BrokerAudience,
	}
}

func outputFields(fields *GateFields) map[string]*GateValue {
	return map[string]*GateValue{"censusOutput": &fields.CensusOutput, "runId": &fields.RunID, "attempt": &fields.Attempt, "commit": &fields.Commit}
}

func TestGateInputRulesNameTheRefusedInputAtCheckAndApply(t *testing.T) {
	type row struct {
		name         string
		fields       GateFields
		check, apply string
	}
	with := func(fields GateFields, change func(*GateFields)) GateFields {
		change(&fields)
		return fields
	}
	output, provenance, live := outputGateFields(), withRunProvenance(outputGateFields()), liveGateFields()
	rows := []row{
		{"output without payload or provenance", output, "", "runId"},
		{"output payload is not parsed", with(output, func(f *GateFields) { f.CensusOutput = givenValue("not JSON") }), "", "runId"},
		{"unknown output is not inspected", with(output, func(f *GateFields) { f.CensusOutput = unknownValue }), "", "runId"},
		{"output with this run's provenance and no payload", provenance, "", ""},
		{"output payload with this run's provenance is not parsed", with(provenance, func(f *GateFields) { f.CensusOutput = givenValue("not JSON") }), "", ""},
		{"unknown provenance is not inspected", with(provenance, func(f *GateFields) { f.RunID = unknownValue }), "", "runId"},
		{"unknown source", GateFields{Source: unknownValue}, "", ""},
		{"source neither live nor output", with(provenance, func(f *GateFields) { f.Source = givenValue("given") }), "source", "source"},
		{"no drop identities", with(provenance, func(f *GateFields) { f.DropUsers = GateList{} }), "dropKinds", "dropKinds"},
		{"blank drop user", with(provenance, func(f *GateFields) { f.DropUsers = GateList{Items: []GateValue{givenValue(" ")}} }), "dropUsers", "dropUsers"},
		{"empty drop kind beside a drop user", with(provenance, func(f *GateFields) { f.DropKinds = GateList{Items: []GateValue{givenValue("")}} }), "dropKinds", "dropKinds"},
		{"unknown drop list names an identity", with(provenance, func(f *GateFields) { f.DropUsers = GateList{Unknown: true} }), "", ""},
		{"unknown drop item names an identity", with(provenance, func(f *GateFields) { f.DropUsers = GateList{Items: []GateValue{unknownValue}} }), "", ""},
		{"output refuses live", with(provenance, func(f *GateFields) { f.Live = GateLive{Given: true} }), "live", "live"},
		{"output refuses unknown live", with(provenance, func(f *GateFields) { f.Live = GateLive{Given: true, Unknown: true} }), "live", "live"},
		{"run is decimal text", with(provenance, func(f *GateFields) { f.RunID = givenValue("1x") }), "runId", "runId"},
		{"attempt must be positive", with(provenance, func(f *GateFields) { f.Attempt = givenValue("0") }), "attempt", "attempt"},
		{"commit must be full lowercase", with(provenance, func(f *GateFields) { f.Commit = givenValue("ABC123") }), "commit", "commit"},
		{"live with its configuration", live, "", ""},
		{"live requires its configuration", with(live, func(f *GateFields) { f.Live = GateLive{} }), "live", "live"},
		{"unknown live is not inspected", with(live, func(f *GateFields) { f.Live = GateLive{Given: true, Unknown: true} }), "", ""},
	}
	for field := range liveFields(&GateLive{}) {
		set := func(value GateValue) GateFields {
			return with(live, func(f *GateFields) { *liveFields(&f.Live)[field] = value })
		}
		rows = append(rows,
			row{"live requires " + field, set(GateValue{}), "live." + field, "live." + field},
			row{"live refuses a blank " + field, set(givenValue(" ")), "live." + field, "live." + field},
			row{"live unknown " + field + " stays previewable", set(unknownValue), "", ""},
		)
	}
	for _, field := range []string{"censusOutput", "runId", "attempt", "commit"} {
		for name, value := range map[string]GateValue{"empty": givenValue(""), "unknown": unknownValue, "set": givenValue("9")} {
			fields := with(live, func(f *GateFields) { *outputFields(f)[field] = value })
			rows = append(rows, row{"live refuses " + name + " output field " + field, fields, field, field})
		}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			for apply, want := range map[bool]string{false: row.check, true: row.apply} {
				refusal := GateInputRefusal(row.fields, apply)
				if want == "" {
					require.Nil(t, refusal, "apply=%t", apply)
					continue
				}
				require.NotNil(t, refusal, "apply=%t", apply)
				require.Equal(t, want, refusal.Field, "apply=%t", apply)
				require.Contains(t, refusal.Message, want, "apply=%t", apply)
			}
		})
	}
}

func TestProvenanceRefusalIsOneRuleForTheCommandAndTheGate(t *testing.T) {
	run := Provenance{RunID: "9007199254740993", Attempt: "2", Commit: strings.Repeat("a", 40)}
	field := func(provenance *Provenance, name string) *string {
		return map[string]*string{"runId": &provenance.RunID, "attempt": &provenance.Attempt, "commit": &provenance.Commit}[name]
	}
	sha256Run := run
	sha256Run.Commit = strings.Repeat("a", 64)
	for _, required := range []bool{false, true} {
		require.Nil(t, ProvenanceRefusal(run, required))
		require.Nil(t, ProvenanceRefusal(sha256Run, required), "a commit of a SHA-256 repository")
	}
	wholeCommit := "commit must be a whole commit id: " + commitid.Words
	for _, row := range []struct {
		field, value, message string
	}{
		{"runId", "1x", "runId must be decimal text"},
		{"runId", "-1", "runId must be decimal text"},
		{"attempt", "0", "attempt must be positive decimal text"},
		{"attempt", "-1", "attempt must be positive decimal text"},
		{"attempt", "2.0", "attempt must be positive decimal text"},
		{"commit", "ABC123", wholeCommit},
		{"commit", strings.Repeat("A", 40), wholeCommit},
		{"commit", strings.Repeat("g", 40), wholeCommit},
		{"commit", strings.Repeat("a", 41), wholeCommit},
		{"commit", strings.Repeat("a", 63), wholeCommit},
		{"commit", strings.Repeat("a", 65), wholeCommit},
		{"commit", strings.Repeat("A", 64), wholeCommit},
	} {
		t.Run(row.field+" "+row.value, func(t *testing.T) {
			provenance := run
			*field(&provenance, row.field) = row.value
			for _, required := range []bool{false, true} {
				require.Equal(t, &InputRefusal{Field: row.field, Message: row.message}, ProvenanceRefusal(provenance, required))
			}
		})
	}
	for _, name := range []string{"runId", "attempt", "commit"} {
		t.Run(name+" unset", func(t *testing.T) {
			provenance := run
			*field(&provenance, name) = ""
			require.Nil(t, ProvenanceRefusal(provenance, false))
			refusal := ProvenanceRefusal(provenance, true)
			require.NotNil(t, refusal)
			require.Equal(t, name, refusal.Field)
		})
	}
}

func TestGateJudgesGivenOutputForThisRunAlone(t *testing.T) {
	run := Provenance{RunID: "9007199254740993", Attempt: "2", Commit: strings.Repeat("a", 40)}
	encode := func(provenance Provenance, result Result) string {
		output, err := EncodeEnvelope(provenance, result)
		require.NoError(t, err)
		return output
	}
	reading := encode(run, Success(fixtureReading(t)))
	noServers := fixtureReading(t)
	noServers.Servers = []ServerReading{}
	for _, row := range []struct {
		name, output string
		kinds        []string
		code         ReasonCode
		message      string
	}{
		{"this run's reading", reading, nil, "", ""},
		{"this run's reading with a dropped kind still open", reading, []string{"daemon"}, ReasonClosedRecent, "9007199254740993"},
		{"a reading of no server", encode(run, Success(noServers)), nil, ReasonServerMissing, "census has no declared server observations"},
		{"no output", "", nil, ReasonCensusOutput, "censusOutput is required for source=output"},
		{"not JSON", "not JSON", nil, ReasonCensusOutput, "censusOutput is not a valid census envelope"},
		{"another run", encode(Provenance{RunID: "9007199254740992", Attempt: run.Attempt, Commit: run.Commit}, Success(fixtureReading(t))), nil, ReasonCensusOutput, "censusOutput runId does not match this update"},
		{"an earlier attempt", encode(Provenance{RunID: run.RunID, Attempt: "1", Commit: run.Commit}, Success(fixtureReading(t))), nil, ReasonCensusOutput, "censusOutput attempt does not match this update"},
		{"another commit", encode(Provenance{RunID: run.RunID, Attempt: run.Attempt, Commit: strings.Repeat("b", 40)}, Success(fixtureReading(t))), nil, ReasonCensusOutput, "censusOutput commit does not match this update"},
		{"no reading", encode(run, Refused(ReasonHoldActive, "broker hold is active for another caller")), nil, ReasonHoldActive, "broker hold is active for another caller"},
	} {
		t.Run(row.name, func(t *testing.T) {
			reason := judgeOutput(row.output, run, row.kinds, nil, fixtureRule())
			if row.code == "" {
				require.Nil(t, reason)
				return
			}
			require.NotNil(t, reason)
			require.Equal(t, row.code, reason.Code)
			require.Contains(t, reason.Message, row.message)
		})
	}
	t.Run("the compiled rule marks no build", func(t *testing.T) {
		reason := JudgeOutput(reading, run, nil, nil)
		require.NotNil(t, reason)
		require.Equal(t, ReasonServerBuild, reason.Code)
	})
}

func TestGateJudgesAResultOnlyWithExactlyOneReadingOrReason(t *testing.T) {
	reading := fixtureReading(t)
	for _, row := range []struct {
		name   string
		result Result
		code   ReasonCode
	}{
		{"a reading", Success(reading), ""},
		{"neither", Result{}, ReasonCensusOutput},
		{"both", Result{Reading: &reading, NoReading: &Reason{Code: ReasonReadFailed, Message: "fixture"}}, ReasonCensusOutput},
		{"a reason outside the record's codes", Refused("unlisted", "fixture"), ReasonCensusOutput},
		{"a reason", Refused(ReasonHoldActive, "fixture"), ReasonHoldActive},
	} {
		t.Run(row.name, func(t *testing.T) {
			reason := judgeResult(row.result, nil, nil, fixtureRule())
			if row.code == "" {
				require.Nil(t, reason)
				return
			}
			require.NotNil(t, reason)
			require.Equal(t, row.code, reason.Code)
		})
	}
}
