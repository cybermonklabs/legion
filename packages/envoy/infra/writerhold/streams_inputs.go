package writerhold

import (
	"flag"
	"io"
	"os"

	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/infra/internal/heldinputs"
	"github.com/sjawhar/envoy/infra/topologyrecord"
)

const runIDEnv = "GITHUB_RUN_ID"

// parse reads args into flags, and for each word but the census, which no held job runs, the inputs
// that --inputs names (heldinputs). It answers -1 when the run goes on, and else its exit code. A run
// that takes its inputs from the file and no --reason is given one, the word and the job's run id.
func (o *streamsOptions) parse(flags *flag.FlagSet, args []string, stdout, stderr io.Writer) int {
	if o.word == "census" {
		return flagerr.Parse(flags, args, "streams", streamsUsage, stderr)
	}
	inputs := heldinputs.New(flags)
	inputs.EnvVar(&o.report, topologyrecord.Variable)
	inputs.EnvVar(&o.AuthServices, authServicesInput)
	inputs.Required("broker-url", "verify-keys", "signing-key-secret")
	inputs.Required("auth-floor")
	// A credentials file is the job's own, and a hold's id, its reason and what one dispatched run
	// chooses are no setting of the stack.
	inputs.ArgvOnly("token-file", "probe-token-file", "reason")
	if owesApply(o.word) {
		inputs.ArgvOnly(applyFormFlags()...)
	} else {
		inputs.ArgvOnly("hold", "barrier-capture", "family", "listener-machine-id", "daemon-consumer", "daemon-database", "dispatch-database-file")
	}
	switch o.word {
	case "update":
		inputs.ArgvOnly("retention-row")
	case wordLanes:
		inputs.Required("lanes")
	case wordSessionAge:
		inputs.Required("session-max-age")
	}
	code := inputs.Parse(args, "streams", streamsUsage, stdout, stderr)
	if run := os.Getenv(runIDEnv); code < 0 && o.reason == "" && run != "" && flags.Lookup("inputs").Value.String() != "" {
		o.reason = "envoy-infra streams " + o.word + ", run " + run
	}
	return code
}

// updateProblems are the usage errors of the flags that say what an update does and who applies what
// it records.
func (o *streamsOptions) updateProblems() []string {
	var problems []string
	if o.capture && o.word != "update" {
		problems = append(problems, "--barrier-capture is streams update's alone")
	}
	if o.capture && (o.lanes || o.retentionRow != "") {
		problems = append(problems, "--barrier-capture adds the hold barrier's capture alone, and takes neither --lanes nor --retention-row")
	}
	if o.word == wordLanes && !o.lanes {
		problems = append(problems, "--lanes is required")
	}
	if owesApply(o.word) {
		problems = append(problems, o.form.problems()...)
	}
	return problems
}

func (o streamsOptions) authReadInputs() []string {
	if o.word == "census" {
		return nil
	}
	inputs := []string{authFloorInput}
	if o.capture || o.lanes || o.word == "lower" && o.holdID == "" {
		inputs = append(inputs, authServicesInput)
	}
	if o.pausedConsumerFloor != "" {
		inputs = append(inputs, pausedConsumerFloorInput)
	}
	return inputs
}
