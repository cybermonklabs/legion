package census

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/sjawhar/envoy/commitid"
)

// Usage writes the census command's help, which the top-level help shows without a census envelope.
func Usage(w io.Writer) {
	_, _ = fmt.Fprint(w, censusUsage, readersUsage)
}

const censusUsage = `usage: envoy-infra census read --kubeconfig <file> --hub-namespace <namespace> --census-namespace <namespace> --statefulset <name> --broker-url <url> --credentials-file <file> --reader-service-account <email> --broker-audience <audience> --run-id <id> --attempt <attempt> --commit <sha>
  Reads one census using the explicit Kubernetes and Google reader credentials.
  Prints one JSON reading-or-reason envelope. Every outcome exits zero, so read the envelope to tell a reading from a reason.
  --help prints this help and a no-reading envelope.
`

func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "readers" {
		return readers(ctx, args[1:], stdout, stderr)
	}
	var provenance Provenance
	writeResult := func(result Result) int {
		output, err := EncodeEnvelope(provenance, result)
		if err != nil {
			fmt.Fprintln(stderr, "envoy-infra census read: could not encode the census result")
			output, err = EncodeEnvelope(provenance, Refused(ReasonCensusOutput, "the census result could not be encoded"))
			if err != nil {
				fmt.Fprintln(stderr, "envoy-infra census read: could not encode a no-reading result")
				return 0
			}
		}
		written, err := io.WriteString(stdout, output)
		if err == nil && written != len(output) {
			err = io.ErrShortWrite
		}
		if err != nil {
			fmt.Fprintf(stderr, "envoy-infra census read: could not write stdout: %v\n", err)
		}
		return 0
	}
	invalid := func(message string, help bool) int {
		if help {
			Usage(stderr)
		} else {
			fmt.Fprintf(stderr, "envoy-infra census read: %s\n", message)
		}
		return writeResult(Refused(ReasonInvalidInput, message))
	}
	if len(args) == 0 || args[0] != "read" {
		help := len(args) == 1 && (args[0] == "--help" || args[0] == "-help" || args[0] == "-h")
		if help {
			return invalid("help requested; no census was read", true)
		}
		return invalid("the subcommand is read or readers", false)
	}
	flags := flag.NewFlagSet("envoy-infra census read", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var inputs RequestFlags
	var hub Hub
	required := inputs.Define(flags)
	flags.StringVar(&hub.Namespace, "hub-namespace", "", "the hub's namespace")
	flags.StringVar(&hub.StatefulSet, "statefulset", "", "the hub's StatefulSet name")
	flags.StringVar(&provenance.RunID, "run-id", "", "the workflow run id, as decimal text")
	flags.StringVar(&provenance.Attempt, "attempt", "", "the positive workflow attempt, as decimal text")
	flags.StringVar(&provenance.Commit, "commit", "", "the full lowercase workflow commit")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return invalid("help requested; no census was read", true)
		}
		return invalid("a flag is unknown or has no value", false)
	}
	if flags.NArg() != 0 {
		return invalid("read takes no words after its flags", false)
	}
	for _, name := range append(required, "hub-namespace", "statefulset") {
		if strings.TrimSpace(flags.Lookup(name).Value.String()) == "" {
			return invalid("--"+name+" is required and has no default", false)
		}
	}
	if refusal := ProvenanceRefusal(provenance); refusal != nil {
		return invalid(refusal.Message, false)
	}
	request, reason, _ := inputs.Request()
	if reason != nil {
		if reason.Code == ReasonInvalidInput {
			return invalid(reason.Message, false)
		}
		return writeResult(Result{NoReading: reason})
	}
	request.HubNamespace, request.StatefulSetName = hub.Namespace, hub.StatefulSet
	result, err := Start(ctx, request)
	if err != nil {
		result = Refused(ReasonReadFailed, err.Error())
	}
	return writeResult(result)
}

// InputRefusal names the input a rule refuses, and why.
type InputRefusal struct{ Field, Message string }

// ProvenanceRefusal is the one rule for a census's provenance: runId is decimal text, attempt positive
// decimal text and commit a whole lowercase commit id. It names the first field that breaks it.
func ProvenanceRefusal(provenance Provenance) *InputRefusal {
	for _, field := range []struct {
		name, value, message string
		valid                func(string) bool
	}{
		{"runId", provenance.RunID, "runId must be decimal text", decimal},
		{"attempt", provenance.Attempt, "attempt must be positive decimal text", positiveDecimal},
		{"commit", provenance.Commit, "commit must be a whole commit id: " + commitid.Words, commitid.Valid},
	} {
		if !field.valid(field.value) {
			return &InputRefusal{Field: field.name, Message: field.message}
		}
	}
	return nil
}

func positiveDecimal(value string) bool {
	return decimal(value) && strings.TrimLeft(value, "0") != ""
}
