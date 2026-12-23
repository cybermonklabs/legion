//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type actRowCaseRecord struct {
	ProjectKey       string
	IssueKey         string
	PrimaryDocID     string
	ArtifactID       string
	AskID            string
	CommentID        string
	MessageID        string
	AgentTokenID     string
	CreatedTokenName string
	NodeID           string
	NodeAddress      string
	DecisionBlockID  string
	BroadcastBody    string
	BroadcastID      string
	MessageBody      string
	DefinitionDocID  string
	DefinitionID     string
	MarkKind         string
	MarkTargetID     string
	// AgentTokenSecret is the secret the mint of AgentTokenID answered, the witness of which
	// row's prefix and hash are that token's (actRowBindSeededTokenSecret).
	AgentTokenSecret string
	// ArtifactEventID is the events.id of the artifact.created event the upload that seeded
	// ArtifactID appended, the cause that document's graph node names until the request writes it
	// (actRowSeedEmptyIssueDoc).
	ArtifactEventID string
	// SeedTimes is each time a row the case seeded held right after its seed, keyed table.column
	// (actRowNoteSeedTimes).
	SeedTimes map[string]time.Time
	// AgentPins is the person's pins as the case's exchange hook (actRowAgentPinHook) read them on
	// the side's own stack right after the exchange whose answer the binder binds: every form of a
	// stack pins the one row of the person's broker session, so a read when the comparison runs
	// finds a later form's pin.
	AgentPins actRowAgentPins
	// TokenRows is the person's token rows as the case's exchange hook (actRowTokenRowsHook) read
	// them on the side's own stack right after the exchange whose answer the binder binds: a later
	// request with the person's token can stamp a token's last_used_at again, so a read when the
	// comparison runs finds a later stamp than the answer's.
	TokenRows actRowTokenRows
}

var (
	actRowCaseMu      sync.Mutex
	actRowCaseRecords = map[int64]map[*identifierRoleStack]*actRowCaseRecord{}
)

func actRowUpdateCase(seq int64, stack *identifierRoleStack, fn func(*actRowCaseRecord)) {
	if stack == nil {
		return
	}
	actRowCaseMu.Lock()
	defer actRowCaseMu.Unlock()
	byStack := actRowCaseRecords[seq]
	if byStack == nil {
		byStack = map[*identifierRoleStack]*actRowCaseRecord{}
		actRowCaseRecords[seq] = byStack
	}
	rec := byStack[stack]
	if rec == nil {
		rec = &actRowCaseRecord{}
		byStack[stack] = rec
	}
	fn(rec)
}

func actRowGetCase(seq int64, stack *identifierRoleStack) actRowCaseRecord {
	actRowCaseMu.Lock()
	defer actRowCaseMu.Unlock()
	if byStack := actRowCaseRecords[seq]; byStack != nil {
		if rec := byStack[stack]; rec != nil {
			return *rec
		}
	}
	return actRowCaseRecord{}
}

func actRowJSONPathValue(root any, path string) (any, bool) {
	if path == "$" {
		return root, true
	}
	rest := strings.TrimPrefix(path, "$")
	cur := root
	for len(rest) > 0 {
		switch rest[0] {
		case '.':
			rest = rest[1:]
			end := strings.IndexAny(rest, ".[")
			var key string
			if end < 0 {
				key, rest = rest, ""
			} else {
				key, rest = rest[:end], rest[end:]
			}
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, false
			}
			val, exists := m[key]
			if !exists {
				return nil, false
			}
			cur = val
		case '[':
			closeIdx := strings.IndexByte(rest, ']')
			if closeIdx < 0 {
				return nil, false
			}
			idx, err := strconv.Atoi(rest[1:closeIdx])
			if err != nil {
				return nil, false
			}
			arr, ok := cur.([]any)
			if !ok || idx < 0 || idx >= len(arr) {
				return nil, false
			}
			cur = arr[idx]
			rest = rest[closeIdx+1:]
		default:
			return nil, false
		}
	}
	return cur, true
}

func actRowHasNonNullPath(lRoot, rRoot any, path string) bool {
	lv, lok := actRowJSONPathValue(lRoot, path)
	rv, rok := actRowJSONPathValue(rRoot, path)
	return lok && rok && lv != nil && rv != nil
}

func actRowBindExactID(
	built *identifierBuiltRequest, binder *identifierIDBinder, lRoot, rRoot any,
	path, source, leftID, rightID string,
) {
	if leftID == "" || rightID == "" || !actRowHasNonNullPath(lRoot, rRoot, path) {
		return
	}
	if err := binder.BindPair(leftID, rightID, source); err == nil {
		built.IDPaths[path] = source
	}
}

func actRowBindExactTS(
	built *identifierBuiltRequest, lRoot, rRoot any,
	path, source string, lt, rt *time.Time, preexisting bool,
) {
	if lt == nil || rt == nil || lt.IsZero() || rt.IsZero() || !actRowHasNonNullPath(lRoot, rRoot, path) {
		return
	}
	built.TimestampPaths[path] = identifierTimestampBinding{
		SourceColumn:  source,
		LeftExpected:  *lt,
		RightExpected: *rt,
		Preexisting:   preexisting,
	}
}

// actRowBindOwnRowTS declares path a time each side's answer must give exactly as its own row
// holds it in source, for a time the write derived rather than took from its clock, which no window
// holds: a token's expires_at, 90 days after its mint where the mint names none (migration
// 20261222114300_agent_token_expiry at B ccd91893 and H). It declares nothing where either row or
// either answer holds none, as on W, whose token tables have no such column. The two row times
// are the binding's expected values, so the copy of the answer a keyed write stores, holding the
// same two times, binds to the same rows (timeBinding).
func actRowBindOwnRowTS(built *identifierBuiltRequest, lRoot, rRoot any, path, source string, lt, rt *time.Time) {
	if lt == nil || rt == nil || !actRowHasNonNullPath(lRoot, rRoot, path) {
		return
	}
	lWant, rWant := *lt, *rt
	built.TimestampPaths[path] = identifierTimestampBinding{SourceColumn: source, LeftExpected: lWant, RightExpected: rWant, Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
		at := func(v any, want time.Time) bool {
			s, ok := v.(string)
			got, err := time.Parse(time.RFC3339Nano, s)
			return ok && err == nil && got.Equal(want)
		}
		if at(left, lWant) && at(right, rWant) {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "own-row-timestamp", Source: source})
			return
		}
		res.differ(fmt.Sprintf("%s is not each side's own %s (left row %s, right row %s)", path, source, lWant.Format(time.RFC3339Nano), rWant.Format(time.RFC3339Nano)),
			identifierGeneratedFact("own-row-timestamp", path, "time is not each side's own row's", left, right))
	}}
}

// actRowTokenExpiryColumn is a token row's expires_at as JSON text, null where the table has no
// such column (W's), so one statement reads every build's rows.
const actRowTokenExpiryColumn = `to_jsonb(t) ->> 'expires_at'`

func actRowParseOptionalTS(raw *string) *time.Time {
	if raw == nil || *raw == "" {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, *raw)
	if err != nil {
		return nil
	}
	return &parsed
}

func actRowBindRouteComparison(entry identifierInventoryEntry, seq int64) func(
	t testing.TB, built *identifierBuiltRequest,
	leftStack, rightStack *identifierRoleStack,
	leftAns, rightAns httpAnswer, binder *identifierIDBinder,
) {
	return func(
		t testing.TB, built *identifierBuiltRequest,
		leftStack, rightStack *identifierRoleStack,
		leftAns, rightAns httpAnswer, binder *identifierIDBinder,
	) {
		t.Helper()
		if built.IDPaths == nil {
			built.IDPaths = map[string]string{}
		}
		if built.TimestampPaths == nil {
			built.TimestampPaths = map[string]identifierTimestampBinding{}
		}
		ctx := context.Background()
		lRec := actRowGetCase(seq, leftStack)
		rRec := actRowGetCase(seq, rightStack)
		lRec.AgentPins = identifierBoundExchangeRead[actRowAgentPins](leftStack, built)
		rRec.AgentPins = identifierBoundExchangeRead[actRowAgentPins](rightStack, built)
		lRec.TokenRows = identifierBoundExchangeRead[actRowTokenRows](leftStack, built)
		rRec.TokenRows = identifierBoundExchangeRead[actRowTokenRows](rightStack, built)
		actRowBindCasePathIDs(lRec, rRec, binder)
		actRowBindSeedTimes(lRec, rRec, built)
		actRowBindSeededTokenSecret(ctx, leftStack.Pool, rightStack.Pool, lRec, rRec, binder)
		if strings.HasSuffix(entry.Pattern, "/rebuild") || strings.HasSuffix(entry.Pattern, "/rebuilds") {
			actRowBindRebuiltBlocks(ctx, leftStack.Pool, rightStack.Pool, lRec.ArtifactID, rRec.ArtifactID, binder)
		}
		if len(leftAns.body) == 0 || len(rightAns.body) == 0 {
			return
		}
		if entry.Method == http.MethodGet || entry.Method == http.MethodHead {
			lRoot, lErr := decodeStrictJSON(leftAns.body)
			rRoot, rErr := decodeStrictJSON(rightAns.body)
			if lErr == nil && rErr == nil {
				actRowBindReadExplicit(ctx, entry, lRec, rRec,
					actRowSnapshotKnownSeeds(leftStack), actRowSnapshotKnownSeeds(rightStack),
					leftStack.Pool, rightStack.Pool, lRoot, rRoot, built, binder)
			}
		}
		actRowBindExplicit(t, entry, lRec, rRec, leftStack.Pool, rightStack.Pool, leftAns.body, rightAns.body, built, binder)
		actRowBindActTokenIDs(ctx, leftStack.Pool, rightStack.Pool, leftAns.body, rightAns.body, built, binder)
	}
}

// actRowBindActTokenIDs binds each act.token_id of the two answers to the agent_tokens row that
// minted it on its own side (identifierBindActTokenIDs).
func actRowBindActTokenIDs(ctx context.Context, lPool, rPool *pgxpool.Pool, leftBody, rightBody []byte, built *identifierBuiltRequest, binder *identifierIDBinder) {
	lRoot, lErr := decodeStrictJSON(leftBody)
	rRoot, rErr := decodeStrictJSON(rightBody)
	if lErr != nil || rErr != nil {
		return
	}
	lookup := func(pool *pgxpool.Pool) func(id string) (identifierTokenRow, bool) {
		return func(id string) (identifierTokenRow, bool) {
			var row identifierTokenRow
			err := pool.QueryRow(ctx, `SELECT owner, name FROM agent_tokens WHERE id::text = $1`, id).Scan(&row.Owner, &row.Name)
			return row, err == nil
		}
	}
	if built.IDPaths == nil {
		built.IDPaths = map[string]string{}
	}
	identifierBindActTokenIDs(lRoot, rRoot, lookup(lPool), lookup(rPool), binder, built.IDPaths)
}

func actRowBindCasePathIDs(lRec, rRec actRowCaseRecord, binder *identifierIDBinder) {
	pairs := []struct {
		source string
		l, r   string
	}{
		{"agent_tokens.id", lRec.AgentTokenID, rRec.AgentTokenID},
		{"asks.id", lRec.AskID, rRec.AskID},
		{"artifacts.id", lRec.ArtifactID, rRec.ArtifactID},
		{"artifacts.id", lRec.PrimaryDocID, rRec.PrimaryDocID},
		{"events.id", lRec.ArtifactEventID, rRec.ArtifactEventID},
		{"comments.id", lRec.CommentID, rRec.CommentID},
		{"messages.id", lRec.MessageID, rRec.MessageID},
		{"broadcasts.id", lRec.BroadcastID, rRec.BroadcastID},
		{"definitions.id", lRec.DefinitionID, rRec.DefinitionID},
		{"graph_nodes.id", lRec.NodeID, rRec.NodeID},
	}
	for _, p := range pairs {
		if p.l != "" && p.r != "" {
			_ = binder.BindPair(p.l, p.r, p.source)
		}
	}
}

// actRowSeedTimes reads the time columns of the row of table where selects, each keyed
// table.column.
func actRowSeedTimes(ctx context.Context, pool *pgxpool.Pool, table string, columns []string, where string, args ...any) (map[string]time.Time, error) {
	values := make([]time.Time, len(columns))
	dest := make([]any, len(columns))
	for i := range values {
		dest[i] = &values[i]
	}
	query := fmt.Sprintf(`SELECT %s FROM %s WHERE %s`, strings.Join(columns, ", "), table, where)
	if err := pool.QueryRow(ctx, query, args...).Scan(dest...); err != nil {
		return nil, err
	}
	out := make(map[string]time.Time, len(columns))
	for i, column := range columns {
		out[table+"."+column] = values[i]
	}
	return out, nil
}

// actRowNoteSeedTimes keeps in the case's record the times the row it seeded holds right after the
// seed: the request deletes or keeps that row, and each copy of those times it sends or stores
// binds to them (actRowBindSeedTimes).
func actRowNoteSeedTimes(t *testing.T, env *identifierCaseEnv, table string, columns []string, where string, args ...any) {
	t.Helper()
	times, err := actRowSeedTimes(context.Background(), env.Stack.Pool, table, columns, where, args...)
	if err != nil {
		t.Fatalf("%s read the times of the seeded %s row: %v", env.Stack.Role, table, err)
	}
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) {
		// A new map, so a record actRowGetCase answered before keeps the one it was given.
		next := make(map[string]time.Time, len(r.SeedTimes)+len(times))
		maps.Copy(next, r.SeedTimes)
		maps.Copy(next, times)
		r.SeedTimes = next
	})
}

// actRowBindSeedTimes declares each time both sides' seeded rows held, each side's read from its
// own row, so a copy of it the request sends or stores binds by the clock rule's exact pair as a
// time the request found (identifierEffectContext.timeBinding). The key is no JSON path, so the
// declaration binds no member of the answer.
func actRowBindSeedTimes(lRec, rRec actRowCaseRecord, built *identifierBuiltRequest) {
	for column, l := range lRec.SeedTimes {
		if r, ok := rRec.SeedTimes[column]; ok {
			built.TimestampPaths["source:"+column] = identifierTimestampBinding{SourceColumn: column, LeftExpected: l, RightExpected: r, Preexisting: true}
		}
	}
}

// actRowBindSeededTokenSecret binds the prefix and the stored hash of the token each side's case
// seeded to the other side's, where the secret that side's own mint answered matches its row
// (identifierMintedTokenMatches). The request reads, edits or revokes that row, and the answer of a
// revoke carries neither value.
func actRowBindSeededTokenSecret(ctx context.Context, lPool, rPool *pgxpool.Pool, lRec, rRec actRowCaseRecord, binder *identifierIDBinder) {
	type tokRow struct {
		prefix    string
		tokenHash []byte
	}
	load := func(pool *pgxpool.Pool, rec actRowCaseRecord) (tokRow, bool) {
		var row tokRow
		if rec.AgentTokenID == "" || rec.AgentTokenSecret == "" {
			return row, false
		}
		err := pool.QueryRow(ctx, `SELECT prefix, token_hash FROM agent_tokens WHERE id = $1::uuid AND owner = $2`,
			rec.AgentTokenID, idRefPersonEmail).Scan(&row.prefix, &row.tokenHash)
		return row, err == nil && identifierMintedTokenMatches(rec.AgentTokenSecret, row.prefix, row.tokenHash)
	}
	lRow, lOK := load(lPool, lRec)
	rRow, rOK := load(rPool, rRec)
	if !lOK || !rOK {
		return
	}
	_ = binder.BindPair(lRow.prefix, rRow.prefix, "agent_tokens.prefix")
	_ = binder.BindPair(actRowTokenHashText(lRow.tokenHash), actRowTokenHashText(rRow.tokenHash), "agent_tokens.token_hash")
}

// actRowTokenHashText is a token hash as a captured row holds a bytea column (row_to_json).
func actRowTokenHashText(hash []byte) string {
	return `\x` + hex.EncodeToString(hash)
}

// actRowBindRebuiltBlocks binds each block id a rebuild drew for its document, which
// document_blocks indexes, to the id the other side's rebuild drew for the block of the same type
// and text. A type and text more than one block of the document holds, on either side, binds none
// of them: which of two alike blocks is the other's counterpart is never guessed.
func actRowBindRebuiltBlocks(ctx context.Context, lPool, rPool *pgxpool.Pool, lArtID, rArtID string, binder *identifierIDBinder) {
	if lArtID == "" || rArtID == "" {
		return
	}
	load := func(pool *pgxpool.Pool, artID string) (map[[2]string][]string, bool) {
		rows, err := pool.Query(ctx, `SELECT type, text_sha256, block_id FROM document_blocks WHERE artifact_id = $1::uuid`, artID)
		if err != nil {
			return nil, false
		}
		defer rows.Close()
		blocks := map[[2]string][]string{}
		for rows.Next() {
			var kind, sum, id string
			if err := rows.Scan(&kind, &sum, &id); err != nil {
				return nil, false
			}
			key := [2]string{kind, sum}
			blocks[key] = append(blocks[key], id)
		}
		return blocks, rows.Err() == nil
	}
	lBlocks, lOK := load(lPool, lArtID)
	rBlocks, rOK := load(rPool, rArtID)
	if !lOK || !rOK {
		return
	}
	for key, lIDs := range lBlocks {
		if rIDs := rBlocks[key]; len(lIDs) == 1 && len(rIDs) == 1 {
			_ = binder.BindPair(lIDs[0], rIDs[0], "document_blocks.block_id")
		}
	}
}

func actRowBindPersonActTokenID(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lRoot, rRoot any, built *identifierBuiltRequest, binder *identifierIDBinder, paths ...string,
) {
	var lTokID, rTokID string
	lErr := lPool.QueryRow(ctx, `SELECT id::text FROM agent_tokens WHERE owner = $1 AND name = 'idref-person'`, idRefPersonEmail).Scan(&lTokID)
	rErr := rPool.QueryRow(ctx, `SELECT id::text FROM agent_tokens WHERE owner = $1 AND name = 'idref-person'`, idRefPersonEmail).Scan(&rTokID)
	if lErr != nil || rErr != nil {
		return
	}
	for _, p := range paths {
		actRowBindExactID(built, binder, lRoot, rRoot, p, "agent_tokens.id", lTokID, rTokID)
	}
}

func actRowBindExplicit(
	t testing.TB, entry identifierInventoryEntry,
	lRec, rRec actRowCaseRecord,
	lPool, rPool *pgxpool.Pool,
	leftBody, rightBody []byte,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	t.Helper()
	if built.IDPaths == nil {
		built.IDPaths = map[string]string{}
	}
	if built.TimestampPaths == nil {
		built.TimestampPaths = map[string]identifierTimestampBinding{}
	}
	lRoot, lErr := decodeStrictJSON(leftBody)
	rRoot, rErr := decodeStrictJSON(rightBody)
	if lErr != nil || rErr != nil {
		return
	}
	ctx := context.Background()
	pattern := entry.Pattern

	switch {
	case strings.HasSuffix(pattern, "/comments/{id}/body"):
		actRowBindCommentBodyRow(ctx, lPool, rPool, lRec.CommentID, rRec.CommentID, lRoot, rRoot, built, binder)

	case strings.Contains(pattern, "/comments/{id}") && !strings.Contains(pattern, "/followers"):
		actRowBindCommentRow(ctx, lPool, rPool, lRec.CommentID, rRec.CommentID, lRoot, rRoot, built, binder)
	case strings.Contains(pattern, "/asks/{id}/rewrites"):
		actRowBindAskRewriteRow(ctx, lPool, rPool, lRec.AskID, rRec.AskID, lRoot, rRoot, built, binder)

	case strings.Contains(pattern, "/asks/{id}/followers/"):
		actRowBindAskFollowerRow(ctx, lPool, rPool, lRec.AskID, rRec.AskID, lRoot, rRoot, built)

	case strings.HasSuffix(pattern, "/asks/{id}/agreement"):
		actRowBindAnswerAgreementRow(ctx, lPool, rPool, lRec.AskID, rRec.AskID, lRoot, rRoot, built, binder)

	case strings.Contains(pattern, "/asks/{id}") && !strings.Contains(pattern, "/me/asks/"):
		preexistingOutcome := strings.Contains(entry.Branch, "/unchanged/")
		actRowBindAskRow(ctx, lPool, rPool, lRec, rRec, preexistingOutcome, lRoot, rRoot, built, binder)

	case strings.Contains(pattern, "/messages/{id}"):
		actRowBindMessageRow(ctx, lPool, rPool, lRec.MessageID, rRec.MessageID, lRoot, rRoot, built, binder)

	case strings.HasSuffix(pattern, "/agents/{session_id}/messages"):
		actRowBindCreatedAgentMessage(ctx, lPool, rPool, lRec.MessageBody, rRec.MessageBody, lRoot, rRoot, built, binder)

	case strings.HasSuffix(pattern, "/broadcasts") && entry.Method == http.MethodPost:
		actRowBindCreatedBroadcast(ctx, lPool, rPool, lRec.BroadcastBody, rRec.BroadcastBody, lRoot, rRoot, built, binder)

	case strings.Contains(pattern, "/blocks/") || strings.Contains(pattern, "/decisions/"):
		actRowBindDecisionKeepRow(ctx, lPool, rPool, lRec, rRec, lRoot, rRoot, built, binder)

	case strings.Contains(pattern, "/review"):
		actRowBindArtifactReviewRow(ctx, lPool, rPool, lRec.ArtifactID, rRec.ArtifactID, lRoot, rRoot, built, binder)

	case strings.HasSuffix(pattern, "/restores") || (strings.Contains(pattern, "/artifacts/{id}") && entry.Method == http.MethodPatch):
		actRowBindArtifactRow(ctx, lPool, rPool, lRec.ArtifactID, rRec.ArtifactID, lRoot, rRoot, built, binder)

	case strings.HasSuffix(pattern, "/definitions") && entry.Method == http.MethodPost:
		actRowBindDefinitionRow(ctx, lPool, rPool, lRec.DefinitionDocID, rRec.DefinitionDocID, lRoot, rRoot, built, binder)

	case strings.HasSuffix(pattern, "/me/agent-tokens") && entry.Method == http.MethodPost:
		actRowBindMintedTokenRow(ctx, lPool, rPool, lRec.CreatedTokenName, rRec.CreatedTokenName, lRoot, rRoot, built, binder)

	case strings.Contains(pattern, "/me/agent-tokens/{id}") && entry.Method == http.MethodPatch:
		actRowBindPatchedTokenRow(ctx, lPool, rPool, lRec.AgentTokenID, rRec.AgentTokenID, lRoot, rRoot, built, binder)

	case strings.Contains(pattern, "/projects/{key}") && (entry.Method == http.MethodPatch || strings.HasSuffix(pattern, "/proven-sessions")):
		actRowBindProjectRow(ctx, lPool, rPool, lRec.ProjectKey, rRec.ProjectKey, lRoot, rRoot, built)

	case strings.Contains(pattern, "/nodes/{id}/"):
		actRowBindExactID(built, binder, lRoot, rRoot, "$.node.address", "graph_nodes.address", lRec.NodeAddress, rRec.NodeAddress)

	case strings.Contains(pattern, "/me/agents/{session_id}/state"):
		actRowBindAgentPinRow(lRec.AgentPins, rRec.AgentPins, idRefBrokerSession, lRoot, rRoot, built)

	case strings.Contains(pattern, "/me/documents/{id}/read"):
		actRowBindDocumentReadRow(ctx, lPool, rPool, lRec.ArtifactID, rRec.ArtifactID, lRoot, rRoot, built, binder)

	case strings.Contains(pattern, "/me/marks/{kind}/{id}"):
		actRowBindMarkRow(ctx, lPool, rPool, lRec, rRec, lRoot, rRoot, built, binder)
	}
}

func actRowBindCommentRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lCommentID, rCommentID string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lCommentID == "" || rCommentID == "" {
		return
	}
	type commentRow struct {
		artifactID       *string
		anchorArtifactID *string
		anchorBlockID    *string
		anchorMarkID     *string
		createdAt        time.Time
		editedAt         *time.Time
		resolvedAt       *time.Time
		deletedAt        *time.Time
	}
	load := func(pool *pgxpool.Pool, id string) (commentRow, bool) {
		var row commentRow
		err := pool.QueryRow(ctx, `
			SELECT artifact_id::text, anchor->>'artifact_id', anchor->>'block_id', anchor->>'mark_id',
			       created_at, edited_at, resolved_at, deleted_at
			FROM comments WHERE id = $1::uuid`, id).Scan(
			&row.artifactID, &row.anchorArtifactID, &row.anchorBlockID, &row.anchorMarkID,
			&row.createdAt, &row.editedAt, &row.resolvedAt, &row.deletedAt,
		)
		return row, err == nil
	}
	lRow, lOK := load(lPool, lCommentID)
	rRow, rOK := load(rPool, rCommentID)
	if !lOK || !rOK {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "comments.id", lCommentID, rCommentID)
	if lRow.artifactID != nil && rRow.artifactID != nil {
		actRowBindExactID(built, binder, lRoot, rRoot, "$.artifact_id", "artifacts.id", *lRow.artifactID, *rRow.artifactID)
	}
	if lRow.anchorArtifactID != nil && rRow.anchorArtifactID != nil {
		actRowBindExactID(built, binder, lRoot, rRoot, "$.anchor.artifact_id", "artifacts.id", *lRow.anchorArtifactID, *rRow.anchorArtifactID)
	}
	if lRow.anchorBlockID != nil && rRow.anchorBlockID != nil {
		actRowBindExactID(built, binder, lRoot, rRoot, "$.anchor.block_id", "comments.anchor.block_id", *lRow.anchorBlockID, *rRow.anchorBlockID)
	}
	if lRow.anchorMarkID != nil && rRow.anchorMarkID != nil {
		actRowBindExactID(built, binder, lRoot, rRoot, "$.anchor.mark_id", "comments.anchor.mark_id", *lRow.anchorMarkID, *rRow.anchorMarkID)
	}
	actRowBindPersonActTokenID(ctx, lPool, rPool, lRoot, rRoot, built, binder,
		"$.author.act.token_id", "$.resolved_by.act.token_id", "$.deleted_by.act.token_id")
	actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "comments.created_at", &lRow.createdAt, &rRow.createdAt, true)
	actRowBindExactTS(built, lRoot, rRoot, "$.edited_at", "comments.edited_at", lRow.editedAt, rRow.editedAt, false)
	actRowBindExactTS(built, lRoot, rRoot, "$.resolved_at", "comments.resolved_at", lRow.resolvedAt, rRow.resolvedAt, false)
	actRowBindExactTS(built, lRoot, rRoot, "$.deleted_at", "comments.deleted_at", lRow.deletedAt, rRow.deletedAt, false)
}

func actRowBindCommentBodyRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lCommentID, rCommentID string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lCommentID == "" || rCommentID == "" {
		return
	}
	load := func(pool *pgxpool.Pool, id string) (int, []string, bool) {
		var rev int
		if err := pool.QueryRow(ctx, `SELECT coalesce(st.revision, 0) FROM comments c LEFT JOIN comment_block_state st ON st.comment_id = c.id WHERE c.id = $1::uuid`, id).Scan(&rev); err != nil {
			return 0, nil, false
		}
		rows, err := pool.Query(ctx, `SELECT block_id FROM comment_blocks WHERE comment_id = $1::uuid AND position IS NOT NULL ORDER BY position`, id)
		if err != nil {
			return 0, nil, false
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var bid string
			if err := rows.Scan(&bid); err != nil {
				return 0, nil, false
			}
			ids = append(ids, bid)
		}
		return rev, ids, rows.Err() == nil
	}
	lRev, lBlocks, lOK := load(lPool, lCommentID)
	rRev, rBlocks, rOK := load(rPool, rCommentID)
	if !lOK || !rOK {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "comments.id", lCommentID, rCommentID)
	if len(lBlocks) == len(rBlocks) {
		for i := range lBlocks {
			actRowBindExactID(built, binder, lRoot, rRoot, fmt.Sprintf("$.blocks[%d].id", i), "comment_blocks.block_id", lBlocks[i], rBlocks[i])
		}
	}
	built.DeriveETag = func(left, right identifierObservedAnswer) (string, string, string) {
		lTag, lOK := actRowCommentBodyETag(left.Body, lRev)
		rTag, rOK := actRowCommentBodyETag(right.Body, rRev)
		if !lOK || !rOK {
			return "", "", ""
		}
		return lTag, rTag, "commentBodyV2.etag"
	}
}

func actRowCommentBodyETag(body []byte, revision int) (string, bool) {
	var decoded struct {
		ID      string `json:"id"`
		Body    string `json:"body"`
		Indexed bool   `json:"indexed"`
		Blocks  []struct {
			ID   string `json:"id"`
			From int    `json:"from"`
			To   int    `json:"to"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil || decoded.ID == "" {
		return "", false
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "%d %s %t %d %d\n", len(decoded.ID), decoded.ID, decoded.Indexed, len(decoded.Blocks), len(decoded.Body))
	_, _ = hash.Write([]byte(decoded.Body))
	for _, block := range decoded.Blocks {
		_, _ = fmt.Fprintf(hash, "\n%d %s %d %d", len(block.ID), block.ID, block.From, block.To)
	}
	return fmt.Sprintf(`"%d-%x"`, revision, hash.Sum(nil)), true
}

func actRowBindAskRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lRec, rRec actRowCaseRecord, preexistingOutcome bool,
	lRoot, rRoot any, built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lRec.AskID == "" || rRec.AskID == "" {
		return
	}
	type askRow struct {
		artifactID    *string
		createdAt     time.Time
		editedAt      *time.Time
		askedOfAt     *time.Time
		answerID      *string
		answerAtRaw   *string
		resolutionRaw *string
		openedEventID *int64
	}
	load := func(pool *pgxpool.Pool, rec actRowCaseRecord) (askRow, bool) {
		var row askRow
		err := pool.QueryRow(ctx, `
			SELECT artifact_id::text, created_at, edited_at, asked_of_at,
			       answer->>'id', answer->>'at', resolution->>'at'
			FROM asks WHERE id = $1::uuid`, rec.AskID).Scan(
			&row.artifactID, &row.createdAt, &row.editedAt, &row.askedOfAt,
			&row.answerID, &row.answerAtRaw, &row.resolutionRaw,
		)
		if err != nil {
			return row, false
		}
		if evID, ok := actRowAskIdentityEventID(ctx, pool, rec.AskID); ok {
			row.openedEventID = &evID
		}
		return row, true
	}
	lRow, lOK := load(lPool, lRec)
	rRow, rOK := load(rPool, rRec)
	if !lOK || !rOK {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "asks.id", lRec.AskID, rRec.AskID)
	if lRec.IssueKey != "" && rRec.IssueKey != "" {
		actRowBindExactID(built, binder, lRoot, rRoot, "$.ref", "asks.id:ref",
			"dispatch://"+lRec.IssueKey+"/ask/"+lRec.AskID,
			"dispatch://"+rRec.IssueKey+"/ask/"+rRec.AskID)
	}
	if lRow.artifactID != nil && rRow.artifactID != nil {
		actRowBindExactID(built, binder, lRoot, rRoot, "$.artifact_id", "artifacts.id", *lRow.artifactID, *rRow.artifactID)
	}
	if lRec.PrimaryDocID != "" && rRec.PrimaryDocID != "" {
		actRowBindExactID(built, binder, lRoot, rRoot, "$.scope_artifact_id", "artifacts.id", lRec.PrimaryDocID, rRec.PrimaryDocID)
	}
	if lRow.openedEventID != nil && rRow.openedEventID != nil {
		actRowBindExactID(built, binder, lRoot, rRoot, "$.opened_event_id", "events.id",
			strconv.FormatInt(*lRow.openedEventID, 10), strconv.FormatInt(*rRow.openedEventID, 10))
	}
	if lRow.answerID != nil && rRow.answerID != nil {
		actRowBindExactID(built, binder, lRoot, rRoot, "$.answer.id", "asks.answer.id", *lRow.answerID, *rRow.answerID)
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.mark.id", "asks.id", lRec.AskID, rRec.AskID)
	actRowBindPersonActTokenID(ctx, lPool, rPool, lRoot, rRoot, built, binder,
		"$.author.act.token_id", "$.asked_of_by.act.token_id", "$.answer.act.token_id", "$.resolution.actor.act.token_id")
	actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "asks.created_at", &lRow.createdAt, &rRow.createdAt, true)
	actRowBindExactTS(built, lRoot, rRoot, "$.edited_at", "asks.edited_at", lRow.editedAt, rRow.editedAt, false)
	actRowBindExactTS(built, lRoot, rRoot, "$.asked_of_at", "asks.asked_of_at", lRow.askedOfAt, rRow.askedOfAt, false)
	actRowBindExactTS(built, lRoot, rRoot, "$.answer.at", "asks.answer.at",
		actRowParseOptionalTS(lRow.answerAtRaw), actRowParseOptionalTS(rRow.answerAtRaw), preexistingOutcome)
	actRowBindExactTS(built, lRoot, rRoot, "$.resolution.at", "asks.resolution.at",
		actRowParseOptionalTS(lRow.resolutionRaw), actRowParseOptionalTS(rRow.resolutionRaw), preexistingOutcome)
}

func actRowBindAskRewriteRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lAskID, rAskID string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lAskID == "" || rAskID == "" {
		return
	}
	var lRun, rRun string
	var lt, rt time.Time
	lErr := lPool.QueryRow(ctx, `SELECT run::text, started_at FROM ask_rewrites WHERE ask_id = $1::uuid`, lAskID).Scan(&lRun, &lt)
	rErr := rPool.QueryRow(ctx, `SELECT run::text, started_at FROM ask_rewrites WHERE ask_id = $1::uuid`, rAskID).Scan(&rRun, &rt)
	actRowBindExactID(built, binder, lRoot, rRoot, "$.ask_id", "asks.id", lAskID, rAskID)
	if lErr == nil && rErr == nil {
		// run is the id the request drew for the rewrite it started (api/ask_rewrite.go), and the
		// ask's one ask_rewrites row holds it, so each copy of it binds to that row's on its side.
		_ = binder.BindPair(lRun, rRun, "ask_rewrites.run")
		actRowBindExactTS(built, lRoot, rRoot, "$.rewrite.at", "ask_rewrites.started_at", &lt, &rt, false)
	}
}

// actRowBindAnswerAgreementRow binds the mark an agreement answers to its side's row of
// answer_agreements: the ask, the answer event the mark endorses and when its maker marked it.
func actRowBindAnswerAgreementRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lAskID, rAskID string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lAskID == "" || rAskID == "" {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.ask_id", "asks.id", lAskID, rAskID)
	const mark = `SELECT answer_event_id, agreed_at FROM answer_agreements WHERE ask_id = $1::uuid`
	var lEvent, rEvent int64
	var lt, rt time.Time
	lErr := lPool.QueryRow(ctx, mark, lAskID).Scan(&lEvent, &lt)
	rErr := rPool.QueryRow(ctx, mark, rAskID).Scan(&rEvent, &rt)
	if lErr == nil && rErr == nil {
		actRowBindExactID(built, binder, lRoot, rRoot, "$.answer_event_id", "events.id",
			strconv.FormatInt(lEvent, 10), strconv.FormatInt(rEvent, 10))
		actRowBindExactTS(built, lRoot, rRoot, "$.agreed_at", "answer_agreements.agreed_at", &lt, &rt, false)
	}
}

func actRowBindAskFollowerRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lAskID, rAskID string, lRoot, rRoot any, built *identifierBuiltRequest,
) {
	if lAskID == "" || rAskID == "" {
		return
	}
	var lt, rt time.Time
	lErr := lPool.QueryRow(ctx, `SELECT since FROM ask_followers WHERE ask_id = $1::uuid AND session_id = $2`, lAskID, actRowFollowerTarget).Scan(&lt)
	rErr := rPool.QueryRow(ctx, `SELECT since FROM ask_followers WHERE ask_id = $1::uuid AND session_id = $2`, rAskID, actRowFollowerTarget).Scan(&rt)
	if lErr == nil && rErr == nil {
		actRowBindExactTS(built, lRoot, rRoot, "$.since", "ask_followers.since", &lt, &rt, false)
	}
}

func actRowBindMessageRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lMsgID, rMsgID string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lMsgID == "" || rMsgID == "" {
		return
	}
	type msgRow struct {
		createdAt time.Time
		editedAt  *time.Time
		deletedAt *time.Time
	}
	load := func(pool *pgxpool.Pool, id string) (msgRow, bool) {
		var row msgRow
		err := pool.QueryRow(ctx, `SELECT created_at, edited_at, deleted_at FROM messages WHERE id = $1::uuid`, id).
			Scan(&row.createdAt, &row.editedAt, &row.deletedAt)
		return row, err == nil
	}
	lRow, lOK := load(lPool, lMsgID)
	rRow, rOK := load(rPool, rMsgID)
	if !lOK || !rOK {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "messages.id", lMsgID, rMsgID)
	actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "messages.created_at", &lRow.createdAt, &rRow.createdAt, true)
	actRowBindExactTS(built, lRoot, rRoot, "$.edited_at", "messages.edited_at", lRow.editedAt, rRow.editedAt, false)
	actRowBindExactTS(built, lRoot, rRoot, "$.deleted_at", "messages.deleted_at", lRow.deletedAt, rRow.deletedAt, false)
}

func actRowBindDeliveriesForMessage(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lMsgID, rMsgID, prefix string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	type delivRow struct {
		envelopeID *string
		createdAt  time.Time
	}
	load := func(pool *pgxpool.Pool, msgID string) []delivRow {
		rows, err := pool.Query(ctx, `
			SELECT envelope_id, created_at FROM message_deliveries
			WHERE message_id = $1::uuid ORDER BY attempt`, msgID)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var out []delivRow
		for rows.Next() {
			var r delivRow
			if err := rows.Scan(&r.envelopeID, &r.createdAt); err == nil {
				out = append(out, r)
			}
		}
		return out
	}
	lRows := load(lPool, lMsgID)
	rRows := load(rPool, rMsgID)
	if len(lRows) != len(rRows) {
		return
	}
	for i := range lRows {
		base := fmt.Sprintf("%s.deliveries[%d]", prefix, i)
		actRowBindExactID(built, binder, lRoot, rRoot, base+".message_id", "messages.id", lMsgID, rMsgID)
		actRowBindPersonActTokenID(ctx, lPool, rPool, lRoot, rRoot, built, binder, base+".requested_by.act.token_id")
		if lRows[i].envelopeID != nil && rRows[i].envelopeID != nil {
			// The message the delivery published carries the envelope id the send answered as its
			// event_id, and a broadcast's answer names no envelope: so the pair binds from each
			// side's own delivery of the attempt, and the answer's path is declared where it has one.
			_ = binder.BindPair(*lRows[i].envelopeID, *rRows[i].envelopeID, "message_deliveries.envelope_id")
			actRowBindExactID(built, binder, lRoot, rRoot, base+".envelope_id", "message_deliveries.envelope_id",
				*lRows[i].envelopeID, *rRows[i].envelopeID)
		}
		actRowBindExactTS(built, lRoot, rRoot, base+".created_at", "message_deliveries.created_at",
			&lRows[i].createdAt, &rRows[i].createdAt, false)
	}
}

func actRowBindCreatedAgentMessage(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lBody, rBody string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lBody == "" || rBody == "" {
		return
	}
	target := "session:" + actRowMessageTarget
	load := func(pool *pgxpool.Pool, body string) (string, time.Time, bool) {
		rows, err := pool.Query(ctx, `SELECT id::text, created_at FROM messages WHERE body = $1 AND target = $2`, body, target)
		if err != nil {
			return "", time.Time{}, false
		}
		defer rows.Close()
		var id string
		var ts time.Time
		count := 0
		for rows.Next() {
			if err := rows.Scan(&id, &ts); err != nil {
				return "", time.Time{}, false
			}
			count++
		}
		return id, ts, count == 1
	}
	lID, lTS, lOK := load(lPool, lBody)
	rID, rTS, rOK := load(rPool, rBody)
	if !lOK || !rOK {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "messages.id", lID, rID)
	actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "messages.created_at", &lTS, &rTS, false)
	actRowBindDeliveriesForMessage(ctx, lPool, rPool, lID, rID, "$", lRoot, rRoot, built, binder)
}

func actRowBindCreatedBroadcast(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lBody, rBody string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lBody == "" || rBody == "" {
		return
	}
	load := func(pool *pgxpool.Pool, body string) (string, time.Time, bool) {
		rows, err := pool.Query(ctx, `SELECT id::text, created_at FROM broadcasts WHERE body = $1`, body)
		if err != nil {
			return "", time.Time{}, false
		}
		defer rows.Close()
		var id string
		var ts time.Time
		count := 0
		for rows.Next() {
			if err := rows.Scan(&id, &ts); err != nil {
				return "", time.Time{}, false
			}
			count++
		}
		return id, ts, count == 1
	}
	lID, lTS, lOK := load(lPool, lBody)
	rID, rTS, rOK := load(rPool, rBody)
	if !lOK || !rOK {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "broadcasts.id", lID, rID)
	actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "broadcasts.created_at", &lTS, &rTS, false)
	actRowBindPersonActTokenID(ctx, lPool, rPool, lRoot, rRoot, built, binder, "$.author.act.token_id")

	type recMsg struct {
		id        string
		target    string
		createdAt time.Time
	}
	loadMsgs := func(pool *pgxpool.Pool, bID string) []recMsg {
		rows, err := pool.Query(ctx, `SELECT id::text, coalesce(target, ''), created_at FROM messages WHERE broadcast_id = $1::uuid ORDER BY broadcast_position, id`, bID)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var out []recMsg
		for rows.Next() {
			var m recMsg
			if err := rows.Scan(&m.id, &m.target, &m.createdAt); err == nil {
				out = append(out, m)
			}
		}
		return out
	}
	lMsgs := loadMsgs(lPool, lID)
	rMsgs := loadMsgs(rPool, rID)
	if len(lMsgs) != len(rMsgs) {
		return
	}
	for i := range lMsgs {
		base := fmt.Sprintf("$.recipients[%d].message", i)
		actRowBindExactID(built, binder, lRoot, rRoot, base+".id", "messages.id", lMsgs[i].id, rMsgs[i].id)
		actRowBindExactID(built, binder, lRoot, rRoot, base+".broadcast_id", "broadcasts.id", lID, rID)
		actRowBindPersonActTokenID(ctx, lPool, rPool, lRoot, rRoot, built, binder, base+".author.act.token_id")
		actRowBindBroadcastReceipt(lMsgs[i].id, rMsgs[i].id, lMsgs[i].target, rMsgs[i].target, lRoot, rRoot, built, binder)
		actRowBindExactTS(built, lRoot, rRoot, base+".created_at", "messages.created_at", &lMsgs[i].createdAt, &rMsgs[i].createdAt, false)
		actRowBindDeliveriesForMessage(ctx, lPool, rPool, lMsgs[i].id, rMsgs[i].id, base, lRoot, rRoot, built, binder)
	}
}

func actRowBindBroadcastReceipt(
	lMsgID, rMsgID, lTarget, rTarget string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	session, ok := strings.CutPrefix(lTarget, "session:")
	if !ok || lTarget != rTarget {
		return
	}
	lItems, lok := actRowReadArrayAt(lRoot, "$.write_recipients.items")
	rItems, rok := actRowReadArrayAt(rRoot, "$.write_recipients.items")
	if !lok || !rok || len(lItems) != len(rItems) {
		return
	}
	for i := range lItems {
		lItem, lok := lItems[i].(map[string]any)
		rItem, rok := rItems[i].(map[string]any)
		if !lok || !rok || lItem["kind"] != "session" || rItem["kind"] != "session" ||
			lItem["id"] != session || rItem["id"] != session {
			continue
		}
		prefix := fmt.Sprintf("$.write_recipients.items[%d].attempts", i)
		lAttempts, lok := actRowReadArrayAt(lRoot, prefix)
		rAttempts, rok := actRowReadArrayAt(rRoot, prefix)
		if !lok || !rok || len(lAttempts) != len(rAttempts) {
			continue
		}
		for j := range lAttempts {
			lAttempt, lok := lAttempts[j].(map[string]any)
			rAttempt, rok := rAttempts[j].(map[string]any)
			if !lok || !rok || lAttempt["target"] != lTarget || rAttempt["target"] != rTarget {
				continue
			}
			actRowBindExactID(built, binder, lRoot, rRoot, fmt.Sprintf("%s[%d].item_id", prefix, j), "messages.id", lMsgID, rMsgID)
		}
	}
}

func actRowBindArtifactRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lArtID, rArtID string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lArtID == "" || rArtID == "" {
		return
	}
	type verRow struct {
		id        string
		createdAt time.Time
	}
	load := func(pool *pgxpool.Pool, id string) (time.Time, []verRow, bool) {
		var createdAt time.Time
		if err := pool.QueryRow(ctx, `SELECT created_at FROM artifacts WHERE id = $1::uuid`, id).Scan(&createdAt); err != nil {
			return time.Time{}, nil, false
		}
		rows, err := pool.Query(ctx, `SELECT id::text, created_at FROM artifact_versions WHERE artifact_id = $1::uuid ORDER BY number`, id)
		if err != nil {
			return createdAt, nil, true
		}
		defer rows.Close()
		var vers []verRow
		for rows.Next() {
			var v verRow
			if err := rows.Scan(&v.id, &v.createdAt); err == nil {
				vers = append(vers, v)
			}
		}
		return createdAt, vers, true
	}
	lCreated, lVers, lOK := load(lPool, lArtID)
	rCreated, rVers, rOK := load(rPool, rArtID)
	if !lOK || !rOK {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "artifacts.id", lArtID, rArtID)
	actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "artifacts.created_at", &lCreated, &rCreated, true)
	if len(lVers) == len(rVers) && len(lVers) > 0 {
		for i := range lVers {
			base := fmt.Sprintf("$.versions[%d]", i)
			actRowBindExactID(built, binder, lRoot, rRoot, base+".id", "artifact_versions.id", lVers[i].id, rVers[i].id)
			actRowBindExactTS(built, lRoot, rRoot, base+".created_at", "artifact_versions.created_at", &lVers[i].createdAt, &rVers[i].createdAt, true)
		}
		lastL := lVers[len(lVers)-1].createdAt
		lastR := rVers[len(rVers)-1].createdAt
		actRowBindExactTS(built, lRoot, rRoot, "$.latest_version_at", "artifact_versions.created_at", &lastL, &lastR, true)
	}
}

func actRowBindArtifactReviewRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lArtID, rArtID string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lArtID == "" || rArtID == "" {
		return
	}
	load := func(pool *pgxpool.Pool, artID string) (string, time.Time, bool) {
		var id string
		var ts time.Time
		err := pool.QueryRow(ctx, `
			SELECT id::text, created_at FROM artifact_reviews
			WHERE artifact_id = $1::uuid ORDER BY created_at DESC LIMIT 1`, artID).Scan(&id, &ts)
		return id, ts, err == nil
	}
	lID, lTS, lOK := load(lPool, lArtID)
	rID, rTS, rOK := load(rPool, rArtID)
	if !lOK || !rOK {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "artifact_reviews.id", lID, rID)
	actRowBindExactID(built, binder, lRoot, rRoot, "$.artifact_id", "artifacts.id", lArtID, rArtID)
	actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "artifact_reviews.created_at", &lTS, &rTS, false)
}

func actRowBindDecisionKeepRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lRec, rRec actRowCaseRecord, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lRec.ArtifactID == "" || rRec.ArtifactID == "" || lRec.DecisionBlockID == "" {
		return
	}
	var lt, rt time.Time
	lErr := lPool.QueryRow(ctx, `SELECT kept_at FROM decision_keeps WHERE artifact_id = $1::uuid AND block_id = $2`,
		lRec.ArtifactID, lRec.DecisionBlockID).Scan(&lt)
	rErr := rPool.QueryRow(ctx, `SELECT kept_at FROM decision_keeps WHERE artifact_id = $1::uuid AND block_id = $2`,
		rRec.ArtifactID, rRec.DecisionBlockID).Scan(&rt)
	actRowBindExactID(built, binder, lRoot, rRoot, "$.artifact_id", "artifacts.id", lRec.ArtifactID, rRec.ArtifactID)
	if lErr == nil && rErr == nil {
		actRowBindExactTS(built, lRoot, rRoot, "$.kept_at", "decision_keeps.kept_at", &lt, &rt, false)
	}
}

func actRowBindDefinitionRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lDocID, rDocID string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lDocID == "" || rDocID == "" {
		return
	}
	load := func(pool *pgxpool.Pool, docID string) (string, time.Time, []byte, bool) {
		var id string
		var ts time.Time
		var calls []byte
		err := pool.QueryRow(ctx, `
			SELECT id::text, created_at, calls FROM definitions
			WHERE artifact_id = $1::uuid ORDER BY created_at DESC LIMIT 1`, docID).Scan(&id, &ts, &calls)
		return id, ts, calls, err == nil
	}
	lID, lTS, lCalls, lOK := load(lPool, lDocID)
	rID, rTS, rCalls, rOK := load(rPool, rDocID)
	if !lOK || !rOK {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "definitions.id", lID, rID)
	actRowBindExactID(built, binder, lRoot, rRoot, "$.artifact_id", "artifacts.id", lDocID, rDocID)
	actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "definitions.created_at", &lTS, &rTS, false)
	actRowBindOwnRowCallTimes(built, lCalls, rCalls)
}

// actRowBindOwnRowCallTimes declares each call's queued_ms and elapsed_ms in a definition's answer a
// value each side's answer must give exactly as its own definitions row stores it (lCalls, rCalls,
// the rows' calls): each side measured its own calls (callsOf, api/ask_rewrite.go:537-552 at
// 298a7f84), and the rows' values are held to their own capture windows (bindRunTimes). It declares
// nothing for a member either row lacks, as W's.
func actRowBindOwnRowCallTimes(built *identifierBuiltRequest, lCalls, rCalls []byte) {
	decode := func(raw []byte) []map[string]any {
		var calls []map[string]any
		decoder := json.NewDecoder(strings.NewReader(string(raw)))
		decoder.UseNumber()
		if decoder.Decode(&calls) != nil {
			return nil
		}
		return calls
	}
	l, r := decode(lCalls), decode(rCalls)
	for i := range min(len(l), len(r)) {
		for _, member := range []string{"queued_ms", "elapsed_ms"} {
			lWant, lHas := l[i][member]
			rWant, rHas := r[i][member]
			if !lHas || !rHas {
				continue
			}
			built.TimestampPaths[fmt.Sprintf("$.calls[%d].%s", i, member)] = identifierTimestampBinding{SourceColumn: "definitions.calls", Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
				if jsonEqualExact(left, lWant) && jsonEqualExact(right, rWant) {
					res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "own-row-call-time", Source: "definitions.calls of each side's own row"})
					return
				}
				res.differ(fmt.Sprintf("%s is not each side's own definitions row's (left row %v, right row %v)", path, lWant, rWant),
					identifierGeneratedFact("own-row-call-time", path, "call time is not each side's own row's", left, right))
			}}
		}
	}
}

func actRowBindMintedTokenRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lName, rName string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lName == "" || rName == "" {
		return
	}
	type tokRow struct {
		id        string
		owner     string
		tokenHash []byte
		prefix    string
		scopes    []string
		createdAt time.Time
		expiresAt *time.Time
	}
	loadAndVerify := func(pool *pgxpool.Pool, name string, root any) (tokRow, string, bool) {
		var row tokRow
		var expires *string
		err := pool.QueryRow(ctx, `
			SELECT id::text, owner, token_hash, prefix, scopes, created_at, `+actRowTokenExpiryColumn+`
			FROM agent_tokens t WHERE name = $1 AND owner = $2`, name, idRefPersonEmail).Scan(
			&row.id, &row.owner, &row.tokenHash, &row.prefix, &row.scopes, &row.createdAt, &expires,
		)
		if err != nil {
			return row, "", false
		}
		row.expiresAt = actRowParseOptionalTS(expires)
		if row.owner != idRefPersonEmail || !slices.Equal(row.scopes, []string{"person"}) {
			return row, "", false
		}
		tokVal, ok := actRowJSONPathValue(root, "$.token")
		tokStr, ok2 := tokVal.(string)
		if !ok || !ok2 || !identifierMintedTokenMatches(tokStr, row.prefix, row.tokenHash) {
			return row, "", false
		}
		return row, tokStr, true
	}
	lRow, lTok, lOK := loadAndVerify(lPool, lName, lRoot)
	rRow, rTok, rOK := loadAndVerify(rPool, rName, rRoot)
	if !lOK || !rOK {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "agent_tokens.id", lRow.id, rRow.id)
	actRowBindExactID(built, binder, lRoot, rRoot, "$.prefix", "agent_tokens.prefix", lRow.prefix, rRow.prefix)
	actRowBindExactID(built, binder, lRoot, rRoot, "$.token", "agent_tokens.token", lTok, rTok)
	// No answer carries the hash: the stored row's binds through the secret its side's own answer
	// minted, which loadAndVerify matched to that row.
	_ = binder.BindPair(actRowTokenHashText(lRow.tokenHash), actRowTokenHashText(rRow.tokenHash), "agent_tokens.token_hash")
	actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "agent_tokens.created_at", &lRow.createdAt, &rRow.createdAt, false)
	actRowBindOwnRowTS(built, lRoot, rRoot, "$.expires_at", "agent_tokens.expires_at", lRow.expiresAt, rRow.expiresAt)
}

func actRowBindPatchedTokenRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lTokID, rTokID string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lTokID == "" || rTokID == "" {
		return
	}
	type tokRow struct {
		prefix     string
		createdAt  time.Time
		lastUsedAt *time.Time
		expiresAt  *time.Time
	}
	load := func(pool *pgxpool.Pool, id string) (tokRow, bool) {
		var row tokRow
		var expires *string
		err := pool.QueryRow(ctx, `
			SELECT prefix, created_at, last_used_at, `+actRowTokenExpiryColumn+` FROM agent_tokens t
			WHERE id = $1::uuid AND owner = $2`, id, idRefPersonEmail).Scan(&row.prefix, &row.createdAt, &row.lastUsedAt, &expires)
		row.expiresAt = actRowParseOptionalTS(expires)
		return row, err == nil
	}
	lRow, lOK := load(lPool, lTokID)
	rRow, rOK := load(rPool, rTokID)
	if !lOK || !rOK {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "agent_tokens.id", lTokID, rTokID)
	actRowBindExactID(built, binder, lRoot, rRoot, "$.prefix", "agent_tokens.prefix", lRow.prefix, rRow.prefix)
	actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "agent_tokens.created_at", &lRow.createdAt, &rRow.createdAt, true)
	actRowBindExactTS(built, lRoot, rRoot, "$.last_used_at", "agent_tokens.last_used_at", lRow.lastUsedAt, rRow.lastUsedAt, true)
	actRowBindOwnRowTS(built, lRoot, rRoot, "$.expires_at", "agent_tokens.expires_at", lRow.expiresAt, rRow.expiresAt)
}

func actRowBindProjectRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lKey, rKey string, lRoot, rRoot any, built *identifierBuiltRequest,
) {
	if lKey == "" || rKey == "" {
		return
	}
	var lt, rt time.Time
	lErr := lPool.QueryRow(ctx, `SELECT created_at FROM projects WHERE key = $1`, lKey).Scan(&lt)
	rErr := rPool.QueryRow(ctx, `SELECT created_at FROM projects WHERE key = $1`, rKey).Scan(&rt)
	if lErr == nil && rErr == nil {
		actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "projects.created_at", &lt, &rt, true)
	}
}

// actRowAgentPins is the person's user_agent_pin rows, each pinned_at by session.
type actRowAgentPins map[string]time.Time

// actRowAgentPinHook is the exchange hook of an entry whose binder binds a pinned_at: the pin
// write, the mark write of an agent, and the agent state and mark list reads. Every form of a
// stack pins the one row of the person's broker session, so each side's pin binds as that side's
// own exchange left it (actRowCaseRecord.AgentPins). Any other entry's hook reads nothing.
func actRowAgentPinHook(entry identifierInventoryEntry, seq int64) identifierExchangeHook {
	read := entry.Method == http.MethodGet || entry.Method == http.MethodHead
	switch {
	case strings.Contains(entry.Pattern, "/me/agents/{session_id}/state"),
		strings.Contains(entry.Pattern, "/me/marks/{kind}/{id}") && strings.HasPrefix(entry.Branch, "kind:agent/"),
		read && (entry.Pattern == "/api/v1/me/agents/state" || entry.Pattern == "/api/v2/me/marks"):
		return identifierExchangeHook{Key: strconv.FormatInt(seq, 10), Read: actRowReadAgentPins}
	}
	return identifierExchangeHook{}
}

// actRowReadAgentPins reads every pin of the person: a mark list binds the pin of each agent its
// answer names, which no request names in advance.
func actRowReadAgentPins(ctx context.Context, at identifierExchangePoint) (any, error) {
	rows, err := at.Stack.Pool.Query(ctx, `SELECT session_id, pinned_at FROM user_agent_pin WHERE login = $1`, idRefPersonEmail)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pins := actRowAgentPins{}
	for rows.Next() {
		var session string
		var pinnedAt time.Time
		if err := rows.Scan(&session, &pinnedAt); err != nil {
			return nil, err
		}
		pins[session] = pinnedAt
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return pins, nil
}

// actRowTokenRow is one of the person's agent_tokens or agent_read_tokens rows: the table that
// holds it, its id, prefix and created_at, its last_used_at, nil while the token is unused, and its
// expires_at, nil on a build whose table has none.
type actRowTokenRow struct {
	table, id, prefix string
	createdAt         time.Time
	lastUsedAt        *time.Time
	expiresAt         *time.Time
}

// actRowTokenRows is the person's token rows by name.
type actRowTokenRows map[string]actRowTokenRow

// actRowTokenRowsHook is the exchange hook of a read of the person's token list, which answers
// each token's last_used_at: Dispatch stamps a token's use as it authenticates a request, at most
// once a minute (api/agent_tokens.go agentTokenUse, :45-48 at W 6cece6d2, :59-63 at B ccd91893), so a
// later request with the person's token can move it after the answer, and each listed token binds
// as that side's own exchange left it (actRowCaseRecord.TokenRows). Any other entry's hook reads
// nothing.
func actRowTokenRowsHook(entry identifierInventoryEntry, seq int64) identifierExchangeHook {
	if (entry.Method == http.MethodGet || entry.Method == http.MethodHead) && strings.HasSuffix(entry.Pattern, "/me/agent-tokens") {
		return identifierExchangeHook{Key: strconv.FormatInt(seq, 10), Read: actRowReadTokenRows}
	}
	return identifierExchangeHook{}
}

// actRowExchangeHook is the exchange hook of an entry: its pin hook (actRowAgentPinHook) where its
// binder binds a pin, and otherwise its token hook (actRowTokenRowsHook).
func actRowExchangeHook(entry identifierInventoryEntry, seq int64) identifierExchangeHook {
	if hook := actRowAgentPinHook(entry, seq); hook.Read != nil {
		return hook
	}
	return actRowTokenRowsHook(entry, seq)
}

func actRowReadTokenRows(ctx context.Context, at identifierExchangePoint) (any, error) {
	return actRowQueryTokenRows(ctx, at.Stack.Pool)
}

// actRowQueryTokenRows reads every token row of the person on pool; a name both tables hold is the
// agent_tokens row's.
func actRowQueryTokenRows(ctx context.Context, pool *pgxpool.Pool) (actRowTokenRows, error) {
	rows, err := pool.Query(ctx, `
		SELECT 'agent_tokens', name, id::text, prefix, created_at, last_used_at, `+actRowTokenExpiryColumn+` FROM agent_tokens t WHERE owner = $1
		UNION ALL
		SELECT 'agent_read_tokens', name, id::text, prefix, created_at, last_used_at, `+actRowTokenExpiryColumn+` FROM agent_read_tokens t WHERE owner = $1`, idRefPersonEmail)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := actRowTokenRows{}
	for rows.Next() {
		var name string
		var row actRowTokenRow
		var expires *string
		if err := rows.Scan(&row.table, &name, &row.id, &row.prefix, &row.createdAt, &row.lastUsedAt, &expires); err != nil {
			return nil, err
		}
		row.expiresAt = actRowParseOptionalTS(expires)
		if _, held := out[name]; !held || row.table == "agent_tokens" {
			out[name] = row
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// identifierBoundExchangeRead is what built's exchange hook read on stack right after the exchange
// whose answer a case binder binds, the request's own or, for a HEAD, its paired GET's, whose
// answer the comparison binds in the HEAD's place: the zero T where that read failed, was never
// made or read no T.
func identifierBoundExchangeRead[T any](stack *identifierRoleStack, built *identifierBuiltRequest) T {
	method := built.Method
	if strings.EqualFold(method, http.MethodHead) {
		method = http.MethodGet
	}
	var value T
	if read, ok := stack.exchangeReads(built.ExchangeHook.Key).value(method, identifierAfterExchange); ok {
		value, _ = read.(T)
	}
	return value
}

func actRowBindAgentPinRow(lPins, rPins actRowAgentPins, sessionID string, lRoot, rRoot any, built *identifierBuiltRequest) {
	lt, lok := lPins[sessionID]
	rt, rok := rPins[sessionID]
	if lok && rok {
		actRowBindExactTS(built, lRoot, rRoot, "$.pinned_at", "user_agent_pin.pinned_at", &lt, &rt, false)
	}
}

func actRowBindDocumentReadRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lArtID, rArtID string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lArtID == "" || rArtID == "" {
		return
	}
	var lt, rt time.Time
	lErr := lPool.QueryRow(ctx, `SELECT read_at FROM user_document_reads WHERE login = $1 AND artifact_id = $2::uuid`, idRefPersonEmail, lArtID).Scan(&lt)
	rErr := rPool.QueryRow(ctx, `SELECT read_at FROM user_document_reads WHERE login = $1 AND artifact_id = $2::uuid`, idRefPersonEmail, rArtID).Scan(&rt)
	actRowBindExactID(built, binder, lRoot, rRoot, "$.artifact_id", "artifacts.id", lArtID, rArtID)
	if lErr == nil && rErr == nil {
		actRowBindExactTS(built, lRoot, rRoot, "$.read_at", "user_document_reads.read_at", &lt, &rt, false)
	}
}

func actRowBindMarkRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lRec, rRec actRowCaseRecord, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	switch lRec.MarkKind {
	case "document":
		actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "artifacts.id", lRec.MarkTargetID, rRec.MarkTargetID)
		var lt, rt time.Time
		lErr := lPool.QueryRow(ctx, `SELECT read_at FROM user_document_reads WHERE login = $1 AND artifact_id = $2::uuid`, idRefPersonEmail, lRec.MarkTargetID).Scan(&lt)
		rErr := rPool.QueryRow(ctx, `SELECT read_at FROM user_document_reads WHERE login = $1 AND artifact_id = $2::uuid`, idRefPersonEmail, rRec.MarkTargetID).Scan(&rt)
		if lErr == nil && rErr == nil {
			actRowBindExactTS(built, lRoot, rRoot, "$.read_at", "user_document_reads.read_at", &lt, &rt, false)
		}
	case "agent":
		actRowBindAgentPinRow(lRec.AgentPins, rRec.AgentPins, idRefBrokerSession, lRoot, rRoot, built)
	case "thread":
		actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "comments.id", lRec.MarkTargetID, rRec.MarkTargetID)
		var lt, rt time.Time
		lErr := lPool.QueryRow(ctx, `SELECT read_through FROM user_threads WHERE login = $1 AND thread_id::text = $2`, idRefPersonEmail, lRec.MarkTargetID).Scan(&lt)
		rErr := rPool.QueryRow(ctx, `SELECT read_through FROM user_threads WHERE login = $1 AND thread_id::text = $2`, idRefPersonEmail, rRec.MarkTargetID).Scan(&rt)
		// The case restores the thread (actRowBuildMark sends dismissed false alone), and a restore
		// clears dismissed_at and nothing else (inboxRestoreThreads), so read_through is what the
		// trigger of the seeded comment stored for its writer (user_threads_record) before the
		// request ran.
		if lErr == nil && rErr == nil {
			actRowBindExactTS(built, lRoot, rRoot, "$.read_through", "user_threads.read_through", &lt, &rt, true)
		}
	case "message":
		actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "messages.id", lRec.MarkTargetID, rRec.MarkTargetID)
	case "ask":
		actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "asks.id", lRec.MarkTargetID, rRec.MarkTargetID)
	}
}

func TestActRowComparisonRejectsWrongRowBindings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	leftStore := storetest.Open(t)
	rightStore := storetest.Open(t)
	leftPool, err := pgxpool.New(ctx, leftStore.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(leftPool.Close)
	rightPool, err := pgxpool.New(ctx, rightStore.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rightPool.Close)
	seedDB := func(pool *pgxpool.Pool, tag string) (commentA, commentB, blockA, blockB string, tsA, tsB time.Time, tokA, tokB, prefA, prefB, tokIDA, tokIDB string, tokTsA time.Time) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO projects (key, name, default_assignee) VALUES ('CTRL', 'Control', $1)`, idRefPersonEmail); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO issues (key, project_key, number, title, rank, created_by) VALUES ('CTRL-1', 'CTRL', 1, 'Control issue', 'a0', '{"kind":"user","id":"ada@example.test"}')`); err != nil {
			t.Fatal(err)
		}
		var artID string
		if err := pool.QueryRow(ctx, `INSERT INTO artifacts (issue_key, project_key, slug, name, kind, created_by) VALUES ('CTRL-1', 'CTRL', 'spec', 'spec.md', 'doc', '{"kind":"user","id":"ada@example.test"}') RETURNING id::text`).Scan(&artID); err != nil {
			t.Fatal(err)
		}
		blockA = "00000000-0000-7000-8000-" + tag + "000000001"
		blockB = "00000000-0000-7000-8000-" + tag + "000000002"
		tsA = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
		tsB = time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)
		if tag == "bbb" {
			tsA = tsA.Add(2 * time.Second)
			tsB = tsB.Add(2 * time.Second)
		}
		anchorA := fmt.Sprintf(`{"artifact_id":%q,"block_id":%q}`, artID, blockA)
		anchorB := fmt.Sprintf(`{"artifact_id":%q,"block_id":%q}`, artID, blockB)
		if err := pool.QueryRow(ctx, `INSERT INTO comments (issue_key, author, body, anchor, created_at) VALUES ('CTRL-1', '{"kind":"user","id":"ada@example.test"}', 'A', $1::jsonb, $2) RETURNING id::text`, anchorA, tsA).Scan(&commentA); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO comments (issue_key, author, body, anchor, created_at) VALUES ('CTRL-1', '{"kind":"user","id":"ada@example.test"}', 'B', $1::jsonb, $2) RETURNING id::text`, anchorB, tsB).Scan(&commentB); err != nil {
			t.Fatal(err)
		}
		tokA = "dsp_" + tag + "AAAAsecret11111111"
		tokB = "dsp_" + tag + "BBBBsecret22222222"
		prefA = tokA[len("dsp_"):12]
		prefB = tokB[len("dsp_"):12]
		sumA := sha256.Sum256([]byte(tokA))
		sumB := sha256.Sum256([]byte(tokB))
		tokTsA = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
		if tag == "bbb" {
			tokTsA = tokTsA.Add(500 * time.Millisecond)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO agent_tokens (owner, name, token_hash, prefix, scopes, created_at) VALUES ($1, 'actrow-created-1', $2, $3, ARRAY['person'], $4) RETURNING id::text`,
			idRefPersonEmail, sumA[:], prefA, tokTsA).Scan(&tokIDA); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO agent_tokens (owner, name, token_hash, prefix, scopes, created_at) VALUES ($1, 'actrow-created-2', $2, $3, ARRAY['person'], $4) RETURNING id::text`,
			idRefPersonEmail, sumB[:], prefB, tokTsA.Add(time.Minute)).Scan(&tokIDB); err != nil {
			t.Fatal(err)
		}
		return
	}

	lCA, _, lBA, _, lTsA, _, lTokA, _, lPrefA, _, lTokIDA, _, lTokTsA := seedDB(leftPool, "aaa")
	rCA, rCB, rBA, rBB, rTsA, rTsB, rTokA, rTokB, rPrefA, rPrefB, rTokIDA, rTokIDB, rTokTsA := seedDB(rightPool, "bbb")

	runCommentCmp := func(rightID, rightBlock string, rightTS time.Time, extraKey, extraVal string) identifierComparisonResult {
		t.Helper()
		lObj := map[string]any{
			"id":         lCA,
			"anchor":     map[string]any{"block_id": lBA},
			"created_at": lTsA.Format(time.RFC3339Nano),
		}
		rObj := map[string]any{
			"id":         rightID,
			"anchor":     map[string]any{"block_id": rightBlock},
			"created_at": rightTS.Format(time.RFC3339Nano),
		}
		if extraKey != "" {
			lObj[extraKey] = lCA
			rObj[extraKey] = extraVal
		}
		lBytes, _ := json.Marshal(lObj)
		rBytes, _ := json.Marshal(rObj)
		lBytes = append(lBytes, '\n')
		rBytes = append(rBytes, '\n')
		built := identifierBuiltRequest{}
		binder := newIdentifierIDBinder()
		entry := identifierInventoryEntry{Method: http.MethodPut, Pattern: "/api/v2/comments/{id}/state"}
		actRowBindExplicit(t, entry, actRowCaseRecord{CommentID: lCA}, actRowCaseRecord{CommentID: rCA},
			leftPool, rightPool, lBytes, rBytes, &built, binder)
		return compareIdentifierAnswers(
			identifierObservedAnswer{Method: http.MethodPut, Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: lBytes},
			identifierObservedAnswer{Method: http.MethodPut, Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: rBytes},
			identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths},
		)
	}

	t.Run("matching-seeded-comment-passes", func(t *testing.T) {
		res := runCommentCmp(rCA, rBA, rTsA, "", "")
		if !res.Equal {
			t.Fatalf("matching seeded comment row failed: %v", res.Differences)
		}
	})
	t.Run("wrong-id-from-same-table-fails", func(t *testing.T) {
		res := runCommentCmp(rCB, rBA, rTsA, "", "")
		if res.Equal {
			t.Fatal("substituting another valid comments.id from the same table unexpectedly passed")
		}
		t.Logf("rejected wrong comments.id: %v", res.Differences)
	})
	t.Run("wrong-timestamp-from-same-table-fails", func(t *testing.T) {
		res := runCommentCmp(rCA, rBA, rTsB, "", "")
		if res.Equal {
			t.Fatal("substituting another valid comments.created_at from the same table unexpectedly passed")
		}
		t.Logf("rejected wrong comments.created_at: %v", res.Differences)
	})
	t.Run("wrong-anchor-block-from-unrelated-comment-fails", func(t *testing.T) {
		res := runCommentCmp(rCA, rBB, rTsA, "", "")
		if res.Equal {
			t.Fatal("substituting another valid comment's anchor.block_id unexpectedly passed")
		}
		t.Logf("rejected wrong comments.anchor.block_id: %v", res.Differences)
	})
	t.Run("undeclared-dynamic-field-is-never-guessed", func(t *testing.T) {
		res := runCommentCmp(rCA, rBA, rTsA, "unexpected_id", rCB)
		if res.Equal {
			t.Fatal("undeclared dynamic ID field was guessed instead of failing")
		}
		t.Logf("rejected undeclared field: %v", res.Differences)
	})

	lTokWin := identifierTimeWindow{Start: lTokTsA.Add(-time.Second), End: lTokTsA.Add(time.Second)}
	rTokWin := identifierTimeWindow{Start: rTokTsA.Add(-time.Second), End: rTokTsA.Add(time.Second)}
	// Each seeded row's expires_at is its column's default, so each side's differs from the other's.
	expiryOf := func(pool *pgxpool.Pool, id string) string {
		t.Helper()
		var at time.Time
		if err := pool.QueryRow(ctx, `SELECT expires_at FROM agent_tokens WHERE id = $1::uuid`, id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at.Format(time.RFC3339Nano)
	}
	lExpA, rExpA, rExpB := expiryOf(leftPool, lTokIDA), expiryOf(rightPool, rTokIDA), expiryOf(rightPool, rTokIDB)
	bindMintedToken := func(rightID, rightPref, rightTok, rightExpiry string) ([]byte, []byte, identifierBuiltRequest, *identifierIDBinder) {
		t.Helper()
		lBytes, _ := json.Marshal(map[string]any{
			"id": lTokIDA, "name": "actrow-created-1", "prefix": lPrefA, "token": lTokA,
			"scopes": []string{"person"}, "created_at": lTokTsA.Format(time.RFC3339Nano), "expires_at": lExpA,
		})
		rBytes, _ := json.Marshal(map[string]any{
			"id": rightID, "name": "actrow-created-1", "prefix": rightPref, "token": rightTok,
			"scopes": []string{"person"}, "created_at": rTokTsA.Format(time.RFC3339Nano), "expires_at": rightExpiry,
		})
		lBytes = append(lBytes, '\n')
		rBytes = append(rBytes, '\n')
		built := identifierBuiltRequest{}
		binder := newIdentifierIDBinder()
		entry := identifierInventoryEntry{Method: http.MethodPost, Pattern: "/api/v1/me/agent-tokens"}
		actRowBindExplicit(t, entry, actRowCaseRecord{CreatedTokenName: "actrow-created-1"}, actRowCaseRecord{CreatedTokenName: "actrow-created-1"},
			leftPool, rightPool, lBytes, rBytes, &built, binder)
		return lBytes, rBytes, built, binder
	}
	runTokenCmp := func(rightID, rightPref, rightTok, rightExpiry string) identifierComparisonResult {
		t.Helper()
		lBytes, rBytes, built, binder := bindMintedToken(rightID, rightPref, rightTok, rightExpiry)
		return compareIdentifierAnswers(
			identifierObservedAnswer{Method: http.MethodPost, Status: 201, Header: http.Header{"Content-Type": {"application/json"}}, Body: lBytes, Window: lTokWin},
			identifierObservedAnswer{Method: http.MethodPost, Status: 201, Header: http.Header{"Content-Type": {"application/json"}}, Body: rBytes, Window: rTokWin},
			identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths},
		)
	}

	t.Run("matching-minted-token-passes", func(t *testing.T) {
		res := runTokenCmp(rTokIDA, rPrefA, rTokA, rExpA)
		if !res.Equal || !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
			return b.Path == "$.expires_at" && b.Kind == "own-row-timestamp" && b.Source == "agent_tokens.expires_at"
		}) {
			t.Fatalf("matching minted token failed, or its expires_at bound to no row: %v", res.Differences)
		}
	})
	t.Run("wrong-minted-token-from-same-table-fails", func(t *testing.T) {
		res := runTokenCmp(rTokIDB, rPrefB, rTokB, rExpB)
		if res.Equal {
			t.Fatal("substituting another valid minted token from agent_tokens unexpectedly passed")
		}
		t.Logf("rejected wrong minted token: %v", res.Differences)
	})
	t.Run("minted-token-expiry-of-another-row-fails", func(t *testing.T) {
		res := runTokenCmp(rTokIDA, rPrefA, rTokA, rExpB)
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "$.expires_at ") }) {
			t.Fatalf("an expires_at of another row must stay a difference: %v", res.Differences)
		}
		t.Logf("must-fail control an expires_at of another row: %v", res.Differences)
	})

	lSumA, rSumA, rSumB := sha256.Sum256([]byte(lTokA)), sha256.Sum256([]byte(rTokA)), sha256.Sum256([]byte(rTokB))
	t.Run("minted-token-hash-binds-to-the-row-its-own-secret-matches", func(t *testing.T) {
		stored := func(id, prefix string, hash []byte) map[string][]r4TableRow {
			return map[string][]r4TableRow{"agent_tokens": {{Key: "id=" + id, Columns: map[string]any{
				"operation": "added",
				"after":     map[string]any{"id": id, "prefix": prefix, "token_hash": actRowTokenHashText(hash)},
			}}}}
		}
		equal := func(rightHash []byte) bool {
			lBytes, rBytes, built, binder := bindMintedToken(rTokIDA, rPrefA, rTokA, rExpA)
			return actRowCompareEffects(
				actRowEffectAnswer(lBytes, nil, lTokWin, stored(lTokIDA, lPrefA, lSumA[:]), nil),
				actRowEffectAnswer(rBytes, nil, rTokWin, stored(rTokIDA, rPrefA, rightHash), nil),
				built, binder,
			).Equal
		}
		if !equal(rSumA[:]) {
			t.Fatal("the stored hash of the row each side's own minted secret matches must bind")
		}
		if equal(rSumB[:]) {
			t.Fatal("the stored hash of another token's row must fail")
		}
	})

	lStack := &identifierRoleStack{Role: "W", Pool: leftPool}
	rStack := &identifierRoleStack{Role: "B", Pool: rightPool}
	var lastSeq int64
	newCase := func(lRec, rRec actRowCaseRecord) int64 {
		lastSeq++
		actRowUpdateCase(lastSeq, lStack, func(r *actRowCaseRecord) { *r = lRec })
		actRowUpdateCase(lastSeq, rStack, func(r *actRowCaseRecord) { *r = rRec })
		return lastSeq
	}
	// bindCase runs the case binder of seq's records on two answers with no body, as a refusal
	// build's W-to-B comparison runs it on a 204.
	bindCase := func(seq int64, method, pattern string) (identifierBuiltRequest, *identifierIDBinder) {
		t.Helper()
		built := identifierBuiltRequest{}
		binder := newIdentifierIDBinder()
		actRowBindRouteComparison(identifierInventoryEntry{Method: method, Pattern: pattern}, seq)(t, &built, lStack, rStack, httpAnswer{}, httpAnswer{}, binder)
		return built, binder
	}
	effectStart := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: effectStart, End: effectStart.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: effectStart.Add(time.Minute), End: effectStart.Add(time.Minute + 2*time.Second)}

	t.Run("seeded-token-prefix-and-hash-bind-through-each-side's-own-secret", func(t *testing.T) {
		revoked := func(win identifierTimeWindow, id, prefix string, hash []byte) map[string][]r4TableRow {
			before := map[string]any{"id": id, "prefix": prefix, "token_hash": actRowTokenHashText(hash), "revoked_at": nil}
			after := maps.Clone(before)
			after["revoked_at"] = win.Start.Add(time.Second).Format(time.RFC3339Nano)
			return map[string][]r4TableRow{"agent_tokens": {{Key: "id=" + id, Columns: map[string]any{"operation": "changed", "before": before, "after": after}}}}
		}
		equal := func(rightSecret, rightPrefix string) bool {
			seq := newCase(actRowCaseRecord{AgentTokenID: lTokIDA, AgentTokenSecret: lTokA}, actRowCaseRecord{AgentTokenID: rTokIDA, AgentTokenSecret: rightSecret})
			built, binder := bindCase(seq, http.MethodDelete, "/api/v1/me/agent-tokens/{id}")
			return actRowCompareEffects(
				actRowEffectAnswer(nil, nil, lWin, revoked(lWin, lTokIDA, lPrefA, lSumA[:]), nil),
				actRowEffectAnswer(nil, nil, rWin, revoked(rWin, rTokIDA, rightPrefix, rSumA[:]), nil),
				built, binder,
			).Equal
		}
		if !equal(rTokA, rPrefA) {
			t.Fatal("the prefix and hash of the token each side seeded, matched by the secret its own mint answered, must bind")
		}
		if equal(rTokB, rPrefA) {
			t.Fatal("a secret no row of the seeded token matches must bind nothing")
		}
		if equal(rTokA, rPrefB) {
			t.Fatal("another token's prefix must fail")
		}
	})

	t.Run("copied-seed-times-bind-to-each-side's-own-seeded-row", func(t *testing.T) {
		seedSources := func(pool *pgxpool.Pool, at time.Time) {
			t.Helper()
			for i, repo := range []string{"acme/widgets", "acme/other"} {
				created := at.Add(time.Duration(i) * time.Hour)
				if _, err := pool.Exec(ctx, `
					INSERT INTO spec_sources (project_key, repo, branch, created_by, created_at, updated_at)
					VALUES ('CTRL', $1, 'main', '{"kind":"user","id":"ada@example.test"}', $2, $3)`, repo, created, created.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
			}
		}
		lAt := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
		rAt := lAt.Add(3 * time.Second)
		seedSources(leftPool, lAt)
		seedSources(rightPool, rAt)
		note := func(stack *identifierRoleStack, seq int64, repo string) {
			actRowNoteSeedTimes(t, &identifierCaseEnv{Stack: stack, Seq: seq}, "spec_sources", []string{"created_at", "updated_at"},
				"project_key = $1 AND repo = $2", "CTRL", repo)
		}
		// removed is what the DELETE of acme/widgets wrote and published: the source as it stood.
		removed := func(id int, created time.Time) (map[string][]r4TableRow, map[string][]map[string]any) {
			payload := map[string]any{"deleted": true, "source": map[string]any{
				"repo": "acme/widgets", "created_at": created.Format(time.RFC3339Nano), "updated_at": created.Add(time.Second).Format(time.RFC3339Nano),
			}}
			data, err := json.Marshal(map[string]any{"event_id": "dispatch-1", "type": "settings.spec_source.updated", "payload": payload})
			if err != nil {
				t.Fatal(err)
			}
			return map[string][]r4TableRow{"events": {{Key: fmt.Sprintf("id=%d", id), Columns: map[string]any{
					"operation": "added",
					"after":     map[string]any{"id": json.Number(strconv.Itoa(id)), "type": "settings.spec_source.updated", "payload": payload},
				}}}},
				map[string][]map[string]any{"nats": {actRowNATSMessage(string(data))}}
		}
		equal := func(rightRepo string, noted bool) bool {
			seq := newCase(actRowCaseRecord{}, actRowCaseRecord{})
			if noted {
				note(lStack, seq, "acme/widgets")
				note(rStack, seq, rightRepo)
			}
			built, binder := bindCase(seq, http.MethodDelete, "/api/v1/projects/{key}/spec-sources/{owner}/{repo}")
			lTables, lCalls := removed(5, lAt)
			rTables, rCalls := removed(9, rAt)
			return actRowCompareEffects(actRowEffectAnswer(nil, nil, lWin, lTables, lCalls), actRowEffectAnswer(nil, nil, rWin, rTables, rCalls), built, binder).Equal
		}
		if !equal("acme/widgets", true) {
			t.Fatal("the times the request copied from each side's own seeded row must bind as times it found")
		}
		if equal("acme/other", true) {
			t.Fatal("the times of another seeded row must fail")
		}
		if equal("acme/widgets", false) {
			t.Fatal("a copied time no seed declares must fail")
		}
	})

	t.Run("request-path-lens-binds-to-each-side's-own-lens", func(t *testing.T) {
		const lNode, rNode, otherNode = "0195d1a0-3242-4000-8000-00000000c0a1", "0195d1a0-3242-4000-8000-00000000c0a2", "0195d1a0-3242-4000-8000-00000000c0a3"
		stored := func(node string) map[string][]r4TableRow {
			return map[string][]r4TableRow{"request_keys": {{Key: "key=actrow-lens", Columns: map[string]any{
				"operation": "added",
				"after":     map[string]any{"path": "/api/v1/issues/CTRL-1/nodes/dispatch://lens/" + node + "/settle"},
			}}}}
		}
		equal := func(rRec actRowCaseRecord, rightNode string) bool {
			built, binder := bindCase(newCase(actRowCaseRecord{NodeID: lNode}, rRec), http.MethodPost, "/api/v1/issues/{key}/nodes/{id}/settle")
			return actRowCompareEffects(actRowEffectAnswer(nil, nil, lWin, stored(lNode), nil), actRowEffectAnswer(nil, nil, rWin, stored(rightNode), nil), built, binder).Equal
		}
		if !equal(actRowCaseRecord{NodeID: rNode}, rNode) {
			t.Fatal("the path naming each side's own lens must bind")
		}
		if equal(actRowCaseRecord{NodeID: rNode}, otherNode) {
			t.Fatal("a path naming another lens must fail")
		}
		if equal(actRowCaseRecord{}, rNode) {
			t.Fatal("a path whose case recorded no lens must fail")
		}
	})

	t.Run("removed-document-node-cause-binds-to-each-side's-own-creation-event", func(t *testing.T) {
		const nodeID = "CTRL-1/document-1-md"
		// removal is what B's or H's delete of the case's seeded document writes on a side whose
		// events sequence drew created for the upload that made the document and the next id for the
		// removal: its artifact.removed event, and the document's node stated gone under that event,
		// whose before image names the creation event.
		removal := func(win identifierTimeWindow, created int) *identifierRequestEffectDelta {
			removed := created + 1
			image := func(state string, cause int) map[string]any {
				return map[string]any{"kind": "artifact", "id": nodeID, "state": state, "source_event": json.Number(strconv.Itoa(cause))}
			}
			return &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{
					"events": {{Key: fmt.Sprintf("id=%d", removed), Columns: map[string]any{"operation": "added", "after": map[string]any{
						"id": json.Number(strconv.Itoa(removed)), "issue_key": "CTRL-1", "type": "artifact.removed", "payload": map[string]any{"name": "document-1.md"},
					}}}},
					"graph_nodes": {{Key: "kind=artifact,id=" + nodeID, Columns: map[string]any{"operation": "changed", "before": image("live", created), "after": image("gone", removed)}}},
				},
				Probes: map[string]int64{}, Calls: map[string][]map[string]any{}, Window: win,
			}
		}
		compare := func(rRec actRowCaseRecord) identifierComparisonResult {
			built, binder := bindCase(newCase(actRowCaseRecord{ArtifactEventID: "49"}, rRec), http.MethodDelete, "/api/v1/artifacts/{id}")
			answer := func(win identifierTimeWindow) identifierObservedAnswer {
				return identifierObservedAnswer{Method: http.MethodDelete, Status: http.StatusNoContent, Header: http.Header{}, Window: win}
			}
			built.inventoryEffects = removal(rWin, 46)
			return identifierRefusalBuildBToH(answer(lWin), answer(rWin), identifierBuiltRequest{inventoryEffects: removal(lWin, 49)}, built, binder, identifierEffectConfig{})
		}
		if res := compare(actRowCaseRecord{ArtifactEventID: "46"}); !res.Equal {
			t.Fatalf("the node's cause each side's own upload created must bind: %v", res.Differences)
		}
		causeDiffers := func(res identifierComparisonResult) bool {
			return slices.ContainsFunc(res.Differences, func(d string) bool {
				return strings.HasPrefix(d, "table:graph_nodes[kind=artifact,id="+nodeID+"].before.source_event")
			})
		}
		for name, rRec := range map[string]actRowCaseRecord{
			"an-earlier-event-of-the-right-side": {ArtifactEventID: "45"},
			"no-recorded-creation-event":         {},
		} {
			res := compare(rRec)
			if res.Equal || !causeDiffers(res) {
				t.Errorf("%s: the node's before cause must stay a difference: %v", name, res.Differences)
			}
			t.Logf("%s rejected: %v", name, res.Differences)
		}
	})

	t.Run("rewrite-run-binds-to-the-rewrite-of-each-side's-own-ask", func(t *testing.T) {
		seedRewrites := func(pool *pgxpool.Pool) (askID, run, otherRun string) {
			t.Helper()
			var runs [2]string
			for i := range runs {
				var ask string
				if err := pool.QueryRow(ctx, `
					INSERT INTO asks (issue_key, author, question, state)
					VALUES ('CTRL-1', '{"kind":"user","id":"ada@example.test"}', $1, 'open') RETURNING id::text`, fmt.Sprintf("Rewrite control %d?", i)).Scan(&ask); err != nil {
					t.Fatal(err)
				}
				if err := pool.QueryRow(ctx, `
					INSERT INTO ask_rewrites (ask_id, run, state, asked_by, original)
					VALUES ($1::uuid, gen_random_uuid(), 'rewriting', '{}'::jsonb, '{}'::jsonb) RETURNING run::text`, ask).Scan(&runs[i]); err != nil {
					t.Fatal(err)
				}
				if i == 0 {
					askID = ask
				}
			}
			return askID, runs[0], runs[1]
		}
		lAsk, lRun, _ := seedRewrites(leftPool)
		rAsk, rRun, rOtherRun := seedRewrites(rightPool)
		equal := func(rightRun string) bool {
			body := func(ask string) []byte { return []byte(`{"ask_id":"` + ask + `"}` + "\n") }
			lBody, rBody := body(lAsk), body(rAsk)
			built := identifierBuiltRequest{}
			binder := newIdentifierIDBinder()
			entry := identifierInventoryEntry{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/rewrites"}
			actRowBindExplicit(t, entry, actRowCaseRecord{AskID: lAsk}, actRowCaseRecord{AskID: rAsk}, leftPool, rightPool, lBody, rBody, &built, binder)
			stored := func(ask, run string) map[string][]r4TableRow {
				return map[string][]r4TableRow{"ask_rewrites": {{Key: "ask_id=" + ask, Columns: map[string]any{
					"operation": "added",
					"after":     map[string]any{"ask_id": ask, "run": run, "state": "rewriting"},
				}}}}
			}
			return actRowCompareEffects(actRowEffectAnswer(lBody, nil, lWin, stored(lAsk, lRun), nil), actRowEffectAnswer(rBody, nil, rWin, stored(rAsk, rightRun), nil), built, binder).Equal
		}
		if !equal(rRun) {
			t.Fatal("the run of the rewrite each side's request started on its own ask must bind")
		}
		if equal(rOtherRun) {
			t.Fatal("the run of another ask's rewrite must fail")
		}
	})

	t.Run("rebuilt-block-ids-bind-one-to-one-by-type-and-text", func(t *testing.T) {
		type block struct{ id, kind, sum string }
		seedBlocks := func(pool *pgxpool.Pool, blocks []block) string {
			t.Helper()
			var artID string
			if err := pool.QueryRow(ctx, `INSERT INTO artifacts (issue_key, project_key, slug, name, kind, created_by) VALUES ('CTRL-1', 'CTRL', 'rebuild', 'rebuild.md', 'doc', '{"kind":"user","id":"ada@example.test"}') RETURNING id::text`).Scan(&artID); err != nil {
				t.Fatal(err)
			}
			for _, b := range blocks {
				if _, err := pool.Exec(ctx, `
					INSERT INTO document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
					VALUES ($1::uuid, $2, $3, $4, $5, '', 1, now())`, artID, b.id, "dispatch://CTRL-1/rebuild#"+b.id, b.kind, b.sum); err != nil {
					t.Fatal(err)
				}
			}
			return artID
		}
		const (
			lPara, rPara, rOtherPara = "0195d1a0-3242-4000-8000-00000000b0a1", "0195d1a0-3242-4000-8000-00000000b1a1", "0195d1a0-3242-4000-8000-00000000b1a2"
			lTieA, lTieB             = "0195d1a0-3242-4000-8000-00000000b0b1", "0195d1a0-3242-4000-8000-00000000b0b2"
			rTieA, rTieB             = "0195d1a0-3242-4000-8000-00000000b1b1", "0195d1a0-3242-4000-8000-00000000b1b2"
			lHead, rHeadA, rHeadB    = "0195d1a0-3242-4000-8000-00000000b0c1", "0195d1a0-3242-4000-8000-00000000b1c1", "0195d1a0-3242-4000-8000-00000000b1c2"
		)
		lArt := seedBlocks(leftPool, []block{{lPara, "paragraph", "sum-1"}, {lTieA, "paragraph", "sum-3"}, {lTieB, "paragraph", "sum-3"}, {lHead, "heading", "sum-4"}})
		rArt := seedBlocks(rightPool, []block{
			{rPara, "paragraph", "sum-1"}, {rOtherPara, "paragraph", "sum-2"}, {rTieA, "paragraph", "sum-3"}, {rTieB, "paragraph", "sum-3"},
			{rHeadA, "heading", "sum-4"}, {rHeadB, "heading", "sum-4"},
		})
		equal := func(pattern, lBlock, rBlock string) bool {
			built, binder := bindCase(newCase(actRowCaseRecord{ArtifactID: lArt}, actRowCaseRecord{ArtifactID: rArt}), http.MethodPost, pattern)
			sent := func(block string) map[string][]map[string]any {
				return map[string][]map[string]any{"nats": {actRowNATSMessage(`{"event_id":"dispatch-1","blockId":"` + block + `"}`)}}
			}
			return actRowCompareEffects(actRowEffectAnswer(nil, nil, lWin, nil, sent(lBlock)), actRowEffectAnswer(nil, nil, rWin, nil, sent(rBlock)), built, binder).Equal
		}
		for _, pattern := range []string{"/api/v1/artifacts/{id}/rebuild", "/api/v2/artifacts/{id}/rebuilds"} {
			if !equal(pattern, lPara, rPara) {
				t.Errorf("%s: the one block of a type and text on each side must bind", pattern)
			}
		}
		for name, pair := range map[string][2]string{
			"a-block-of-other-text":           {lPara, rOtherPara},
			"two-alike-blocks-on-each-side":   {lTieA, rTieA},
			"two-alike-blocks-crosswise":      {lTieA, rTieB},
			"two-alike-blocks-on-the-right":   {lHead, rHeadA},
			"another-route's-case-binds-none": {lPara, rPara},
		} {
			pattern := "/api/v1/artifacts/{id}/rebuild"
			if name == "another-route's-case-binds-none" {
				pattern = "/api/v1/artifacts/{id}/restores"
			}
			if equal(pattern, pair[0], pair[1]) {
				t.Errorf("%s: the block ids must fail", name)
			}
		}
	})

	t.Run("thread-read-through-binds-to-each-side's-own-thread-as-the-restore-found-it", func(t *testing.T) {
		equal := func(rightThread string, rightRead time.Time) bool {
			body := func(thread string, read time.Time) []byte {
				b, err := json.Marshal(map[string]any{"id": thread, "read_through": read.Format(time.RFC3339Nano)})
				if err != nil {
					t.Fatal(err)
				}
				return append(b, '\n')
			}
			lBody, rBody := body(lCA, lTsA), body(rCA, rightRead)
			built := identifierBuiltRequest{}
			binder := newIdentifierIDBinder()
			entry := identifierInventoryEntry{Method: http.MethodPatch, Pattern: "/api/v2/me/marks/{kind}/{id}"}
			actRowBindExplicit(t, entry, actRowCaseRecord{MarkKind: "thread", MarkTargetID: lCA}, actRowCaseRecord{MarkKind: "thread", MarkTargetID: rightThread},
				leftPool, rightPool, lBody, rBody, &built, binder)
			return compareIdentifierAnswers(
				identifierObservedAnswer{Method: http.MethodPatch, Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: lBody, Window: lWin},
				identifierObservedAnswer{Method: http.MethodPatch, Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: rBody, Window: rWin},
				identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths},
			).Equal
		}
		if !equal(rCA, rTsA) {
			t.Fatal("the read mark each side's own thread held before its window must bind")
		}
		if equal(rCB, rTsA) {
			t.Fatal("a case whose mark names another thread must fail")
		}
		if equal(rCA, rTsB) {
			t.Fatal("another thread's read mark must fail")
		}
	})

	commentBody := func(t *testing.T, commentID string, extra map[string]any) []byte {
		t.Helper()
		obj := map[string]any{"id": commentID, "body": "A", "indexed": false, "blocks": []any{}}
		maps.Copy(obj, extra)
		b, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		return append(b, '\n')
	}
	commentETag := func(t *testing.T, body []byte) string {
		t.Helper()
		tag, ok := actRowCommentBodyETag(body, 0)
		if !ok {
			t.Fatalf("no comment body ETag of %s", body)
		}
		return tag
	}
	bindCommentBody := func(lBody, rBody []byte) (identifierBuiltRequest, *identifierIDBinder) {
		t.Helper()
		built := identifierBuiltRequest{}
		binder := newIdentifierIDBinder()
		entry := identifierInventoryEntry{Method: http.MethodPut, Pattern: "/api/v2/comments/{id}/body"}
		actRowBindExplicit(t, entry, actRowCaseRecord{CommentID: lCA}, actRowCaseRecord{CommentID: rCA}, leftPool, rightPool, lBody, rBody, &built, binder)
		return built, binder
	}

	t.Run("comment-body-etags-derive-from-each-side's-own-answer-when-the-bodies-differ", func(t *testing.T) {
		lBody := commentBody(t, lCA, nil)
		rBody := commentBody(t, rCA, map[string]any{"write_recipients": map[string]any{"known": true, "items": []any{}, "event_ids": []any{}}})
		compare := func(rightTag string) identifierComparisonResult {
			built, binder := bindCommentBody(lBody, rBody)
			answer := func(body []byte, tag string, win identifierTimeWindow) identifierObservedAnswer {
				return identifierObservedAnswer{Method: http.MethodPut, Status: 200, Header: http.Header{"Content-Type": {"application/json"}, "Etag": {tag}}, Body: body, Window: win}
			}
			return actRowCompareEffects(answer(lBody, commentETag(t, lBody), lWin), answer(rBody, rightTag, rWin), built, binder)
		}
		etagDiffers := func(res identifierComparisonResult) bool {
			return slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "header:Etag") })
		}
		res := compare(commentETag(t, rBody))
		if etagDiffers(res) || !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool { return b.Path == "header:Etag" && b.Kind == "derived-etag" }) {
			t.Fatalf("each side's ETag must bind as derived from its own answer while the bodies differ: %v", res.Differences)
		}
		if !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "write_recipients") }) {
			t.Fatalf("the body difference must stay reported at its own path: %v", res.Differences)
		}
		if !etagDiffers(compare(commentETag(t, commentBody(t, lCA, nil)))) {
			t.Fatal("a right ETag derived from the left comment must fail")
		}
	})

	t.Run("stored-comment-body-etags-derive-from-each-side's-own-stored-answer", func(t *testing.T) {
		lBody, rBody := commentBody(t, lCA, nil), commentBody(t, rCA, nil)
		equal := func(rightStoredTag string) bool {
			built, binder := bindCommentBody(lBody, rBody)
			stored := func(body []byte, tag string) map[string][]r4TableRow {
				return map[string][]r4TableRow{"request_keys": {{Key: "key=actrow-comment-body", Columns: map[string]any{
					"operation": "added",
					"after":     map[string]any{"headers": map[string]any{"Etag": []any{tag}}, "response": identifierEffectPayload(body)},
				}}}}
			}
			etag := func(body []byte) http.Header { return http.Header{"Etag": {commentETag(t, body)}} }
			return actRowCompareEffects(
				actRowEffectAnswer(lBody, etag(lBody), lWin, stored(lBody, commentETag(t, lBody)), nil),
				actRowEffectAnswer(rBody, etag(rBody), rWin, stored(rBody, rightStoredTag), nil),
				built, binder,
			).Equal
		}
		if !equal(commentETag(t, rBody)) {
			t.Fatal("each side's stored ETag derived from its own stored answer must bind")
		}
		if equal(commentETag(t, lBody)) {
			t.Fatal("a right stored ETag derived from the left comment must fail")
		}
	})
}

// actRowEffectAnswer is an answer of body whose request wrote the rows tables holds and made the
// calls calls holds inside its capture window win, as the inventory's effect capture records them.
func actRowEffectAnswer(body []byte, header http.Header, win identifierTimeWindow, tables map[string][]r4TableRow, calls map[string][]map[string]any) identifierObservedAnswer {
	h := http.Header{"Content-Type": {"application/json"}}
	maps.Copy(h, header)
	if tables == nil {
		tables = map[string][]r4TableRow{}
	}
	if calls == nil {
		calls = map[string][]map[string]any{}
	}
	return identifierObservedAnswer{
		Method: http.MethodPost, Status: http.StatusOK, Header: h, Body: body, Window: win,
		RequestEffects: &identifierRequestEffectDelta{Tables: tables, Probes: map[string]int64{}, Calls: calls, Window: win},
	}
}

// actRowNATSMessage is a notification a request published with data, as the effect capture
// records it.
func actRowNATSMessage(data string) map[string]any {
	return map[string]any{
		"stream": "S", "sequence": json.Number("1"), "subject": "notifications.dispatch.issue.CTRL-1.event",
		"headers": map[string]any{}, "data": identifierEffectPayload([]byte(data)),
	}
}

// actRowCompareEffects compares W's answer and its request's effects with B's as a refusal
// build's W-to-B comparison does (identifierRefusalBuildWToBConfig), by what the case's binder
// declared and bound.
func actRowCompareEffects(w, b identifierObservedAnswer, built identifierBuiltRequest, binder *identifierIDBinder) identifierComparisonResult {
	return compareIdentifierAnswersUnrecorded(w, b, identifierRefusalBuildWToBConfig(w, b, identifierRefusalBuildWToB{
		Binder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths, DeriveETag: built.DeriveETag,
	}))
}

func TestActRowBroadcastWriteBindingsRejectWrongRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	openPool := func() *pgxpool.Pool {
		t.Helper()
		database := storetest.Open(t)
		pool, err := pgxpool.New(ctx, database.Pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	leftPool, rightPool := openPool(), openPool()
	type seeded struct {
		broadcastID, messageID, otherMessageID, tokenID, otherTokenID string
		envelope, otherEnvelope                                       string
		at                                                            time.Time
	}
	seed := func(pool *pgxpool.Pool, tag string) seeded {
		t.Helper()
		row := seeded{at: time.Date(2026, 12, 13, 16, 0, 0, 0, time.UTC)}
		envelope := func(name string) string {
			sum := sha256.Sum256([]byte(tag + name))
			return hex.EncodeToString(sum[:16])
		}
		row.envelope, row.otherEnvelope = envelope("envelope"), envelope("other envelope")
		if tag == "right" {
			row.at = row.at.Add(time.Second)
		}
		for i, name := range []string{"idref-person", "unrelated-token"} {
			sum := sha256.Sum256([]byte(tag + name))
			var id string
			if err := pool.QueryRow(ctx, `
				INSERT INTO agent_tokens (owner, name, token_hash, prefix, scopes)
				VALUES ($1, $2, $3, $4, ARRAY['person']) RETURNING id::text`,
				idRefPersonEmail, name, sum[:], tag+name).Scan(&id); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				row.tokenID = id
			} else {
				row.otherTokenID = id
			}
		}
		if err := pool.QueryRow(ctx, `
			INSERT INTO broadcasts (author, body, delivery, created_at)
			VALUES ('{"kind":"user","id":"ada@example.test"}', 'Binding broadcast', 'steer', $1)
			RETURNING id::text`, row.at).Scan(&row.broadcastID); err != nil {
			t.Fatal(err)
		}
		for i := range 2 {
			var broadcastID *string
			if i == 0 {
				broadcastID = &row.broadcastID
			}
			var id string
			if err := pool.QueryRow(ctx, `
				INSERT INTO messages (author, body, target, broadcast_id, broadcast_position, created_at)
				VALUES ('{"kind":"user","id":"ada@example.test"}', 'Binding message', $1, $2::uuid, 0, $3)
				RETURNING id::text`, "session:"+actRowBroadcastTarget, broadcastID, row.at).Scan(&id); err != nil {
				t.Fatal(err)
			}
			envelopeID := row.envelope
			if i == 0 {
				row.messageID = id
			} else {
				row.otherMessageID, envelopeID = id, row.otherEnvelope
			}
			if _, err := pool.Exec(ctx, `
				INSERT INTO message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, created_at)
				VALUES ($1::uuid, 1, 'steer', $2, 'sent', $3, $4)`, id, actRowBroadcastTarget, envelopeID, row.at); err != nil {
				t.Fatal(err)
			}
		}
		return row
	}
	left, right := seed(leftPool, "left"), seed(rightPool, "right")
	encode := func(row seeded, tokenID, itemID string) []byte {
		actor := map[string]any{"act": map[string]string{"token_id": tokenID}}
		body, err := json.Marshal(map[string]any{
			"id": row.broadcastID, "created_at": row.at.Format(time.RFC3339Nano), "author": actor,
			"recipients": []any{map[string]any{"message": map[string]any{
				"id": row.messageID, "broadcast_id": row.broadcastID, "author": actor,
				"created_at": row.at.Format(time.RFC3339Nano),
				"deliveries": []any{map[string]any{
					"message_id": row.messageID, "created_at": row.at.Format(time.RFC3339Nano),
					"requested_by": actor,
				}},
			}}},
			"write_recipients": map[string]any{
				"known": true, "event_ids": []int{},
				"items": []any{map[string]any{
					"kind": "session", "id": actRowBroadcastTarget, "state": "attempted",
					"attempts": []any{map[string]any{
						"item_id": itemID, "target": "session:" + actRowBroadcastTarget, "state": "sent",
						"delivery": "steer", "session_id": actRowBroadcastTarget, "kept": false, "attempt": 1,
					}},
				}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return append(body, '\n')
	}
	bind := func(lBody, rBody []byte) (identifierBuiltRequest, *identifierIDBinder) {
		t.Helper()
		built := identifierBuiltRequest{}
		binder := newIdentifierIDBinder()
		entry := identifierInventoryEntry{Method: http.MethodPost, Pattern: "/api/v2/broadcasts"}
		record := actRowCaseRecord{BroadcastBody: "Binding broadcast"}
		actRowBindExplicit(t, entry, record, record, leftPool, rightPool, lBody, rBody, &built, binder)
		return built, binder
	}
	compare := func(rightTokenID, rightItemID string) identifierComparisonResult {
		t.Helper()
		lBody, rBody := encode(left, left.tokenID, left.messageID), encode(right, rightTokenID, rightItemID)
		built, binder := bind(lBody, rBody)
		return compareIdentifierAnswers(
			identifierObservedAnswer{Method: http.MethodPost, Status: 201, Header: http.Header{"Content-Type": {"application/json"}}, Body: lBody, Window: identifierTimeWindow{Start: left.at, End: left.at}},
			identifierObservedAnswer{Method: http.MethodPost, Status: 201, Header: http.Header{"Content-Type": {"application/json"}}, Body: rBody, Window: identifierTimeWindow{Start: right.at, End: right.at}},
			identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths},
		)
	}
	t.Run("matching-broadcast-write-passes", func(t *testing.T) {
		if res := compare(right.tokenID, right.messageID); !res.Equal {
			t.Fatalf("matching broadcast write failed: %v", res.Differences)
		}
	})
	t.Run("wrong-actor-token-from-same-table-fails", func(t *testing.T) {
		res := compare(right.otherTokenID, right.messageID)
		if res.Equal {
			t.Fatal("an unrelated personal token passed broadcast comparison")
		}
		t.Logf("rejected unrelated actor token: %v", res.Differences)
	})
	t.Run("receipt-item-from-unrelated-message-fails", func(t *testing.T) {
		res := compare(right.tokenID, right.otherMessageID)
		if res.Equal {
			t.Fatal("an unrelated message passed broadcast receipt comparison")
		}
		t.Logf("rejected unrelated receipt item: %v", res.Differences)
	})
	t.Run("delivery-envelopes-bind-to-each-side's-own-delivery-of-the-message", func(t *testing.T) {
		// The answers name no envelope, as a broadcast's do: only each side's delivery row holds it.
		published := func(row seeded, envelope string) (map[string][]r4TableRow, map[string][]map[string]any) {
			return map[string][]r4TableRow{"message_deliveries": {{Key: "message_id=" + row.messageID + ",attempt=1", Columns: map[string]any{
					"operation": "added",
					"after":     map[string]any{"message_id": row.messageID, "attempt": json.Number("1"), "envelope_id": envelope},
				}}}},
				map[string][]map[string]any{"nats": {actRowNATSMessage(`{"event_id":"` + envelope + `"}`)}}
		}
		equal := func(rightEnvelope string) bool {
			lBody, rBody := encode(left, left.tokenID, left.messageID), encode(right, right.tokenID, right.messageID)
			built, binder := bind(lBody, rBody)
			lTables, lCalls := published(left, left.envelope)
			rTables, rCalls := published(right, rightEnvelope)
			return actRowCompareEffects(
				actRowEffectAnswer(lBody, nil, identifierTimeWindow{Start: left.at, End: left.at}, lTables, lCalls),
				actRowEffectAnswer(rBody, nil, identifierTimeWindow{Start: right.at, End: right.at}, rTables, rCalls),
				built, binder,
			).Equal
		}
		if !equal(right.envelope) {
			t.Fatal("the envelope of each side's own delivery of the message must bind")
		}
		if equal(right.otherEnvelope) {
			t.Fatal("the envelope of another message's delivery must fail")
		}
		if equal(strings.Repeat("ab", 16)) {
			t.Fatal("an envelope id no delivery row holds must fail")
		}
	})
}

// TestActRowAgentPinsBindTheirOwnRequestsRead holds each pinned_at an agent pin route answers to the
// pin the case's exchange hook read on the answering side's own stack right after that side's own
// exchange, the paired GET's for a HEAD. Every form of a stack pins the one row of the person's
// broker session again, so the pin a later form wrote, the other side's pin, and a pin no read or
// only a failed read holds each leave pinned_at unbound, a difference.
func TestActRowAgentPinsBindTheirOwnRequestsRead(t *testing.T) {
	t.Parallel()
	const seq = 3242038
	start := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	pinnedAt := func(at time.Time) string { return `"pinned_at":"` + at.Format(time.RFC3339Nano) + `"` }
	agent := `"kind":"agent","id":"` + idRefBrokerSession + `","pinned":true,`
	inWindow := func(win identifierTimeWindow) time.Time { return win.Start.Add(time.Second) }
	routes := []struct {
		name  string
		entry identifierInventoryEntry
		rec   actRowCaseRecord
		// read is the method of the exchange whose answer the binder binds.
		read   string
		path   string
		pinned func(win identifierTimeWindow) time.Time
		body   func(at time.Time) []byte
	}{
		{
			name: "agent-state-write", read: http.MethodPut, path: "$.pinned_at", pinned: inWindow,
			entry: identifierInventoryEntry{Method: http.MethodPut, Pattern: "/api/v1/me/agents/{session_id}/state", Branch: "person-token"},
			body:  func(at time.Time) []byte { return []byte(`{"unread_replies":0,` + pinnedAt(at) + "}\n") },
		},
		{
			name: "agent-mark-write", read: http.MethodPatch, path: "$.pinned_at", pinned: inWindow,
			entry: identifierInventoryEntry{Method: http.MethodPatch, Pattern: "/api/v2/me/marks/{kind}/{id}", Branch: "kind:agent/person-token"},
			rec:   actRowCaseRecord{MarkKind: "agent", MarkTargetID: idRefBrokerSession},
			body:  func(at time.Time) []byte { return []byte("{" + agent + pinnedAt(at) + "}\n") },
		},
		{
			name: "mark-list-head", read: http.MethodGet, path: "$.items[0].pinned_at",
			entry:  identifierInventoryEntry{Method: http.MethodHead, Pattern: "/api/v2/me/marks", Version: 2, Branch: "person-token"},
			pinned: func(win identifierTimeWindow) time.Time { return win.Start.Add(-time.Hour) },
			body:   func(at time.Time) []byte { return []byte(`{"items":[{` + agent + pinnedAt(at) + "}]}\n") },
		},
		{
			name: "agent-state-read", read: http.MethodGet, path: "$." + idRefBrokerSession + ".pinned_at",
			entry:  identifierInventoryEntry{Method: http.MethodGet, Pattern: "/api/v1/me/agents/state", Branch: "person-token"},
			pinned: func(win identifierTimeWindow) time.Time { return win.Start.Add(-time.Hour) },
			body: func(at time.Time) []byte {
				return []byte(`{"` + idRefBrokerSession + `":{"unread_replies":0,` + pinnedAt(at) + "}}\n")
			},
		},
	}
	t.Run("only-an-entry-whose-binder-binds-a-pin-reads-pins", func(t *testing.T) {
		for _, route := range routes {
			if hook := actRowAgentPinHook(route.entry, seq); hook.Read == nil || hook.Key != strconv.Itoa(seq) {
				t.Errorf("%s: hook key %q reads=%t, want key %d and a read", route.name, hook.Key, hook.Read != nil, seq)
			}
		}
		for _, entry := range []identifierInventoryEntry{
			{Method: http.MethodPatch, Pattern: "/api/v2/me/marks/{kind}/{id}", Branch: "kind:issue/person-token"},
			{Method: http.MethodPatch, Pattern: "/api/v2/me/marks", Branch: "items/person-token"},
			{Method: http.MethodGet, Pattern: "/api/v1/me/agent-tokens", Branch: "person-token"},
		} {
			if hook := actRowAgentPinHook(entry, seq); hook.Read != nil || hook.Key != "" {
				t.Errorf("%s %s (%s) binds no pin, yet its hook reads under key %q", entry.Method, entry.Pattern, entry.Branch, hook.Key)
			}
		}
	})
	for _, route := range routes {
		lAt, rAt := route.pinned(lWin), route.pinned(rWin)
		lLater, rLater := lAt.Add(30*time.Minute), rAt.Add(30*time.Minute)
		pins := func(at time.Time) actRowAgentPins { return actRowAgentPins{idRefBrokerSession: at} }
		own := func(at time.Time) []identifierExchangeRead {
			return []identifierExchangeRead{{Method: route.read, Moment: identifierAfterExchange, Value: pins(at)}}
		}
		failed := own(rAt)
		failed[0].Err = errors.New("read failed")
		// compare binds the two answers from the reads each stack holds for the case. Each stack
		// also holds what a later form pinned, under that form's own key, and for a HEAD the HEAD's
		// own read, which holds the later pin too: neither is the exchange whose answer binds.
		compare := func(t *testing.T, lReads, rReads []identifierExchangeRead) identifierComparisonResult {
			t.Helper()
			hook := actRowAgentPinHook(route.entry, seq)
			lStack, rStack := &identifierRoleStack{Role: "W"}, &identifierRoleStack{Role: "B"}
			for _, side := range []struct {
				stack *identifierRoleStack
				reads []identifierExchangeRead
				later time.Time
			}{{lStack, lReads, lLater}, {rStack, rReads, rLater}} {
				side.stack.keepExchangeRead(strconv.Itoa(seq+1), identifierExchangeRead{Method: route.read, Moment: identifierAfterExchange, Value: pins(side.later)})
				if route.entry.Method == http.MethodHead {
					side.stack.keepExchangeRead(hook.Key, identifierExchangeRead{Method: http.MethodHead, Moment: identifierAfterExchange, Value: pins(side.later)})
				}
				for _, read := range side.reads {
					side.stack.keepExchangeRead(hook.Key, read)
				}
				actRowUpdateCase(seq, side.stack, func(r *actRowCaseRecord) { *r = route.rec })
			}
			built := identifierBuiltRequest{Method: route.entry.Method, ExchangeHook: hook}
			binder := newIdentifierIDBinder()
			lBody, rBody := route.body(lAt), route.body(rAt)
			actRowBindRouteComparison(route.entry, seq)(t, &built, lStack, rStack,
				httpAnswer{status: http.StatusOK, body: lBody}, httpAnswer{status: http.StatusOK, body: rBody}, binder)
			return actRowCompareEffects(actRowEffectAnswer(lBody, nil, lWin, nil, nil), actRowEffectAnswer(rBody, nil, rWin, nil, nil), built, binder)
		}
		t.Run(route.name, func(t *testing.T) {
			t.Run("each-side's-own-read-binds", func(t *testing.T) {
				res := compare(t, own(lAt), own(rAt))
				if !res.Equal || !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
					return b.Path == route.path && b.Source == "user_agent_pin.pinned_at"
				}) {
					t.Fatalf("each side's pin as its own exchange left it must bind %s: %v", route.path, res.Differences)
				}
			})
			for _, c := range []struct {
				name        string
				left, right []identifierExchangeRead
			}{
				{"a-later-form's-pin-fails", own(lLater), own(rAt)},
				{"the-other-side's-pin-fails", own(lAt), own(lAt)},
				{"no-read-fails", own(lAt), nil},
				{"a-failed-read-fails", own(lAt), failed},
			} {
				t.Run(c.name, func(t *testing.T) {
					res := compare(t, c.left, c.right)
					if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, route.path+" ") }) {
						t.Fatalf("%s must stay a difference: %v", route.path, res.Differences)
					}
				})
			}
		})
	}
}

// TestActRowTokenListBindsEachTokenAsItsExchangeLeftIt holds each token a token list answers to the
// row the case's exchange hook read on the answering side's own stack right after that side's own
// exchange, the paired GET's for a HEAD (actRowTokenRowsHook). A later request with the person's
// token stamps the token's last_used_at again once a minute has passed, so the row as the exchange
// left it binds while a later form's read and a read when the comparison runs both hold that later
// stamp; a read that holds the later stamp, an answer that matches neither read, and no read each
// leave last_used_at a difference. Each token's expires_at binds to its own side's row
// (actRowBindOwnRowTS), and an expiry another than its row's stays a difference.
func TestActRowTokenListBindsEachTokenAsItsExchangeLeftIt(t *testing.T) {
	t.Parallel()
	const seq = 3242039
	const name = "idref-person"
	const lID, rID = "0195d1a0-3242-7000-8000-0000000000c1", "0195d1a0-3242-7000-8000-0000000000c2"
	const lPrefix, rPrefix = "dsp_aaa_idre", "dsp_bbb_idre"
	start := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	lCreated, rCreated := start.Add(-2*time.Hour), start.Add(-90*time.Minute)
	lExpires, rExpires := lCreated.Add(90*24*time.Hour), rCreated.Add(90*24*time.Hour)
	lUsed, rUsed := lWin.Start.Add(time.Second), rWin.Start.Add(time.Second)
	restamp := func(at time.Time) time.Time { return at.Add(90 * time.Second) }
	lRows := func(used time.Time) actRowTokenRows {
		return actRowTokenRows{name: {table: "agent_tokens", id: lID, prefix: lPrefix, createdAt: lCreated, lastUsedAt: &used, expiresAt: &lExpires}}
	}
	rRows := func(used time.Time) actRowTokenRows {
		return actRowTokenRows{name: {table: "agent_tokens", id: rID, prefix: rPrefix, createdAt: rCreated, lastUsedAt: &used, expiresAt: &rExpires}}
	}
	item := func(id, prefix string, created, used, expires time.Time) string {
		return fmt.Sprintf(`{"id":%q,"name":%q,"prefix":%q,"created_at":%q,"last_used_at":%q,"expires_at":%q}`,
			id, name, prefix, created.Format(time.RFC3339Nano), used.Format(time.RFC3339Nano), expires.Format(time.RFC3339Nano))
	}
	routes := []struct {
		name        string
		entry       identifierInventoryEntry
		path, owned string
		body        func(item string) []byte
	}{
		{
			name: "v1-list", path: "$[0].last_used_at", owned: "$[0].expires_at",
			entry: identifierInventoryEntry{Method: http.MethodGet, Pattern: "/api/v1/me/agent-tokens", Version: 1, Branch: "person-token"},
			body:  func(item string) []byte { return []byte("[" + item + "]\n") },
		},
		{
			name: "v2-list-head", path: "$.items[0].last_used_at", owned: "$.items[0].expires_at",
			entry: identifierInventoryEntry{Method: http.MethodHead, Pattern: "/api/v2/me/agent-tokens", Version: 2, Branch: "person-token"},
			body:  func(item string) []byte { return []byte(`{"items":[` + item + "]}\n") },
		},
	}
	t.Run("only-a-token-list-read-reads-token-rows", func(t *testing.T) {
		for _, route := range routes {
			if hook := actRowExchangeHook(route.entry, seq); hook.Read == nil || hook.Key != strconv.Itoa(seq) {
				t.Errorf("%s: hook key %q reads=%t, want key %d and a read", route.name, hook.Key, hook.Read != nil, seq)
			}
		}
		for _, entry := range []identifierInventoryEntry{
			{Method: http.MethodPost, Pattern: "/api/v1/me/agent-tokens", Branch: "person-token"},
			{Method: http.MethodGet, Pattern: "/api/v1/me/agents/state", Branch: "person-token"},
		} {
			if hook := actRowTokenRowsHook(entry, seq); hook.Read != nil || hook.Key != "" {
				t.Errorf("%s %s answers no token list, yet its token hook reads under key %q", entry.Method, entry.Pattern, hook.Key)
			}
		}
	})
	for _, route := range routes {
		hook := actRowExchangeHook(route.entry, seq)
		own := func(rows actRowTokenRows) []identifierExchangeRead {
			return []identifierExchangeRead{{Method: http.MethodGet, Moment: identifierAfterExchange, Value: rows}}
		}
		// compare binds the two answers, the right one's token used at rAnswered, from the reads each
		// stack holds for the case. Each stack also holds the later stamp a later form's exchange read
		// under that form's own key, and for a HEAD the HEAD's own read, made before its paired GET;
		// the case's hook reads each stack's rows as they stand when it is called, the later stamp.
		compare := func(t *testing.T, lReads, rReads []identifierExchangeRead, rAnswered, rExpiry time.Time) identifierComparisonResult {
			t.Helper()
			lStack, rStack := &identifierRoleStack{Role: "W"}, &identifierRoleStack{Role: "B"}
			later := map[*identifierRoleStack]actRowTokenRows{lStack: lRows(restamp(lUsed)), rStack: rRows(restamp(rUsed))}
			for _, side := range []struct {
				stack   *identifierRoleStack
				reads   []identifierExchangeRead
				earlier actRowTokenRows
			}{{lStack, lReads, lRows(lUsed.Add(-time.Hour))}, {rStack, rReads, rRows(rUsed.Add(-time.Hour))}} {
				side.stack.keepExchangeRead(strconv.Itoa(seq+1), identifierExchangeRead{Method: http.MethodGet, Moment: identifierAfterExchange, Value: later[side.stack]})
				if route.entry.Method == http.MethodHead {
					side.stack.keepExchangeRead(hook.Key, identifierExchangeRead{Method: http.MethodHead, Moment: identifierAfterExchange, Value: side.earlier})
				}
				for _, read := range side.reads {
					side.stack.keepExchangeRead(hook.Key, read)
				}
			}
			now := func(_ context.Context, at identifierExchangePoint) (any, error) { return later[at.Stack], nil }
			built := identifierBuiltRequest{Method: route.entry.Method, ExchangeHook: identifierExchangeHook{Key: hook.Key, Read: now}}
			binder := newIdentifierIDBinder()
			lBody := route.body(item(lID, lPrefix, lCreated, lUsed, lExpires))
			rBody := route.body(item(rID, rPrefix, rCreated, rAnswered, rExpiry))
			actRowBindRouteComparison(route.entry, seq)(t, &built, lStack, rStack,
				httpAnswer{status: http.StatusOK, body: lBody}, httpAnswer{status: http.StatusOK, body: rBody}, binder)
			return actRowCompareEffects(actRowEffectAnswer(lBody, nil, lWin, nil, nil), actRowEffectAnswer(rBody, nil, rWin, nil, nil), built, binder)
		}
		t.Run(route.name, func(t *testing.T) {
			t.Run("the-row-as-its-exchange-left-it-binds", func(t *testing.T) {
				res := compare(t, own(lRows(lUsed)), own(rRows(rUsed)), rUsed, rExpires)
				if !res.Equal || !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
					return b.Path == route.path && b.Kind == "preexisting-timestamp" && b.Source == "agent_tokens.last_used_at"
				}) || !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
					return b.Path == route.owned && b.Kind == "own-row-timestamp" && b.Source == "agent_tokens.expires_at"
				}) {
					t.Fatalf("each side's token as its own exchange left it must bind %s and %s: %v %v", route.path, route.owned, res.Differences, res.Bindings)
				}
			})
			for _, c := range []struct {
				name        string
				left, right []identifierExchangeRead
				answered    time.Time
				expiry      time.Time
				path        string
			}{
				{"a-read-holding-the-later-stamp-fails", own(lRows(lUsed)), own(rRows(restamp(rUsed))), rUsed, rExpires, route.path},
				{"an-answer-matching-neither-read-fails", own(lRows(lUsed)), own(rRows(rUsed)), rUsed.Add(30 * time.Second), rExpires, route.path},
				{"no-read-fails", own(lRows(lUsed)), nil, rUsed, rExpires, route.path},
				{"an-expiry-another-than-its-row's-fails", own(lRows(lUsed)), own(rRows(rUsed)), rUsed, rExpires.Add(time.Microsecond), route.owned},
			} {
				t.Run(c.name, func(t *testing.T) {
					res := compare(t, c.left, c.right, c.answered, c.expiry)
					if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, c.path+" ") }) {
						t.Fatalf("%s must stay a difference: %v", c.path, res.Differences)
					}
					t.Logf("must-fail control %s: %v", c.name, res.Differences)
				})
			}
		})
	}
}

// TestActRowStoredTokenExpiryBindsToEachSidesOwnRow holds the copy of a token answer that a keyed
// write stores in request_keys to the binding of the answer's expires_at (actRowBindOwnRowTS): each
// side's stored expiry, its own row's, binds in the stored JSON and in the stored bytes, and a
// stored expiry another than its row's stays a difference.
func TestActRowStoredTokenExpiryBindsToEachSidesOwnRow(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	lExpires, rExpires := start.Add(-2*time.Hour).AddDate(0, 0, 90), start.Add(-90*time.Minute).AddDate(0, 0, 90)
	body := func(expires time.Time) []byte {
		return []byte(fmt.Sprintf(`{"name":"renamed","expires_at":%q}`+"\n", expires.Format(time.RFC3339Nano)))
	}
	stored := func(b []byte) map[string][]r4TableRow {
		return map[string][]r4TableRow{"request_keys": {{Key: "key=actrow-token-patch", Columns: map[string]any{
			"operation": "added",
			"after":     map[string]any{"response": identifierEffectPayload(b)},
		}}}}
	}
	compare := func(t *testing.T, rStored time.Time) identifierComparisonResult {
		t.Helper()
		lBody, rBody := body(lExpires), body(rExpires)
		lRoot, lErr := decodeStrictJSON(lBody)
		rRoot, rErr := decodeStrictJSON(rBody)
		if lErr != nil || rErr != nil {
			t.Fatalf("decode the answers: %v %v", lErr, rErr)
		}
		built := identifierBuiltRequest{TimestampPaths: map[string]identifierTimestampBinding{}}
		actRowBindOwnRowTS(&built, lRoot, rRoot, "$.expires_at", "agent_tokens.expires_at", &lExpires, &rExpires)
		return actRowCompareEffects(actRowEffectAnswer(lBody, nil, lWin, stored(lBody), nil), actRowEffectAnswer(rBody, nil, rWin, stored(body(rStored)), nil), built, newIdentifierIDBinder())
	}
	const storedAt = ".after.response.json.expires_at"
	res := compare(t, rExpires)
	if !res.Equal || !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
		return strings.HasSuffix(b.Path, storedAt) && b.Kind == "own-row-timestamp" && b.Source == "agent_tokens.expires_at"
	}) {
		t.Fatalf("each side's stored expiry, its own row's, must bind: %v %v", res.Differences, res.Bindings)
	}
	res = compare(t, rExpires.Add(time.Microsecond))
	if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, storedAt+" ") }) {
		t.Fatalf("a stored expiry another than its row's must stay a difference: %v", res.Differences)
	}
	t.Logf("must-fail control: %v", res.Differences)
}
