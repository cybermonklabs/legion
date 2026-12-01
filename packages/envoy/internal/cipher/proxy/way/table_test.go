// packages/envoy/internal/cipher/proxy/way/table_test.go
//
// The five rows of way.New: each holds its code, the names are the refusals' order, at most one
// row fills a slot, a row that claims a token request answers it, the settings change only the
// rows' code, and the sign row splits a stored AWS pair into the slots main splits it into.
package way_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/proxy/way"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/slot"
)

// rowFaults is every fault of table that would let a way be written down with no code to put its
// credential in: a row of nil code, an empty or repeated name, and no swap row for NoKind to read
// the others as.
func rowFaults(table way.Table) []string {
	var faults []string
	seen := map[string]bool{}
	for _, row := range table {
		switch {
		case row.Name == "":
			faults = append(faults, "a row with no name")
		case seen[row.Name]:
			faults = append(faults, row.Name+" twice")
		}
		seen[row.Name] = true
		if row.Code == nil {
			faults = append(faults, row.Name+" holds no code")
		}
	}
	if table.Plain().Code == nil {
		faults = append(faults, "no swap row")
	}
	return faults
}

// TestEveryRowHoldsItsCode: every row of the table holds its code, under a name no other row has,
// the swap row among them, and the names are the order proxyrules' refusals name them in. The
// control is the same check on a copy whose sign row holds no code, which must name sign.
func TestEveryRowHoldsItsCode(t *testing.T) {
	table := way.New(way.Settings{})
	if faults := rowFaults(table); len(faults) != 0 {
		t.Errorf("way.New's table: %v; want every row holding its code under a name of its own, and a swap row", faults)
	}
	if got, want := table.Names(), []string{"swap", "mint", "sign", "exchange", "dpop"}; !slices.Equal(got, want) {
		t.Errorf("Names() = %v; want %v, the order proxyrules' refusals name them in", got, want)
	}
	if got := table.Plain(); got.Name != proxyrules.WaySwap {
		t.Errorf("Plain() = %+v; want the swap row", got)
	}

	broken := slices.Clone(table)
	for i := range broken {
		if broken[i].Name == proxyrules.WaySign {
			broken[i].Code = nil
		}
	}
	if faults := rowFaults(broken); !slices.Equal(faults, []string{"sign holds no code"}) {
		t.Errorf("the check on a table whose sign row holds no code reported %v; want [sign holds no code]", faults)
	}
}

// TestEachSlotIsFilledByOneRowAtMost: no slot a release writes, and no access slot, is filled by
// two rows, and exactly one fills the access slot, which shows the probe sees a filling row.
func TestEachSlotIsFilledByOneRowAtMost(t *testing.T) {
	table := way.New(way.Settings{})
	for _, s := range []string{slot.Value, slot.AWSAccessKeyID, slot.AWSSecretAccessKey, slot.AWSSessionToken, slot.GitHubPrefix + "acme", slot.AzureFederated, slot.AzureAccessPrefix + "e30"} {
		var filling []string
		for _, row := range table {
			if filler, ok := row.Code.(way.Filler); ok && filler.Fills(s) {
				filling = append(filling, row.Name)
			}
		}
		want := 0
		if s == slot.AzureAccessPrefix+"e30" {
			want = 1
		}
		if len(filling) != want {
			t.Errorf("the slot %q is filled by %v; want %d row(s)", s, filling, want)
		}
	}
}

// TestEveryAnsweringRowAnswers: a row whose Claims takes a token request as its own to answer can
// answer it.
func TestEveryAnsweringRowAnswers(t *testing.T) {
	claimed := 0
	for _, row := range way.New(way.Settings{}) {
		c := &way.Call{Request: httptest.NewRequest(http.MethodPost, "https://example.com/t/oauth2/v2.0/token", nil), Slot: slot.Value}
		if _, answers := row.Code.Claims(c); !answers {
			continue
		}
		claimed++
		if _, ok := row.Code.(way.Answerer); !ok {
			t.Errorf("the %s row claims a token request and cannot answer it", row.Name)
		}
	}
	if claimed == 0 {
		t.Error("no row claimed a token request; want the exchange row's, the control that the probe reaches a claiming row")
	}
}

// grantTokens is a GrantTokens that mints nothing a test reads.
type grantTokens struct{}

func (grantTokens) MintGrantToken(context.Context, oauthstore.MintedGrant, string) (string, error) {
	return "minted", nil
}

// TestSettingsChangeOnlyTheRowsCode: the table built with no settings and the one built with every
// setting answer the same rows but for their code, so cipherd's profiles reader, which builds it
// with none, and its airlock, which builds it with all, read the same names and the same lookups;
// only the second mints a minted grant's token.
func TestSettingsChangeOnlyTheRowsCode(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	bare := way.New(way.Settings{})
	full := way.New(way.Settings{HashBudget: 1 << 20, AzureAuthority: "login.example.net", DPoPKey: key, GrantTokens: grantTokens{}, GrantKey: "the-pod-thumbprint"})
	if len(bare) != len(full) {
		t.Fatalf("the tables hold %d and %d rows; want the same", len(bare), len(full))
	}
	for i := range bare {
		a, b := bare[i], full[i]
		a.Code, b.Code = nil, nil
		if !reflect.DeepEqual(a, b) {
			t.Errorf("row %d with no settings is %+v and with every setting %+v; want them equal but for their code", i, a, b)
		}
	}
	if _, ok := bare.GrantMinter(); ok {
		t.Error("the table with no settings has a GrantMinter; want none, since it was given no tokens")
	}
	if _, ok := full.GrantMinter(); !ok {
		t.Error("the table with every setting has no GrantMinter; want the dpop row's")
	}
}

// TestTheSignRowSplitsTheFieldsMainSplits: a stored AWS pair's fields fill the slots main's release
// fills, written here as the literal wire names (the secret key's in two halves, as slot.go writes
// it for the public leak check), and no other row splits a stored value into fields.
func TestTheSignRowSplitsTheFieldsMainSplits(t *testing.T) {
	for _, row := range way.New(way.Settings{}) {
		if row.Name != proxyrules.WaySign {
			if row.Stored != nil {
				t.Errorf("the %s row splits a stored value by %+v; want no fields", row.Name, *row.Stored)
			}
			continue
		}
		if row.Stored == nil {
			t.Fatal("the sign row splits no stored value into fields; want the AWS pair's")
		}
		wantRequired := map[string]string{"access_key_id": "aws-access-key-id", "secret_access_key": "aw" + "s-secret-access-key"}
		wantOptional := map[string]string{"session_token": "aws-session-token"}
		if !maps.Equal(row.Stored.Required, wantRequired) || !maps.Equal(row.Stored.Optional, wantOptional) {
			t.Errorf("the sign row's fields are %v and %v; want %v and %v", row.Stored.Required, row.Stored.Optional, wantRequired, wantOptional)
		}
	}
}
