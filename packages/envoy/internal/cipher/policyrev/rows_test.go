package policyrev

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestRowsRoundTrip(t *testing.T) {
	rows := Rows{
		Credentials: []CredentialRow{{
			Name:    "github.acme.widgets",
			StoreID: "example/widgets",
			Attributes: CredentialAttributes{
				Kind:            "github-app",
				Owner:           "group:admins@example.com",
				Tier:            "human",
				Admin:           true,
				Project:         "WIDGETS",
				ProjectChannels: "slack",
				Proxied:         true,
				Accounts:        []string{"acme"},
				AppID:           "123",
				Legacy:          map[string]string{"type": "github-app-kms"},
			},
		}},
		Profiles: []ProfileRow{{
			Name:       "github.acme.widgets.read",
			Credential: "github.acme.widgets",
			GitHub:     json.RawMessage(`{"accounts":["acme"]}`),
			Allow:      json.RawMessage(`[{"host":"api.github.com"}]`),
			ProxyKind:  "github",
			Tier:       "human",
		}, {
			Name: "github.acme.widgets.app-operations.dispatch", Credential: "github.acme.widgets", BindingAppID: "456",
			GitHub: json.RawMessage("null"), Allow: json.RawMessage("null"),
		}, {
			Name: "github.acme.gadgets.read", Credential: "github.acme.widgets", ProxyKind: "githubqkacmeqkgadgetsqkread",
			GitHub: json.RawMessage(`{"accounts":["acme"]}`), Allow: json.RawMessage("null"),
			PrivateKind: json.RawMessage(`{"name":"githubqkacmeqkgadgetsqkread","hosts":["api.github.com"],"headers":["authorization"],"variables":[],"ways":["mint"],"allow":null}`),
		}},
		Policies: []PolicyRow{{
			ID:          "acme/widgets-read",
			Effect:      "permit",
			Credentials: []string{"github.acme.widgets"},
			Text:        `permit (principal, action, resource);`,
		}},
	}
	const rowsJSON = `{
		"credentials":[{
			"name":"github.acme.widgets", "store_id":"example/widgets", "attributes":{
				"kind":"github-app", "owner":"group:admins@example.com", "tier":"human", "admin":true,
				"project":"WIDGETS", "project_channels":"slack", "proxied":true, "accounts":["acme"],
				"app_id":"123", "legacy":{"type":"github-app-kms"}
			}
		}],
		"profiles":[{
			"name":"github.acme.widgets.read", "credential":"github.acme.widgets",
			"github":{"accounts":["acme"]}, "allow":[{"host":"api.github.com"}], "proxy_kind":"github",
			"tier":"human"
		},{
			"name":"github.acme.widgets.app-operations.dispatch", "credential":"github.acme.widgets",
			"github":null, "allow":null, "proxy_kind":"", "binding_app_id":"456"
		},{
			"name":"github.acme.gadgets.read", "credential":"github.acme.widgets",
			"github":{"accounts":["acme"]}, "allow":null, "proxy_kind":"githubqkacmeqkgadgetsqkread",
			"private_kind":{"name":"githubqkacmeqkgadgetsqkread","hosts":["api.github.com"],"headers":["authorization"],"variables":[],"ways":["mint"],"allow":null}
		}],
		"policies":[{
			"id":"acme/widgets-read", "effect":"permit", "credentials":["github.acme.widgets"],
			"text":"permit (principal, action, resource);"
		}]
	}`
	t.Run("rows", func(t *testing.T) { checkRowJSON(t, rows, rowsJSON) })
	t.Run("change", func(t *testing.T) {
		checkRowJSON(t, PolicyChange{
			Name:    "github-apps",
			Author:  "broker:conversion",
			Via:     "conversion",
			Put:     rows,
			Removed: []RowKey{{Item: "policy", Key: "acme/obsolete"}},
		}, `{
			"name":"github-apps", "author":"broker:conversion", "via":"conversion",
			"put":`+rowsJSON+`, "removed":[{"item":"policy", "key":"acme/obsolete"}]
		}`)
	})
}

func checkRowJSON[T any](t *testing.T, row T, wantJSON string) {
	t.Helper()
	data, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("JSON = %s, want %s", data, wantJSON)
	}
	var decoded T
	if err := json.Unmarshal([]byte(wantJSON), &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, row) {
		t.Fatalf("decoded = %#v, want %#v", decoded, row)
	}
}
