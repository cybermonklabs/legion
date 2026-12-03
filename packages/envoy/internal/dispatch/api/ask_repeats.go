package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// askRepeatRefuseScore is the ask repeat check's refusal bar: an earlier answered question ask or
// recorded decision section at or above this share of the new question's picked rarest-word weight
// refuses an agent session's unforced ask create with 409 POSSIBLE_REPEAT.
// Provisional until the replay of plan Step 5 measures and sets it against INFRA's asks.
const askRepeatRefuseScore = 0.80

// askRepeatError is the 409 POSSIBLE_REPEAT body POST /api/v1/issues/{key}/asks, POST
// /api/v1/artifacts/{id}/asks, POST /api/v2/issues/{key}/asks and POST /api/v2/artifacts/{id}/asks
// answer an agent session's unforced create whose question likely repeats an earlier answer or
// decision. Field order matches sorted map keys (response_shapes_test.go).
type askRepeatError struct {
	Candidates []model.AskRepeatCandidate `json:"candidates"`
	Code       string                     `json:"code"`
	Error      string                     `json:"error"`
}

// scoredAskRepeat is one answered question ask or recorded decision section matched by the ask
// repeat check, carrying its wire candidate, score, project, restriction metadata and tie-break
// timestamp.
type scoredAskRepeat struct {
	Candidate model.AskRepeatCandidate
	Score     float64
	Project   string
	// AskID is an answered ask's id, empty for a decision.
	AskID      string
	Restricted bool
	// RestrictedBlocks are the block node addresses (`<ref_key>#<block id>`) a decision match
	// draws on that not every reader of the project may read (storedRestrictedCandidate.Blocks).
	RestrictedBlocks []string
	// CitedAsks holds the ids of the asks a decision section's text names, for the rule that a
	// decision naming a listed ask is not listed again.
	CitedAsks []string
	// DuplicateHeading is true when the decision's scored version holds its heading more than
	// once, so the raw error text prints "occurrence <k>" to tell the sections apart.
	DuplicateHeading bool
	// TieBreak orders equal-score candidates deterministically (newest first).
	TieBreak time.Time
	// decision is what a decision's time is read from once the refusal lists it
	// (askRepeatDecisionTimes), nil for an ask.
	decision *askRepeatDecision
}

// askRepeatGateResult is what the ask repeat read answered for one ask create.
type askRepeatGateResult struct {
	Matches           []scoredAskRepeat
	SameProjectParent string
	NotMade           string
	ReadMS            *int
	ReadStage         string
}

func (r askRepeatGateResult) answered() bool { return r.NotMade == "" }

// askRepeatOutcome is everything the ask repeat gate decides for one agent session's ask create,
// settled once by runAskRepeatGate and then only copied: the 409 candidates, what ask.opened
// records in `forced`, what advice.suggestions carries (`asked_past` and `near_copy_check`), and
// the near_copy_checks row. The zero value is an unchecked ask (a person's ask), which runs no
// read, records nothing and says nothing.
type askRepeatOutcome struct {
	// Refuse is what a 409 POSSIBLE_REPEAT names (including restricted matches the writer may
	// read, since 409 POSSIBLE_REPEAT releases its key and is never stored for replay).
	Refuse []scoredAskRepeat
	// Forced is what ask.opened stores on a forced create:
	//   - forced past own-project unrestricted matches: {"past": [<unrestricted matches>]}
	//   - forced past restricted matches alone:         {"past": []}
	//   - forced and the check did not answer:          {"past": [], "not_made": true}
	//   - no matches found, no force, or unchecked:     nil (omitted)
	Forced *model.ForcedAsk
	// AskedPast is advice.suggestions.asked_past on a forced create: only the unrestricted
	// own-project matches, never restricted matches (the create's response is stored by the
	// keyed layer).
	AskedPast []model.AskRepeatCandidate
	// NearCopyCheck is advice.suggestions.near_copy_check: why the ask went in unchecked.
	NearCopyCheck string
	// Check is the gate's answer for near_copy_checks, nil for an unchecked ask.
	Check *nearCopyCheck
	// Row is the near_copy_checks row built from the gate's answer.
	Row nearCopyCheckRow
	// RecordInTx is true when Row must commit in the ask's own transaction: every forced ask
	// (so the ask and its restricted_candidates commit atomically) and every unrecorded refusal.
	RecordInTx bool
}

// askRepeatVisibilityClause is the visibility predicate applied to every candidate ask before
// scoring: the writer (bound at param) must see the ask node and, where set, its owner issue or
// document node.
func askRepeatVisibilityClause(param string) string {
	return refs.VisibleKind("ask", "a.id::text", param) +
		` and (a.issue_key is null or ` + refs.VisibleKind("issue", "a.issue_key", param) + `)` +
		` and (a.artifact_id is null or ` + refs.VisibleKind("artifact", "ar.ref_key", param) + `)`
}

// askNodeAnswerLateral reads an ask's current node answer facts in one index scan (when
// a.node_kind is set), so both the state test and the answer-text comparison share one read of
// graph_tuples.
var askNodeAnswerLateral = `left join lateral (
	select max(case when f.kind = '` + graphstore.TupleAnswerState + `' then f.to_id end) as state,
	       max(case when f.kind = '` + graphstore.TupleAnswer + `' then f.to_id end) as answer_text,
	       max(case when f.kind = '` + graphstore.TupleSelected + `' then f.to_id end) as selected_json
	  from (` + asks.NodeAnswerTuples(`a.id::text`) + `) f
	 where f.asserted
) na on a.node_kind is not null`

// askNodeWordsExpr is the JSONB answer shape ask_search_suffix reads for an ask joined with
// askNodeAnswerLateral: the node's answer and selected options when a.node_kind is set and the
// node holds answered, null on any other node state, and the row's own answer when a.node_kind is
// null.
const askNodeWordsExpr = `case when a.node_kind is null then a.answer` +
	` when na.state = '` + asks.StateAnswered + `' then jsonb_build_object('text', na.answer_text, 'selected', na.selected_json::jsonb) end`

// askNodeIsAnsweredExpr holds when the ask joined with askNodeAnswerLateral is answered as every
// ask read sees it (askNodeStateOf).
const askNodeIsAnsweredExpr = `case when a.node_kind is null then a.state = '` + asks.StateAnswered + `'` +
	` else na.state = '` + asks.StateAnswered + `' end`

// askRowMatchesNodeAnswerExpr holds when asks.search reflects the ask's current node answer: the
// row is answered and its answer text/selections match the node's. An ask for which this is false
// leaves the GIN asks.search arm and is scored instead by drifted_asks on its live node answer.
const askRowMatchesNodeAnswerExpr = `a.state = '` + asks.StateAnswered + `'` +
	` and ask_search_suffix('[]'::jsonb, a.answer) = ask_search_suffix('[]'::jsonb, ` + askNodeWordsExpr + `)`

// askRepeatScoreQuery scores answered question asks in scope (the ask's project, plus the ask's
// issue and its parent even in another project, filtered to visible projects and refs.VisibleKind
// before scoring) through the shared nearCopyScoreStatement.
//
// Arm 1 probes the asks.search GIN index for every answered ask whose row answer matches its node
// answer. Arm 2 (via the drifted_asks CTE) scores any answered ask in scope whose node answer
// differs from its row answer on to_tsvector('english', search_text(<question, options and the
// node's answer text>)), so no word of a superseded row answer counts and every word of a
// node-only answer does.
//
// Parameters: $1 project, $2 picked lexemes (text[]), $3 picked IDF weights (float8[]),
// $4 issue_and_parent (text[]), $5 visible_projects (text[]), $6 writer visibility arg,
// $7 score floor, $8 every-reader visibility arg (nil).
var askRepeatScoreQuery = nearCopyScoreStatement(nearCopyScoreSpec{
	LexemesParam: 2,
	WeightsParam: 3,
	ExtraCTEs: []string{
		`drifted_asks as materialized (
  select a.id::text as key,
         to_tsvector('english', search_text(a.question || ' ' || ask_search_suffix(a.options, jsonb_build_object('text', na.answer_text, 'selected', na.selected_json::jsonb)))) as vec
    from (
      select a.id, a.issue_key, a.artifact_id, a.question, a.options, a.state, a.answer, a.node_kind,
             i.project_key as project, null::text as ref_key
        from issues i
        join asks a on a.issue_key = i.key
       where a.kind = 'question'
         and a.node_kind is not null
         and (i.project_key = $1 or a.issue_key = any($4::text[]))
         and i.project_key = any($5::text[])
      union all
      select a.id, a.issue_key, a.artifact_id, a.question, a.options, a.state, a.answer, a.node_kind,
             ar.project_key as project, ar.ref_key
        from artifacts ar
        join asks a on a.artifact_id = ar.id
       where a.kind = 'question'
         and a.node_kind is not null
         and ar.issue_key is null
         and ar.project_key = $1
         and ar.project_key = any($5::text[])
    ) a
    ` + askNodeAnswerLateral + `
   where na.state = '` + asks.StateAnswered + `'
     and not (a.state = '` + asks.StateAnswered + `' and ask_search_suffix('[]'::jsonb, a.answer) = ask_search_suffix('[]'::jsonb, jsonb_build_object('text', na.answer_text, 'selected', na.selected_json::jsonb)))
     and ` + refs.VisibleKind("ask", "a.id::text", "$6") + `
     and (a.issue_key is null or ` + refs.VisibleKind("issue", "a.issue_key", "$6") + `)
     and (a.artifact_id is null or ` + refs.VisibleKind("artifact", "a.ref_key", "$6") + `)
)`,
	},
	Arms: []string{
		`  select a.id::text as key, w.lexeme, w.idf
    from term_weights w
    join asks a on a.search @@ w.tq
    left join issues i on i.key = a.issue_key
    left join artifacts ar on ar.id = a.artifact_id
    ` + askNodeAnswerLateral + `
   where a.kind = 'question'
     and (coalesce(i.project_key, ar.project_key) = $1 or a.issue_key = any($4::text[]))
     and coalesce(i.project_key, ar.project_key) = any($5::text[])
     and ` + askNodeIsAnsweredExpr + `
     and ` + askRowMatchesNodeAnswerExpr + `
     and ` + askRepeatVisibilityClause("$6"),
		`  select d.key, w.lexeme, w.idf
    from term_weights w
    join drifted_asks d on d.vec @@ w.tq`,
	},
	Select: `select a.id::text, a.issue_key, coalesce(i.project_key, ar.project_key), ar.slug,
       ` + askItemRefExpression + `, a.question, a.state, a.answer, ` + askNodeAnswerColumn + `,
       a.created_at, s.score,
       not (` + askRepeatVisibilityClause("$8") + `) as author_reserved
  from scored s
  join asks a on a.id = s.key::uuid
  left join issues i on i.key = a.issue_key
  left join artifacts ar on ar.id = a.artifact_id
 where s.score >= $7
 order by s.score desc, a.created_at desc, a.id desc
 limit ` + strconv.Itoa(duplicateCandidateLimit),
})

// askRepeatEqualLexemesQuery is the short-text rule for answered question asks (when
// nearCopyIsShortText holds): refuses only an answered question ask whose own question lexemes
// (title_lexemes(question), options and answer left out) equal the new question's lexemes.
// asks.search holds every lexeme of a.question, so a.search @@ n.q_tsq probes the GIN index first.
//
// Parameters: $1 project, $2 new question, $3 issue_and_parent (text[]),
// $4 visible_projects (text[]), $5 writer visibility arg, $6 every-reader visibility arg (nil).
var askRepeatEqualLexemesQuery = `
with new_text as (
  select title_lexemes($2) as q_lex
),
new_query as (
  select q_lex,
         (select string_agg(quote_literal(x), ' & ')::tsquery from unnest(q_lex) x) as q_tsq
    from new_text
)
select a.id::text, a.issue_key, coalesce(i.project_key, ar.project_key), ar.slug,
       ` + askItemRefExpression + `, a.question, a.state, a.answer, ` + askNodeAnswerColumn + `,
       a.created_at, 1::float8 as score,
       not (` + askRepeatVisibilityClause("$6") + `) as author_reserved
  from new_query n
  join asks a on a.search @@ n.q_tsq
  left join issues i on i.key = a.issue_key
  left join artifacts ar on ar.id = a.artifact_id
 where cardinality(n.q_lex) > 0
   and a.kind = 'question'
   and (coalesce(i.project_key, ar.project_key) = $1 or a.issue_key = any($3::text[]))
   and coalesce(i.project_key, ar.project_key) = any($4::text[])
   and title_lexemes(a.question) = n.q_lex
   and ` + askNodeStateOf("a") + ` = '` + asks.StateAnswered + `'
   and ` + askRepeatVisibilityClause("$5") + `
 order by a.created_at desc, a.id desc
 limit ` + strconv.Itoa(duplicateCandidateLimit)

// runAskRepeatGate runs the ask repeat check on its own bounded read transaction (sharing the
// issue gate's read, term picker, bound and timing via runBoundedNearCopyRead) and settles every
// record of the answer at once.
func (s *server) runAskRepeatGate(
	ctx context.Context,
	project, issueKey, artifactID string,
	actor, caller model.Actor,
	question string,
	force bool,
) askRepeatOutcome {
	gate := s.askRepeatGate(ctx, project, issueKey, caller, question)
	check := &nearCopyCheck{
		force:     force,
		readMS:    gate.ReadMS,
		readStage: gate.ReadStage,
	}
	unrestrictedRow, restrictedRow := askNearCopyRowCandidates(gate.Matches)
	row := newAskNearCopyCheckRow(
		s.newNearCopyRowID(), project, actor, question, gate.SameProjectParent,
		"", artifactID, unrestrictedRow, restrictedRow, askRepeatRefuseScore,
	)

	switch {
	case !gate.answered():
		check.outcome, check.reason = nearCopyNotMade, gate.NotMade
		outcome := askRepeatOutcome{
			NearCopyCheck: s.askRepeatNotMadeNote(gate.NotMade),
			Check:         check,
			Row:           row,
		}
		if force {
			outcome.Forced = &model.ForcedAsk{Past: []model.ForcedMatch{}, NotMade: true}
		}
		return outcome
	case len(gate.Matches) == 0:
		check.outcome = nearCopyPassed
		return askRepeatOutcome{Check: check, Row: row}
	case !force:
		check.outcome = nearCopyRefused
		return askRepeatOutcome{Refuse: gate.Matches, Check: check, Row: row}
	}

	check.outcome = nearCopyForced
	past := make([]model.ForcedMatch, 0, len(gate.Matches))
	var askedPast []model.AskRepeatCandidate
	for _, match := range gate.Matches {
		if match.Restricted {
			continue
		}
		fm := model.ForcedMatch{
			Kind: match.Candidate.Kind,
			Ref:  match.Candidate.Ref,
		}
		if match.Candidate.Kind == "decision" {
			fm.Heading = match.Candidate.Heading
			fm.Occurrence = match.Candidate.Occurrence
		}
		past = append(past, fm)
		askedPast = append(askedPast, match.Candidate)
	}
	return askRepeatOutcome{
		Forced:     &model.ForcedAsk{Past: past},
		AskedPast:  askedPast,
		Check:      check,
		Row:        row,
		RecordInTx: true,
	}
}

// unrecorded turns a refusal whose near_copy_checks row could not be confirmed into a check not
// made (reason unrecorded) that lets the ask go in and commits its row inside the ask's own
// transaction under the same id.
func (outcome askRepeatOutcome) unrecorded() askRepeatOutcome {
	check := *outcome.Check
	check.outcome, check.reason = nearCopyNotMade, nearCopyNotMadeUnrecorded
	return askRepeatOutcome{
		NearCopyCheck: askRepeatUnrecordedNote(outcome.Refuse),
		Check:         &check,
		Row:           outcome.Row,
		RecordInTx:    true,
	}
}

// askRepeatGate runs the bounded read for one ask create: visibility resolution (access.Resolve),
// parent lookup, answered-ask scoring (or short-text exact equality), the decisions arm
// (readDecisionRepeatCandidatesInTx), and the list both settle into (settleAskRepeatCandidates),
// each listed decision then given its time (askRepeatDecisionTimes).
//
// Where the decisions arm kept a document whose latest stored version no parser of this build can
// cut, the check could not read every item R1 names: a match elsewhere still refuses the ask, and
// with none the check is not made, as one that failed (nearCopyNotMadeFailed), never answered as a
// check that found nothing.
func (s *server) askRepeatGate(
	ctx context.Context, project, issueKey string, caller model.Actor, question string,
) askRepeatGateResult {
	var matches []scoredAskRepeat
	var sameProjectParent string
	uncut := false
	timing := s.runBoundedNearCopyRead(ctx, project, question, question, func(ctx context.Context, read nearCopyReadTx) error {
		viewer, err := access.Resolve(ctx, read.Tx, caller)
		if err != nil {
			return err
		}
		visibleProjects := viewer.Sees
		if visibleProjects == nil {
			visibleProjects = []string{}
		}
		issueAndParent := []string{}
		if issueKey != "" {
			issueAndParent = append(issueAndParent, issueKey)
			var parentKey, parentProject *string
			if err := read.Tx.QueryRow(ctx, `
				select i.parent_key, p.project_key
				  from issues i
				  left join issues p on p.key = i.parent_key
				 where i.key = $1
			`, issueKey).Scan(&parentKey, &parentProject); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if parentKey != nil && *parentKey != "" {
				issueAndParent = append(issueAndParent, *parentKey)
				if parentProject != nil && *parentProject == project {
					sameProjectParent = *parentKey
				}
			}
		}
		var unreadable bool
		matches, unreadable, _, err = s.readAskRepeatMatchesInTx(
			ctx, read, project, question, issueAndParent, visibleProjects, caller, askRepeatRefuseScore,
		)
		if err != nil {
			return err
		}
		uncut = unreadable && len(matches) == 0
		return askRepeatDecisionTimes(ctx, read.Tx, matches)
	})
	notMade := timing.NotMade
	if notMade == "" && uncut {
		notMade = nearCopyNotMadeFailed
	}
	if notMade != "" {
		return askRepeatGateResult{
			SameProjectParent: sameProjectParent,
			NotMade:           notMade,
			ReadMS:            timing.ReadMS,
			ReadStage:         timing.ReadStage,
		}
	}
	return askRepeatGateResult{
		Matches:           matches,
		SameProjectParent: sameProjectParent,
		ReadMS:            timing.ReadMS,
		ReadStage:         timing.ReadStage,
	}
}

// readAskRepeatMatchesInTx is the scored read shared by the gate and its historical replay.
// Each bar settles its own list: a decision can cite an ask that only qualifies at a lower bar.
func (s *server) readAskRepeatMatchesInTx(
	ctx context.Context, read nearCopyReadTx,
	project, question string, issueAndParent, visibleProjects []string, caller model.Actor, floor float64,
) (matches []scoredAskRepeat, unreadable bool, decisionDocuments int, err error) {
	askMatches, err := readAskRepeatCandidatesInTx(ctx, read, project, question, issueAndParent, visibleProjects, caller, floor)
	if err != nil {
		return nil, false, 0, err
	}
	decisionMatches, unreadable, decisionDocuments, err := s.readDecisionRepeatCandidatesInTx(
		ctx, read, project, question, visibleProjects, caller, floor,
	)
	if err != nil {
		return nil, unreadable, decisionDocuments, err
	}
	return settleAskRepeatCandidates(askMatches, decisionMatches), unreadable, decisionDocuments, nil
}

// readAskRepeatCandidatesInTx runs the ask check's short-text or scoring statement over answered
// question asks inside the shared near-copy read transaction.
func readAskRepeatCandidatesInTx(
	ctx context.Context,
	read nearCopyReadTx,
	project, question string,
	issueAndParent, visibleProjects []string,
	caller model.Actor,
	floor float64,
) ([]scoredAskRepeat, error) {
	writerVis := refs.VisibilityArg(caller.Recorded())
	everyVis := refs.VisibilityArg(everyReader)
	var (
		rows pgx.Rows
		err  error
	)
	if read.Terms.Short {
		rows, err = read.Tx.Query(ctx, askRepeatEqualLexemesQuery,
			project, question, issueAndParent, visibleProjects, writerVis, everyVis)
	} else {
		rows, err = read.Tx.Query(ctx, askRepeatScoreQuery,
			project, read.Terms.Lexemes, read.Terms.Weights, issueAndParent, visibleProjects, writerVis, floor, everyVis)
	}
	if err != nil {
		return nil, err
	}
	return scanAskRepeatCandidates(rows, project)
}

// scanAskRepeatCandidates decodes answered question ask candidates from askRepeatScoreQuery or
// askRepeatEqualLexemesQuery, applying asks.NodeAnswer.ApplyTo via askAnswerRead so every
// candidate's answer, answerer and time match what the ask reads return.
func scanAskRepeatCandidates(rows pgx.Rows, askProject string) ([]scoredAskRepeat, error) {
	defer rows.Close()
	var results []scoredAskRepeat
	for rows.Next() {
		var (
			id             string
			issueKey       *string
			candProject    string
			artifactSlug   *string
			href           string
			question       string
			rowState       string
			rowAnswer      []byte
			nodeAnswer     []byte
			createdAt      time.Time
			score          float64
			authorReserved bool
		)
		if err := rows.Scan(
			&id, &issueKey, &candProject, &artifactSlug, &href, &question,
			&rowState, &rowAnswer, &nodeAnswer, &createdAt, &score, &authorReserved,
		); err != nil {
			return nil, err
		}
		ask, err := askAnswerRead(id, rowState, rowAnswer, nodeAnswer)
		if err != nil {
			return nil, err
		}
		if ask.State != asks.StateAnswered || ask.Answer == nil {
			continue
		}
		ref := text.Ref{Kind: "ask", ID: id}
		if issueKey != nil {
			ref.IssueKey = *issueKey
		} else {
			ref.Project, ref.Document = candProject, deref(artifactSlug)
		}
		answerLine := ""
		if ask.Answer.Text != nil {
			answerLine = contracts.FirstNonEmptyLine(*ask.Answer.Text)
		}
		if answerLine == "" && len(ask.Answer.Selected) > 0 {
			answerLine = strings.Join(ask.Answer.Selected, ", ")
		}
		results = append(results, scoredAskRepeat{
			Candidate: model.AskRepeatCandidate{
				Kind:       "ask",
				Ref:        refs.AskRef(ref),
				Href:       href,
				Question:   contracts.FirstNonEmptyLine(question),
				Answer:     answerLine,
				AnsweredAt: ask.Answer.At.UTC().Format(time.RFC3339),
				AnsweredBy: ask.Answer.User,
			},
			Score:      score,
			Project:    candProject,
			AskID:      id,
			Restricted: candProject != askProject || authorReserved,
			TieBreak:   createdAt,
		})
	}
	return results, rows.Err()
}

// settleAskRepeatCandidates merges answered ask and recorded decision candidates, orders them best
// score first, drops any decision whose section text names a listed ask (keeping a decision that
// names only an ask the top five leave out), and caps the list at duplicateCandidateLimit (5).
func settleAskRepeatCandidates(askMatches, decisionMatches []scoredAskRepeat) []scoredAskRepeat {
	combined := make([]scoredAskRepeat, 0, len(askMatches)+len(decisionMatches))
	combined = append(combined, askMatches...)
	combined = append(combined, decisionMatches...)
	if len(combined) == 0 {
		return nil
	}
	slices.SortFunc(combined, func(a, b scoredAskRepeat) int {
		if c := cmp.Compare(b.Score, a.Score); c != 0 {
			return c
		}
		if a.TieBreak.After(b.TieBreak) {
			return -1
		}
		if a.TieBreak.Before(b.TieBreak) {
			return 1
		}
		if c := cmp.Compare(a.Candidate.Ref, b.Candidate.Ref); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Candidate.Heading, b.Candidate.Heading); c != 0 {
			return c
		}
		return cmp.Compare(a.Candidate.Occurrence, b.Candidate.Occurrence)
	})

	listed := make([]scoredAskRepeat, 0, min(len(combined), duplicateCandidateLimit))
	listedAsks := make(map[string]bool, duplicateCandidateLimit)
	for _, candidate := range combined {
		if len(listed) >= duplicateCandidateLimit {
			break
		}
		if candidate.Candidate.Kind == "decision" {
			if slices.ContainsFunc(candidate.CitedAsks, func(id string) bool { return listedAsks[id] }) {
				continue
			}
			listed = append(listed, candidate)
			continue
		}
		listedAsks[candidate.AskID] = true
		listed = slices.DeleteFunc(listed, func(existing scoredAskRepeat) bool {
			return existing.Candidate.Kind == "decision" && slices.Contains(existing.CitedAsks, candidate.AskID)
		})
		listed = append(listed, candidate)
	}
	return listed
}

// askNearCopyRowCandidates splits scored repeat matches into the unrestricted candidates written
// to near_copy_checks.candidates and the restricted candidates written to
// near_copy_checks.restricted_candidates.
func askNearCopyRowCandidates(matches []scoredAskRepeat) ([]model.NearCopyCheckCandidate, []storedRestrictedCandidate) {
	unrestricted := make([]model.NearCopyCheckCandidate, 0, len(matches))
	restricted := make([]storedRestrictedCandidate, 0)
	for _, match := range matches {
		title := match.Candidate.Question
		if match.Candidate.Kind == "decision" {
			title = match.Candidate.Heading
		}
		entry := model.NearCopyCheckCandidate{
			Key:        match.Candidate.Ref,
			Title:      title,
			Score:      match.Score,
			Kind:       match.Candidate.Kind,
			Occurrence: match.Candidate.Occurrence,
		}
		if match.Restricted {
			entry.Project = match.Project
			restricted = append(restricted, storedRestrictedCandidate{
				NearCopyCheckCandidate: entry,
				Blocks:                 match.RestrictedBlocks,
			})
			continue
		}
		unrestricted = append(unrestricted, entry)
	}
	return unrestricted, restricted
}

// askRepeatWireCandidates extracts the wire AskRepeatCandidate slice for a 409 POSSIBLE_REPEAT
// response.
func askRepeatWireCandidates(matches []scoredAskRepeat) []model.AskRepeatCandidate {
	out := make([]model.AskRepeatCandidate, len(matches))
	for i, match := range matches {
		out[i] = match.Candidate
	}
	return out
}

// askRepeatErrorText formats the raw error string of a 409 POSSIBLE_REPEAT refusal: each matched
// candidate (its reference, when answered/decided and by whom, first line of the answer, or for a
// decision its heading and occurrence where the version holds that heading more than once) and the
// literal `dispatch ask --force` step, so a dispatch command built before this change still shows
// every match and how to proceed.
func askRepeatErrorText(matches []scoredAskRepeat) string {
	headingCounts := make(map[[2]string]int, len(matches))
	for _, match := range matches {
		if match.Candidate.Kind == "decision" {
			headingCounts[[2]string{match.Candidate.Ref, match.Candidate.Heading}]++
		}
	}
	var b strings.Builder
	b.WriteString("question likely repeats an earlier answer or decision:")
	for _, match := range matches {
		c := match.Candidate
		b.WriteString("\n- ")
		b.WriteString(c.Ref)
		if c.Kind == "decision" {
			b.WriteString(" (")
			b.WriteString(c.Heading)
			if match.DuplicateHeading || c.Occurrence > 0 || headingCounts[[2]string{c.Ref, c.Heading}] > 1 {
				fmt.Fprintf(&b, ", occurrence %d", c.Occurrence)
			}
			if c.AnsweredAt != "" {
				b.WriteString(", decided ")
				b.WriteString(c.AnsweredAt)
			}
			b.WriteString(")")
			continue
		}
		b.WriteString(" (answered ")
		b.WriteString(c.AnsweredAt)
		if c.AnsweredBy != "" {
			b.WriteString(" by ")
			b.WriteString(c.AnsweredBy)
		}
		b.WriteString(")")
		if c.Answer != "" {
			b.WriteString(": ")
			b.WriteString(c.Answer)
		}
	}
	b.WriteString("\nRead each; if none settles your question, ask again with dispatch ask --force.")
	return b.String()
}

// askRepeatNotMadeNote is advice.suggestions.near_copy_check for an ask whose repeat check did not
// answer.
func (s *server) askRepeatNotMadeNote(reason string) string {
	if reason == nearCopyNotMadeFailed {
		return "the repeat check before this ask failed, so it was not checked against earlier answers and decisions"
	}
	return fmt.Sprintf(
		"the repeat check before this ask did not answer in %s, so it was not checked against earlier answers and decisions",
		s.duplicateGateBound(),
	)
}

// askRepeatUnrecordedNote is advice.suggestions.near_copy_check when the repeat check found a
// match but its refusal row could not be recorded: it names the first unrestricted candidate, or,
// where every match is restricted, says that the refusal found a match it does not name so the
// stored create answer carries no restricted match.
func askRepeatUnrecordedNote(matches []scoredAskRepeat) string {
	for _, match := range matches {
		if !match.Restricted {
			return fmt.Sprintf(
				"the repeat check found a match (%s), but the refusal could not be recorded, so this ask went in",
				match.Candidate.Ref,
			)
		}
	}
	return "the repeat check found a match that this note does not name, and the refusal could not be recorded, so this ask went in"
}

// askOwnerProject reads the project key of owner without taking a lock, for running the ask repeat
// check before opening the owner transaction.
func (s *server) askOwnerProject(ctx context.Context, q queryer, owner owner) (string, error) {
	if owner.IssueKey != nil {
		var project string
		if err := q.QueryRow(ctx, `select project_key from issues where key = $1`, *owner.IssueKey).Scan(&project); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return "", errorf(apicode.IssueNotFound, "issue not found")
			}
			return "", err
		}
		return project, nil
	}
	if owner.ArtifactID != nil {
		var project string
		if err := q.QueryRow(ctx, `select project_key from artifacts where id = $1 and issue_key is null`, *owner.ArtifactID).Scan(&project); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return "", errorf(apicode.ArtifactNotFound, "artifact not found")
			}
			return "", err
		}
		return project, nil
	}
	return "", ownerInvalid()
}

// queueNearCopyCheck queues nearCopyCheckInsert on ledger so the ask row and its near_copy_checks
// row commit atomically in the write phase's batch (and a row that cannot be written rolls the ask
// back and answers 500).
func (s *server) queueNearCopyCheck(ledger *docs.Ledger, row nearCopyCheckRow, check *nearCopyCheck) error {
	args, err := s.nearCopyCheckInsertArgs(row, check)
	if err != nil {
		return err
	}
	return ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("near_copy_checks", nearCopyCheckInsert, args...).QueryRow(func(r pgx.Row) error {
			var written string
			if err := r.Scan(&written); err != nil {
				return fmt.Errorf("write near_copy_checks row %s: %w", row.id, err)
			}
			return nil
		})
		return nil
	})
}

// loadAskForced reads an ask's `forced` record for GET /api/v1/asks/{id} and GET /api/v2/asks/{id}:
// the `forced` field of the ask's identity event (openedEventID, from events.OpenedEventIDs, never
// a later ask.opened such as an issue's reopening appends), joined with any restricted candidates
// on the ask's forced near_copy_checks row that caller may read.
func (s *server) loadAskForced(
	ctx context.Context, q queryer, caller model.Actor, askID string, openedEventID int64,
) (*model.ForcedAsk, error) {
	if openedEventID == 0 {
		return nil, nil
	}
	var rawForced []byte
	if err := q.QueryRow(ctx, `select payload->'forced' from events where id = $1`, openedEventID).Scan(&rawForced); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if len(rawForced) == 0 || string(rawForced) == "null" {
		return nil, nil
	}
	var forced model.ForcedAsk
	if err := json.Unmarshal(rawForced, &forced); err != nil {
		return nil, fmt.Errorf("decode forced record of ask %s: %w", askID, err)
	}
	if forced.Past == nil {
		forced.Past = []model.ForcedMatch{}
	}
	if forced.NotMade {
		return &forced, nil
	}
	var rawRestricted []byte
	err := q.QueryRow(ctx, `
		select restricted_candidates
		  from near_copy_checks
		 where kind = 'ask' and ask_id = $1::uuid and outcome = 'forced'
		 order by created_at desc
		 limit 1
	`, askID).Scan(&rawRestricted)
	if errors.Is(err, pgx.ErrNoRows) {
		return &forced, nil
	}
	if err != nil {
		return nil, err
	}
	visible, err := visibleRestrictedCandidatesJSON(ctx, q, caller, rawRestricted)
	if err != nil {
		return nil, err
	}
	for _, candidate := range visible {
		match := model.ForcedMatch{
			Kind: candidate.Kind,
			Ref:  candidate.Key,
		}
		if candidate.Kind == "decision" {
			match.Heading = candidate.Title
			match.Occurrence = candidate.Occurrence
		}
		forced.Past = append(forced.Past, match)
	}
	return &forced, nil
}
