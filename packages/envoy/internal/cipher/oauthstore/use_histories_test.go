package oauthstore_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	useHistories     = 16
	useHistorySteps  = 60
	useHistoryEnough = 200
)

type standInDispatch struct {
	rows       map[int64]oauthwire.NumberedUse
	own        map[int64]oauthwire.OwnSessionUse
	asked      map[int64]bool
	seals      []string
	restores   int
	through    int64
	on, unsure bool

	rowsEach, ownEach int
}

func (d *standInDispatch) copied() *standInDispatch {
	return &standInDispatch{rows: maps.Clone(d.rows), own: maps.Clone(d.own), asked: maps.Clone(d.asked), seals: slices.Clone(d.seals), through: d.through, on: d.on, rowsEach: d.rowsEach, ownEach: d.ownEach}
}

func (d *standInDispatch) restoredBefore(next int64, restores int) *standInDispatch {
	restored := d.copied()
	restored.restores = restores
	for number := int64(1); number <= next; number++ {
		if _, held := restored.own[number]; !held {
			restored.asked[number] = true
		}
	}
	return restored
}

func (d *standInDispatch) newest() (newest int64) {
	for number := range d.rows {
		newest = max(newest, number)
	}
	return newest
}

func (d *standInDispatch) answer(request oauthwire.NumberedUses) oauthwire.UseConfirmation {
	a := oauthwire.UseConfirmation{OwnUses: []oauthwire.OwnSessionUse{}, BrokerUses: []oauthwire.NumberedUse{}, SessionsToSeal: []string{}, ConfirmedOwn: []int64{}, MissingOwn: []int64{}}
	if !d.unsure {
		if a.EffectiveOn = new(d.on); d.on {
			a.RowRulesSince = new("since")
		}
	}
	from, list := 0, fmt.Sprintf("%d:", d.restores)
	if place, same := strings.CutPrefix(request.SealCursor, list); same {
		from, _ = strconv.Atoi(place)
	}
	to := min(from+1, len(d.seals))
	a.SessionsToSeal = append(a.SessionsToSeal, d.seals[from:to]...)
	a.SealCursor, a.SealsComplete = list+strconv.Itoa(to), to == len(d.seals)
	for _, own := range request.OwnUses {
		d.own[own.Number] = own
	}
	for _, number := range request.NotHeldOwn {
		delete(d.asked, number)
	}
	for _, number := range request.HeldOwn {
		if _, held := d.own[number]; held {
			a.ConfirmedOwn = append(a.ConfirmedOwn, number)
		} else {
			d.asked[number] = true
		}
	}
	for _, use := range request.Uses {
		if use.Own != nil && request.After <= d.through {
			d.own[use.Own.Number] = *use.Own
		}
	}
	for _, number := range slices.Sorted(maps.Keys(d.asked)) {
		if _, held := d.own[number]; held {
			delete(d.asked, number)
		} else {
			a.MissingOwn = append(a.MissingOwn, number)
		}
	}
	a.OwnNewest = request.OwnNewest
	for _, number := range slices.Sorted(maps.Keys(d.own)) {
		if a.OwnNewest = max(a.OwnNewest, number); number > request.OwnNewest && len(a.OwnUses) < d.ownEach {
			a.OwnUses = append(a.OwnUses, d.own[number])
		}
	}
	n := len(a.OwnUses)
	a.OwnComplete = n == 0 || a.OwnUses[n-1].Number == a.OwnNewest
	if request.After > d.through {
		a.Reset, a.Confirmed, a.BrokerNewest = true, d.through, max(d.newest(), d.through)
		return a
	}
	last, carried := request.After, map[int64]bool{}
	for _, use := range request.Uses {
		d.rows[use.Number], carried[use.Number], last = use, true, use.Number
	}
	a.BrokerNewest = max(d.newest(), request.BrokerNewest)
	for _, number := range slices.Sorted(maps.Keys(d.rows)) {
		if number > request.After && !carried[number] && (number <= last || number > request.BrokerNewest && last == request.BrokerNewest) {
			a.BrokerUses = append(a.BrokerUses, d.rows[number])
		}
	}
	if len(a.BrokerUses) > d.rowsEach {
		a.BrokerUses = a.BrokerUses[:d.rowsEach]
		a.Reset, a.Confirmed = true, request.After
		return a
	}
	d.through = max(d.through, last)
	a.Confirmed, a.BrokerComplete = last, last == request.BrokerNewest
	return a
}

var useTables = []string{"oauth_historical_principals", "oauth_token_facts", "oauth_token_facts_delivery", "oauth_dispatch_own_uses", "oauth_confirmed_uses", "oauth_pending_seals", "oauth_restore_closures", "oauth_use_restores", "oauth_use_restore_steps", "oauth_unnumbered_uses"}

func backedUp(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	copies := map[string]string{}
	err := pgx.BeginTxFunc(t.Context(), pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		for _, table := range useTables {
			var rows string
			if err := tx.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(x)),'[]')::text from `+table+` x`).Scan(&rows); err != nil {
				return err
			}
			copies[table] = rows
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return copies
}

func restoredFrom(t *testing.T, copies map[string]string) (*oauthstore.Store, *pgxpool.Pool) {
	t.Helper()
	s, pool := newStore(t)
	if _, err := pool.Exec(t.Context(), `delete from oauth_token_facts_delivery`); err != nil {
		t.Fatal(err)
	}
	for _, table := range useTables {
		if _, err := pool.Exec(t.Context(), `insert into `+table+` overriding system value select * from jsonb_populate_recordset(null::`+table+`,$1::text::jsonb)`, copies[table]); err != nil {
			t.Fatalf("restore %s: %v", table, err)
		}
	}
	for table, column := range map[string]string{"oauth_historical_principals": "number", "oauth_unnumbered_uses": "place"} {
		if _, err := pool.Exec(t.Context(), `select setval(pg_get_serial_sequence('`+table+`','`+column+`'),coalesce(max(`+column+`),0)+1,false) from `+table); err != nil {
			t.Fatal(err)
		}
	}
	return s, pool
}

type useHistory struct {
	t        *testing.T
	r        *rand.Rand
	s        *oauthstore.Store
	pool     *pgxpool.Pool
	dispatch *standInDispatch
	backup   map[string]string
	saved    *standInDispatch
	next     int64
	restores int
	last     string
	steps    []string
}

func newUseHistory(t *testing.T, seed uint64, rowsEach, ownEach int) *useHistory {
	t.Helper()
	s, pool := newStore(t)
	return &useHistory{t: t, r: rand.New(rand.NewPCG(seed, 7)), s: s, pool: pool, next: 10,
		dispatch: &standInDispatch{rows: map[int64]oauthwire.NumberedUse{}, own: map[int64]oauthwire.OwnSessionUse{}, asked: map[int64]bool{}, rowsEach: rowsEach, ownEach: ownEach}}
}

func (h *useHistory) step(format string, args ...any) {
	h.steps = append(h.steps, fmt.Sprintf(format, args...))
}

func (h *useHistory) try(what string, err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatalf("%s: %v", what, err)
	}
}

func oneOf[T any](r *rand.Rand, choices ...T) T { return choices[r.IntN(len(choices))] }

func (h *useHistory) session() string { return oneOf(h.r, "s-0", "s-1", "s-2", "s-3") }

func (h *useHistory) randomUse() oauthwire.NumberedUse {
	use := numberedUse(h.session(), factsIssued.Add(time.Duration(h.r.IntN(5))*time.Second))
	use.Principal = oneOf(h.r, new("account:a"), new("account:b"))
	use.Person = oneOf(h.r, new("ada@example.com"), new("ada@example.com"), new("bob@example.com"), new(""), nil)
	use.Service = oneOf(h.r, new(""), new("job"), nil)
	use.Projects = oneOf(h.r, &[]string{"ACME"}, &[]string{"BETA"}, &[]string{"ACME", "BETA"}, &[]string{}, nil)
	return use
}

func (h *useHistory) issues() {
	use := h.randomUse()
	number, err := h.s.RecordUse(h.t.Context(), use)
	h.try("record a use", err)
	outcome := "not asked for"
	if h.r.IntN(5) != 0 {
		err := guardUse(h.t, h.s, number, use.Session)
		if outcome = "issued"; errors.Is(err, oauthstore.ErrUseUnconfirmed) {
			outcome, err = "refused", nil
		}
		h.try("guard a use", err)
	}
	h.step("use %d %s %s", number, useText(use), outcome)
}

func useText(row any) string {
	raw, _ := json.Marshal(row)
	return string(raw)
}

func (h *useHistory) storesToken() {
	use := h.randomUse()
	extra := map[string]any{"session": use.Session, "person": use.Person, "service": use.Service, "project_scope": use.ProjectScope}
	if use.Projects != nil {
		extra["projects"] = strings.Join(*use.Projects, " ")
	}
	request, err := json.Marshal(map[string]any{"requestedAt": use.FirstTokenAt, "session": map[string]any{"username": use.Principal, "extra": extra}})
	h.try("write a token's request", err)
	h.next++
	signature := fmt.Sprintf("token-%d", h.next)
	storeToken(h.t, h.pool, accessTokens, signature, string(request))
	deleted := h.r.IntN(2) == 0
	if deleted {
		_, err := h.pool.Exec(h.t.Context(), `delete from oauth_access_tokens where signature=$1`, signature)
		h.try("delete a token", err)
	}
	h.step("token %s deleted=%t", request, deleted)
}

func digestOf(session string) string {
	sum := sha256.Sum256([]byte(session))
	return hex.EncodeToString(sum[:])
}

func (h *useHistory) dispatchRecords() {
	h.next += int64(1 + h.r.IntN(3))
	own := oauthwire.OwnSessionUse{Number: h.next, Kind: oneOf(h.r, oauthwire.OwnUseRecord, oauthwire.OwnUseRecord, oauthwire.OwnTranscriptSources, oauthwire.OwnRestoreClosed), Session: h.session(), TranscriptSources: json.RawMessage("null")}
	switch own.Kind {
	case oauthwire.OwnUseRecord:
		own.Person = oneOf(h.r, new("eve@example.com"), new("ada@example.com"), new(""), nil)
		own.Projects = oneOf(h.r, &[]string{"GAMMA"}, &[]string{"ACME", "GAMMA"}, &[]string{}, nil)
		own.Unresolved = h.r.IntN(2) == 0
	case oauthwire.OwnTranscriptSources:
		own.TranscriptSources = json.RawMessage(oneOf(h.r, `{"kind":"none"}`, `{"kind":"incomplete"}`, `{"kind":"sessions","sessions":["s-0"]}`))
		own.Registration, own.RegisteredAt = oneOf(h.r, new("registration"), nil), oneOf(h.r, new(int64(1798531200000)), nil)
	case oauthwire.OwnRestoreClosed:
		own.Projects = oneOf(h.r, &[]string{}, &[]string{"ACME"}, &[]string{"DELTA"})
		if h.r.IntN(2) == 0 {
			own.SessionSHA256, own.Session = new(digestOf(own.Session)), ""
		}
	}
	h.dispatch.own[own.Number] = own
	h.step("own %s", useText(own))
}

func (h *useHistory) operatorCloses() {
	state, err := h.s.ReadSessionUseRestoreState(h.t.Context(), "")
	h.try("read the census", err)
	known := map[string]bool{}
	for _, session := range state.Sessions {
		known[session] = true
	}
	var sealed []string
	for _, row := range h.dispatch.rows {
		if row.Session != "" {
			known[row.Session] = true
		}
		if row.Kind == oauthwire.SealedRecord {
			sealed = append(sealed, row.Session)
		}
	}
	name := fmt.Sprintf("restore-%d", h.restores)
	input := oauthwire.SessionUseRestore{Restore: name, ID: name, Sessions: slices.Sorted(maps.Keys(known)), Projects: oneOf(h.r, []string{}, []string{"ACME"}, []string{"BETA", "GAMMA"}),
		RulesWereOff: h.r.IntN(4) == 0, All: h.r.IntN(4) == 0, RowRulesSince: "since", BrokerNewest: h.dispatch.newest()}
	closed, err := h.s.PrepareSessionUseRestore(h.t.Context(), input, sealed)
	h.try("the operator's step", err)
	h.step("operator %s sealed=%q closed=%q", useText(input), sealed, closed)
}

func (h *useHistory) exchanges() oauthwire.UseConfirmation {
	numberUses(h.t, h.s)
	batch, err := h.s.UseBatch(h.t.Context())
	h.try("read the next message", err)
	raw, err := json.Marshal(batch.Request)
	h.try("write the message", err)
	request, err := oauthwire.DecodeNumberedUses(raw)
	h.try("Dispatch reads the message "+string(raw), err)
	raw, err = json.Marshal(h.dispatch.answer(request))
	h.try("write the answer", err)
	if len(raw) > oauthwire.MaxUseAnswerBytes {
		h.t.Fatalf("an answer has %d bytes, and the broker reads %d", len(raw), oauthwire.MaxUseAnswerBytes)
	}
	answer, err := oauthwire.DecodeUseConfirmation(raw)
	h.try("the broker reads the answer "+string(raw), err)
	h.try("the broker stores the answer "+string(raw), h.s.ConfirmUses(h.t.Context(), batch, answer))
	h.step("message after=%d uses=%d newest=%d pending=%t; answer %s", request.After, len(request.Uses), request.BrokerNewest, batch.ReplayPending, raw)
	settled := answer.BrokerComplete && answer.OwnComplete && answer.SealsComplete && len(answer.MissingOwn) == 0
	if exchange := useText(request) + string(raw); exchange == h.last && !settled {
		h.t.Fatalf("a message and its answer repeat unchanged while something is missing: %s", exchange)
	} else {
		h.last = exchange
	}
	return answer
}

func (h *useHistory) run() {
	for range useHistorySteps {
		switch k := h.r.IntN(32); {
		case k < 9:
			h.issues()
		case k < 11:
			h.storesToken()
		case k < 17:
			h.exchanges()
		case k < 22:
			h.dispatchRecords()
		case k == 22:
			use := oauthwire.NumberedUse{Kind: oauthwire.BeforeRecords, Session: h.session(), Principals: oneOf(h.r, []string{}, []string{"account:old"}, []string{"account:old", "account:older"})}
			number, err := h.s.RecordUse(h.t.Context(), use)
			h.try("record a session of before the records", err)
			h.step("before the records %d %s", number, useText(use))
		case k == 23:
			h.dispatch.seals = append(h.dispatch.seals, h.session(), h.session())
			h.step("Dispatch asks for the seals of %q", h.dispatch.seals)
		case k == 24:
			h.dispatch.on, h.dispatch.unsure = h.r.IntN(2) == 0, h.r.IntN(3) == 0
			h.step("rules on=%t unsure=%t", h.dispatch.on, h.dispatch.unsure)
		case k < 27:
			h.backup = backedUp(h.t, h.pool)
			h.step("the broker's backup")
		case k == 27:
			h.saved = h.dispatch.copied()
			h.step("Dispatch's backup")
		case k < 31 && h.backup != nil:
			h.s, h.pool = restoredFrom(h.t, h.backup)
			h.restores, h.last = h.restores+1, ""
			h.step("the broker's database is restored")
			if h.r.IntN(2) == 0 {
				h.operatorCloses()
			}
		case k == 31 && h.saved != nil:
			h.restores, h.last = h.restores+1, ""
			h.dispatch = h.saved.restoredBefore(h.next, h.restores)
			h.step("Dispatch's database is restored")
		}
	}
}

func (h *useHistory) settles() {
	h.t.Helper()
	for range useHistoryEnough {
		answer := h.exchanges()
		next, err := h.s.UseBatch(h.t.Context())
		h.try("read the next message", err)
		if answer.BrokerComplete && answer.OwnComplete && answer.SealsComplete && !next.ReplayPending && !next.Unsealed && len(answer.MissingOwn) == 0 && len(next.Request.Uses) == 0 && len(next.Request.HeldOwn) == 0 {
			return
		}
	}
	h.t.Fatalf("the exchange has no end after %d messages", useHistoryEnough)
}

func (h *useHistory) held() map[int64]oauthwire.NumberedUse {
	h.t.Helper()
	rows, err := h.pool.Query(h.t.Context(), `select payload from oauth_token_facts order by number`)
	h.try("read the record", err)
	uses, err := pgx.CollectRows(rows, pgx.RowTo[oauthwire.NumberedUse])
	h.try("read the record", err)
	held := map[int64]oauthwire.NumberedUse{}
	for _, use := range uses {
		held[use.Number] = use
	}
	return held
}

func (h *useHistory) checksRows() {
	held, wrapped, sealed := h.held(), map[int64]int{}, map[string]bool{}
	for number, use := range held {
		if other, known := h.dispatch.rows[number]; !known || !jsonEqual([]byte(useText(use)), []byte(useText(other))) {
			h.t.Errorf("the broker's row %d is %s, and Dispatch holds it %t as %s", number, useText(use), known, useText(other))
		}
		if use.Own != nil {
			wrapped[use.Own.Number]++
		}
		sealed[use.Session] = sealed[use.Session] || use.Kind == oauthwire.SealedRecord
	}
	for number, use := range h.dispatch.rows {
		if _, known := held[number]; !known {
			h.t.Errorf("Dispatch holds %s, and the broker does not", useText(use))
		}
		if use.Session != "" && (use.Kind == oauthwire.UseRecord || use.Kind == oauthwire.DispatchOwnRecord || use.Kind == oauthwire.RestoreClosedRecord) && !sealed[use.Session] {
			h.t.Errorf("the session of %s has no seal", useText(use))
		}
	}
	for _, session := range h.dispatch.seals {
		if !sealed[session] {
			h.t.Errorf("the session %s, for which Dispatch asked, has no seal", session)
		}
	}
	for number := range h.dispatch.own {
		if wrapped[number] != 1 {
			h.t.Errorf("Dispatch's own row %d stands %d times in the broker's record", number, wrapped[number])
		}
	}
}

func (h *useHistory) checksClosures() {
	want := map[string][]string{}
	closes := func(digest string, projects []string) {
		all := slices.Concat(want[digest], projects)
		slices.Sort(all)
		want[digest] = slices.Compact(all)
	}
	for _, own := range h.dispatch.own {
		if own.Kind == oauthwire.OwnRestoreClosed {
			digest := digestOf(own.Session)
			if own.SessionSHA256 != nil {
				digest = *own.SessionSHA256
			}
			closes(digest, *own.Projects)
		}
	}
	for _, use := range h.dispatch.rows {
		if use.Kind == oauthwire.RestoreClosedRecord {
			closes(digestOf(use.Session), *use.Projects)
		}
	}
	got := map[string][]string{}
	rows, err := h.pool.Query(h.t.Context(), `select encode(session_sha256,'hex'),array(select p from unnest(projects) p order by p collate "C") from oauth_restore_closures`)
	h.try("read the closures", err)
	for rows.Next() {
		var digest string
		var projects []string
		h.try("read a closure", rows.Scan(&digest, &projects))
		got[digest] = projects
	}
	h.try("read the closures", rows.Err())
	if !maps.EqualFunc(got, want, slices.Equal[[]string]) {
		h.t.Errorf("the broker keeps the closures %q, and the rows that Dispatch holds close %q", got, want)
	}
}

func (h *useHistory) knownByDispatchsRows(use oauthwire.NumberedUse) bool {
	identified, projects := false, map[string]bool{}
	for _, row := range h.dispatch.rows {
		person, service, named := row.Person, row.Service, row.Projects
		switch {
		case row.Session != use.Session:
			continue
		case row.Kind == oauthwire.UseRecord:
		case row.Kind == oauthwire.DispatchOwnRecord && row.Own.Kind == oauthwire.OwnUseRecord && !row.Own.Unresolved:
			person, service, named = row.Own.Person, nil, row.Own.Projects
		default:
			continue
		}
		if person != nil && *person == *use.Person && (*person != "" || service != nil && *service == *use.Service) {
			identified = true
		}
		if named != nil {
			for _, project := range *named {
				projects[project] = true
			}
		}
	}
	return identified && !slices.ContainsFunc(*use.Projects, func(project string) bool { return !projects[project] })
}

func (h *useHistory) checksWhatIsKnown() {
	for i, person := range []string{"ada@example.com", "bob@example.com", "eve@example.com", ""} {
		for _, session := range []string{"s-0", "s-1", "s-2", "s-3"} {
			use := numberedUse(session, factsIssued)
			use.Principal, use.Person, use.Service = new("account:asks"), &person, new("job")
			use.Projects = oneOf(h.r, &[]string{}, &[]string{"ACME"}, &[]string{"BETA"}, &[]string{"GAMMA"}, &[]string{"ACME", "GAMMA"})
			number, err := h.s.RecordUse(h.t.Context(), use)
			h.try("record a new use", err)
			a, err := h.s.ReadUseAdmission(h.t.Context(), session, number)
			h.try("ask for a new use", err)
			if want := h.knownByDispatchsRows(use); a.Known != want {
				h.t.Errorf("use %d %s is known %t to the broker, and by the rows that Dispatch holds it is %t", i, useText(use), a.Known, want)
			}
		}
	}
}

func TestBothSidesHoldTheSameRecordAfterAnyHistory(t *testing.T) {
	t.Parallel()
	for seed := range useHistories {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			h := newUseHistory(t, uint64(seed), 4, 3)
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("the steps of seed %d:\n%s", seed, strings.Join(h.steps, "\n"))
				}
			})
			h.run()
			h.settles()
			h.checksRows()
			h.checksClosures()
			h.checksWhatIsKnown()
		})
	}
}
