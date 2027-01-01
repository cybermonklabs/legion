package config

import (
	"fmt"
	"net/url"
	"strings"

	"gopkg.in/yaml.v3"
)

const callerRecordsKey = "caller_records"

// CallerRecordsConfig is where the daemon writes its project's caller record, which the model
// gateway reads for a call's class (caller_records). The block names no runtime: the daemon keeps the
// record for the runtime that tells it its callers. Issuer is the exact iss of the projected
// ServiceAccount tokens of the project's pods. Kubeconfig and Context reach the record's cluster;
// with no kubeconfig the daemon uses its own in-cluster credentials, whatever cluster
// runtime.kubernetes.kubeconfig names for the pods. Where the file sets no block,
// Config.CallerRecords is nil and the daemon reads and writes no record: the gateway stops counting
// the record's entries a few minutes after its last write.
type CallerRecordsConfig struct {
	Issuer     string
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
