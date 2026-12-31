package core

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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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
 limit ` + strconv.Itoa(DuplicateCandidateLimit) + `) c
` + duplicateTitleWordsSQL + `
 order by c.score desc, c.updated_at desc`
}

const DuplicateCandidateLimit = 5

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

const duplicateCutScoreBound = 500 * time.Millisecond

const duplicateKeyLexemesQuery = `select array(select l.lexeme from unnest(to_tsvector('english', search_text($1 || '-0'))) l)`

func duplicateKeyLexemes(ctx context.Context, q Queryer, project string) (map[string]bool, error) {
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

func duplicateQueuedSQL(kind, idExpr string) string {
	return `exists (select 1 from search_items_queue q where q.kind = '` + kind + `' and q.item_id = ` + idExpr + `)`
}

func duplicateUntakenIssuesSQL(candidate string) string {
	return `untaken_issues as materialized (
  select i.key, issue_search_vector(i.key, i.title, issue_embedding_spec(i.key)) as search
    from (select distinct q.item_id as key from search_items_queue q where q.kind = 'issue') u
    join issues i on i.key = u.key
   where ` + candidate + `
)`
}

func duplicateLatestDocumentVectorSQL(id string) string {
	return `(select search_vector('', search_document_text(` + versions.TextOf("v") + `)) from artifact_versions v
            where v.artifact_id = ` + id + ` and ` + versions.IsDocument("v") + ` order by v.number desc limit 1)`
}

func duplicateCandidateSQL(visible, readable string) string {
	return `i.project_key = $1 and i.status <> 'done' and i.key <> all($4::text[])
     and ` + visible + ` and ` + readable
}

var (
	duplicateScoreCandidate = duplicateCandidateSQL(
		refs.VisibleKind(graphstore.KindIssue, "i.key", "$7"), access.ProjectClause("i.project_key", "$8"))
	duplicateScoreDocument = refs.VisibleKind(graphstore.KindArtifact, "a.ref_key", "$7") + ` and ` +
		access.DocumentClause("a", "$8")
	duplicateEqualCandidate = duplicateCandidateSQL(
		refs.VisibleKind(graphstore.KindIssue, "i.key", "$5"), access.ProjectClause("i.project_key", "$6"))
	duplicateEqualDocument = refs.VisibleKind(graphstore.KindArtifact, "a.ref_key", "$5") + ` and ` +
		access.DocumentClause("a", "$6")
)

var duplicateScoreQuery = `
with term_weights as (
  select quote_literal(w.lexeme)::tsquery as tq, w.lexeme, w.idf
    from unnest($2::text[], $3::numeric[]) w(lexeme, idf)
),
picked as (select coalesce(sum(idf), 0) as weight from term_weights),
` + duplicateUntakenIssuesSQL(duplicateScoreCandidate) + `,
untaken_documents as materialized (
  select i.key, ` + duplicateLatestDocumentVectorSQL("a.id") + ` as search
    from (select distinct q.item_id as id from search_items_queue q where q.kind = 'document') u
    join artifacts a on a.id = ` + store.CastableUUID("u.id") + ` and a.kind = 'doc' and a.is_primary
    join issues i on i.key = a.issue_key
   where ` + duplicateScoreCandidate + ` and ` + duplicateScoreDocument + `
),
probed as materialized (
  select s.kind, s.id, w.lexeme, w.idf
    from term_weights w
   cross join lateral (select s.kind, s.id from search_items s
                        where s.search @@ w.tq and (s.kind = 'issue' or s.kind = 'document') and s.project_key = $1
                       offset 0) s
),
hits as (
  select i.key, p.lexeme, p.idf
    from probed p
    join issues i on i.key = p.id
   where p.kind = 'issue' and not ` + duplicateQueuedSQL("issue", "p.id") + `
     and ` + duplicateScoreCandidate + `
  union
  select n.key, w.lexeme, w.idf
    from term_weights w
    join untaken_issues n on n.search @@ w.tq
  union
  select i.key, p.lexeme, p.idf
    from probed p
    join artifacts a on a.id = ` + store.CastableUUID("p.id") + ` and a.kind = 'doc' and a.is_primary
    join issues i on i.key = a.issue_key
   where p.kind = 'document' and not ` + duplicateQueuedSQL("document", "p.id") + `
     and ` + duplicateScoreCandidate + ` and ` + duplicateScoreDocument + `
  union
  select n.key, w.lexeme, w.idf
    from term_weights w
    join untaken_documents n on n.search @@ w.tq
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

const duplicateScorePlanSetting = `set local plan_cache_mode = force_custom_plan`

var duplicateEqualLexemesQuery = `
with new_text as (
  select title_lexemes($2) as title_lex,
         tsvector_to_array(search_vector('', search_document_text($3))) as spec_lex
),
title_query as (
  select (select string_agg('''' || replace(replace(x, '\', '\\'), '''', '''''') || '''', ' & ')
            from unnest(n.title_lex) x)::tsquery as q
    from new_text n
   where cardinality(n.title_lex) > 0
),
` + duplicateUntakenIssuesSQL(duplicateEqualCandidate) + `,
held as (
  select i.key, i.title, i.status, i.updated_at
    from title_query t
    join search_items s on s.search @@ t.q
    join issues i on i.key = s.id
   where s.kind = 'issue' and s.project_key = $1 and not ` + duplicateQueuedSQL("issue", "s.id") + `
     and ` + duplicateEqualCandidate + `
  union all
  select i.key, i.title, i.status, i.updated_at
    from title_query t
    join untaken_issues n on n.search @@ t.q
    join issues i on i.key = n.key
)
` + duplicateCandidatesSQL(`select h.key, h.title, h.status, cardinality(n.title_lex)::int as shared, 1::float8 as score,
         true as refused, true as named, n.title_lex as shared_lex, h.updated_at
    from new_text n
    join held h on title_lexemes(h.title) = n.title_lex
    left join artifacts a on a.issue_key = h.key and a.kind = 'doc' and a.is_primary
     and `+duplicateEqualDocument+`
    left join lateral (
      select s.search from search_items s
       where s.kind = 'document' and s.id = a.id::text
         and not `+duplicateQueuedSQL("document", "s.id")+`
      union all
      select `+duplicateLatestDocumentVectorSQL("a.id")+`
       where `+duplicateQueuedSQL("document", "a.id::text")+`
    ) spec on true
   where coalesce(tsvector_to_array(spec.search), '{}') = n.spec_lex
   order by h.updated_at desc`) + `
`

func storedMarkdown(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	tree, _, _, err := pmdoc.ParseWritten(text, nil)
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

func (result duplicateGateResult) step() accesslog.CreateStep {
	step := accesslog.CreateStep{Step: accesslog.CreateStepRan, MS: result.ReadMS}
	switch result.NotMade {
	case NearCopyNotMadeBound:
		step.Step = accesslog.CreateStepBound
	case NearCopyNotMadeFailed:
		step.Step = accesslog.CreateStepFailed
	}
	return step
}

func (s *Server) duplicateGateBound() time.Duration {
	return cmp.Or(s.DuplicateBound, duplicateGateTimeout)
}

func duplicateGateText(title, spec string) string {
	if strings.TrimSpace(spec) == "" {
		return title
	}
	return title + "\n" + spec
}

func (s *Server) duplicateGate(
	ctx context.Context, who model.Actor, project, title, spec string, ancestors []string,
) duplicateGateResult {
	bound := s.duplicateGateBound()
	clock := s.Clock()
	start := clock.Now()
	gateCtx, cancel := clock.WithTimeout(ctx, bound)
	defer cancel()
	candidates, err := s.readDuplicateCandidates(gateCtx, who, project, title, spec, ancestors, bound, duplicateNudgeScore)
	readMS, stage := milliseconds(clock.Now().Sub(start)), nearCopyReadStage(err)
	reason := nearCopyNotMadeReason(ctx, err)
	switch reason {
	case "":
		return duplicateGateResult{Candidates: candidates, ReadMS: readMS, ReadStage: stage}
	case NearCopyNotMadeBound:
		s.Log().Warn("dispatch: the near-copy check did not answer within its bound",
			"project", project, "bound", bound, "read_ms", *readMS, "read_stage", stage, "error", err)
	default:
		s.Log().Error("dispatch: the near-copy check failed",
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
	return NearCopyStageScore
}

type fixtureNearCopyKey struct{}

func (s *Server) readDuplicateCandidates(
	ctx context.Context, who model.Actor, project, title, spec string, ancestors []string,
	bound time.Duration, floor float64,
) (candidates []scoredDuplicate, err error) {
	stage := NearCopyStageConnect
	defer func() {
		if err != nil {
			err = nearCopyReadError{stage: stage, err: err}
		}
	}()
	if s.BeforeDuplicateRead != nil {
		if err := s.BeforeDuplicateRead(ctx); err != nil {
			return nil, err
		}
	}
	if err := s.DrainSearchItemsBeforeSearch(ctx); err != nil {
		return nil, err
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	tx, err := pool.BeginTx(ctx, relatedTermReadOptions)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, fmt.Sprintf("set local statement_timeout = '%dms'", bound.Milliseconds())); err != nil {
		return nil, err
	}
	ctx, viewer, err := SnapshotViewerOf(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("read what the creator may read: %w", err)
	}
	stage = NearCopyStageTerms
	if observed, fixture := ctx.Value(fixtureNearCopyKey{}).(func(bool)); fixture {
		var hasCandidates bool
		if err := tx.QueryRow(ctx, `
			select exists (select from issues where project_key = $1 and status <> 'done')
		`, project).Scan(&hasCandidates); err != nil {
			return nil, fmt.Errorf("read whether the fixture project has open issues: %w", err)
		}
		observed(!hasCandidates)
		if !hasCandidates {
			return nil, nil
		}
	}
	picked, err := s.PickRelatedTerms(ctx, tx, project, duplicateGateText(title, spec), title, relatedExclusion{}, viewer, priceUnheldTerms)
	if err != nil {
		return nil, err
	}
	stage = NearCopyStageKeys
	keyLexemes, err := duplicateKeyLexemes(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	stage = NearCopyStageScore
	lexemes, weights := nearCopyScoreTerms(picked, keyLexemes)
	if ancestors == nil {
		ancestors = []string{}
	}
	seen, sees := refs.VisibilityArg(who), access.VisibilityArgument(viewer)
	scores := len(lexemes) >= duplicateMinTerms && picked.TextLexemes > duplicateMinTerms
	if picked.Cut || !scores {
		equal, err := queryDuplicateCandidates(ctx, tx, duplicateEqualLexemesQuery,
			project, title, storedMarkdown(spec), ancestors, seen, sees)
		if err != nil || !scores || len(equal) > 0 {
			return equal, err
		}
	}
	if _, err := tx.Exec(ctx, duplicateScorePlanSetting); err != nil {
		return nil, err
	}
	arguments := []any{project, lexemes, weights, ancestors, nearCopyDecimal(floor), title, seen, sees}
	if !picked.Cut {
		return queryDuplicateCandidates(ctx, tx, duplicateScoreQuery, arguments...)
	}
	_, err = readWithin(ctx, tx, duplicateCutScoreBound, func(tx pgx.Tx) (err error) {
		candidates, err = queryDuplicateCandidates(ctx, tx, duplicateScoreQuery, arguments...)
		return err
	})
	for index := range candidates {
		candidates[index].Refused = false
	}
	return candidates, err
}

func queryDuplicateCandidates(ctx context.Context, q Queryer, statement string, arguments ...any) ([]scoredDuplicate, error) {
	rows, err := q.Query(ctx, statement, arguments...)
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

func nearCopyBoundHit(ctx context.Context, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return store.ReadCancellation(ctx, err) == store.TimedOut
}

func nearCopyNotMadeReason(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return ""
	case nearCopyBoundHit(ctx, err) || store.ClientLeft(ctx, err):
		return NearCopyNotMadeBound
	default:
		return NearCopyNotMadeFailed
	}
}

func (s *Server) nearCopyNotMadeNote(reason string) string {
	if reason == NearCopyNotMadeBound {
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
	return fmt.Sprintf(NearCopyCheckUnrecordedLead+"%s (%q) as a near copy of it: read %s, and if it is "+
		"the same work, fold this issue into it", candidate.Key, candidate.Title, candidate.Key)
}

const NearCopyCheckUnrecordedLead = "this create's refusal could not be recorded, so it went in " +
	"unchecked; the refusal named "
