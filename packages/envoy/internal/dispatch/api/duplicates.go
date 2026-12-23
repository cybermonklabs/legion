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

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// duplicateCandidatesSQL is the select both near-copy statements end with. candidates is the
// statement's own select of key, title, status, shared, score, shared_lex and updated_at, ordered
// by score and then by the newest update; its first duplicateCandidateLimit rows are answered in
// that order, each with its title's words (duplicateTitleWordsSQL), so the parser reads those
// titles alone.
=======
// duplicateCandidatesSQL is the select both near-copy statements end with. candidates is the
// statement's own select of key, title, status, shared, score, refused, named, shared_lex and
// updated_at, ordered by score and then by the newest update; its first duplicateCandidateLimit
// rows are answered in that order, each with its title's words (duplicateTitleWordsSQL), so the
// parser reads those titles alone.
>>>>>>> f18118e6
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

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// duplicateScoreQuery scores the project's open issues against the new text's picked rarest
// words: the share of the picked weight that a candidate's title vector and its primary
// document's latest vector hold together.
//
// The statement drives from term_weights, one row per picked lexeme and its idf, into
// issues.search and into document_search (migration 20261101182447, one row per document holding
// its latest version's vector), so each term is one probe of a GIN index and no candidate's spec
// vector is read more than once per term. project_key, the status and the ancestors are filters
// on the rows those index scans produced, never the driving predicate.
//
// Not the obvious shape - one tsquery to find the candidates, then relatedCoordinationRank's
// per-candidate `sum(idf) from term_weights where search @@ tq` - because that tests each
// candidate's spec vector once per term, so its cost grows with the length of every candidate's
// spec, and a project's specs are long. The per-term join does its work inside the index and is
// bounded by the picker's own relatedMatchBudget.
//
// A term that matches both a candidate's title and its spec counts once: the two arms are joined
// with `union`, which takes distinct (key, lexeme, idf) before the sum, and idf is a function of
// the lexeme.
//
// A candidate's snippet is its title as written, with a word marked where its lexemes, or the
// lexemes of one of its parts, are among the terms the check matched against that candidate: the
// title's tokens, each with whether its lexemes hold one of the candidate's shared lexemes
// (duplicateCandidatesSQL), read into the title as written (candidateSnippet).
//
// A candidate is left out when the new title names other issues than the candidate is about
// (duplicateNamesAnotherIssue).
//
// Parameters: $1 project, $2 the picked lexemes, $3 their idf, $4 the new issue's ancestors,
// $5 the lowest score to return, $6 the new title.
=======
// duplicateScoreQuery scores the project's open issues against the new text's picked rarest
// words: the share of the picked weight that a candidate's title vector and its primary
// document's latest vector hold together.
//
// The statement drives from term_weights, one row per picked lexeme and its idf, into
// issues.search and into document_search (migration 20261101182447, one row per document holding
// its latest version's vector), so each term is one probe of a GIN index and no candidate's spec
// vector is read more than once per term. project_key, the status and the ancestors are filters
// on the rows those index scans produced, never the driving predicate.
//
// Not the obvious shape - one tsquery to find the candidates, then relatedCoordinationRank's
// per-candidate `sum(idf) from term_weights where search @@ tq` - because that tests each
// candidate's spec vector once per term, so its cost grows with the length of every candidate's
// spec, and a project's specs are long. The per-term join does its work inside the index and is
// bounded by the picker's own relatedMatchBudget.
//
// A term that matches both a candidate's title and its spec counts once: the two arms are joined
// with `union`, which takes distinct (key, lexeme, idf) before the sum, and idf is a function of
// the lexeme.
//
// A candidate's snippet is its title as written, with a word marked where its lexemes, or the
// lexemes of one of its parts, are among the terms the check matched against that candidate: the
// title's tokens, each with whether its lexemes hold one of the candidate's shared lexemes
// (duplicateCandidatesSQL), read into the title as written (candidateSnippet).
//
// A candidate is left out when the new title names other issues than the candidate is about
// (duplicateNamesAnotherIssue).
//
// The weights are numeric, and so is every sum and product of them: each weight, the floor and
// the two bars are written by nearCopyDecimal, so two equal float64s are one decimal, and numeric
// adds and multiplies decimals without rounding. So the floor and the two bars compare a
// candidate's weight with the bar times the picked weight exactly, and a share exactly on a bar
// is at it: four of five equal weights is at duplicateRefuseScore whatever the weights are.
// Summed and divided in float8, that share comes out a bit above or a bit below 0.80 as the bits
// of the weights fall, and the weights follow the project's item count, so a float8 verdict at a
// bar would turn on that count. refused is the verdict at duplicateRefuseScore and named the one
// at duplicateNudgeScore; the score answered beside them is the quotient rounded to float8, for
// the record and the order alone.
//
// Parameters: $1 project, $2 the picked lexemes, $3 their idf as decimals, $4 the new issue's
// ancestors, $5 the lowest score to return as a decimal, $6 the new title.
>>>>>>> f18118e6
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
	tree, _, err := pmdoc.ParseWritten(text, nil)
	if err != nil {
		return text
	}
	tree = pmdoc.StripAnchorMarks(tree)
	pmdoc.StripServerOwnedAttrs(tree)
	stored, err := pmdoc.Render(tree)
	if err != nil {
		return text
	}
	return stored
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// scoredDuplicate is one candidate with the near-copy score that found it. The score is the
// gate's own reading and is not part of what a client is told, so it rides here rather than on
// model.DuplicateCandidate.
=======
// scoredDuplicate is one candidate with the near-copy score that found it. The score is the
// gate's own reading and is not part of what a client is told, so it rides here rather than on
// model.DuplicateCandidate. Refused and Named are whether the candidate's share reaches
// duplicateRefuseScore and duplicateNudgeScore, compared exactly in the statement
// (duplicateScoreQuery), never read back from the rounded score.
>>>>>>> f18118e6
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

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// nudge is the closest candidate when its score is at or above duplicateNudgeScore and below
// duplicateRefuseScore, and nil otherwise: a create the gate would have refused is refused or
// forced, and is never also nudged.
=======
// nudge is the closest candidate when the gate names it and does not refuse it, and nil
// otherwise: a create the gate would have refused is refused or forced, and is never also nudged.
>>>>>>> f18118e6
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

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// scanDuplicateCandidates reads the near-copy check's rows, (key, title, status, shared, score,
// the title's tokens and whether each is marked), and closes them, with each candidate's snippet
// (candidateSnippet).
=======
// scanDuplicateCandidates reads the near-copy check's rows, (key, title, status, shared, score,
// refused, named, the title's tokens and whether each is marked), and closes them, with each
// candidate's snippet (candidateSnippet).
>>>>>>> f18118e6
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

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
func nearCopyScoreTerms(picked relatedTerms, keyLexemes map[string]bool) ([]string, []float64) {
||||||| 31582146
// nearCopyScoreTerms is duplicateScoreQuery's $2 and $3: the picked lexemes and their idf, with
// every lexeme an issue key contributes left out (duplicateKeyLexemes says why). The gate and
// the replay that times it both build the statement's parameters here, so what the replay
// measures is the statement the gate runs.
func nearCopyScoreTerms(picked relatedTerms, keyLexemes map[string]bool) ([]string, []float64) {
=======
// nearCopyScoreTerms is duplicateScoreQuery's $2 and $3: the picked lexemes and their idf as
// decimals (nearCopyDecimal), with every lexeme an issue key contributes left out
// (duplicateKeyLexemes says why). The gate and the replay that times it both build the
// statement's parameters here and with nearCopyDecimal, so what the replay measures is the
// statement the gate runs.
func nearCopyScoreTerms(picked relatedTerms, keyLexemes map[string]bool) ([]string, []string) {
>>>>>>> f18118e6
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

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// nearCopyBoundHit says whether the gate's read ended at its bound. The bound is on the context
// and on statement_timeout inside the read transaction, so Postgres cancels the statement
// (SQLSTATE 57014) or the context expires first; either way no check was made, and the read
// itself is at no fault.
=======
// nearCopyDecimal is a number duplicateScoreQuery compares - a weight, the floor or a bar - as
// the shortest decimal that reads back as that float64. The statement reads it as numeric, so two
// equal float64s are one numeric, and its sums and comparisons round nothing.
func nearCopyDecimal(number float64) string {
	return strconv.FormatFloat(number, 'f', -1, 64)
}

// nearCopyBoundHit says whether the gate's read ended at its bound. The bound is on the context
// and on statement_timeout inside the read transaction, so Postgres cancels the statement
// (SQLSTATE 57014) or the context expires first; either way no check was made, and the read
// itself is at no fault.
>>>>>>> f18118e6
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
