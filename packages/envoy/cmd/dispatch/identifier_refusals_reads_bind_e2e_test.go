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

type actRowKnownAsk struct {
	AskID        string
	PrimaryDocID string
}

type actRowKnownSeeds struct {
	TokenNames      []string
	BroadcastBodies []string
	DefinitionIDs   []string
	Asks            map[string]actRowKnownAsk
	IssueKeys       []string
	Comments        map[string]string
	Messages        map[string]string
}

var (
	actRowKnownSeedsMu sync.Mutex
	actRowKnownSeedsBy = map[*identifierRoleStack]*actRowKnownSeeds{}
)

func actRowSeedsLocked(stack *identifierRoleStack) *actRowKnownSeeds {
	seeds := actRowKnownSeedsBy[stack]
	if seeds == nil {
		seeds = &actRowKnownSeeds{
			TokenNames: []string{"idref-person", "idref-read"},
			Asks:       map[string]actRowKnownAsk{},
			Comments:   map[string]string{},
			Messages:   map[string]string{},
		}
		actRowKnownSeedsBy[stack] = seeds
	}
	return seeds
}

func actRowNoteTokenName(stack *identifierRoleStack, name string) {
	if stack == nil || name == "" {
		return
	}
	actRowKnownSeedsMu.Lock()
	defer actRowKnownSeedsMu.Unlock()
	seeds := actRowSeedsLocked(stack)
	if !slices.Contains(seeds.TokenNames, name) {
		seeds.TokenNames = append(seeds.TokenNames, name)
	}
}

func actRowNoteBroadcastBody(stack *identifierRoleStack, body string) {
	if stack == nil || body == "" {
		return
	}
	actRowKnownSeedsMu.Lock()
	defer actRowKnownSeedsMu.Unlock()
	seeds := actRowSeedsLocked(stack)
	if !slices.Contains(seeds.BroadcastBodies, body) {
		seeds.BroadcastBodies = append(seeds.BroadcastBodies, body)
	}
}

func actRowNoteDefinitionID(stack *identifierRoleStack, id string) {
	if stack == nil || id == "" {
		return
	}
	actRowKnownSeedsMu.Lock()
	defer actRowKnownSeedsMu.Unlock()
	seeds := actRowSeedsLocked(stack)
	if !slices.Contains(seeds.DefinitionIDs, id) {
		seeds.DefinitionIDs = append(seeds.DefinitionIDs, id)
	}
}

func actRowNoteIssueKey(stack *identifierRoleStack, key string) {
	if stack == nil || key == "" {
		return
	}
	actRowKnownSeedsMu.Lock()
	defer actRowKnownSeedsMu.Unlock()
	seeds := actRowSeedsLocked(stack)
	if !slices.Contains(seeds.IssueKeys, key) {
		seeds.IssueKeys = append(seeds.IssueKeys, key)
	}
}

func actRowNoteAsk(stack *identifierRoleStack, issueKey, question, askID, primaryDocID string) {
	if stack == nil || issueKey == "" || askID == "" {
		return
	}
	actRowKnownSeedsMu.Lock()
	defer actRowKnownSeedsMu.Unlock()
	seeds := actRowSeedsLocked(stack)
	seeds.Asks[issueKey+"\x00"+question] = actRowKnownAsk{AskID: askID, PrimaryDocID: primaryDocID}
}

func actRowNoteComment(stack *identifierRoleStack, issueKey, body, commentID string) {
	if stack == nil || issueKey == "" || commentID == "" {
		return
	}
	actRowKnownSeedsMu.Lock()
	defer actRowKnownSeedsMu.Unlock()
	seeds := actRowSeedsLocked(stack)
	seeds.Comments[issueKey+"\x00"+body] = commentID
}

func actRowSnapshotKnownSeeds(stack *identifierRoleStack) actRowKnownSeeds {
	if stack == nil {
		return actRowKnownSeeds{}
	}
	actRowKnownSeedsMu.Lock()
	defer actRowKnownSeedsMu.Unlock()
	seeds := actRowSeedsLocked(stack)
	asks := make(map[string]actRowKnownAsk, len(seeds.Asks))
	for k, v := range seeds.Asks {
		asks[k] = v
	}
	comments := make(map[string]string, len(seeds.Comments))
	for k, v := range seeds.Comments {
		comments[k] = v
	}
	messages := make(map[string]string, len(seeds.Messages))
	for k, v := range seeds.Messages {
		messages[k] = v
	}
	return actRowKnownSeeds{
		TokenNames:      slices.Clone(seeds.TokenNames),
		BroadcastBodies: slices.Clone(seeds.BroadcastBodies),
		DefinitionIDs:   slices.Clone(seeds.DefinitionIDs),
		Asks:            asks,
		IssueKeys:       slices.Clone(seeds.IssueKeys),
		Comments:        comments,
		Messages:        messages,
	}
}
func actRowReadArrayAt(root any, prefix string) ([]any, bool) {
	val, ok := actRowJSONPathValue(root, prefix)
	if !ok {
		return nil, false
	}
	arr, ok := val.([]any)
	return arr, ok
}

func actRowBindReadExplicit(
	ctx context.Context, entry identifierInventoryEntry,
	lRec, rRec actRowCaseRecord,
	lSeeds, rSeeds actRowKnownSeeds,
	lPool, rPool *pgxpool.Pool,
	lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	pattern := entry.Pattern
	listPrefix := "$"
	if entry.Version == 2 {
		listPrefix = "$.items"
	}

	switch {
	case strings.Contains(pattern, "/broadcasts/{id}"):
		actRowBindBroadcastByID(ctx, lPool, rPool, lRec.BroadcastID, rRec.BroadcastID, lRoot, rRoot, built, binder)

	case strings.HasSuffix(pattern, "/broadcasts"):
		actRowBindBroadcastList(ctx, lPool, rPool, lSeeds.BroadcastBodies, rSeeds.BroadcastBodies, listPrefix, lRoot, rRoot, built, binder)

	case strings.Contains(pattern, "/definitions/{id}"):
		actRowBindDefinitionByID(ctx, lPool, rPool, lRec.DefinitionID, rRec.DefinitionID, "$", lRoot, rRoot, built, binder)

	case strings.HasSuffix(pattern, "/me/definitions"):
		actRowBindDefinitionList(ctx, lPool, rPool, lSeeds.DefinitionIDs, rSeeds.DefinitionIDs, "$.items", lRoot, rRoot, built, binder)

	case strings.HasSuffix(pattern, "/me/agent-tokens"):
		actRowBindTokenList(ctx, lPool, rPool, lSeeds.TokenNames, rSeeds.TokenNames, listPrefix, lRoot, rRoot, built, binder)

	case pattern == "/api/v1/inbox" || pattern == "/api/v2/asks" ||
		strings.HasSuffix(pattern, "/artifacts/{id}/asks") || strings.HasSuffix(pattern, "/issues/{key}/asks"):
		actRowBindAskList(ctx, lPool, rPool, lSeeds.Asks, rSeeds.Asks, listPrefix, lRoot, rRoot, built, binder)

	case pattern == "/api/v1/issues" || pattern == "/api/v2/issues" || pattern == "/api/v2/projects/{key}/issues":
		actRowBindIssueList(ctx, lPool, rPool, lSeeds.IssueKeys, rSeeds.IssueKeys, listPrefix, lRoot, rRoot, built, binder)

	case pattern == "/api/v1/people/{login}/nodes":
		actRowBindNodeList(ctx, lPool, rPool, lSeeds, rSeeds, "$.rows", lRoot, rRoot, built, binder)

	case pattern == "/api/v2/nodes":
		actRowBindNodeList(ctx, lPool, rPool, lSeeds, rSeeds, "$.items", lRoot, rRoot, built, binder)

	case pattern == "/api/v2/me/marks":
		actRowBindMarkList(ctx, lPool, rPool, lRec, rRec, lSeeds, rSeeds, listPrefix, lRoot, rRoot, built, binder)

	case pattern == "/api/v1/me/agents/state":
		// The answer holds each session's state under the session's id, which every build's fixtures
		// share, and a read writes no pin: each pin it shows was there before its window.
		states, _ := lRoot.(map[string]any)
		for session := range states {
			lt, lok := lRec.AgentPins[session]
			rt, rok := rRec.AgentPins[session]
			if lok && rok {
				actRowBindExactTS(built, lRoot, rRoot, "$."+session+".pinned_at", "user_agent_pin.pinned_at", &lt, &rt, true)
			}
		}
	}
}

func actRowBindBroadcastByID(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lID, rID string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lID == "" || rID == "" {
		return
	}
	var lTS, rTS time.Time
	if err := lPool.QueryRow(ctx, `SELECT created_at FROM broadcasts WHERE id = $1::uuid`, lID).Scan(&lTS); err != nil {
		return
	}
	if err := rPool.QueryRow(ctx, `SELECT created_at FROM broadcasts WHERE id = $1::uuid`, rID).Scan(&rTS); err != nil {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, "$.id", "broadcasts.id", lID, rID)
	actRowBindExactTS(built, lRoot, rRoot, "$.created_at", "broadcasts.created_at", &lTS, &rTS, true)

	type recMsg struct {
		id        string
		createdAt time.Time
	}
	loadMsgs := func(pool *pgxpool.Pool, bID string) []recMsg {
		rows, err := pool.Query(ctx, `SELECT id::text, created_at FROM messages WHERE broadcast_id = $1::uuid ORDER BY broadcast_position, id`, bID)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var out []recMsg
		for rows.Next() {
			var m recMsg
			if err := rows.Scan(&m.id, &m.createdAt); err == nil {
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
		actRowBindExactTS(built, lRoot, rRoot, base+".created_at", "messages.created_at", &lMsgs[i].createdAt, &rMsgs[i].createdAt, true)
		actRowBindDeliveriesForMessagePreexisting(ctx, lPool, rPool, lMsgs[i].id, rMsgs[i].id, base, lRoot, rRoot, built, binder, true)
	}
}

func actRowBindDeliveriesForMessagePreexisting(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lMsgID, rMsgID, prefix string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder, preexisting bool,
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
		if lRows[i].envelopeID != nil && rRows[i].envelopeID != nil {
			actRowBindExactID(built, binder, lRoot, rRoot, base+".envelope_id", "message_deliveries.envelope_id",
				*lRows[i].envelopeID, *rRows[i].envelopeID)
		}
		actRowBindExactTS(built, lRoot, rRoot, base+".created_at", "message_deliveries.created_at",
			&lRows[i].createdAt, &rRows[i].createdAt, preexisting)
	}
}

func actRowBindBroadcastList(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lExpectedBodies, rExpectedBodies []string,
	prefix string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	lArr, lok := actRowReadArrayAt(lRoot, prefix)
	rArr, rok := actRowReadArrayAt(rRoot, prefix)
	if !lok || !rok || len(lArr) != len(rArr) {
		return
	}
	loadByBody := func(pool *pgxpool.Pool, body string) (string, time.Time, bool) {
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
	for i := range lArr {
		lm, lok := lArr[i].(map[string]any)
		rm, rok := rArr[i].(map[string]any)
		if !lok || !rok {
			continue
		}
		lBody, _ := lm["body"].(string)
		rBody, _ := rm["body"].(string)
		if lBody == "" || lBody != rBody {
			continue
		}
		if !slices.Contains(lExpectedBodies, lBody) || !slices.Contains(rExpectedBodies, rBody) {
			continue
		}
		lID, lTS, lFound := loadByBody(lPool, lBody)
		rID, rTS, rFound := loadByBody(rPool, rBody)
		if !lFound || !rFound {
			continue
		}
		elem := fmt.Sprintf("%s[%d]", prefix, i)
		actRowBindExactID(built, binder, lRoot, rRoot, elem+".id", "broadcasts.id", lID, rID)
		actRowBindExactTS(built, lRoot, rRoot, elem+".created_at", "broadcasts.created_at", &lTS, &rTS, true)
	}
}

func actRowBindDefinitionByID(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lDefID, rDefID, prefix string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	if lDefID == "" || rDefID == "" {
		return
	}
	load := func(pool *pgxpool.Pool, id string) (*string, time.Time, bool) {
		var artID *string
		var ts time.Time
		err := pool.QueryRow(ctx, `SELECT artifact_id::text, created_at FROM definitions WHERE id = $1::uuid`, id).Scan(&artID, &ts)
		return artID, ts, err == nil
	}
	lArt, lTS, lOK := load(lPool, lDefID)
	rArt, rTS, rOK := load(rPool, rDefID)
	if !lOK || !rOK {
		return
	}
	actRowBindExactID(built, binder, lRoot, rRoot, prefix+".id", "definitions.id", lDefID, rDefID)
	if lArt != nil && rArt != nil {
		actRowBindExactID(built, binder, lRoot, rRoot, prefix+".artifact_id", "artifacts.id", *lArt, *rArt)
	}
	actRowBindExactTS(built, lRoot, rRoot, prefix+".created_at", "definitions.created_at", &lTS, &rTS, true)
}

func actRowBindDefinitionList(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lExpectedIDs, rExpectedIDs []string,
	prefix string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	lArr, lok := actRowReadArrayAt(lRoot, prefix)
	rArr, rok := actRowReadArrayAt(rRoot, prefix)
	if !lok || !rok || len(lArr) != len(rArr) || len(lExpectedIDs) != len(rExpectedIDs) {
		return
	}
	lIndex := map[string]int{}
	for idx, id := range lExpectedIDs {
		lIndex[id] = idx
	}
	for i := range lArr {
		lm, lok := lArr[i].(map[string]any)
		rm, rok := rArr[i].(map[string]any)
		if !lok || !rok {
			continue
		}
		lID, _ := lm["id"].(string)
		rID, _ := rm["id"].(string)
		pos, known := lIndex[lID]
		if !known || pos >= len(rExpectedIDs) || rExpectedIDs[pos] != rID {
			continue
		}
		elem := fmt.Sprintf("%s[%d]", prefix, i)
		actRowBindDefinitionByID(ctx, lPool, rPool, lID, rID, elem, lRoot, rRoot, built, binder)
	}
}

func actRowBindTokenList(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lExpectedNames, rExpectedNames []string,
	prefix string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	lArr, lok := actRowReadArrayAt(lRoot, prefix)
	rArr, rok := actRowReadArrayAt(rRoot, prefix)
	if !lok || !rok || len(lArr) != len(rArr) {
		return
	}
	type tokRow struct {
		table      string
		id         string
		prefix     string
		createdAt  time.Time
		lastUsedAt *time.Time
	}
	loadByName := func(pool *pgxpool.Pool, name string) (tokRow, bool) {
		var row tokRow
		err := pool.QueryRow(ctx, `
			SELECT 'agent_tokens', id::text, prefix, created_at, last_used_at FROM agent_tokens
			WHERE owner = $1 AND name = $2
			UNION ALL
			SELECT 'agent_read_tokens', id::text, prefix, created_at, last_used_at FROM agent_read_tokens
			WHERE owner = $1 AND name = $2
			LIMIT 1`, idRefPersonEmail, name).Scan(&row.table, &row.id, &row.prefix, &row.createdAt, &row.lastUsedAt)
		return row, err == nil
	}
	for i := range lArr {
		lm, lok := lArr[i].(map[string]any)
		rm, rok := rArr[i].(map[string]any)
		if !lok || !rok {
			continue
		}
		lName, _ := lm["name"].(string)
		rName, _ := rm["name"].(string)
		if lName == "" || lName != rName {
			continue
		}
		if !slices.Contains(lExpectedNames, lName) || !slices.Contains(rExpectedNames, rName) {
			continue
		}
		lRow, lFound := loadByName(lPool, lName)
		rRow, rFound := loadByName(rPool, rName)
		if !lFound || !rFound || lRow.table != rRow.table {
			continue
		}
		elem := fmt.Sprintf("%s[%d]", prefix, i)
		actRowBindExactID(built, binder, lRoot, rRoot, elem+".id", lRow.table+".id", lRow.id, rRow.id)
		actRowBindExactID(built, binder, lRoot, rRoot, elem+".prefix", lRow.table+".prefix", lRow.prefix, rRow.prefix)
		actRowBindExactTS(built, lRoot, rRoot, elem+".created_at", lRow.table+".created_at", &lRow.createdAt, &rRow.createdAt, true)
		actRowBindExactTS(built, lRoot, rRoot, elem+".last_used_at", lRow.table+".last_used_at", lRow.lastUsedAt, rRow.lastUsedAt, true)
	}
}

func actRowBindAskList(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lExpectedAsks, rExpectedAsks map[string]actRowKnownAsk,
	prefix string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	lArr, lok := actRowReadArrayAt(lRoot, prefix)
	rArr, rok := actRowReadArrayAt(rRoot, prefix)
	if !lok || !rok || len(lArr) != len(rArr) {
		return
	}
	for i := range lArr {
		lm, lok := lArr[i].(map[string]any)
		rm, rok := rArr[i].(map[string]any)
		if !lok || !rok {
			continue
		}
		lIssue, _ := lm["issue_key"].(string)
		rIssue, _ := rm["issue_key"].(string)
		lQ, _ := lm["question"].(string)
		rQ, _ := rm["question"].(string)
		if lIssue == "" || lIssue != rIssue || lQ == "" || lQ != rQ {
			continue
		}
		key := lIssue + "\x00" + lQ
		lKnown, lOK := lExpectedAsks[key]
		rKnown, rOK := rExpectedAsks[key]
		if !lOK || !rOK {
			continue
		}
		elem := fmt.Sprintf("%s[%d]", prefix, i)
		actRowBindAskRowAt(ctx, lPool, rPool, elem,
			actRowCaseRecord{IssueKey: lIssue, AskID: lKnown.AskID, PrimaryDocID: lKnown.PrimaryDocID},
			actRowCaseRecord{IssueKey: rIssue, AskID: rKnown.AskID, PrimaryDocID: rKnown.PrimaryDocID},
			true, lRoot, rRoot, built, binder)
		actRowBindExactID(built, binder, lRoot, rRoot, elem+".mark.id", "asks.id", lKnown.AskID, rKnown.AskID)
		actRowBindAskApprovalGates(ctx, lPool, rPool, elem, lIssue, rIssue, lKnown.PrimaryDocID, rKnown.PrimaryDocID, lRoot, rRoot, built, binder)
		actRowBindAskThreadFollowers(ctx, lPool, rPool, elem, lKnown.AskID, rKnown.AskID, lRoot, rRoot, built)
	}
}

func actRowBindAskApprovalGates(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	elem, lIssue, rIssue, lPrimaryDocID, rPrimaryDocID string,
	lRoot, rRoot any, built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	lArr, lok := actRowReadArrayAt(lRoot, elem+".approval_gate")
	rArr, rok := actRowReadArrayAt(rRoot, elem+".approval_gate")
	if !lok || !rok || len(lArr) != len(rArr) {
		return
	}
	for j := range lArr {
		lm, lok := lArr[j].(map[string]any)
		rm, rok := rArr[j].(map[string]any)
		if !lok || !rok {
			continue
		}
		lStep, _ := lm["step"].(string)
		rStep, _ := rm["step"].(string)
		if lStep != rStep {
			continue
		}
		path := fmt.Sprintf("%s.approval_gate[%d].artifact_id", elem, j)
		if lStep == "" {
			if lPrimaryDocID != "" && rPrimaryDocID != "" {
				actRowBindExactID(built, binder, lRoot, rRoot, path, "artifacts.id", lPrimaryDocID, rPrimaryDocID)
			}
			continue
		}
		var lArt, rArt string
		lErr := lPool.QueryRow(ctx, `SELECT artifact_id::text FROM design_gates WHERE issue_key = $1 AND step = $2`, lIssue, lStep).Scan(&lArt)
		rErr := rPool.QueryRow(ctx, `SELECT artifact_id::text FROM design_gates WHERE issue_key = $1 AND step = $2`, rIssue, rStep).Scan(&rArt)
		if lErr == nil && rErr == nil {
			actRowBindExactID(built, binder, lRoot, rRoot, path, "artifacts.id", lArt, rArt)
		}
	}
}

func actRowBindAskThreadFollowers(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	elem, lAskID, rAskID string, lRoot, rRoot any, built *identifierBuiltRequest,
) {
	lArr, lok := actRowReadArrayAt(lRoot, elem+".thread.followers")
	rArr, rok := actRowReadArrayAt(rRoot, elem+".thread.followers")
	if !lok || !rok || len(lArr) != len(rArr) {
		return
	}
	for j := range lArr {
		lm, lok := lArr[j].(map[string]any)
		rm, rok := rArr[j].(map[string]any)
		if !lok || !rok {
			continue
		}
		lSess, _ := lm["session_id"].(string)
		rSess, _ := rm["session_id"].(string)
		if lSess == "" || lSess != rSess {
			continue
		}
		var lSince, rSince time.Time
		lErr := lPool.QueryRow(ctx, `SELECT since FROM ask_followers WHERE ask_id = $1::uuid AND session_id = $2`, lAskID, lSess).Scan(&lSince)
		rErr := rPool.QueryRow(ctx, `SELECT since FROM ask_followers WHERE ask_id = $1::uuid AND session_id = $2`, rAskID, rSess).Scan(&rSince)
		if lErr == nil && rErr == nil {
			actRowBindExactTS(built, lRoot, rRoot, fmt.Sprintf("%s.thread.followers[%d].since", elem, j), "ask_followers.since", &lSince, &rSince, true)
		}
	}
}

// actRowAskIdentityEventID is the events.id W and B answer as the ask's opened_event_id: the
// lowest id among the ask's ask.opened, ask.answered, ask.resolved and ask.edited events, whose
// payload holds the ask's id under "id". The rule is written here, not taken from the head's code,
// so a head that changed it answers a value this binding refuses.
func actRowAskIdentityEventID(ctx context.Context, pool *pgxpool.Pool, askID string) (int64, bool) {
	var id *int64
	if err := pool.QueryRow(ctx, `
		SELECT min(id) FROM events
		WHERE type IN ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited') AND payload->>'id' = $1`,
		askID).Scan(&id); err != nil || id == nil {
		return 0, false
	}
	return *id, true
}

func actRowBindAskRowAt(
	ctx context.Context, lPool, rPool *pgxpool.Pool, prefix string,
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
	actRowBindExactID(built, binder, lRoot, rRoot, prefix+".id", "asks.id", lRec.AskID, rRec.AskID)
	if lRec.IssueKey != "" && rRec.IssueKey != "" {
		actRowBindExactID(built, binder, lRoot, rRoot, prefix+".ref", "asks.id:ref",
			"dispatch://"+lRec.IssueKey+"/ask/"+lRec.AskID,
			"dispatch://"+rRec.IssueKey+"/ask/"+rRec.AskID)
	}
	if lRow.artifactID != nil && rRow.artifactID != nil {
		actRowBindExactID(built, binder, lRoot, rRoot, prefix+".artifact_id", "artifacts.id", *lRow.artifactID, *rRow.artifactID)
	}
	if lRec.PrimaryDocID != "" && rRec.PrimaryDocID != "" {
		actRowBindExactID(built, binder, lRoot, rRoot, prefix+".scope_artifact_id", "artifacts.id", lRec.PrimaryDocID, rRec.PrimaryDocID)
	}
	if lRow.openedEventID != nil && rRow.openedEventID != nil {
		actRowBindExactID(built, binder, lRoot, rRoot, prefix+".opened_event_id", "events.id",
			strconv.FormatInt(*lRow.openedEventID, 10), strconv.FormatInt(*rRow.openedEventID, 10))
	}
	if lRow.answerID != nil && rRow.answerID != nil {
		actRowBindExactID(built, binder, lRoot, rRoot, prefix+".answer.id", "asks.answer.id", *lRow.answerID, *rRow.answerID)
	}
	actRowBindExactTS(built, lRoot, rRoot, prefix+".created_at", "asks.created_at", &lRow.createdAt, &rRow.createdAt, true)
	actRowBindExactTS(built, lRoot, rRoot, prefix+".edited_at", "asks.edited_at", lRow.editedAt, rRow.editedAt, preexistingOutcome)
	actRowBindExactTS(built, lRoot, rRoot, prefix+".asked_of_at", "asks.asked_of_at", lRow.askedOfAt, rRow.askedOfAt, preexistingOutcome)
	actRowBindExactTS(built, lRoot, rRoot, prefix+".answer.at", "asks.answer.at",
		actRowParseOptionalTS(lRow.answerAtRaw), actRowParseOptionalTS(rRow.answerAtRaw), preexistingOutcome)
	actRowBindExactTS(built, lRoot, rRoot, prefix+".resolution.at", "asks.resolution.at",
		actRowParseOptionalTS(lRow.resolutionRaw), actRowParseOptionalTS(rRow.resolutionRaw), preexistingOutcome)
}

func actRowBindIssueList(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lExpectedKeys, rExpectedKeys []string,
	prefix string, lRoot, rRoot any,
	built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	lArr, lok := actRowReadArrayAt(lRoot, prefix)
	rArr, rok := actRowReadArrayAt(rRoot, prefix)
	if !lok || !rok || len(lArr) != len(rArr) {
		return
	}
	type issRow struct {
		primaryDocID *string
		createdAt    time.Time
		updatedAt    time.Time
	}
	load := func(pool *pgxpool.Pool, key string) (issRow, bool) {
		var row issRow
		err := pool.QueryRow(ctx, `
			SELECT (SELECT id::text FROM artifacts WHERE issue_key = i.key AND is_primary LIMIT 1),
			       i.created_at, i.updated_at
			FROM issues i WHERE i.key = $1`, key).Scan(&row.primaryDocID, &row.createdAt, &row.updatedAt)
		return row, err == nil
	}
	for i := range lArr {
		lm, lok := lArr[i].(map[string]any)
		rm, rok := rArr[i].(map[string]any)
		if !lok || !rok {
			continue
		}
		lKey, _ := lm["key"].(string)
		rKey, _ := rm["key"].(string)
		if lKey == "" || lKey != rKey {
			continue
		}
		if !slices.Contains(lExpectedKeys, lKey) || !slices.Contains(rExpectedKeys, rKey) {
			continue
		}
		lRow, lOK := load(lPool, lKey)
		rRow, rOK := load(rPool, rKey)
		if !lOK || !rOK {
			continue
		}
		elem := fmt.Sprintf("%s[%d]", prefix, i)
		if lRow.primaryDocID != nil && rRow.primaryDocID != nil {
			actRowBindExactID(built, binder, lRoot, rRoot, elem+".primary_artifact_id", "artifacts.id", *lRow.primaryDocID, *rRow.primaryDocID)
		}
		actRowBindExactTS(built, lRoot, rRoot, elem+".created_at", "issues.created_at", &lRow.createdAt, &rRow.createdAt, true)
		actRowBindExactTS(built, lRoot, rRoot, elem+".updated_at", "issues.updated_at", &lRow.updatedAt, &rRow.updatedAt, true)
	}
}

func actRowBindNodeList(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lSeeds, rSeeds actRowKnownSeeds, prefix string,
	lRoot, rRoot any, built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	lArr, lok := actRowReadArrayAt(lRoot, prefix)
	rArr, rok := actRowReadArrayAt(rRoot, prefix)
	if !lok || !rok || len(lArr) != len(rArr) {
		return
	}
	for i := range lArr {
		lm, lok := lArr[i].(map[string]any)
		rm, rok := rArr[i].(map[string]any)
		if !lok || !rok {
			continue
		}
		lKind, _ := lm["kind"].(string)
		rKind, _ := rm["kind"].(string)
		lTitle, _ := lm["title"].(string)
		rTitle, _ := rm["title"].(string)
		if lKind == "" || lKind != rKind || lTitle != rTitle {
			continue
		}
		elem := fmt.Sprintf("%s[%d]", prefix, i)
		switch lKind {
		case "comment":
			lHref, _ := lm["href"].(string)
			rHref, _ := rm["href"].(string)
			lIssue := actRowIssueFromHref(lHref)
			rIssue := actRowIssueFromHref(rHref)
			if lIssue == "" || lIssue != rIssue {
				continue
			}
			key := lIssue + "\x00" + lTitle
			lCID, lOK := lSeeds.Comments[key]
			rCID, rOK := rSeeds.Comments[key]
			if !lOK || !rOK {
				continue
			}
			var lTS, rTS time.Time
			lErr := lPool.QueryRow(ctx, `SELECT created_at FROM comments WHERE id = $1::uuid`, lCID).Scan(&lTS)
			rErr := rPool.QueryRow(ctx, `SELECT created_at FROM comments WHERE id = $1::uuid`, rCID).Scan(&rTS)
			if lErr != nil || rErr != nil {
				continue
			}
			actRowBindExactID(built, binder, lRoot, rRoot, elem+".id", "comments.id", lCID, rCID)
			actRowBindExactID(built, binder, lRoot, rRoot, elem+".href", "comments.id:href",
				"/issues/"+lIssue+"/comments/"+lCID, "/issues/"+rIssue+"/comments/"+rCID)
			actRowBindExactTS(built, lRoot, rRoot, elem+".created_at", "comments.created_at", &lTS, &rTS, true)
		case "ask":
			lHref, _ := lm["href"].(string)
			rHref, _ := rm["href"].(string)
			lIssue := actRowIssueFromHref(lHref)
			rIssue := actRowIssueFromHref(rHref)
			if lIssue == "" || lIssue != rIssue {
				continue
			}
			key := lIssue + "\x00" + lTitle
			lKnown, lOK := lSeeds.Asks[key]
			rKnown, rOK := rSeeds.Asks[key]
			if !lOK || !rOK {
				continue
			}
			var lTS, rTS time.Time
			lErr := lPool.QueryRow(ctx, `SELECT created_at FROM asks WHERE id = $1::uuid`, lKnown.AskID).Scan(&lTS)
			rErr := rPool.QueryRow(ctx, `SELECT created_at FROM asks WHERE id = $1::uuid`, rKnown.AskID).Scan(&rTS)
			if lErr != nil || rErr != nil {
				continue
			}
			actRowBindExactID(built, binder, lRoot, rRoot, elem+".id", "asks.id", lKnown.AskID, rKnown.AskID)
			actRowBindExactID(built, binder, lRoot, rRoot, elem+".href", "asks.id:href",
				"/issues/"+lIssue+"/asks/"+lKnown.AskID, "/issues/"+rIssue+"/asks/"+rKnown.AskID)
			actRowBindExactTS(built, lRoot, rRoot, elem+".created_at", "asks.created_at", &lTS, &rTS, true)
		}
	}
}

func actRowIssueFromHref(href string) string {
	rest, ok := strings.CutPrefix(href, "/issues/")
	if !ok {
		return ""
	}
	issueKey, _, ok := strings.Cut(rest, "/")
	if !ok {
		return ""
	}
	return issueKey
}

func actRowBindMarkList(
	ctx context.Context, lPool, rPool *pgxpool.Pool,
	lRec, rRec actRowCaseRecord, lSeeds, rSeeds actRowKnownSeeds, prefix string,
	lRoot, rRoot any, built *identifierBuiltRequest, binder *identifierIDBinder,
) {
	lArr, lok := actRowReadArrayAt(lRoot, prefix)
	rArr, rok := actRowReadArrayAt(rRoot, prefix)
	if !lok || !rok || len(lArr) != len(rArr) {
		return
	}
	lCommentByID := map[string]string{}
	for k, id := range lSeeds.Comments {
		lCommentByID[id] = k
	}
	for i := range lArr {
		lm, lok := lArr[i].(map[string]any)
		rm, rok := rArr[i].(map[string]any)
		if !lok || !rok {
			continue
		}
		lKind, _ := lm["kind"].(string)
		rKind, _ := rm["kind"].(string)
		if lKind == "" || lKind != rKind {
			continue
		}
		elem := fmt.Sprintf("%s[%d]", prefix, i)
		switch lKind {
		case "agent":
			lSess, _ := lm["id"].(string)
			rSess, _ := rm["id"].(string)
			if lSess != "" && lSess == rSess {
				lt, lok := lRec.AgentPins[lSess]
				rt, rok := rRec.AgentPins[rSess]
				if lok && rok {
					actRowBindExactTS(built, lRoot, rRoot, elem+".pinned_at", "user_agent_pin.pinned_at", &lt, &rt, true)
				}
			}
		case "document":
			if lRec.PrimaryDocID != "" && rRec.PrimaryDocID != "" {
				lID, _ := lm["id"].(string)
				rID, _ := rm["id"].(string)
				if lID == lRec.PrimaryDocID && rID == rRec.PrimaryDocID {
					actRowBindExactID(built, binder, lRoot, rRoot, elem+".id", "artifacts.id", lRec.PrimaryDocID, rRec.PrimaryDocID)
					var lt, rt time.Time
					lErr := lPool.QueryRow(ctx, `SELECT read_at FROM user_document_reads WHERE login = $1 AND artifact_id = $2::uuid`, idRefPersonEmail, lRec.PrimaryDocID).Scan(&lt)
					rErr := rPool.QueryRow(ctx, `SELECT read_at FROM user_document_reads WHERE login = $1 AND artifact_id = $2::uuid`, idRefPersonEmail, rRec.PrimaryDocID).Scan(&rt)
					if lErr == nil && rErr == nil {
						actRowBindExactTS(built, lRoot, rRoot, elem+".read_at", "user_document_reads.read_at", &lt, &rt, true)
					}
				}
			}
		case "thread":
			lID, _ := lm["id"].(string)
			rID, _ := rm["id"].(string)
			commentKey, known := lCommentByID[lID]
			if !known || rSeeds.Comments[commentKey] != rID {
				continue
			}
			var lRead, rRead time.Time
			var lDism, rDism *time.Time
			lErr := lPool.QueryRow(ctx, `SELECT read_through, dismissed_at FROM user_threads WHERE login = $1 AND thread_id = $2::uuid`, idRefPersonEmail, lID).Scan(&lRead, &lDism)
			rErr := rPool.QueryRow(ctx, `SELECT read_through, dismissed_at FROM user_threads WHERE login = $1 AND thread_id = $2::uuid`, idRefPersonEmail, rID).Scan(&rRead, &rDism)
			if lErr == nil && rErr == nil {
				actRowBindExactID(built, binder, lRoot, rRoot, elem+".id", "comments.id", lID, rID)
				actRowBindExactTS(built, lRoot, rRoot, elem+".read_through", "user_threads.read_through", &lRead, &rRead, true)
				actRowBindExactTS(built, lRoot, rRoot, elem+".dismissed_at", "user_threads.dismissed_at", lDism, rDism, true)
			}
		}
	}
}
func TestActRowReadListBindingsRejectBadElements(t *testing.T) {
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

	type seededTok struct {
		id, name, prefix string
		createdAt        time.Time
	}
	type seededBC struct {
		id, body  string
		createdAt time.Time
	}
	seedTokens := func(pool *pgxpool.Pool, tag string) (a, b, extra seededTok) {
		t.Helper()
		base := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
		if tag == "bbb" {
			base = base.Add(3 * time.Second)
		}
		ins := func(name string, offset time.Duration) seededTok {
			plain := "dsp_" + tag + "_" + name + "_secret"
			pref := plain[:12]
			sum := sha256.Sum256([]byte(plain))
			ts := base.Add(offset)
			var id string
			if err := pool.QueryRow(ctx, `
				INSERT INTO agent_tokens (owner, name, token_hash, prefix, scopes, created_at)
				VALUES ($1, $2, $3, $4, ARRAY['person'], $5) RETURNING id::text`,
				idRefPersonEmail, name, sum[:], pref, ts).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return seededTok{id: id, name: name, prefix: pref, createdAt: ts}
		}
		return ins("idref-person", 0), ins("idref-read", time.Minute), ins("unrelated-other", 2*time.Minute)
	}
	seedBroadcasts := func(pool *pgxpool.Pool, tag string) (a, b, extra seededBC) {
		t.Helper()
		base := time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC)
		if tag == "bbb" {
			base = base.Add(4 * time.Second)
		}
		ins := func(body string, offset time.Duration) seededBC {
			ts := base.Add(offset)
			var id string
			if err := pool.QueryRow(ctx, `
				INSERT INTO broadcasts (author, body, delivery, created_at)
				VALUES ('{"kind":"user","id":"ada@example.test"}', $1, 'steer', $2) RETURNING id::text`,
				body, ts).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return seededBC{id: id, body: body, createdAt: ts}
		}
		return ins("Reader fixture broadcast.", 0), ins("Act row broadcast 2", time.Minute), ins("Unrelated broadcast", 2*time.Minute)
	}

	lTokA, lTokB, _ := seedTokens(leftPool, "aaa")
	rTokA, rTokB, rTokExtra := seedTokens(rightPool, "bbb")
	lBCA, lBCB, _ := seedBroadcasts(leftPool, "aaa")
	rBCA, rBCB, rBCExtra := seedBroadcasts(rightPool, "bbb")

	expectedTokens := []string{"idref-person", "idref-read"}
	expectedBCs := []string{"Reader fixture broadcast.", "Act row broadcast 2"}

	runTokenList := func(lItems, rItems []seededTok) identifierComparisonResult {
		t.Helper()
		encode := func(items []seededTok) []byte {
			out := make([]map[string]any, len(items))
			for i, it := range items {
				out[i] = map[string]any{
					"id": it.id, "name": it.name, "prefix": it.prefix,
					"created_at": it.createdAt.Format(time.RFC3339Nano),
				}
			}
			b, _ := json.Marshal(out)
			return append(b, '\n')
		}
		lBytes, rBytes := encode(lItems), encode(rItems)
		lRoot, _ := decodeStrictJSON(lBytes)
		rRoot, _ := decodeStrictJSON(rBytes)
		built := identifierBuiltRequest{IDPaths: map[string]string{}, TimestampPaths: map[string]identifierTimestampBinding{}}
		binder := newIdentifierIDBinder()
		entry := identifierInventoryEntry{Method: http.MethodGet, Pattern: "/api/v1/me/agent-tokens", Version: 1}
		actRowBindReadExplicit(ctx, entry, actRowCaseRecord{}, actRowCaseRecord{},
			actRowKnownSeeds{TokenNames: expectedTokens}, actRowKnownSeeds{TokenNames: expectedTokens},
			leftPool, rightPool, lRoot, rRoot, &built, binder)
		return compareIdentifierAnswers(
			identifierObservedAnswer{Method: http.MethodGet, Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: lBytes},
			identifierObservedAnswer{Method: http.MethodGet, Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: rBytes},
			identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths},
		)
	}

	runBroadcastList := func(lItems, rItems []seededBC) identifierComparisonResult {
		t.Helper()
		encode := func(items []seededBC) []byte {
			out := make([]map[string]any, len(items))
			for i, it := range items {
				out[i] = map[string]any{
					"id": it.id, "body": it.body, "delivery": "steer",
					"created_at": it.createdAt.Format(time.RFC3339Nano),
				}
			}
			b, _ := json.Marshal(map[string]any{"items": out})
			return append(b, '\n')
		}
		lBytes, rBytes := encode(lItems), encode(rItems)
		lRoot, _ := decodeStrictJSON(lBytes)
		rRoot, _ := decodeStrictJSON(rBytes)
		built := identifierBuiltRequest{IDPaths: map[string]string{}, TimestampPaths: map[string]identifierTimestampBinding{}}
		binder := newIdentifierIDBinder()
		entry := identifierInventoryEntry{Method: http.MethodGet, Pattern: "/api/v2/broadcasts", Version: 2}
		actRowBindReadExplicit(ctx, entry, actRowCaseRecord{}, actRowCaseRecord{},
			actRowKnownSeeds{BroadcastBodies: expectedBCs}, actRowKnownSeeds{BroadcastBodies: expectedBCs},
			leftPool, rightPool, lRoot, rRoot, &built, binder)
		return compareIdentifierAnswers(
			identifierObservedAnswer{Method: http.MethodGet, Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: lBytes},
			identifierObservedAnswer{Method: http.MethodGet, Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: rBytes},
			identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths},
		)
	}

	t.Run("matching-token-list-passes", func(t *testing.T) {
		res := runTokenList([]seededTok{lTokA, lTokB}, []seededTok{rTokA, rTokB})
		if !res.Equal {
			t.Fatalf("matching token list failed: %v", res.Differences)
		}
	})
	t.Run("token-list-swapped-valid-id-from-same-table-fails", func(t *testing.T) {
		wrong := rTokA
		wrong.id = rTokExtra.id
		res := runTokenList([]seededTok{lTokA, lTokB}, []seededTok{wrong, rTokB})
		if res.Equal {
			t.Fatal("substituting another valid agent_tokens.id in list unexpectedly passed")
		}
		t.Logf("rejected swapped valid token ID: %v", res.Differences)
	})
	t.Run("token-list-unexplained-element-fails", func(t *testing.T) {
		res := runTokenList([]seededTok{lTokA, {id: lTokB.id, name: "unrelated-other", prefix: lTokB.prefix, createdAt: lTokB.createdAt}},
			[]seededTok{rTokA, rTokExtra})
		if res.Equal {
			t.Fatal("unexplained token element not created by case unexpectedly passed")
		}
		t.Logf("rejected unexplained token element: %v", res.Differences)
	})
	t.Run("token-list-reordered-elements-fail", func(t *testing.T) {
		res := runTokenList([]seededTok{lTokA, lTokB}, []seededTok{rTokB, rTokA})
		if res.Equal {
			t.Fatal("reordered token list unexpectedly passed")
		}
		t.Logf("rejected reordered token list: %v", res.Differences)
	})

	t.Run("matching-broadcast-list-passes", func(t *testing.T) {
		res := runBroadcastList([]seededBC{lBCA, lBCB}, []seededBC{rBCA, rBCB})
		if !res.Equal {
			t.Fatalf("matching broadcast list failed: %v", res.Differences)
		}
	})
	t.Run("broadcast-list-swapped-valid-element-fails", func(t *testing.T) {
		wrong := rBCA
		wrong.id = rBCExtra.id
		wrong.createdAt = rBCExtra.createdAt
		res := runBroadcastList([]seededBC{lBCA, lBCB}, []seededBC{wrong, rBCB})
		if res.Equal {
			t.Fatal("substituting another valid broadcast from same table unexpectedly passed")
		}
		t.Logf("rejected swapped valid broadcast element: %v", res.Differences)
	})
	t.Run("broadcast-list-unexplained-element-fails", func(t *testing.T) {
		res := runBroadcastList([]seededBC{lBCA, {id: lBCB.id, body: "Unrelated broadcast", createdAt: lBCB.createdAt}},
			[]seededBC{rBCA, rBCExtra})
		if res.Equal {
			t.Fatal("unexplained broadcast element unexpectedly passed")
		}
		t.Logf("rejected unexplained broadcast element: %v", res.Differences)
	})
	t.Run("broadcast-list-reordered-elements-fail", func(t *testing.T) {
		res := runBroadcastList([]seededBC{lBCA, lBCB}, []seededBC{rBCB, rBCA})
		if res.Equal {
			t.Fatal("reordered broadcast list unexpectedly passed")
		}
		t.Logf("rejected reordered broadcast list: %v", res.Differences)
	})
}

// TestActRowAskIdentityEventBindingRejectsOtherRules holds both ask binders to the ask's identity
// event, the lowest of its ask.opened, ask.answered, ask.resolved and ask.edited events. Each side
// stores, in order, an event whose payload id is the ask but whose type is none of those, an
// ask.opened of another ask that names this one under "ask_id", the ask's ask.answered (its
// identity), its ask.opened and its ask.edited. So reading ask.opened alone, or the highest id,
// gives another event than the identity, and an answer whose opened_event_id is any of those
// other events must fail, on both sides or on the right side alone. The right side stores one
// more event first, so no id is the same number on both sides by chance.
func TestActRowAskIdentityEventBindingRejectsOtherRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	type seededAsk struct {
		pool                                               *pgxpool.Pool
		rec                                                actRowCaseRecord
		identity, wrongType, wrongKey, openedOnly, highest int64
	}
	seed := func(askID, otherAskID string, fillers int) seededAsk {
		t.Helper()
		database := storetest.Open(t)
		pool, err := pgxpool.New(ctx, database.Pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		const doc = "0195d1a0-3242-7000-8000-00000000ad01"
		for _, statement := range []string{
			`insert into projects (key, name, default_assignee) values ('ARID', 'Ask identity', 'alice')`,
			`insert into issues (key, project_key, number, title, created_by, rank)
				values ('ARID-1', 'ARID', 1, 'Ask identity', '{"kind":"session","id":"s"}', 'U')`,
			`insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ('` + doc + `', 'ARID-1', 'ARID', 'spec', 'spec.md', 'doc', true, '{"kind":"session","id":"s"}')`,
		} {
			if _, err := pool.Exec(ctx, statement); err != nil {
				t.Fatalf("seed the ask's issue: %v", err)
			}
		}
		if _, err := pool.Exec(ctx, `
			insert into asks (id, issue_key, block_id, block_artifact_id, author, question, options, multiple, urgency, state)
			values ($1, 'ARID-1', 'block-1', $2, '{"kind":"session","id":"s"}', 'Ship it?',
				'[{"label":"Yes","description":"Now."},{"label":"No","description":"Later."}]', false, 'med', 'open')
		`, askID, doc); err != nil {
			t.Fatalf("seed ask: %v", err)
		}
		seq := 0
		event := func(kind, payload string) int64 {
			t.Helper()
			seq++
			var id int64
			if err := pool.QueryRow(ctx, `
				insert into events (issue_key, seq, type, actor, payload, notify, published_at)
				values ('ARID-1', $1, $2, '{"kind":"system","id":"document-settlement"}', $3::jsonb, false, now())
				returning id
			`, seq, kind, payload).Scan(&id); err != nil {
				t.Fatalf("seed %s event: %v", kind, err)
			}
			return id
		}
		for range fillers {
			event("issue.updated", `{}`)
		}
		s := seededAsk{pool: pool, rec: actRowCaseRecord{IssueKey: "ARID-1", AskID: askID}}
		s.wrongType = event("ask.asked_of", `{"id":"`+askID+`"}`)
		s.wrongKey = event("ask.opened", `{"id":"`+otherAskID+`","ask_id":"`+askID+`"}`)
		s.identity = event("ask.answered", `{"id":"`+askID+`"}`)
		s.openedOnly = event("ask.opened", `{"id":"`+askID+`"}`)
		s.highest = event("ask.edited", `{"id":"`+askID+`"}`)
		return s
	}
	left := seed("0195d1a0-3242-7000-8000-00000000a501", "0195d1a0-3242-7000-8000-00000000a5f1", 0)
	right := seed("0195d1a0-3242-7000-8000-00000000a502", "0195d1a0-3242-7000-8000-00000000a5f2", 1)
	for _, side := range []seededAsk{left, right} {
		if got, ok := actRowAskIdentityEventID(ctx, side.pool, side.rec.AskID); !ok || got != side.identity {
			t.Fatalf("identity event of %s: got %d (found=%v), want its ask.answered event %d", side.rec.AskID, got, ok, side.identity)
		}
	}

	binders := []struct {
		name string
		bind func(lRoot, rRoot any, built *identifierBuiltRequest, binder *identifierIDBinder)
	}{
		{"reads", func(lRoot, rRoot any, built *identifierBuiltRequest, binder *identifierIDBinder) {
			actRowBindAskRowAt(ctx, left.pool, right.pool, "$", left.rec, right.rec, true, lRoot, rRoot, built, binder)
		}},
		{"act", func(lRoot, rRoot any, built *identifierBuiltRequest, binder *identifierIDBinder) {
			actRowBindAskRow(ctx, left.pool, right.pool, left.rec, right.rec, true, lRoot, rRoot, built, binder)
		}},
	}
	cases := []struct {
		name                  string
		leftValue, rightValue int64
		wantEqual             bool
	}{
		{"identity-event-binds", left.identity, right.identity, true},
		{"wrong-type-event-fails", left.wrongType, right.wrongType, false},
		{"wrong-key-event-fails", left.wrongKey, right.wrongKey, false},
		{"opened-alone-rule-fails", left.openedOnly, right.openedOnly, false},
		{"highest-id-rule-fails", left.highest, right.highest, false},
		{"right-opened-alone-rule-fails", left.identity, right.openedOnly, false},
		{"right-highest-id-rule-fails", left.identity, right.highest, false},
		{"identity-against-wrong-key-fails", left.identity, right.wrongKey, false},
	}
	for _, b := range binders {
		for _, c := range cases {
			t.Run(b.name+"/"+c.name, func(t *testing.T) {
				lBytes := []byte(fmt.Sprintf("{\"opened_event_id\":%d}\n", c.leftValue))
				rBytes := []byte(fmt.Sprintf("{\"opened_event_id\":%d}\n", c.rightValue))
				lRoot, lErr := decodeStrictJSON(lBytes)
				rRoot, rErr := decodeStrictJSON(rBytes)
				if lErr != nil || rErr != nil {
					t.Fatalf("decode answers: left=%v right=%v", lErr, rErr)
				}
				built := identifierBuiltRequest{IDPaths: map[string]string{}, TimestampPaths: map[string]identifierTimestampBinding{}}
				binder := newIdentifierIDBinder()
				b.bind(lRoot, rRoot, &built, binder)
				res := compareIdentifierAnswers(
					identifierObservedAnswer{Method: http.MethodGet, Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: lBytes},
					identifierObservedAnswer{Method: http.MethodGet, Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: rBytes},
					identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths},
				)
				if res.Equal != c.wantEqual {
					t.Fatalf("opened_event_id left=%d right=%d: equal=%v, want %v: %v", c.leftValue, c.rightValue, res.Equal, c.wantEqual, res.Differences)
				}
			})
		}
	}
}
