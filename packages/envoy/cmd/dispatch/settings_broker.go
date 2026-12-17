package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
)

var _ = declareSettingGroup(settingGroup{
	Order: 55,
	Settings: []setting{
		{Name: "DISPATCH_BROKER_URL", Required: "when a repository's merge bot is in stage, drain or land mode",
			Description: "Base URL of the secrets broker the merge bot takes its GitHub profiles from, an absolute http(s) URL. Dispatch mints the identity token of its purpose account at IAM Credentials, trades it for a session the broker serves as `dispatch-writer`, and asks that session for each profile's grant. Set with `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE` or not at all. While a repository is in stage, drain or land mode, the boot asks for each of the bot's five profiles and reads the repository through each, logs `merge bot profile served` or `merge bot profile refused`, and refuses to start when a profile the mode needs failed. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
		{Name: "DISPATCH_BROKER_PROXY_URL", Required: "when DISPATCH_BROKER_URL is set",
			Description: "URL of the broker's airlock proxy, an absolute http(s) URL with no credential. Every GitHub call and git push of the merge bot goes through it with the grant's placeholder, which the proxy swaps for the token it holds; the conflict worker's pushes and fetches for the bot go through it too."},
		{Name: "DISPATCH_BROKER_CA_FILE", Required: "when DISPATCH_BROKER_URL is set",
			Description: "File holding the PEM certificate of the airlock's authority, which the proxy's certificate for each GitHub host chains to, and the one root the merge bot's GitHub calls and pushes trust. Read at startup: a file that cannot be read or holds no certificate refuses startup, naming the setting and not the path."},
		{Name: "DISPATCH_TEST_BROKER_IAM_URL", Required: "no",
			Description: "Origin of a stand-in for Google's IAM Credentials, where a test process mints its purpose account's identity token for the broker in place of `https://iamcredentials.googleapis.com`, for an end-to-end test only and never a real deployment: an absolute http(s) URL with a host and no query or fragment. Read only beside `DISPATCH_BROKER_URL`. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

// brokerSettings are the merge bot's broker settings in the order a refusal names them.
var brokerSettings = []string{"DISPATCH_BROKER_URL", "DISPATCH_BROKER_PROXY_URL", "DISPATCH_BROKER_CA_FILE"}

// mergeBotBroker is the three broker settings as the boot takes them: none set is no broker, and
// all three set the broker whose profiles the merge bot writes with. A partial set refuses the
// start naming each one unset; a URL that is no absolute http(s) URL, or carries a credential, and
// a certificate file that cannot be read or holds no certificate, each refuse it naming the setting
// and never its value. Under the test hooks, DISPATCH_TEST_BROKER_IAM_URL names where the broker's
// identity token is minted; beside no broker it would configure nothing, and is refused.
func mergeBotBroker(env settingValues, testHooksEnabled bool) (brokertokens.Config, error) {
	values := make([]string, len(brokerSettings))
	var unset []string
	for i, name := range brokerSettings {
		values[i] = strings.TrimSpace(env.get(name))
		if values[i] == "" {
			unset = append(unset, name)
		}
	}
	switch len(unset) {
	case len(brokerSettings):
		if strings.TrimSpace(env.get("DISPATCH_TEST_BROKER_IAM_URL")) != "" {
			return brokertokens.Config{}, errors.New("DISPATCH_TEST_BROKER_IAM_URL is read only beside DISPATCH_BROKER_URL")
		}
		return brokertokens.Config{}, nil
	case 0:
	default:
		return brokertokens.Config{}, fmt.Errorf("DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE are set together or not at all: %s %s unset",
			joinNames(unset), pluralIs(len(unset)))
	}
	broker, err := httpURLSetting("DISPATCH_BROKER_URL", "the secrets broker's URL", values[0])
	if err != nil {
		return brokertokens.Config{}, err
	}
	proxy, err := httpURLSetting("DISPATCH_BROKER_PROXY_URL", "the airlock proxy's URL", values[1])
	if err != nil {
		return brokertokens.Config{}, err
	}
	if _, _, err := brokertokens.ReadCertificates(values[2]); err != nil {
		if strings.Contains(err.Error(), "holds no PEM certificate") {
			return brokertokens.Config{}, errors.New("DISPATCH_BROKER_CA_FILE holds no PEM certificate")
		}
		return brokertokens.Config{}, errors.New("DISPATCH_BROKER_CA_FILE cannot be read")
	}
	cfg := brokertokens.Config{BrokerURL: broker, ProxyURL: proxy, CAFile: values[2]}
	if err := testHookURL(env, "DISPATCH_TEST_BROKER_IAM_URL", testHooksEnabled, &cfg.IAMCredentialsURL); err != nil {
		return brokertokens.Config{}, err
	}
	return cfg, nil
}

// joinNames is names as a sentence lists them: a, b and c.
func joinNames(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func pluralIs(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}
