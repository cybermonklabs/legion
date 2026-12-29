package census

import (
	"flag"
	"os"
)

// RequestFlags are the flags from which a command takes a census request, but for its hub and its
// hold, which each command names in its own way.
type RequestFlags struct {
	kubeconfig, namespace, brokerURL, credentials, serviceAccount, audience string
}

// Define defines the flags on fs and returns their names, each of which the command must be given.
func (f *RequestFlags) Define(fs *flag.FlagSet) []string {
	var names []string
	for _, row := range []struct {
		value       *string
		name, usage string
	}{
		{&f.kubeconfig, "kubeconfig", "the kubeconfig file whose current context is the hub's cluster"},
		{&f.namespace, "census-namespace", "the census CronJob's namespace"},
		{&f.brokerURL, "broker-url", "the broker API URL"},
		{&f.credentials, "credentials-file", "the external-account credentials file"},
		{&f.serviceAccount, "reader-service-account", "the Google census reader service account"},
		{&f.audience, "broker-audience", "the broker ID token audience"},
	} {
		fs.StringVar(row.value, row.name, "", row.usage)
		names = append(names, row.name)
	}
	return names
}

// Request is the request that the parsed flags give, with no hub and no hold, or why they give none.
func (f *RequestFlags) Request() (Request, *Reason) {
	kubeconfig, err := os.ReadFile(f.kubeconfig)
	if err != nil {
		return Request{}, &Reason{Code: ReasonReadFailed, Message: "the explicit kubeconfig file could not be read"}
	}
	credential, err := GoogleReader(f.credentials, f.serviceAccount, f.audience)
	if err != nil {
		return Request{}, &Reason{Code: ReasonInvalidInput, Message: "the explicit Google census reader configuration is invalid"}
	}
	return Request{Kubeconfig: string(kubeconfig), CensusNamespace: f.namespace, BrokerURL: f.brokerURL, Credential: credential}, nil
}
