// Command operatorcensus reads one census as the operator's Kubernetes ServiceAccount, for the
// census integration test only. envoy-infra census read takes the Google reader's credential alone,
// so the operator's credential reaches census.Start through this driver: it takes the command's
// flags, and --operator-namespace, --operator-service-account, --hold-verify-keys (the hold verify
// keys, in the form BROKER_NATS_HOLD_SIGNING_KEYS takes) and --hold-id (the operator's own hold),
// builds census.OperatorReader, calls census.Start and prints the envelope census.EncodeEnvelope
// writes, as the command does. It refuses an input the command or census.OperatorReader refuses
// with exit status 2 and no envelope.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/infra/census"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/signedrecord"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("operatorcensus", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var request census.Request
	var provenance census.Provenance
	var kubeconfigFile, credentialsFile, googleServiceAccount, audience, namespace, name, keys string
	flags.StringVar(&kubeconfigFile, "kubeconfig", "", "the explicit kubeconfig file")
	flags.StringVar(&request.HubNamespace, "hub-namespace", "", "the hub's namespace")
	flags.StringVar(&request.CensusNamespace, "census-namespace", "", "the census CronJob's namespace")
	flags.StringVar(&request.StatefulSetName, "statefulset", "", "the hub's StatefulSet name")
	flags.StringVar(&request.BrokerURL, "broker-url", "", "the broker API URL")
	flags.StringVar(&credentialsFile, "credentials-file", "", "the external-account credentials file")
	flags.StringVar(&googleServiceAccount, "reader-service-account", "", "the Google service account whose access token makes the TokenRequest")
	flags.StringVar(&audience, "broker-audience", "", "the audience of the operator's TokenRequest token")
	flags.StringVar(&provenance.RunID, "run-id", "", "the workflow run id, as decimal text")
	flags.StringVar(&provenance.Attempt, "attempt", "", "the positive workflow attempt, as decimal text")
	flags.StringVar(&provenance.Commit, "commit", "", "the full lowercase workflow commit")
	flags.StringVar(&namespace, "operator-namespace", "", "the operator's ServiceAccount namespace")
	flags.StringVar(&name, "operator-service-account", "", "the operator's ServiceAccount name")
	flags.StringVar(&keys, "hold-verify-keys", "", "the hold verify keys, as BROKER_NATS_HOLD_SIGNING_KEYS lists them")
	flags.StringVar(&request.HoldID, "hold-id", "", "the id of the operator's own hold")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "operatorcensus takes no words after its flags")
		return 2
	}
	if refusal := census.ProvenanceRefusal(provenance, true); refusal != nil {
		fmt.Fprintln(stderr, "operatorcensus:", refusal.Message)
		return 2
	}
	verifyKeys, err := signedrecord.ParsePublicKeys("--hold-verify-keys", keys)
	if err != nil {
		fmt.Fprintln(stderr, "operatorcensus:", err)
		return 2
	}
	if strings.TrimSpace(kubeconfigFile) == "" {
		fmt.Fprintln(stderr, "operatorcensus: --kubeconfig is required")
		return 2
	}
	kubeconfig, err := os.ReadFile(kubeconfigFile)
	if err != nil {
		fmt.Fprintln(stderr, "operatorcensus: the kubeconfig file could not be read:", err)
		return 2
	}
	request.Kubeconfig = string(kubeconfig)
	request.Credential, err = census.OperatorReader(credentialsFile, googleServiceAccount, namespace, name, audience, verifyKeys)
	if err != nil {
		fmt.Fprintln(stderr, "operatorcensus:", err)
		return 2
	}
	result, err := census.Start(ctx, request)
	if err != nil {
		result = census.Refused(census.ReasonReadFailed, err.Error())
	}
	output, err := census.EncodeEnvelope(provenance, result)
	if err != nil {
		fmt.Fprintln(stderr, "operatorcensus: could not encode the census result:", err)
		return 1
	}
	if _, err := io.WriteString(stdout, output); err != nil {
		fmt.Fprintln(stderr, "operatorcensus: could not write stdout:", err)
		return 1
	}
	return 0
}
