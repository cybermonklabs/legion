package main

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"
)

// Store-specific wire fields survive the CLI's decode and encode alongside
// the fields that the CLI interprets itself.
func TestSettingsKeepEachStoresFields(t *testing.T) {
	t.Parallel()
	const common = `"google_exchange_audience":"agent-secrets-vm",
		"secret_type_tag":true,"approver_fields":true,
		"judge_keys":{"EXAMPLE_READ":{"seconds":900,"guidance":"explain the read","source":"EXAMPLE_KEY"}},
		"kinds":[{"name":"example","variables":[]},{"name":"github","variables":["GH_TOKEN"]}]`
	for _, row := range []struct {
		name, store, prefix, storeJSON string
		fields                         map[string]string
	}{
		{
			name: "aws", store: "aws-secrets-manager", prefix: "example/agent-secrets/",
			storeJSON: `"store":"aws-secrets-manager","secrets_prefix":"example/agent-secrets/",
				"aws_region":"us-east-1","aws_account_id":"111122223333",
				"kms_key_arn":"arn:aws:kms:us-east-1:111122223333:key/example"`,
			fields: map[string]string{"aws_region": "us-east-1", "aws_account_id": "111122223333",
				"kms_key_arn": "arn:aws:kms:us-east-1:111122223333:key/example"},
		},
		{
			name: "gcp", store: "gcp-secret-manager", prefix: "projects/1234/secrets/agent-secrets-",
			storeJSON: `"store":"gcp-secret-manager","secrets_prefix":"projects/1234/secrets/agent-secrets-",
				"gcp_project":"1234","kms_key_name":"projects/example/locations/global/keyRings/example/cryptoKeys/example"`,
			fields: map[string]string{"gcp_project": "1234",
				"kms_key_name": "projects/example/locations/global/keyRings/example/cryptoKeys/example"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw := []byte("{" + row.storeJSON + "," + common + "}")
			var wire map[string]any
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			var settings Settings
			if err := json.Unmarshal(raw, &settings); err != nil {
				t.Fatal(err)
			}
			if settings.Store != row.store || settings.SecretsPrefix != row.prefix ||
				settings.GoogleExchangeAudience != "agent-secrets-vm" || !settings.SecretTypeTag || !settings.ApproverFields {
				t.Errorf("decoded settings = %+v, want store %s, prefix %s, audience agent-secrets-vm and both capabilities", settings, row.store, row.prefix)
			}
			if !maps.Equal(settings.Fields, row.fields) {
				t.Errorf("decoded store fields = %v, want %v", settings.Fields, row.fields)
			}
			again, err := json.Marshal(settings)
			if err != nil {
				t.Fatal(err)
			}
			var encoded map[string]any
			if err := json.Unmarshal(again, &encoded); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(encoded, wire) {
				t.Errorf("Settings encode as\n%s\nwant the input fields\n%s", again, raw)
			}
		})
	}
}

// TestAnUnknownStoreIsRefusedBeforeAnyCall: settings that name a store this build does not
// register (store "example-store") make each secret form exit 1, naming that store, before it
// opens any store's client: no AWS client is loaded, no Secret Manager client dialled, and no
// memory store opened.
//
//nolint:paralleltest // t.Setenv through startSecretBrokerWith and storeOpens (gcptest.UseLentAccessToken); swaps secretStdin (refuseValueReads)
func TestAnUnknownStoreIsRefusedBeforeAnyCall(t *testing.T) {
	stores, opened := storeOpens(t)
	// The settings carry every field the AWS store reads, so a form that fell back to a store it
	// registers would get as far as opening that store's client, which storeOpens counts.
	settings := awsTestSettings()
	settings.Store = "example-store"
	startSecretBrokerWith(t, settings, alwaysServed)
	refuseValueReads(t)
	for _, form := range [][]string{{"list"}, {"show", "HELD_KEY"}, {"create", "NEW_KEY", "--owner", "shared", "--tier", "agent"}, {"set", "HELD_KEY"}, {"retag", "HELD_KEY", "--tier", "human"}, {"delete", "HELD_KEY"}, {"restore", "HELD_KEY"}} {
		_, stderr, code := runSecretOn(t, stores, form...)
		if code != 1 || !strings.Contains(stderr, `unknown secret store "example-store"`) {
			t.Errorf("secret %s: exit %d, stderr %q; want exit 1 naming unknown secret store \"example-store\"", strings.Join(form, " "), code, stderr)
		}
	}
	if n := opened(); n != 0 {
		t.Errorf("the forms opened %d store clients for a store this build does not register, want none", n)
	}
}
