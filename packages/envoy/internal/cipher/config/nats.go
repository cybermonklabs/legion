package config

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/awssdk"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/workloadsession"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsurl"
)

const NATSAccountVariable = "BROKER_NATS_ACCOUNT"

const GlobalNATSAccount = "$G"

const maxNATSAccountLength = 64

var natsAccountName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func ParseNATSAccount(raw string) (string, error) {
	switch {
	case raw == "":
		return GlobalNATSAccount, nil
	case raw == GlobalNATSAccount:
		return raw, nil
	case raw == natslayout.JetStreamAccount:
		return "", fmt.Errorf("%s names %s, the account a private render keeps JetStream in, where no client may sit: name the account its clients sit in", NATSAccountVariable, natslayout.JetStreamAccount)
	case len(raw) <= maxNATSAccountLength && natsAccountName.MatchString(raw) && !bus.HoldsSeed(raw):
		return raw, nil
	}
	return "", fmt.Errorf("%s must be %s or one subject token of at most %d letters, digits, '_' and '-' that holds no nkey seed; the value it holds is not printed", NATSAccountVariable, GlobalNATSAccount, maxNATSAccountLength)
}

const NATSClickHouseIssuerVariable = "BROKER_NATS_CLICKHOUSE_ISSUER"

func ParseNATSClickHouseIssuer(raw string) (string, error) {
	if raw == "" || nkeys.IsValidPublicAccountKey(raw) {
		return raw, nil
	}
	return "", fmt.Errorf("%s must be the public key of an account key (A and 55 base32 characters with a valid checksum), never its seed; the value it holds is not printed", NATSClickHouseIssuerVariable)
}

// NATSServerNamesVariable names every server of the hub, each as it reports its server_name. The cut of
// a connection whose right has ended counts as done only once each of them has answered.
const NATSServerNamesVariable = "BROKER_NATS_SERVER_NAMES"

func parseNATSServerNames(raw string, services []NATSService) ([]string, error) {
	cuts := slices.ContainsFunc(services, func(entry NATSService) bool { return entry.Kind == NATSConnectionCut })
	switch set := strings.TrimSpace(raw) != ""; {
	case !set && !cuts:
		return nil, nil
	case !set:
		return nil, fmt.Errorf("%s lists a %s entry and %s is not set: the cut of a connection whose right has ended needs both, so name every server of the hub or drop the entry", NATSServicesVariable, NATSConnectionCut, NATSServerNamesVariable)
	case !cuts:
		return nil, fmt.Errorf("%s is set and %s lists no %s entry: the cut of a connection whose right has ended needs both, so list the broker's own account in one or unset the names", NATSServerNamesVariable, NATSServicesVariable, NATSConnectionCut)
	}
	return splitServerNames(NATSServerNamesVariable, raw)
}

func splitServerNames(setting, raw string) ([]string, error) {
	names := strings.Split(raw, ",")
	for index := range names {
		names[index] = strings.TrimSpace(names[index])
		if names[index] == "" || strings.ContainsFunc(names[index], unicode.IsSpace) {
			return nil, fmt.Errorf("%s entry %d is no server name: part the names by commas, each as the hub's server reports its server_name", setting, index+1)
		}
		if slices.Contains(names[:index], names[index]) {
			return nil, fmt.Errorf("%s entry %d names a server that an earlier entry names", setting, index+1)
		}
	}
	return names, nil
}

// NATSWakeReadersVariable names the wake readers that the wake-advisories subscriber's grant enrolls
// (natsgrant.WakeAdvisories), separated by spaces.
const NATSWakeReadersVariable = "BROKER_NATS_WAKE_READERS"

// ParseNATSWakeReaders reads raw, the value of NATSWakeReadersVariable: the wake readers, separated by
// spaces, each a wake reader of one of projects, the hub's Legion projects, or the session watch's
// reader (natsgrant.WakeReaders), and none listed twice. While raw names no reader it refuses a
// wake-advisories entry of services, whose grant would then enroll none. Like
// NATSServerNamesVariable's, its refusals name an entry by its place and do not print it.
func ParseNATSWakeReaders(raw string, projects []string, services []NATSService) ([]string, error) {
	readers := strings.Fields(raw)
	if len(readers) == 0 {
		if index := slices.IndexFunc(services, func(entry NATSService) bool { return entry.Kind == NATSWakeAdvisories }); index >= 0 {
			return nil, fmt.Errorf("%s lists the %s entry %q and %s is unset or empty: name the wake readers that its grant enrolls", NATSServicesVariable, NATSWakeAdvisories, services[index].Text, NATSWakeReadersVariable)
		}
		return nil, nil
	}
	enrollable, err := natsgrant.WakeReaders(projects)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", NATSWakeReadersVariable, err)
	}
	for index, reader := range readers {
		if !slices.Contains(enrollable, reader) {
			return nil, fmt.Errorf("%s entry %d is no wake reader of a project of BROKER_NATS_LEGION_PROJECTS and not the session watch's %s", NATSWakeReadersVariable, index+1, natsgrant.SessionWatchDurable)
		}
		if earlier := slices.Index(readers[:index], reader); earlier >= 0 {
			return nil, fmt.Errorf("%s entry %d names the reader that entry %d names", NATSWakeReadersVariable, index+1, earlier+1)
		}
	}
	return readers, nil
}

// NativeNATSURLsVariable names the new servers, a set of their own beside those of BROKER_NATS_URLS.
const NativeNATSURLsVariable = "BROKER_NATIVE_NATS_URLS"

// parseNativeHubURLs refuses an address that today's list names too. The auth service would else refuse a part
// of today's sign-ins, as those at a server without the new servers' layout.
func parseNativeHubURLs(raw string, todays []string) ([]string, error) {
	urls, err := parseHubURLs(NativeNATSURLsVariable, raw, "BROKER_NATS_SEED_FILE")
	if err != nil {
		return nil, err
	}
	if urls != nil && todays == nil {
		return nil, fmt.Errorf("%s is set, and BROKER_NATS_URLS is not: the auth service answers the new servers beside today's, so name today's too", NativeNATSURLsVariable)
	}
	todays = natsurl.Named(todays)
	for index, entry := range natsurl.Named(urls) {
		if slices.ContainsFunc(todays, func(today string) bool { return hubAddress(today) == hubAddress(entry) }) {
			return nil, fmt.Errorf("%s entry %d is an address of BROKER_NATS_URLS too: name each server in the list of its own set alone", NativeNATSURLsVariable, index+1)
		}
	}
	return urls, nil
}

// NativeNATSServerNamesVariable names every new server, as NATSServerNamesVariable names today's. While it is
// unset and there are new servers, nobody asks them, so what today's answer finishes no cut.
const NativeNATSServerNamesVariable = "BROKER_NATIVE_NATS_SERVER_NAMES"

// parseNativeServerNames refuses a name that today's list holds too. An answer bears no more than the name of its
// server, so one of today's servers would else answer for a new one that nobody heard.
func parseNativeServerNames(raw string, urls, todays []string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if urls == nil {
		return nil, fmt.Errorf("%s is set, and %s is not: the names are those of the new servers, so name their address too or unset the names", NativeNATSServerNamesVariable, NativeNATSURLsVariable)
	}
	if todays == nil {
		return nil, fmt.Errorf("%s is set, and %s is not: the broker cuts connections on both sets or on none, so name today's servers too or unset the names", NativeNATSServerNamesVariable, NATSServerNamesVariable)
	}
	names, err := splitServerNames(NativeNATSServerNamesVariable, raw)
	if err != nil {
		return nil, err
	}
	for index, name := range names {
		if slices.Contains(todays, name) {
			return nil, fmt.Errorf("%s entry %d is a name of %s too: each server of both sets needs a name of its own", NativeNATSServerNamesVariable, index+1, NATSServerNamesVariable)
		}
	}
	return names, nil
}

func hubAddress(entry string) string {
	parsed, err := url.Parse(entry)
	if err != nil {
		return entry
	}
	port := parsed.Port()
	if port == "" {
		port = map[string]string{"ws": "80", "wss": "443"}[parsed.Scheme]
	}
	return net.JoinHostPort(strings.ToLower(parsed.Hostname()), cmp.Or(port, "4222"))
}

func loadNATSCallout(getenv func(string) string, identities boot.Settings) (NATSCallout, error) {
	services, err := ParseNATSServices(getenv(NATSServicesVariable), identities)
	if err != nil {
		return NATSCallout{}, err
	}
	rawAccount := strings.TrimSpace(getenv(NATSAccountVariable))
	account, err := ParseNATSAccount(rawAccount)
	if err != nil {
		return NATSCallout{}, err
	}
	clickHouseIssuer, err := ParseNATSClickHouseIssuer(strings.TrimSpace(getenv(NATSClickHouseIssuerVariable)))
	if err != nil {
		return NATSCallout{}, err
	}
	sessionPaths, err := loadNATSSessionPaths(getenv)
	if err != nil {
		return NATSCallout{}, err
	}
	pathsLetIn, err := loadNATSPathsLetIn(getenv)
	if err != nil {
		return NATSCallout{}, err
	}
	serverNames, err := parseNATSServerNames(getenv(NATSServerNamesVariable), services)
	if err != nil {
		return NATSCallout{}, err
	}
	tokenFile := strings.TrimSpace(getenv(natscred.ServiceTokenFileEnvVar))
	if serverNames != nil && tokenFile == "" {
		return NATSCallout{}, fmt.Errorf("%s and the %s entry of %s have connections cut, and %s is not set: name the file with the broker's own token for the hub, by which it signs in to cut them", NATSServerNamesVariable, NATSConnectionCut, NATSServicesVariable, natscred.ServiceTokenFileEnvVar)
	}
	settings := NATSCallout{
		SeedFile:         strings.TrimSpace(getenv("BROKER_NATS_SEED_FILE")),
		IssuerSeedFile:   strings.TrimSpace(getenv("BROKER_NATS_ISSUER_SEED_FILE")),
		XKeySeedFile:     strings.TrimSpace(getenv("BROKER_NATS_XKEY_SEED_FILE")),
		Services:         services,
		Account:          account,
		ClickHouseIssuer: clickHouseIssuer,
		ServerNames:      serverNames,
		ServiceTokenFile: tokenFile,
		SessionPaths:     sessionPaths,
		PathsLetIn:       pathsLetIn,
	}
	if settings.URLs, err = parseHubURLs("BROKER_NATS_URLS", getenv("BROKER_NATS_URLS"), "BROKER_NATS_SEED_FILE"); err != nil {
		return NATSCallout{}, err
	}
	if settings.NativeURLs, err = parseNativeHubURLs(getenv(NativeNATSURLsVariable), settings.URLs); err != nil {
		return NATSCallout{}, err
	}
	if settings.NativeServerNames, err = parseNativeServerNames(getenv(NativeNATSServerNamesVariable), settings.NativeURLs, serverNames); err != nil {
		return NATSCallout{}, err
	}
	if settings.URLs == nil && settings.SeedFile == "" && settings.IssuerSeedFile == "" && settings.XKeySeedFile == "" &&
		!identities.NATSAudience() && rawAccount == "" && clickHouseIssuer == "" {
		for _, entry := range services {
			if entry.Kind != NATSEdgeListener {
				return NATSCallout{}, fmt.Errorf("BROKER_NATS_SERVICES entry %q is no %s entry, and only the NATS auth service reads one, which needs BROKER_NATS_URLS, the three seed files, BROKER_NATS_LEGION_PROJECTS and BROKER_NATS_LISTENER_MACHINE_IDS", entry.Text, NATSEdgeListener)
			}
		}
		return NATSCallout{Services: services, SessionPaths: sessionPaths}, nil
	}
	if settings.URLs == nil {
		return NATSCallout{}, errors.New("a BROKER_NATS_* setting is set, and BROKER_NATS_URLS is not: the NATS auth service needs the hub it answers")
	}
	if err := refuseNativeLetInNowhere(settings); err != nil {
		return NATSCallout{}, err
	}
	list := func(raw string) []string {
		return strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	}
	projects := getenv("BROKER_NATS_LEGION_PROJECTS")
	machines := getenv("BROKER_NATS_LISTENER_MACHINE_IDS")
	var machineIDs []string
	if rawJSON, ok := strings.CutPrefix(strings.TrimSpace(machines), "json="); ok {
		if err := json.Unmarshal([]byte(rawJSON), &machineIDs); err != nil {
			return NATSCallout{}, errors.New("BROKER_NATS_LISTENER_MACHINE_IDS starts with json= and is no JSON array of strings; the value it holds is not printed")
		}
	} else {
		machineIDs = list(machines)
		if index := slices.IndexFunc(machineIDs, func(id string) bool { return !natsgrant.ServiceMachineID(id) }); index >= 0 {
			return NATSCallout{}, fmt.Errorf("BROKER_NATS_LISTENER_MACHINE_IDS entry %d is no machine id a BROKER_NATS_SERVICES entry can name; write a static listener's id in json=[...]", index+1)
		}
	}
	settings.Protected, err = natsgrant.NewProtectedConsumers(list(projects), machineIDs)
	if err != nil {
		return NATSCallout{}, fmt.Errorf("BROKER_NATS_LEGION_PROJECTS and BROKER_NATS_LISTENER_MACHINE_IDS: %w", err)
	}
	listedMachines := settings.Protected.ListenerMachineIDs()
	listedProjects := settings.Protected.Projects()
	for index, entry := range services {
		if entry.MachineID != "" && !slices.Contains(listedMachines, entry.MachineID) {
			return NATSCallout{}, fmt.Errorf("BROKER_NATS_LISTENER_MACHINE_IDS omits machine id %q of BROKER_NATS_SERVICES entry %d", entry.MachineID, index+1)
		}
		if entry.Kind == NATSProofFrontier {
			for _, project := range entry.Projects {
				if !slices.Contains(listedProjects, project) {
					return NATSCallout{}, fmt.Errorf("BROKER_NATS_LEGION_PROJECTS omits project %q of BROKER_NATS_SERVICES entry %d", project, index+1)
				}
			}
		}
	}
	if settings.WakeReaders, err = ParseNATSWakeReaders(getenv(NATSWakeReadersVariable), listedProjects, services); err != nil {
		return NATSCallout{}, err
	}
	for _, file := range []struct {
		setting, path string
		kind          nkeys.PrefixByte
	}{
		{"BROKER_NATS_SEED_FILE", settings.SeedFile, nkeys.PrefixByteUser},
		{"BROKER_NATS_ISSUER_SEED_FILE", settings.IssuerSeedFile, nkeys.PrefixByteAccount},
		{"BROKER_NATS_XKEY_SEED_FILE", settings.XKeySeedFile, nkeys.PrefixByteCurve},
	} {
		if _, err := ReadSeedFile(file.setting, file.path, file.kind); err != nil {
			return NATSCallout{}, err
		}
	}
	return settings, nil
}

func loadNATSHold(getenv func(string) string, settings *NATSCallout) error {
	var err error
	if settings.HoldRead, err = natsSwitch(getenv, "BROKER_NATS_HOLD_READ"); err != nil {
		return err
	}
	if settings.StreamsOperatorMade, err = natsSwitch(getenv, "BROKER_NATS_STREAMS_OPERATOR_MADE"); err != nil {
		return err
	}
	keys, err := signedrecord.ParsePublicKeys("BROKER_NATS_HOLD_SIGNING_KEYS", getenv("BROKER_NATS_HOLD_SIGNING_KEYS"))
	if err != nil {
		return err
	}
	settings.HoldSigningKeys = keys
	return nil
}

// The settings of the NATS auth service's workload sessions (internal/workloadsession): the issuers
// whose workloads sign in to the hub as sessions and the accounts of those workloads, with the values of
// the listener's ENVOY_WORKLOAD_ISSUERS and ENVOY_WORKLOAD_ACCOUNTS.
const (
	NATSWorkloadIssuersVariable  = "BROKER_NATS_WORKLOAD_ISSUERS"
	NATSWorkloadAccountsVariable = "BROKER_NATS_WORKLOAD_ACCOUNTS"
)

// loadNATSWorkloads reads the NATS auth service's workload settings. Issuers need BROKER_NATS_URLS, the
// hub the service answers; BROKER_NATS_LOGIN_DATABASE_URL: Envoy's record of the sessions'
// assignments stands in the login's own database, apart from the broker's, so that a fault of the
// broker's store stops no workload session's sign-in; and BROKER_NATS_SERVER_NAMES, with the
// connection-cut entry of BROKER_NATS_SERVICES that it needs: an assignment is admitted only once the
// cut of the one before it is finished, a first registration's cut too, and only the broker's
// connection cut finishes a cut, so without it every sign-in is refused for ever.
func loadNATSWorkloads(getenv func(string) string, settings *NATSCallout) error {
	workloads, err := workloadsession.LoadConfig(getenv, workloadsession.Settings{
		Issuers: NATSWorkloadIssuersVariable, Accounts: NATSWorkloadAccountsVariable,
		Owner: workloadsession.EnvoyOwner, OwnerForm: workloadsession.EnvoyOwnerForm,
	})
	switch {
	case err != nil:
		return err
	case !workloads.Enabled():
		return nil
	case settings.URLs == nil:
		return fmt.Errorf("%s names issuers, and BROKER_NATS_URLS is not set: only the NATS auth service reads it", NATSWorkloadIssuersVariable)
	case settings.LoginDatabaseURL == "":
		return fmt.Errorf("%s names issuers, and %s is not set: Envoy keeps the record of the workload sessions' assignments in the NATS login's own database, apart from the broker's, so that a fault of the broker's store stops no workload session's sign-in",
			NATSWorkloadIssuersVariable, NATSLoginDatabaseVariable)
	case len(settings.ServerNames) == 0:
		return fmt.Errorf("%s names issuers, and %s is not set: a workload session's assignment is admitted only once the cut of the one before it is finished, and only the broker's connection cut (%s with a %s entry in %s) finishes one, so every sign-in would be refused ASSIGNMENT_FENCING for ever",
			NATSWorkloadIssuersVariable, NATSServerNamesVariable, NATSServerNamesVariable, NATSConnectionCut, NATSServicesVariable)
	}
	settings.Workloads = workloads
	return nil
}

// NATSLoginDatabaseVariable names the database of the login's own tables (internal/cipher/logindb).
const NATSLoginDatabaseVariable = "BROKER_NATS_LOGIN_DATABASE_URL"

func loadNATSLoginDatabase(getenv func(string) string, settings *NATSCallout) (err error) {
	settings.LoginDatabaseURL = strings.TrimSpace(getenv(NATSLoginDatabaseVariable))
	if err := databasePlaceholderNamed(NATSLoginDatabaseVariable, settings.LoginDatabaseURL); err != nil {
		return err
	}
	settings.LoginDatabaseIAM, err = awssdk.RDSSignIn(NATSLoginDatabaseVariable, settings.LoginDatabaseURL)
	return err
}

func parseNATSHoldReaders(raw string, identities boot.Settings) ([]identity.Account, error) {
	const setting = "BROKER_NATS_HOLD_READERS"
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var readers []identity.Account
	seen := make(map[identity.Account]bool)
	for _, text := range strings.Split(raw, ",") {
		text = strings.TrimSpace(text)
		account, err := boot.ParseAccount(setting, text, text)
		if err != nil {
			return nil, fmt.Errorf("%s entry %q: %w", setting, text, err)
		}
		if !boot.IsHoldReaderKind(account.Kind) {
			return nil, fmt.Errorf("%s entry %q must name a Google service account", setting, text)
		}
		if seen[account] {
			return nil, fmt.Errorf("%s names the same account twice, got %q", setting, text)
		}
		if err := identities.Serves(account.Kind, identity.UseAPI, identity.Site{Setting: setting, Entry: text}); err != nil {
			return nil, err
		}
		seen[account] = true
		readers = append(readers, account)
	}
	return readers, nil
}

// natsSwitch reads setting as true, false or unset, which is false, and refuses any other value,
// naming the setting: a misspelled value must refuse the start rather than leave the switch off.
func natsSwitch(getenv func(string) string, setting string) (bool, error) {
	switch value := strings.TrimSpace(getenv(setting)); value {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, fmt.Errorf("%s must be true or false, got %q", setting, value)
	}
}

func (n NATSCallout) edgeEntries() []NATSService {
	var edges []NATSService
	for _, entry := range n.Services {
		if entry.Kind == NATSEdgeListener {
			edges = append(edges, entry)
		}
	}
	return edges
}

func parseHubURLs(setting, raw, credential string) ([]string, error) {
	var urls []string
	for index, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if refusal := hubURLRefusal(entry, credential); refusal != "" {
			return nil, fmt.Errorf("%s entry %d %s", setting, index+1, refusal)
		}
		urls = append(urls, entry)
	}
	return urls, nil
}

func hubURLRefusal(entry, credential string) string {
	if !strings.Contains(entry, "://") {
		entry = "nats://" + entry
	}
	parsed, err := url.Parse(entry)
	switch {
	case err != nil:
		return "is not a URL nats.go can dial"
	case parsed.User != nil || natsurl.UserinfoPastHost(parsed):
		return "carries user info: the broker connects with the credential in " + credential + ", so name the hub by its address alone"
	case parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(entry, "#"):
		return "carries a query or a fragment: the broker needs neither to dial the hub, so name the hub by its address alone"
	}
	return ""
}

func ReadSeedFile(setting, path string, kind nkeys.PrefixByte) (nkeys.KeyPair, error) {
	if path == "" {
		return nil, fmt.Errorf("the NATS auth service needs %s", setting)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s names a file that cannot be read: %s", setting, fileerr.Class(err))
	}
	seed := []byte(strings.TrimSpace(string(raw)))
	prefix, _, err := nkeys.DecodeSeed(seed)
	if err != nil {
		return nil, fmt.Errorf("%s names a file that holds no nkey seed", setting)
	}
	if prefix != kind {
		return nil, fmt.Errorf("%s names a file that holds a %s seed where it needs a %s seed", setting, prefix, kind)
	}
	pair, err := nkeys.FromSeed(seed)
	if err != nil {
		return nil, fmt.Errorf("%s names a file whose seed makes no key", setting)
	}
	return pair, nil
}
