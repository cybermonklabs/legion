package oauthstore_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

type rowForm struct {
	name, kind   string
	takes        map[string]string
	seals, gives bool
}

const (
	each   = "null empty filled"
	noNull = "empty filled"
	filled = "filled"
)

var emptyMembers = map[string]string{
	"number": "0", "kind": `""`, "session": `""`, "principal": `""`, "person": `""`, "service": `""`, "held_for": `""`, "project_scope": `""`,
	"projects": "[]", "first_token_at": `""`, "principals": "[]", "use_number": "0", "own": "{}", "covered_by": "[]",
	"session_sha256": `""`, "unresolved": "false", "transcript_sources": `{"kind":"none"}`, "registration": `""`, "registered_at": "0", "transcript_sources_at": "0",
}

var absentMembers = map[string]string{
	"principal": "null", "person": "null", "service": "null", "held_for": "null", "project_scope": "null",
	"projects": "null", "first_token_at": "null", "principals": "[]", "use_number": "null", "own": "null", "covered_by": "[]",
	"session_sha256": "null", "unresolved": "false", "transcript_sources": "null", "registration": "null", "registered_at": "null", "transcript_sources_at": "null",
}

func filledMembers(number int64, kind, session string, first int64) map[string]string {
	sum := sha256.Sum256([]byte(session))
	return map[string]string{
		"number": strconv.FormatInt(number, 10), "kind": strconv.Quote(kind), "session": strconv.Quote(session),
		"principal": `"account:example-worker"`, "person": `"ada@example.com"`, "service": `"example-service"`, "held_for": `"bob@example.com"`, "project_scope": `"named"`,
		"projects": `["ACME"]`, "first_token_at": `"2026-12-01T09:00:00Z"`, "principals": `["account:old"]`,
		"use_number": strconv.FormatInt(first+2, 10), "covered_by": fmt.Sprintf("[%d]", first),
		"own":            object(ownMembers, map[string]string{"number": strconv.FormatInt(number, 10), "kind": `"use"`, "session": strconv.Quote(session), "person": `"ada@example.com"`, "projects": `["ACME"]`}),
		"session_sha256": strconv.Quote(hex.EncodeToString(sum[:])), "unresolved": "true", "transcript_sources": `{"kind":"sessions","sessions":["parent"]}`,
		"registration": `"registration"`, "registered_at": "1798531200000", "transcript_sources_at": "1798531200000",
	}
}

func membersOf(row reflect.Type) (names []string) {
	for i := range row.NumField() {
		if field := row.Field(i); field.Anonymous {
			names = append(names, membersOf(field.Type)...)
		} else {
			names = append(names, strings.Split(field.Tag.Get("json"), ",")[0])
		}
	}
	return names
}

var (
	brokerMembers = membersOf(reflect.TypeFor[oauthwire.NumberedUse]())
	ownMembers    = membersOf(reflect.TypeFor[oauthwire.OwnSessionUse]())
)

func object(members []string, values map[string]string) string {
	texts := make([]string, len(members))
	for i, member := range members {
		value, given := values[member]
		if !given {
			value = absentMembers[member]
		}
		texts[i] = strconv.Quote(member) + ":" + value
	}
	return "{" + strings.Join(texts, ",") + "}"
}

func takes(more map[string]string) map[string]string {
	all := map[string]string{"number": filled, "kind": filled, "session": filled}
	maps.Copy(all, more)
	return all
}

func useTakes() map[string]string {
	return takes(map[string]string{"principal": each, "person": each, "service": each, "held_for": each, "project_scope": each, "projects": each, "first_token_at": "null filled"})
}

func brokerForms() []rowForm {
	return []rowForm{
		{"a use", oauthwire.UseRecord, useTakes(), true, true},
		{"a session of before the records", oauthwire.BeforeRecords, takes(map[string]string{"principals": noNull}), false, false},
		{"a seal", oauthwire.SealedRecord, takes(nil), true, false},
		{"an issuance on Dispatch's yes", oauthwire.IssuedWithYes, takes(map[string]string{"use_number": filled}), true, true},
		{"an issuance by coverage", oauthwire.IssuedWithCoverage, takes(map[string]string{"use_number": filled, "covered_by": filled}), true, true},
		{"an issuance without a yes", oauthwire.IssuedWithoutYes, useTakes(), true, true},
		{"a row of Dispatch's own", oauthwire.DispatchOwnRecord, takes(map[string]string{"own": filled}), true, true},
		{"a closure", oauthwire.RestoreClosedRecord, takes(map[string]string{"projects": noNull}), true, false},
	}
}

func ownForms() []rowForm {
	return []rowForm{
		{"a use", oauthwire.OwnUseRecord, takes(map[string]string{"person": each, "projects": each, "unresolved": noNull}), true, true},
		{"the sources of a transcript", oauthwire.OwnTranscriptSources, takes(map[string]string{"transcript_sources": noNull, "registration": each, "registered_at": each, "transcript_sources_at": each}), true, false},
		{"a closure by name", oauthwire.OwnRestoreClosed, takes(map[string]string{"projects": noNull}), true, false},
		{"a closure by digest", oauthwire.OwnRestoreClosed, takes(map[string]string{"projects": noNull, "session": "empty", "session_sha256": filled}), true, false},
	}
}

func (f rowForm) row(filledWith map[string]string) map[string]string {
	row := map[string]string{}
	for member, taken := range f.takes {
		switch {
		case member == "unresolved" || taken == "empty":
			row[member] = emptyMembers[member]
		default:
			row[member] = filledWith[member]
		}
	}
	return row
}

func supportOf(kind string, first int64, session string, row map[string]string) []string {
	use := func(number int64, principal string) string {
		values := filledMembers(number, oauthwire.UseRecord, session, first)
		return object(brokerMembers, map[string]string{"number": values["number"], "kind": values["kind"], "session": values["session"], "principal": principal, "person": values["person"], "projects": values["projects"]})
	}
	switch kind {
	case oauthwire.IssuedWithYes:
		return []string{use(first+2, `"account:first"`)}
	case oauthwire.IssuedWithCoverage:
		issued := object(brokerMembers, map[string]string{"number": strconv.FormatInt(first+1, 10), "kind": `"issued_with_yes"`, "session": strconv.Quote(session), "use_number": strconv.FormatInt(first, 10)})
		return []string{use(first, `"account:first"`), issued, use(first+2, `"account:second"`)}
	case oauthwire.IssuedWithoutYes:
		same := maps.Clone(row)
		same["number"], same["kind"] = strconv.FormatInt(first, 10), `"use"`
		return []string{object(brokerMembers, same)}
	}
	return nil
}

type exchangeForm struct {
	name  string
	meets func(h *useHistory) (refused []string)
}

func exchangeForms() []exchangeForm {
	return []exchangeForm{
		{"a use that more rows cover than one row can name", func(h *useHistory) []string {
			h.dispatch.on = true
			var projects []string
			var covering []int64
			for number := range int64(oauthwire.MaxNumberedUses + 1) {
				project := fmt.Sprintf("P%04d", number+1)
				projects, covering = append(projects, project), append(covering, number+1)
				h.dispatch.own[number+1] = oauthwire.OwnSessionUse{Number: number + 1, Kind: oauthwire.OwnUseRecord, Session: "wide", Person: new("ada@example.com"), Projects: &[]string{project}, TranscriptSources: json.RawMessage("null")}
			}
			h.settles()
			var last int64
			for _, use := range []struct {
				projects []string
				known    bool
			}{{projects[:oauthwire.MaxNumberedUses], true}, {projects, false}} {
				row := numberedUse("wide", factsIssued)
				row.Projects = &use.projects
				number, err := h.s.RecordUse(h.t.Context(), row)
				h.try("record a use", err)
				if err := guardUse(h.t, h.s, number, "wide"); use.known && err != nil || !use.known && !errors.Is(err, oauthstore.ErrUseUnconfirmed) {
					h.t.Errorf("a credential for a use that %d rows cover: %v, want it issued %t", len(use.projects), err, use.known)
				}
				last = number
			}
			return []string{h.answerWith(func(a *oauthwire.UseConfirmation) {
				a.BrokerUses = []oauthwire.NumberedUse{{Number: a.BrokerNewest + 1, Kind: oauthwire.IssuedWithCoverage, Session: "wide", Principals: []string{}, UseNumber: &last, CoveredBy: covering}}
				a.BrokerNewest++
			})}
		}},
		{"a row that names one which the broker still lacks", func(h *useHistory) []string {
			numbered := func(number int64, session, principal string) oauthwire.NumberedUse {
				use := numberedUse(session, factsIssued)
				use.Number, use.Principal = number, &principal
				h.dispatch.rows[number] = use
				return use
			}
			for number := range int64(oauthwire.MaxNumberedUses) {
				numbered(number+1, "old-"+strconv.FormatInt(number, 10), "account:old")
			}
			h.exchanges()
			batch, err := h.s.UseBatch(h.t.Context())
			h.try("read the next message", err)
			newest, last := batch.Request.BrokerNewest, batch.Request.Uses[len(batch.Request.Uses)-1].Number
			lost, required := numbered(last+100, "covered", "account:first"), numbered(newest+10, "covered", "account:second")
			coverage := oauthwire.NumberedUse{Number: newest + 11, Kind: oauthwire.IssuedWithCoverage, Session: "covered", Principals: []string{}, UseNumber: &required.Number, CoveredBy: []int64{lost.Number}}
			h.dispatch.rows[coverage.Number] = coverage
			if lost.Number >= newest {
				h.t.Fatalf("the message ends at %d of %d, so it shows that the broker lacks %d", last, newest, lost.Number)
			}
			return []string{h.answerWith(func(a *oauthwire.UseConfirmation) {
				a.BrokerUses, a.BrokerNewest = []oauthwire.NumberedUse{required, coverage}, coverage.Number
			})}
		}},
		{"a number that a restored Dispatch asks for and never used", func(h *useHistory) []string {
			own := func(number int64) {
				h.dispatch.own[number] = oauthwire.OwnSessionUse{Number: number, Kind: oauthwire.OwnUseRecord, Session: "asked", Person: new("ada@example.com"), Projects: &[]string{"ACME"}, TranscriptSources: json.RawMessage("null")}
			}
			own(5)
			h.settles()
			saved := h.dispatch.copied()
			for _, number := range []int64{6, 8, 9, 10} {
				own(number)
			}
			h.settles()
			h.dispatch, h.last = saved.restoredBefore(10, 1), ""
			return nil
		}},
		{"an answer above the size that the broker reads", func(h *useHistory) []string {
			sources := json.RawMessage(`{"kind":"sessions","sessions":["` + strings.Repeat("s", 17<<10) + `"]}`)
			for number := int64(1); number <= 2*oauthwire.MaxNumberedUses; number++ {
				own := oauthwire.OwnSessionUse{Number: number, Kind: oauthwire.OwnTranscriptSources, Session: "long-" + strconv.FormatInt(number, 10), TranscriptSources: sources}
				h.dispatch.own[number] = own
				if number <= oauthwire.MaxNumberedUses {
					h.dispatch.rows[number] = oauthwire.NumberedUse{Number: number, Kind: oauthwire.DispatchOwnRecord, Session: own.Session, Principals: []string{}, Own: &own, CoveredBy: []int64{}}
				}
			}
			long := h.answerWith(func(*oauthwire.UseConfirmation) {})
			if len(long) <= oauthwire.MaxUseAnswerBytes {
				h.t.Fatalf("the answer has %d bytes, and the broker reads %d", len(long), oauthwire.MaxUseAnswerBytes)
			}
			for number := int64(201); number <= 2*oauthwire.MaxNumberedUses; number++ {
				delete(h.dispatch.rows, number)
				delete(h.dispatch.own, number)
			}
			return []string{long}
		}},
		{"a text that PostgreSQL cannot store", func(h *useHistory) (refused []string) {
			h.dispatch.own[1] = oauthwire.OwnSessionUse{Number: 1, Kind: oauthwire.OwnTranscriptSources, Session: "child", TranscriptSources: json.RawMessage(`{"kind":"sessions","sessions":["parent"]}`)}
			h.dispatch.seals = []string{"named"}
			whole := h.answerWith(func(*oauthwire.UseConfirmation) {})
			for text, other := range map[string]string{`"child"`: `"a\u0000b"`, `"parent"`: `"\ud800"`, `"named"`: `"a\u0000b"`, `"0:1"`: `"a\u0000b"`} {
				refused = append(refused, strings.Replace(whole, text, other, 1))
			}
			return refused
		}},
	}
}

func (h *useHistory) answerWith(change func(*oauthwire.UseConfirmation)) string {
	h.t.Helper()
	batch, err := h.s.UseBatch(h.t.Context())
	h.try("read the next message", err)
	answer := h.dispatch.copied().answer(batch.Request)
	change(&answer)
	return useText(answer)
}

func (h *useHistory) refuses(raw string) {
	h.t.Helper()
	batch, err := h.s.UseBatch(h.t.Context())
	h.try("read the next message", err)
	answer, err := oauthwire.DecodeUseConfirmation([]byte(raw))
	if err == nil {
		err = answer.ValidateFor(batch.Request)
	}
	if err == nil {
		h.t.Errorf("the broker takes the answer %.600s", raw)
	}
}

func hasEachKind(t *testing.T, forms []rowForm, kinds []string) {
	t.Helper()
	for _, kind := range kinds {
		if !slices.ContainsFunc(forms, func(form rowForm) bool { return form.kind == kind }) {
			t.Errorf("a row of the kind %s has no case", kind)
		}
	}
}

func TestEachFormOfARowIsRefusedOrStoredWithItsEffect(t *testing.T) {
	t.Parallel()
	hasEachKind(t, brokerForms(), oauthwire.UseKinds)
	hasEachKind(t, ownForms(), oauthwire.OwnUseKinds)
	for _, form := range brokerForms() {
		t.Run("the broker's row: "+form.name, func(t *testing.T) {
			t.Parallel()
			testEachMember(t, form, false, func(row map[string]string, first, _ int64, session string) (brokerUses, ownUses []string) {
				return append(supportOf(form.kind, first, session, row), object(brokerMembers, row)), nil
			})
		})
	}
	for _, form := range ownForms() {
		t.Run("Dispatch's row: "+form.name, func(t *testing.T) {
			t.Parallel()
			testEachMember(t, form, true, func(row map[string]string, _, _ int64, _ string) (brokerUses, ownUses []string) {
				return nil, []string{object(ownMembers, row)}
			})
		})
		t.Run("Dispatch's row inside the broker's: "+form.name, func(t *testing.T) {
			t.Parallel()
			testEachMember(t, form, true, func(row map[string]string, _, number int64, _ string) (brokerUses, ownUses []string) {
				return []string{object(brokerMembers, map[string]string{"number": strconv.FormatInt(number, 10), "kind": `"dispatch_own"`, "session": row["session"], "own": object(ownMembers, row)})}, nil
			})
		})
	}
	for _, form := range exchangeForms() {
		t.Run("the exchange: "+form.name, func(t *testing.T) {
			t.Parallel()
			h := newUseHistory(t, 0, oauthwire.MaxNumberedUses, oauthwire.MaxNumberedUses)
			for _, answer := range form.meets(h) {
				h.refuses(answer)
			}
			h.settles()
			h.checksRows()
		})
	}
}

func testEachMember(t *testing.T, form rowForm, own bool, sent func(row map[string]string, first, number int64, session string) (brokerUses, ownUses []string)) {
	t.Helper()
	s, pool := newStore(t)
	members := brokerMembers
	if own {
		members = ownMembers
	}
	for i, member := range members {
		if _, given := emptyMembers[member]; !given {
			t.Fatalf("the member %s has no case", member)
		}
		for j, value := range strings.Fields(each) {
			batch, err := s.UseBatch(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			session, first := fmt.Sprintf("form-%d-%d", i, j), batch.Request.BrokerNewest+1
			number, ownNumber := first+3, int64(1000+10*i+j)
			fills := filledMembers(number, form.kind, session, first)
			if own {
				fills["number"] = strconv.FormatInt(ownNumber, 10)
			}
			row := form.row(fills)
			text := map[string]string{"null": "null", "empty": emptyMembers[member], filled: fills[member]}[value]
			accepted := text == absentMembers[member]
			taken, carried := form.takes[member]
			if carried {
				accepted = slices.Contains(strings.Fields(taken), value)
			}
			row[member] = text
			brokerUses, ownUses := sent(row, first, number, session)
			answer := useAnswer(batch, nil)
			if len(brokerUses) != 0 {
				answer.BrokerNewest = number
			}
			if len(ownUses) != 0 {
				answer.OwnNewest = ownNumber
			}
			raw, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			whole := strings.Replace(string(raw), `"broker_uses":[]`, `"broker_uses":[`+strings.Join(brokerUses, ",")+`]`, 1)
			whole = strings.Replace(whole, `"own_uses":[]`, `"own_uses":[`+strings.Join(ownUses, ",")+`]`, 1)
			answer, err = oauthwire.DecodeUseConfirmation([]byte(whole))
			if (err == nil) != accepted {
				t.Errorf("%s %s: %v, want it accepted %t\n%s", member, value, err, accepted, whole)
			}
			if err != nil {
				continue
			}
			if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
				t.Fatalf("%s %s is accepted and not stored: %v\n%s", member, value, err, whole)
			}
			known := form.gives && !(carried && (value != filled && (member == "person" || member == "projects") || value == filled && member == "unresolved"))
			checkRowEffect(t, s, pool, form, session, known, slices.Concat(brokerUses, ownUses))
		}
	}
}

func checkRowEffect(t *testing.T, s *oauthstore.Store, pool *pgxpool.Pool, form rowForm, session string, known bool, sent []string) {
	t.Helper()
	for _, row := range sent {
		var kept bool
		if err := pool.QueryRow(t.Context(), `select exists(select 1 from oauth_token_facts where payload=$1::text::jsonb) or exists(select 1 from oauth_dispatch_own_uses where payload=$1::text::jsonb)`, row).Scan(&kept); err != nil || !kept {
			t.Errorf("the row is stored as it was sent: %t, %v\n%s", kept, err, row)
		}
	}
	last := sent[len(sent)-1]
	var effect bool
	switch form.kind {
	case oauthwire.UseRecord:
		if err := pool.QueryRow(t.Context(), `select exists(select 1 from oauth_confirmed_uses where number=($1::text::jsonb->>'number')::bigint) or $1::text::jsonb ? 'unresolved' or $1::text::jsonb->>'kind'='dispatch_own'`, last).Scan(&effect); err != nil || !effect {
			t.Errorf("the use counts as confirmed: %t, %v\n%s", effect, err, last)
		}
	case oauthwire.BeforeRecords:
		if err := pool.QueryRow(t.Context(), `select not exists(select 1 from jsonb_array_elements_text($1::text::jsonb->'principals') name where not exists(select 1 from oauth_historical_principals where principal=name))`, last).Scan(&effect); err != nil || !effect {
			t.Errorf("the accounts are kept: %t, %v\n%s", effect, err, last)
		}
	case oauthwire.RestoreClosedRecord:
		if err := pool.QueryRow(t.Context(), `select coalesce((select to_jsonb(projects)=coalesce(nullif($1::text::jsonb->'own','null')->'projects',$1::text::jsonb->'projects') from oauth_restore_closures where session_sha256=sha256(convert_to($2,'UTF8'))),false)`, last, session).Scan(&effect); err != nil || !effect {
			t.Errorf("the session is closed for the row's projects: %t, %v\n%s", effect, err, last)
		}
	}
	probe := numberedUse(session, factsIssued)
	principal := "account:probe"
	probe.Principal = &principal
	number, err := s.RecordUse(t.Context(), probe)
	if err != nil {
		t.Fatal(err)
	}
	if a, err := s.ReadUseAdmission(t.Context(), session, number); err != nil || a.Sealed != form.seals || a.Known != known {
		t.Errorf("the session is sealed %t and has the project %t, %v; want %t and %t\n%s", a.Sealed, a.Known, err, form.seals, known, last)
	}
}
