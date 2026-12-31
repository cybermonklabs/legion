package oauthwire_test

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const wholeUseAnswer = `{"confirmed":0,"reset":false,"effective_on":null,"row_rules_since":null,"own_uses":[],"own_newest":0,"broker_uses":[],"broker_newest":0,"sessions_to_seal":[],"seal_cursor":"","broker_complete":true,"own_complete":true,"seals_complete":true,"confirmed_own":[],"missing_own":[]}`
const wholeUseRequest = `{"after":0,"uses":[],"broker_newest":0,"own_newest":0,"knew_row_rules_since":null,"knew_effective_on":null,"seal_cursor":"","held_own":[],"not_held_own":[],"own_uses":[],"historical_accounts":[]}`
const wholeUseRestore = `{"restore":"TEXT","id":"page","sessions":[],"projects":[],"rules_were_off":false,"all":false,"row_rules_since":"on","broker_newest":0}`
const ownUseRow = `{"number":N,"kind":"use","session":"s","session_sha256":null,"person":null,"projects":null,"unresolved":false,"transcript_sources":null,"registration":null,"registered_at":null,"transcript_sources_at":null}`
const sealedRow = `{"number":N,"kind":"sealed","session":"s","principal":null,"person":null,"service":null,"held_for":null,"project_scope":null,"projects":null,"first_token_at":null,"principals":[],"use_number":null,"own":null,"covered_by":[]}`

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

func TestAMessagePassesOverANewMemberAndARowDoesNot(t *testing.T) {
	t.Parallel()
	row := `{"number":1,"kind":"sealed","session":"s","principal":null,"person":null,"service":null,"held_for":null,"project_scope":null,"projects":null,"first_token_at":null,"principals":[],"use_number":null,"own":null,"covered_by":[]}`
	request := strings.Replace(wholeUseRequest, `"broker_newest":0`, `"broker_newest":1`, 1)
	for _, c := range []struct {
		name, raw string
		accepted  bool
		decode    func([]byte) error
	}{
		{"an answer", strings.Replace(wholeUseAnswer, `{`, `{"added":null,`, 1), true, func(raw []byte) error { _, err := oauthwire.DecodeUseConfirmation(raw); return err }},
		{"a request", strings.Replace(wholeUseRequest, `{`, `{"added":{"x":1},`, 1), true, func(raw []byte) error { _, err := oauthwire.DecodeNumberedUses(raw); return err }},
		{"a row", strings.Replace(request, `"uses":[]`, `"uses":[`+strings.Replace(row, `{`, `{"added":1,`, 1)+`]`, 1), false, func(raw []byte) error { _, err := oauthwire.DecodeNumberedUses(raw); return err }},
		{"the row as it is", strings.Replace(request, `"uses":[]`, `"uses":[`+row+`]`, 1), true, func(raw []byte) error { _, err := oauthwire.DecodeNumberedUses(raw); return err }},
	} {
		if err := c.decode([]byte(c.raw)); (err == nil) != c.accepted {
			t.Errorf("%s with a member of a later build: %v, want accepted %t", c.name, err, c.accepted)
		}
	}
	if _, err := oauthwire.DecodeUseConfirmation([]byte(strings.Replace(wholeUseAnswer, `"confirmed":0`, `"confirmed":7`, 1))); err == nil {
		t.Error("an answer confirms a row above its own newest")
	}
}

func TestABrokerTakesBackOnlyRowsThatItsMessageShowsAsMissing(t *testing.T) {
	t.Parallel()
	lastPage := oauthwire.NumberedUses{After: 5, BrokerNewest: 20, Uses: []oauthwire.NumberedUse{{Number: 10}, {Number: 20}}}
	earlierPage := oauthwire.NumberedUses{After: 5, BrokerNewest: 20, Uses: []oauthwire.NumberedUse{{Number: 10}}}
	for _, c := range []struct {
		name     string
		request  oauthwire.NumberedUses
		returned []int64
		newest   int64
		complete bool
		accepted bool
	}{
		{"a gap below the first carried row", lastPage, []int64{6, 9}, 20, true, true},
		{"a gap between carried rows", lastPage, []int64{15}, 20, true, true},
		{"a gap and a row above the newest", lastPage, []int64{15, 25}, 25, true, true},
		{"a carried row", lastPage, []int64{10}, 20, true, false},
		{"a row at the start of the page", lastPage, []int64{5}, 20, true, false},
		{"rows out of order", lastPage, []int64{15, 9}, 20, true, false},
		{"complete below the newest", lastPage, []int64{25}, 30, true, false},
		{"a gap on an earlier page", earlierPage, []int64{7}, 20, false, true},
		{"complete on an earlier page", earlierPage, []int64{7}, 20, true, false},
		{"complete on an earlier page with no gap", earlierPage, nil, 20, true, false},
		{"complete on an earlier page with a row above the newest", earlierPage, []int64{25}, 25, true, false},
		{"complete on an earlier page with a newest below the message's", earlierPage, nil, 10, true, false},
		{"a row that a later page answers for", earlierPage, []int64{15}, 20, false, false},
		{"a row above the newest on an earlier page", earlierPage, []int64{25}, 25, false, false},
	} {
		answer := oauthwire.UseConfirmation{Confirmed: c.request.Uses[len(c.request.Uses)-1].Number, BrokerNewest: c.newest, BrokerComplete: c.complete}
		for _, number := range c.returned {
			answer.BrokerUses = append(answer.BrokerUses, oauthwire.NumberedUse{Number: number})
		}
		if err := answer.ValidateFor(c.request); (err == nil) != c.accepted {
			t.Errorf("%s: %v, want accepted %t", c.name, err, c.accepted)
		}
	}
}

func TestCoverageAndHashClosureWireRejectForgedReferences(t *testing.T) {
	t.Parallel()
	useNumber := int64(4)
	for _, refs := range [][]int64{{}, {4}, {11}, {3, 2}, {2, 2}, {2, 3}} {
		row := oauthwire.NumberedUse{Number: 10, Kind: oauthwire.IssuedWithCoverage, Session: "s", UseNumber: &useNumber, Principals: []string{}, CoveredBy: refs}
		batch := oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{row}, BrokerNewest: 10, HeldOwn: []int64{}, NotHeldOwn: []int64{}, OwnUses: []oauthwire.OwnSessionUse{}, HistoricalAccounts: []oauthwire.HistoricalAccount{}}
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
	batch := oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{row}, BrokerNewest: 10, HeldOwn: []int64{}, NotHeldOwn: []int64{}, OwnUses: []oauthwire.OwnSessionUse{}, HistoricalAccounts: []oauthwire.HistoricalAccount{}}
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

func ownRowAnswer(sources string) string {
	row := `{"number":1,"kind":"transcript_sources","session":"s","session_sha256":null,"person":null,"projects":null,"unresolved":false,"transcript_sources":` + sources + `,"registration":null,"registered_at":null,"transcript_sources_at":null}`
	return strings.Replace(wholeUseAnswer, `"own_uses":[]`, `"own_uses":[`+row+`]`, 1)
}

func TestAMemberThatDiffersFromAKnownOneInItsLetterCaseIsRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, raw string
		accepted  bool
	}{
		{"a member of the answer", strings.Replace(wholeUseAnswer, `"effective_on":null`, `"effective_on":true,"EFFECTIVE_ON":false`, 1), false},
		{"a member that folds from beyond ASCII", strings.Replace(wholeUseAnswer, `"broker_uses":[]`, `"broker_uses":[],"bro\u212Aer_uses":[]`, 1), false},
		{"an unknown member", strings.Replace(wholeUseAnswer, `"effective_on":null`, `"effective_on":true,"effective_off":false`, 1), true},
		{"the kind of a transcript's sources", ownRowAnswer(`{"kind":"none","Kind":"sessions"}`), false},
		{"the sessions of a transcript's sources", ownRowAnswer(`{"kind":"none","SESSIONS":["parent"]}`), false},
		{"an unknown member of a transcript's sources", ownRowAnswer(`{"kind":"none","reason":"new"}`), true},
	} {
		if _, err := oauthwire.DecodeUseConfirmation([]byte(c.raw)); (err == nil) != c.accepted {
			t.Errorf("%s: %v, want accepted %t", c.name, err, c.accepted)
		}
	}
	if _, err := oauthwire.DecodeNumberedUses([]byte(strings.Replace(wholeUseRequest, `"after":0`, `"after":0,"After":7`, 1))); err == nil {
		t.Error("a message with a member and its capitalised name was accepted")
	}
}

func TestTheSourcesOfATranscriptNameSessionsOnlyWhereTheirKindDoes(t *testing.T) {
	t.Parallel()
	for sources, accepted := range map[string]bool{
		`{"kind":"none"}`:                             true,
		`{"kind":"none","sessions":[]}`:               true,
		`{"kind":"none","sessions":["parent"]}`:       false,
		`{"kind":"none","sessions":null}`:             false,
		`{"kind":"sessions","sessions":["parent"]}`:   true,
		`{"kind":"sessions","sessions":[]}`:           false,
		`{"kind":"sessions"}`:                         false,
		`{"kind":"sessions","sessions":[""]}`:         false,
		`{"kind":"sessions","sessions":[null]}`:       false,
		`{"kind":"incomplete"}`:                       true,
		`{"kind":"incomplete","sessions":["parent"]}`: true,
		`{"kind":"other"}`:                            false,
		`{"kind":"none","kind":"incomplete"}`:         false,
		`{"sessions":["parent"]}`:                     false,
		`"none"`:                                      false,
	} {
		if _, err := oauthwire.DecodeUseConfirmation([]byte(ownRowAnswer(sources))); (err == nil) != accepted {
			t.Errorf("%s: %v, want accepted %t", sources, err, accepted)
		}
	}
}

func TestARowThatNamesAnEmptyProjectIsRefused(t *testing.T) {
	t.Parallel()
	for member, row := range map[string]string{
		"own_uses":    `{"number":1,"kind":"use","session":"s","session_sha256":null,"person":null,"projects":["ACME",""],"unresolved":false,"transcript_sources":null,"registration":null,"registered_at":null,"transcript_sources_at":null}`,
		"broker_uses": `{"number":1,"kind":"use","session":"s","principal":null,"person":null,"service":null,"held_for":null,"project_scope":null,"projects":["ACME",null],"first_token_at":null,"principals":[],"use_number":null,"own":null,"covered_by":[]}`,
	} {
		if _, err := oauthwire.DecodeUseConfirmation([]byte(strings.Replace(wholeUseAnswer, `"`+member+`":[]`, `"`+member+`":[`+row+`]`, 1))); err == nil {
			t.Errorf("%s: a row that names an empty project was accepted", member)
		}
	}
}

func TestTheNumbersOfAPageRise(t *testing.T) {
	t.Parallel()
	for member, row := range map[string]string{"own_uses": ownUseRow, "broker_uses": sealedRow} {
		for numbers, accepted := range map[[2]string]bool{{"1", "2"}: true, {"2", "1"}: false, {"1", "1"}: false} {
			page := strings.Replace(row, "N", numbers[0], 1) + "," + strings.Replace(row, "N", numbers[1], 1)
			if _, err := oauthwire.DecodeUseConfirmation([]byte(strings.Replace(wholeUseAnswer, `"`+member+`":[]`, `"`+member+`":[`+page+`]`, 1))); (err == nil) != accepted {
				t.Errorf("%s with the numbers %q: %v, want accepted %t", member, numbers, err, accepted)
			}
		}
	}
}

func TestANumberThatLeavesNoneForTheNextRowIsRefused(t *testing.T) {
	t.Parallel()
	const wrapped = `{"number":1,"kind":"dispatch_own","session":"s","principal":null,"person":null,"service":null,"held_for":null,"project_scope":null,"projects":null,"first_token_at":null,"principals":[],"use_number":null,"own":` + ownUseRow + `,"covered_by":[]}`
	answer := func(raw []byte) error { _, err := oauthwire.DecodeUseConfirmation(raw); return err }
	request := func(raw []byte) error { _, err := oauthwire.DecodeNumberedUses(raw); return err }
	restore := func(raw []byte) error { return json.Unmarshal(raw, new(oauthwire.SessionUseRestore)) }
	for _, c := range []struct {
		name, whole, member, value string
		decode                     func([]byte) error
	}{
		{"the answer", wholeUseAnswer, `"broker_newest":0`, `"broker_newest":N`, answer},
		{"the answer", wholeUseAnswer, `"own_newest":0`, `"own_newest":N`, answer},
		{"the answer", wholeUseAnswer, `"broker_uses":[]`, `"broker_uses":[` + sealedRow + `]`, answer},
		{"the answer", wholeUseAnswer, `"broker_uses":[]`, `"broker_uses":[` + wrapped + `]`, answer},
		{"the answer", wholeUseAnswer, `"own_uses":[]`, `"own_uses":[` + ownUseRow + `]`, answer},
		{"the answer", wholeUseAnswer, `"confirmed_own":[]`, `"confirmed_own":[N]`, answer},
		{"the answer", wholeUseAnswer, `"missing_own":[]`, `"missing_own":[N]`, answer},
		{"the message", wholeUseRequest, `"broker_newest":0`, `"broker_newest":N`, request},
		{"the message", wholeUseRequest, `"own_newest":0`, `"own_newest":N`, request},
		{"the message", wholeUseRequest, `"own_uses":[]`, `"own_uses":[` + ownUseRow + `]`, request},
		{"the message", wholeUseRequest, `"held_own":[]`, `"held_own":[N]`, request},
		{"the message", wholeUseRequest, `"not_held_own":[]`, `"not_held_own":[N]`, request},
		{"the restore", wholeUseRestore, `"broker_newest":0`, `"broker_newest":N`, restore},
	} {
		for number, accepted := range map[int64]bool{oauthwire.MaxUseNumber: true, oauthwire.MaxUseNumber + 1: false, math.MaxInt64: false} {
			value := strings.Replace(c.value, "N", strconv.FormatInt(number, 10), 1)
			if err := c.decode([]byte(strings.Replace(c.whole, c.member, value, 1))); (err == nil) != accepted {
				t.Errorf("%s with %s: %v, want accepted %t", c.name, value, err, accepted)
			}
		}
	}
}

func TestATextThatNoDatabaseCanStoreIsRefused(t *testing.T) {
	t.Parallel()
	decoders := []struct {
		name   string
		decode func(text string) error
	}{
		{"a session of the answer", func(text string) error {
			_, err := oauthwire.DecodeUseConfirmation([]byte(strings.Replace(wholeUseAnswer, `"sessions_to_seal":[]`, `"sessions_to_seal":["`+text+`"]`, 1)))
			return err
		}},
		{"the sources of a transcript", func(text string) error {
			_, err := oauthwire.DecodeUseConfirmation([]byte(ownRowAnswer(`{"kind":"sessions","sessions":["` + text + `"]}`)))
			return err
		}},
		{"the cursor of the message", func(text string) error {
			_, err := oauthwire.DecodeNumberedUses([]byte(strings.Replace(wholeUseRequest, `"seal_cursor":""`, `"seal_cursor":"`+text+`"`, 1)))
			return err
		}},
		{"the name of a restore", func(text string) error {
			return json.Unmarshal([]byte(strings.Replace(wholeUseRestore, "TEXT", text, 1)), new(oauthwire.SessionUseRestore))
		}},
	}
	for text, accepted := range map[string]bool{
		`a\u0000b`:     false,
		`\ud800`:       false,
		`\uD83Da`:      false,
		`\ud83d\u0061`: false,
		`\ude00\ud83d`: false,
		"\xff":         false,
		`\ud83d\ude00`: true,
		`\u00e9\n\"\\`: true,
		`a\\u0000b`:    true,
		`a\\ud800`:     true,
	} {
		for _, c := range decoders {
			if err := c.decode(text); (err == nil) != accepted {
				t.Errorf("%s %q: %v, want accepted %t", c.name, text, err, accepted)
			}
		}
	}
}

func TestAListOfMoreThanOneElementHasAtMostFourMebibytes(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", oauthwire.MaxUseBytes*2/3)
	rows := map[string]string{
		"own_uses":         `{"number":N,"kind":"use","session":"s","session_sha256":null,"person":"` + long + `","projects":[],"unresolved":false,"transcript_sources":null,"registration":null,"registered_at":null,"transcript_sources_at":null}`,
		"broker_uses":      `{"number":N,"kind":"use","session":"s","principal":null,"person":"` + long + `","service":null,"held_for":null,"project_scope":null,"projects":[],"first_token_at":null,"principals":[],"use_number":null,"own":null,"covered_by":[]}`,
		"sessions_to_seal": `"` + long + `"`,
	}
	for member, row := range rows {
		for _, c := range []struct {
			elements []string
			accepted bool
		}{
			{[]string{row}, true},
			{[]string{strings.Replace(row, long, long+long, 1)}, true},
			{[]string{row, row}, false},
		} {
			for i := range c.elements {
				c.elements[i] = strings.Replace(c.elements[i], `"number":N`, `"number":`+strconv.Itoa(i+1), 1)
			}
			answer := strings.Replace(wholeUseAnswer, `"`+member+`":[]`, `"`+member+`":[`+strings.Join(c.elements, ",")+`]`, 1)
			if _, err := oauthwire.DecodeUseConfirmation([]byte(answer)); (err == nil) != c.accepted {
				t.Errorf("%s with %d elements in %d bytes: %v, want accepted %t", member, len(c.elements), len(answer), err, c.accepted)
			}
		}
	}
}
