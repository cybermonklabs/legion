package config

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	natsLoginURLSetting       = "BROKER_NATS_LOGIN_URL"
	natsLoginTokenFileSetting = "BROKER_NATS_LOGIN_TOKEN_FILE"
	natsLoginPublicURLSetting = "BROKER_NATS_LOGIN_PUBLIC_URL"
)

// NATSLoginProgram is the login of the NATS hub that runs outside the broker and answers the hub in its place. The
// broker asks it at URL with the token in TokenFile, and names PublicURL to whoever has to ask it themselves.
type NATSLoginProgram struct{ URL, TokenFile, PublicURL string }

func loadNATS(getenv func(string) string, identities boot.Settings) (NATSCallout, error) {
	program, err := loadNATSLoginProgram(getenv)
	if err != nil {
		return NATSCallout{}, err
	}
	if program.URL == "" {
		return loadNATSCallout(getenv, identities)
	}
	if _, err := loadNATSLoginAway(getenv, identities, program); err != nil {
		return NATSCallout{}, err
	}
	return NATSCallout{}, fmt.Errorf("%s is set, and this release of the broker cannot leave the NATS hub to another program yet: unset it", natsLoginURLSetting)
}

func loadNATSLoginProgram(getenv func(string) string) (NATSLoginProgram, error) {
	program := NATSLoginProgram{
		URL:       strings.TrimSpace(getenv(natsLoginURLSetting)),
		TokenFile: strings.TrimSpace(getenv(natsLoginTokenFileSetting)),
		PublicURL: strings.TrimSpace(getenv(natsLoginPublicURLSetting)),
	}
	for _, beside := range []struct{ setting, value string }{
		{natsLoginTokenFileSetting, program.TokenFile},
		{natsLoginPublicURLSetting, program.PublicURL},
	} {
		if (beside.value == "") != (program.URL == "") {
			return NATSLoginProgram{}, fmt.Errorf("%s and %s are set together or not at all: both are about the program that answers the NATS hub in the broker's place", natsLoginURLSetting, beside.setting)
		}
	}
	if program.URL == "" {
		return NATSLoginProgram{}, nil
	}
	if err := httpURLSetting(natsLoginURLSetting, program.URL); err != nil {
		return NATSLoginProgram{}, err
	}
	if !signInIssuerOK(program.PublicURL) {
		return NATSLoginProgram{}, fmt.Errorf("%s must be an absolute https URL, or http to a loopback host: %q", natsLoginPublicURLSetting, redact.URL(program.PublicURL))
	}
	for _, address := range []struct {
		setting string
		value   *string
	}{
		{natsLoginURLSetting, &program.URL},
		{natsLoginPublicURLSetting, &program.PublicURL},
	} {
		parsed, err := url.Parse(*address.value)
		if err != nil || parsed.User != nil || strings.Trim(parsed.Path, "/") != "" || strings.ContainsAny(*address.value, "?#") {
			return NATSLoginProgram{}, fmt.Errorf("%s must be an address alone, with no path, query, fragment or credential: %q", address.setting, redact.URL(*address.value))
		}
		*address.value = strings.TrimRight(*address.value, "/")
	}
	return program, nil
}

// loadNATSLoginAway reads what the broker still needs of the hub while program answers it. It reads no key of the
// login, since the broker may hold none any more, and no other setting that only an answer to the hub needs.
func loadNATSLoginAway(getenv func(string) string, identities boot.Settings, program NATSLoginProgram) (NATSCallout, error) {
	held, err := natsSwitch(getenv, natsHoldReadSetting)
	if err != nil {
		return NATSCallout{}, err
	}
	if held {
		return NATSCallout{}, fmt.Errorf("%s is true beside %s, and the program there does not know whom the broker holds: it would let in writers that the broker keeps out", natsHoldReadSetting, natsLoginURLSetting)
	}
	settings := NATSCallout{LoginProgram: program}
	if settings.Services, err = ParseNATSServices(getenv(NATSServicesVariable), identities); err != nil {
		return NATSCallout{}, err
	}
	if settings.ServerNames, err = parseNATSServerNames(getenv(NATSServerNamesVariable), settings.Services); err != nil {
		return NATSCallout{}, err
	}
	if settings.SessionPaths.Install, err = parseNATSNativeInstall(getenv(NATSNativeInstallVariable)); err != nil {
		return NATSCallout{}, err
	}
	if settings.URLs, err = parseHubURLs("BROKER_NATS_URLS", getenv("BROKER_NATS_URLS"), "BROKER_ENVOY_WAKE_TOKEN_FILE"); err != nil {
		return NATSCallout{}, err
	}
	return settings, nil
}
