package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/natsurl"
)

// NATSAccountVariable is the setting ParseNATSAccount reads.
const NATSAccountVariable = "BROKER_NATS_ACCOUNT"

// GlobalNATSAccount is nats-server's global account, the one a hub whose configuration names no
// account keeps every user and stream in, and the NATS auth service's account when
// NATSAccountVariable is unset.
const GlobalNATSAccount = "$G"

// JetStreamNATSAccount is the account a private render of the hub keeps JetStream in and no client
// (plan C's t-c-29; cybermonklabs/legion#4851's core.JetStreamAccount in packages/envoy/infra/core,
// a module this one cannot import). NATSAccountVariable never names it: a client placed there could
// have JetStream store an answer on a subject a stream captures, which the account split exists to
// stop.
const JetStreamNATSAccount = "JETSTREAM"

// maxNATSAccountLength is the longest account NATSAccountVariable may name.
const maxNATSAccountLength = 64

// natsAccountName is an account NATSAccountVariable may name besides GlobalNATSAccount: one subject
// token of letters, digits, '_' and '-'.
var natsAccountName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ParseNATSAccount is the account BROKER_NATS_ACCOUNT names, raw: the account every client the NATS
// auth service admits is placed in, which the user JWT it answers names as its audience, and which
// a hub in config mode places the client in (nats-server server/auth_callout.go,
// assignAccountAndPermissions). Unset, it is GlobalNATSAccount, where a hub with no accounts block
// keeps every user; a hub that keeps JetStream in an account of its own keeps its clients in
// another, which this names, and never JetStreamNATSAccount, which is refused. Any other value but
// GlobalNATSAccount or one subject token of [A-Za-z0-9_-], at most maxNATSAccountLength long and
// holding no nkey seed (bus.HoldsSeed, the module's one seed detector, which finds a seed in any
// case, behind a prefix or split by '-' or '_', as that token admits), is refused, naming the
// setting and the rule and never the value: the server writes the account as one token of its own
// subjects ($SYS.ACCOUNT.<account>.CONNECT), a hub that declares no account of the name refuses
// every client the service admits, and a credential set here by mistake would otherwise reach the
// pod's log through the refusal, or through the boot record and the hub's own refusals once
// accepted. It is the one reader of the setting: the broker's start checks it (loadNATSCallout),
// and the service reads its account with it (natscallout.Start).
func ParseNATSAccount(raw string) (string, error) {
	switch {
	case raw == "":
		return GlobalNATSAccount, nil
	case raw == GlobalNATSAccount:
		return raw, nil
	case raw == JetStreamNATSAccount:
		return "", fmt.Errorf("%s names %s, the account a private render keeps JetStream in, where no client may sit: name the account its clients sit in", NATSAccountVariable, JetStreamNATSAccount)
	case len(raw) <= maxNATSAccountLength && natsAccountName.MatchString(raw) && !bus.HoldsSeed(raw):
		return raw, nil
	}
	return "", fmt.Errorf("%s must be %s or one subject token of at most %d letters, digits, '_' and '-' that holds no nkey seed; the value it holds is not printed", NATSAccountVariable, GlobalNATSAccount, maxNATSAccountLength)
}

// NATSClickHouseIssuerVariable is the setting ParseNATSClickHouseIssuer reads.
const NATSClickHouseIssuerVariable = "BROKER_NATS_CLICKHOUSE_ISSUER"

// ParseNATSClickHouseIssuer is the issuer BROKER_NATS_CLICKHOUSE_ISSUER names: the public key of
// the account key whose seed the deployment holds and signs ClickHouse's NATS user JWTs with, which
// the NATS auth service admits with natsgrant.ClickHouse (natscallout.Deps.ClickHouseIssuer).
// Unset, it is "", which admits none. Any value but an account public key (A and 55 base32
// characters with a valid checksum) is refused, naming the setting and never the value: a seed
// pasted where the public key goes would otherwise reach the pod's log.
func ParseNATSClickHouseIssuer(raw string) (string, error) {
	if raw == "" || nkeys.IsValidPublicAccountKey(raw) {
		return raw, nil
	}
	return "", fmt.Errorf("%s must be the public key of an account key (A and 55 base32 characters with a valid checksum), never its seed; the value it holds is not printed", NATSClickHouseIssuerVariable)
}

// loadNATSCallout reads the NATS auth service's settings (Config.NATS). BROKER_NATS_SERVICES is
// parsed first (ParseNATSServices, each entry's issuer names read by the identity provider of its
// account's kind, of identities), so an entry of no form is refused for its form before any rule
// here reads its kind or its account, and BROKER_NATS_ACCOUNT next (ParseNATSAccount). None set is
// no service; BROKER_NATS_SERVICES alone is no service either, when every entry of it is an edge
// listener's, which the broker reads for GET /v1/project-repositories whether or not it answers a
// hub; any other set needs BROKER_NATS_URLS and the three seed files, each holding a seed of its
// own kind. Each kind of audience a service's token needs is its own identity provider's variable
// (BROKER_NATS_K8S_AUDIENCE, BROKER_NATS_GOOGLE_AUDIENCE), read by that provider
// (boot.Settings.NATSAudience) and checked against the listed entries where Load reads them
// (boot.Settings.Serves). A hub URL carrying user info, an "@" after its host, a query or a
// fragment, or one that is no URL, is refused by its place in the list (hubURLRefusal). A refusal
// carries no seed, no hub URL and no value of BROKER_NATS_ACCOUNT; one of BROKER_NATS_SERVICES
// quotes its entry (ParseNATSServices).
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
	settings := NATSCallout{
		SeedFile:         strings.TrimSpace(getenv("BROKER_NATS_SEED_FILE")),
		IssuerSeedFile:   strings.TrimSpace(getenv("BROKER_NATS_ISSUER_SEED_FILE")),
		XKeySeedFile:     strings.TrimSpace(getenv("BROKER_NATS_XKEY_SEED_FILE")),
		Services:         services,
		Account:          account,
		ClickHouseIssuer: clickHouseIssuer,
	}
	for index, entry := range strings.Split(getenv("BROKER_NATS_URLS"), ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if refusal := hubURLRefusal(entry); refusal != "" {
			return NATSCallout{}, fmt.Errorf("BROKER_NATS_URLS entry %d %s", index+1, refusal)
		}
		settings.URLs = append(settings.URLs, entry)
	}
	if settings.URLs == nil && settings.SeedFile == "" && settings.IssuerSeedFile == "" && settings.XKeySeedFile == "" &&
		!identities.NATSAudience() && rawAccount == "" && clickHouseIssuer == "" {
		// No service: only edge listeners' entries are read without one. Any other entry is
		// the auth service's alone, which this broker would not run, so it is refused rather than
		// silently admitting nothing.
		for _, entry := range services {
			if entry.Kind != NATSEdgeListener {
				return NATSCallout{}, fmt.Errorf("BROKER_NATS_SERVICES entry %q is no %s entry, and only the NATS auth service reads one, which needs BROKER_NATS_URLS and the three seed files", entry.Text, NATSEdgeListener)
			}
		}
		return NATSCallout{Services: services}, nil
	}
	if settings.URLs == nil {
		return NATSCallout{}, errors.New("a BROKER_NATS_* setting is set, and BROKER_NATS_URLS is not: the NATS auth service needs the hub it answers")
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// loadNATSHold reads the writer hold's switch and signing keys (Config.NATS documents both) into
// settings. BROKER_NATS_HOLD_READ is true, false or unset, which is false, and nothing else: a
// misspelled value must refuse the start rather than leave the rule off. Each entry of
// BROKER_NATS_HOLD_SIGNING_KEYS, parted by whitespace or commas, is the unpadded base64url of a
// 32-byte Ed25519 public key, and one that is not is refused by its place in the list, never by
// its text, since text pasted there in error may be the private half. Neither setting needs the
// auth service's others: the hold's routes verify every write against the keys whether or not
// the auth service reads the row, and the switch is refused without its operator and its keys by
// the broker's start, which reads the operator from BROKER_NATS_SERVICES (cmd/cipherd).
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// loadNATSHold reads the writer hold's switch and signing keys, and the switch of the auth
// service's narrowing, BROKER_NATS_STREAMS_OPERATOR_MADE (Config.NATS documents each), into
// settings. Each switch is true, false or unset, which is false, and nothing else (natsSwitch).
// Each entry of BROKER_NATS_HOLD_SIGNING_KEYS, parted by whitespace or commas, is the unpadded
// base64url of a 32-byte Ed25519 public key, and one that is not is refused by its place in the
// list, never by its text, since text pasted there in error may be the private half. None of them
// needs the auth service's other settings: the hold's routes verify every write against the keys
// whether or not the auth service reads the row, and the hold's switch is refused without its
// operator and its keys by the broker's start, which reads the operator from BROKER_NATS_SERVICES
// (cmd/cipherd).
=======
// loadNATSHold reads the writer hold's switch and signing keys, the switch of the auth service's
// narrowing, BROKER_NATS_STREAMS_OPERATOR_MADE, and the switch of its selection-ttl word,
// BROKER_NATS_REQUIRE_SELECTION_TTL (Config.NATS documents each), into settings. Each switch is
// true, false or unset, which is false, and nothing else (natsSwitch).
// Each entry of BROKER_NATS_HOLD_SIGNING_KEYS, parted by whitespace or commas, is the unpadded
// base64url of a 32-byte Ed25519 public key, and one that is not is refused by its place in the
// list, never by its text, since text pasted there in error may be the private half. None of them
// needs the auth service's other settings: the hold's routes verify every write against the keys
// whether or not the auth service reads the row, and the hold's switch is refused without its
// operator and its keys by the broker's start, which reads the operator from BROKER_NATS_SERVICES
// (cmd/cipherd).
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func loadNATSHold(getenv func(string) string, settings *NATSCallout) error {
	switch value := strings.TrimSpace(getenv("BROKER_NATS_HOLD_READ")); value {
	case "", "false":
	case "true":
		settings.HoldRead = true
	default:
		return fmt.Errorf("BROKER_NATS_HOLD_READ must be true or false, got %q", value)
	}
	if settings.RequireSelectionTTL, err = natsSwitch(getenv, "BROKER_NATS_REQUIRE_SELECTION_TTL"); err != nil {
		return err
	}
	keys, err := signedrecord.ParsePublicKeys("BROKER_NATS_HOLD_SIGNING_KEYS", getenv("BROKER_NATS_HOLD_SIGNING_KEYS"))
	if err != nil {
		return err
	}
	settings.HoldSigningKeys = keys
	return nil
}

// edgeEntries is every edge-listener entry of Services, in the order the setting listed them:
// the callers of the broker's API whose identity tokens need their own provider's audience.
func (n NATSCallout) edgeEntries() []NATSService {
	var edges []NATSService
	for _, entry := range n.Services {
		if entry.Kind == NATSEdgeListener {
			edges = append(edges, entry)
		}
	}
	return edges
}

// hubURLRefusal is why entry, one of BROKER_NATS_URLS, cannot name the hub, or "" when it can. The
// service connects as the user its seed names, so user info in a URL is a credential it never
// uses, and the broker writes the URLs into its start line and the service's connect error; a
// query or a fragment is where a person can put a token too, and nats.go needs neither to dial a
// hub. An entry with no scheme is read as nats.go dials it, as nats://<entry> (nats.go,
// parseServerURL), and one that does not parse is refused too: nats.go could not dial it, and the
// parse error quotes it whole. An "@" after the host is refused as user info: a token holding a
// "/" written as the user parses with its head as the host and the "@" in the path. The reason
// names neither the entry nor its user info.
func hubURLRefusal(entry string) string {
	if !strings.Contains(entry, "://") {
		entry = "nats://" + entry
	}
	parsed, err := url.Parse(entry)
	switch {
	case err != nil:
		return "is not a URL nats.go can dial"
	case parsed.User != nil || natsurl.UserinfoPastHost(parsed):
		return "carries user info: the NATS auth service connects as the user BROKER_NATS_SEED_FILE names, so name the hub by its address alone"
	case parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(entry, "#"):
		return "carries a query or a fragment: the NATS auth service needs neither to dial the hub, so name the hub by its address alone"
	}
	return ""
}

// ReadSeedFile is the key pair the nkey seed in the file at path makes, refused, naming setting
// and never the path or the seed, when path is unset or unreadable (fileerr.Class) or its trimmed
// contents are not a seed of kind: the path can be a seed pasted where it goes. It is the one
// reader of the NATS auth service's seeds: the broker's start checks each with it
// (loadNATSCallout), and the service reads its keys with it (natscallout.Start).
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
