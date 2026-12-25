package census

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// Usage writes the census command's help, which the top-level help shows without a census envelope.
func Usage(w io.Writer) {
	_, _ = fmt.Fprint(w, censusUsage)
}

const censusUsage = `usage: envoy-infra census read --kubeconfig <file> --hub-namespace <namespace> --census-namespace <namespace> --statefulset <name> --broker-url <url> --credentials-file <file> --reader-service-account <email> --broker-audience <audience> --run-id <id> --attempt <attempt> --commit <sha>
  Reads one census using the explicit Kubernetes and Google reader credentials.
  Prints one JSON reading-or-reason envelope. Every outcome exits zero; only a reading can authorize a gate.
  --help prints this help and a no-reading envelope.
`

func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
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
		return invalid("the subcommand is read", false)
	}
	flags := flag.NewFlagSet("envoy-infra census read", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var request Request
	var kubeconfigFile, credentialsFile, readerServiceAccount, brokerAudience string
	flags.StringVar(&kubeconfigFile, "kubeconfig", "", "the explicit kubeconfig file")
	flags.StringVar(&request.HubNamespace, "hub-namespace", "", "the hub's namespace")
	flags.StringVar(&request.CensusNamespace, "census-namespace", "", "the census CronJob's namespace")
	flags.StringVar(&request.StatefulSetName, "statefulset", "", "the hub's StatefulSet name")
	flags.StringVar(&request.BrokerURL, "broker-url", "", "the broker API URL")
	flags.StringVar(&credentialsFile, "credentials-file", "", "the external-account credentials file")
	flags.StringVar(&readerServiceAccount, "reader-service-account", "", "the Google census reader service account")
	flags.StringVar(&brokerAudience, "broker-audience", "", "the broker ID token audience")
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
	for _, input := range []struct{ flag, value string }{
		{"kubeconfig", kubeconfigFile}, {"hub-namespace", request.HubNamespace}, {"census-namespace", request.CensusNamespace},
		{"statefulset", request.StatefulSetName}, {"broker-url", request.BrokerURL}, {"credentials-file", credentialsFile},
		{"reader-service-account", readerServiceAccount}, {"broker-audience", brokerAudience},
	} {
		if strings.TrimSpace(input.value) == "" {
			return invalid("--"+input.flag+" is required and has no default", false)
		}
	}
	for _, input := range []struct{ field, value string }{
		{"runId", provenance.RunID}, {"attempt", provenance.Attempt}, {"commit", provenance.Commit},
	} {
		if !provenanceFieldValid(input.field, input.value) {
			return invalid(provenanceFieldMessage(input.field), false)
		}
	}
	kubeconfig, err := os.ReadFile(kubeconfigFile)
	if err != nil {
		return writeResult(Refused(ReasonReadFailed, "the explicit kubeconfig file could not be read"))
	}
	request.Kubeconfig = string(kubeconfig)
	request.Credential, err = GoogleReader(credentialsFile, readerServiceAccount, brokerAudience)
	if err != nil {
		return invalid("the explicit Google census reader configuration is invalid", false)
	}
	result, err := Start(ctx, request)
	if err != nil {
		result = Refused(ReasonReadFailed, err.Error())
	}
	return writeResult(result)
}
