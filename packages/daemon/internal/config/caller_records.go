package config

import (
	"fmt"
	"net/url"
	"strings"

	"gopkg.in/yaml.v3"
)

// callerRecordsKey is the top-level block of the caller record. It names no runtime: the daemon
// keeps the record for whichever runtime tells it its callers (runtime.CallerSource), the Sandbox
// runtime's pods now and the actor runtime's actors later. The record's namespace is fixed
// (callerrecord.Namespace) and its name comes from the project (callerrecord.ObjectName), since the
// gateway reads that object alone, so the block names neither.
const callerRecordsKey = "caller_records"

// CallerRecordsConfig is where the daemon writes its project's caller record, which the model
// gateway reads for a call's class (caller_records). Where the file sets no block,
// Config.CallerRecords is nil and the daemon reads and writes no record: the gateway stops counting
// the record's entries a few minutes after its last write.
type CallerRecordsConfig struct {
	// Issuer is the exact iss of the tokens the project's callers present: the projected
	// ServiceAccount tokens of its pods.
	Issuer string
	// Kubeconfig and Context reach the records' cluster; with no kubeconfig the daemon uses its own
	// in-cluster credentials, whatever cluster runtime.kubernetes.kubeconfig names for the pods.
	Kubeconfig string
	Context    string
}

func readCallerRecords(value *yaml.Node, key string) (*CallerRecordsConfig, error) {
	if value == nil || value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, callerRecordsKey)
	if err != nil {
		return nil, err
	}
	settled := &CallerRecordsConfig{}
	if settled.Issuer, err = requiredString(fields["issuer"], key+".issuer",
		": it is the iss of the pods' own ServiceAccount tokens, which the deployment knows and the daemon does not derive"); err != nil {
		return nil, err
	}
	if err := checkCallerIssuer(key+".issuer", settled.Issuer); err != nil {
		return nil, err
	}
	if settled.Kubeconfig, err = optionalString(fields["kubeconfig"], key+".kubeconfig"); err != nil {
		return nil, err
	}
	if settled.Context, err = optionalString(fields["context"], key+".context"); err != nil {
		return nil, err
	}
	if settled.Context != "" && settled.Kubeconfig == "" {
		return nil, fmt.Errorf("%s.context names a kubeconfig context, so it requires %s.kubeconfig", key, key)
	}
	return settled, nil
}

// checkCallerIssuer refuses an issuer that no token's iss can equal: a caller record's issuer must
// be the token's iss to the byte, and a Kubernetes cluster's issuer is an https URL with a host.
func checkCallerIssuer(key, issuer string) error {
	parsed, err := url.Parse(issuer)
	switch {
	case strings.TrimSpace(issuer) != issuer:
		return fmt.Errorf("%s %q carries leading or trailing whitespace, which no token's iss holds", key, issuer)
	case err != nil:
		return fmt.Errorf("%s %q is not a URL: %w", key, issuer, err)
	case parsed.Scheme != "https" || parsed.Host == "":
		return fmt.Errorf("%s %q is not an https URL with a host, as a cluster's token issuer is", key, issuer)
	case parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "":
		return fmt.Errorf("%s %q carries a user, a query or a fragment, which an OpenID issuer may not", key, issuer)
	}
	return nil
}

// resolveCallerRecords is the block as the daemon reads it: its kubeconfig resolved against the
// directory of the file that set it.
func resolveCallerRecords(block *CallerRecordsConfig, configDir string) *CallerRecordsConfig {
	if block == nil {
		return nil
	}
	resolved := *block
	if resolved.Kubeconfig != "" {
		resolved.Kubeconfig = underConfig(resolved.Kubeconfig, configDir)
	}
	return &resolved
}
