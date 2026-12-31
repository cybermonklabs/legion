package config

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/fold"
)

const (
	generationSettingsMessage = "broker: runtime settings that only one of the two mounted policy generations uses are left out of the other"
	activeAloneMessage        = "broker: the candidate policy could not be read, so runtime settings the active policy turns off are left out of it, whether or not the candidate uses them"
	generationEntriesMessage  = "broker: entries of an account or secret that only one of the two mounted policy generations lists are left out of the other"
)

// ErrCandidate is a mounted candidate that does not load beside an active generation that does.
var ErrCandidate = errors.New("the candidate policy of BROKER_CANDIDATE_PROFILES_FILE, checked as this broker's own")

// pairedSettings are runtime settings that Load refuses beside a policy setting that turns them
// off. used reports whether a generation's own policy settings use them.
type pairedSettings struct {
	settings []string
	used     func(getenv func(string) string) bool
}

func pairings() []pairedSettings {
	paired := []pairedSettings{
		{
			slices.Concat(signInOffRefuses, JudgeSettings, []string{judgeModelProtocolSetting, judgeModelAccountSetting}),
			func(getenv func(string) string) bool { return getenv(signInSwitchSetting) != signInOffValue },
		},
		{
			[]string{"BROKER_PROJECT_ACCESS_TOKEN_FILE", "BROKER_HOLD_REQUIRES_DEADLINE", "BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", judgeDispatchCheckSetting},
			func(getenv func(string) string) bool { return projectAccessURL(getenv) != "" },
		},
		{[]string{privateUpstreamSetting}, func(getenv func(string) string) bool { return getenv("BROKER_PROFILES_FILE") != "" }},
	}
	for _, backend := range backends.All() {
		paired = append(paired, pairedSettings{backend.OpenVariables(), func(getenv func(string) string) bool { return secretsStoreName(getenv) == backend.Name() }})
	}
	return paired
}

// candidateAuthority names, for each setting of the proxy's certificate authority, the one that
// gives the next generation its own. A pool whose policy names hosts and a mounted intermediate each
// sign for one generation's hosts, so a candidate that binds others needs one apart.
var candidateAuthority = map[string]string{
	"BROKER_PROXY_CA_POOL":        "BROKER_CANDIDATE_PROXY_CA_POOL",
	"BROKER_AIRLOCK_CA_CERT_FILE": "BROKER_CANDIDATE_AIRLOCK_CA_CERT_FILE",
	"BROKER_AIRLOCK_CA_KEY_FILE":  "BROKER_CANDIDATE_AIRLOCK_CA_KEY_FILE",
}

// candidateAuthorityFault is why the next generation cannot sign from the authority the deployment
// gives it, nil where it can: one process signs both generations from pools or both from mounted
// files.
func candidateAuthorityFault(getenv func(string) string) error {
	set := func(name string) bool { return strings.TrimSpace(getenv(name)) != "" }
	pools, certificate, key := set("BROKER_PROXY_CA_POOL"), set("BROKER_CANDIDATE_AIRLOCK_CA_CERT_FILE"), set("BROKER_CANDIDATE_AIRLOCK_CA_KEY_FILE")
	switch {
	case certificate != key:
		return errors.New("BROKER_CANDIDATE_AIRLOCK_CA_CERT_FILE and BROKER_CANDIDATE_AIRLOCK_CA_KEY_FILE are one pair: set both or neither")
	case certificate && pools:
		return errors.New("BROKER_CANDIDATE_AIRLOCK_CA_CERT_FILE and BROKER_CANDIDATE_AIRLOCK_CA_KEY_FILE are set beside BROKER_PROXY_CA_POOL: give the candidate BROKER_CANDIDATE_PROXY_CA_POOL")
	case set("BROKER_CANDIDATE_PROXY_CA_POOL") && !pools:
		return errors.New("BROKER_CANDIDATE_PROXY_CA_POOL is set without BROKER_PROXY_CA_POOL: give the candidate BROKER_CANDIDATE_AIRLOCK_CA_CERT_FILE and BROKER_CANDIDATE_AIRLOCK_CA_KEY_FILE")
	}
	return nil
}

// boundEntries are the runtime settings each of whose entries is about one account or secret that a
// policy setting, listedIn, must list. subject is that part of an entry.
var boundEntries = []struct {
	setting, listedIn string
	subject           func(entry string) string
}{
	{"BROKER_VM_PROJECTS", "BROKER_VM_SERVICES", firstPart},
	{"BROKER_VM_INSTANCES", "BROKER_VM_SERVICES", firstPart},
	{"BROKER_VM_EXCHANGE_ACCOUNTS", "BROKER_VM_SERVICES", firstPart},
	{"BROKER_VM_EXCHANGE_JOB_ACCOUNTS", "BROKER_VM_SERVICES", firstPart},
	{"BROKER_SERVICE_ACCOUNT_MINT_SOURCES", "BROKER_SERVICE_ACCOUNT_SECRETS", firstPart},
	{"BROKER_POD_OPERATORS", "BROKER_SERVICE_LOGINS", lastPart},
	{"BROKER_RESTRICTED_POD_SERVICES", "BROKER_SERVICE_LOGINS", lastPart},
}

func firstPart(entry string) string {
	first, _, _ := strings.Cut(entry, "=")
	return first
}

func lastPart(entry string) string { return entry[strings.LastIndexByte(entry, '=')+1:] }

func ownEntries(own, other func(string) string) (getenv func(string) string, settings []string) {
	lists := func(getenv func(string) string, setting, subject string) bool {
		return slices.ContainsFunc(strings.Fields(getenv(setting)), func(entry string) bool {
			return slices.Contains(strings.Split(entry, "="), subject)
		})
	}
	kept := map[string]string{}
	for _, bound := range boundEntries {
		entries := strings.Fields(own(bound.setting))
		held := slices.DeleteFunc(slices.Clone(entries), func(entry string) bool {
			subject := bound.subject(entry)
			return !lists(own, bound.listedIn, subject) && (other == nil || lists(other, bound.listedIn, subject))
		})
		if len(held) < len(entries) {
			kept[bound.setting], settings = strings.Join(held, " "), append(settings, bound.setting)
		}
	}
	entries := strings.Fields(own(exchangeIntrospectorsSetting))
	held := slices.DeleteFunc(entries, func(entry string) bool {
		subject, readers, bound := strings.Cut(entry, "=")
		if other == nil && (!bound || readers == "") {
			return false
		}
		account, err := introspectorAccount(exchangeIntrospectorsSetting, entry, subject)
		if err != nil {
			return false
		}
		var setting string
		switch account.Kind {
		case "aws":
			setting = "BROKER_AWS_MACHINE_ROLES"
		case google.Kind:
			setting = "BROKER_VM_SERVICES"
		default:
			return false
		}
		return !listsMachine(own, setting, account) && (other == nil || listsMachine(other, setting, account))
	})
	if len(held) < len(entries) {
		kept[exchangeIntrospectorsSetting] = strings.Join(held, " ")
		settings = append(settings, exchangeIntrospectorsSetting)
	}
	return func(name string) string {
		if value, split := kept[name]; split {
			return value
		}
		return own(name)
	}, settings
}

func listsMachine(getenv func(string) string, setting string, account identity.Account) bool {
	if account.Kind == google.Kind && firstPart(strings.TrimSpace(getenv("BROKER_ACTOR_PILOT"))) == account.Address {
		return true
	}
	return slices.ContainsFunc(strings.Fields(getenv(setting)), func(entry string) bool {
		_, address, _ := strings.Cut(entry, "=")
		return address == account.Address
	})
}

func awsGenerationMachines(getenv func(string) string) *boot.Settings {
	if strings.TrimSpace(getenv("BROKER_AWS_MACHINE_ROLES")) == "" {
		return nil
	}
	settings, err := boot.Load(func(name string) string {
		switch name {
		case "BROKER_AWS_MACHINE_ROLES", "BROKER_AWS_OIDC_ISSUER", "BROKER_AWS_OIDC_AUDIENCE":
			return getenv(name)
		}
		return ""
	})
	if err != nil || len(settings.MachineServices()) == 0 {
		return nil
	}
	return &settings
}

// LoadGenerations loads the policy generation this deployment serves and, where
// BROKER_CANDIDATE_PROFILES_FILE names one, the next: the whole configuration under the candidate's
// profiles file and candidateSettings, the policy settings of
// BROKER_CANDIDATE_POLICY_SETTINGS_FILE, or this broker's own for nil. candidate is nil for none.
//
// One environment serves both, so a rollout that turns sign-in or the project checks on or off, or
// moves the secrets to another store, sets runtime settings that only one generation uses. Each
// Config is loaded without those that its own policy settings turn off and the other's use, so
// neither load refuses them and no later code reads one its own policy turned off. A setting that
// neither generation uses is refused, as Load refuses it where no candidate is mounted. Which
// private destinations a generation uses is in its profiles file, which Load does not read: the
// caller keeps those with UpstreamsOf. The candidate's Config holds its own certificate authority
// where the deployment gives it one (candidateAuthority), and otherwise this broker's. Each Config
// holds the entries of its own generation's accounts and secrets, including which other accounts
// can read back its machines' tokens. The process's AWS issuer and audience can serve either
// generation's machines, so the settings check sees both lists of AWS roles.
// Each machine declaration is checked separately for partitioning so a malformed candidate entry
// does not hide a machine declared in a valid entry beside it.
//
// An error that is ErrCandidate comes with active loaded, so the broker can serve it and hold
// nothing. Any other error is active's own, with no Config.
func LoadGenerations(getenv func(string) string, candidateSettings map[string]string) (active Config, candidate *Config, err error) {
	candidateProfiles := strings.TrimSpace(getenv("BROKER_CANDIDATE_PROFILES_FILE"))
	if candidateProfiles == "" {
		active, err = Load(getenv)
		return active, nil, err
	}
	next := func(name string) string {
		if name == "BROKER_PROFILES_FILE" {
			return candidateProfiles
		}
		// The prefix is cut in two: cipher-refgen reads a literal that is one setting's name as a setting.
		if own, broker := strings.CutPrefix(name, "BROKER_"); broker && strings.HasPrefix(own, "CANDIDATE_") {
			return ""
		}
		if own, has := candidateAuthority[name]; has && strings.TrimSpace(getenv(own)) != "" {
			return getenv(own)
		}
		if value, named := candidateSettings[name]; named {
			return value
		}
		return getenv(name)
	}
	activeAWS := awsGenerationMachines(getenv)
	candidateAWS := awsGenerationMachines(next)
	served, servedWithout := ownEntries(getenv, next)
	prepared, preparedWithout := ownEntries(next, getenv)
	activeOut, candidateOut := turnedOff(getenv, next), turnedOff(next, getenv)
	if active, err = load(without(served, activeOut), loadOptions{otherAWSMachines: candidateAWS}); err != nil {
		// What a candidate that does not load would use is unknown: one that misspells its store uses
		// no store's settings. So a setting active turns off is then no proof of a wrong deployment.
		_, unsound := load(without(prepared, turnedOff(next, nil)), loadOptions{otherAWSMachines: activeAWS})
		if unsound == nil {
			return Config{}, nil, err
		}
		fallback := loadOptions{
			otherAWSMachines:   candidateAWS,
			allowUnusedAWSOIDC: strings.TrimSpace(next("BROKER_AWS_MACHINE_ROLES")) != "",
		}
		if active, err = loadActive(served, servedWithout, fallback); err != nil {
			return Config{}, nil, err
		}
		return active, nil, fmt.Errorf("%w: %w", ErrCandidate, unsound)
	}
	if len(activeOut)+len(candidateOut) > 0 {
		slog.Info(generationSettingsMessage, "active_without", activeOut, "candidate_without", candidateOut)
	}
	if len(servedWithout)+len(preparedWithout) > 0 {
		slog.Info(generationEntriesMessage, "active", servedWithout, "candidate", preparedWithout)
	}
	if err := candidateAuthorityFault(getenv); err != nil {
		return active, nil, fmt.Errorf("%w: %w", ErrCandidate, err)
	}
	held, err := load(without(prepared, candidateOut), loadOptions{otherAWSMachines: activeAWS})
	if err != nil {
		return active, nil, fmt.Errorf("%w: %w", ErrCandidate, err)
	}
	return active, &held, nil
}

// LoadActive loads the generation this deployment serves beside a mounted candidate whose policy
// settings cannot be read. Nothing then says which runtime settings and entries the candidate uses,
// so it leaves out every setting that active's own policy settings turn off and every entry of an
// account or secret they do not list. It accepts a valid unused AWS issuer and audience for the
// candidate. The caller refuses or logs the candidate itself. Where no candidate is mounted it is
// Load, which refuses unused settings.
func LoadActive(getenv func(string) string) (Config, error) {
	if strings.TrimSpace(getenv("BROKER_CANDIDATE_PROFILES_FILE")) == "" {
		return Load(getenv)
	}
	own, entries := ownEntries(getenv, nil)
	return loadActive(own, entries, loadOptions{allowUnusedAWSOIDC: true})
}

func loadActive(getenv func(string) string, entries []string, options loadOptions) (Config, error) {
	out := turnedOff(getenv, nil)
	active, err := load(without(getenv, out), options)
	if err != nil {
		return Config{}, err
	}
	if len(out)+len(entries) > 0 {
		slog.Info(activeAloneMessage, "active_without", out, "active_without_entries_of", entries)
	}
	return active, nil
}

// UpstreamsOf is upstreams without each private destination that other's dpop blocks bind and own's
// do not, for the generation of own beside the generation of other. ProxyMintedRules refuses a
// destination no dpop block binds, so one that neither binds stays, to be refused.
func UpstreamsOf(own, other proxyrules.Rules, upstreams []PrivateUpstream) []PrivateUpstream {
	return slices.DeleteFunc(slices.Clone(upstreams), func(upstream PrivateUpstream) bool {
		return !bindsUpstream(own, upstream) && bindsUpstream(other, upstream)
	})
}

// UpstreamsOfActive is upstreams without each private destination that active's dpop blocks do not
// bind, for an active generation beside a mounted candidate whose profiles file cannot be read.
func UpstreamsOfActive(active proxyrules.Rules, upstreams []PrivateUpstream) []PrivateUpstream {
	return slices.DeleteFunc(slices.Clone(upstreams), func(upstream PrivateUpstream) bool {
		return !bindsUpstream(active, upstream)
	})
}

func bindsUpstream(rules proxyrules.Rules, upstream PrivateUpstream) bool {
	return slices.ContainsFunc(rules.Names, func(entry proxyrules.Binding) bool {
		return entry.Inline != nil && entry.Way == proxyrules.WayDPoP && len(entry.Inline.Hosts) > 0 && fold.ASCII(entry.Inline.Hosts[0]) == upstream.Host
	})
}

// turnedOff is each paired setting set in own that own's policy settings turn off and other's use.
// A nil other is a generation that cannot be read, which may use any of them.
func turnedOff(own, other func(string) string) []string {
	names := []string{}
	for _, pair := range pairings() {
		if pair.used(own) || other != nil && !pair.used(other) {
			continue
		}
		for _, name := range pair.settings {
			if own(name) != "" {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return names
}

func without(getenv func(string) string, names []string) func(string) string {
	return func(name string) string {
		if slices.Contains(names, name) {
			return ""
		}
		return getenv(name)
	}
}
