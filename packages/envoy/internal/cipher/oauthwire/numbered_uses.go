package oauthwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

// MaxNumberedUses bounds each page of either immutable log and each exact-identity list.
const MaxNumberedUses = 500

// MaxUseBytes bounds the text of the rows in Uses, and of those in OwnUses, of one NumberedUses message.
// A single row that is larger goes alone.
const MaxUseBytes = 4 << 20

// NumberedUsesPath is Dispatch's route for a NumberedUses message.
const NumberedUsesPath = "/api/v2/access/session-uses"

// The kinds of a row of the broker's record, and with Own in front the kinds of a row that Dispatch
// recorded on its own. No row of either ever changes: an issuance, a seal and a closure are each a
// row.
const (
	UseRecord            = "use"
	BeforeRecords        = "before_records"
	SealedRecord         = "sealed"
	IssuedWithYes        = "issued_with_yes"
	IssuedWithCoverage   = "issued_with_coverage"
	IssuedWithoutYes     = "issued_without_yes"
	DispatchOwnRecord    = "dispatch_own"
	RestoreClosedRecord  = "restore_closed"
	OwnUseRecord         = "use"
	OwnTranscriptSources = "transcript_sources"
	OwnRestoreClosed     = "restore_closed"
)

// OwnSessionUse is a row that Dispatch recorded on its own, under Dispatch's number: a use, the
// sessions that a session's transcript comes from, or a session closed after a restore. A closed
// session is named by Session or by SessionSHA256, never by both, and has the projects it may know.
type OwnSessionUse struct {
	// Number is Dispatch's number for the row.
	Number int64 `json:"number"`
	// Kind is use, transcript_sources or restore_closed.
	Kind string `json:"kind"`
	// Session is the session's name, or an empty text for a closed session that is named by its digest alone.
	Session string `json:"session"`
	// SessionSHA256 is the SHA-256 digest of a closed session's name, in hexadecimal. Null where Session has
	// the name.
	SessionSHA256 *string `json:"session_sha256"`
	// Person is the person of a use. Null where Dispatch knows none, and in each row that is no use.
	Person *string `json:"person"`
	// Projects are the projects of a use, or those that a closed session may know. An empty list is none,
	// and null says that nobody knows them.
	Projects *[]string `json:"projects"`
	// Unresolved says that Dispatch could not settle what the use was, so the row adds nothing to what the
	// session is known to hold.
	Unresolved bool `json:"unresolved"`
	// TranscriptSources is the object that names the sessions whose transcripts the session began with. Its
	// kind is none, sessions or incomplete. Null in a row of another kind.
	TranscriptSources json.RawMessage `json:"transcript_sources"`
	// Registration is the registration of the session that reported TranscriptSources. Null where none is
	// known.
	Registration *string `json:"registration"`
	// RegisteredAt is when that registration was made, in milliseconds since 1970. Null where it is not known.
	RegisteredAt *int64 `json:"registered_at"`
	// TranscriptSourcesAt is when TranscriptSources was reported, in milliseconds since 1970. Null where it
	// is not known.
	TranscriptSourcesAt *int64 `json:"transcript_sources_at"`
}

// NumberedUse is a row of the broker's record. Rows become readable in the order of their numbers.
// UseNumber is the use that an issuance answers, and CoveredBy the earlier issued rows that already
// gave the session everything the use names.
//
// Projects are the projects that a use was held to. An empty list is a use held to no project, as one
// for each project of its person is, and null is a use of which nobody knows. So a use for each project
// adds nothing once its person has a confirmed use of the session.
//
// Each use that was issued before its session was sealed has a lower number than the SealedRecord and
// reaches Dispatch before it. So Dispatch judges a session only once that row has arrived.
type NumberedUse struct {
	// Number is the broker's number for the row.
	Number int64 `json:"number"`
	// Kind says what the row records: use, before_records, sealed, issued_with_yes, issued_with_coverage,
	// issued_without_yes, dispatch_own or restore_closed.
	Kind string `json:"kind"`
	// Session is the session that the row is about. It is empty only where Own names a closed session by its
	// digest.
	Session string `json:"session"`
	// Principal is the account that the credential was issued to. Null where nobody knows it, and in each
	// row that is no use or issuance.
	Principal *string `json:"principal"`
	TokenUse
	// Principals are the accounts that held the session before the record began. The list is empty in a row
	// that is not before_records, and where no account is known.
	Principals []string `json:"principals"`
	// UseNumber is the number of the use that an issuance answers. Null in a row that is not issued_with_yes
	// or issued_with_coverage.
	UseNumber *int64 `json:"use_number"`
	// Own is Dispatch's own row, in a dispatch_own row. Null in every other.
	Own *OwnSessionUse `json:"own"`
	// CoveredBy are the numbers of the earlier issued rows that already gave the session everything that the
	// use names. The list is empty in a row that is not issued_with_coverage.
	CoveredBy []int64 `json:"covered_by"`
}

// HistoricalAccount is what the broker's settings say now of an account that held a session before
// the record began. Null Projects: they do not list the account. An empty list: they list it with
// no project.
type HistoricalAccount struct {
	// Principal is the account.
	Principal string `json:"principal"`
	// Projects are the projects that the broker's settings give the account now. Null where they do not list
	// the account, and an empty list where they give it no project.
	Projects *[]string `json:"projects"`
}

// NumberedUses is one message of the broker to Dispatch: the rows of its record after After, and the
// numbers of Dispatch's own rows that it holds (HeldOwn), lacks (NotHeldOwn) or sends back (OwnUses).
// BrokerNewest and OwnNewest are the greatest numbers of both kinds that it holds.
//
// Uses holds every row of the broker from After to the last one it carries, so a row that Dispatch
// has in that range and the message has not is one that the broker lost, and Dispatch sends it back.
type NumberedUses struct {
	// After is the last number that Dispatch has confirmed.
	After int64 `json:"after"`
	// Uses are the rows of the broker's record after After, in the order of their numbers. The list is empty
	// where there is none.
	Uses []NumberedUse `json:"uses"`
	// BrokerNewest is the greatest number of the broker's record that this exchange is to reach.
	BrokerNewest int64 `json:"broker_newest"`
	// OwnNewest is the number of the last row of Dispatch's own that the broker took from an answer.
	OwnNewest int64 `json:"own_newest"`
	// KnewRowRulesSince is the RowRulesSince that the broker last stored. Null where it has none, and while
	// a restored record is being filled.
	KnewRowRulesSince *string `json:"knew_row_rules_since"`
	// KnewEffectiveOn is the EffectiveOn that the broker last stored. Null where it has none, and while a
	// restored record is being filled.
	KnewEffectiveOn *bool `json:"knew_effective_on"`
	// SealCursor is the SealCursor of Dispatch's last answer. An empty text begins the list again.
	SealCursor string `json:"seal_cursor"`
	// HeldOwn are the numbers of Dispatch's own rows that the broker has stored and Dispatch has not yet
	// confirmed as stored.
	HeldOwn []int64 `json:"held_own"`
	// NotHeldOwn are the numbers of Dispatch's own rows that Dispatch asked for and the broker does not have.
	NotHeldOwn []int64 `json:"not_held_own"`
	// OwnUses are the rows of Dispatch's own that Dispatch asked for and the broker has.
	OwnUses []OwnSessionUse `json:"own_uses"`
	// HistoricalAccounts has one entry for each account that a before_records row of Uses names.
	HistoricalAccounts []HistoricalAccount `json:"historical_accounts"`
}

// UseConfirmation is Dispatch's answer to a NumberedUses message. Confirmed is the last row that the
// message carried, or with Reset a number no later than After to send again from. BrokerUses holds the
// broker's own rows that it lacks: those between After and the last carried row that the message does
// not have, and those above the message's BrokerNewest. Where more of the first kind are missing than
// one answer takes, Dispatch resets to After, and the next message shows the rest. BrokerComplete and
// OwnComplete say that the broker lacks no row once it has stored this answer. Only a message that
// reaches its BrokerNewest can have BrokerComplete, since a later one shows the rest of the range. A
// null EffectiveOn leaves the broker's last answer about the row rules in force. MissingOwn asks for
// rows of Dispatch's own.
type UseConfirmation struct {
	// Confirmed is the last number of the broker's record that Dispatch has stored without a gap.
	Confirmed int64 `json:"confirmed"`
	// Reset asks the broker to send its rows again from Confirmed.
	Reset bool `json:"reset"`
	// EffectiveOn says whether Dispatch's row rules are on. Null leaves what the broker last stored.
	EffectiveOn *bool `json:"effective_on"`
	// RowRulesSince is when the row rules were turned on, as Dispatch writes it. Null where they never were.
	RowRulesSince *string `json:"row_rules_since"`
	// OwnUses are the next rows that Dispatch recorded on its own and the broker lacks.
	OwnUses []OwnSessionUse `json:"own_uses"`
	// OwnNewest is the greatest number of Dispatch's own rows.
	OwnNewest int64 `json:"own_newest"`
	// BrokerUses are rows of the broker's own record that the broker has lost.
	BrokerUses []NumberedUse `json:"broker_uses"`
	// BrokerNewest is the greatest number of the broker's record that Dispatch knows of.
	BrokerNewest int64 `json:"broker_newest"`
	// SessionsToSeal are the sessions for which the broker is to write a sealed row.
	SessionsToSeal []string `json:"sessions_to_seal"`
	// SealCursor is the place in Dispatch's list of sessions to seal from which the next answer goes on.
	SealCursor string `json:"seal_cursor"`
	// BrokerComplete says that the broker lacks no row of its own record once it has stored this answer.
	BrokerComplete bool `json:"broker_complete"`
	// OwnComplete says that the broker lacks no row of Dispatch's own once it has stored this answer.
	OwnComplete bool `json:"own_complete"`
	// SealsComplete says that no session is left to seal after this answer.
	SealsComplete bool `json:"seals_complete"`
	// ConfirmedOwn are the numbers of HeldOwn that Dispatch has recorded as stored by the broker.
	ConfirmedOwn []int64 `json:"confirmed_own"`
	// MissingOwn are the numbers of Dispatch's own rows that Dispatch lost and asks the broker for.
	MissingOwn []int64 `json:"missing_own"`
}

// SessionUseRestore is one page of what an operator gives the step after a restore, while every broker
// process is stopped: the names of sessions that may have uses which the restored database lost. Each
// page of one restore has the same Restore, a name that no earlier restore had, and an ID of its own. A
// session that is sealed stays as it is, but All or RulesWereOff closes it as well.
type SessionUseRestore struct {
	// Restore is the name of this restore. No earlier restore had it.
	Restore string `json:"restore"`
	// ID is the name of this page.
	ID string `json:"id"`
	// Sessions are the sessions of this page that may have uses which the restored database lost.
	Sessions []string `json:"sessions"`
	// Projects are the projects that the named sessions may know.
	Projects []string `json:"projects"`
	// RulesWereOff says that the row rules were off during the time that the restored database lost. It
	// closes each named session, as All does.
	RulesWereOff bool `json:"rules_were_off"`
	// All closes each named session, also one that is sealed.
	All bool `json:"all"`
	// RowRulesSince is when the row rules were turned on, as Dispatch writes it.
	RowRulesSince string `json:"row_rules_since"`
	// BrokerNewest is the greatest number of the broker's record that Dispatch knows of.
	BrokerNewest int64 `json:"broker_newest"`
}

// UnmarshalJSON takes an object with every member present, no other member and no null.
func (s *SessionUseRestore) UnmarshalJSON(raw []byte) error {
	type restore SessionUseRestore
	var input restore
	if _, err := wholeObject(raw, &input, []string{"restore", "id", "sessions", "projects", "rules_were_off", "all", "row_rules_since", "broker_newest"}, nil); err != nil {
		return err
	}
	if input.BrokerNewest < 0 {
		return errors.New("session uses: restore broker_newest cannot be negative")
	}
	*s = SessionUseRestore(input)
	return nil
}

var brokerFields = []string{"number", "kind", "session", "principal", "person", "service", "held_for", "project_scope", "projects", "first_token_at", "principals", "use_number", "own", "covered_by"}
var brokerNullable = []string{"principal", "person", "service", "held_for", "project_scope", "projects", "first_token_at", "use_number", "own"}
var ownFields = []string{"number", "kind", "session", "session_sha256", "person", "projects", "unresolved", "transcript_sources", "registration", "registered_at", "transcript_sources_at"}

func wholeObject(raw []byte, into any, required, nullable []string) (map[string]json.RawMessage, error) {
	return objectWith(raw, into, required, nullable, false)
}

func objectWith(raw []byte, into any, required, nullable []string, additions bool) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("session uses: expected one JSON object")
	}
	members := make(map[string]json.RawMessage, len(required))
	for decoder.More() {
		token, err = decoder.Token()
		if err != nil {
			return nil, err
		}
		name, ok := token.(string)
		known := ok && slices.Contains(required, name)
		if !known && !(ok && additions) {
			return nil, fmt.Errorf("session uses: unknown member %q", name)
		}
		if _, exists := members[name]; exists {
			return nil, fmt.Errorf("session uses: repeated member %q", name)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		if known && bytes.Equal(value, []byte("null")) && !slices.Contains(nullable, name) {
			return nil, fmt.Errorf("session uses: %s cannot be null", name)
		}
		members[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("session uses: trailing JSON")
	}
	for _, field := range required {
		if _, ok := members[field]; !ok {
			return nil, fmt.Errorf("session uses: required member %s is missing", field)
		}
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return nil, fmt.Errorf("session uses: decode: %w", err)
	}
	return members, nil
}

func decodeOwn(raw []byte) (OwnSessionUse, error) {
	var own OwnSessionUse
	if _, err := wholeObject(raw, &own, ownFields, []string{"person", "projects", "transcript_sources", "registration", "registered_at", "transcript_sources_at", "session_sha256"}); err != nil {
		return own, err
	}
	if own.Number <= 0 || own.Kind != OwnRestoreClosed && (own.Session == "" || own.SessionSHA256 != nil) {
		return own, errors.New("session uses: own row needs a positive number and a valid identity")
	}
	origin := !bytes.Equal(own.TranscriptSources, []byte("null")) || own.Registration != nil || own.RegisteredAt != nil || own.TranscriptSourcesAt != nil
	switch own.Kind {
	case OwnUseRecord:
		if origin {
			return own, errors.New("session uses: credential use cannot carry origin evidence")
		}
	case OwnRestoreClosed:
		if origin || own.Person != nil || own.Unresolved || own.Projects == nil || (own.Session == "") == (own.SessionSHA256 == nil) || own.SessionSHA256 != nil && !validSessionSHA256(*own.SessionSHA256) {
			return own, errors.New("session uses: closure requires projects and no person or origin evidence")
		}
	case OwnTranscriptSources:
		var source struct {
			Kind     string   `json:"kind"`
			Sessions []string `json:"sessions"`
		}
		if json.Unmarshal(own.TranscriptSources, &source) != nil || source.Kind != "none" && source.Kind != "sessions" && source.Kind != "incomplete" || source.Kind == "none" && len(source.Sessions) != 0 || source.Kind == "sessions" && len(source.Sessions) == 0 {
			return own, errors.New("session uses: invalid transcript sources")
		}
	default:
		return own, errors.New("session uses: unknown own row kind")
	}
	return own, nil
}

func decodeBroker(raw []byte) (NumberedUse, error) {
	var use NumberedUse
	members, err := wholeObject(raw, &use, brokerFields, brokerNullable)
	if err != nil {
		return use, err
	}
	if use.Number <= 0 || use.Session == "" && (use.Kind != DispatchOwnRecord || use.Own == nil || use.Own.SessionSHA256 == nil) {
		return use, errors.New("session uses: broker row needs a positive number and a valid identity")
	}
	if use.Own != nil {
		own, err := decodeOwn(members["own"])
		if err != nil {
			return use, err
		}
		use.Own = &own
	}
	if use.Kind != IssuedWithCoverage && len(use.CoveredBy) != 0 {
		return use, errors.New("session uses: unexpected coverage references")
	}
	switch use.Kind {
	case UseRecord, BeforeRecords, SealedRecord, IssuedWithoutYes, RestoreClosedRecord:
		if use.UseNumber != nil || use.Own != nil {
			return use, errors.New("session uses: unexpected evidence reference")
		}
	case IssuedWithYes, IssuedWithCoverage:
		if use.UseNumber == nil || *use.UseNumber <= 0 || *use.UseNumber >= use.Number || use.Own != nil {
			return use, errors.New("session uses: invalid issuance attestation")
		}
		if use.Kind == IssuedWithCoverage {
			if len(use.CoveredBy) == 0 || numberList(use.CoveredBy) != nil {
				return use, errors.New("session uses: coverage needs ordered earlier references")
			}
			for _, number := range use.CoveredBy {
				if number >= use.Number || number == *use.UseNumber {
					return use, errors.New("session uses: coverage reference is future or circular")
				}
			}
		}
	case DispatchOwnRecord:
		if use.Own == nil || use.Own.Session != use.Session || use.UseNumber != nil {
			return use, errors.New("session uses: invalid own replay record")
		}
	default:
		return use, errors.New("session uses: unknown broker row kind")
	}
	return use, nil
}

func brokerPage(raw json.RawMessage) ([]NumberedUse, error) {
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	if len(rows) > MaxNumberedUses {
		return nil, errors.New("session uses: broker page exceeds 500 records")
	}
	uses := make([]NumberedUse, 0, len(rows))
	var previous int64
	for _, row := range rows {
		use, err := decodeBroker(row)
		if err != nil {
			return nil, err
		}
		if use.Number <= previous {
			return nil, errors.New("session uses: broker page is not ordered")
		}
		previous = use.Number
		uses = append(uses, use)
	}
	return uses, nil
}

func ownPage(raw json.RawMessage) ([]OwnSessionUse, error) {
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	if len(rows) > MaxNumberedUses {
		return nil, errors.New("session uses: own page exceeds 500 records")
	}
	uses := make([]OwnSessionUse, 0, len(rows))
	var previous int64
	for _, row := range rows {
		own, err := decodeOwn(row)
		if err != nil {
			return nil, err
		}
		if own.Number <= previous {
			return nil, errors.New("session uses: own page is not ordered")
		}
		previous = own.Number
		uses = append(uses, own)
	}
	return uses, nil
}

// DecodeNumberedUses takes a message with every member of NumberedUses, also the nullable ones. It
// passes over a member of the message that it does not know, so that a newer broker can add one. A row
// with such a member is refused, since the row would not be stored as it was written.
func DecodeNumberedUses(raw []byte) (NumberedUses, error) {
	var batch NumberedUses
	members, err := objectWith(raw, &batch, []string{"after", "uses", "broker_newest", "own_newest", "knew_row_rules_since", "knew_effective_on", "seal_cursor", "held_own", "not_held_own", "own_uses", "historical_accounts"}, []string{"knew_row_rules_since", "knew_effective_on"}, true)
	if err != nil {
		return batch, err
	}
	batch.Uses, err = brokerPage(members["uses"])
	if err != nil {
		return batch, err
	}
	batch.OwnUses, err = ownPage(members["own_uses"])
	if err != nil {
		return batch, err
	}
	var accounts []json.RawMessage
	if err := json.Unmarshal(members["historical_accounts"], &accounts); err != nil {
		return batch, err
	}
	if len(accounts) > MaxNumberedUses {
		return batch, errors.New("session uses: historical account page exceeds 500 mappings")
	}
	batch.HistoricalAccounts = make([]HistoricalAccount, 0, len(accounts))
	for _, raw := range accounts {
		var account HistoricalAccount
		if _, err := wholeObject(raw, &account, []string{"principal", "projects"}, []string{"projects"}); err != nil {
			return batch, err
		}
		if account.Principal == "" {
			return batch, errors.New("session uses: historical account principal is empty")
		}
		batch.HistoricalAccounts = append(batch.HistoricalAccounts, account)
	}
	if batch.After < 0 || batch.OwnNewest < 0 || batch.BrokerNewest < batch.After {
		return batch, errors.New("session uses: invalid request prefix")
	}
	for _, numbers := range [][]int64{batch.HeldOwn, batch.NotHeldOwn} {
		if err := numberList(numbers); err != nil {
			return batch, err
		}
	}
	previous := batch.After
	for _, use := range batch.Uses {
		if use.Number <= previous || use.Number > batch.BrokerNewest {
			return batch, errors.New("session uses: row outside request prefix")
		}
		previous = use.Number
	}
	return batch, nil
}

// DecodeUseConfirmation takes an answer with every member of UseConfirmation, also the nullable ones,
// and passes over a member that it does not know, as DecodeNumberedUses does.
func DecodeUseConfirmation(raw []byte) (UseConfirmation, error) {
	var answer UseConfirmation
	members, err := objectWith(raw, &answer, []string{"confirmed", "reset", "effective_on", "row_rules_since", "own_uses", "own_newest", "broker_uses", "broker_newest", "sessions_to_seal", "seal_cursor", "broker_complete", "own_complete", "seals_complete", "confirmed_own", "missing_own"}, []string{"effective_on", "row_rules_since"}, true)
	if err != nil {
		return answer, err
	}
	answer.BrokerUses, err = brokerPage(members["broker_uses"])
	if err != nil {
		return answer, err
	}
	answer.OwnUses, err = ownPage(members["own_uses"])
	if err != nil {
		return answer, err
	}
	if len(answer.SessionsToSeal) > MaxNumberedUses || answer.Confirmed < 0 || answer.OwnNewest < 0 || answer.BrokerNewest < answer.Confirmed {
		return answer, errors.New("session uses: invalid answer bounds")
	}
	for _, numbers := range [][]int64{answer.ConfirmedOwn, answer.MissingOwn} {
		if err := numberList(numbers); err != nil {
			return answer, err
		}
	}
	for _, session := range answer.SessionsToSeal {
		if session == "" {
			return answer, errors.New("session uses: empty session to seal")
		}
	}
	return answer, nil
}

// ValidateFor checks an answer against the message that it answers: that it confirms only what the
// message carried, and sends back only rows that the message shows the sender to lack.
func (a UseConfirmation) ValidateFor(request NumberedUses) error {
	last := request.After
	if n := len(request.Uses); n != 0 {
		last = request.Uses[n-1].Number
	}
	if a.Confirmed < 0 || a.Reset && a.Confirmed > request.After || !a.Reset && a.Confirmed != last {
		return errors.New("session uses: answer does not confirm the last carried record")
	}
	for _, number := range a.ConfirmedOwn {
		if !slices.Contains(request.HeldOwn, number) {
			return errors.New("session uses: own acknowledgement was not carried")
		}
	}
	broker, carried := request.After, 0
	for _, use := range a.BrokerUses {
		for carried < len(request.Uses) && request.Uses[carried].Number < use.Number {
			carried++
		}
		held := carried < len(request.Uses) && request.Uses[carried].Number == use.Number
		if held || use.Number <= broker || use.Number > a.BrokerNewest || use.Number > last && use.Number <= request.BrokerNewest {
			return errors.New("session uses: broker replay names a row that the message does not show as missing")
		}
		broker = use.Number
	}
	if a.BrokerComplete && (last != request.BrokerNewest || max(broker, last) < a.BrokerNewest) {
		return errors.New("session uses: incomplete broker replay called complete")
	}
	own := request.OwnNewest
	for _, use := range a.OwnUses {
		if use.Number <= own || use.Number > a.OwnNewest {
			return errors.New("session uses: own replay is outside the requested prefix")
		}
		own = use.Number
	}
	if a.OwnComplete && own < a.OwnNewest {
		return errors.New("session uses: incomplete own replay called complete")
	}
	return nil
}

func numberList(numbers []int64) error {
	if len(numbers) > MaxNumberedUses {
		return errors.New("session uses: identity page exceeds 500 records")
	}
	var previous int64
	for _, number := range numbers {
		if number <= previous {
			return errors.New("session uses: identity page is not positive sorted unique")
		}
		previous = number
	}
	return nil
}

func validSessionSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if c < '0' || c > '9' && c < 'a' || c > 'f' {
			return false
		}
	}
	return true
}
