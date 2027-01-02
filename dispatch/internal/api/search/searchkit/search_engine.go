package searchkit

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/contracts"
)

const searchFlagWordsText = `regexp_replace($1, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g')`

const searchColonWordsText = `regexp_replace(` + searchFlagWordsText + `, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g')`

const searchWebsearchText = `regexp_replace(` + searchColonWordsText + `, '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')`

const searchEngineReadingSQL = `select case when not q.operators then regexp_replace(` + searchColonWordsText + `, '(?<=^[^"]*(?:"[^"]*"[^"]*)*):', ' ', 'g')
            when querytree(q.full)::text = 'T' then ''
            else coalesce((select string_agg(w.token, ' ' order by w.at)
                             from (select distinct on (lower(d.token)) d.token, d.at
                                     from ts_debug('english', $1) with ordinality
                                          as d(alias, description, token, dictionaries, dictionary, lexemes, at)
                                    where cardinality(d.lexemes) > 0
                                      and querytree(q.full)::tsquery @> plainto_tsquery('english', d.token)
                                    order by lower(d.token), d.at) w), '') end,
       case when q.operators then q.full::text else '' end,
       q.operators and q.full::text ~ '<(-|[0-9]+)>',
       q.operators and position(' | ' in q.full::text) > 0,
       q.operators and position('!' in regexp_replace(q.full::text, '''(?:[^'']|'''')*''', '', 'g')) > 0,
       numnode(q.full)
  from (select w.full, w.full <> coalesce(
                 (select string_agg('(' || p.alone::text || ')', ' & ' order by t.at)
                    from regexp_matches(w.text, '"[^"]*"|[^ \t\n\r\f\v()!&|<":]+', 'g') with ordinality as t(word, at)
                    cross join lateral (select phraseto_tsquery('english', t.word[1]) as alone) p
                   where numnode(p.alone) > 0)::tsquery, ''::tsquery)
                 or position('"' in $1) > 0 as operators
          from (select websearch_to_tsquery('english', r.text) as full, r.text
                  from (select ` + searchWebsearchText + ` as text) r) w) q`

type searchEngine struct {
	ranked, conditions  string
	phrase, or, exclude bool
	nodes               int
	keysAlone           bool
	leftOut             int
	untitled            bool
}

func (e searchEngine) parts() SearchQueryParts {
	return SearchQueryParts{Words: e.conditions == "" || e.ranked != "", Conditions: e.conditions != ""}
}

func (e searchEngine) broadened() (broadened searchEngine, ok bool) {
	if e.conditions == "" || e.ranked == "" {
		return e, false
	}
	e.conditions = ""
	return e, true
}

type searchQuerier interface {
	QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row
}

func ReadSearchEngine(ctx context.Context, querier searchQuerier, q string) (searchEngine, error) {
	var engine searchEngine
	if err := querier.QueryRow(ctx, searchEngineReadingSQL, q).Scan(&engine.ranked, &engine.conditions, &engine.phrase, &engine.or, &engine.exclude, &engine.nodes); err != nil {
		return searchEngine{}, fmt.Errorf("read the search's query: %w", err)
	}
	return engine.withinRankedWords(ctx, querier, q)
}

var searchEngineAndKeysReadingSQL = `select e.*, ` + searchEveryKeyReadable("$2", "$3") + `
  from (` + searchEngineReadingSQL + `) e`

func (s *Server) ReadSearchEngineOf(ctx context.Context, querier searchQuerier, parameters SearchParameters) (searchEngine, error) {
	if !s.searchMayRerank(parameters) {
		return ReadSearchEngine(ctx, querier, parameters.Text)
	}
	projects := searchKeyProjectsAlone(parameters.Text)
	if len(projects) == 0 {
		return ReadSearchEngine(ctx, querier, parameters.Text)
	}
	defer core.AuthTimeOf(ctx).Span()()
	var engine searchEngine
	if err := querier.QueryRow(ctx, searchEngineAndKeysReadingSQL, parameters.Text, projects, access.VisibilityArgument(parameters.Viewer)).
		Scan(&engine.ranked, &engine.conditions, &engine.phrase, &engine.or, &engine.exclude, &engine.nodes, &engine.keysAlone); err != nil {
		return searchEngine{}, fmt.Errorf("read the search's query: %w", err)
	}
	return engine.withinRankedWords(ctx, querier, parameters.Text)
}

func (e searchEngine) Operators() []string {
	operators := []string{}
	if e.phrase {
		operators = append(operators, contracts.SearchOperatorPhrase)
	}
	if e.or {
		operators = append(operators, contracts.SearchOperatorOr)
	}
	if e.exclude {
		operators = append(operators, contracts.SearchOperatorExclude)
	}
	return operators
}

func searchBM25AnyWord(text string) string {
	return `replace(plainto_tsquery('english', ` + text + `)::text, ' & ', ' | ')::tsquery`
}

func (e searchEngine) nameWords(q string) (name, documentName string) {
	if e.untitled {
		return "", ""
	}
	document := e.ranked
	if strings.Contains(q, `"`) && !e.or && !e.exclude {
		document = q
	}
	return store.SearchNameWords(e.ranked), store.SearchDocumentNameWords(document)
}

func searchBroadenedSnippetQuery(ranked string) string {
	words := strings.Fields(ranked)
	for index, word := range words {
		words[index] = `"` + word + `"`
	}
	return strings.Join(words, " OR ")
}
