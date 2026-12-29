package ciphertoken_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
)

const (
	firstAccount  = "first@example-project.iam.gserviceaccount.com"
	secondAccount = "second@example-project.iam.gserviceaccount.com"
)

func TestGoogleAccountsMintsEachAccountsOwnToken(t *testing.T) {
	ciphertokentest.NewMetadataStand(t)
	iam := ciphertokentest.NewIAMStand(t)
	accounts := &ciphertoken.GoogleAccounts{Audience: gatewayAudience, IAMCredentialsURL: iam.Server.URL}
	for _, account := range []string{firstAccount, secondAccount} {
		if token, err := accounts.Read(account); err != nil || token != ciphertokentest.IAMIdentityToken {
			t.Fatalf("Read(%s) = %q, %v; want the minted identity token", account, token, err)
		}
	}
	asked := iam.Requests()
	if len(asked) != 2 {
		t.Fatalf("IAM got %d requests, want one per account", len(asked))
	}
	for i, account := range []string{firstAccount, secondAccount} {
		if want := "/v1/projects/-/serviceAccounts/" + account + ":generateIdToken"; asked[i].Path != want {
			t.Errorf("mint %d asked %s, want %s", i, asked[i].Path, want)
		}
		if asked[i].Body["audience"] != gatewayAudience || asked[i].Body["includeEmail"] != true {
			t.Errorf("mint %d's body is %v; want the audience and includeEmail", i, asked[i].Body)
		}
		if asked[i].Authorization != "Bearer "+ciphertokentest.MetadataAccessBearer {
			t.Errorf("mint %d was called with %q, want the pod's own access token", i, asked[i].Authorization)
		}
	}
}

func TestGoogleAccountsRefusesAnEmptyAccount(t *testing.T) {
	metadata := ciphertokentest.NewMetadataStand(t)
	iam := ciphertokentest.NewIAMStand(t)
	accounts := &ciphertoken.GoogleAccounts{Audience: gatewayAudience, IAMCredentialsURL: iam.Server.URL}
	if token, err := accounts.Read(""); err == nil || token != "" || !strings.Contains(err.Error(), "no service account") {
		t.Fatalf("Read(\"\") = %q, %v; want a refusal naming no account", token, err)
	}
	if paths := metadata.Paths(); len(paths) != 0 || len(iam.Requests()) != 0 {
		t.Fatalf("a refused Read asked the metadata server %v and IAM %d times; want nothing", paths, len(iam.Requests()))
	}
}

func TestGoogleAccountsSharesOneReaderPerAccount(t *testing.T) {
	metadata := ciphertokentest.NewMetadataStand(t)
	iam := ciphertokentest.NewIAMStand(t)
	accounts := &ciphertoken.GoogleAccounts{Audience: gatewayAudience, IAMCredentialsURL: iam.Server.URL}
	for range 2 {
		if _, err := accounts.Read(firstAccount); err != nil {
			t.Fatalf("Read(%s): %v", firstAccount, err)
		}
	}
	if got := len(iam.Requests()); got != 2 {
		t.Fatalf("two reads minted %d times, want twice", got)
	}
	if got := metadata.Asked(ciphertokentest.MetadataTokenPath); got != 1 {
		t.Fatalf("two reads of one account asked the metadata server for the access token %d times, want once", got)
	}
}
