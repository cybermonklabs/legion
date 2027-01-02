package requests

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/githubname"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

func TestMetadataDocumentsUseMintedShapes(t *testing.T) {
	t.Parallel()
	expires := time.Date(2026, 12, 7, 10, 11, 12, 123456789, time.FixedZone("offset", 3600))
	installations := []secrets.Installation{{Account: "Acme", ID: 41}, {Account: "Ada", ID: 42}}
	github, err := (secrets.GitHubInstallationsRelease{Installations: map[string]secrets.GitHubInstallationRelease{
		"Acme": {InstallationID: 41, Token: "acme-token", ExpiresAt: expires},
		"Ada":  {InstallationID: 42, Token: "ada-token", ExpiresAt: expires},
	}}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	identity := secrets.AzureLoginValue{TenantID: "tenant", ClientID: "client"}
	azure, err := (secrets.AzureLoginRelease{TenantID: identity.TenantID, ClientID: identity.ClientID, FederatedToken: "azure-token", ExpiresAt: expires}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, secretType, form, value string
		metadata                      secrets.Metadata
	}{
		{"app installations", policy.TypeGitHubApp, githubname.ValueInstallations, github, secrets.Metadata{Installations: installations}},
		{"stored installations", policy.TypeGitHubInstallations, githubname.ValueInstallations, github, secrets.Metadata{Installations: installations}},
		{"azure identity", policy.TypeAzureLogin, "", azure, secrets.Metadata{Azure: identity}},
	} {
		t.Run(row.name, func(t *testing.T) {
			discovered, err := metadataSplit(row.secretType, row.form, row.metadata, expires)
			if err != nil {
				t.Fatal(err)
			}
			minted, err := airlockSplitOf("", row.secretType, row.form, row.value)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(discovered.slots(), minted.slots()) || !reflect.DeepEqual(discovered.installations, minted.installations) || discovered.azure != minted.azure {
				t.Fatalf("metadata identities or slots differ from the minted document: metadata %+v; minted %+v", discovered, minted)
			}
			placeholders := map[string]string{}
			for slot, value := range discovered.values {
				if value != "" {
					t.Errorf("metadata slot %s holds a token", slot)
				}
				placeholders[slot] = "placeholder-" + slot
			}
			got, err := discovered.fill(placeholders)
			if err != nil {
				t.Fatal(err)
			}
			want, err := minted.fill(placeholders)
			if err != nil || got != want {
				t.Fatalf("metadata document = %s, want minted shape %s, error %v", got, want, err)
			}
		})
	}
}

func TestMetadataDocumentsRefuseAmbiguousIdentities(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, secretType string
		metadata         secrets.Metadata
	}{
		{"no installation", policy.TypeGitHubApp, secrets.Metadata{}},
		{"repeated account", policy.TypeGitHubApp, secrets.Metadata{Installations: []secrets.Installation{{Account: "Acme", ID: 41}, {Account: "Acme", ID: 42}}}},
		{"case collision", policy.TypeGitHubApp, secrets.Metadata{Installations: []secrets.Installation{{Account: "Acme", ID: 41}, {Account: "acme", ID: 42}}}},
		{"no tenant", policy.TypeAzureLogin, secrets.Metadata{Azure: secrets.AzureLoginValue{ClientID: "client"}}},
		{"no client", policy.TypeAzureLogin, secrets.Metadata{Azure: secrets.AzureLoginValue{TenantID: "tenant"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			split, err := metadataSplit(row.secretType, "", row.metadata, time.Now())
			if !errors.Is(err, ErrAirlockValueShape) || split.values != nil {
				t.Fatalf("metadata split = %+v, %v; want no slots and ErrAirlockValueShape", split, err)
			}
		})
	}
}
