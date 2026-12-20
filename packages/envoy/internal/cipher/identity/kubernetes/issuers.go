package kubernetes

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/oidc/idtoken"
)

// issuerIndex answers the index in issuers of the issuer named name, and -1 where none has it.
func issuerIndex(issuers []idtoken.NamedIssuer, name string) int {
	return slices.IndexFunc(issuers, func(issuer idtoken.NamedIssuer) bool { return issuer.Name == name })
}

// EntryIssuers answers the names of the issuers whose tokens an account of setting's entry text is
// taken from (identity.IssuerNamingConfig): names, the comma-separated field after the entry's
// account, or, where the entry gives none, the first issuer of BROKER_K8S_OIDC_ISSUER alone
// (accountIssuers).
func (c Config) EntryIssuers(setting, text, names string) ([]string, error) {
	var named []string
	if names != "" {
		named = strings.Split(names, ",")
	}
	return accountIssuers(setting, text, named, c.Issuers)
}

// accountIssuers answers the names of the issuers an account entry's token is taken from: names,
// the entry's own, or, where it names none, the first of issuers alone, so an entry written for a
// broker of one cluster keeps its meaning when the list names a second, while that cluster stays
// first in it. An entry naming none while issuers is empty has none. It refuses, naming setting and
// the entry's text: any name while issuers is empty, BROKER_K8S_OIDC_ISSUER unset, so that no
// issuer has it; any name while issuers is one bare URL, which has no name to give; a name given
// twice in the entry; and a name issuers does not hold.
func accountIssuers(setting, text string, names []string, issuers []idtoken.NamedIssuer) ([]string, error) {
	switch {
	case len(issuers) == 0 && names == nil:
		return nil, nil
	case len(issuers) == 0:
		return nil, fmt.Errorf("%s names an issuer, got %q, but BROKER_K8S_OIDC_ISSUER is unset, so no issuer has that name: set it as <name>=<issuer URL> entries", setting, text)
	case names == nil:
		return []string{issuers[0].Name}, nil
	case !namedIssuers(issuers):
		return nil, fmt.Errorf("%s names an issuer, got %q, but BROKER_K8S_OIDC_ISSUER is one bare issuer URL, which has no name: name its issuers as <name>=<issuer URL> entries, or name none here", setting, text)
	}
	for i, name := range names {
		if slices.Contains(names[:i], name) {
			return nil, fmt.Errorf("%s names the issuer %q twice, got %q; name it once", setting, name, text)
		}
		if issuerIndex(issuers, name) < 0 {
			return nil, fmt.Errorf("%s names the issuer %q, which BROKER_K8S_OIDC_ISSUER does not hold, got %q: its issuers are %s", setting, name, text, idtoken.IssuerNames(issuers))
		}
	}
	return names, nil
}

// exchangeIssuers resolves BROKER_EXCHANGE_K8S_ISSUER, value, comma-separated issuer names, to the
// issuers whose tokens the token exchange takes for audience, BROKER_EXCHANGE_K8S_AUDIENCE, in
// value's order: with no audience there are none, and with one issuer value may be left out, which
// takes that issuer. It refuses, naming BROKER_EXCHANGE_K8S_ISSUER, an exchange whose issuers are
// unclear: value set with no audience, value left out beside two or more issuers, any name while
// issuers is one bare URL, an empty name, a name issuers does not hold, and a name given twice.
// LoadConfig has refused an audience with no issuers already.
func exchangeIssuers(value, audience string, issuers []idtoken.NamedIssuer) ([]idtoken.NamedIssuer, error) {
	switch {
	case audience == "" && value != "":
		return nil, fmt.Errorf("BROKER_EXCHANGE_K8S_ISSUER names the token exchange's issuers, %q, which needs BROKER_EXCHANGE_K8S_AUDIENCE, the audience their pods' tokens carry; set both, or neither", value)
	case audience == "":
		return nil, nil
	case value == "" && len(issuers) > 1:
		return nil, fmt.Errorf("BROKER_EXCHANGE_K8S_ISSUER is required with BROKER_EXCHANGE_K8S_AUDIENCE when BROKER_K8S_OIDC_ISSUER names %d issuers: name the issuers whose tokens the exchange takes, separated by commas, of %s", len(issuers), idtoken.IssuerNames(issuers))
	case value == "":
		return []idtoken.NamedIssuer{issuers[0]}, nil
	case !namedIssuers(issuers):
		return nil, fmt.Errorf("BROKER_EXCHANGE_K8S_ISSUER names %q, but BROKER_K8S_OIDC_ISSUER is one bare issuer URL, which has no name: leave BROKER_EXCHANGE_K8S_ISSUER out, and the exchange takes that issuer", value)
	}
	var taken []idtoken.NamedIssuer
	for name := range strings.SplitSeq(value, ",") {
		name = strings.TrimSpace(name)
		held := issuerIndex(issuers, name)
		switch {
		case name == "":
			return nil, fmt.Errorf("BROKER_EXCHANGE_K8S_ISSUER must be issuer names of BROKER_K8S_OIDC_ISSUER separated by commas, with none empty, got %q", value)
		case issuerIndex(taken, name) >= 0:
			return nil, fmt.Errorf("BROKER_EXCHANGE_K8S_ISSUER names the issuer %q twice, got %q; name it once", name, value)
		case held < 0:
			return nil, fmt.Errorf("BROKER_EXCHANGE_K8S_ISSUER names %q, which BROKER_K8S_OIDC_ISSUER does not hold: its issuers are %s", name, idtoken.IssuerNames(issuers))
		}
		taken = append(taken, issuers[held])
	}
	return taken, nil
}

// namedIssuers reports whether issuers is a named list of BROKER_K8S_OIDC_ISSUER entries rather
// than unset or one bare issuer URL.
func namedIssuers(issuers []idtoken.NamedIssuer) bool {
	return len(issuers) > 0 && issuers[0].Name != ""
}

// exchangeEntryFields splits text, an entry of an exchange setting, into want fields as the
// setting reads it beside issuers: beside named issuers, with the issuer names an issuer field
// after its session gives (exchange.EntryIssuerFields); beside one bare issuer URL or none, with
// no issuer field, the session everything after the entry's (want-1)th "=", and names nil
// (exchange.EntryFields). parseAccounts, parseReadAccounts and parseJobAccounts share it.
func exchangeEntryFields(text string, want int, issuers []idtoken.NamedIssuer) (fields, names []string, ok bool) {
	if namedIssuers(issuers) {
		return exchange.EntryIssuerFields(text, want)
	}
	fields, ok = exchange.EntryFields(text, want)
	return fields, nil, ok
}

// exchangeIssuerForm is the form of an entry of BROKER_EXCHANGE_ACCOUNTS, of
// BROKER_EXCHANGE_READ_ACCOUNTS or of BROKER_EXCHANGE_JOB_ACCOUNTS and where it names its issuers
// beside named issuers, for the refusals of an entry not of its setting's form (notOfForm) and of
// the issuer names an entry gives: bare is the setting's form beside one bare issuer URL or none,
// named its form beside named issuers, field the field that holds an entry's issuers,
// sessionWithIssuers the form of an entry whose fixed session holds "=", which is written with the
// issuer field after it, and afterEmptySession where an entry writes its issuers after an empty
// session, for the refusal of an entry that gives no issuer field and whose session is only issuer
// names (exchangeEntryIssuers). A read entry, whose session is required, makes no such refusal, so
// readIssuerForm has no afterEmptySession.
type exchangeIssuerForm struct{ bare, named, field, sessionWithIssuers, afterEmptySession string }

// accountIssuerForm is the exchangeIssuerForm of a BROKER_EXCHANGE_ACCOUNTS entry, readIssuerForm
// that of a BROKER_EXCHANGE_READ_ACCOUNTS entry, and jobIssuerForm that of a
// BROKER_EXCHANGE_JOB_ACCOUNTS entry.
var (
	accountIssuerForm = exchangeIssuerForm{
		bare:               "<service account>=<project>=<person>[=<session>] entries, the project empty for an entry naming none, the person empty only beside it, and the session everything after the third =",
		named:              "<service account>=<project>=<person>[=<session>] or <service account>=<project>=<person>=[<session>]=<issuer name>[,<issuer name>…] entries, the project empty for an entry naming none and the person empty only beside it",
		field:              `an entry names its issuers in a fifth "="-separated field, after its session field (empty for none), which the broker reads after the entry's last "="`,
		sessionWithIssuers: "<service account>=<project>=<person>=<session>=<issuer name>",
		afterEmptySession:  "a fifth field, after an empty session, <service account>=<project>=<person>==<issuer names>",
	}
	readIssuerForm = exchangeIssuerForm{
		bare:               "<service account>=<service>=<session> entries, every field required and the session everything after the second =",
		named:              "<service account>=<service>=<session> or <service account>=<service>=<session>=<issuer name>[,<issuer name>…] entries, every field but the issuer field required",
		field:              `an entry names its issuers in a fourth "="-separated field, after its session, which the broker reads after the entry's last "="`,
		sessionWithIssuers: "<service account>=<service>=<session>=<issuer name>",
	}
	jobIssuerForm = exchangeIssuerForm{
		bare:               "<service account>=<projects>[=<session>] entries, the session everything after the second =",
		named:              "<service account>=<projects>[=<session>] or <service account>=<projects>=[<session>]=<issuer name>[,<issuer name>…] entries",
		field:              `an entry names its issuers in a fourth "="-separated field, after its session field (empty for none), which the broker reads after the entry's last "="`,
		sessionWithIssuers: "<service account>=<projects>=<session>=<issuer name>",
		afterEmptySession:  "a fourth field, after an empty session, <service account>=<projects>==<issuer names>",
	}
)

// notOfForm is the refusal of setting's entry text, not of the setting's form beside issuers,
// naming setting and the entry: the bare form beside one bare issuer URL or none, and beside named
// issuers the named form and the field that holds an entry's issuers.
func (f exchangeIssuerForm) notOfForm(setting, text string, issuers []idtoken.NamedIssuer) error {
	if namedIssuers(issuers) {
		return fmt.Errorf("%s must be %s: %s, got %q", setting, f.named, f.field, text)
	}
	return fmt.Errorf("%s must be %s, got %q", setting, f.bare, text)
}

// exchangeAccountIssuers answers the names of the issuers whose tokens the exchange takes for the
// entry text of setting, BROKER_EXCHANGE_ACCOUNTS, BROKER_EXCHANGE_READ_ACCOUNTS or
// BROKER_EXCHANGE_JOB_ACCOUNTS, which names names: accountIssuers' answer, so the first of issuers
// alone where it names none, each of which must be one of exchangeTakes, the issuers
// BROKER_EXCHANGE_K8S_ISSUER names. It refuses, naming setting and the entry: an entry naming none
// whose first issuer exchangeTakes does not hold, naming BROKER_EXCHANGE_K8S_ISSUER; what
// accountIssuers refuses of the names an entry gives; and a name exchangeTakes does not hold. A
// refusal of the names an entry gives also says which field holds them, form's, after the session,
// which the broker reads after the entry's last "=", because an entry whose fixed session holds "="
// and gives no issuer field reads the session's last part as issuer names, and lists the issuers
// BROKER_EXCHANGE_K8S_ISSUER names. With no exchange issuers it answers none, and LoadConfig
// refuses the entry for the audience it needs.
func exchangeAccountIssuers(setting, text string, form exchangeIssuerForm, names []string, issuers, exchangeTakes []idtoken.NamedIssuer) ([]string, error) {
	if len(exchangeTakes) == 0 {
		return nil, nil
	}
	// namesRefused is err, a refusal of the names the entry gives, saying as well which field
	// holds those names and which of the list's issuers the exchange takes.
	namesRefused := func(err error) error {
		return fmt.Errorf(`%w; %s, so a fixed session that holds "=" is written with the issuer field after it, %s; the exchange takes the issuers BROKER_EXCHANGE_K8S_ISSUER names, %s`, err, form.field, form.sessionWithIssuers, idtoken.IssuerNames(exchangeTakes))
	}
	taken, err := accountIssuers(setting, text, names, issuers)
	if err != nil {
		return nil, namesRefused(err)
	}
	for _, name := range taken {
		if issuerIndex(exchangeTakes, name) >= 0 {
			continue
		}
		if names == nil {
			return nil, fmt.Errorf("%s gives the entry %q no issuer, so it takes the first issuer of BROKER_K8S_OIDC_ISSUER, %q, which BROKER_EXCHANGE_K8S_ISSUER does not name: name the entry's issuers, of %s", setting, text, name, idtoken.IssuerNames(exchangeTakes))
		}
		return nil, namesRefused(fmt.Errorf("%s names the issuer %q, which BROKER_EXCHANGE_K8S_ISSUER does not name, got %q", setting, name, text))
	}
	return taken, nil
}

// exchangeEntryIssuers is exchangeAccountIssuers' answer for the entry text of setting, whose
// session is session, after refusing an entry that gives no issuer field and whose session is only
// issuer names (sessionNamesIssuers), which it would write under as a session while taking the
// first issuer alone: the refusal names the session the entry reads and says where its issuers go,
// form.afterEmptySession. parseAccounts and parseJobAccounts share it, so both settings refuse such
// an entry in one sentence, each naming its own form.
func exchangeEntryIssuers(setting, text, session string, form exchangeIssuerForm, names []string, issuers, exchangeTakes []idtoken.NamedIssuer) ([]string, error) {
	if names == nil && sessionNamesIssuers(session, issuers) {
		return nil, fmt.Errorf(`%s gives the entry %q no issuer field, so the entry reads %q, which names issuers of BROKER_K8S_OIDC_ISSUER, as its session: write its issuers in %s, or, for a session of that text, write the issuer field after it`, setting, text, session, form.afterEmptySession)
	}
	return exchangeAccountIssuers(setting, text, form, names, issuers, exchangeTakes)
}

// sessionNamesIssuers reports whether session, the session of an exchange entry that gives no
// issuer field, is only names of issuers' issuers, separated by commas: what an entry that meant to
// name its issuers and left out its empty session field, <service account>=<project>=<person>=
// <issuer names>, or <service account>=<projects>=<issuer names> for a job entry, reads as its
// session. One bare issuer URL has no name, so no session names it.
func sessionNamesIssuers(session string, issuers []idtoken.NamedIssuer) bool {
	if !namedIssuers(issuers) {
		return false
	}
	for name := range strings.SplitSeq(session, ",") {
		if issuerIndex(issuers, name) < 0 {
			return false
		}
	}
	return true
}
