//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	famKeyedValuePlaceholder    = "a value that holds a lone carriage return"
	famKeyedPathPlaceholder     = "a path that holds a lone carriage return"
	famKeyedQuestionPlaceholder = "a question that holds a lone carriage return"
)

type famKeyedWarningSeed struct {
	EntryID     string
	Method      string
	Path        string
	Body        string
	Headers     http.Header
	Credential  identifierCredentialKind
	Key         string
	Login       string
	SideTokens  []identifierSideTokenPair
	ExtraTables []string
	RowDigest   string
	SeedErr     string
	// StoredStatus and StoredCode are W's refusal stored under the key for an entry whose control
	// form the warning build refuses (control.warningCode): a held refusal, never an accepted control.
	StoredStatus int
	StoredCode   string
}

type famKeyedOldPathSeed struct {
	AskID      string
	Key        string
	Login      string
	HeldPath   string
	Headers    http.Header
	SideTokens []identifierSideTokenPair
	RowDigest  string
}

type famKeyedRecoverySeed struct {
	Name        string
	Method      string
	Path        string
	Body        string
	Headers     http.Header
	Credential  identifierCredentialKind
	Key         string
	Login       string
	WantStatus  int
	WantCode    string
	WantField   string
	SideTokens  []identifierSideTokenPair
	ExtraTables []string
	RowDigest   string
	ParentKey   string
	ChildKey    string
	ChildStatus string
}

var (
	famKeyedSeedsMu      sync.Mutex
	famKeyedEntrySeeds   = map[string]famKeyedWarningSeed{}
	famKeyedOldPath      *famKeyedOldPathSeed
	famKeyedRecoveryList []famKeyedRecoverySeed

	famKeyedRecoveryNames = []string{"committed-broadcast", "committed-upload", "committed-status-change", "abandoned-status-change"}
)

func init() {
	registerIdentifierWarningSeeder("famKeyed-warning-seeds", famKeyedSeedWarning)
	registerIdentifierFamily(identifierFamilyHook{
		Name:            "keyed",
		Modes:           []string{idRefModeComplete, idRefModeProduction},
		Implemented:     true,
		NeedsUpgradedDB: true,
		Run:             famKeyedRun,
	})
}

func famKeyedWarningCodes(t *testing.T) map[string]string {
	t.Helper()
	path := filepath.Join("..", "..", "internal", "dispatch", "api", "testdata", "identifier-inventory.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var inv struct {
		Entries []struct {
			ID      string `json:"id"`
			Control *struct {
				WarningCode string `json:"warningCode"`
			} `json:"control"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &inv); err != nil {
		t.Fatalf("decode warningCode from %s: %v", path, err)
	}
	codes := map[string]string{}
	for _, e := range inv.Entries {
		if e.Control != nil && e.Control.WarningCode != "" {
			codes[e.ID] = e.Control.WarningCode
		}
	}
	return codes
}

func famKeyedControlForm(entry identifierInventoryEntry) string {
	if entry.Control == nil {
		return ""
	}
	if entry.Control.Form != "" {
		return entry.Control.Form
	}
	if len(entry.Control.Forms) > 0 {
		return entry.Control.Forms[0]
	}
	return ""
}

func famKeyedJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return string(raw)
}

func famKeyedCloneHeaders(h http.Header) http.Header {
	out := http.Header{}
	for k, vals := range h {
		out[k] = slices.Clone(vals)
	}
	return out
}

func famKeyedSendRaw(t *testing.T, stack *identifierRoleStack, method, path string, headers http.Header, body string, userAgent string) (httpAnswer, []string) {
	t.Helper()
	h := famKeyedCloneHeaders(headers)
	if userAgent != "" {
		h.Set("User-Agent", userAgent)
	}
	beforeLogLen := len(stack.Process.Output.String())
	ans := doHTTPRequest(t, stack.DirectHTTP, method, stack.Process.url(path), idRefCanonicalHost, h, body)
	if userAgent != "" {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			out := stack.Process.Output.String()
			if beforeLogLen <= len(out) && strings.Contains(out[beforeLogLen:], userAgent) {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	out := stack.Process.Output.String()
	var slice string
	if beforeLogLen <= len(out) {
		slice = out[beforeLogLen:]
	}
	parsed, err := parseDispatchLogOutput([]byte(slice))
	if err != nil {
		t.Fatalf("%s parse request logs: %v", stack.Role, err)
	}
	return ans, parsed.AllLines
}

func famKeyedReplayHeaders(t *testing.T, stack *identifierRoleStack, kind identifierCredentialKind, method, path string, stored http.Header, key string) http.Header {
	t.Helper()
	h := famKeyedCloneHeaders(stored)
	if kind == credBrokerPerson {
		fresh := stack.credentialHeaders(t, credBrokerPerson, method, path)
		h.Set("Authorization", fresh.Get("Authorization"))
		h.Set("DPoP", fresh.Get("DPoP"))
	}
	if key != "" {
		h.Set(contracts.IdempotencyKeyHeader, key)
	}
	return h
}

func famKeyedKeyCount(t *testing.T, pool *pgxpool.Pool, key string) (int, int, int) {
	t.Helper()
	ctx := context.Background()
	var keys, steps, msgKeys int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM request_keys WHERE idempotency_key = $1`, key).Scan(&keys); err != nil {
		t.Fatalf("count request_keys for key: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM request_key_steps WHERE idempotency_key = $1`, key).Scan(&steps); err != nil {
		t.Fatalf("count request_key_steps for key: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM message_send_request_keys WHERE send_request_key = $1`, key).Scan(&msgKeys); err != nil {
		t.Fatalf("count message_send_request_keys for key: %v", err)
	}
	return keys, steps, msgKeys
}

func famKeyedKeyLogin(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var login string
	if err := pool.QueryRow(context.Background(), `SELECT login FROM request_keys WHERE idempotency_key = $1`, key).Scan(&login); err != nil {
		t.Fatalf("find login for request_keys row: %v", err)
	}
	return login
}

func famKeyedKeyRowDigest(t *testing.T, pool *pgxpool.Pool, login, key string, includeLease bool) string {
	t.Helper()
	ctx := context.Background()
	var (
		digest      string
		method      string
		path        string
		attempt     int
		leasedAt    *time.Time
		status      *int
		headers     string
		response    []byte
		recovery    string
		committedAt *time.Time
		createdAt   time.Time
	)
	if err := pool.QueryRow(ctx, `
		SELECT request_digest, method, path, attempt, leased_at, status,
		       coalesce(headers::text, ''), response, coalesce(recovery::text, ''), committed_at, created_at
		FROM request_keys WHERE login = $1 AND idempotency_key = $2
	`, login, key).Scan(&digest, &method, &path, &attempt, &leasedAt, &status, &headers, &response, &recovery, &committedAt, &createdAt); err != nil {
		t.Fatalf("read request_keys row: %v", err)
	}
	h := sha256.New()
	put := func(s string) {
		fmt.Fprintf(h, "%d:%s|", len(s), s)
	}
	put(digest)
	put(method)
	put(path)
	put(strconv.Itoa(attempt))
	if includeLease {
		if leasedAt != nil {
			put(leasedAt.UTC().Format(time.RFC3339Nano))
		} else {
			put("<nil>")
		}
	}
	if status != nil {
		put(strconv.Itoa(*status))
	} else {
		put("<nil>")
	}
	put(headers)
	h.Write(response)
	h.Write([]byte("|"))
	put(recovery)
	if committedAt != nil {
		put(committedAt.UTC().Format(time.RFC3339Nano))
	} else {
		put("<nil>")
	}
	put(createdAt.UTC().Format(time.RFC3339Nano))

	rows, err := pool.Query(ctx, `
		SELECT id, entry::text, coalesce(moved::text, '')
		FROM request_key_steps WHERE login = $1 AND idempotency_key = $2 ORDER BY id
	`, login, key)
	if err != nil {
		t.Fatalf("read request_key_steps: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var entryText, movedText string
		if err := rows.Scan(&id, &entryText, &movedText); err != nil {
			t.Fatalf("scan request_key_steps: %v", err)
		}
		put(strconv.FormatInt(id, 10))
		put(entryText)
		put(movedText)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate request_key_steps: %v", err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func famKeyedAssertPreClaimRefusal(t *testing.T, label string, wantStatus int, wantCode, field string, sideTokens []identifierSideTokenPair, ans httpAnswer, logLines []string) {
	t.Helper()
	if ans.status != wantStatus {
		t.Errorf("%s: status=%d, want refusal status %d", label, ans.status, wantStatus)
	}
	rb, err := parseRefusalBody(ans.body)
	if err != nil {
		t.Errorf("%s: answer is not a refusal JSON body: %v", label, err)
	} else {
		if rb.Code != wantCode {
			t.Errorf("%s: refusal code=%q, want %q", label, rb.Code, wantCode)
		}
		fieldWord := inventoryFieldWord(field)
		low := strings.ToLower(rb.Error)
		if !strings.Contains(low, strings.ToLower(fieldWord)) || !strings.Contains(low, "lone carriage return") || !strings.Contains(low, "remove") {
			t.Errorf("%s: refusal error must name field %q, say 'lone carriage return' and say 'remove' (sha256=%s)", label, fieldWord, sha256HexString(rb.Error))
		}
	}
	if echoed := ans.header.Get(contracts.IdempotencyKeyHeader); echoed != "" {
		t.Errorf("%s: pre-claim refusal echoed %s", label, contracts.IdempotencyKeyHeader)
	}
	if rep := ans.header.Get(contracts.IdempotencyReplayedHeader); rep != "" {
		t.Errorf("%s: pre-claim refusal set %s=%q", label, contracts.IdempotencyReplayedHeader, rep)
	}
	if findings := scanIdentifierLeaks(ans.body, ans.header, logLines, identifierLeakScanConfig{
		CaseID: label,
		Tokens: sideTokens,
	}); len(findings) != 0 {
		t.Errorf("%s: layered R4 scanner detected leak: %s", label, formatLeakFindingsSummary(findings))
	}
}

func famKeyedWaitPatchQueuedBehind(t *testing.T, pool *pgxpool.Pool, holder pgx.Tx, answered <-chan httpAnswer) uint32 {
	t.Helper()
	ctx := context.Background()
	return testwait.Until(t, "issue-patch backend queued behind lock", func() (uint32, bool) {
		select {
		case early := <-answered:
			t.Fatalf("first request answered %d (%s) before queueing behind lock", early.status, early.code())
		default:
		}
		rows, err := pool.Query(ctx, `
			SELECT pid FROM pg_stat_activity
			WHERE datname = current_database() AND application_name = $1
		`, api.IssuePatchApplicationName)
		if err != nil {
			t.Fatalf("read pg_stat_activity: %v", err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("collect pg_stat_activity pids: %v", err)
		}
		for _, pid := range pids {
			queued, err := storetest.QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatalf("check lock queue for pid %d: %v", pid, err)
			}
			if queued {
				return pid, true
			}
		}
		return 0, false
	})
}

func famKeyedCreateProject(t *testing.T, stack *identifierRoleStack, key string) {
	t.Helper()
	stack.ensureSeedProject(t, key)
}

func famKeyedCreateIssue(t *testing.T, stack *identifierRoleStack, project, title, parent string) (string, string) {
	t.Helper()
	payload := map[string]any{
		"project": project,
		"title":   title,
		"spec":    "# Spec\n\nSeeded issue.\n",
		"force":   true,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}
	if parent != "" {
		payload["parent"] = parent
	}
	ans, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
		Method:     http.MethodPost,
		Path:       "/api/v1/issues",
		Body:       famKeyedJSON(t, payload),
		Credential: credPersonalPerson,
		UserAgent:  "fam-keyed-seed-issue-" + project,
	})
	if ans.status != http.StatusCreated {
		t.Fatalf("%s create issue in %s: status=%d body=%s", stack.Role, project, ans.status, string(ans.body))
	}
	var out struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Key == "" {
		t.Fatalf("%s decode created issue: err=%v body=%s", stack.Role, err, string(ans.body))
	}
	return out.Key, out.PrimaryArtifactID
}

func famKeyedSeedWarning(t *testing.T, w *identifierRoleStack) {
	t.Helper()
	inv := loadIdentifierInventory(t)
	warningCodes := famKeyedWarningCodes(t)

	idRefRegistryMu.Lock()
	builders := make(map[string]registeredEntryBuilder, len(idRefEntryBuilders))
	maps.Copy(builders, idRefEntryBuilders)
	idRefRegistryMu.Unlock()

	famKeyedSeedsMu.Lock()
	famKeyedEntrySeeds = map[string]famKeyedWarningSeed{}
	famKeyedOldPath = nil
	famKeyedRecoveryList = nil
	famKeyedSeedsMu.Unlock()

	// The near-copy gate refuses an issue create whose title nearly repeats an open issue's in the
	// same project, and builders' titles differ only by their sequence number, so the seeds keep a
	// project no other phase writes to.
	const seedProject = "FKWS"
	famKeyedCreateProject(t, w, seedProject)
	var seq int64 = 90000
	for _, entry := range inv.Entries {
		if entry.Class != "refuses" || !entry.Keyed || entry.warningBuildMode() != "reads" {
			continue
		}
		reg, ok := builders[entry.ID]
		if !ok {
			continue
		}
		form := famKeyedControlForm(entry)
		if form == "" || !slices.Contains(reg.Forms, form) {
			continue
		}
		entry := entry
		t.Run("keyed/"+entry.ID+"/warning-key-finished/w-seed", func(t *testing.T) {
			seq++
			env := &identifierCaseEnv{Stack: w, Project: seedProject, Form: form, Seq: seq}
			req := reg.Builder(t, env, entry, form)
			key := fmt.Sprintf("fam-wfin-%s-%d", entry.ID, seq)
			req.IdempotencyKey = key
			req.UserAgent = fmt.Sprintf("fam-wfin-%s-%d", entry.ID, seq)

			fullHeaders := w.credentialHeaders(t, req.Credential, req.Method, req.Path)
			for k, vals := range req.Headers {
				fullHeaders[k] = slices.Clone(vals)
			}
			fullHeaders.Set(contracts.IdempotencyKeyHeader, key)

			ans, _, _ := w.sendBuilt(t, req)
			seed := famKeyedWarningSeed{
				EntryID:     entry.ID,
				Method:      req.Method,
				Path:        req.Path,
				Body:        req.Body,
				Headers:     fullHeaders,
				Credential:  req.Credential,
				Key:         key,
				SideTokens:  req.SideTokens,
				ExtraTables: req.ExtraTables,
			}
			wantCode := warningCodes[entry.ID]
			switch {
			case entry.Control != nil && ans.status != entry.Control.WarningStatus:
				seed.SeedErr = fmt.Sprintf("W answered %d for %s (%s), want %d", ans.status, entry.ID, form, entry.Control.WarningStatus)
			case wantCode != "" && ans.code() != wantCode:
				seed.SeedErr = fmt.Sprintf("W answered code %q for %s (%s), want stored refusal %s", ans.code(), entry.ID, form, wantCode)
			default:
				if keys, _, _ := famKeyedKeyCount(t, w.Pool, key); keys != 1 {
					seed.SeedErr = fmt.Sprintf("W did not store request_keys row for %s (count=%d)", entry.ID, keys)
					break
				}
				seed.Login = famKeyedKeyLogin(t, w.Pool, key)
				seed.RowDigest = famKeyedKeyRowDigest(t, w.Pool, seed.Login, key, true)
				if wantCode != "" {
					seed.StoredStatus, seed.StoredCode = ans.status, wantCode
					var stored *int
					if err := w.Pool.QueryRow(context.Background(), `SELECT status FROM request_keys WHERE login = $1 AND idempotency_key = $2`, seed.Login, key).Scan(&stored); err != nil || stored == nil || *stored != ans.status {
						seed.SeedErr = fmt.Sprintf("W did not store its %d %s refusal under the key for %s (err=%v)", ans.status, wantCode, entry.ID, err)
					}
				}
			}
			famKeyedSeedsMu.Lock()
			famKeyedEntrySeeds[entry.ID] = seed
			famKeyedSeedsMu.Unlock()
		})
	}

	t.Run("keyed/r03-put-api-v2-asks-id-followers-session-id-path-session-id/old-path-conflict/w-seed", func(t *testing.T) {
		famKeyedSeedOldPathConflict(t, w)
	})
	famKeyedSeedRecoveryKeys(t, w)
}

func famKeyedSeedOldPathConflict(t *testing.T, w *identifierRoleStack) {
	t.Helper()
	const (
		proj  = "FKOP"
		left  = "FKOPLEFTA"
		right = "FKOPRIGHTB"
	)
	famKeyedCreateProject(t, w, proj)
	issueKey, _ := famKeyedCreateIssue(t, w, proj, "Old path conflict seed", "")

	askAns, _, _ := w.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost,
		Path:   "/api/v1/issues/" + issueKey + "/asks",
		Body: famKeyedJSON(t, map[string]any{
			"question": "Follow this legacy ask?",
			"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
			"actor":    map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		}),
		Credential: credSharedAgent,
		UserAgent:  "fam-keyed-oldpath-ask",
	})
	if askAns.status != http.StatusCreated {
		t.Fatalf("W create ask for old-path-conflict: status=%d body=%s", askAns.status, string(askAns.body))
	}
	var askOut struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(askAns.body, &askOut); err != nil || askOut.ID == "" {
		t.Fatalf("W decode ask: err=%v body=%s", err, string(askAns.body))
	}

	rawSess := left + "\r" + right
	path := "/api/v2/asks/" + askOut.ID + "/followers/" + url.PathEscape(rawSess)
	key := "fam-keyed-oldpath-" + askOut.ID[:8]
	headers := w.credentialHeaders(t, credPersonalPerson, http.MethodPut, path)
	headers.Set(contracts.IdempotencyKeyHeader, key)

	ans, _ := famKeyedSendRaw(t, w, http.MethodPut, path, headers, `{}`, "fam-keyed-oldpath-put")
	if ans.status != http.StatusOK {
		t.Fatalf("W PUT %s: status=%d body=%s", path, ans.status, string(ans.body))
	}
	login := famKeyedKeyLogin(t, w.Pool, key)
	var heldPath string
	if err := w.Pool.QueryRow(context.Background(), `SELECT path FROM request_keys WHERE login = $1 AND idempotency_key = $2`, login, key).Scan(&heldPath); err != nil {
		t.Fatalf("read W held path: %v", err)
	}
	if !strings.Contains(heldPath, "\r") {
		t.Fatalf("W stored request_keys.path without lone CR (sha256=%s)", sha256HexString(heldPath))
	}
	famKeyedSeedsMu.Lock()
	famKeyedOldPath = &famKeyedOldPathSeed{
		AskID:      askOut.ID,
		Key:        key,
		Login:      login,
		HeldPath:   heldPath,
		Headers:    headers,
		SideTokens: []identifierSideTokenPair{{FieldID: "path:session_id", Left: left, Right: right}},
		RowDigest:  famKeyedKeyRowDigest(t, w.Pool, login, key, true),
	}
	famKeyedSeedsMu.Unlock()
}

func famKeyedSeedRecoveryKeys(t *testing.T, w *identifierRoleStack) {
	const proj = "FKRC"
	seed := func(name string, fn func(t *testing.T)) {
		t.Run("keyed/recovery-bearing/"+name+"/w-seed", func(t *testing.T) {
			famKeyedCreateProject(t, w, proj)
			fn(t)
		})
	}

	seed("committed-broadcast", func(t *testing.T) {
		const liveSess = "fam-keyed-bc-live"
		regBody := famKeyedJSON(t, map[string]any{
			"session_id":   liveSess,
			"dir":          "/work/fam-keyed-bc",
			"title":        "Broadcast live session",
			"topics":       []string{"notifications.team.famkeyed"},
			"capabilities": []string{"btw", "aside"},
			"delivery":     map[string]any{"consumer": true, "epoch": "ep-fam-keyed-bc"},
		})
		regReq, err := http.NewRequest(http.MethodPost, w.Listener.url("/v1/interests/subscribe"), strings.NewReader(regBody))
		if err != nil {
			t.Fatal(err)
		}
		regReq.Header.Set("Content-Type", "application/json")
		regReq.Header.Set("Authorization", "Bearer "+idRefListenerAPIToken)
		regResp, err := http.DefaultClient.Do(regReq)
		if err != nil {
			t.Fatalf("W register live broadcast session: %v", err)
		}
		regRespBody, _ := io.ReadAll(regResp.Body)
		_ = regResp.Body.Close()
		if regResp.StatusCode != http.StatusOK {
			t.Fatalf("W register live broadcast session: status=%d body=%s", regResp.StatusCode, string(regRespBody))
		}

		bcLeft, bcRight := "FKBCLEFTA", "FKBCRIGHTB"
		bcBody := famKeyedJSON(t, map[string]any{
			"body":        "Keyed recovery broadcast seed.",
			"delivery":    "btw",
			"session_ids": []string{liveSess, bcLeft + "\r" + bcRight},
			"actor":       map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		})
		bcKey := "fam-keyed-rec-broadcast"
		bcHeaders := w.credentialHeaders(t, credPersonalPerson, http.MethodPost, "/api/v1/broadcasts")
		bcHeaders.Set(contracts.IdempotencyKeyHeader, bcKey)
		bcAns, _ := famKeyedSendRaw(t, w, http.MethodPost, "/api/v1/broadcasts", bcHeaders, bcBody, "fam-keyed-seed-bc")
		if bcAns.status != http.StatusCreated {
			t.Fatalf("W seed recovery broadcast: status=%d body=%s", bcAns.status, string(bcAns.body))
		}
		bcLogin := famKeyedKeyLogin(t, w.Pool, bcKey)
		famKeyedRequireRecoveryNotNull(t, w.Pool, "committed-broadcast", bcLogin, bcKey)
		famKeyedAppendRecoverySeed(famKeyedRecoverySeed{
			Name:        "committed-broadcast",
			Method:      http.MethodPost,
			Path:        "/api/v1/broadcasts",
			Body:        bcBody,
			Headers:     bcHeaders,
			Credential:  credPersonalPerson,
			Key:         bcKey,
			Login:       bcLogin,
			WantStatus:  http.StatusBadRequest,
			WantCode:    "BROADCAST_INPUT",
			WantField:   "session_ids",
			SideTokens:  []identifierSideTokenPair{{FieldID: "session_ids[]", Left: bcLeft, Right: bcRight}},
			ExtraTables: []string{"broadcasts", "messages", "message_deliveries"},
			RowDigest:   famKeyedKeyRowDigest(t, w.Pool, bcLogin, bcKey, true),
		})
	})

	seed("committed-upload", func(t *testing.T) {
		upIssue, _ := famKeyedCreateIssue(t, w, proj, "Upload recovery seed", "")
		upLeft, upRight := "FKUPLEFTA", "FKUPRIGHTB"
		upPath := "/api/v1/issues/" + upIssue + "/artifacts"
		upBody := famKeyedJSON(t, map[string]any{
			"name":    upLeft + "\r" + upRight + ".md",
			"content": "# Recovery upload\n\nCommitted on W.\n",
			"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		})
		upKey := "fam-keyed-rec-upload"
		upHeaders := w.credentialHeaders(t, credPersonalPerson, http.MethodPost, upPath)
		upHeaders.Set(contracts.IdempotencyKeyHeader, upKey)
		upAns, _ := famKeyedSendRaw(t, w, http.MethodPost, upPath, upHeaders, upBody, "fam-keyed-seed-up")
		if upAns.status != http.StatusCreated {
			t.Fatalf("W seed recovery upload: status=%d body=%s", upAns.status, string(upAns.body))
		}
		upLogin := famKeyedKeyLogin(t, w.Pool, upKey)
		famKeyedRequireRecoveryNotNull(t, w.Pool, "committed-upload", upLogin, upKey)
		famKeyedAppendRecoverySeed(famKeyedRecoverySeed{
			Name:        "committed-upload",
			Method:      http.MethodPost,
			Path:        upPath,
			Body:        upBody,
			Headers:     upHeaders,
			Credential:  credPersonalPerson,
			Key:         upKey,
			Login:       upLogin,
			WantStatus:  http.StatusBadRequest,
			WantCode:    "INVALID_ARTIFACT",
			WantField:   "name",
			SideTokens:  []identifierSideTokenPair{{FieldID: "name", Left: upLeft, Right: upRight}},
			ExtraTables: []string{"artifacts", "artifact_versions"},
			RowDigest:   famKeyedKeyRowDigest(t, w.Pool, upLogin, upKey, true),
		})
	})

	seed("committed-status-change", func(t *testing.T) {
		scParent, _ := famKeyedCreateIssue(t, w, proj, "Committed status-change parent", "")
		scChild, _ := famKeyedCreateIssue(t, w, proj, "Committed status-change child", scParent)
		scLeft, scRight := "FKSCLEFTA", "FKSCRIGHTB"
		scPath := "/api/v1/issues/" + scParent + "/status-change"
		scBody := famKeyedJSON(t, map[string]any{
			"status":           "in_progress",
			"include_children": true,
			"actor":            map[string]string{"kind": "session", "id": scLeft + "\r" + scRight},
		})
		scKey := "fam-keyed-rec-status-change"
		scHeaders := w.credentialHeaders(t, credSharedAgent, http.MethodPost, scPath)
		scHeaders.Set(contracts.IdempotencyKeyHeader, scKey)
		scAns, _ := famKeyedSendRaw(t, w, http.MethodPost, scPath, scHeaders, scBody, "fam-keyed-seed-sc")
		if scAns.status != http.StatusOK {
			t.Fatalf("W seed committed status-change (%s -> %s): status=%d body=%s", scParent, scChild, scAns.status, string(scAns.body))
		}
		scLogin := famKeyedKeyLogin(t, w.Pool, scKey)
		famKeyedRequireRecoveryNotNull(t, w.Pool, "committed-status-change", scLogin, scKey)
		famKeyedAppendRecoverySeed(famKeyedRecoverySeed{
			Name:        "committed-status-change",
			Method:      http.MethodPost,
			Path:        scPath,
			Body:        scBody,
			Headers:     scHeaders,
			Credential:  credSharedAgent,
			Key:         scKey,
			Login:       scLogin,
			WantStatus:  http.StatusBadRequest,
			WantCode:    "ACTOR_KIND",
			WantField:   "actor.id",
			SideTokens:  []identifierSideTokenPair{{FieldID: "actor.id", Left: scLeft, Right: scRight}},
			ExtraTables: []string{"issues", "comments"},
			RowDigest:   famKeyedKeyRowDigest(t, w.Pool, scLogin, scKey, true),
			ParentKey:   scParent,
			ChildKey:    scChild,
		})
	})

	// A separate W process holds the abandoned status change, so killing it mid-run leaves the
	// shared W stack running while its key lapses with only the first step committed.
	seed("abandoned-status-change", func(t *testing.T) {
		abParent, _ := famKeyedCreateIssue(t, w, proj, "Abandoned status-change parent", "")
		abChild, _ := famKeyedCreateIssue(t, w, proj, "Abandoned status-change child", abParent)
		var initChildStatus string
		if err := w.Pool.QueryRow(context.Background(), `SELECT status FROM issues WHERE key = $1`, abChild).Scan(&initChildStatus); err != nil {
			t.Fatalf("read initial child status: %v", err)
		}
		abLeft, abRight := "FKABLEFTA", "FKABRIGHTB"
		abPath := "/api/v1/issues/" + abParent + "/status-change"
		abBody := famKeyedJSON(t, map[string]any{
			"status":           "in_progress",
			"include_children": true,
			"actor":            map[string]string{"kind": "session", "id": abLeft + "\r" + abRight},
		})
		abKey := "fam-keyed-rec-abandoned-status-change"

		auxW := startDispatchProcessWith(t, w.DatabaseURL, dispatchOptions{
			Binary:     w.Input.DispatchBin,
			SigningKey: w.Rig.signingKey,
		})
		auxW.waitHealthy(t)

		ctx := context.Background()
		holder, err := w.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin child row lock tx: %v", err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if _, err := holder.Exec(ctx, `SELECT 1 FROM issues WHERE key = $1 FOR UPDATE`, abChild); err != nil {
			t.Fatalf("lock child issue %s row: %v", abChild, err)
		}

		abHeaders := http.Header{
			"Authorization":                {"Bearer " + dispatchTestAgentToken},
			contracts.IdempotencyKeyHeader: {abKey},
			"Content-Type":                 {"application/json"},
		}
		answered := make(chan httpAnswer, 1)
		go func() {
			ans, err := auxW.trySend(http.MethodPost, abPath, abBody, abHeaders)
			if err == nil {
				answered <- ans
			}
		}()

		blockedPID := famKeyedWaitPatchQueuedBehind(t, w.Pool, holder, answered)

		var stepCount int
		var parentStatus string
		if err := w.Pool.QueryRow(ctx, `SELECT count(*) FROM request_key_steps WHERE idempotency_key = $1`, abKey).Scan(&stepCount); err != nil {
			t.Fatalf("count abandoned request_key_steps: %v", err)
		}
		if err := w.Pool.QueryRow(ctx, `SELECT status FROM issues WHERE key = $1`, abParent).Scan(&parentStatus); err != nil {
			t.Fatalf("read parent status: %v", err)
		}
		if stepCount < 1 || parentStatus != "in_progress" {
			t.Fatalf("expected step 1 committed before kill (steps=%d parentStatus=%q)", stepCount, parentStatus)
		}

		if err := auxW.Cmd.Process.Signal(syscall.SIGKILL); err != nil {
			t.Fatalf("SIGKILL aux W: %v", err)
		}
		<-auxW.Exited
		// A dead client's backend still queued on the row lock would run step 2's update once the lock
		// is released, so it is ended first.
		_, _ = w.Pool.Exec(ctx, `SELECT pg_terminate_backend($1)`, blockedPID)
		testwait.Until(t, "killed aux W backend to exit", func() (int, bool) {
			var n int
			if err := w.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE pid = $1`, blockedPID).Scan(&n); err != nil {
				return 1, false
			}
			return n, n == 0
		})
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("rollback child row lock: %v", err)
		}

		abLogin := famKeyedKeyLogin(t, w.Pool, abKey)
		if _, err := w.Pool.Exec(ctx, `
		UPDATE request_keys SET leased_at = now() - interval '5 minutes'
		WHERE login = $1 AND idempotency_key = $2 AND status IS NULL
	`, abLogin, abKey); err != nil {
			t.Fatalf("age abandoned key lease: %v", err)
		}

		var childStatus string
		var abStatus *int
		if err := w.Pool.QueryRow(ctx, `SELECT status FROM issues WHERE key = $1`, abChild).Scan(&childStatus); err != nil {
			t.Fatalf("read child status: %v", err)
		}
		if err := w.Pool.QueryRow(ctx, `SELECT status FROM request_keys WHERE login = $1 AND idempotency_key = $2`, abLogin, abKey).Scan(&abStatus); err != nil {
			t.Fatalf("read abandoned key status: %v", err)
		}
		if childStatus != initChildStatus || abStatus != nil {
			t.Fatalf("abandoned status-change seed invalid: childStatus=%q want %q keyStatus=%v", childStatus, initChildStatus, abStatus)
		}

		famKeyedAppendRecoverySeed(famKeyedRecoverySeed{
			Name:        "abandoned-status-change",
			Method:      http.MethodPost,
			Path:        abPath,
			Body:        abBody,
			Headers:     abHeaders,
			Credential:  credSharedAgent,
			Key:         abKey,
			Login:       abLogin,
			WantStatus:  http.StatusBadRequest,
			WantCode:    "ACTOR_KIND",
			WantField:   "actor.id",
			SideTokens:  []identifierSideTokenPair{{FieldID: "actor.id", Left: abLeft, Right: abRight}},
			ExtraTables: []string{"issues", "comments"},
			RowDigest:   famKeyedKeyRowDigest(t, w.Pool, abLogin, abKey, true),
			ParentKey:   abParent,
			ChildKey:    abChild,
			ChildStatus: initChildStatus,
		})
	})
}

func famKeyedRequireRecoveryNotNull(t *testing.T, pool *pgxpool.Pool, name, login, key string) {
	t.Helper()
	var hasRecovery bool
	if err := pool.QueryRow(context.Background(), `
		SELECT recovery IS NOT NULL OR EXISTS (SELECT 1 FROM request_key_steps WHERE login = $1 AND idempotency_key = $2)
		FROM request_keys WHERE login = $1 AND idempotency_key = $2
	`, login, key).Scan(&hasRecovery); err != nil || !hasRecovery {
		t.Fatalf("seed %s: expected non-null recovery point (hasRecovery=%v err=%v)", name, hasRecovery, err)
	}
}

func famKeyedAppendRecoverySeed(seed famKeyedRecoverySeed) {
	famKeyedSeedsMu.Lock()
	defer famKeyedSeedsMu.Unlock()
	famKeyedRecoveryList = append(famKeyedRecoveryList, seed)
}

func famKeyedRun(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	const (
		freshProject    = "FKFR"
		baseSeedProject = "FKBF"
	)
	famKeyedCreateProject(t, head, freshProject)
	famKeyedCreateProject(t, head, baseSeedProject)
	idRefRegistryMu.Lock()
	builders := make(map[string]registeredEntryBuilder, len(idRefEntryBuilders))
	maps.Copy(builders, idRefEntryBuilders)
	idRefRegistryMu.Unlock()

	var upgraded *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		upgraded = h.ensureUpgradedFromWarning(t)
	}

	famKeyedSeedsMu.Lock()
	entrySeeds := make(map[string]famKeyedWarningSeed, len(famKeyedEntrySeeds))
	maps.Copy(entrySeeds, famKeyedEntrySeeds)
	oldPathSeed := famKeyedOldPath
	recoverySeeds := slices.Clone(famKeyedRecoveryList)
	famKeyedSeedsMu.Unlock()

	warningCodes := famKeyedWarningCodes(t)
	var noControl []string
	for _, entry := range h.Inventory.Entries {
		if entry.Class != "refuses" || !entry.Keyed {
			continue
		}
		if entry.Control == nil {
			noControl = append(noControl, entry.ID+" ("+entry.NoControl+")")
			continue
		}
		entry := entry
		t.Run(entry.ID, func(t *testing.T) {
			t.Run("fresh-key", func(t *testing.T) {
				reg, ok := builders[entry.ID]
				if !ok {
					t.Fatalf("no registered builder for keyed refuses entry %s (%s %s field=%s branch=%s)",
						entry.ID, entry.Method, entry.Pattern, entry.Field, entry.Branch)
				}
				controlForm := famKeyedControlForm(entry)
				if controlForm == "" || !slices.Contains(reg.Forms, controlForm) {
					t.Fatalf("builder for %s does not register control form %q (registered=%v)", entry.ID, controlForm, reg.Forms)
				}
				seq := h.caseCounter.Add(1)
				env := &identifierCaseEnv{Stack: head, Project: freshProject, Form: controlForm, Seq: seq}
				req := reg.Builder(t, env, entry, controlForm)
				key := fmt.Sprintf("fam-fresh-%s-%d", entry.ID, seq)
				req.IdempotencyKey = key
				req.UserAgent = h.nextUserAgent("keyed-fresh-" + entry.ID)

				before := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, req.ExtraTables)
				ans, _, logLines := head.sendBuilt(t, req)
				after := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, req.ExtraTables)

				famKeyedAssertPreClaimRefusal(t, "keyed/"+entry.ID+"/fresh-key", entry.Status, entry.Code, entry.Field, req.SideTokens, ans, logLines)
				if keys, steps, msgKeys := famKeyedKeyCount(t, head.Pool, key); keys != 0 || steps != 0 || msgKeys != 0 {
					t.Errorf("keyed/%s/fresh-key: refused write left key rows (request_keys=%d steps=%d message_send_request_keys=%d)",
						entry.ID, keys, steps, msgKeys)
				}
				assertEffectSnapshotEqual(t, "keyed/"+entry.ID+"/fresh-key", before, after)

				cleanEnv := &identifierCaseEnv{Stack: head, Project: freshProject, Form: "ordinary", Seq: h.caseCounter.Add(1)}
				cleanReq := reg.Builder(t, cleanEnv, entry, "ordinary")
				cleanReq.IdempotencyKey = key
				cleanReq.UserAgent = h.nextUserAgent("keyed-fresh-clean-" + entry.ID)
				cleanAns, _, _ := head.sendBuilt(t, cleanReq)
				if cleanAns.status != entry.Ordinary.Status {
					t.Errorf("keyed/%s/fresh-key clean retry under same key: status=%d (code=%q), want %d",
						entry.ID, cleanAns.status, cleanAns.code(), entry.Ordinary.Status)
				}
				if echoed := cleanAns.header.Get(contracts.IdempotencyKeyHeader); echoed != key {
					t.Errorf("keyed/%s/fresh-key clean retry: %s=%q, want key echoed", entry.ID, contracts.IdempotencyKeyHeader, echoed)
				}
				if rep := cleanAns.header.Get(contracts.IdempotencyReplayedHeader); rep != "" {
					t.Errorf("keyed/%s/fresh-key clean retry: unexpectedly marked replayed (%q)", entry.ID, rep)
				}
			})

			if h.Inputs.Mode == idRefModeComplete {
				t.Run("warning-key-finished", func(t *testing.T) {
					if entry.warningBuildMode() == "reads" {
						seed, ok := entrySeeds[entry.ID]
						if !ok {
							t.Fatalf("no W warning-key-finished seed for %s (missing builder or control form)", entry.ID)
						}
						if seed.SeedErr != "" {
							t.Fatalf("W seed failed: %s", seed.SeedErr)
						}
						beforeRow := famKeyedKeyRowDigest(t, upgraded.Pool, seed.Login, seed.Key, true)
						if beforeRow != seed.RowDigest {
							t.Fatalf("W-seeded key row changed during migration")
						}
						beforeSnap := captureEffectSnapshot(t, context.Background(), upgraded.Pool, upgraded.Probes, seed.ExtraTables)
						replayHeaders := famKeyedReplayHeaders(t, upgraded, seed.Credential, seed.Method, seed.Path, seed.Headers, seed.Key)
						ans, logLines := famKeyedSendRaw(t, upgraded, seed.Method, seed.Path, replayHeaders, seed.Body, h.nextUserAgent("keyed-wfin-"+entry.ID))
						afterSnap := captureEffectSnapshot(t, context.Background(), upgraded.Pool, upgraded.Probes, seed.ExtraTables)
						afterRow := famKeyedKeyRowDigest(t, upgraded.Pool, seed.Login, seed.Key, true)

						famKeyedAssertPreClaimRefusal(t, "keyed/"+entry.ID+"/warning-key-finished", entry.Status, entry.Code, entry.Field, seed.SideTokens, ans, logLines)
						if seed.StoredCode != "" {
							t.Logf("keyed/%s/warning-key-finished held W's stored %d %s refusal, not an accepted control", entry.ID, seed.StoredStatus, seed.StoredCode)
						}
						if afterRow != beforeRow {
							t.Errorf("keyed/%s/warning-key-finished: held W request_keys row changed", entry.ID)
						}
						assertEffectSnapshotEqual(t, "keyed/"+entry.ID+"/warning-key-finished", beforeSnap, afterSnap)
						return
					}
					// W predates or ignores this entry, so migration-compatible B seeds the held finished key on H's DB.
					reg, ok := builders[entry.ID]
					if !ok {
						t.Fatalf("no registered builder for %s", entry.ID)
					}
					controlForm := famKeyedControlForm(entry)
					if controlForm == "" || !slices.Contains(reg.Forms, controlForm) {
						t.Fatalf("builder for %s lacks control form %q", entry.ID, controlForm)
					}
					baseOnH := h.ensureBaseOn(t, head.DatabaseURL)
					seq := h.caseCounter.Add(1)
					env := &identifierCaseEnv{Stack: baseOnH, Project: baseSeedProject, Form: controlForm, Seq: seq}
					req := reg.Builder(t, env, entry, controlForm)
					key := fmt.Sprintf("fam-bfin-%s-%d", entry.ID, seq)
					req.IdempotencyKey = key
					req.UserAgent = h.nextUserAgent("keyed-bfin-seed-" + entry.ID)
					fullHeaders := baseOnH.credentialHeaders(t, req.Credential, req.Method, req.Path)
					for k, vals := range req.Headers {
						fullHeaders[k] = slices.Clone(vals)
					}
					fullHeaders.Set(contracts.IdempotencyKeyHeader, key)
					bAns, _, _ := baseOnH.sendBuilt(t, req)
					if entry.Control != nil && bAns.status != entry.Control.WarningStatus {
						t.Fatalf("B seed for %s (%s): status=%d, want %d", entry.ID, controlForm, bAns.status, entry.Control.WarningStatus)
					}
					if code := warningCodes[entry.ID]; code != "" && bAns.code() != code {
						t.Fatalf("B seed for %s (%s): code=%q, want stored refusal %s", entry.ID, controlForm, bAns.code(), code)
					}
					login := famKeyedKeyLogin(t, head.Pool, key)
					beforeRow := famKeyedKeyRowDigest(t, head.Pool, login, key, true)
					beforeSnap := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, req.ExtraTables)
					replayHeaders := famKeyedReplayHeaders(t, head, req.Credential, req.Method, req.Path, fullHeaders, key)
					ans, logLines := famKeyedSendRaw(t, head, req.Method, req.Path, replayHeaders, req.Body, h.nextUserAgent("keyed-bfin-"+entry.ID))
					afterSnap := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, req.ExtraTables)
					afterRow := famKeyedKeyRowDigest(t, head.Pool, login, key, true)

					famKeyedAssertPreClaimRefusal(t, "keyed/"+entry.ID+"/warning-key-finished", entry.Status, entry.Code, entry.Field, req.SideTokens, ans, logLines)
					if afterRow != beforeRow {
						t.Errorf("keyed/%s/warning-key-finished: held B request_keys row changed", entry.ID)
					}
					assertEffectSnapshotEqual(t, "keyed/"+entry.ID+"/warning-key-finished", beforeSnap, afterSnap)
				})
			}
		})
	}
	if len(noControl) > 0 {
		t.Logf("keyed: %d keyed refuses entries have no accepted warning-build form, so no fresh-key or warning-key-finished control is claimed for them: %s",
			len(noControl), strings.Join(noControl, "; "))
	}

	if h.Inputs.Mode == idRefModeComplete {
		famKeyedRunInFlight(t, h, head)
		t.Run("r03-put-api-v2-asks-id-followers-session-id-path-session-id/old-path-conflict", func(t *testing.T) {
			famKeyedRunOldPathConflict(t, h, upgraded, oldPathSeed)
		})
		t.Run("recovery-bearing", func(t *testing.T) {
			famKeyedRunRecoverySeeds(t, h, upgraded, recoverySeeds)
		})
	}
}

func famKeyedRunInFlight(t *testing.T, h *identifierRefusalsHarness, head *identifierRoleStack) {
	baseOnH := h.ensureBaseOn(t, head.DatabaseURL)
	const proj = "FKIF"
	famKeyedCreateProject(t, head, proj)

	for _, tc := range []struct {
		name    string
		entryID string
		pathFmt string
	}{
		{"v1-issue-labels-patch", "r05-patch-api-v1-issues-key-labels", "/api/v1/issues/%s"},
		{"v2-issue-labels-patch", "r05-patch-api-v2-issues-key-labels-plain", "/api/v2/issues/%s"},
	} {
		t.Run(tc.entryID+"/warning-key-inflight", func(t *testing.T) {
			issueKey, _ := famKeyedCreateIssue(t, head, proj, "In-flight barrier "+tc.name, "")
			path := fmt.Sprintf(tc.pathFmt, issueKey)
			left, right := "FKIFLEFTA", "FKIFRIGHTB"
			body := famKeyedJSON(t, map[string]any{
				"labels": []string{left + "\r" + right},
				"actor":  map[string]string{"kind": "session", "id": idRefSharedAgentSess},
			})
			key := fmt.Sprintf("fam-inflight-%s-%d", tc.name, h.caseCounter.Add(1))

			ctx := context.Background()
			holder, err := head.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin owner lock tx: %v", err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if err := store.LockOwner(ctx, holder, store.IssueOwner(issueKey)); err != nil {
				t.Fatalf("hold issue owner lock %s: %v", issueKey, err)
			}

			firstHeaders := baseOnH.credentialHeaders(t, credPersonalPerson, http.MethodPatch, path)
			firstHeaders.Set(contracts.IdempotencyKeyHeader, key)
			firstHeaders.Set("User-Agent", h.nextUserAgent("inflight-b-"+tc.name))

			firstDone := make(chan httpAnswer, 1)
			go func() {
				req, err := http.NewRequest(http.MethodPatch, baseOnH.Process.url(path), strings.NewReader(body))
				if err != nil {
					firstDone <- httpAnswer{status: -1, body: []byte(err.Error())}
					return
				}
				req.Header = famKeyedCloneHeaders(firstHeaders)
				req.Header.Set("Content-Type", "application/json")
				req.Host = idRefCanonicalHost
				resp, err := baseOnH.DirectHTTP.Do(req)
				if err != nil {
					firstDone <- httpAnswer{status: -1, body: []byte(err.Error())}
					return
				}
				defer resp.Body.Close()
				raw, _ := io.ReadAll(resp.Body)
				firstDone <- httpAnswer{status: resp.StatusCode, header: resp.Header, body: raw}
			}()

			famKeyedWaitPatchQueuedBehind(t, head.Pool, holder, firstDone)

			login := famKeyedKeyLogin(t, head.Pool, key)
			beforeRow := famKeyedKeyRowDigest(t, head.Pool, login, key, false)

			repeatHeaders := famKeyedCloneHeaders(firstHeaders)
			repeatAns, _ := famKeyedSendRaw(t, head, http.MethodPatch, path, repeatHeaders, body, h.nextUserAgent("inflight-h-"+tc.name))
			afterRow := famKeyedKeyRowDigest(t, head.Pool, login, key, false)

			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release owner lock: %v", err)
			}
			firstAns := testwait.Receive(t, "B first request answer after lock release", firstDone)
			if firstAns.status != http.StatusOK {
				t.Fatalf("B first request %s: status=%d body=%s", path, firstAns.status, string(firstAns.body))
			}

			if repeatAns.status != http.StatusConflict || repeatAns.code() != "KEY_IN_FLIGHT" {
				t.Errorf("%s repeat on H while B in flight: status=%d code=%q, want 409 KEY_IN_FLIGHT", tc.name, repeatAns.status, repeatAns.code())
			}
			if echoed := repeatAns.header.Get(contracts.IdempotencyKeyHeader); echoed != key {
				t.Errorf("%s repeat on H: %s=%q, want key echoed", tc.name, contracts.IdempotencyKeyHeader, echoed)
			}
			if afterRow != beforeRow {
				t.Errorf("%s repeat on H modified held in-flight key row", tc.name)
			}
		})
	}
}

func famKeyedRunOldPathConflict(t *testing.T, h *identifierRefusalsHarness, upgraded *identifierRoleStack, seed *famKeyedOldPathSeed) {
	if seed == nil {
		t.Fatal("old-path-conflict W seed did not run")
	}
	var heldPath string
	if err := upgraded.Pool.QueryRow(context.Background(), `SELECT path FROM request_keys WHERE login = $1 AND idempotency_key = $2`, seed.Login, seed.Key).Scan(&heldPath); err != nil {
		t.Fatalf("read upgraded request_keys.path: %v", err)
	}
	if heldPath != seed.HeldPath {
		t.Fatalf("request_keys.path changed across upgrade")
	}
	beforeRow := famKeyedKeyRowDigest(t, upgraded.Pool, seed.Login, seed.Key, true)
	if beforeRow != seed.RowDigest {
		t.Fatalf("W-seeded old-path key row changed across upgrade")
	}
	beforeSnap := captureEffectSnapshot(t, context.Background(), upgraded.Pool, upgraded.Probes, []string{"ask_followers"})

	cleanPath := "/api/v2/asks/" + seed.AskID + "/followers/fam-keyed-clean-follower"
	headers := famKeyedReplayHeaders(t, upgraded, credPersonalPerson, http.MethodPut, cleanPath, seed.Headers, seed.Key)
	ans, logLines := famKeyedSendRaw(t, upgraded, http.MethodPut, cleanPath, headers, `{}`, h.nextUserAgent("keyed-oldpath"))

	afterSnap := captureEffectSnapshot(t, context.Background(), upgraded.Pool, upgraded.Probes, []string{"ask_followers"})
	afterRow := famKeyedKeyRowDigest(t, upgraded.Pool, seed.Login, seed.Key, true)

	if ans.status != http.StatusUnprocessableEntity {
		t.Errorf("old-path-conflict: status=%d, want 422", ans.status)
	}
	rb, err := parseRefusalBody(ans.body)
	if err != nil {
		t.Errorf("old-path-conflict: invalid refusal body: %v", err)
	} else {
		if rb.Code != "KEY_REUSED" {
			t.Errorf("old-path-conflict: code=%q, want KEY_REUSED", rb.Code)
		}
		if !strings.Contains(rb.Error, "PUT "+famKeyedPathPlaceholder) {
			t.Errorf("old-path-conflict: error missing method + path placeholder (sha256=%s)", sha256HexString(rb.Error))
		}
	}
	if echoed := ans.header.Get(contracts.IdempotencyKeyHeader); echoed != seed.Key {
		t.Errorf("old-path-conflict: %s=%q, want key echoed", contracts.IdempotencyKeyHeader, echoed)
	}
	if findings := scanIdentifierLeaks(ans.body, ans.header, logLines, identifierLeakScanConfig{
		CaseID: "keyed/old-path-conflict",
		Tokens: seed.SideTokens,
	}); len(findings) != 0 {
		t.Errorf("old-path-conflict: layered R4 scanner detected leak: %s", formatLeakFindingsSummary(findings))
	}
	if afterRow != beforeRow {
		t.Errorf("old-path-conflict: held W key row changed")
	}
	assertEffectSnapshotEqual(t, "keyed/old-path-conflict", beforeSnap, afterSnap)
}

func famKeyedRunRecoverySeeds(t *testing.T, h *identifierRefusalsHarness, upgraded *identifierRoleStack, seeds []famKeyedRecoverySeed) {
	for _, name := range famKeyedRecoveryNames {
		if !slices.ContainsFunc(seeds, func(s famKeyedRecoverySeed) bool { return s.Name == name }) {
			t.Errorf("recovery-bearing W seed %s did not run", name)
		}
	}
	for _, seed := range seeds {
		seed := seed
		t.Run(seed.Name, func(t *testing.T) {
			beforeRow := famKeyedKeyRowDigest(t, upgraded.Pool, seed.Login, seed.Key, true)
			if beforeRow != seed.RowDigest {
				t.Fatalf("recovery seed %s changed across upgrade", seed.Name)
			}
			beforeSnap := captureEffectSnapshot(t, context.Background(), upgraded.Pool, upgraded.Probes, seed.ExtraTables)
			headers := famKeyedReplayHeaders(t, upgraded, seed.Credential, seed.Method, seed.Path, seed.Headers, seed.Key)
			ans, logLines := famKeyedSendRaw(t, upgraded, seed.Method, seed.Path, headers, seed.Body, h.nextUserAgent("keyed-rec-"+seed.Name))
			afterSnap := captureEffectSnapshot(t, context.Background(), upgraded.Pool, upgraded.Probes, seed.ExtraTables)
			afterRow := famKeyedKeyRowDigest(t, upgraded.Pool, seed.Login, seed.Key, true)

			famKeyedAssertPreClaimRefusal(t, "keyed/recovery-bearing/"+seed.Name, seed.WantStatus, seed.WantCode, seed.WantField, seed.SideTokens, ans, logLines)
			if afterRow != beforeRow {
				t.Errorf("keyed/recovery-bearing/%s: held key or recovery point changed", seed.Name)
			}
			assertEffectSnapshotEqual(t, "keyed/recovery-bearing/"+seed.Name, beforeSnap, afterSnap)

			if seed.Name == "abandoned-status-change" {
				ctx := context.Background()
				var parentStatus, childStatus string
				var attempt int
				if err := upgraded.Pool.QueryRow(ctx, `SELECT status FROM issues WHERE key = $1`, seed.ParentKey).Scan(&parentStatus); err != nil {
					t.Fatalf("read parent status: %v", err)
				}
				if err := upgraded.Pool.QueryRow(ctx, `SELECT status FROM issues WHERE key = $1`, seed.ChildKey).Scan(&childStatus); err != nil {
					t.Fatalf("read child status: %v", err)
				}
				if err := upgraded.Pool.QueryRow(ctx, `SELECT attempt FROM request_keys WHERE login = $1 AND idempotency_key = $2`, seed.Login, seed.Key).Scan(&attempt); err != nil {
					t.Fatalf("read abandoned attempt: %v", err)
				}
				if attempt != 1 {
					t.Errorf("abandoned-status-change: attempt=%d, want 1 (no takeover)", attempt)
				}
				if parentStatus != "in_progress" {
					t.Errorf("abandoned-status-change: parent status=%q, want in_progress (step 1 stays applied)", parentStatus)
				}
				if childStatus != seed.ChildStatus {
					t.Errorf("abandoned-status-change: child status=%q, want %q (remaining step must not run)", childStatus, seed.ChildStatus)
				}
			}
		})
	}
}
