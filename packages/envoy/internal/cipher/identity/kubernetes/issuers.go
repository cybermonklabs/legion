package kubernetes

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

func issuerIndex(issuers []oidc.NamedIssuer, name string) int {
	return slices.IndexFunc(issuers, func(issuer oidc.NamedIssuer) bool { return issuer.Name == name })
}

func (c Config) EntryIssuers(setting, text, names string) ([]string, error) {
	var named []string
	if names != "" {
		named = strings.Split(names, ",")
	}
	return accountIssuers(setting, text, named, c.Issuers)
}

func accountIssuers(setting, text string, names []string, issuers []oidc.NamedIssuer) ([]string, error) {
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
			return nil, fmt.Errorf("%s names the issuer %q, which BROKER_K8S_OIDC_ISSUER does not hold, got %q: its issuers are %s", setting, name, text, oidc.IssuerNames(issuers))
		}
	}
	return names, nil
}

func exchangeIssuers(value, audience string, issuers []oidc.NamedIssuer) ([]oidc.NamedIssuer, error) {
	switch {
	case audience == "" && value != "":
		return nil, fmt.Errorf("BROKER_EXCHANGE_K8S_ISSUER names the token exchange's issuers, %q, which needs BROKER_EXCHANGE_K8S_AUDIENCE, the audience their pods' tokens carry; set both, or neither", value)
	case audience == "":
		return nil, nil
	case value == "" && len(issuers) > 1:
		return nil, fmt.Errorf("BROKER_EXCHANGE_K8S_ISSUER is required with BROKER_EXCHANGE_K8S_AUDIENCE when BROKER_K8S_OIDC_ISSUER names %d issuers: name the issuers whose tokens the exchange takes, separated by commas, of %s", len(issuers), oidc.IssuerNames(issuers))
	case value == "":
		return []oidc.NamedIssuer{issuers[0]}, nil
	case !namedIssuers(issuers):
		return nil, fmt.Errorf("BROKER_EXCHANGE_K8S_ISSUER names %q, but BROKER_K8S_OIDC_ISSUER is one bare issuer URL, which has no name: leave BROKER_EXCHANGE_K8S_ISSUER out, and the exchange takes that issuer", value)
	}
	var taken []oidc.NamedIssuer
	for name := range strings.SplitSeq(value, ",") {
		name = strings.TrimSpace(name)
		held := issuerIndex(issuers, name)
		switch {
		case name == "":
			return nil, fmt.Errorf("BROKER_EXCHANGE_K8S_ISSUER must be issuer names of BROKER_K8S_OIDC_ISSUER separated by commas, with none empty, got %q", value)
		case issuerIndex(taken, name) >= 0:
			return nil, fmt.Errorf("BROKER_EXCHANGE_K8S_ISSUER names the issuer %q twice, got %q; name it once", name, value)
		case held < 0:
			return nil, fmt.Errorf("BROKER_EXCHANGE_K8S_ISSUER names %q, which BROKER_K8S_OIDC_ISSUER does not hold: its issuers are %s", name, oidc.IssuerNames(issuers))
		}
		taken = append(taken, issuers[held])
	}
	return taken, nil
}

func namedIssuers(issuers []oidc.NamedIssuer) bool {
	return len(issuers) > 0 && issuers[0].Name != ""
}

func exchangeEntryFields(text string, want int, issuers []oidc.NamedIssuer) (fields, names []string, ok bool) {
	if namedIssuers(issuers) {
		return exchange.EntryIssuerFields(text, want)
	}
	fields, ok = exchange.EntryFields(text, want)
	return fields, nil, ok
}

type exchangeIssuerForm struct{ bare, named, field, sessionWithIssuers, afterEmptySession string }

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

func (f exchangeIssuerForm) notOfForm(setting, text string, issuers []oidc.NamedIssuer) error {
	if namedIssuers(issuers) {
		return fmt.Errorf("%s must be %s: %s, got %q", setting, f.named, f.field, text)
	}
	return fmt.Errorf("%s must be %s, got %q", setting, f.bare, text)
}

func exchangeAccountIssuers(setting, text string, form exchangeIssuerForm, names []string, issuers, exchangeTakes []oidc.NamedIssuer) ([]string, error) {
	if len(exchangeTakes) == 0 {
		return nil, nil
	}
	namesRefused := func(err error) error {
		return fmt.Errorf(`%w; %s, so a fixed session that holds "=" is written with the issuer field after it, %s; the exchange takes the issuers BROKER_EXCHANGE_K8S_ISSUER names, %s`, err, form.field, form.sessionWithIssuers, oidc.IssuerNames(exchangeTakes))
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
			return nil, fmt.Errorf("%s gives the entry %q no issuer, so it takes the first issuer of BROKER_K8S_OIDC_ISSUER, %q, which BROKER_EXCHANGE_K8S_ISSUER does not name: name the entry's issuers, of %s", setting, text, name, oidc.IssuerNames(exchangeTakes))
		}
		return nil, namesRefused(fmt.Errorf("%s names the issuer %q, which BROKER_EXCHANGE_K8S_ISSUER does not name, got %q", setting, name, text))
	}
	return taken, nil
}

func exchangeEntryIssuers(setting, text, session string, form exchangeIssuerForm, names []string, issuers, exchangeTakes []oidc.NamedIssuer) ([]string, error) {
	if names == nil && sessionNamesIssuers(session, issuers) {
		return nil, fmt.Errorf(`%s gives the entry %q no issuer field, so the entry reads %q, which names issuers of BROKER_K8S_OIDC_ISSUER, as its session: write its issuers in %s, or, for a session of that text, write the issuer field after it`, setting, text, session, form.afterEmptySession)
	}
	return exchangeAccountIssuers(setting, text, form, names, issuers, exchangeTakes)
}

func sessionNamesIssuers(session string, issuers []oidc.NamedIssuer) bool {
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
