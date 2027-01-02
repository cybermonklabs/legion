package cipherclient

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
)

func TestNewRefusesOnlyASpellingOfLocalhostThatGoSendsToAProxy(t *testing.T) {
	t.Parallel()
	for address, refused := range map[string]bool{
		"http://LOCALHOST:8443":        true,
		" HTTP://Localhost:8443/ ":     true,
		"http://localhost.:8443":       true,
		"http://localhost:8443":        false,
		"http://127.0.0.1:8443":        false,
		"http://[::1]:8443":            false,
		"https://LOCALHOST:8443":       false,
		"http://broker.example.test":   false,
		"http://localhost.example.com": false,
	} {
		_, err := New(Config{BrokerURL: cipheraddr.New(address), Key: testKey(t), Subject: NewMetadataIdentity("example-audience", os.Getenv)})
		if (err != nil) != refused || (refused && !strings.Contains(err.Error(), "HTTP_PROXY")) {
			t.Errorf("New for a broker at %q = %v, want a refusal: %t", address, err, refused)
		}
	}
}

func TestACredentialsFileHoldsNoAddressAtASpellingOfLocalhostThatGoSendsToAProxy(t *testing.T) {
	const impersonation = `"service_account_impersonation_url":"https://iam.example.test/robot@example.iam.gserviceaccount.com:generateAccessToken"`
	known := []string{"token_url", "token_uri", "credential_source", "service_account_impersonation_url", "source_credentials", "headers", "url"}
	otherFields := ""
	for _, row := range []struct{ name, kind, fields, field string }{
		{"token_url", "external_account", `"token_url":"http://LOCALHOST:1/canary",` + impersonation, "token_url"},
		{"impersonation", "external_account", `"service_account_impersonation_url":"http://localhost.:1/canary/robot@example.iam.gserviceaccount.com:generateAccessToken"`, "service_account_impersonation_url"},
		{"source url", "external_account", `"credential_source":{"url":"http://LOCALHOST:1/canary"},` + impersonation, "credential_source.url"},
		{"AWS region", "external_account", `"credential_source":{"region_url":"http://LOCALHOST:1/canary"},` + impersonation, "credential_source.region_url"},
		{"AWS session token", "external_account", `"credential_source":{"imdsv2_session_token_url":"http://LOCALHOST:1/canary"},` + impersonation, "credential_source.imdsv2_session_token_url"},
		{"a service account's token_uri", "service_account", `"token_uri":"http://LOCALHOST:1/canary"`, "token_uri"},
		{"a workforce login's token_url", "external_account_authorized_user", `"token_url":"http://LOCALHOST:1/canary"`, "token_url"},
		{"an impersonated login's source", "impersonated_service_account", `"source_credentials":{"type":"service_account","token_uri":"http://LOCALHOST:1/canary"}`, "source_credentials.token_uri"},
		{"beside a number out of range", "external_account", `"unread":1e400,"token_url":"http://LOCALHOST:1/canary",` + impersonation, "token_url"},
		{"a repeated key whose last value is null", "service_account", `"token_uri":"http://LOCALHOST:1/canary","token_uri":null`, "token_uri"},
		{"a field with a line break", "service_account", `"token\nuri":"http://LOCALHOST:1/canary"`, "*"},
		{"a field whose name is an address with a secret", "service_account", `"https://example.test/?access_token=canary":"http://LOCALHOST:1/"`, "*"},
		{"such a field below a known one", "external_account", `"credential_source":{"headers":{"canary":{"url":"http://LOCALHOST:1/"}}},` + impersonation, "*"},
		{"a known name in a place of its own", "service_account", `"canary":{"token_uri":"http://LOCALHOST:1/"}`, "*"},
		{"control: this machine", "external_account", `"token_url":"http://localhost:1/sts",` + impersonation, ""},
		{"control: AWS metadata", "external_account", `"token_url":"https://sts.example.test/token","credential_source":{"environment_id":"aws1",` +
			`"region_url":"http://169.254.169.254/zone","url":"http://169.254.169.254/keys","imdsv2_session_token_url":"http://169.254.169.254/token"},` + impersonation, ""},
		{"control: the word in no address", "external_account", `"client_id":"LOCALHOST","token_url":"https://sts.example.test/LOCALHOST",` + impersonation, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			refusal := func(text string) bool {
				if strings.ContainsAny(text, "\n") || strings.Contains(text, "canary") {
					return false
				}
				if row.field != "*" {
					return strings.Contains(text, " "+row.field+" "+cipheraddr.ErrProxiedLocalhost.Error())
				}
				return strings.Contains(text, cipheraddr.ErrProxiedLocalhost.Error()) &&
					!slices.ContainsFunc(known, func(field string) bool { return strings.Contains(text, field) })
			}
			data := `{"type":"` + row.kind + `",` + row.fields + `}`
			reason := CredentialsFileFailure([]byte(data))
			if (reason != "" || row.field != "") && !refusal(reason) {
				t.Errorf("CredentialsFileFailure = %q, want a refusal that names %q alone", reason, row.field)
			}
			if row.field == "*" {
				if otherFields == "" {
					otherFields = reason
				} else if reason != otherFields {
					t.Errorf("CredentialsFileFailure = %q, and %q for another field it does not name; want the same refusal", reason, otherFields)
				}
			}
			path := filepath.Join(t.TempDir(), "credentials.json")
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv(credentialsFileVar, path)
			source, _, err := externalAccountFor("example-audience", os.Getenv)
			switch {
			case row.kind != "external_account":
				if source != nil || err != nil {
					t.Errorf("externalAccountFor took a %s file, or failed on it: %v", row.kind, err)
				}
			case row.field == "":
				if source == nil || err != nil {
					t.Errorf("externalAccountFor refused the file: %v", err)
				}
			case !errors.Is(err, cipheraddr.ErrProxiedLocalhost) || !strings.Contains(err.Error(), credentialsFileVar) || !refusal(err.Error()):
				t.Errorf("externalAccountFor = %v, want a refusal that names %s and %q alone", err, credentialsFileVar, row.field)
			}
		})
	}
}
