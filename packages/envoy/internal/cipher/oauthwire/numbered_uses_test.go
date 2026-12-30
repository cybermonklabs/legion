package oauthwire_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const wholeUseAnswer = `{"confirmed":0,"reset":false,"effective_on":null,"row_rules_since":null,"own_uses":[],"own_newest":0,"own_project_newest":0,"broker_uses":[],"broker_newest":0,"sessions_to_seal":[],"seal_cursor":"","broker_complete":true,"own_complete":true,"seals_complete":true,"not_held_own":[],"confirmed_own":[],"missing_own":[]}`
const wholeUseRequest = `{"after":0,"uses":[],"broker_newest":0,"own_newest":0,"knew_row_rules_since":null,"knew_effective_on":null,"seal_cursor":"","missing_own":[],"held_own":[],"not_held_own":[],"own_uses":[],"historical_accounts":[]}`

func TestUseConfirmationRequiresEveryFieldAndAWholeAnswer(t *testing.T) {
	t.Parallel()
	for _, body := range []struct {
		raw    string
		decode func([]byte) error
	}{
		{wholeUseAnswer, func(raw []byte) error { _, err := oauthwire.DecodeUseConfirmation(raw); return err }},
		{wholeUseRequest, func(raw []byte) error { _, err := oauthwire.DecodeNumberedUses(raw); return err }},
	} {
		if err := body.decode([]byte(body.raw)); err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		_ = json.Unmarshal([]byte(body.raw), &fields)
		for field := range fields {
			var partial map[string]json.RawMessage
			_ = json.Unmarshal([]byte(body.raw), &partial)
			delete(partial, field)
			raw, _ := json.Marshal(partial)
			if err := body.decode(raw); err == nil {
				t.Errorf("accepted omitted %s", field)
			}
		}
		for _, raw := range []string{"", "null", "{}", body.raw + `{}`, strings.Replace(body.raw, `"own_uses":[]`, `"own_uses":null`, 1)} {
			if err := body.decode([]byte(raw)); err == nil {
				t.Errorf("accepted malformed whole message %s", raw)
			}
		}
	}
}

func TestNumberedUseWirePreservesNullAndExplicitEmptyIdentity(t *testing.T) {
	t.Parallel()
	row := `{"number":1,"kind":"use","session":"s","principal":null,"person":null,"service":"","held_for":null,"project_scope":"none","projects":[],"first_token_at":null,"principals":[],"use_number":null,"own":null,"covered_by":[]}`
	raw := strings.Replace(wholeUseRequest, `"uses":[]`, `"uses":[`+row+`]`, 1)
	raw = strings.Replace(raw, `"broker_newest":0`, `"broker_newest":1`, 1)
	batch, err := oauthwire.DecodeNumberedUses([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	use := batch.Uses[0]
	if use.Person != nil || use.Principal != nil || use.Service == nil || *use.Service != "" || use.Projects == nil || len(*use.Projects) != 0 {
		t.Fatalf("nullable identity changed: %+v", use)
	}
	if _, err := oauthwire.DecodeNumberedUses([]byte(strings.Replace(raw, `"person":null,`, "", 1))); err == nil {
		t.Fatal("accepted omitted nullable person")
	}
}

func TestConfirmationCannotAcknowledgeAnUncarriedHead(t *testing.T) {
	t.Parallel()
	request := oauthwire.NumberedUses{After: 5, BrokerNewest: 20, Uses: []oauthwire.NumberedUse{{Number: 10}}, HeldOwn: []int64{4}}
	for _, number := range []int64{6, 9, 11, 20} {
		if err := (oauthwire.UseConfirmation{Confirmed: number}).ValidateFor(request); err == nil {
			t.Errorf("accepted uncarried confirmation %d", number)
		}
	}
	if err := (oauthwire.UseConfirmation{Confirmed: 10, ConfirmedOwn: []int64{5}}).ValidateFor(request); err == nil {
		t.Fatal("accepted uncarried exact own ACK")
	}
	if err := (oauthwire.UseConfirmation{Confirmed: 10, ConfirmedOwn: []int64{4}}).ValidateFor(request); err != nil {
		t.Fatal(err)
	}
}

func TestOwnSourcesKeepOriginalNumbersAndProjectHighwaterMeaning(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		source string
		want   bool
	}{
		{`{"kind":"none"}`, false}, {`{"kind":"incomplete"}`, false},
		{`{"kind":"sessions","sessions":["s"]}`, false}, {`{"kind":"sessions","sessions":["parent"]}`, true},
	} {
		own := oauthwire.OwnSessionUse{Number: 42, Kind: oauthwire.OwnTranscriptSources, Session: "s", TranscriptSources: json.RawMessage(row.source)}
		if got := own.NamesProject(); got != row.want {
			t.Errorf("%s project evidence=%t, want %t", row.source, got, row.want)
		}
	}
}

func TestCoverageAndHashClosureWireRejectForgedReferences(t *testing.T) {
	t.Parallel()
	useNumber := int64(4)
	for _, refs := range [][]int64{{}, {4}, {11}, {3, 2}, {2, 2}, {2, 3}} {
		row := oauthwire.NumberedUse{Number: 10, Kind: oauthwire.IssuedWithCoverage, Session: "s", UseNumber: &useNumber, Principals: []string{}, CoveredBy: refs}
		batch := oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{row}, BrokerNewest: 10, MissingOwn: []int64{}, HeldOwn: []int64{}, NotHeldOwn: []int64{}, OwnUses: []oauthwire.OwnSessionUse{}, HistoricalAccounts: []oauthwire.HistoricalAccount{}}
		raw, _ := json.Marshal(batch)
		_, err := oauthwire.DecodeNumberedUses(raw)
		valid := len(refs) == 2 && refs[0] == 2 && refs[1] == 3
		if (err == nil) != valid {
			t.Errorf("coverage %v err=%v", refs, err)
		}
	}
	projects := []string{"ACME"}
	hash := strings.Repeat("a", 64)
	own := oauthwire.OwnSessionUse{Number: 8, Kind: oauthwire.OwnRestoreClosed, SessionSHA256: &hash, Projects: &projects}
	row := oauthwire.NumberedUse{Number: 10, Kind: oauthwire.DispatchOwnRecord, Own: &own, Principals: []string{}, CoveredBy: []int64{}}
	batch := oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{row}, BrokerNewest: 10, MissingOwn: []int64{}, HeldOwn: []int64{}, NotHeldOwn: []int64{}, OwnUses: []oauthwire.OwnSessionUse{}, HistoricalAccounts: []oauthwire.HistoricalAccount{}}
	raw, _ := json.Marshal(batch)
	if _, err := oauthwire.DecodeNumberedUses(raw); err != nil {
		t.Fatal(err)
	}
	own.Session = "fabricated-name"
	raw, _ = json.Marshal(batch)
	if _, err := oauthwire.DecodeNumberedUses(raw); err == nil {
		t.Fatal("accepted closure with both plaintext and hash identities")
	}
}
