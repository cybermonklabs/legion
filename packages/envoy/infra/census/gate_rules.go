package census

import (
	"strings"

	"github.com/sjawhar/envoy/natsversion"
)

// GateSourceLive and GateSourceOutput are a CensusGate's two sources: its own census through Start,
// or the envelope an earlier `envoy-infra census read` printed.
const (
	GateSourceLive   = "live"
	GateSourceOutput = "output"
)

// GateValue is one string input of a CensusGate as its input rules read it. Given is true where the
// program sets the input, to Text or to a value a preview does not know yet (Unknown).
type GateValue struct {
	Text           string
	Given, Unknown bool
}

// GateList is a list input of a CensusGate; Unknown is true where a preview does not know the list.
type GateList struct {
	Items   []GateValue
	Unknown bool
}

// GateLive is a CensusGate's live object: Given where the program sets it, Unknown where a preview
// does not know it yet.
type GateLive struct {
	Given, Unknown                                                        bool
	Kubeconfig, HubNamespace, CensusNamespace, StatefulSetName, BrokerURL GateValue
	CredentialsFile, ReaderServiceAccount, BrokerAudience                 GateValue
}

// GateFields is a CensusGate's inputs as its input rules read them.
type GateFields struct {
	Source                 GateValue
	DropKinds, DropUsers   GateList
	Live                   GateLive
	CensusOutput           GateValue
	RunID, Attempt, Commit GateValue
}

// InputRefusal names the input a rule refuses, by its CensusGate input name, and why.
type InputRefusal struct{ Field, Message string }

// GateInputRefusal is a CensusGate's input rules, the one body its check and its apply run. A value a
// preview does not know yet passes each rule that reads it. apply is true for a Create or Update that
// is no preview: it requires this run's provenance for source=output, which a check lets a preview
// leave unset. It answers nil where every rule holds.
func GateInputRefusal(fields GateFields, apply bool) *InputRefusal {
	refuse := func(field, message string) *InputRefusal { return &InputRefusal{Field: field, Message: message} }
	if fields.Source.Unknown {
		return nil
	}
	if fields.Source.Text != GateSourceLive && fields.Source.Text != GateSourceOutput {
		return refuse("source", "source must be live or output")
	}
	named := fields.DropKinds.Unknown || fields.DropUsers.Unknown
	for _, list := range []struct {
		field string
		items []GateValue
	}{{"dropKinds", fields.DropKinds.Items}, {"dropUsers", fields.DropUsers.Items}} {
		for _, item := range list.items {
			if !item.Unknown && strings.TrimSpace(item.Text) == "" {
				return refuse(list.field, list.field+" must contain nonempty identities")
			}
			named = true
		}
	}
	if !named {
		return refuse("dropKinds", "dropKinds or dropUsers must name at least one identity")
	}
	if fields.Source.Text == GateSourceOutput {
		if fields.Live.Given {
			return refuse("live", "live belongs only to source=live")
		}
		return ProvenanceRefusal(Provenance{RunID: fields.RunID.Text, Attempt: fields.Attempt.Text, Commit: fields.Commit.Text}, apply)
	}
	for _, output := range []struct {
		field string
		value GateValue
	}{{"censusOutput", fields.CensusOutput}, {"runId", fields.RunID}, {"attempt", fields.Attempt}, {"commit", fields.Commit}} {
		if output.value.Given {
			return refuse(output.field, output.field+" belongs only to source=output")
		}
	}
	live := fields.Live
	if live.Unknown {
		return nil
	}
	if !live.Given {
		return refuse("live", "source=live requires live")
	}
	for _, field := range []struct {
		name  string
		value GateValue
	}{
		{"kubeconfig", live.Kubeconfig}, {"hubNamespace", live.HubNamespace}, {"censusNamespace", live.CensusNamespace},
		{"statefulSetName", live.StatefulSetName}, {"brokerUrl", live.BrokerURL}, {"credentialsFile", live.CredentialsFile},
		{"readerServiceAccount", live.ReaderServiceAccount}, {"brokerAudience", live.BrokerAudience},
	} {
		if !field.value.Unknown && strings.TrimSpace(field.value.Text) == "" {
			return refuse("live."+field.name, "live."+field.name+" is required")
		}
	}
	return nil
}

// ProvenanceRefusal is the one rule for a census's provenance, which the census command and a
// CensusGate both apply: runId is decimal text, attempt positive decimal text and commit a full
// 40-character lowercase hexadecimal commit. It names the first field that breaks it; where required
// is false an empty field passes.
func ProvenanceRefusal(provenance Provenance, required bool) *InputRefusal {
	for _, field := range []struct {
		name, value, message string
		valid                func(string) bool
	}{
		{"runId", provenance.RunID, "runId must be decimal text", decimal},
		{"attempt", provenance.Attempt, "attempt must be positive decimal text", positiveDecimal},
		{"commit", provenance.Commit, "commit must be a full 40-character lowercase hexadecimal commit", fullCommit},
	} {
		if field.value == "" && !required {
			continue
		}
		if !field.valid(field.value) {
			return &InputRefusal{Field: field.name, Message: field.message}
		}
	}
	return nil
}

func positiveDecimal(value string) bool {
	return decimal(value) && strings.TrimLeft(value, "0") != ""
}

func fullCommit(value string) bool {
	if len(value) != 40 {
		return false
	}
	for index := range len(value) {
		if (value[index] < '0' || value[index] > '9') && (value[index] < 'a' || value[index] > 'f') {
			return false
		}
	}
	return true
}

// JudgeOutput is a CensusGate's judgement of source=output: output is the envelope `envoy-infra census
// read` printed and provenance is this run's. It decodes the envelope, requires the provenance the
// envelope carries to be this run's and judges its result as JudgeResult does, so it answers nil only
// for this run's reading that passes for dropKinds and dropUsers, and otherwise the reason the gate
// refuses it.
func JudgeOutput(output string, provenance Provenance, dropKinds, dropUsers []string) *Reason {
	return judgeOutput(output, provenance, dropKinds, dropUsers, natsversion.CurrentHubRule())
}

func judgeOutput(output string, provenance Provenance, dropKinds, dropUsers []string, rule natsversion.HubRule) *Reason {
	refuse := func(message string) *Reason { return &Reason{Code: ReasonCensusOutput, Message: message} }
	if output == "" {
		return refuse("censusOutput is required for source=output")
	}
	printed, result, err := DecodeEnvelope(output)
	if err != nil {
		return refuse("censusOutput is not a valid census envelope: " + err.Error())
	}
	for _, field := range []struct{ name, printed, expected string }{
		{"runId", printed.RunID, provenance.RunID}, {"attempt", printed.Attempt, provenance.Attempt}, {"commit", printed.Commit, provenance.Commit},
	} {
		if field.printed != field.expected {
			return refuse("censusOutput " + field.name + " does not match this update")
		}
	}
	return judgeResult(result, dropKinds, dropUsers, rule)
}

// JudgeResult is a CensusGate's judgement of a census result, from either source: a result that is
// not exactly one reading or one listed reason is census_output, a no-reading answers its own reason,
// and a reading answers what Evaluate answers for dropKinds and dropUsers.
func JudgeResult(result Result, dropKinds, dropUsers []string) *Reason {
	return judgeResult(result, dropKinds, dropUsers, natsversion.CurrentHubRule())
}

func judgeResult(result Result, dropKinds, dropUsers []string, rule natsversion.HubRule) *Reason {
	if err := result.Validate(); err != nil {
		return &Reason{Code: ReasonCensusOutput, Message: "census returned an invalid result: " + err.Error()}
	}
	if result.NoReading != nil {
		return result.NoReading
	}
	return evaluate(*result.Reading, dropKinds, dropUsers, rule)
}
