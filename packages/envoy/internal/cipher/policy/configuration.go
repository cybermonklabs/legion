package policy

import (
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// DescriptorVersion is the version of the descriptor's member set (Configuration), the
// descriptor_version every descriptor carries. A change of the members, of a member's JSON type or
// of what a member means is a new version. A reader reads each version from 1 through this one
// (Inputs, DescriptorOf).
//
// Version 3 holds version 2's members but the two lists of the github_app field
// (membersRemoved). It is the version of a converted revision and of the one that converts: such a
// revision decides a GitHub App credential from the policy store, where every version before it
// decides every credential from its tags and the profiles file, and one name must not be answered
// from two inputs by two processes of one profile generation. A store that has not converted keeps
// its rules and so its version (CandidateDescriptorVersion), whatever build serves it.
const DescriptorVersion = 3

// unconvertedDescriptorVersion is the version of a revision that has not converted: the last one
// before the policy store. A build of either side of the conversion computes one digest at it, so
// both serve such a revision during a roll.
const unconvertedDescriptorVersion = 2

// CandidateDescriptorVersion is the descriptor version of the revision a load commits over a head
// of another profile generation, or over none (head 0): DescriptorVersion where the head has
// converted or the load's profiles file converts it (Profiles.ConvertsPolicy), and the version
// before the policy store otherwise, so a routine raise of an unconverted store writes what the
// build before this one writes. A load over a head of its own generation is not asked: it serves
// that head at the head's own version (DescriptorVersionOver).
//
// Only a converted revision is of version 3, so the head's version says whether the store has
// converted. The load holds the two to each other: a version-3 head whose store records no
// conversion and holds no row is refused (ErrHeadConversionUnrecorded), and never served from the
// tags.
func CandidateDescriptorVersion(head int, converts bool) int {
	if head >= DescriptorVersion || converts {
		return DescriptorVersion
	}
	return unconvertedDescriptorVersion
}

// DescriptorVersionOver is the descriptor version at which a policy of profile generation generation
// is served, committed or prepared under head: head's own where head is of that generation, since only
// a raise converts, so a build beside the one that wrote head computes the digest it computed, and
// CandidateDescriptorVersion's under every other head. converts is whether the policy's profiles file
// converts the store (Profiles.ConvertsPolicy). A head of a version this build cannot read is no head
// it can serve, so its version is not taken, and no digest of this build is that head's.
//
// A digest is compared with head's at this version and no other: at another, the digest of the very
// policy head was committed from differs from head's.
func DescriptorVersionOver(head policyrev.Head, generation int64, converts bool) int {
	if head.Revision != 0 && head.ProfileGeneration == generation && head.DescriptorVersion >= 1 && head.DescriptorVersion <= DescriptorVersion {
		return head.DescriptorVersion
	}
	return CandidateDescriptorVersion(head.DescriptorVersion, converts)
}

// membersAdded is the descriptor version that added each member later than version 1: a
// descriptor of an earlier version holds every member but these.
var membersAdded = map[string]int{"azure_login_secret": 2}

// membersRemoved is the descriptor version that removed each member a version before it held: a
// descriptor of that version or a later one holds none of these. Configuration keeps each such
// member, so a reader still recomputes a descriptor of the versions that held it, the version-2
// head a deployment converts from among them (Inputs).
var membersRemoved = map[string]int{"github_app_field_requesters": 3, "github_app_field_secrets": 3}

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
//   - key_selection (string): the store's key name or ARN, or the 1Password vault's id
//     (secretstore.Config.KeySelection), "" for the memory store;
//   - registered_services (array of strings): the service-name set, BROKER_SERVICES' services
//     and the identity providers' service bindings (BROKER_VM_SERVICES');
//   - service_accounts (object of strings): BROKER_SERVICE_ACCOUNT_SECRETS;
//   - azure_login_secret (string, from descriptor version 2): BROKER_AZURE_LOGIN_SECRET, "" for
//     none, which decides which azure-login releases need a person's approval;
//   - project_checks (boolean): whether BROKER_PROJECT_ACCESS_URL configures the project check;
//   - uppercase_names_off (boolean): BROKER_UPPERCASE_NAMES, its default resolved;
//   - service_enrollers (object of strings): BROKER_SERVICE_ENROLLERS, each enroller service to
//     its pod services' names, sorted and joined by one space;
//   - signin_off (boolean): BROKER_SIGNIN;
//   - github_app_field_off (boolean): BROKER_GITHUB_APP_FIELD;
//   - github_app_field_requesters and github_app_field_secrets (arrays of strings, through
//     descriptor version 2): BROKER_GITHUB_APP_FIELD_REQUESTERS and
//     BROKER_GITHUB_APP_FIELD_SECRETS, which a version-3 descriptor does not hold.
//
// Out of it, by design: the profiles file, which has its own digest; the memory store's file path,
// which locates values rather than defining policy; the database, the directory and project
// clients, their credentials and their answers (fact providers); the limits, the log, callbacks,
// counters, the clock and every timestamp (runtime); Chain, Replay, Subjects, Exchange,
// PodOperators, Audience, EdgeAudience, Skew and the concrete ServicesByAccount attribution, which
// keep their own identity and rollout rules; and every credential and minting setting. No
// credential, client, Go pointer or local value availability is a member.
//
// A setting that config.Config holds only through this descriptor (Config.PolicyConfiguration)
// is documented on its field, where the broker's configuration reference reads it
// (cmd/cipher-refgen).
type Configuration struct {
	StoreProvider      string   `json:"store_provider"`
	Prefix             string   `json:"prefix"`
	SecondPrefix       string   `json:"second_prefix"`
	SourcePrefix       string   `json:"source_prefix"`
	SecondSourcePrefix string   `json:"second_source_prefix"`
	KeySelection       string   `json:"key_selection"`
	RegisteredServices []string `json:"registered_services"`
	// BROKER_SERVICE_ACCOUNT_SECRETS: the one Google service account each google-service-account
	// agent secret mints an access token for, and each anthropic-federation agent secret mints
	// the identity token of for Anthropic's token exchange, whitespace-separated
	// <SECRET NAME>=<account email> entries, such as
	// GCP_ADMIN=gcp-admin@example-project.iam.gserviceaccount.com. The name is the stored secret's
	// agent-secret name, uppercase or dotted (DEV_PERSON, GCP_ADMIN), never a profile's: a profile
	// of a bound secret mints under its source's binding, whatever its own name. It is not that
	// secret's store id or its slug, and each secret is named at most once; the account is a
	// user-managed Google service account, <account id>@<project id>.iam.gserviceaccount.com in
	// lowercase, held to secrets.ValidServiceAccountEmail, the minter's own rule, so no binding
	// can ever name an address the minter would refuse. A Google-managed service agent is
	// refused here as it is in BROKER_VM_SERVICES: Google's own services run as those accounts
	// and the broker must not be able to impersonate one. One account may be bound to two
	// secrets, since only the secret's name is the key.
	//
	// This setting, and not a secret's stored value, is what chooses the account a
	// google-service-account or anthropic-federation secret mints for
	// (secrets.GoogleServiceAccount.Accounts and secrets.AnthropicFederation.Accounts, which the
	// broker fills from it): the broker holds roles/iam.serviceAccountTokenCreator on every
	// account bound here, so a stored value alone choosing the account would let whoever may
	// create an agent secret store another person's service account in a secret of their own,
	// list themselves among its requesters and mint that person's token. A mint happens only
	// where this binding and the stored value name the same account; either missing or the two
	// disagreeing is refused before any call reaches Google.
	//
	// Unset, no secret is bound and every google-service-account and anthropic-federation mint is
	// refused with secrets.ErrMintNotBound, logged class=binding, so no stored value alone ever
	// mints. Nothing else needs it: a broker with no binding still boots and still serves every
	// other type. The policy loader reads it as well, for one rule: a secret bound to a
	// dev-<name> account is one person's own, so it may list no registered service among its
	// requesters.
	ServiceAccounts map[string]string `json:"service_accounts"`
	// BROKER_AZURE_LOGIN_SECRET: the one agent-secret name allowed to release the broker's Azure
	// projected token, for example AZURE_LOGIN. Empty (the default) releases that token to no
	// secret. Must be an agent-secret name, uppercase or dotted, not its store id or slug. It
	// names the stored secret, never a profile: a profile of that secret releases the token under
	// its own name too, and the cluster's API gets no call for either. That secret or profile must
	// be human tier in the policy snapshot checked for each release, with a person's approval
	// recorded for that name in its grant; retagged to agent tier, or under an automatic grant, it
	// releases no token. Another secret with type=azure-login, or a profile of one, never gets the
	// projected token: it mints its own ServiceAccount's token while BROKER_AZURE_ISSUER is set,
	// and is refused while it is not.
	AzureLoginSecret string `json:"azure_login_secret"`
	ProjectChecks    bool   `json:"project_checks"`
	// BROKER_UPPERCASE_NAMES: on (the default) or off; any other value refuses the start, a padded
	// or capitalized one included. On, the broker serves the uppercase names, such as
	// TYPESAFE_API_KEY, beside the dotted ones, such as typesafe.acme, as a deployment does while
	// its names move. Off, each policy load refuses, name-malformed, each stored secret of an
	// uppercase name and each profile of the profiles file of one, so the broker serves dotted
	// names alone; each one left counts in broker_unservable_secrets, so turn it off once the
	// store and the file hold no uppercase name. The settings that name a secret
	// (BROKER_AZURE_LOGIN_SECRET, BROKER_SERVICE_ACCOUNT_SECRETS)
	// take a name of either form whatever this says: one that names a refused secret names a
	// secret the broker serves to nobody.
	UppercaseNamesOff bool              `json:"uppercase_names_off"`
	ServiceEnrollers  map[string]string `json:"service_enrollers"`
	// BROKER_SIGNIN: unset, or exactly off, which turns the broker's person sign-in off. Unset,
	// the broker signs people in to its approval page through BROKER_SIGNIN_ISSUER,
	// BROKER_SIGNIN_CLIENT_ID, BROKER_SIGNIN_CLIENT_SECRET_FILE and BROKER_SIGNIN_DOMAIN. off is
	// a broker that signs nobody in, for a deployment whose way of signing people in is not
	// settled yet: it needs none of those settings and serves no approval page (every route under
	// /approve and /signin/ is a 404), and a request naming a secret whose answer would be a
	// person's approval — a human-tier secret, another person's agent-tier secret, one the
	// session's operator withheld from it — is denied at once, its detail naming this setting,
	// rather than left pending for a person who cannot come. Of the requests a broker with sign-in
	// on left or leaves pending, the next sweep of a pod at the committed policy head expires the
	// overdue ones first, then denies the rest whose signed record verifies for this broker.
	// What the policy grants at once (a
	// person's own or a shared agent-tier secret for their sessions, a service's own secret for
	// its pods) is granted as with sign-in on, and a machine login, which a person decides on
	// Dispatch's page, is unchanged. off refuses to start beside any BROKER_SIGNIN_* setting,
	// naming the ones set, and beside the model judge, which decides only a request that waits
	// for a person; any other value refuses naming it.
	SignInOff bool `json:"signin_off"`
	// BROKER_GITHUB_APP_FIELD: off turns off the answer to the github_app field that an
	// agent-secrets of a release before --target sends with --github-owner, --github-repo,
	// --github-read-only and --github-token (requests.ErrGitHubAppFieldRefused): the field is
	// then refused 400 GITHUB_APP_FIELD_REMOVED. Unset (or empty), the broker answers it. While the
	// served store is unconverted (Set.Unconverted), it answers as its two lists allow
	// (BROKER_GITHUB_APP_FIELD_REQUESTERS, BROKER_GITHUB_APP_FIELD_SECRETS), as the release before
	// this one did; once the store has converted, as the app-field policies of the stored
	// github-app secret the old body names allow. Either way, for the stored github-app secret the
	// old body names, it serves the profile of that secret the profiles file grants the caller at
	// once, narrowed to the body's account and repositories,
	// minted in the released installations form and handed over outside the airlock. Set it to off
	// once no released client sends the field (the broker logs each answer,
	// requests.GitHubAppFieldAnsweredMessage). Any other value refuses the start, naming the
	// setting and the value.
	GitHubAppFieldOff bool `json:"github_app_field_off"`
	// BROKER_GITHUB_APP_FIELD_REQUESTERS: the services and people the github_app field is answered
	// for, separated by commas or spaces, each a registered service's name or a person's
	// lowercase email.
	//
	// While the served store is unconverted, the broker reads it at every answer, as the release
	// before this one did (requests.Machine.GitHubAppFieldRequesters). Unset, the broker answers no
	// service at all, so a deployment's own value is what turns the answer on for its pods. A
	// person asking for their own App, which the secret's owner tag names, is answered beside this
	// list. Every other requester is refused 400 GITHUB_APP_FIELD_REMOVED, whatever the profiles
	// file would grant it: a profile with no requesters list is granted to every agent-tier
	// caller, and the old body hands over a real token outside the airlock, which such a caller's
	// own --target request never gets. It is a member of the descriptors through version 2
	// (membersRemoved), so changing it changes an unconverted head's configuration digest, and so
	// needs a raise of the profiles generation, as it did before.
	//
	// The conversion of the GitHub App credentials, at the load whose profiles file asks for it
	// (Profiles.ConvertsPolicy), writes an app-field permit for each of these requesters on each
	// App BROKER_GITHUB_APP_FIELD_SECRETS names. No decision of a converted store reads it, it
	// moves no version-3 digest, and after the conversion an owner adds or withdraws such a permit
	// with agent-secrets policy propose.
	GitHubAppFieldRequesters []string `json:"github_app_field_requesters"`
	// BROKER_GITHUB_APP_FIELD_SECRETS: the stored github-app secrets whose release the github_app
	// field hands over outside the airlock, separated by commas or spaces, each an agent-secret
	// name, uppercase or dotted, such as EXAMPLE_APP.
	//
	// While the served store is unconverted, the broker reads it at every answer, as the release
	// before this one did (requests.Machine.GitHubAppFieldSecrets). Unset, the broker names none,
	// so it answers the field for no secret. The field's answer removes the profile's proxy block,
	// so this setting, and not the requester list, is what says which App may leave the airlock at
	// all. It is held in the descriptors through version 2, as BROKER_GITHUB_APP_FIELD_REQUESTERS is.
	//
	// The conversion writes app-field permits on each App it names: one for each requester
	// BROKER_GITHUB_APP_FIELD_REQUESTERS names, and one for the person the App's owner tag names.
	// Unset, the conversion writes none, and a converted store answers the field for no App until
	// an owner proposes such a permit. No decision of a converted store reads it.
	GitHubAppFieldSecrets []string `json:"github_app_field_secrets"`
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

// Inputs is c's canonical inputs as a descriptor of version holds them, each member by name and
// its value as RFC 8785 JSON: c.Resolved() as CanonicalMembers writes it, without the members a
// later version added (membersAdded) and without those this version or an earlier one removed
// (membersRemoved). version is from 1 through DescriptorVersion.
func (c Configuration) Inputs(version int) (map[string]jsontext.Value, error) {
	if version < 1 || version > DescriptorVersion {
		return nil, fmt.Errorf("descriptor version %d is not one from 1 through %d", version, DescriptorVersion)
	}
	members, err := CanonicalMembers(c.Resolved())
	if err != nil {
		return nil, err
	}
	for name, added := range membersAdded {
		if version < added {
			delete(members, name)
		}
	}
	for name, removed := range membersRemoved {
		if version >= removed {
			delete(members, name)
		}
	}
	return members, nil
}

// DescriptorOf is the one function that writes the configuration's identity at a descriptor
// version: the RFC 8785 object {"descriptor_version": version, "inputs": c.Inputs(version)}
// (CanonicalJSON) and its digest, sha256: and the hex SHA-256 of those bytes. A reader of a
// descriptor file recomputes its digest at the file's own version.
func (c Configuration) DescriptorOf(version int) ([]byte, string, error) {
	inputs, err := c.Inputs(version)
	if err != nil {
		return nil, "", err
	}
	return CanonicalDigest(struct {
		Version int                       `json:"descriptor_version"`
		Inputs  map[string]jsontext.Value `json:"inputs"`
	}{version, inputs})
}

// Descriptor is c's identity at DescriptorVersion (DescriptorOf), the one the boot and every
// producer write.
func (c Configuration) Descriptor() ([]byte, string, error) {
	return c.DescriptorOf(DescriptorVersion)
}
