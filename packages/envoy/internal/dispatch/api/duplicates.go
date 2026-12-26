package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const duplicateTitleWordsSQL = `  cross join lateral (
    select array_agg(p.token order by p.at) as tokens,
           array_agg(coalesce((
             select ts_lexize(m.mapdict::regdictionary, p.token)
               from pg_ts_config_map m
              where m.mapcfg = 'english'::regconfig and m.maptokentype = p.tokid
              order by ts_lexize(m.mapdict::regdictionary, p.token) is null, m.mapseqno
              limit 1) && c.shared_lex, false) order by p.at) as marked
      from ts_parse('default', search_text(c.title)) with ordinality as p(tokid, token, at)
  ) words`

func duplicateCandidatesSQL(candidates string) string {
	return `select c.key, c.title, c.status, c.shared, c.score, c.refused, c.named, words.tokens, words.marked
  from (` + candidates + `
 limit ` + strconv.Itoa(duplicateCandidateLimit) + `) c
` + duplicateTitleWordsSQL + `
 order by c.score desc, c.updated_at desc`
}

const duplicateCandidateLimit = 5

const (
	duplicateRefuseScore = 0.80
	duplicateNudgeScore  = 0.60
	duplicateMinTerms    = 3
)

var duplicateIssueKeyLexeme = regexp.MustCompile(`^` + strings.ToLower(text.IssueKeyShape) + `$`)

const duplicateTitleKeyPattern = `\m` + text.IssueKeyShape + `\M`

func duplicateNamesAnotherIssue(newTitle string) string {
	return `exists (select 1 from regexp_matches(` + newTitle + `, '` + duplicateTitleKeyPattern + `', 'g'))
     and exists (select 1 from regexp_matches(i.title, '` + duplicateTitleKeyPattern + `', 'g'))
     and not exists (
       select 1
         from regexp_matches(` + newTitle + `, '` + duplicateTitleKeyPattern + `', 'g') named(key)
        where named.key[1] = i.key
           or exists (
                select 1
                  from regexp_matches(i.title, '` + duplicateTitleKeyPattern + `', 'g') candidate(key)
                 where candidate.key = named.key))`
}

const readRollbackBound = 2 * time.Second

const duplicateKeyLexemesQuery = `select array(select l.lexeme from unnest(to_tsvector('english', search_text($1 || '-0'))) l)`

func duplicateKeyLexemes(ctx context.Context, q queryer, project string) (map[string]bool, error) {
	var lexemes []string
	if err := q.QueryRow(ctx, duplicateKeyLexemesQuery, project).Scan(&lexemes); err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(lexemes))
	for _, lexeme := range lexemes {
		set[lexeme] = true
	}
	return set, nil
}

var duplicateScoreQuery = `
with term_weights as (
  select quote_literal(w.lexeme)::tsquery as tq, w.lexeme, w.idf
    from unnest($2::text[], $3::numeric[]) w(lexeme, idf)
),
picked as (select coalesce(sum(idf), 0) as weight from term_weights),
hits as (
  select i.key, w.lexeme, w.idf
    from term_weights w
    join issues i on i.search @@ w.tq
   where i.project_key = $1 and i.status <> 'done' and i.key <> all($4::text[])
  union
  select i.key, w.lexeme, w.idf
    from term_weights w
    join document_search d on d.search @@ w.tq
    join artifacts a on a.id = d.artifact_id and a.kind = 'doc' and a.is_primary
    join issues i on i.key = a.issue_key
   where i.project_key = $1 and i.status <> 'done' and i.key <> all($4::text[])
),
scored as (
  select h.key, sum(h.idf) as weight, count(*)::int as shared, array_agg(h.lexeme) as shared_lex
    from hits h
   group by h.key
)
` + duplicateCandidatesSQL(`select s.key, i.title, i.status, s.shared, (s.weight / p.weight)::float8 as score,
         s.weight >= `+nearCopyDecimal(duplicateRefuseScore)+` * p.weight as refused,
         s.weight >= `+nearCopyDecimal(duplicateNudgeScore)+` * p.weight as named,
         s.shared_lex, i.updated_at
    from scored s cross join picked p join issues i on i.key = s.key
   where p.weight > 0 and s.weight >= $5::numeric * p.weight
     and not (`+duplicateNamesAnotherIssue("$6")+`)
   order by s.weight desc, i.updated_at desc`) + `
`

var duplicateEqualLexemesQuery = `
with new_text as (
  select title_lexemes($2) as title_lex,
         tsvector_to_array(search_vector('', search_document_text($3))) as spec_lex
)
` + duplicateCandidatesSQL(`select i.key, i.title, i.status, cardinality(n.title_lex)::int as shared, 1::float8 as score,
         true as refused, true as named, n.title_lex as shared_lex, i.updated_at
    from new_text n
    join issues i
      on i.project_key = $1 and i.status <> 'done' and i.key <> all($4::text[])
     and i.title_lexemes = n.title_lex
    left join artifacts a on a.issue_key = i.key and a.kind = 'doc' and a.is_primary
    left join document_search d on d.artifact_id = a.id
   where cardinality(n.title_lex) > 0
     and coalesce(tsvector_to_array(d.search), '{}') = n.spec_lex
   order by i.updated_at desc`) + `
`

func storedMarkdown(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	// The gate holds no place, so neither the parse nor the render runs a search: the parse is the
	// write parse with no read-back, of a whole text whose leading U+FEFF a write drops, and the
	// render writes each node at the rung text wrote it at, which is the spelling a write stores of
	// it wherever that spelling reads back.
	tree, err := pmdoc.ParseFragment(strings.TrimPrefix(text, "\uFEFF"), true, pmdoc.NewWriteBudget())
	if err != nil {
		return text
	}
	tree = pmdoc.StripAnchorMarks(tree)
	pmdoc.StripServerOwnedAttrs(tree)
	stored, _, err := pmdoc.RenderUnsearched(tree)
	if err != nil {
		return text
	}
	return stored
}

type scoredDuplicate struct {
	model.DuplicateCandidate
	Score   float64
	Refused bool
	Named   bool
}

type duplicateGateResult struct {
	NotMade    string
	Candidates []scoredDuplicate
	ReadMS     *int
	ReadStage  string
}

func (result duplicateGateResult) answered() bool { return result.NotMade == "" }

func (result duplicateGateResult) refusals() []model.DuplicateCandidate {
	refusals := []model.DuplicateCandidate{}
	for _, candidate := range result.Candidates {
		if candidate.Refused {
			refusals = append(refusals, candidate.DuplicateCandidate)
		}
	}
	return refusals
}

func (result duplicateGateResult) nudge() *model.DuplicateCandidate {
	if len(result.Candidates) == 0 {
		return nil
	}
	closest := result.Candidates[0]
	if !closest.Named || closest.Refused {
		return nil
	}
	candidate := closest.DuplicateCandidate
	return &candidate
}

func (s *server) duplicateGateBound() time.Duration {
	return cmp.Or(s.duplicateBound, duplicateGateTimeout)
}

func duplicateGateText(title, spec string) string {
	if strings.TrimSpace(spec) == "" {
		return title
	}
	return title + "\n" + spec
}

func (s *server) duplicateGate(
	ctx context.Context, project, title, spec string, ancestors []string,
) duplicateGateResult {
	bound := s.duplicateGateBound()
	clock := s.clock()
	start := clock.Now()
	gateCtx, cancel := clock.WithTimeout(ctx, bound)
	defer cancel()
	candidates, err := s.readDuplicateCandidates(gateCtx, project, title, spec, ancestors, bound, duplicateNudgeScore)
	readMS, stage := milliseconds(clock.Now().Sub(start)), nearCopyReadStage(err)
	reason := nearCopyNotMadeReason(err)
	switch reason {
	case "":
		return duplicateGateResult{Candidates: candidates, ReadMS: readMS, ReadStage: stage}
	case nearCopyNotMadeBound:
		s.log().Warn("dispatch: the near-copy check did not answer within its bound",
			"project", project, "bound", bound, "read_ms", *readMS, "read_stage", stage, "error", err)
	default:
		s.log().Error("dispatch: the near-copy check failed",
			"project", project, "read_ms", *readMS, "read_stage", stage, "error", err)
	}
	return duplicateGateResult{NotMade: reason, ReadMS: readMS, ReadStage: stage}
}

type nearCopyReadError struct {
	stage string
	err   error
}

func (e nearCopyReadError) Error() string {
	return "near-copy read, step " + e.stage + ": " + e.err.Error()
}

func (e nearCopyReadError) Unwrap() error { return e.err }

func nearCopyReadStage(err error) string {
	var read nearCopyReadError
	if errors.As(err, &read) {
		return read.stage
	}
	return nearCopyStageScore
}

func (s *server) readDuplicateCandidates(
	ctx context.Context, project, title, spec string, ancestors []string, bound time.Duration, floor float64,
) (candidates []scoredDuplicate, err error) {
	stage := nearCopyStageConnect
	defer func() {
		if err != nil {
			err = nearCopyReadError{stage: stage, err: err}
		}
	}()
	if s.beforeDuplicateRead != nil {
		if err := s.beforeDuplicateRead(ctx); err != nil {
			return nil, err
		}
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, fmt.Sprintf("set local statement_timeout = '%dms'", bound.Milliseconds())); err != nil {
		return nil, err
	}
	stage = nearCopyStageTerms
	picked, err := s.pickRelatedTerms(ctx, tx, project, duplicateGateText(title, spec), title, relatedExclusion{}, priceUnknownTerms)
	if err != nil {
		return nil, err
	}
	stage = nearCopyStageKeys
	keyLexemes, err := duplicateKeyLexemes(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	stage = nearCopyStageScore
	lexemes, weights := nearCopyScoreTerms(picked, keyLexemes)
	if ancestors == nil {
		ancestors = []string{}
	}
	if len(lexemes) < duplicateMinTerms || picked.TextLexemes <= duplicateMinTerms {
		rows, err := tx.Query(ctx, duplicateEqualLexemesQuery,
			project, title, storedMarkdown(spec), ancestors)
		if err != nil {
			return nil, err
		}
		return scanDuplicateCandidates(rows)
	}
	rows, err := tx.Query(ctx, duplicateScoreQuery,
		project, lexemes, weights, ancestors, nearCopyDecimal(floor), title)
	if err != nil {
		return nil, err
	}
	return scanDuplicateCandidates(rows)
}

func scanDuplicateCandidates(rows pgx.Rows) ([]scoredDuplicate, error) {
	defer rows.Close()
	candidates := []scoredDuplicate{}
	for rows.Next() {
		var candidate scoredDuplicate
		var tokens []string
		var marked []bool
		if err := rows.Scan(
			&candidate.Key, &candidate.Title, &candidate.Status, &candidate.SharedTerms, &candidate.Score,
			&candidate.Refused, &candidate.Named, &tokens, &marked,
		); err != nil {
			return nil, err
		}
		candidate.Snippet = candidateSnippet(candidate.Title, tokens, marked)
		candidate.Href = "/issues/" + candidate.Key
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return candidates, nil
}

func candidateSnippet(title string, tokens []string, marked []bool) string {
	words, ok := titleWords(title, tokens, marked)
	if !ok {
		return html.EscapeString(title)
	}
	var snippet strings.Builder
	for _, word := range words {
		if word.marked {
			snippet.WriteString("<mark>" + html.EscapeString(word.text) + "</mark>")
		} else {
			snippet.WriteString(html.EscapeString(word.text))
		}
	}
	return snippet.String()
}

type titleWord struct {
	text   string
	marked bool
}

func titleWords(title string, tokens []string, marked []bool) (words []titleWord, ok bool) {
	if len(tokens) != len(marked) {
		return nil, false
	}
	at := 0
	for index := 0; index < len(tokens); {
		token, from := tokens[index], at
		for offset := range len(token) {
			switch {
			case at < len(title) && title[at] == token[offset]:
				at++
			case token[offset] != ' ':
				return nil, false
			}
		}
		word := titleWord{title[from:at], marked[index]}
		index++
		parts, written := index, 0
		for parts < len(tokens) && written < len(token) && strings.HasPrefix(token[written:], tokens[parts]) {
			written += len(tokens[parts])
			parts++
		}
		if written == len(token) && parts-index >= 2 {
			for _, part := range marked[index:parts] {
				word.marked = word.marked || part
			}
			index = parts
		}
		words = append(words, word)
	}
	return words, at == len(title)
}

func nearCopyScoreTerms(picked relatedTerms, keyLexemes map[string]bool) ([]string, []string) {
	lexemes := make([]string, 0, len(picked.Terms))
	weights := make([]string, 0, len(picked.Terms))
	for _, term := range picked.Terms {
		if keyLexemes[term.Lexeme] || duplicateIssueKeyLexeme.MatchString(term.Lexeme) {
			continue
		}
		lexemes = append(lexemes, term.Lexeme)
		weights = append(weights, nearCopyDecimal(term.IDF))
	}
	return lexemes, weights
}

func nearCopyDecimal(number float64) string {
	return strconv.FormatFloat(number, 'f', -1, 64)
}

func nearCopyBoundHit(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return store.ReadSQLState(err).Is(pgerrcode.QueryCanceled)
}

func nearCopyNotMadeReason(err error) string {
	switch {
	case err == nil:
		return ""
	case nearCopyBoundHit(err) || errors.Is(err, context.Canceled):
		return nearCopyNotMadeBound
	default:
		return nearCopyNotMadeFailed
	}
}

func (s *server) nearCopyNotMadeNote(reason string) string {
	if reason == nearCopyNotMadeBound {
		return nearCopyCheckNotMade(s.duplicateGateBound())
	}
	return nearCopyCheckFailed
}

func nearCopyCheckNotMade(bound time.Duration) string {
	return fmt.Sprintf("the near-copy check before this create did not answer in %s, so the "+
		"create was not checked against the project's open issues", bound)
}

const nearCopyCheckFailed = "the near-copy check before this create failed, so the create was " +
	"not checked against the project's open issues"

func nearCopyCheckUnrecorded(candidate model.DuplicateCandidate) string {
	return fmt.Sprintf("this create's refusal could not be recorded, so it went in unchecked; the "+
		"refusal named %s (%q) as a near copy of it: read %s, and if it is the same work, fold this "+
		"issue into it", candidate.Key, candidate.Title, candidate.Key)
}
