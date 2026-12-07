package policy

import (
	"maps"
	"slices"
	"strings"
)

// DescriptorVersion is the version of the descriptor's member set (Configuration), the
// descriptor_version every descriptor carries. A change of the members, of a member's JSON type or
// of what a member means is a new version.
const DescriptorVersion = 1

// Configuration is the canonical descriptor of the broker's static policy configuration: the
// options that construct the policy and authorize a grant, evaluated for requester facts already
// validated, each resolved to the value the broker runs with (config.LoadPolicyInputs). Its
// members, their settings and their fixed JSON types, are this inventory:
//
//   - store_provider (string): BROKER_SECRETS_STORE, its default resolved;
//   - prefix (string): BROKER_SECRETS_PREFIX;
//   - second_prefix (string): BROKER_SECRETS_SECOND_PREFIX, "" for none;
//   - source_prefix and second_source_prefix (string): the store's source prefixes for the two
//     (secretstore.Config.SourcePrefixes), the rule by which a grant still authorizes a moved
//     source;
//   - key_selection (string): the store's key name or ARN (secretstore.Config.KeySelection), ""
//     for the memory store;
//   - registered_services (array of strings): the service-name set, BROKER_SERVICES' services
//     and the identity providers' service bindings (BROKER_VM_SERVICES');
//   - service_accounts (object of strings): BROKER_SERVICE_ACCOUNT_SECRETS;
//   - project_checks (boolean): whether BROKER_PROJECT_ACCESS_URL configures the project check;
//   - uppercase_names_off (boolean): BROKER_UPPERCASE_NAMES, its default resolved;
//   - service_enrollers (object of strings): BROKER_SERVICE_ENROLLERS, each enroller service to
//     its pod services' names, sorted and joined by one space;
//   - signin_off (boolean): BROKER_SIGNIN;
//   - github_app_field_off (boolean), github_app_field_requesters and github_app_field_secrets
//     (arrays of strings): BROKER_GITHUB_APP_FIELD and its two lists.
//
// Out of it, by design: the profiles file, which has its own digest; the memory store's file path,
// which locates values rather than defining policy; the database, the directory and project
// clients, their credentials and their answers (fact providers); the limits, the log, callbacks,
// counters, the clock and every timestamp (runtime); Chain, Replay, Subjects, Exchange,
// PodOperators, Audience, EdgeAudience, Skew and the concrete ServicesByAccount attribution, which
// keep their own identity and rollout rules; and every credential and minting setting. No
// credential, client, Go pointer or local value availability is a member.
type Configuration struct {
	StoreProvider            string            `json:"store_provider"`
	Prefix                   string            `json:"prefix"`
	SecondPrefix             string            `json:"second_prefix"`
	SourcePrefix             string            `json:"source_prefix"`
	SecondSourcePrefix       string            `json:"second_source_prefix"`
	KeySelection             string            `json:"key_selection"`
	RegisteredServices       []string          `json:"registered_services"`
	ServiceAccounts          map[string]string `json:"service_accounts"`
	ProjectChecks            bool              `json:"project_checks"`
	UppercaseNamesOff        bool              `json:"uppercase_names_off"`
	ServiceEnrollers         map[string]string `json:"service_enrollers"`
	SignInOff                bool              `json:"signin_off"`
	GitHubAppFieldOff        bool              `json:"github_app_field_off"`
	GitHubAppFieldRequesters []string          `json:"github_app_field_requesters"`
	GitHubAppFieldSecrets    []string          `json:"github_app_field_secrets"`
}

// configurationSet is values sorted and each once, never nil, so an empty set is the empty array.
func configurationSet(values []string) []string {
	out := append([]string{}, values...)
	slices.Sort(out)
	return slices.Compact(out)
}

// Resolved is c with each set-like input in its one representation: arrays sorted and
// deduplicated, each enroller's pod services sorted, deduplicated and joined by one space, and an
// empty array or object present rather than null. It does not change the caller's maps.
func (c Configuration) Resolved() Configuration {
	c.RegisteredServices = configurationSet(c.RegisteredServices)
	c.GitHubAppFieldRequesters = configurationSet(c.GitHubAppFieldRequesters)
	c.GitHubAppFieldSecrets = configurationSet(c.GitHubAppFieldSecrets)
	c.ServiceAccounts = maps.Clone(c.ServiceAccounts)
	if c.ServiceAccounts == nil {
		c.ServiceAccounts = map[string]string{}
	}
	c.ServiceEnrollers = maps.Clone(c.ServiceEnrollers)
	if c.ServiceEnrollers == nil {
		c.ServiceEnrollers = map[string]string{}
	}
	for service, pods := range c.ServiceEnrollers {
		c.ServiceEnrollers[service] = strings.Join(configurationSet(strings.Fields(pods)), " ")
	}
	return c
}

// Descriptor is the one function that writes the configuration's identity: the RFC 8785 object
// {"descriptor_version": DescriptorVersion, "inputs": c.Resolved()} (CanonicalJSON) and its
// digest, sha256: and the hex SHA-256 of those bytes. The boot and every producer use it.
func (c Configuration) Descriptor() ([]byte, string, error) {
	return CanonicalDigest(struct {
		Version int           `json:"descriptor_version"`
		Inputs  Configuration `json:"inputs"`
	}{DescriptorVersion, c.Resolved()})
}
