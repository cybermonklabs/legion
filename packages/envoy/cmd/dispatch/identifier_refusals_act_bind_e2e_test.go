//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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
		lRec := actRowGetCase(seq, leftStack)
		rRec := actRowGetCase(seq, rightStack)
		actRowBindCasePathIDs(lRec, rRec, binder)
		if len(leftAns.body) == 0 || len(rightAns.body) == 0 {
			return
		}
		if entry.Method == http.MethodGet || entry.Method == http.MethodHead {
			lRoot, lErr := decodeStrictJSON(leftAns.body)
			rRoot, rErr := decodeStrictJSON(rightAns.body)
			if lErr == nil && rErr == nil {
				if built.IDPaths == nil {
					built.IDPaths = map[string]string{}
				}
				if built.TimestampPaths == nil {
					built.TimestampPaths = map[string]identifierTimestampBinding{}
				}
				actRowBindReadExplicit(context.Background(), entry, lRec, rRec,
					actRowSnapshotKnownSeeds(leftStack), actRowSnapshotKnownSeeds(rightStack),
					leftStack.Pool, rightStack.Pool, lRoot, rRoot, built, binder)
			}
		}
		actRowBindExplicit(t, entry, lRec, rRec, leftStack.Pool, rightStack.Pool, leftAns.body, rightAns.body, built, binder)
		actRowBindActTokenIDs(context.Background(), leftStack.Pool, rightStack.Pool, leftAns.body, rightAns.body, built, binder)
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
		{"comments.id", lRec.CommentID, rRec.CommentID},
		{"messages.id", lRec.MessageID, rRec.MessageID},
		{"broadcasts.id", lRec.BroadcastID, rRec.BroadcastID},
		{"definitions.id", lRec.DefinitionID, rRec.DefinitionID},
	}
	for _, p := range pairs {
		if p.l != "" && p.r != "" {
			_ = binder.BindPair(p.l, p.r, p.source)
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
		actRowBindAgentPinRow(ctx, lPool, rPool, idRefBrokerSession, lRoot, rRoot, built)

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
	var lt, rt time.Time
	lErr := lPool.QueryRow(ctx, `SELECT started_at FROM ask_rewrites WHERE ask_id = $1::uuid ORDER BY started_at DESC LIMIT 1`, lAskID).Scan(&lt)
	rErr := rPool.QueryRow(ctx, `SELECT started_at FROM ask_rewrites WHERE ask_id = $1::uuid ORDER BY started_at DESC LIMIT 1`, rAskID).Scan(&rt)
	actRowBindExactID(built, binder, lRoot, rRoot, "$.ask_id", "asks.id", lAskID, rAskID)
	if lErr == nil && rErr == nil {
		actRowBindExactTS(built, lRoot, rRoot, "$.rewrite.at", "ask_rewrites.started_at", &lt, &rt, false)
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
	load := func(pool *pgxpool.Pool, docID string) (string, time.Time, bool) {
		var id string
		var ts time.Time
		err := pool.QueryRow(ctx, `
			SELECT id::text, created_at FROM definitions
			WHERE artifact_id = $1::uuid ORDER BY created_at DESC LIMIT 1`, docID).Scan(&id, &ts)
		return id, ts, err == nil
	}
	lID, lTS, lOK := load(lPool, lDocID)
	rID, rTS, rOK := load(rPool, rDocID)
	if !lOK || !rOK {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "definitions.id", lID, rID)
	actRowBindExactID(built, binder, lRoot, rRoot, "$.artifact_id", "artifacts.id", lDocID, rDocID)
	actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "definitions.created_at", &lTS, &rTS, false)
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
	}
	loadAndVerify := func(pool *pgxpool.Pool, name string, root any) (tokRow, string, bool) {
		var row tokRow
		err := pool.QueryRow(ctx, `
			SELECT id::text, owner, token_hash, prefix, scopes, created_at
			FROM agent_tokens WHERE name = $1 AND owner = $2`, name, idRefPersonEmail).Scan(
			&row.id, &row.owner, &row.tokenHash, &row.prefix, &row.scopes, &row.createdAt,
		)
		if err != nil {
			return row, "", false
		}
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
	actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "agent_tokens.created_at", &lRow.createdAt, &rRow.createdAt, false)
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
	}
	load := func(pool *pgxpool.Pool, id string) (tokRow, bool) {
		var row tokRow
		err := pool.QueryRow(ctx, `
			SELECT prefix, created_at, last_used_at FROM agent_tokens
			WHERE id = $1::uuid AND owner = $2`, id, idRefPersonEmail).Scan(&row.prefix, &row.createdAt, &row.lastUsedAt)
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

func actRowBindAgentPinRow(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	sessionID string, lRoot, rRoot any, built *identifierBuiltRequest,
) {
	var lt, rt time.Time
	lErr := lPool.QueryRow(ctx, `SELECT pinned_at FROM user_agent_pin WHERE login = $1 AND session_id = $2`, idRefPersonEmail, sessionID).Scan(&lt)
	rErr := rPool.QueryRow(ctx, `SELECT pinned_at FROM user_agent_pin WHERE login = $1 AND session_id = $2`, idRefPersonEmail, sessionID).Scan(&rt)
	if lErr == nil && rErr == nil {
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
		actRowBindAgentPinRow(ctx, lPool, rPool, idRefBrokerSession, lRoot, rRoot, built)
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

	runTokenCmp := func(rightID, rightPref, rightTok string) identifierComparisonResult {
		t.Helper()
		lBytes, _ := json.Marshal(map[string]any{
			"id": lTokIDA, "name": "actrow-created-1", "prefix": lPrefA, "token": lTokA,
			"scopes": []string{"person"}, "created_at": lTokTsA.Format(time.RFC3339Nano),
		})
		rBytes, _ := json.Marshal(map[string]any{
			"id": rightID, "name": "actrow-created-1", "prefix": rightPref, "token": rightTok,
			"scopes": []string{"person"}, "created_at": rTokTsA.Format(time.RFC3339Nano),
		})
		lBytes = append(lBytes, '\n')
		rBytes = append(rBytes, '\n')
		built := identifierBuiltRequest{}
		binder := newIdentifierIDBinder()
		entry := identifierInventoryEntry{Method: http.MethodPost, Pattern: "/api/v1/me/agent-tokens"}
		actRowBindExplicit(t, entry, actRowCaseRecord{CreatedTokenName: "actrow-created-1"}, actRowCaseRecord{CreatedTokenName: "actrow-created-1"},
			leftPool, rightPool, lBytes, rBytes, &built, binder)
		return compareIdentifierAnswers(
			identifierObservedAnswer{Method: http.MethodPost, Status: 201, Header: http.Header{"Content-Type": {"application/json"}}, Body: lBytes, Window: identifierTimeWindow{Start: lTokTsA.Add(-time.Second), End: lTokTsA.Add(time.Second)}},
			identifierObservedAnswer{Method: http.MethodPost, Status: 201, Header: http.Header{"Content-Type": {"application/json"}}, Body: rBytes, Window: identifierTimeWindow{Start: rTokTsA.Add(-time.Second), End: rTokTsA.Add(time.Second)}},
			identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths},
		)
	}

	t.Run("matching-minted-token-passes", func(t *testing.T) {
		res := runTokenCmp(rTokIDA, rPrefA, rTokA)
		if !res.Equal {
			t.Fatalf("matching minted token failed: %v", res.Differences)
		}
	})
	t.Run("wrong-minted-token-from-same-table-fails", func(t *testing.T) {
		res := runTokenCmp(rTokIDB, rPrefB, rTokB)
		if res.Equal {
			t.Fatal("substituting another valid minted token from agent_tokens unexpectedly passed")
		}
		t.Logf("rejected wrong minted token: %v", res.Differences)
	})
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
		at                                                            time.Time
	}
	seed := func(pool *pgxpool.Pool, tag string) seeded {
		t.Helper()
		row := seeded{at: time.Date(2026, 12, 13, 16, 0, 0, 0, time.UTC)}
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
			if i == 0 {
				row.messageID = id
				if _, err := pool.Exec(ctx, `
					INSERT INTO message_deliveries (message_id, attempt, delivery, session_id, state, created_at)
					VALUES ($1::uuid, 1, 'steer', $2, 'sent', $3)`, id, actRowBroadcastTarget, row.at); err != nil {
					t.Fatal(err)
				}
			} else {
				row.otherMessageID = id
			}
		}
		return row
	}
	left, right := seed(leftPool, "left"), seed(rightPool, "right")
	compare := func(rightTokenID, rightItemID string) identifierComparisonResult {
		t.Helper()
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
		lBody, rBody := encode(left, left.tokenID, left.messageID), encode(right, rightTokenID, rightItemID)
		built := identifierBuiltRequest{}
		binder := newIdentifierIDBinder()
		entry := identifierInventoryEntry{Method: http.MethodPost, Pattern: "/api/v2/broadcasts"}
		record := actRowCaseRecord{BroadcastBody: "Binding broadcast"}
		actRowBindExplicit(t, entry, record, record, leftPool, rightPool, lBody, rBody, &built, binder)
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
}
