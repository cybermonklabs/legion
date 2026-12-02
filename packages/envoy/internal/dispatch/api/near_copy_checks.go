package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The record of every answer the near-copy gate gives a create. Before it only a create forced
// past a refusal left a trace, its `forced` record on the issue.created event (nearCopyOutcome.
// Forced): a refused create wrote nothing anywhere, and no create kept the scores the gate read,
// so how often the live gate refuses a create that is no copy, or lets a copy in, could not be
// counted on the creates it actually scored. A near_copy_checks row is one answer, read back
// through GET /api/v1/near-copy-checks and GET /api/v1/near-copy-checks/{id}, and through GET
// /api/v2/projects/{key}/near-copy-checks and GET /api/v2/near-copy-checks/{id}.

// The row kinds near_copy_checks.kind holds: one for an issue create and one for an agent
// session's ask create.
const (
	nearCopyKindIssue = "issue"
	nearCopyKindAsk   = "ask"
)

// The outcomes near_copy_checks.outcome holds, one for each state runNearCopyGate or
// runAskRepeatGate settles.
const (
	nearCopyRefused = "refused"
	nearCopyForced  = "forced"
	nearCopyNudged  = "nudged"
	nearCopyPassed  = "passed"
	nearCopyNotMade = "not_made"
)

// The reasons near_copy_checks.reason gives for a check not made: why the gate's read did not
// answer (duplicateGateResult.NotMade), or that it found a near copy whose refusal could not be
// recorded (nearCopyOutcome.unrecorded).
const (
	nearCopyNotMadeBound      = "bound"
	nearCopyNotMadeFailed     = "failed"
	nearCopyNotMadeUnrecorded = "unrecorded"
)

// The steps of the gate's read (runNearCopyRead), as near_copy_checks.read_stage records the one a
// read was in when it ended (duplicateGateResult.ReadStage): taking a pool connection and opening
// the read transaction with its statement_timeout, picking the new text's rarest words, reading
// the lexemes the project's issue keys give, scoring candidates, and reading decision sections for
// an ask check.
const (
	nearCopyStageConnect   = "connect"
	nearCopyStageTerms     = "terms"
	nearCopyStageKeys      = "keys"
	nearCopyStageScore     = "score"
	nearCopyStageDecisions = "decisions"
)

// nearCopyRecordTimeout bounds the first attempt of each write recordNearCopyRefusal and
// recordNearCopyCheck make: a refusal's row, and the row of a create after its commit. Such a row
// is written on a context of its own, so a create whose client has gone still leaves its record,
// and the bound keeps a write that cannot land from holding the answer up longer than this. A
// create's row the bound ends is tried once more in the background (retryRecord); a refusal's is
// not, since the create it answers goes in as unrecorded instead. The row of a create let in as
// unrecorded is written in the create's transaction, on the request's context, and lands or fails
// with it.
const nearCopyRecordTimeout = time.Second

// nearCopyChecksPageMax is the most rows one page of GET /api/v1/near-copy-checks and of GET
// /api/v2/projects/{key}/near-copy-checks holds, and how many it holds when ?limit= is absent. A
// page row carries no spec (GET /api/v1/near-copy-checks/{id} and GET /api/v2/near-copy-checks/{id}
// read one), so its size is bounded by the title's cap and five candidates, never by what a create
// sent.
const nearCopyChecksPageMax = 1000

// nearCopyCheck is the gate's answer for one create as its near_copy_checks row records it,
// settled by runNearCopyGate beside everything else the gate decides, so the record cannot
// disagree with the 409 or the issue.created event.
type nearCopyCheck struct {
	outcome string
	// reason is duplicateGateResult.NotMade for a check not made, and empty otherwise.
	reason     string
	force      bool
	candidates []scoredDuplicate
	// readMS and readStage are duplicateGateResult.ReadMS and ReadStage: how long the gate's read
	// took and the step it ended in. Every check runNearCopyGate settles holds both.
	readMS    *int
	readStage string
}

// storedRestrictedCandidate is one entry of near_copy_checks.restricted_candidates as stored in
// Postgres: the wire candidate plus any reserved block node addresses (`<ref_key>#<block_id>`)
// that a decision match drew on, stripped before the wire model is answered so every read checks
// both project visibility and refs.VisibleKind on each underlying node.
type storedRestrictedCandidate struct {
	model.NearCopyCheckCandidate
	Blocks []string `json:"blocks,omitempty"`
}

// nearCopyCheckRow is one near_copy_checks row to write: the create the gate answered, with the
// candidates the gate read, which no outcome after the gate changes (nearCopyOutcome.unrecorded
// keeps them). The rest of the gate's answer, nearCopyOutcome.Check, is passed beside it to each
// write, so it has one place.
type nearCopyCheckRow struct {
	// id is chosen before the row's first write (newNearCopyRowID), so the row a create let in past
	// an unconfirmed refusal writes in its transaction lands on that refusal's row if it exists.
	id      string
	kind    string
	project string
	actor   model.Actor
	title   string
	spec    string
	parent  string
	// issue is the key the create wrote (or the ask's issue on a written issue ask), empty for a
	// refused create or a project-document ask.
	issue string
	// ask is the ask id the create wrote, empty on an issue row and for a refused ask.
	ask string
	// artifact is the document id of a project-document ask, empty otherwise.
	artifact string
	// specSHA256 is spec's hex sha256 and candidates / restricted the JSON of the candidates the
	// gate read, worked out once when the row is built, before the create's transaction opens, so
	// the write in that transaction only binds them; encodeErr is why the candidates could not be
	// encoded, which each write answers instead of writing.
	specSHA256  string
	candidates  []byte
	restricted  []byte
	refuseScore float64
	nudgeScore  float64
	encodeErr   error
}

// newNearCopyCheckRow is the row of an issue create that sent title, spec and parent to project as
// actor, under id, whose gate answered check.
func newNearCopyCheckRow(id, project string, actor model.Actor, title, spec, parent string, check *nearCopyCheck) nearCopyCheckRow {
	candidates := make([]model.NearCopyCheckCandidate, 0, len(check.candidates))
	for _, candidate := range check.candidates {
		candidates = append(candidates, model.NearCopyCheckCandidate{
			Key: candidate.Key, Title: candidate.Title, Score: candidate.Score,
		})
	}
	encoded, err := encodeJSON(candidates)
	sum := sha256.Sum256([]byte(spec))
	return nearCopyCheckRow{
		id: id, kind: nearCopyKindIssue, project: project, actor: actor, title: title, spec: spec, parent: parent,
		specSHA256: hex.EncodeToString(sum[:]), candidates: encoded, restricted: []byte("[]"),
		refuseScore: duplicateRefuseScore, nudgeScore: duplicateNudgeScore, encodeErr: err,
	}
}

// newAskNearCopyCheckRow is the row of an agent session's ask create that sent question to project
// as actor, under id. parent is non-empty only when the parent issue is in project (never another
// project); issue is empty for a refused ask or a project-document ask; artifact is set for a
// project-document ask; ask is empty on a refusal and set on the row before writing a created ask's
// record.
func newAskNearCopyCheckRow(
	id, project string,
	actor model.Actor,
	question, parent, issue, artifact string,
	candidates []model.NearCopyCheckCandidate,
	restricted []storedRestrictedCandidate,
	refuseScore float64,
) nearCopyCheckRow {
	if candidates == nil {
		candidates = []model.NearCopyCheckCandidate{}
	}
	if restricted == nil {
		restricted = []storedRestrictedCandidate{}
	}
	encodedCandidates, err := encodeJSON(candidates)
	var encodedRestricted []byte
	if err == nil {
		encodedRestricted, err = encodeJSON(restricted)
	}
	sum := sha256.Sum256(nil)
	return nearCopyCheckRow{
		id: id, kind: nearCopyKindAsk, project: project, actor: actor, title: question, parent: parent,
		issue: issue, artifact: artifact, specSHA256: hex.EncodeToString(sum[:]),
		candidates: encodedCandidates, restricted: encodedRestricted,
		refuseScore: refuseScore, nudgeScore: 0, encodeErr: err,
	}
}

// nearCopyCheckInsert writes one row under the id its create chose and answers that id when the
// row landed. A refused row already under that id is a refusal whose insert landed though the
// server never read its answer, so the create went in instead: the row of that create takes its
// place, in the create's own transaction, and one answer never leaves both a refused row and an
// issue or ask. Only a refused row is ever replaced, and only by another outcome, so a write that
// finds any other row under its id changes nothing and answers no row.
const nearCopyCheckInsert = `
	insert into near_copy_checks
		(id, kind, project_key, actor_kind, actor_id, outcome, reason, force, title, spec, spec_sha256,
		 parent_key, issue_key, ask_id, artifact_id, candidates, restricted_candidates,
		 refuse_score, nudge_score, build_commit, read_ms, read_stage)
	values ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14::uuid, $15::uuid, $16, $17, $18, $19, $20, $21, $22)
	on conflict (id) do update
	   set outcome = excluded.outcome, reason = excluded.reason, spec = excluded.spec,
	       issue_key = excluded.issue_key, ask_id = excluded.ask_id, artifact_id = excluded.artifact_id,
	       candidates = excluded.candidates, restricted_candidates = excluded.restricted_candidates
	 where near_copy_checks.outcome = 'refused' and excluded.outcome <> 'refused'
	returning id::text
`

// newNearCopyRowID is the id of one create's near_copy_checks row, chosen before its first write.
func (s *server) newNearCopyRowID() string {
	if s.nearCopyRowID != nil {
		return s.nearCopyRowID()
	}
	return uuid.NewString()
}

// nearCopyCheckInsertArgs returns the bound parameters for nearCopyCheckInsert, shared by
// writeNearCopyCheck and any transactional ledger queue that inserts the row with its create.
func (s *server) nearCopyCheckInsertArgs(row nearCopyCheckRow, check *nearCopyCheck) ([]any, error) {
	if row.encodeErr != nil {
		return nil, row.encodeErr
	}
	kind := cmp.Or(row.kind, nearCopyKindIssue)
	// A refused issue create keeps its spec here, since no issue holds it; every other row's issue
	// does, and an ask row always holds spec null.
	var spec any
	if kind == nearCopyKindIssue && check.outcome == nearCopyRefused {
		spec = row.spec
	}
	candidates := row.candidates
	if len(candidates) == 0 {
		candidates = []byte("[]")
	}
	restricted := row.restricted
	if len(restricted) == 0 {
		restricted = []byte("[]")
	}
	refuseScore, nudgeScore := row.refuseScore, row.nudgeScore
	if kind == nearCopyKindIssue && refuseScore == 0 && nudgeScore == 0 {
		refuseScore, nudgeScore = duplicateRefuseScore, duplicateNudgeScore
	}
	return []any{
		row.id, kind, row.project, row.actor.Kind, row.actor.ID, check.outcome, nullableText(check.reason),
		check.force, row.title, spec, row.specSHA256, nullableText(row.parent),
		nullableText(row.issue), nullableText(row.ask), nullableText(row.artifact),
		candidates, restricted, refuseScore, nudgeScore,
		nullableText(s.deps.BuildCommit), check.readMS, nullableText(check.readStage),
	}, nil
}

// writeNearCopyCheck writes the row of check, the gate's answer, for the create row through q, the
// pool or the create's transaction, and errs unless the row is known to have landed. An insert
// that answers no row found another row under its id (nearCopyCheckInsert): it landed when that
// row is this very answer, an earlier attempt of this write that landed unseen (retryRecord says
// how one can), and any other answer under the id is an error.
func (s *server) writeNearCopyCheck(ctx context.Context, q queryer, row nearCopyCheckRow, check *nearCopyCheck) error {
	args, err := s.nearCopyCheckInsertArgs(row, check)
	if err != nil {
		return err
	}
	var written string
	err = q.QueryRow(ctx, nearCopyCheckInsert, args...).Scan(&written)
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var outcome string
	var reason, issue, ask *string
	if err := q.QueryRow(ctx, `
		select outcome, reason, issue_key, ask_id::text from near_copy_checks where id = $1::uuid
	`, row.id).Scan(&outcome, &reason, &issue, &ask); err != nil {
		return fmt.Errorf("near_copy_checks row %s took no write and could not be read back: %w", row.id, err)
	}
	if outcome != check.outcome || deref(reason) != check.reason || deref(issue) != row.issue || deref(ask) != row.ask {
		return fmt.Errorf("near_copy_checks row %s already holds another answer (%s)", row.id, outcome)
	}
	return nil
}

// recordNearCopyRefusal writes the row of a refusal, check, on a bounded context of its own, and
// reports whether it is known to have landed. createIssueFrom and openAsk answer a refusal only
// when it has, so every refusal has its row; otherwise they let the create in as unrecorded and
// write that create's row in its own transaction (writeNearCopyCheck), which replaces the refused
// row if the refusal's insert landed after all.
func (s *server) recordNearCopyRefusal(ctx context.Context, row nearCopyCheckRow, check *nearCopyCheck) bool {
	ctx, cancel := s.clock().WithTimeout(context.WithoutCancel(ctx), nearCopyRecordTimeout)
	defer cancel()
	if err := s.writeNearCopyCheck(ctx, s.deps.Store.Pool, row, check); err != nil {
		slog.Warn("dispatch: the near-copy refusal's record was not written, so the create goes in unrecorded",
			"project", row.project, "id", row.id, "error", err)
		return false
	}
	return true
}

// recordNearCopyCheck writes the row of a create that went in, after its commit, on a bounded
// context of its own; a create the gate never ran for (check nil) has no row. The create is
// written by then and its answer waits for this write, so a first attempt that cannot land in
// nearCopyRecordTimeout for a reason a retry can cure, such as a migration's lock on a table its
// foreign keys name, is tried once more in the background (retryRecord), and a row that still
// cannot be written is only logged.
func (s *server) recordNearCopyCheck(ctx context.Context, row nearCopyCheckRow, check *nearCopyCheck) {
	if check == nil {
		return
	}
	write := func(ctx context.Context) error { return s.writeNearCopyCheck(ctx, s.deps.Store.Pool, row, check) }
	first, cancel := s.clock().WithTimeout(context.WithoutCancel(ctx), nearCopyRecordTimeout)
	err := write(first)
	cancel()
	if err == nil {
		return
	}
	s.retryRecord(err, write, "dispatch: the near-copy check's record was not written",
		"project", row.project, "outcome", check.outcome, "issue", row.issue, "id", row.id)
}

// nearCopyCheckColumns are a row's columns as scanNearCopyCheck reads them, but for its spec,
// which each query selects last: the row's own for GET /api/v1/near-copy-checks/{id} and GET
// /api/v2/near-copy-checks/{id} (readNearCopyCheck), and null for a page, which carries no spec.
const nearCopyCheckColumns = `id::text, created_at, project_key, kind, actor_kind, actor_id, outcome, reason,
       force, title, spec_sha256, parent_key, issue_key, ask_id::text, artifact_id::text, candidates,
       restricted_candidates, refuse_score, nudge_score, build_commit, read_ms, read_stage`

// nearCopyChecksPageQuery reads one page of a project's rows ($1), within [$2, $3) when given,
// after the row whose created_at and id are $4 and $5 when given, oldest first, at most $6.
const nearCopyChecksPageQuery = `
select ` + nearCopyCheckColumns + `, null::text
  from near_copy_checks
 where project_key = $1
   and ($2::timestamptz is null or created_at >= $2)
   and ($3::timestamptz is null or created_at < $3)
   and ($4::timestamptz is null or (created_at, id) > ($4, $5::uuid))
 order by created_at, id
 limit $6`

// scannedNearCopyCheck holds one scanned row before its restricted_candidates have been filtered
// to what the request's caller may read.
type scannedNearCopyCheck struct {
	check      model.NearCopyCheck
	restricted []storedRestrictedCandidate
}

// scanNearCopyCheck reads one row a query of nearCopyCheckColumns and a spec selects into check,
// returning its raw restricted_candidates beside it for visibility filtering.
func scanNearCopyCheck(row pgx.Row, check *model.NearCopyCheck) ([]storedRestrictedCandidate, error) {
	var restricted []storedRestrictedCandidate
	if err := row.Scan(
		&check.ID, &check.CreatedAt, &check.Project, &check.Kind, &check.ActorKind, &check.ActorID,
		&check.Outcome, &check.Reason, &check.Force, &check.Title, &check.SpecSHA256,
		&check.Parent, &check.Issue, &check.Ask, &check.Artifact, &check.Candidates,
		&restricted, &check.RefuseScore, &check.NudgeScore,
		&check.BuildCommit, &check.ReadMS, &check.ReadStage, &check.Spec,
	); err != nil {
		return nil, err
	}
	if check.Candidates == nil {
		check.Candidates = []model.NearCopyCheckCandidate{}
	}
	check.RestrictedCandidates = []model.NearCopyCheckCandidate{}
	return restricted, nil
}

// authenticatedActor resolves the request's caller with its credential (for access.Resolve and
// refs.VisibilityArg) and writes the authentication refusal when none resolves.
func (s *server) authenticatedActor(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, false
	}
	return actor, true
}

type restrictedNodeKey struct {
	kind    string
	address string
}

// restrictedNodeVisibilityQuery evaluates refs.VisibleKind for a batch of (kind, address) pairs
// in one round trip against the acting reader's credential ($3, refs.VisibilityArg).
var restrictedNodeVisibilityQuery = `
select t.kind, t.address,
       case t.kind
         when 'ask'      then ` + refs.VisibleKind("ask", "t.address", "$3") + `
         when 'issue'    then ` + refs.VisibleKind("issue", "t.address", "$3") + `
         when 'artifact' then ` + refs.VisibleKind("artifact", "t.address", "$3") + `
         when 'block'    then ` + refs.VisibleKind("block", "t.address", "$3") + `
         else false
       end as visible
  from unnest($1::text[], $2::text[]) as t(kind, address)
`

// restrictedCandidateNodes returns the graph_nodes (kind, address) pairs that must all be visible
// via refs.VisibleKind for a reader to see candidate. ok is false for any candidate whose kind or
// dispatch:// reference cannot be resolved, failing closed.
func restrictedCandidateNodes(candidate storedRestrictedCandidate) ([]restrictedNodeKey, bool) {
	ref, ok := text.ParseRef(candidate.Key, text.Origins{})
	if !ok {
		return nil, false
	}
	switch candidate.Kind {
	case "ask":
		if ref.Kind != "ask" || ref.ID == "" {
			return nil, false
		}
		nodes := []restrictedNodeKey{{kind: "ask", address: ref.ID}}
		if ref.IssueKey != "" {
			nodes = append(nodes, restrictedNodeKey{kind: "issue", address: ref.IssueKey})
		}
		if ref.Document != "" && ref.Project != "" {
			nodes = append(nodes, restrictedNodeKey{kind: "artifact", address: ref.Project + "/" + ref.Document})
		}
		return nodes, true
	case "decision":
		owner := cmp.Or(ref.IssueKey, ref.Project)
		if ref.Kind != "artifact" || ref.ID == "" || owner == "" {
			return nil, false
		}
		refKey := owner + "/" + ref.ID
		nodes := []restrictedNodeKey{{kind: "artifact", address: refKey}}
		if ref.IssueKey != "" {
			nodes = append(nodes, restrictedNodeKey{kind: "issue", address: ref.IssueKey})
		}
		for _, block := range candidate.Blocks {
			if block == "" {
				continue
			}
			addr := block
			if !strings.Contains(addr, "#") {
				addr = refKey + "#" + addr
			}
			nodes = append(nodes, restrictedNodeKey{kind: "block", address: addr})
		}
		return nodes, true
	default:
		return nil, false
	}
}

// filterRestrictedCandidatesFor filters a slice of stored restricted candidates slices (one per
// row) to those the caller actor may read: both project visibility (access.Resolve) and item/node
// visibility (refs.VisibleKind). Rows whose restricted list is empty cost zero queries.
func filterRestrictedCandidatesFor(
	ctx context.Context,
	q queryer,
	actor model.Actor,
	lists [][]storedRestrictedCandidate,
) ([][]model.NearCopyCheckCandidate, error) {
	result := make([][]model.NearCopyCheckCandidate, len(lists))
	anyRestricted := false
	for i, list := range lists {
		result[i] = []model.NearCopyCheckCandidate{}
		if len(list) > 0 {
			anyRestricted = true
		}
	}
	if !anyRestricted {
		return result, nil
	}
	viewer, err := access.Resolve(ctx, q, actor)
	if err != nil {
		return nil, err
	}
	seesProject := make(map[string]bool, len(viewer.Sees))
	for _, project := range viewer.Sees {
		seesProject[project] = true
	}

	type resolvedEntry struct {
		candidate model.NearCopyCheckCandidate
		nodes     []restrictedNodeKey
	}
	perRow := make([][]resolvedEntry, len(lists))
	nodeSeen := map[restrictedNodeKey]bool{}
	var kinds, addresses []string
	for i, list := range lists {
		for _, entry := range list {
			if entry.Project == "" || !seesProject[entry.Project] {
				continue
			}
			nodes, ok := restrictedCandidateNodes(entry)
			if !ok {
				continue
			}
			perRow[i] = append(perRow[i], resolvedEntry{
				candidate: entry.NearCopyCheckCandidate,
				nodes:     nodes,
			})
			for _, node := range nodes {
				if !nodeSeen[node] {
					nodeSeen[node] = true
					kinds = append(kinds, node.kind)
					addresses = append(addresses, node.address)
				}
			}
		}
	}
	if len(kinds) == 0 {
		return result, nil
	}
	visibleNodes := make(map[restrictedNodeKey]bool, len(kinds))
	rows, err := q.Query(ctx, restrictedNodeVisibilityQuery, kinds, addresses, refs.VisibilityArg(actor.Recorded()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key restrictedNodeKey
		var visible bool
		if err := rows.Scan(&key.kind, &key.address, &visible); err != nil {
			return nil, err
		}
		visibleNodes[key] = visible
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, entries := range perRow {
		for _, entry := range entries {
			allVisible := true
			for _, node := range entry.nodes {
				if !visibleNodes[node] {
					allVisible = false
					break
				}
			}
			if allVisible {
				result[i] = append(result[i], entry.candidate)
			}
		}
	}
	return result, nil
}

// filterScannedNearCopyChecks resolves restricted_candidates visibility across scanned rows and
// returns the wire models with restricted_candidates filtered to what actor may read.
func filterScannedNearCopyChecks(
	ctx context.Context,
	q queryer,
	actor model.Actor,
	scanned []scannedNearCopyCheck,
) ([]model.NearCopyCheck, error) {
	lists := make([][]storedRestrictedCandidate, len(scanned))
	for i := range scanned {
		lists[i] = scanned[i].restricted
	}
	filtered, err := filterRestrictedCandidatesFor(ctx, q, actor, lists)
	if err != nil {
		return nil, err
	}
	checks := make([]model.NearCopyCheck, len(scanned))
	for i := range scanned {
		check := scanned[i].check
		check.RestrictedCandidates = filtered[i]
		checks[i] = check
	}
	return checks, nil
}

// visibleRestrictedCandidatesJSON filters a raw restricted_candidates JSONB payload (as read from
// near_copy_checks for an ask read's forced field) to what actor may read.
func visibleRestrictedCandidatesJSON(
	ctx context.Context,
	q queryer,
	actor model.Actor,
	raw []byte,
) ([]model.NearCopyCheckCandidate, error) {
	if len(raw) == 0 {
		return []model.NearCopyCheckCandidate{}, nil
	}
	var stored []storedRestrictedCandidate
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, err
	}
	filtered, err := filterRestrictedCandidatesFor(ctx, q, actor, [][]storedRestrictedCandidate{stored})
	if err != nil {
		return nil, err
	}
	return filtered[0], nil
}

// getNearCopyChecks answers GET /api/v1/near-copy-checks: model.NearCopyChecksPage, the rows of
// ?project= recorded within [from, to), oldest first, at most ?limit= of them, after the row
// ?after= names. It reads one more row than the page holds to know whether another page follows.
func (s *server) getNearCopyChecks(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.authenticatedActor(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	page := model.NearCopyChecksPage{
		Project: strings.TrimSpace(query.Get("project")),
		Checks:  []model.NearCopyCheck{},
	}
	if !projectKeyPattern.MatchString(page.Project) {
		writeError(w, r, apicode.InvalidProject, projectKeyProblem("project", page.Project))
		return
	}
	from, to, err := parseOptionalWindow(query)
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	page.From, page.To = from, to
	limit, err := parseEventLimit(query.Get("limit"), nearCopyChecksPageMax)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var afterAt *time.Time
	var afterID *string
	if raw := strings.TrimSpace(query.Get("after")); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("after %q is not a near-copy check id", raw))
			return
		}
		id := parsed.String()
		var at time.Time
		err = pool.QueryRow(r.Context(), `
			select created_at from near_copy_checks where id = $1::uuid and project_key = $2
		`, id, page.Project).Scan(&at)
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, r, apicode.InvalidQuery,
				fmt.Sprintf("after %s is no near-copy check of project %s", raw, page.Project))
			return
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		afterAt, afterID = &at, &id
	}
	rows, err := pool.Query(r.Context(), nearCopyChecksPageQuery,
		page.Project, page.From, page.To, afterAt, afterID, limit+1)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	var scanned []scannedNearCopyCheck
	for rows.Next() {
		var check model.NearCopyCheck
		restricted, err := scanNearCopyCheck(rows, &check)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		scanned = append(scanned, scannedNearCopyCheck{check: check, restricted: restricted})
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	hasMore := len(scanned) > limit
	if hasMore {
		scanned = scanned[:limit]
	}
	checks, err := filterScannedNearCopyChecks(r.Context(), pool, actor, scanned)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	page.Checks = checks
	if hasMore {
		next := page.Checks[limit-1].ID
		page.NextAfter = &next
	}
	WriteJSON(w, http.StatusOK, page)
}

// getNearCopyCheck answers GET /api/v1/near-copy-checks/{id}: the one row of that id, a refused
// issue row with the spec it refused, or 404 NEAR_COPY_CHECK_NOT_FOUND.
func (s *server) getNearCopyCheck(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.authenticatedActor(w, r)
	if !ok {
		return
	}
	if !requireUUIDPath(w, r, "near_copy_check", apicode.NearCopyCheckIDInput) {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	id := r.PathValue("id")
	check, err := readNearCopyCheckFor(r.Context(), pool, actor, id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.NearCopyCheckNotFound, "near-copy check "+id+" not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, check)
}

// readNearCopyCheck reads the one row of the uuid id with its spec and raw restricted_candidates,
// or pgx.ErrNoRows where no row has that id.
func readNearCopyCheck(ctx context.Context, q queryer, id string) (scannedNearCopyCheck, error) {
	var check model.NearCopyCheck
	restricted, err := scanNearCopyCheck(q.QueryRow(ctx, `
		select `+nearCopyCheckColumns+`, spec from near_copy_checks where id = $1::uuid
	`, id), &check)
	return scannedNearCopyCheck{check: check, restricted: restricted}, err
}

// readNearCopyCheckFor reads the one row of the uuid id with its spec and filters its
// restricted_candidates to what actor may read.
func readNearCopyCheckFor(ctx context.Context, q queryer, actor model.Actor, id string) (model.NearCopyCheck, error) {
	scanned, err := readNearCopyCheck(ctx, q, id)
	if err != nil {
		return model.NearCopyCheck{}, err
	}
	checks, err := filterScannedNearCopyChecks(ctx, q, actor, []scannedNearCopyCheck{scanned})
	if err != nil {
		return model.NearCopyCheck{}, err
	}
	return checks[0], nil
}
