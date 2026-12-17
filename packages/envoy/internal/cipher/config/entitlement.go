package config

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// EntitlementGroup is one entry of BROKER_ENTITLEMENT_GROUPS: a roster group, and the Directory
// custom attribute read for a member whose membership names no expiry, "<schema>.<field>", or ""
// for none.
type EntitlementGroup struct {
	Address      string
	EndAttribute string
}

// entitlementReceiverPath is the one path the broker serves the Reports API's notifications at, so
// a receiver address naming another reaches no receiver.
const entitlementReceiverPath = "/v1/entitlement/notifications"

// rosterRight is the right of a BROKER_ENTITLEMENT_CALLERS entry to read the whole list.
const rosterRight = "roster"

// groupAddress is the form of a group address in BROKER_ENTITLEMENT_GROUPS and
// BROKER_ENTITLEMENT_CALLERS: lowercase, as the Directory spells a group's email.
var groupAddress = regexp.MustCompile(`^[a-z0-9._%+-]+@[a-z0-9-]+(\.[a-z0-9-]+)+$`)

// customAttribute is a Directory custom schema's name and field name, each as Google allows them.
var customAttribute = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}\.[A-Za-z][A-Za-z0-9_]{0,63}$`)

// parseEntitlementGroups reads BROKER_ENTITLEMENT_GROUPS: whitespace-separated
// <group address>[=<schema>.<field>] entries. It refuses, naming the entry, an address of another
// form, an attribute of another form, and a group given twice.
func parseEntitlementGroups(value string) ([]EntitlementGroup, error) {
	const setting = "BROKER_ENTITLEMENT_GROUPS"
	var groups []EntitlementGroup
	seen := map[string]bool{}
	for _, text := range strings.Fields(value) {
		address, attribute, hasAttribute := strings.Cut(text, "=")
		if !groupAddress.MatchString(address) || hasAttribute && !customAttribute.MatchString(attribute) {
			return nil, fmt.Errorf("%s must be <group address>[=<schema>.<field>] entries, each address in lowercase, got %q", setting, text)
		}
		if seen[address] {
			return nil, fmt.Errorf("%s names the group %s twice; name it once", setting, address)
		}
		seen[address] = true
		groups = append(groups, EntitlementGroup{Address: address, EndAttribute: attribute})
	}
	return groups, nil
}

// entitlementCallerEntry is one entry of BROKER_ENTITLEMENT_CALLERS as parsed, before its kind is
// checked against the identity providers.
type entitlementCallerEntry struct {
	account identity.Account
	caller  api.EntitlementCaller
	text    string
}

// parseEntitlementCallers reads BROKER_ENTITLEMENT_CALLERS: whitespace-separated
// <name>=<rights>=<account>[=<issuer names>] entries, rights a comma-separated list of roster
// and group addresses. The account is read as a BROKER_API_ACCOUNTS entry's is (ParseAccount), and
// its issuer names by the account's own provider (boot.Settings.EntryIssuers). It refuses, naming
// the entry: a name that is not lowercase letters, digits and hyphens of at most 64; a right of
// neither form, or one given twice; an account of no provider's form; a name or an account given
// twice.
func parseEntitlementCallers(value string, identities boot.Settings) ([]entitlementCallerEntry, error) {
	const setting = "BROKER_ENTITLEMENT_CALLERS"
	var entries []entitlementCallerEntry
	names := map[string]bool{}
	accounts := map[string]string{}
	for _, text := range strings.Fields(value) {
		name, rest, ok := strings.Cut(text, "=")
		var rights string
		if ok {
			rights, rest, ok = strings.Cut(rest, "=")
		}
		if !ok || !record.ValidService(name) || rights == "" {
			return nil, entitlementCallerForm(text)
		}
		caller := api.EntitlementCaller{Name: name}
		for _, right := range strings.Split(rights, ",") {
			switch {
			case right == rosterRight && !caller.Roster:
				caller.Roster = true
			case groupAddress.MatchString(right) && !slices.Contains(caller.Groups, right):
				caller.Groups = append(caller.Groups, right)
			default:
				return nil, fmt.Errorf("%s entry %q names the right %q, which is neither %s nor a lowercase group address, or names it twice", setting, text, right, rosterRight)
			}
		}
		slices.Sort(caller.Groups)
		// What follows the rights is written as a BROKER_API_ACCOUNTS entry writes its account and
		// issuer names, so it is cut and read as that setting's are.
		head, issuerNames, named := cutIssuerNames(name + "=" + rest)
		_, account, _ := strings.Cut(head, "=")
		if !named {
			return nil, entitlementCallerForm(text)
		}
		parsed, err := ParseAccount(setting, text, account)
		if errors.Is(err, boot.ErrAccountForm) {
			return nil, entitlementCallerForm(text)
		}
		if err != nil {
			return nil, err
		}
		if caller.Issuers, err = identities.EntryIssuers(parsed, setting, text, issuerNames); err != nil {
			return nil, err
		}
		if names[name] {
			return nil, fmt.Errorf("%s names the caller %q twice; each caller is one entry", setting, name)
		}
		if other, twice := accounts[parsed.Address]; twice {
			return nil, fmt.Errorf("%s names the account %s for both %q and %q; each account is one caller, so name it once", setting, parsed.Address, other, name)
		}
		names[name], accounts[parsed.Address] = true, name
		entries = append(entries, entitlementCallerEntry{account: parsed, caller: caller, text: text})
	}
	return entries, nil
}

// entitlementCallerForm is the refusal of a BROKER_ENTITLEMENT_CALLERS entry of no form, which
// names every account form this build reads (boot.AccountForms).
func entitlementCallerForm(text string) error {
	var forms []string
	for _, form := range boot.AccountForms() {
		forms = append(forms, "<name>=<rights>="+form)
	}
	return fmt.Errorf("BROKER_ENTITLEMENT_CALLERS must be %s entries, each name lowercase letters, digits and hyphens, at most 64, and the rights a comma-separated list of %s and group addresses, got %q",
		strings.Join(forms, " or "), rosterRight, text)
}

// loadEntitlement reads the entitlement view's settings into cfg once the sign-in domain, the
// reader account and the callers are read: the groups, the receiver address, the channel token's
// file and the Cloud Identity base URL, and checks them against each other and the callers. Set,
// the groups need the reader account, whose token every read is made with, the receiver address
// and the channel token's file, since a view with no notification channel fails closed fifteen
// minutes after each full read. The other three
// are refused without the groups, as is a caller with the roster right, since each would configure
// a view the broker does not keep. A caller that may ask about a group needs the reader account,
// whose token reads the group's members.
func loadEntitlement(getenv func(string) string, cfg *Config) error {
	var err error
	if cfg.EntitlementGroups, err = parseEntitlementGroups(getenv("BROKER_ENTITLEMENT_GROUPS")); err != nil {
		return err
	}
	cfg.EntitlementReceiverURL = strings.TrimSpace(getenv("BROKER_ENTITLEMENT_RECEIVER_URL"))
	cfg.EntitlementChannelTokenFile = strings.TrimSpace(getenv("BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE"))
	cfg.CloudIdentityURL = strings.TrimRight(strings.TrimSpace(getenv("BROKER_CLOUD_IDENTITY_URL")), "/")
	if len(cfg.EntitlementGroups) == 0 {
		for _, set := range []struct{ name, value string }{
			{"BROKER_ENTITLEMENT_RECEIVER_URL", cfg.EntitlementReceiverURL},
			{"BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE", cfg.EntitlementChannelTokenFile},
			{"BROKER_CLOUD_IDENTITY_URL", cfg.CloudIdentityURL},
		} {
			if set.value != "" {
				return fmt.Errorf("%s is set and BROKER_ENTITLEMENT_GROUPS is not: it configures the entitlement view, which the broker keeps only for the roster groups BROKER_ENTITLEMENT_GROUPS names", set.name)
			}
		}
	} else {
		if cfg.DirectoryAccount == "" {
			return errors.New("BROKER_ENTITLEMENT_GROUPS needs BROKER_DIRECTORY_ACCOUNT, the reader account whose token reads each roster group")
		}
		if !entitlementReceiverOK(cfg.EntitlementReceiverURL) {
			return fmt.Errorf("BROKER_ENTITLEMENT_GROUPS needs BROKER_ENTITLEMENT_RECEIVER_URL, the address Google pushes the Reports API's notifications to: an absolute https URL whose path is %s (http to a loopback host for a run on one machine), with no query", entitlementReceiverPath)
		}
		if cfg.EntitlementChannelTokenFile == "" {
			return errors.New("BROKER_ENTITLEMENT_GROUPS needs BROKER_ENTITLEMENT_CHANNEL_TOKEN_FILE, the file holding the token Google echoes on each notification")
		}
		if cfg.CloudIdentityURL != "" && !signInIssuerOK(cfg.CloudIdentityURL) {
			return errors.New("BROKER_CLOUD_IDENTITY_URL must be an absolute https URL, or http to a loopback host")
		}
	}
	for _, account := range slices.SortedFunc(maps.Keys(cfg.EntitlementCallers), func(a, b identity.Account) int { return strings.Compare(a.Address, b.Address) }) {
		caller := cfg.EntitlementCallers[account]
		if caller.Roster && len(cfg.EntitlementGroups) == 0 {
			return fmt.Errorf("BROKER_ENTITLEMENT_CALLERS gives the caller %q the right %s, and BROKER_ENTITLEMENT_GROUPS is unset, so the broker keeps no list to answer", caller.Name, rosterRight)
		}
		if len(caller.Groups) > 0 && cfg.DirectoryAccount == "" {
			return fmt.Errorf("BROKER_ENTITLEMENT_CALLERS lets the caller %q ask about groups, and BROKER_DIRECTORY_ACCOUNT is unset, so the broker can read no group's members", caller.Name)
		}
	}
	return nil
}

// entitlementReceiverOK reports whether address is a receiver address: https, or http to a loopback
// host (signInIssuerOK), whose path is entitlementReceiverPath, with no query, fragment or user.
func entitlementReceiverOK(address string) bool {
	if !signInIssuerOK(address) {
		return false
	}
	parsed, err := url.Parse(address)
	return err == nil && parsed.Path == entitlementReceiverPath && parsed.RawQuery == "" && parsed.Fragment == "" && parsed.User == nil
}
