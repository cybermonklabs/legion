package oauthwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// MaxNumberedUses bounds each page of either immutable log and each exact-identity list.
const MaxNumberedUses = 500

// MaxUseBytes bounds each list of rows in a message or an answer, and SessionsToSeal, as the JSON text
// that the message or the answer writes. A list of one element can be longer, so a larger row goes alone.
// A decoder refuses any other longer list.
const MaxUseBytes = 4 << 20

// MaxUseAnswerBytes bounds the body of an answer. The broker reads no larger one.
const MaxUseAnswerBytes = 16 << 20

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

// UseKinds are the kinds of a row of the broker's record. A row of another kind is refused.
var UseKinds = []string{UseRecord, BeforeRecords, SealedRecord, IssuedWithYes, IssuedWithCoverage, IssuedWithoutYes, DispatchOwnRecord, RestoreClosedRecord}

// OwnUseKinds are the kinds of a row that Dispatch recorded on its own. A row of another kind is refused.
var OwnUseKinds = []string{OwnUseRecord, OwnTranscriptSources, OwnRestoreClosed}

// OwnSessionUse is a row that Dispatch recorded on its own, under Dispatch's number: a use, the
// sessions that a session's transcript comes from, or a session closed after a restore. A closed
// session is named by Session or by SessionSHA256, never by both, and has the projects it may know. A
// session can be closed by several rows of either side, and the projects of all of them count.
//
// A decoder refuses a row that has a member of another kind, since nothing would read it.
type OwnSessionUse struct {
	// Number is Dispatch's number for the row. Dispatch gives a number once, also after a restore of its
	// database: a new one is the clock's microseconds, or one more than the greatest that its database, its
	// list at the message hub or a message of the broker names, whichever is greater. The broker refuses
	// another row under a number that it holds.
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
	// Unresolved says that Dispatch could not settle what the use was. The row still seals its session, and
	// adds nothing to what the session is known to hold.
	Unresolved bool `json:"unresolved"`
	// TranscriptSources is the object that names the sessions whose transcripts the session began with. Its
	// kind is none, sessions or incomplete, and its sessions are the names, left out where there is none.
	// Null in a row of another kind.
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
// UseNumber is the use that an issuance answers, and CoveredBy the earlier rows that already gave the
// session everything the use names. A decoder refuses a row that has a member of another kind.
//
// A use is new where it brings its session a person, a service without a person or a project that no use
// which Dispatch has confirmed for the session names, and no row of Dispatch's own that it has settled.
// Whether a confirmed use was ever issued does not count.
//
// Uses that differ in ProjectScope or FirstTokenAt alone have one identity. A use whose first token is
// older than the recorded one gets a row and a number of its own, and what Dispatch confirmed or the
// broker issued for one use holds for each use of its identity.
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
	// row that is no use and no issued_without_yes. The other issuances have it in the row of their use.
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
	// CoveredBy are the numbers of the earlier rows that already gave the session everything that the use
	// names: uses that Dispatch had confirmed, and dispatch_own rows of a use that Dispatch has settled. The
	// list has at most MaxNumberedUses numbers: a use that needs more rows counts as new. It is empty in a
	// row that is not issued_with_coverage.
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
//
// No text of a message or an answer has a NUL character or half of a surrogate pair, since neither side's
// database can store one. A decoder refuses it.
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
	// SealCursor is the SealCursor of Dispatch's last answer. An empty text begins the list again, as it is
	// after an answer with another RowRulesSince.
	SealCursor string `json:"seal_cursor"`
	// HeldOwn are the numbers of Dispatch's own rows that the broker has stored and Dispatch has not yet
	// confirmed as stored.
	HeldOwn []int64 `json:"held_own"`
	// NotHeldOwn are the numbers of Dispatch's own rows that Dispatch asked for and the broker does not have.
	// It names a number that Dispatch never used in the same way. The list stays empty until the message
	// reaches BrokerNewest and the last answer had BrokerComplete and OwnComplete, so a number that is
	// neither here nor in OwnUses can still be one that the broker lacks.
	NotHeldOwn []int64 `json:"not_held_own"`
	// OwnUses are the rows of Dispatch's own that Dispatch asked for and the broker has.
	OwnUses []OwnSessionUse `json:"own_uses"`
	// HistoricalAccounts is a page of the accounts that the before_records rows of the whole record name. The
	// broker sends every page after its process has started, every five minutes from then on, and again
	// after a Reset. So the accounts of the rows in Uses can come in a later message.
	HistoricalAccounts []HistoricalAccount `json:"historical_accounts"`
}

// UseConfirmation is Dispatch's answer to a NumberedUses message. Confirmed is the last row that the
// message carried, or with Reset a number no later than After to send again from. BrokerUses holds the
// broker's own rows that it lacks, from the lowest on: those between After and the last carried row that
// the message does not have, and those above the message's BrokerNewest. Where more of the first kind are
// missing than one answer takes, Dispatch resets to After, and the next message shows the rest. The
// second kind comes only in the answer to a message that reaches its BrokerNewest, since a row can name
// an earlier one that a later message would show as missing. The broker refuses it in any other answer.
// BrokerComplete and OwnComplete say that the broker lacks no row once it has stored this answer. Only
// a message that reaches its BrokerNewest can have BrokerComplete, since a later one shows the rest of
// the range. A null EffectiveOn leaves the broker's last answer about the row rules in force, and
// changes nothing else. MissingOwn asks for rows of Dispatch's own.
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
	// OwnComplete says that the broker lacks no row of its own that Dispatch holds, once the broker has
	// stored this answer. It says nothing of the numbers in MissingOwn and can be true beside them, as it has
	// to be before the broker says in NotHeldOwn which of them it lacks.
	OwnComplete bool `json:"own_complete"`
	// SealsComplete says that no session is left to seal after this answer.
	SealsComplete bool `json:"seals_complete"`
	// ConfirmedOwn are the numbers of HeldOwn that Dispatch has recorded as stored by the broker.
	ConfirmedOwn []int64 `json:"confirmed_own"`
	// MissingOwn are the numbers of its own that Dispatch asks the broker for, since it holds no row under
	// them. The broker sends the row in OwnUses, or names the number in NotHeldOwn.
	MissingOwn []int64 `json:"missing_own"`
}

// SessionUseRestore is one page of what an operator gives the step after a restore, while every broker
// process is stopped: the names of sessions that may have uses which the restored database lost. Each
// page of one restore has the same Restore, a name that no earlier restore had, and an ID of its own. A
// session that is sealed stays as it is, but All or RulesWereOff closes it as well, and so does a restored
// database that does not say that the row rules are on.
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
	if err := checkTexts(raw); err != nil {
		return err
	}
	var input restore
	if _, err := decodeObject(raw, &input, objectForm{names: []string{"restore", "id", "sessions", "projects", "rules_were_off", "all", "row_rules_since", "broker_newest"}}); err != nil {
		return err
	}
	if input.BrokerNewest < 0 {
		return errors.New("session uses: restore broker_newest cannot be negative")
	}
	*s = SessionUseRestore(input)
	return nil
}

type objectForm struct {
	names, nullable, optional []string
	open                      bool
}

var brokerForm = objectForm{
	names:    []string{"number", "kind", "session", "principal", "person", "service", "held_for", "project_scope", "projects", "first_token_at", "principals", "use_number", "own", "covered_by"},
	nullable: []string{"principal", "person", "service", "held_for", "project_scope", "projects", "first_token_at", "use_number", "own"},
}

var ownForm = objectForm{
	names:    []string{"number", "kind", "session", "session_sha256", "person", "projects", "unresolved", "transcript_sources", "registration", "registered_at", "transcript_sources_at"},
	nullable: []string{"session_sha256", "person", "projects", "transcript_sources", "registration", "registered_at", "transcript_sources_at"},
}

func decodeObject(raw []byte, into any, form objectForm) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("session uses: expected one JSON object")
	}
	members := make(map[string]json.RawMessage, len(form.names))
	for decoder.More() {
		token, err = decoder.Token()
		if err != nil {
			return nil, err
		}
		name, ok := token.(string)
		known := ok && slices.Contains(form.names, name)
		if !known && !(ok && form.open) {
			return nil, fmt.Errorf("session uses: unknown member %q", name)
		}
		if !known && slices.ContainsFunc(form.names, func(other string) bool { return strings.EqualFold(other, name) }) {
			return nil, fmt.Errorf("session uses: member %q differs from a known one in its letter case alone", name)
		}
		if _, exists := members[name]; exists {
			return nil, fmt.Errorf("session uses: repeated member %q", name)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		if known && bytes.Equal(value, []byte("null")) && !slices.Contains(form.nullable, name) {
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
	for _, field := range form.names {
		if _, ok := members[field]; !ok && !slices.Contains(form.optional, field) {
			return nil, fmt.Errorf("session uses: required member %s is missing", field)
		}
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return nil, fmt.Errorf("session uses: decode: %w", err)
	}
	return members, nil
}

func escapedUnit(raw []byte) rune {
	if len(raw) < 6 || raw[0] != '\\' || raw[1] != 'u' {
		return -1
	}
	unit, err := strconv.ParseUint(string(raw[2:6]), 16, 16)
	if err != nil {
		return -1
	}
	return rune(unit)
}

func checkTexts(raw []byte) error {
	if !utf8.Valid(raw) {
		return errors.New("session uses: the JSON is not UTF-8")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		switch unit := escapedUnit(raw[i:]); {
		case unit == 0:
			return errors.New("session uses: a text has a NUL character, which PostgreSQL cannot store")
		case utf16.IsSurrogate(unit):
			if utf16.DecodeRune(unit, escapedUnit(raw[i+6:])) == utf8.RuneError {
				return errors.New("session uses: a text has half of a surrogate pair, which PostgreSQL cannot store")
			}
			i += 11
		case unit > 0:
			i += 5
		default:
			i++
		}
	}
	return nil
}

func checkListBytes(raw []byte, elements int) error {
	if elements > 1 && len(raw) > MaxUseBytes {
		return errors.New("session uses: a list of more than one element exceeds 4 MiB")
	}
	return nil
}

// WithinUseBytes returns the rows from the first one on that one list of a message can carry by
// MaxUseBytes.
func WithinUseBytes[T NumberedUse | OwnSessionUse](rows []T) ([]T, error) {
	written := len("[")
	for i, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			return nil, err
		}
		if written += len(raw) + len(","); i > 0 && written > MaxUseBytes {
			return rows[:i], nil
		}
	}
	return rows, nil
}

func checkTranscriptSources(raw []byte) error {
	var source struct {
		Kind     string   `json:"kind"`
		Sessions []string `json:"sessions"`
	}
	if _, err := decodeObject(raw, &source, objectForm{names: []string{"kind", "sessions"}, optional: []string{"sessions"}, open: true}); err != nil {
		return err
	}
	named := len(source.Sessions) != 0
	if source.Kind != "incomplete" && !(source.Kind == "none" && !named) && !(source.Kind == "sessions" && named) || slices.Contains(source.Sessions, "") {
		return errors.New("session uses: invalid transcript sources")
	}
	return nil
}

func namesProjects(projects *[]string) bool {
	return projects == nil || !slices.Contains(*projects, "")
}

func decodeOwn(raw []byte) (OwnSessionUse, error) {
	var own OwnSessionUse
	if _, err := decodeObject(raw, &own, ownForm); err != nil {
		return own, err
	}
	if !slices.Contains(OwnUseKinds, own.Kind) {
		return own, errors.New("session uses: unknown own row kind")
	}
	if own.Number <= 0 || (own.Session == "") == (own.SessionSHA256 == nil) || !namesProjects(own.Projects) {
		return own, errors.New("session uses: own row needs a positive number, one valid identity and no empty project")
	}
	carried := OwnSessionUse{Number: own.Number, Kind: own.Kind, Session: own.Session, TranscriptSources: json.RawMessage("null")}
	switch own.Kind {
	case OwnUseRecord:
		carried.Person, carried.Projects, carried.Unresolved = own.Person, own.Projects, own.Unresolved
	case OwnTranscriptSources:
		if err := checkTranscriptSources(own.TranscriptSources); err != nil {
			return own, err
		}
		carried.TranscriptSources, carried.TranscriptSourcesAt = own.TranscriptSources, own.TranscriptSourcesAt
		carried.Registration, carried.RegisteredAt = own.Registration, own.RegisteredAt
	case OwnRestoreClosed:
		if own.Projects == nil || own.SessionSHA256 != nil && !validSessionSHA256(*own.SessionSHA256) {
			return own, errors.New("session uses: closure requires projects and a valid digest")
		}
		carried.SessionSHA256, carried.Projects = own.SessionSHA256, own.Projects
	}
	if !reflect.DeepEqual(own, carried) {
		return own, fmt.Errorf("session uses: own %s row has a member of another kind", own.Kind)
	}
	return own, nil
}

func decodeBroker(raw []byte) (NumberedUse, error) {
	var use NumberedUse
	members, err := decodeObject(raw, &use, brokerForm)
	if err != nil {
		return use, err
	}
	if !slices.Contains(UseKinds, use.Kind) {
		return use, errors.New("session uses: unknown broker row kind")
	}
	if use.Number <= 0 || use.Session == "" && use.Kind != DispatchOwnRecord || !namesProjects(use.Projects) {
		return use, errors.New("session uses: broker row needs a positive number, a valid identity and no empty project")
	}
	carried := NumberedUse{Number: use.Number, Kind: use.Kind, Session: use.Session, Principals: []string{}, CoveredBy: []int64{}}
	switch use.Kind {
	case UseRecord, IssuedWithoutYes:
		carried.Principal, carried.TokenUse = use.Principal, use.TokenUse
	case BeforeRecords:
		carried.Principals = use.Principals
	case IssuedWithYes, IssuedWithCoverage:
		if use.UseNumber == nil || *use.UseNumber <= 0 || *use.UseNumber >= use.Number {
			return use, errors.New("session uses: invalid issuance attestation")
		}
		carried.UseNumber = use.UseNumber
		if use.Kind == IssuedWithCoverage {
			if len(use.CoveredBy) == 0 || numberList(use.CoveredBy) != nil {
				return use, errors.New("session uses: coverage needs ordered earlier references")
			}
			for _, number := range use.CoveredBy {
				if number >= use.Number || number == *use.UseNumber {
					return use, errors.New("session uses: coverage reference is future or circular")
				}
			}
			carried.CoveredBy = use.CoveredBy
		}
	case RestoreClosedRecord:
		if use.Projects == nil {
			return use, errors.New("session uses: closure requires projects")
		}
		carried.Projects = use.Projects
	case DispatchOwnRecord:
		if use.Own == nil {
			return use, errors.New("session uses: invalid own replay record")
		}
		own, err := decodeOwn(members["own"])
		if err != nil {
			return use, err
		}
		if own.Session != use.Session {
			return use, errors.New("session uses: own replay record names another session")
		}
		use.Own, carried.Own = &own, &own
	}
	if !reflect.DeepEqual(use, carried) {
		return use, fmt.Errorf("session uses: broker %s row has a member of another kind", use.Kind)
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
	if err := checkListBytes(raw, len(rows)); err != nil {
		return nil, err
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
	if err := checkListBytes(raw, len(rows)); err != nil {
		return nil, err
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
	if err := checkTexts(raw); err != nil {
		return batch, err
	}
	members, err := decodeObject(raw, &batch, objectForm{
		names:    []string{"after", "uses", "broker_newest", "own_newest", "knew_row_rules_since", "knew_effective_on", "seal_cursor", "held_own", "not_held_own", "own_uses", "historical_accounts"},
		nullable: []string{"knew_row_rules_since", "knew_effective_on"},
		open:     true,
	})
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
		if _, err := decodeObject(raw, &account, objectForm{names: []string{"principal", "projects"}, nullable: []string{"projects"}}); err != nil {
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
	if err := checkTexts(raw); err != nil {
		return answer, err
	}
	members, err := decodeObject(raw, &answer, objectForm{
		names:    []string{"confirmed", "reset", "effective_on", "row_rules_since", "own_uses", "own_newest", "broker_uses", "broker_newest", "sessions_to_seal", "seal_cursor", "broker_complete", "own_complete", "seals_complete", "confirmed_own", "missing_own"},
		nullable: []string{"effective_on", "row_rules_since"},
		open:     true,
	})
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
	if err := checkListBytes(members["sessions_to_seal"], len(answer.SessionsToSeal)); err != nil {
		return answer, err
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
		if held || use.Number <= broker || use.Number > a.BrokerNewest || use.Number > last && last != request.BrokerNewest {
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
