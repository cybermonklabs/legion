package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type reader struct {
	name    string
	sees    []string
	open    bool
	all     bool
	private bool
}

func (r reader) visibility() []byte {
	person := measurePerson
	encoded, _ := json.Marshal(struct {
		Person  *string   `json:"person"`
		Session *string   `json:"session"`
		SignIn  bool      `json:"own_sign_in"`
		Open    bool      `json:"open"`
		All     bool      `json:"all"`
		Sees    []string  `json:"sees"`
		Private bool      `json:"private"`
		Lists   []string  `json:"lists"`
		Issued  *string   `json:"issued"`
		Login   *[]string `json:"login"`
	}{Person: &person, Open: r.open, All: r.all, Sees: nonNil(r.sees), Private: r.private, Lists: []string{}})
	return encoded
}

func (r reader) openSetting() string {
	if r.open {
		return "true"
	}
	return "false"
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

type searchRun struct {
	mode   string
	rls    bool
	reader reader
	search int
	words  string
	run    int
	limit  int
	scan   []string
	c      config
}

type outcome struct {
	Kind          string             `json:"kind"`
	Mode          string             `json:"mode"`
	Reader        string             `json:"reader"`
	Search        int                `json:"search"`
	Run           int                `json:"run"`
	First         bool               `json:"first"`
	Path          string             `json:"path"`
	Ms            map[string]float64 `json:"ms"`
	Picked        int                `json:"picked"`
	Screened      int                `json:"screened"`
	Dropped       int                `json:"dropped"`
	PickRounds    int                `json:"pick_rounds"`
	RankedKeys    int                `json:"ranked_keys"`
	PageRows      int                `json:"page_rows"`
	Hits          int                `json:"hits"`
	CountRows     int                `json:"count_rows"`
	CountDropped  int                `json:"count_dropped"`
	CountRounds   int                `json:"count_rounds"`
	Total         int64              `json:"total"`
	TotalCapped   bool               `json:"total_capped"`
	ScreenRoundsX bool               `json:"screen_rounds_capped,omitempty"`
	Error         string             `json:"error,omitempty"`
}

type dropped struct {
	kinds, ids []string
}

func (d dropped) after(arguments []any, more ...any) []any {
	return slices.Concat(arguments, []any{d.kinds, d.ids}, more)
}

func (d *dropped) add(gone dropped) {
	d.kinds, d.ids = append(d.kinds, gone.kinds...), append(d.ids, gone.ids...)
}

type picked struct {
	lists, kinds, ids []string
	written           []time.Time
}

func since(started time.Time) float64 {
	return float64(time.Since(started).Microseconds()) / 1000
}

func nameWords(text string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		switch r {
		case '-', '_', '.', '/':
			return true
		}
		return unicode.IsSpace(r)
	}), " ")
}

func firstTerm(words string) string {
	fields := strings.Fields(strings.ToLower(words))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func (s searchRun) asOwner(ctx context.Context, tx pgx.Tx) error {
	if !s.rls {
		return nil
	}
	_, err := tx.Exec(ctx, "set local role none")
	return err
}

func (s searchRun) asCaller(ctx context.Context, tx pgx.Tx) error {
	if !s.rls {
		return nil
	}
	_, err := tx.Exec(ctx, "set local role "+requestRole)
	return err
}

func (s searchRun) measure(ctx context.Context, tx pgx.Tx) (result outcome) {
	result = outcome{Kind: "run", Mode: s.mode, Reader: s.reader.name, Search: s.search, Run: s.run, First: s.run == 1, Ms: map[string]float64{}}
	started := time.Now()
	defer func() { result.Ms["total"] = since(started) }()
	fail := func(step string, err error) outcome {
		result.Error = stepError(step, err).Error()
		return result
	}
	for _, setting := range append(slices.Clip(s.scan), readPlanSettings) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return fail("read settings", err)
		}
	}
	if _, err := tx.Exec(ctx, viewerSettingsSQL, strings.Join(s.reader.sees, ","), measurePerson, "", "", s.reader.openSetting()); err != nil {
		return fail("viewer settings", err)
	}
	visibility := s.reader.visibility()
	if err := s.asOwner(ctx, tx); err != nil {
		return fail("owner role", err)
	}
	at := time.Now()
	var ranked, conditions pgtype.Text
	var phrase, either, exclude, nodes any
	if err := tx.QueryRow(ctx, engineSQL, s.words).Scan(&ranked, &conditions, &phrase, &either, &exclude, &nodes); err != nil {
		return fail("engine", err)
	}
	result.Ms["engine"] = since(at)
	if ranked.String == "" {
		return fail("engine", errNoWords)
	}
	pick, without, path := pickNarrowSQL, pickNarrowWithout, "narrow"
	if s.reader.open && conditions.String == "" {
		pick, without, path = pickWideSQL, pickWideWithout, "wide"
	}
	result.Path = path
	names := nameWords(ranked.String)
	arguments := []any{pgx.QueryExecModeExec, ranked.String, "", conditions.String, "", "", (*time.Time)(nil), nil, string(visibility), names, names}
	at = time.Now()
	read, err := pickRows(ctx, tx, pick, arguments)
	if err != nil {
		return fail("pick", err)
	}
	result.Ms["pick"] = since(at)
	result.Picked, result.PickRounds = len(read.ids), 1
	var gone dropped
	for round := 1; ; round++ {
		if err := s.asCaller(ctx, tx); err != nil {
			return fail("caller role", err)
		}
		at = time.Now()
		seen, err := screen(ctx, tx, read.kinds, read.ids)
		if err != nil {
			return fail("screen", err)
		}
		result.Ms["screen"] += since(at)
		result.Screened += len(read.ids)
		kept, lost := keep(read, seen)
		if len(lost.ids) == 0 {
			read = kept
			break
		}
		result.Dropped += len(lost.ids)
		if round >= maxScreenRounds {
			result.ScreenRoundsX = true
			read = kept
			break
		}
		gone.add(lost)
		if err := s.asOwner(ctx, tx); err != nil {
			return fail("owner role", err)
		}
		at = time.Now()
		read, err = pickRows(ctx, tx, without, gone.after(arguments))
		if err != nil {
			return fail("pick again", err)
		}
		result.Ms["pick"] += since(at)
		result.PickRounds++
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("%s; set local statement_timeout = %d", readPlanReset, s.c.statementTimeout.Milliseconds())); err != nil {
		return fail("read settings back", err)
	}
	lists, kinds, ids, written := read.lists, read.kinds, read.ids, read.written
	if lists == nil {
		lists, kinds, ids, written = []string{}, []string{}, []string{}, []time.Time{}
	}
	page := []any{s.words, "", s.limit, firstTerm(s.words), headlineOptions, 0, searchKindDepth, searchFusionK,
		[]string{}, "", "", (*time.Time)(nil), nil, visibility, false, (*time.Time)(nil),
		ranked.String, conditions.String, lists, kinds, ids, written, false, int64(0)}
	if err := s.asOwner(ctx, tx); err != nil {
		return fail("owner role", err)
	}
	at = time.Now()
	var keys json.RawMessage
	if err := tx.QueryRow(ctx, rankSQL, page...).Scan(&keys); err != nil {
		return fail("rank", err)
	}
	result.Ms["rank"] = since(at)
	var entries []json.RawMessage
	if len(keys) > 0 {
		if err := json.Unmarshal(keys, &entries); err != nil {
			return fail("rank keys", errKeysShape)
		}
	}
	result.RankedKeys = len(entries)
	if err := s.asCaller(ctx, tx); err != nil {
		return fail("caller role", err)
	}
	at = time.Now()
	rows, hits, err := keyedPage(ctx, tx, []any{s.words, keys, s.limit, firstTerm(s.words), headlineOptions, 0, nil, visibility, false, (*time.Time)(nil), int64(0)})
	if err != nil {
		return fail("page", err)
	}
	result.Ms["page"] = since(at)
	result.PageRows, result.Hits = rows, hits
	counted := dropped{kinds: []string{}, ids: []string{}}
	var visible int64
	for round := 1; ; round++ {
		want := searchTotalCap + 1 - visible
		if err := s.asOwner(ctx, tx); err != nil {
			return fail("owner role", err)
		}
		at = time.Now()
		found, err := pickRows(ctx, tx, countKeysSQL, counted.after([]any{ranked.String, "", conditions.String, "", "", (*time.Time)(nil), nil, visibility}, want))
		if err != nil {
			return fail("count keys", err)
		}
		result.Ms["count_keys"] += since(at)
		if err := s.asCaller(ctx, tx); err != nil {
			return fail("caller role", err)
		}
		at = time.Now()
		seen, err := screen(ctx, tx, found.kinds, found.ids)
		if err != nil {
			return fail("count screen", err)
		}
		result.Ms["count_screen"] += since(at)
		result.CountRounds = round
		result.CountRows += len(found.ids)
		for _, visibleKey := range seen {
			if visibleKey {
				visible++
			} else {
				result.CountDropped++
			}
		}
		if visible > searchTotalCap || int64(len(found.ids)) < want || round >= maxCountRounds {
			break
		}
		counted.add(dropped{kinds: found.kinds, ids: found.ids})
	}
	result.Total, result.TotalCapped = min(visible, searchTotalCap), visible > searchTotalCap
	return result
}

var (
	errNoWords   = errors.New("the search has no ranked words")
	errKeysShape = errors.New("the ranked keys are not a list")
)

func pickRows(ctx context.Context, tx pgx.Tx, statement string, arguments []any) (picked, error) {
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		return picked{}, err
	}
	defer rows.Close()
	var read picked
	fields := len(rows.FieldDescriptions())
	for rows.Next() {
		var list, kind, id string
		var written time.Time
		switch fields {
		case 2:
			err = rows.Scan(&kind, &id)
		default:
			err = rows.Scan(&list, &kind, &id, &written)
		}
		if err != nil {
			return picked{}, err
		}
		read.lists, read.kinds, read.ids = append(read.lists, list), append(read.kinds, kind), append(read.ids, id)
		read.written = append(read.written, written)
	}
	return read, rows.Err()
}

func screen(ctx context.Context, tx pgx.Tx, kinds, ids []string) ([]bool, error) {
	seen := make([]bool, len(ids))
	if len(ids) == 0 {
		return seen, nil
	}
	rows, err := tx.Query(ctx, screenSQL, kinds, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var at int64
		if err := rows.Scan(&at); err != nil {
			return nil, err
		}
		if at >= 1 && int(at) <= len(seen) {
			seen[at-1] = true
		}
	}
	return seen, rows.Err()
}

func keep(read picked, seen []bool) (picked, dropped) {
	var kept picked
	var lost dropped
	for at := range read.ids {
		if seen[at] {
			kept.lists, kept.kinds, kept.ids = append(kept.lists, read.lists[at]), append(kept.kinds, read.kinds[at]), append(kept.ids, read.ids[at])
			kept.written = append(kept.written, read.written[at])
			continue
		}
		lost.kinds, lost.ids = append(lost.kinds, read.kinds[at]), append(lost.ids, read.ids[at])
	}
	return kept, lost
}

func keyedPage(ctx context.Context, tx pgx.Tx, arguments []any) (rows, hits int, err error) {
	batch := &pgx.Batch{}
	batch.Queue(savePlanCacheMode)
	batch.Queue(localSetting, "plan_cache_mode", "force_generic_plan")
	batch.Queue(keyedPageSQL, arguments...)
	batch.Queue(restorePlanCache)
	results := tx.SendBatch(ctx, batch)
	for range 2 {
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return 0, 0, err
		}
	}
	page, err := results.Query()
	if err != nil {
		_ = results.Close()
		return 0, 0, err
	}
	kind := -1
	for at, field := range page.FieldDescriptions() {
		if field.Name == "kind" {
			kind = at
		}
	}
	for page.Next() {
		values, err := page.Values()
		if err != nil {
			page.Close()
			_ = results.Close()
			return 0, 0, err
		}
		rows++
		if kind >= 0 && values[kind] != nil {
			hits++
		}
	}
	page.Close()
	if err := page.Err(); err != nil {
		_ = results.Close()
		return 0, 0, err
	}
	return rows, hits, results.Close()
}
