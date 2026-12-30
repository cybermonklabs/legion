package oauthwire_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestHistoricalAccountWirePreservesAbsentAndKnownNone(t *testing.T) {
	t.Parallel()
	body := strings.Replace(wholeUseRequest, `"historical_accounts":[]`, `"historical_accounts":[{"principal":"account:absent","projects":null},{"principal":"account:none","projects":[]},{"principal":"account:project","projects":["ACME"]}]`, 1)
	batch, err := oauthwire.DecodeNumberedUses([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	accounts := batch.HistoricalAccounts
	if len(accounts) != 3 || accounts[0].Projects != nil || accounts[1].Projects == nil || len(*accounts[1].Projects) != 0 || accounts[2].Projects == nil || len(*accounts[2].Projects) != 1 || (*accounts[2].Projects)[0] != "ACME" {
		t.Fatalf("mapping states changed: %+v", accounts)
	}
	for _, raw := range []string{
		strings.Replace(wholeUseRequest, `"historical_accounts":[]`, `"historical_accounts":null`, 1),
		strings.Replace(body, `"historical_accounts":[`, `"historical_accounts":null,"unexpected":[`, 1),
		strings.Replace(body, `"projects":null`, `"other":null`, 1),
		strings.Replace(body, `"principal":"account:absent"`, `"principal":""`, 1),
	} {
		if _, err := oauthwire.DecodeNumberedUses([]byte(raw)); err == nil {
			t.Fatalf("accepted malformed mappings: %s", raw)
		}
	}
	batch.HistoricalAccounts = make([]oauthwire.HistoricalAccount, oauthwire.MaxNumberedUses+1)
	for i := range batch.HistoricalAccounts {
		batch.HistoricalAccounts[i].Principal = "account:many"
	}
	raw, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oauthwire.DecodeNumberedUses(raw); err == nil {
		t.Fatal("accepted more than 500 mappings")
	}
}
