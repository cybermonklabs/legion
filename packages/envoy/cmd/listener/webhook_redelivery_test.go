package main

import (
	"encoding/base64"
	"encoding/pem"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// redeliveryEnv is a getenv over settings, answering "" for any other name, as os.Getenv answers
// an unset variable.
func redeliveryEnv(settings map[string]string) func(string) string {
	return func(name string) string { return settings[name] }
}

// redeliveryOn is ENVOY_WEBHOOK_REDELIVERY on with the App's client ID and key, the least a sweep
// needs, beside extra.
func redeliveryOn(t *testing.T, extra map[string]string) map[string]string {
	t.Helper()
	_, pem := githubtest.Key(t)
	settings := map[string]string{
		webhookRedeliveryEnv:         "on",
		webhookRedeliveryClientIDEnv: "Iv1.settings",
		webhookRedeliveryKeyEnv:      pem,
	}
	for name, value := range extra {
		settings[name] = value
	}
	return settings
}

// ENVOY_WEBHOOK_REDELIVERY is on or off, off when unset or empty; any other value refuses the
// start naming the variable, since a misspelt value would otherwise leave every failed delivery
// unasked without a word. Fails if the sweep starts on a value other than on, or if a misspelling
// is read as off.
func TestWebhookRedeliveryIsOnOrOffAndRefusesAnythingElse(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "off"} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(map[string]string{webhookRedeliveryEnv: value}))
		if err != nil || settings != nil {
			t.Errorf("%s=%q: settings %+v, error %v; want the sweep off", webhookRedeliveryEnv, value, settings, err)
		}
	}
	settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, nil)))
	if err != nil || settings == nil || settings.github == nil {
		t.Fatalf("%s=on with a client ID and a key: settings %+v, error %v; want the sweep on", webhookRedeliveryEnv, settings, err)
	}
	for _, value := range []string{"1", "true", "ON", "On", "yes", " on", "on "} {
		on := redeliveryOn(t, map[string]string{webhookRedeliveryEnv: value})
		if settings, err := webhookRedeliverySetting(redeliveryEnv(on)); err == nil || settings != nil || !strings.Contains(err.Error(), webhookRedeliveryEnv+"=") {
			t.Errorf("%s=%q: settings %+v, error %v; want a refusal naming %s", webhookRedeliveryEnv, value, settings, err, webhookRedeliveryEnv)
		}
	}
}

// A sweep that is on reads the client ID it was given, keeps the bucket's unprefixed keys with no
// hook, and calls GitHub's own API with no base set; a deployed build sweeps every
// redeliver.Interval. Fails if the listener drops or alters the client ID its token names, sets a
// hook nobody configured (the sweep would then read none of legion-envoy's records), calls another
// API origin by default, or sweeps on another interval than the package's.
func TestWebhookRedeliveryOnTakesItsDefaults(t *testing.T) {
	t.Parallel()
	settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryClientIDEnv: "  Iv1.settings  "})))
	if err != nil {
		t.Fatalf("%s=on: %v", webhookRedeliveryEnv, err)
	}
	if settings.clientID != "Iv1.settings" || settings.hook != "" || settings.apiBase != "https://api.github.com" {
		t.Errorf("settings: client ID %q, hook %q, API base %q; want Iv1.settings, no hook and https://api.github.com",
			settings.clientID, settings.hook, settings.apiBase)
	}
	if listenerWebhookRedeliveryInterval != redeliver.Interval {
		t.Errorf("a build that sets no interval sweeps every %s, want redeliver.Interval (%s)", listenerWebhookRedeliveryInterval, redeliver.Interval)
	}
}

// The key is read as a PEM, or as the base64 of one, as GKE Secret Sync and a Secret's data each
// hand it over. Fails if either form is refused, which would stop the listener a deployment
// configured with the other.
func TestWebhookRedeliveryReadsTheKeyAsAPEMOrItsBase64(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	for name, key := range map[string]string{
		"PEM":                                 pem,
		"base64 of a PEM":                     base64.StdEncoding.EncodeToString([]byte(pem)),
		"base64 of a PEM ending in a newline": base64.StdEncoding.EncodeToString([]byte(pem)) + "\n",
	} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryKeyEnv: key})))
		if err != nil || settings == nil || settings.github == nil {
			t.Errorf("a key given as a %s: settings %+v, error %v; want the sweep on", name, settings, err)
		}
	}
}

// On without the App's client ID, or without its key, refuses the start naming the missing
// setting: with no key there is nothing to sign the App's token with, and with no client ID no
// issuer to name in it. Fails if the listener starts a sweep that can make no call GitHub takes.
func TestWebhookRedeliveryOnNeedsTheClientIDAndTheKey(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{webhookRedeliveryClientIDEnv, webhookRedeliveryKeyEnv} {
		for _, value := range []string{"", "   "} {
			settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{missing: value})))
			if err == nil || settings != nil || !strings.Contains(err.Error(), missing) {
				t.Errorf("%s=on with %s=%q: settings %+v, error %v; want a refusal naming %s", webhookRedeliveryEnv, missing, value, settings, err, missing)
			}
		}
	}
}

// A key that cannot be read refuses the start naming ENVOY_WEBHOOK_REDELIVERY_APP_KEY, and the
// refusal quotes no part of the value: a start's error reaches the pod's log, which more people
// read than the Secret. Fails if a refusal names another setting, or carries the key's text in
// any form it was given.
func TestWebhookRedeliveryRefusesAnUnreadableKeyWithoutQuotingIt(t *testing.T) {
	t.Parallel()
	const material = "U0VDUkVUS0VZTUFURVJJQUw" // the base64 of SECRETKEYMATERIAL, less its padding
	for name, key := range map[string]string{
		"text that is no base64":     "not!base64-" + material,
		"base64 of no PEM":           base64.StdEncoding.EncodeToString([]byte("SECRETKEYMATERIAL, no PEM block")),
		"a PEM of no private key":    "-----BEGIN CERTIFICATE-----\n" + material + "=\n-----END CERTIFICATE-----\n",
		"a PEM whose key is garbage": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("SECRETKEYMATERIAL")})),
	} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryKeyEnv: key})))
		if err == nil || settings != nil {
			t.Errorf("a key that is %s: settings %+v, error %v; want a refusal", name, settings, err)
			continue
		}
		text := err.Error()
		if !strings.Contains(text, webhookRedeliveryKeyEnv) {
			t.Errorf("a key that is %s: the refusal %q does not name %s", name, text, webhookRedeliveryKeyEnv)
		}
		for _, part := range []string{key, strings.TrimSpace(key), material, "SECRETKEYMATERIAL"} {
			if strings.Contains(text, part) {
				t.Errorf("a key that is %s: the refusal %q quotes the key", name, text)
			}
		}
	}
}

// A hook is a name redeliver.ValidHook takes, kept as given; any other refuses the start naming
// ENVOY_WEBHOOK_REDELIVERY_HOOK. Fails if the listener keeps state under a hook whose keys the
// bucket cannot hold or the App hook's keys would meet, or drops the hook it was given.
func TestWebhookRedeliveryHookIsValidated(t *testing.T) {
	t.Parallel()
	settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryHookEnv: "legion-envoy_2"})))
	if err != nil || settings == nil || settings.hook != "legion-envoy_2" {
		t.Errorf("%s=legion-envoy_2: settings %+v, error %v; want that hook", webhookRedeliveryHookEnv, settings, err)
	}
	for _, hook := range []string{"two words", "a.b", "star*", strings.Repeat("h", 65), "hold", "answers", "gate"} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryHookEnv: hook})))
		if err == nil || settings != nil || !strings.Contains(err.Error(), webhookRedeliveryHookEnv) {
			t.Errorf("%s=%q: settings %+v, error %v; want a refusal naming %s", webhookRedeliveryHookEnv, hook, settings, err, webhookRedeliveryHookEnv)
		}
	}
}

// The API base is an absolute http(s) URL with a host and nothing a request's error would carry
// into the log: a user, a password, a query or a fragment. Any other refuses the start naming
// ENVOY_WEBHOOK_REDELIVERY_GITHUB_API_BASE, quoting no password. Fails if the listener takes a
// base the REST client cannot call, or one whose credential each failed call would log.
func TestWebhookRedeliveryAPIBaseIsAnHTTPURLWithAHostAndNoCredential(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"https://ghe.example.com/api/v3", "http://127.0.0.1:8080"} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryAPIBaseEnv: base})))
		if err != nil || settings == nil || settings.apiBase != base {
			t.Errorf("%s=%q: settings %+v, error %v; want that base", webhookRedeliveryAPIBaseEnv, base, settings, err)
		}
	}
	const secretPart = "hunter2pass"
	for _, base := range []string{
		"api.github.com",
		"ftp://api.github.com",
		"https://",
		"https:///repos",
		"https://user:" + secretPart + "@api.github.com",
		"https://" + secretPart + "@api.github.com",
		"https://api.github.com/x@" + secretPart,
		"https://api.github.com/?token=" + secretPart,
		"https://api.github.com/?",
		"https://api.github.com/#" + secretPart,
		"https://api.github.com/" + "\x7f",
	} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryAPIBaseEnv: base})))
		if err == nil || settings != nil || !strings.Contains(err.Error(), webhookRedeliveryAPIBaseEnv) {
			t.Errorf("%s=%q: settings %+v, error %v; want a refusal naming %s", webhookRedeliveryAPIBaseEnv, base, settings, err, webhookRedeliveryAPIBaseEnv)
			continue
		}
		if strings.Contains(err.Error(), secretPart) {
			t.Errorf("%s=%q: the refusal %q quotes the credential", webhookRedeliveryAPIBaseEnv, base, err)
		}
	}
}

// A setting the sweep alone reads, set while ENVOY_WEBHOOK_REDELIVERY is unset or off, refuses
// the start naming both, so a configuration applied in part (the key rolled out, the switch not)
// is loud rather than a listener that sweeps nothing; the key's refusal names it and quotes none
// of it. Fails if such a listener starts, or its refusal leaves out the switch it needs.
func TestWebhookRedeliverySettingsSetWhileOffRefuseTheStart(t *testing.T) {
	t.Parallel()
	const material = "U0VDUkVUS0VZTUFURVJJQUw" // the base64 of SECRETKEYMATERIAL, less its padding
	key := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("SECRETKEYMATERIAL")}))
	for _, name := range webhookRedeliveryOnlySettings {
		value := "set"
		if name == webhookRedeliveryKeyEnv {
			value = key
		}
		for _, sweep := range []string{"", "off"} {
			settings, err := webhookRedeliverySetting(redeliveryEnv(map[string]string{webhookRedeliveryEnv: sweep, name: value}))
			if err == nil || settings != nil {
				t.Errorf("%s with %s=%q: settings %+v, error %v; want a refusal", name, webhookRedeliveryEnv, sweep, settings, err)
				continue
			}
			text := err.Error()
			if !strings.Contains(text, name) || !strings.Contains(text, webhookRedeliveryEnv+"=on") {
				t.Errorf("%s with %s=%q: the refusal %q names neither the setting nor %s=on", name, webhookRedeliveryEnv, sweep, text, webhookRedeliveryEnv)
			}
			if strings.Contains(text, material) {
				t.Errorf("%s with %s=%q: the refusal %q quotes the key", name, webhookRedeliveryEnv, sweep, text)
			}
		}
	}
	// A blank value is no setting, as it is for every other optional setting the listener reads.
	if settings, err := webhookRedeliverySetting(redeliveryEnv(map[string]string{webhookRedeliveryHookEnv: "  "})); err != nil || settings != nil {
		t.Errorf("a blank %s with the sweep off: settings %+v, error %v; want the sweep off", webhookRedeliveryHookEnv, settings, err)
	}
}
