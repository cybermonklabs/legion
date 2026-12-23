//go:build e2e

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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

// The near-copy gate refuses an issue create whose title nearly repeats an open issue's in the same
// project, and builders' titles differ only by their sequence number, so the W seeds keep a project
// no other phase writes to.
const famKeyedSeedProject = "FKWS"

type famKeyedWarningSeed struct {
	EntryID     string
	Method      string
	Path        string
	Body        string
	Headers     http.Header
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
	Pattern     string
	Body        string
	Headers     http.Header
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

// famKeyedRefusedRunSeed is one lone-CR labels PATCH that W accepted under a going run and a key,
// whose run W then ended, so its repeats on W, B and H all meet withinGoingRun's refusal. Held
// repeats the stored key (answerRefusedRun); Empty names a key no request ever claimed, which the
// refusal itself answers. Both requests are byte-identical on every build, run header included,
// since the key's digest holds the run.
type famKeyedRefusedRunSeed struct {
	Path       string
	Body       string
	Held       http.Header
	Empty      http.Header
	HeldKey    string
	EmptyKey   string
	Login      string
	RowDigest  string
	StoredBody []byte
	WHeld      identifierObservedAnswer
	WEmpty     identifierObservedAnswer
	SideTokens []identifierSideTokenPair
}

var (
	famKeyedSeedsMu      sync.Mutex
	famKeyedEntrySeeds   = map[string]famKeyedWarningSeed{}
	famKeyedOldPath      *famKeyedOldPathSeed
	famKeyedRecoveryList []famKeyedRecoverySeed
	famKeyedRefusedRun   *famKeyedRefusedRunSeed

	famKeyedRecoveryNames = []string{"committed-broadcast", "committed-upload", "committed-status-change", "abandoned-status-change"}

	famKeyedRefusedRunTables = []string{"going_requests", "going_events", "going_request_posts"}
	famKeyedClientTables     = []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms"}
)

const famKeyedRefusedRunEntry = "r05-patch-api-v1-issues-key-labels"

func init() {
	// The control forms of the architecture-source and deploy entries read GitHub through the App
	// (registerIdentifierGitHubEntries).
	registerIdentifierWarningSeeder(identifierWarningSeedHook{Name: "famKeyed-warning-seeds", App: true, Seed: famKeyedSeedWarning})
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
	ans, _, logLines := famKeyedSendObserved(t, stack, method, path, headers, body, userAgent)
	return ans, logLines
}

// famKeyedSendObserved sends one raw request and answers it with its observation for the shared
// comparator (window, transfer encoding, build) and the stack's log lines it caused.
func famKeyedSendObserved(t *testing.T, stack *identifierRoleStack, method, path string, headers http.Header, body string, userAgent string) (httpAnswer, identifierObservedAnswer, []string) {
	t.Helper()
	h := famKeyedCloneHeaders(headers)
	if userAgent != "" {
		h.Set("User-Agent", userAgent)
	}
	beforeLogLen := len(stack.Process.Output.String())
	winStart := time.Now().UTC().Add(-identifierWindowMargin)
	ans, te := doHTTPRequestWithTE(t, stack.DirectHTTP, method, stack.Process.url(path), idRefCanonicalHost, h, body)
	winEnd := time.Now().UTC().Add(identifierWindowMargin)
	if userAgent != "" {
		identifierAwait(identifierAccessLineBound, func() bool {
			out := stack.Process.Output.String()
			return beforeLogLen <= len(out) && strings.Contains(out[beforeLogLen:], userAgent)
		})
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
	obs := identifierObservedAnswer{
		Method:           method,
		Status:           ans.status,
		Header:           ans.header,
		TransferEncoding: te,
		Body:             ans.body,
		Window:           identifierTimeWindow{Start: winStart, End: winEnd},
		BuildCommit:      stack.Health.Commit,
	}
	return ans, obs, parsed.AllLines
}

// famKeyedReplayHeaders signs a stored DPoP proof again for the same token, since a proof is
// single-use and dated: a repeat that carried the stored one would be refused before its key is read.
func famKeyedReplayHeaders(t *testing.T, stack *identifierRoleStack, method, path string, stored http.Header, key string) http.Header {
	t.Helper()
	h := famKeyedCloneHeaders(stored)
	if h.Get("DPoP") != "" {
		stack.resignProof(t, method, path, h)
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

func famKeyedKeyRowDigest(t *testing.T, pool *pgxpool.Pool, login, key string) string {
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
	if leasedAt != nil {
		put(leasedAt.UTC().Format(time.RFC3339Nano))
	} else {
		put("<nil>")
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

// famKeyedAssertHeadRefusal holds ans, H's answer within window to sent, which it refuses before its
// key claim, to want whole (identifierHeadRefusalDiffs), which names no key back and marks no
// replay, and its answer and log lines to holding no side token and no lone CR the request sent
// (identifierLeakScan).
func famKeyedAssertHeadRefusal(t *testing.T, label string, want identifierHeadRefusal, sent identifierBuiltRequest, sideTokens []identifierSideTokenPair, ans httpAnswer, window identifierTimeWindow, logLines []string) {
	t.Helper()
	assertIdentifierHeadRefusal(t, label, want, sent.Method, ans, window)
	identifierLeakScan(t, label, sent, ans, logLines, sideTokens)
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

// famKeyedEndKilledRegistration ends the registry row of killed, a W process the seed killed on the
// seeding database w serves, which therefore never deregistered, through W's own prune there: it
// ages the row's heartbeat past identifierWarningPruneAge and waits at most
// identifierWarningPruneInterval, one period of the prune's timer, for W's prune to delete it. Left
// alone, the row would be pruned only identifierWarningPruneAge later, at a moment of whichever W
// process's timer, inside whatever window a later seeder had open then.
func famKeyedEndKilledRegistration(t *testing.T, w *identifierRoleStack, killed *dispatchProcess) {
	t.Helper()
	instance := identifierStackProcessOf(killed.Output.String()).Instance
	if instance == "" {
		t.Fatal("the killed W process logged no registration of itself, so its registry row cannot be ended")
	}
	ctx := context.Background()
	aged, err := w.Pool.Exec(ctx, `UPDATE server_processes SET heartbeat_at = now() - make_interval(secs => $2) WHERE instance::text = $1`,
		instance, (identifierWarningPruneAge + time.Second).Seconds())
	if err != nil {
		t.Fatalf("age the heartbeat of killed W process %s past W's prune age: %v", instance, err)
	}
	if aged.RowsAffected() != 1 {
		t.Fatalf("aging the heartbeat of killed W process %s changed %d registry rows, want 1", instance, aged.RowsAffected())
	}
	left := -1
	if !identifierAwait(identifierWarningPruneInterval, func() bool {
		return w.Pool.QueryRow(ctx, `SELECT count(*) FROM server_processes WHERE instance::text = $1`, instance).Scan(&left) == nil && left == 0
	}) {
		t.Fatalf("W's prune did not delete the registry row of killed W process %s within %s of its heartbeat's aging (rows left %d)", instance, identifierWarningPruneInterval, left)
	}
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
		UserAgent:  stack.nextUserAgent("fam-keyed-seed-issue-" + project),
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
	famKeyedRefusedRun = nil
	famKeyedSeedsMu.Unlock()

	famKeyedCreateProject(t, w, famKeyedSeedProject)
	var seq int64 = 90000
	for _, entry := range inv.Entries {
		// famKeyedTestHookStacks seeds the test-hook entries, whose routes W answers only on its
		// hook stack.
		if entry.Class != "refuses" || !entry.Keyed || entry.warningBuildMode() != "reads" || entry.TestHook {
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
		t.Run("keyed/"+entry.ID+"/warning-key-finished/w-seed", func(t *testing.T) {
			seq++
			seed := famKeyedSeedEntry(t, w, entry, reg, form, warningCodes[entry.ID], seq)
			famKeyedSeedsMu.Lock()
			famKeyedEntrySeeds[entry.ID] = seed
			famKeyedSeedsMu.Unlock()
		})
	}

	t.Run("keyed/r03-put-api-v2-asks-id-followers-session-id-path-session-id/old-path-conflict/w-seed", func(t *testing.T) {
		famKeyedSeedOldPathConflict(t, w)
	})
	t.Run("keyed/"+famKeyedRefusedRunEntry+"/refused-run/w-seed", func(t *testing.T) {
		famKeyedSeedRefusedRun(t, w)
	})
	famKeyedSeedRecoveryKeys(t, w)
}

// famKeyedSeedEntry sends entry's control form to w under a fresh key and reads back what w kept
// under it: the finished key a later build's repeat of the same request meets.
func famKeyedSeedEntry(t *testing.T, w *identifierRoleStack, entry identifierInventoryEntry, reg registeredEntryBuilder, form, wantCode string, seq int64) famKeyedWarningSeed {
	t.Helper()
	env := &identifierCaseEnv{Stack: w, Project: famKeyedSeedProject, Form: form, Seq: seq}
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
		Key:         key,
		SideTokens:  req.SideTokens,
		ExtraTables: req.ExtraTables,
	}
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
		seed.RowDigest = famKeyedKeyRowDigest(t, w.Pool, seed.Login, key)
		if wantCode != "" {
			seed.StoredStatus, seed.StoredCode = ans.status, wantCode
			var stored *int
			if err := w.Pool.QueryRow(context.Background(), `SELECT status FROM request_keys WHERE login = $1 AND idempotency_key = $2`, seed.Login, key).Scan(&stored); err != nil || stored == nil || *stored != ans.status {
				seed.SeedErr = fmt.Sprintf("W did not store its %d %s refusal under the key for %s (err=%v)", ans.status, wantCode, entry.ID, err)
			}
		}
	}
	return seed
}

// famKeyedTestHookStacks serves the keyed test-hook entries. Their routes answer only where the
// agent stream is the in-memory relay a hook stack runs (DISPATCH_TEST_HOOKS); a NATS-backed W or
// H answers them 503 STREAM_UNAVAILABLE. W's hook stack seeds each entry's finished key on a
// database of its own and stops, and the head's hook stack then boots on that database, as the head
// boots on W's upgraded database for every other entry. The seeds are by entry ID; the stack
// is nil when no entry needs one.
func famKeyedTestHookStacks(t *testing.T, h *identifierRefusalsHarness, builders map[string]registeredEntryBuilder, warningCodes map[string]string, freshProject string) (*identifierRoleStack, map[string]famKeyedWarningSeed) {
	t.Helper()
	var entries []identifierInventoryEntry
	for _, entry := range h.Inventory.Entries {
		if entry.Class == "refuses" && entry.Keyed && entry.TestHook && entry.Control != nil {
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		return nil, nil
	}
	db := storetest.Empty(t)
	seeds := map[string]famKeyedWarningSeed{}
	w := startIdentifierRoleStackWith(t, h.Inputs.Warning.Role+"-keyed-hook", h.Inputs.Warning, h.Rig, identifierStackOptions{DatabaseURL: db, DisableNATS: true})
	defer w.stop(t)
	famKeyedCreateProject(t, w, famKeyedSeedProject)
	for _, entry := range entries {
		reg, ok := builders[entry.ID]
		form := famKeyedControlForm(entry)
		if !ok || entry.warningBuildMode() != "reads" || form == "" || !slices.Contains(reg.Forms, form) {
			continue
		}
		t.Run(entry.ID+"/warning-key-finished/w-seed", func(t *testing.T) {
			seeds[entry.ID] = famKeyedSeedEntry(t, w, entry, reg, form, warningCodes[entry.ID], h.caseCounter.Add(1))
		})
	}
	w.quiesce(t, "keyed test-hook W seeds")
	w.stop(t)
	head := startIdentifierRoleStackWith(t, h.Inputs.Head.Role+"-keyed-hook", h.Inputs.Head, h.Rig, identifierStackOptions{DatabaseURL: db, DisableNATS: true})
	famKeyedCreateProject(t, head, freshProject)
	return head, seeds
}

// famKeyedLegacySetupEntries are the keyed entries whose fresh-key request is built once, on the
// database famKeyedLegacySetupStack seeds, never on head. Each builder names the rows it seeds, or
// the rows its request writes, from the entry and form alone: a session group and its kept
// session, a created group's sessions, an external link's URL. Refusal-build sends the same
// entry's forms to head first, so a second build there would meet those rows (409
// SESSION_IN_GROUP or EXTERNAL_LINK_TAKEN). The remove[] entries' group also holds the lone-CR
// member the request names, a legacy row as the warning release stored it.
var famKeyedLegacySetupEntries = map[string]bool{
	"r07-patch-api-v1-issues-key-external-links-url":       true,
	"r07-patch-api-v2-issues-key-external-links-url-plain": true,
	"r11-post-api-v1-delivery-session-groups-name":         true,
	"r11-post-api-v2-session-groups-name":                  true,
	"r11-patch-api-v1-delivery-session-groups-id-name":     true,
	"r11-patch-api-v2-session-groups-id-name":              true,
	"r12-post-api-v1-delivery-session-groups-sessions":     true,
	"r12-post-api-v2-session-groups-sessions":              true,
	"r12-patch-api-v1-delivery-session-groups-id-add":      true,
	"r12-patch-api-v2-session-groups-id-add":               true,
	"r12-patch-api-v1-delivery-session-groups-id-remove":   true,
	"r12-patch-api-v2-session-groups-id-remove":            true,
}

// famKeyedLegacySetupStack builds each such entry's fresh-key request on the historical
// warning-build seeder (W itself in complete mode), which writes the rows the builder seeds as the
// warning release wrote them, on a database of its own. The seeder then stops and H boots on that
// database to serve the requests and their clean retries, as H boots on W's upgraded database for
// every other legacy fixture. The requests are by entry ID; the stack is nil when no entry needs
// one.
func famKeyedLegacySetupStack(t *testing.T, h *identifierRefusalsHarness, builders map[string]registeredEntryBuilder, freshProject string) (*identifierRoleStack, map[string]identifierBuiltRequest) {
	t.Helper()
	var entries []identifierInventoryEntry
	for _, entry := range h.Inventory.Entries {
		if famKeyedLegacySetupEntries[entry.ID] && entry.Class == "refuses" && entry.Keyed && entry.Control != nil {
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		return nil, nil
	}
	db := storetest.Empty(t)
	seeder := h.Inputs.HistoricalWarningSeed
	w := startIdentifierRoleStackWith(t, seeder.Role+"-keyed-legacy", seeder, h.Rig, identifierStackOptions{DatabaseURL: db})
	defer w.stop(t)
	famKeyedCreateProject(t, w, freshProject)
	requests := map[string]identifierBuiltRequest{}
	for _, entry := range entries {
		reg, ok := builders[entry.ID]
		form := famKeyedControlForm(entry)
		if !ok || form == "" || !slices.Contains(reg.Forms, form) {
			continue
		}
		t.Run(entry.ID+"/fresh-key/w-seed", func(t *testing.T) {
			env := &identifierCaseEnv{Stack: w, Project: freshProject, Form: form, Seq: h.caseCounter.Add(1)}
			requests[entry.ID] = reg.Builder(t, env, entry, form)
		})
	}
	w.quiesce(t, "keyed legacy-setup W seeds")
	w.stop(t)
	head := startIdentifierRoleStackWith(t, h.Inputs.Head.Role+"-keyed-legacy", h.Inputs.Head, h.Rig, identifierStackOptions{DatabaseURL: db})
	famKeyedCreateProject(t, head, freshProject)
	return head, requests
}

// famKeyedSettler waits out what a keyed case's setup left running before the case takes its
// "before" snapshot, each wait on its writer's own observed state, so that the snapshot pair
// brackets the refused request alone while every table stays in it.
type famKeyedSettler struct{}

func newFamKeyedSettler() *famKeyedSettler {
	return &famKeyedSettler{}
}

// settle readies target for a snapshot of tables: quiesce on each other stack serving target's
// database, whose settle waits for the decisions step's node backfill too
// (identifierNodeBackfillOwed), and on target; then the token-use stamp, last, since it holds for
// a minute only.
func (s *famKeyedSettler) settle(t *testing.T, label string, target *identifierRoleStack, authorization string, tables []string, others ...*identifierRoleStack) {
	t.Helper()
	for _, stack := range others {
		stack.quiesce(t, label)
	}
	target.openWindow(t, label)
	famKeyedSettleTokenUse(t, label, target, authorization, tables)
}

// identifierServerLiveWindow is the live window of each server process a stack starts: three of
// its heartbeats (processes.LiveWindow = 3 * boot.ProcessHeartbeat, startup_preflight.go:42-44 at
// W 6cece6d2, :44-46 at B d00d0711 and H), its heartbeat being identifierProcessHeartbeat under the quiet
// schedule (identifierQuietBackground). A test binary's processes.LiveWindow keeps its 15 s default,
// inside which a server heartbeating every 5 minutes is seldom listed.
const identifierServerLiveWindow = 3 * identifierProcessHeartbeat

// identifierLiveBuildsSQL counts the builds whose server processes heartbeated within the window
// $1 (in seconds), each commit one build and every empty commit together one, as each server's
// decisions step reads another build live through processes.Live's selectLive
// (processes.go:206-214) and anotherBuildLive (docs/decision_step.go:560-572 at H).
const identifierLiveBuildsSQL = `select count(distinct coalesce(commit, '')) from server_processes where heartbeat_at > now() - make_interval(secs => $1)`

// TestIdentifierLiveBuildsCountsTheServersOwnWindow holds identifierNodeBackfillOwed's count of the
// builds live (identifierLiveBuildsSQL) to the window each server reads another build live in
// (identifierServerLiveWindow): two builds whose processes last heartbeated four minutes ago, inside
// one heartbeat of the quiet schedule, count as two, as the servers' decisions steps count them; a
// process past three heartbeats counts as none, and every empty commit counts as one build.
func TestIdentifierLiveBuildsCountsTheServersOwnWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the settle's database: %v", err)
	}
	t.Cleanup(pool.Close)
	for _, c := range []struct {
		name  string
		rows  string
		count int
	}{
		{"two builds four minutes after their last beat", `('commit-h', now() - interval '4 minutes'), ('commit-b', now() - interval '4 minutes')`, 2},
		{"one of them past three beats", `('commit-h', now() - interval '4 minutes'), ('commit-b', now() - interval '16 minutes')`, 1},
		{"two unstamped processes", `('', now() - interval '1 minute'), (null, now() - interval '1 minute')`, 1},
	} {
		if _, err := pool.Exec(ctx, `drop table if exists server_processes; create table server_processes (commit text, heartbeat_at timestamptz); insert into server_processes values `+c.rows); err != nil {
			t.Fatalf("%s: seed the process registry: %v", c.name, err)
		}
		var builds int
		if err := pool.QueryRow(ctx, identifierLiveBuildsSQL, identifierServerLiveWindow.Seconds()).Scan(&builds); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if builds != c.count {
			t.Errorf("%s: counted %d builds, want %d", c.name, builds, c.count)
		}
	}
}

// famKeyedSettleTokenUse stamps the use of authorization's personal token before a snapshot of a
// table that holds the token. Authentication writes the token's last_used_at at most once a
// minute, before any route reads the request (api's personalTokenActor), so a token last used
// over a minute ago stamps its row inside the window of whatever request it next authenticates, as
// a W-seeded replay's token does on H. One authenticated read stamps it first, as a fresh case's
// own setup already does, and the wait reads the stamp from the row: within the last 45 seconds,
// so no stamp falls due during the case window.
func famKeyedSettleTokenUse(t *testing.T, label string, stack *identifierRoleStack, authorization string, tables []string) {
	t.Helper()
	if !slices.Contains(tables, "agent_tokens") && !slices.Contains(tables, "agent_read_tokens") {
		return
	}
	token, ok := strings.CutPrefix(authorization, "Bearer ")
	if !ok || !strings.HasPrefix(token, api.PersonalAgentTokenPrefix) {
		return
	}
	hash := sha256.Sum256([]byte(token))
	ctx := context.Background()
	readStatus := 0
	testwait.Until(t, label+": the caller's token use to be stamped on "+stack.Role, func() (string, bool) {
		var fresh, due bool
		err := stack.Pool.QueryRow(ctx, `
			SELECT coalesce(last_used_at > now() - interval '45 seconds', false),
			       coalesce(last_used_at < now() - interval '1 minute', true)
			FROM (SELECT last_used_at FROM agent_tokens WHERE token_hash = $1
			      UNION ALL
			      SELECT last_used_at FROM agent_read_tokens WHERE token_hash = $1) AS token
		`, hash[:]).Scan(&fresh, &due)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return "no row holds the token", true
		case err != nil:
			t.Fatalf("%s: read the token's last use on %s: %v", label, stack.Role, err)
		case fresh:
			return "stamped", true
		case due:
			ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodGet, stack.Process.url("/api/v1/me/agent-tokens"), idRefCanonicalHost,
				http.Header{"Authorization": {authorization}, "User-Agent": {stack.nextUserAgent("fam-keyed-token-use")}}, "")
			readStatus = ans.status
		}
		return fmt.Sprintf("fresh=%t due=%t last read status=%d", fresh, due, readStatus), false
	})
}

// famKeyedBuiltAuthorization is the Authorization header sendBuilt sends for req on stack.
func famKeyedBuiltAuthorization(stack *identifierRoleStack, req identifierBuiltRequest) string {
	if authorization := req.Headers.Get("Authorization"); authorization != "" {
		return authorization
	}
	switch req.Credential {
	case credPersonalPerson:
		return "Bearer " + stack.Creds.PersonalPersonToken
	case credPersonalRead:
		return "Bearer " + stack.Creds.PersonalReadToken
	case credPersonalSettings:
		return "Bearer " + stack.Creds.PersonalSettingsToken
	}
	return ""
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
		RowDigest:  famKeyedKeyRowDigest(t, w.Pool, login, key),
	}
	famKeyedSeedsMu.Unlock()
}

// famKeyedLiveRun records a command-bar run for the stack's personal-token caller and waits for
// the frame that ends it, which a process with no answerer stores at once, so no frame of the run
// lands inside a later effect snapshot.
func famKeyedLiveRun(t *testing.T, stack *identifierRoleStack) string {
	t.Helper()
	const path = "/api/v1/going/requests"
	header := stack.credentialHeaders(t, credPersonalPerson, http.MethodPost, path)
	header.Set("User-Agent", stack.nextUserAgent("fam-keyed-live-run"))
	ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodPost, stack.Process.url(path), idRefCanonicalHost, header,
		famKeyedJSON(t, map[string]any{"words": "Which keyed run is this?", "project": ""}))
	if ans.status != http.StatusCreated {
		t.Fatalf("%s record going run: status=%d code=%q", stack.Role, ans.status, ans.code())
	}
	var run struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &run); err != nil || run.ID == "" {
		t.Fatalf("%s decode going run: %v", stack.Role, err)
	}
	testwait.Until(t, stack.Role+" going run's ending frame", func() (int, bool) {
		var n int
		if err := stack.Pool.QueryRow(context.Background(),
			`SELECT count(*) FROM going_events WHERE request_id = $1::uuid AND name IN ('end', 'error')`, run.ID).Scan(&n); err != nil {
			t.Fatalf("%s read going run frames: %v", stack.Role, err)
		}
		return n, n > 0
	})
	return run.ID
}

func famKeyedSeedRefusedRun(t *testing.T, w *identifierRoleStack) {
	t.Helper()
	const (
		proj     = "FKRR"
		left     = "FKRRLEFTA"
		right    = "FKRRRIGHTB"
		heldKey  = "fam-keyed-refused-run-held"
		emptyKey = "fam-keyed-refused-run-empty"
		label    = "keyed/" + famKeyedRefusedRunEntry + "/refused-run/W"
	)
	ctx := context.Background()
	famKeyedCreateProject(t, w, proj)
	issueKey, _ := famKeyedCreateIssue(t, w, proj, "Refused run seed", "")
	path := "/api/v1/issues/" + issueKey
	body := famKeyedJSON(t, map[string]any{
		"labels": []string{left + "\r" + right},
		"actor":  map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	run := famKeyedLiveRun(t, w)
	base := w.credentialHeaders(t, credPersonalPerson, http.MethodPatch, path)
	base.Set(contracts.GoingRunHeader, run)
	held := famKeyedCloneHeaders(base)
	held.Set(contracts.IdempotencyKeyHeader, heldKey)
	empty := famKeyedCloneHeaders(base)
	empty.Set(contracts.IdempotencyKeyHeader, emptyKey)

	first, _ := famKeyedSendRaw(t, w, http.MethodPatch, path, held, body, "fam-keyed-refused-run-first")
	if first.status != http.StatusOK {
		t.Fatalf("%s: PATCH under a live run: status=%d code=%q", label, first.status, first.code())
	}
	if _, err := w.Pool.Exec(ctx, `UPDATE going_requests SET ends_at = now() - interval '1 second' WHERE id = $1::uuid`, run); err != nil {
		t.Fatalf("%s: end the going run: %v", label, err)
	}
	login := famKeyedKeyLogin(t, w.Pool, heldKey)
	var storedBody []byte
	if err := w.Pool.QueryRow(ctx, `SELECT response FROM request_keys WHERE login = $1 AND idempotency_key = $2`, login, heldKey).Scan(&storedBody); err != nil {
		t.Fatalf("%s: read the stored answer: %v", label, err)
	}
	rowDigest := famKeyedKeyRowDigest(t, w.Pool, login, heldKey)

	w.openWindow(t, label)
	before := captureEffectSnapshot(t, ctx, w.Pool, w.Probes, famKeyedRefusedRunTables)
	heldAns, heldObs, _ := famKeyedSendObserved(t, w, http.MethodPatch, path, held, body, "fam-keyed-refused-run-w-held")
	emptyAns, emptyObs, _ := famKeyedSendObserved(t, w, http.MethodPatch, path, empty, body, "fam-keyed-refused-run-w-empty")
	after := captureEffectSnapshot(t, ctx, w.Pool, w.Probes, famKeyedRefusedRunTables)

	famKeyedAssertRefusedRunHeld(t, label+"/held-key", heldKey, storedBody, heldAns)
	famKeyedAssertRefusedRunEmpty(t, label+"/key-holds-nothing", emptyAns)
	assertEffectSnapshotEqual(t, label, before, after)
	if famKeyedKeyRowDigest(t, w.Pool, login, heldKey) != rowDigest {
		t.Errorf("%s: W's refused-run repeat changed the held request_keys row", label)
	}
	if keys, steps, msgKeys := famKeyedKeyCount(t, w.Pool, emptyKey); keys != 0 || steps != 0 || msgKeys != 0 {
		t.Errorf("%s: W's refused run claimed the unheld key (request_keys=%d steps=%d message_send_request_keys=%d)", label, keys, steps, msgKeys)
	}

	famKeyedSeedsMu.Lock()
	famKeyedRefusedRun = &famKeyedRefusedRunSeed{
		Path:       path,
		Body:       body,
		Held:       held,
		Empty:      empty,
		HeldKey:    heldKey,
		EmptyKey:   emptyKey,
		Login:      login,
		RowDigest:  rowDigest,
		StoredBody: storedBody,
		WHeld:      heldObs,
		WEmpty:     emptyObs,
		SideTokens: []identifierSideTokenPair{{FieldID: "labels[]", Left: left, Right: right}},
	}
	famKeyedSeedsMu.Unlock()
}

// famKeyedAssertRefusedRunHeld holds a repeat whose run withinGoingRun refused to today's
// answerRefusedRun: the key's stored answer, replayed under the key, whatever lone CR the body holds.
func famKeyedAssertRefusedRunHeld(t *testing.T, label, key string, storedBody []byte, ans httpAnswer) {
	t.Helper()
	if ans.status != http.StatusOK {
		t.Errorf("%s: status=%d code=%q, want the stored 200 replayed", label, ans.status, ans.code())
	}
	if ans.header.Get(contracts.IdempotencyKeyHeader) != key {
		t.Errorf("%s: answer did not echo the held Idempotency-Key", label)
	}
	if rep := ans.header.Get(contracts.IdempotencyReplayedHeader); rep != "?1" {
		t.Errorf("%s: %s=%q, want ?1", label, contracts.IdempotencyReplayedHeader, rep)
	}
	if !bytes.Equal(ans.body, storedBody) {
		t.Errorf("%s: body sha256=%s, want the stored answer's sha256=%s", label, sha256HexString(string(ans.body)), sha256HexString(string(storedBody)))
	}
}

// famKeyedAssertRefusedRunEmpty holds a refused run whose key holds nothing to withinGoingRun's
// own refusal, which claims no key.
func famKeyedAssertRefusedRunEmpty(t *testing.T, label string, ans httpAnswer) {
	t.Helper()
	if ans.status != http.StatusNotFound || ans.code() != "GOING_REQUEST_NOT_FOUND" {
		t.Errorf("%s: status=%d code=%q, want 404 GOING_REQUEST_NOT_FOUND", label, ans.status, ans.code())
	}
	if echoed := ans.header.Get(contracts.IdempotencyKeyHeader); echoed != "" {
		t.Errorf("%s: refused run echoed %s", label, contracts.IdempotencyKeyHeader)
	}
	if rep := ans.header.Get(contracts.IdempotencyReplayedHeader); rep != "" {
		t.Errorf("%s: refused run set %s=%q", label, contracts.IdempotencyReplayedHeader, rep)
	}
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
		reg := doHTTPRequest(t, w.DirectHTTP, http.MethodPost, w.Listener.url("/v1/interests/subscribe"), "",
			http.Header{"Content-Type": {"application/json"}, "Authorization": {"Bearer " + idRefListenerAPIToken}}, regBody)
		if reg.status != http.StatusOK {
			t.Fatalf("W register live broadcast session: status=%d body=%s", reg.status, string(reg.body))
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
			Pattern:     "/api/v1/broadcasts",
			Body:        bcBody,
			Headers:     bcHeaders,
			Key:         bcKey,
			Login:       bcLogin,
			WantStatus:  http.StatusBadRequest,
			WantCode:    "BROADCAST_INPUT",
			WantField:   "session_ids",
			SideTokens:  []identifierSideTokenPair{{FieldID: "session_ids[]", Left: bcLeft, Right: bcRight}},
			ExtraTables: []string{"broadcasts", "messages", "message_deliveries", "delivery_intents"},
			RowDigest:   famKeyedKeyRowDigest(t, w.Pool, bcLogin, bcKey),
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
			Pattern:     "/api/v1/issues/{key}/artifacts",
			Body:        upBody,
			Headers:     upHeaders,
			Key:         upKey,
			Login:       upLogin,
			WantStatus:  http.StatusBadRequest,
			WantCode:    "INVALID_ARTIFACT",
			WantField:   "name",
			SideTokens:  []identifierSideTokenPair{{FieldID: "name", Left: upLeft, Right: upRight}},
			ExtraTables: []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms"},
			RowDigest:   famKeyedKeyRowDigest(t, w.Pool, upLogin, upKey),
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
			Pattern:     "/api/v1/issues/{key}/status-change",
			Body:        scBody,
			Headers:     scHeaders,
			Key:         scKey,
			Login:       scLogin,
			WantStatus:  http.StatusBadRequest,
			WantCode:    "ACTOR_KIND",
			WantField:   "actor.id",
			SideTokens:  []identifierSideTokenPair{{FieldID: "actor.id", Left: scLeft, Right: scRight}},
			ExtraTables: []string{"issues", "comments"},
			RowDigest:   famKeyedKeyRowDigest(t, w.Pool, scLogin, scKey),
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
		identifierServesDatabase(auxW.url(""), w.DatabaseURL)
		identifierRecordLaunch(w.DatabaseURL, auxW.Output)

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
		identifierRetainWStderr(t, w.Role+"-aux-abandoned-status-change", []*dispatchProcess{auxW})
		identifierRecordRoutesHit(t, w.Input.Role, w.Role+"-aux-abandoned-status-change", auxW.Output.String())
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
		famKeyedEndKilledRegistration(t, w, auxW)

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
			Pattern:     "/api/v1/issues/{key}/status-change",
			Body:        abBody,
			Headers:     abHeaders,
			Key:         abKey,
			Login:       abLogin,
			WantStatus:  http.StatusBadRequest,
			WantCode:    "ACTOR_KIND",
			WantField:   "actor.id",
			SideTokens:  []identifierSideTokenPair{{FieldID: "actor.id", Left: abLeft, Right: abRight}},
			ExtraTables: []string{"issues", "comments"},
			RowDigest:   famKeyedKeyRowDigest(t, w.Pool, abLogin, abKey),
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
	githubEntries := maps.Clone(idRefGitHubEntries)
	idRefRegistryMu.Unlock()

	upgraded := h.ensureUpgradedFromWarning(t)

	famKeyedSeedsMu.Lock()
	entrySeeds := make(map[string]famKeyedWarningSeed, len(famKeyedEntrySeeds))
	maps.Copy(entrySeeds, famKeyedEntrySeeds)
	oldPathSeed := famKeyedOldPath
	recoverySeeds := slices.Clone(famKeyedRecoveryList)
	refusedRunSeed := famKeyedRefusedRun
	famKeyedSeedsMu.Unlock()

	warningCodes := famKeyedWarningCodes(t)
	hookHead, hookSeeds := famKeyedTestHookStacks(t, h, builders, warningCodes, freshProject)
	defer hookHead.stop(t)
	legacyHead, legacyRequests := famKeyedLegacySetupStack(t, h, builders, freshProject)
	defer legacyHead.stop(t)
	settler := newFamKeyedSettler()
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
				target := head
				switch {
				case entry.TestHook:
					target = hookHead
				case famKeyedLegacySetupEntries[entry.ID]:
					target = legacyHead
				case githubEntries[entry.ID]:
					// The clean retry reads the repository through the GitHub App, which only an
					// entry stack serves; head serves none and answers it 409 SOURCE_ACCESS.
					target = h.startGitHubEntryStack(t, entry.ID, h.Inputs.Head, entry.TestHook)
					famKeyedCreateProject(t, target, freshProject)
				}
				seq := h.caseCounter.Add(1)
				var req identifierBuiltRequest
				if famKeyedLegacySetupEntries[entry.ID] {
					seeded, ok := legacyRequests[entry.ID]
					if !ok {
						t.Fatalf("keyed/%s/fresh-key: no request built on the warning-build seeder's database", entry.ID)
					}
					req = seeded
				} else {
					env := &identifierCaseEnv{Stack: target, Project: freshProject, Form: controlForm, Seq: seq}
					req = reg.Builder(t, env, entry, controlForm)
				}
				key := fmt.Sprintf("fam-fresh-%s-%d", entry.ID, seq)
				req.IdempotencyKey = key
				req.UserAgent = h.nextUserAgent("keyed-fresh-" + entry.ID)

				settler.settle(t, "keyed/"+entry.ID+"/fresh-key", target, famKeyedBuiltAuthorization(target, req), req.ExtraTables)

				before := captureEffectSnapshot(t, context.Background(), target.Pool, target.Probes, req.ExtraTables)
				ans, window, logLines := target.sendBuilt(t, req)
				after := captureEffectSnapshot(t, context.Background(), target.Pool, target.Probes, req.ExtraTables)

				famKeyedAssertHeadRefusal(t, "keyed/"+entry.ID+"/fresh-key",
					identifierExpectedHeadRefusalOn(t, target, req, entry.Method, entry.Pattern, entry.Branch, req.Path, entry.Status, entry.Code, entry.Field), req, req.SideTokens, ans, window, logLines)
				if keys, steps, msgKeys := famKeyedKeyCount(t, target.Pool, key); keys != 0 || steps != 0 || msgKeys != 0 {
					t.Errorf("keyed/%s/fresh-key: refused write left key rows (request_keys=%d steps=%d message_send_request_keys=%d)",
						entry.ID, keys, steps, msgKeys)
				}
				assertEffectSnapshotEqual(t, "keyed/"+entry.ID+"/fresh-key", before, after)

				cleanEnv := &identifierCaseEnv{Stack: target, Project: freshProject, Form: "ordinary", Seq: h.caseCounter.Add(1)}
				cleanReq := reg.Builder(t, cleanEnv, entry, "ordinary")
				cleanReq.IdempotencyKey = key
				cleanReq.UserAgent = h.nextUserAgent("keyed-fresh-clean-" + entry.ID)
				cleanAns, _, _ := target.sendBuilt(t, cleanReq)
				if cleanAns.status != entry.Ordinary.Status || (entry.Ordinary.Code != "" && cleanAns.code() != entry.Ordinary.Code) {
					t.Errorf("keyed/%s/fresh-key clean retry under same key: status=%d (code=%q), want %d %s",
						entry.ID, cleanAns.status, cleanAns.code(), entry.Ordinary.Status, entry.Ordinary.Code)
				}
				if echoed := cleanAns.header.Get(contracts.IdempotencyKeyHeader); echoed != key {
					t.Errorf("keyed/%s/fresh-key clean retry: %s=%q, want key echoed", entry.ID, contracts.IdempotencyKeyHeader, echoed)
				}
				if rep := cleanAns.header.Get(contracts.IdempotencyReplayedHeader); rep != "" {
					t.Errorf("keyed/%s/fresh-key clean retry: unexpectedly marked replayed (%q)", entry.ID, rep)
				}
			})

			// An entry W predates or ignores is seeded by a migration-compatible B, which only
			// complete mode runs.
			if entry.warningBuildMode() == "reads" || h.Inputs.Mode == idRefModeComplete {
				t.Run("warning-key-finished", func(t *testing.T) {
					if entry.warningBuildMode() == "reads" {
						held, seeds := upgraded, entrySeeds
						if entry.TestHook {
							held, seeds = hookHead, hookSeeds
						}
						seed, ok := seeds[entry.ID]
						if !ok {
							t.Fatalf("no W warning-key-finished seed for %s (missing builder or control form)", entry.ID)
						}
						if seed.SeedErr != "" {
							t.Fatalf("W seed failed: %s", seed.SeedErr)
						}
						beforeRow := famKeyedKeyRowDigest(t, held.Pool, seed.Login, seed.Key)
						if beforeRow != seed.RowDigest {
							t.Fatalf("W-seeded key row changed during migration")
						}
						settler.settle(t, "keyed/"+entry.ID+"/warning-key-finished", held, seed.Headers.Get("Authorization"), seed.ExtraTables)
						beforeSnap := captureEffectSnapshot(t, context.Background(), held.Pool, held.Probes, seed.ExtraTables)
						replayHeaders := famKeyedReplayHeaders(t, held, seed.Method, seed.Path, seed.Headers, seed.Key)
						ans, observed, logLines := famKeyedSendObserved(t, held, seed.Method, seed.Path, replayHeaders, seed.Body, h.nextUserAgent("keyed-wfin-"+entry.ID))
						afterSnap := captureEffectSnapshot(t, context.Background(), held.Pool, held.Probes, seed.ExtraTables)
						afterRow := famKeyedKeyRowDigest(t, held.Pool, seed.Login, seed.Key)

						sent := identifierBuiltRequest{Method: seed.Method, Path: seed.Path, Body: seed.Body, Headers: seed.Headers}
						famKeyedAssertHeadRefusal(t, "keyed/"+entry.ID+"/warning-key-finished",
							identifierExpectedHeadRefusalOn(t, held, sent, entry.Method, entry.Pattern, entry.Branch, seed.Path, entry.Status, entry.Code, entry.Field),
							sent, seed.SideTokens, ans, observed.Window, logLines)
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
					settler.settle(t, "keyed/"+entry.ID+"/warning-key-finished", head, fullHeaders.Get("Authorization"), req.ExtraTables, baseOnH)
					beforeRow := famKeyedKeyRowDigest(t, head.Pool, login, key)
					beforeSnap := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, req.ExtraTables)
					replayHeaders := famKeyedReplayHeaders(t, head, req.Method, req.Path, fullHeaders, key)
					ans, observed, logLines := famKeyedSendObserved(t, head, req.Method, req.Path, replayHeaders, req.Body, h.nextUserAgent("keyed-bfin-"+entry.ID))
					afterSnap := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, req.ExtraTables)
					afterRow := famKeyedKeyRowDigest(t, head.Pool, login, key)

					famKeyedAssertHeadRefusal(t, "keyed/"+entry.ID+"/warning-key-finished",
						identifierExpectedHeadRefusalOn(t, head, identifierBuiltRequest{Method: req.Method, Path: req.Path, Headers: replayHeaders}, entry.Method, entry.Pattern, entry.Branch, req.Path, entry.Status, entry.Code, entry.Field),
						req, req.SideTokens, ans, observed.Window, logLines)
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

	t.Run("client/lost-answer-and-inflight", func(t *testing.T) {
		famKeyedRunClient(t, h, head, settler)
	})
	if h.Inputs.Mode == idRefModeComplete {
		famKeyedRunInFlight(t, h, head)
	}
	t.Run("r03-put-api-v2-asks-id-followers-session-id-path-session-id/old-path-conflict", func(t *testing.T) {
		famKeyedRunOldPathConflict(t, h, upgraded, oldPathSeed)
	})
	t.Run("recovery-bearing", func(t *testing.T) {
		famKeyedRunRecoverySeeds(t, h, upgraded, recoverySeeds)
	})
	t.Run(famKeyedRefusedRunEntry+"/refused-run", func(t *testing.T) {
		famKeyedRunRefusedRun(t, h, upgraded, refusedRunSeed)
	})
	if h.Inputs.Mode == idRefModeComplete {
		t.Run(famKeyedSDKEntry+"/refused-run-sdk", func(t *testing.T) {
			famKeyedRunSDKRefusedRun(t, h, head)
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

			inFlight := identifierTimeWindow{Start: time.Now().UTC()}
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
			inFlight.End = time.Now().UTC()
			beforeRow := famKeyedKeyRowObserved(t, head.Pool, "B in flight", login, key, inFlight)

			repeatHeaders := famKeyedCloneHeaders(firstHeaders)
			repeatAns, _ := famKeyedSendRaw(t, head, http.MethodPatch, path, repeatHeaders, body, h.nextUserAgent("inflight-h-"+tc.name))
			inFlight.End = time.Now().UTC()
			afterRow := famKeyedKeyRowObserved(t, head.Pool, h.Inputs.Head.Role+" repeat", login, key, inFlight)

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
			if res := compareR4BToH(beforeRow, afterRow, famKeyedInFlightRowConfig(login, key)); !res.Equal {
				t.Errorf("%s repeat on H modified held in-flight key row:\n  %s", tc.name, strings.Join(res.Differences, "\n  "))
			}
		})
	}
}

// famKeyedKeyRowObserved is login's key's request_keys row and its request_key_steps rows, whole,
// as role's observation over win.
func famKeyedKeyRowObserved(t *testing.T, pool *pgxpool.Pool, role, login, key string, win identifierTimeWindow) r4Observation {
	t.Helper()
	obs := r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{}, Tables: map[string][]r4TableRow{},
		Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{}, Window: win}
	read := func(table, rowKey, query string) {
		rows, err := pool.Query(context.Background(), query, login, key)
		if err != nil {
			t.Fatalf("read %s of the held key: %v", table, err)
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				t.Fatalf("scan %s of the held key: %v", table, err)
			}
			decoded, err := decodeStrictJSON([]byte(raw))
			if err != nil {
				t.Fatalf("decode %s of the held key: %v", table, err)
			}
			columns, _ := decoded.(map[string]any)
			obs.Tables[table] = append(obs.Tables[table], r4TableRow{Key: fmt.Sprintf("%s=%v", rowKey, columns[rowKey]), Columns: columns})
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read %s of the held key: %v", table, err)
		}
	}
	read("request_keys", "idempotency_key", `SELECT row_to_json(k)::text FROM request_keys k WHERE login = $1 AND idempotency_key = $2`)
	read("request_key_steps", "id", `SELECT row_to_json(s)::text FROM request_key_steps s WHERE login = $1 AND idempotency_key = $2 ORDER BY id`)
	if len(obs.Tables["request_keys"]) != 1 {
		t.Fatalf("%s read %d request_keys rows of the held key, want 1", role, len(obs.Tables["request_keys"]))
	}
	return obs
}

// famKeyedInFlightRowConfig compares the held key's rows from before H's repeat with those after
// it: every column exactly but the lease's leased_at, which B's in-flight request takes and may
// renew while it waits, so its value in each image binds inside the in-flight window, from before
// B's request was sent to the read.
func famKeyedInFlightRowConfig(login, key string) r4ComparisonConfig {
	return r4ComparisonConfig{TableTimestamps: map[string]identifierTimestampBinding{
		"table:request_keys[idempotency_key=" + key + "].leased_at": {SourceColumn: "request_keys.leased_at of " + login + "'s in-flight key"},
	}}
}

// TestKeyedInFlightRowComparesTheHeldRowWhole holds the in-flight case's comparison of the held key
// (famKeyedInFlightRowConfig) to every column of its rows: a lease renewed inside the in-flight
// window compares equal, and a lease outside it, a stored status and a step row the repeat added
// each differ.
func TestKeyedInFlightRowComparesTheHeldRowWhole(t *testing.T) {
	start := time.Date(2026, 12, 21, 7, 0, 0, 0, time.UTC)
	win := identifierTimeWindow{Start: start, End: start.Add(10 * time.Second)}
	const login, key = "agent", "fam-inflight-v1-issue-labels-patch-1"
	observe := func(role string, leased time.Time, status any, steps int) r4Observation {
		obs := r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{}, Tables: map[string][]r4TableRow{},
			Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{}, Window: win}
		obs.Tables["request_keys"] = []r4TableRow{{Key: "idempotency_key=" + key, Columns: map[string]any{
			"login": login, "idempotency_key": key, "attempt": json.Number("1"), "status": status,
			"leased_at": leased.Format(time.RFC3339Nano), "created_at": start.Add(time.Second).Format(time.RFC3339Nano),
		}}}
		for id := 1; id <= steps; id++ {
			obs.Tables["request_key_steps"] = append(obs.Tables["request_key_steps"], r4TableRow{Key: fmt.Sprintf("id=%d", id),
				Columns: map[string]any{"id": json.Number(strconv.Itoa(id)), "entry": map[string]any{"kind": "claimed"}}})
		}
		return obs
	}
	compare := func(after r4Observation) identifierComparisonResult {
		return compareR4BToH(observe("B in flight", start.Add(2*time.Second), nil, 1), after, r4Control(famKeyedInFlightRowConfig(login, key)))
	}
	if res := compare(observe("H repeat", start.Add(4*time.Second), nil, 1)); !res.Equal {
		t.Fatalf("a lease renewed inside the in-flight window compared unequal: %v", res.Differences)
	}
	for name, c := range map[string]struct {
		after r4Observation
		at    string
	}{
		"a-lease-outside-the-window": {observe("H repeat", start.Add(20*time.Second), nil, 1), "leased_at"},
		"a-stored-status":            {observe("H repeat", start.Add(4*time.Second), json.Number("409"), 1), "status"},
		"a-step-the-repeat-added":    {observe("H repeat", start.Add(4*time.Second), nil, 2), "request_key_steps"},
	} {
		if res := compare(c.after); res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, c.at) }) {
			t.Errorf("%s: no difference at %s: %v", name, c.at, res.Differences)
		}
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
	beforeRow := famKeyedKeyRowDigest(t, upgraded.Pool, seed.Login, seed.Key)
	if beforeRow != seed.RowDigest {
		t.Fatalf("W-seeded old-path key row changed across upgrade")
	}
	upgraded.openWindow(t, "old-path-conflict")
	beforeSnap := captureEffectSnapshot(t, context.Background(), upgraded.Pool, upgraded.Probes, []string{"ask_followers"})

	cleanPath := "/api/v2/asks/" + seed.AskID + "/followers/fam-keyed-clean-follower"
	headers := famKeyedReplayHeaders(t, upgraded, http.MethodPut, cleanPath, seed.Headers, seed.Key)
	ans, logLines := famKeyedSendRaw(t, upgraded, http.MethodPut, cleanPath, headers, `{}`, h.nextUserAgent("keyed-oldpath"))

	afterSnap := captureEffectSnapshot(t, context.Background(), upgraded.Pool, upgraded.Probes, []string{"ask_followers"})
	afterRow := famKeyedKeyRowDigest(t, upgraded.Pool, seed.Login, seed.Key)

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
			beforeRow := famKeyedKeyRowDigest(t, upgraded.Pool, seed.Login, seed.Key)
			if beforeRow != seed.RowDigest {
				t.Fatalf("recovery seed %s changed across upgrade", seed.Name)
			}
			upgraded.openWindow(t, "keyed/recovery-bearing/"+seed.Name)
			beforeSnap := captureEffectSnapshot(t, context.Background(), upgraded.Pool, upgraded.Probes, seed.ExtraTables)
			headers := famKeyedReplayHeaders(t, upgraded, seed.Method, seed.Path, seed.Headers, seed.Key)
			ans, observed, logLines := famKeyedSendObserved(t, upgraded, seed.Method, seed.Path, headers, seed.Body, h.nextUserAgent("keyed-rec-"+seed.Name))
			afterSnap := captureEffectSnapshot(t, context.Background(), upgraded.Pool, upgraded.Probes, seed.ExtraTables)
			afterRow := famKeyedKeyRowDigest(t, upgraded.Pool, seed.Login, seed.Key)

			sent := identifierBuiltRequest{Method: seed.Method, Path: seed.Path, Body: seed.Body, Headers: seed.Headers}
			famKeyedAssertHeadRefusal(t, "keyed/recovery-bearing/"+seed.Name,
				identifierExpectedHeadRefusalOn(t, upgraded, sent, seed.Method, seed.Pattern, "", seed.Path, seed.WantStatus, seed.WantCode, seed.WantField),
				sent, seed.SideTokens, ans, observed.Window, logLines)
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

// famKeyedComparisonSummary names each comparator difference by its location and a digest of
// its text, since the text can quote a compared value.
func famKeyedComparisonSummary(res identifierComparisonResult) string {
	parts := make([]string, 0, len(res.Differences))
	for _, d := range res.Differences {
		location, _, _ := strings.Cut(d, " ")
		parts = append(parts, fmt.Sprintf("%s (sha256=%s)", location, sha256HexString(d)))
	}
	return strings.Join(parts, "; ")
}

func famKeyedRunRefusedRun(t *testing.T, h *identifierRefusalsHarness, upgraded *identifierRoleStack, seed *famKeyedRefusedRunSeed) {
	if seed == nil {
		t.Fatal("refused-run W seed did not run")
	}
	if famKeyedKeyRowDigest(t, upgraded.Pool, seed.Login, seed.HeldKey) != seed.RowDigest {
		t.Fatalf("W-seeded refused-run request_keys row changed across upgrade")
	}
	var base *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseOn(t, upgraded.DatabaseURL)
	}
	for _, v := range []struct {
		name    string
		headers http.Header
		w       identifierObservedAnswer
	}{
		{"held-key", seed.Held, seed.WHeld},
		{"key-holds-nothing", seed.Empty, seed.WEmpty},
	} {
		t.Run(v.name, func(t *testing.T) {
			label := "keyed/" + famKeyedRefusedRunEntry + "/refused-run/" + v.name
			observe := func(stack *identifierRoleStack) (httpAnswer, identifierObservedAnswer, []string) {
				t.Helper()
				ctx := context.Background()
				stack.openWindow(t, label+"/"+stack.Role)
				before := captureEffectSnapshot(t, ctx, stack.Pool, stack.Probes, famKeyedRefusedRunTables)
				ans, obs, logLines := famKeyedSendObserved(t, stack, http.MethodPatch, seed.Path, v.headers, seed.Body, h.nextUserAgent("keyed-refused-run-"+v.name))
				after := captureEffectSnapshot(t, ctx, stack.Pool, stack.Probes, famKeyedRefusedRunTables)
				assertEffectSnapshotEqual(t, label+"/"+stack.Role, before, after)
				return ans, obs, logLines
			}
			var bAns httpAnswer
			var bObs identifierObservedAnswer
			if base != nil {
				bAns, bObs, _ = observe(base)
			}
			hAns, hObs, hLogs := observe(upgraded)
			headLabel := label + "/" + upgraded.Input.Role

			scanBody, scanHeader := hAns.body, hAns.header
			if v.name == "held-key" {
				if base != nil {
					famKeyedAssertRefusedRunHeld(t, label+"/B", seed.HeldKey, seed.StoredBody, bAns)
				}
				famKeyedAssertRefusedRunHeld(t, headLabel, seed.HeldKey, seed.StoredBody, hAns)
				// The replay is W's stored success, which holds the label W accepted: no refusal
				// output to scan, only the head's log lines.
				scanBody, scanHeader = nil, nil
			} else {
				if base != nil {
					famKeyedAssertRefusedRunEmpty(t, label+"/B", bAns)
				}
				famKeyedAssertRefusedRunEmpty(t, headLabel, hAns)
				if keys, steps, msgKeys := famKeyedKeyCount(t, upgraded.Pool, seed.EmptyKey); keys != 0 || steps != 0 || msgKeys != 0 {
					t.Errorf("%s: refused run claimed the unheld key (request_keys=%d steps=%d message_send_request_keys=%d)", label, keys, steps, msgKeys)
				}
			}
			if findings := scanIdentifierLeaks(scanBody, scanHeader, hLogs, identifierLeakScanConfig{CaseID: label, Tokens: seed.SideTokens}); len(findings) != 0 {
				t.Errorf("%s: layered R4 scanner detected leak: %s", label, formatLeakFindingsSummary(findings))
			}
			if res := famKeyedRefusedRunWToH(t, v.w, hObs, upgraded.gateTokenExpiry(t, v.headers.Get("Authorization"))); !res.Equal {
				t.Errorf("%s: W-to-%s comparison found %d differences: %s", label, upgraded.Input.Role, len(res.Differences), famKeyedComparisonSummary(res))
			}
			if base != nil {
				if res := compareIdentifierAnswers(bObs, hObs, identifierComparisonConfig{Mode: compareBToH}); !res.Equal {
					t.Errorf("%s: B-to-H comparison found %d differences: %s", label, len(res.Differences), famKeyedComparisonSummary(res))
				}
			}
			if famKeyedKeyRowDigest(t, upgraded.Pool, seed.Login, seed.HeldKey) != seed.RowDigest {
				t.Errorf("%s: a refused-run repeat changed the held request_keys row", label)
			}
		})
	}
}

// famKeyedRefusedRunWToH compares w, W's answer to a refused run's request, with h, H's answer to
// it on the database W seeded. Where the request presents a personal token H resolves, expires is
// its expiry (identifierGateTokenExpiry), which H's limited-token gate names on the answer before
// the keyed layer copies W's kept headers over it, and W's kept headers hold no such header: WB-54
// holds H's Dispatch-Token-Expires to exactly that value and W's to none. Where expires is empty,
// the header on either side stays a difference.
func famKeyedRefusedRunWToH(t testing.TB, w, h identifierObservedAnswer, expires string) identifierComparisonResult {
	t.Helper()
	cfg := identifierComparisonConfig{Mode: compareWToH}
	if expires != "" {
		at, err := time.Parse(time.RFC3339Nano, expires)
		if err != nil {
			t.Fatalf("the gate's token expiry %q is no RFC 3339 time: %v", expires, err)
		}
		cfg.CompatRules = []identifierCompatibilityRule{wtobWB54Rule(at, expires)}
	}
	return compareIdentifierAnswers(w, h, cfg)
}

// TestFamKeyedRefusedRunWToHHoldsTheGatesTokenExpiry holds the refused run's W-to-H comparison
// (famKeyedRefusedRunWToH) to WB-54 on H's Dispatch-Token-Expires: H's answer passes naming the
// expiry of the token the request presents where W's names none, and each other answer fails by
// name: H's header absent, another value or two lines, the header on W, and the header on H where
// the request presents no personal token.
func TestFamKeyedRefusedRunWToHHoldsTheGatesTokenExpiry(t *testing.T) {
	t.Parallel()
	const (
		expires = "2027-03-23T08:02:36.364765Z"
		path    = "header:" + identifierTokenExpiresHeader
	)
	answer := func(expiries ...string) identifierObservedAnswer {
		h := http.Header{"Content-Type": {"application/json"}}
		for _, value := range expiries {
			h.Add(identifierTokenExpiresHeader, value)
		}
		return identifierObservedAnswer{Method: http.MethodPatch, Status: http.StatusOK, Header: h, Body: []byte("{}\n")}
	}
	res := famKeyedRefusedRunWToH(t, answer(), answer(expires), expires)
	if !res.Equal || !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool { return b.Path == path && b.Source == "WB-54" }) {
		t.Fatalf("H naming the presented token's expiry must bind under WB-54: %v %v", res.Differences, res.Bindings)
	}
	for _, c := range []struct {
		name, names string
		w, h        identifierObservedAnswer
		expires     string
	}{
		{"the-expiry-absent-on-h", "compat rule WB-54", answer(), answer(), expires},
		{"another-value-on-h", "compat rule WB-54", answer(), answer("2027-03-23T07:01:18.955291Z"), expires},
		{"two-lines-on-h", "compat rule WB-54", answer(), answer(expires, expires), expires},
		{"the-header-on-w", "compat rule WB-54", answer(expires), answer(expires), expires},
		{"the-header-where-no-personal-token-is-presented", path + " presence mismatch", answer(), answer(expires), ""},
	} {
		res := famKeyedRefusedRunWToH(t, c.w, c.h, c.expires)
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, c.names) }) {
			t.Errorf("%s must fail naming %q: %v", c.name, c.names, res.Differences)
			continue
		}
		t.Logf("must-fail control %s: %v", c.name, res.Differences)
	}
}

// famKeyedRunClient is the actual dispatch CLI's equivalent of r4/outputs/keyed-lost-answer-and-
// inflight: a fresh refusal whose key a clean request then takes, an answer W committed and the
// transport lost retried on H, and B's in-flight first attempt met on H and completed on B.
func famKeyedRunClient(t *testing.T, h *identifierRefusalsHarness, head *identifierRoleStack, settler *famKeyedSettler) {
	cliPath := h.Inputs.Head.DispatchCLI
	const proj = "FKCL"
	famKeyedCreateProject(t, head, proj)
	t.Run("fresh-refusal-then-clean-key", func(t *testing.T) {
		famKeyedClientFresh(t, h, head, cliPath, proj, settler)
	})
	t.Run("lost-warning-commit", func(t *testing.T) {
		famKeyedClientLostWarningCommit(t, h, cliPath)
	})
	if h.Inputs.Mode != idRefModeComplete {
		return
	}
	t.Run("inflight-completion-on-base", func(t *testing.T) {
		famKeyedClientInFlight(t, h, head, cliPath, proj)
	})
}

func famKeyedClientFresh(t *testing.T, h *identifierRefusalsHarness, head *identifierRoleStack, cliPath, proj string, settler *famKeyedSettler) {
	const (
		label = "keyed/client/lost-answer-and-inflight/fresh-refusal-then-clean-key"
		left  = "FKCLFRESHA"
		right = "FKCLFRESHB"
	)
	ctx := context.Background()
	issueKey, _ := famKeyedCreateIssue(t, head, proj, "Client fresh refusal", "")
	uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
	upload := newFamClientHandoff()
	proxy := famClientStartProxy(t, head, uploadPath, []famClientStep{{Target: head, BeforeForward: upload.hook}})
	settler.settle(t, label, head, "", famKeyedClientTables)
	beforeLog := len(head.Process.Output.String())
	cliDone := famClientStartCLI(t, 90*time.Second, cliPath, proxy.server.URL, head.Creds.PersonalPersonToken,
		"artifact", "--issue", issueKey, "--name", left+"\r"+right+".md", "--content", "Fresh refusal.\n", "--force")
	// The command first sends its own keyed POST /api/v1/markdown/round-trip, whose request_keys
	// row is stored before its answer, and only then the upload: the snapshot taken while the
	// upload waits at the proxy brackets the refused upload alone.
	testwait.Until(t, label+": the CLI's upload to reach the proxy", func() (bool, bool) {
		select {
		case <-upload.reached:
			return true, true
		case early := <-cliDone:
			t.Fatalf("%s: the CLI ended (exit=%d err=%v) before its upload reached the proxy", label, early.ExitCode, early.Err)
		default:
		}
		return false, false
	})
	before := captureEffectSnapshot(t, ctx, head.Pool, head.Probes, famKeyedClientTables)
	close(upload.resume)
	res := testwait.Receive(t, label+": the CLI to end", cliDone)
	if res.Err != nil {
		t.Fatalf("%s: run dispatch CLI: %v", label, res.Err)
	}
	after := captureEffectSnapshot(t, ctx, head.Pool, head.Probes, famKeyedClientTables)
	out, err := famClientOutcome(t, label, res)

	attempts := proxy.recordedAttempts()
	if len(attempts) != 1 || !attempts[0].HasKey {
		t.Fatalf("%s: got %d keyed attempts, want 1", label, len(attempts))
	}
	first := attempts[0]
	if first.TargetRole != head.Role || first.Status != http.StatusBadRequest || first.Code != "INVALID_ARTIFACT" || first.KeyEchoed || first.Replayed != "" {
		t.Errorf("%s: attempt role=%s status=%d code=%q keyEchoed=%t replayed=%q, want %s 400 INVALID_ARTIFACT with no key echo",
			label, first.TargetRole, first.Status, first.Code, first.KeyEchoed, first.Replayed, head.Role)
	}
	if err != nil || res.ExitCode == 0 || out.Unsettled || out.ErrorClass != "DispatchServiceError" || out.Code != "INVALID_ARTIFACT" {
		t.Errorf("%s: CLI exit=%d class=%s code=%q err=%v, want the field refusal INVALID_ARTIFACT, settled", label, res.ExitCode, out.ErrorClass, out.Code, err)
	}
	if keys, steps, msgKeys := famKeyedKeyCount(t, head.Pool, first.key); keys != 0 || steps != 0 || msgKeys != 0 {
		t.Errorf("%s: refused write left key rows (request_keys=%d steps=%d message_send_request_keys=%d)", label, keys, steps, msgKeys)
	}
	assertEffectSnapshotEqual(t, label, before, after)
	famClientCheckNoLeak(t, label, head, beforeLog, first, res, []identifierSideTokenPair{{FieldID: "name", Left: left, Right: right}})

	cleanHeaders := head.credentialHeaders(t, credPersonalPerson, http.MethodPost, uploadPath)
	cleanHeaders.Set(contracts.IdempotencyKeyHeader, first.key)
	cleanBody := famKeyedJSON(t, map[string]any{
		"name":    "fkcl-fresh-clean.md",
		"content": "Clean upload under the CLI's refused key.\n",
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	clean, _ := famKeyedSendRaw(t, head, http.MethodPost, uploadPath, cleanHeaders, cleanBody, h.nextUserAgent("keyed-client-fresh-clean"))
	if clean.status != http.StatusCreated {
		t.Errorf("%s: clean upload under the CLI's key: status=%d code=%q, want 201 (not 422 KEY_REUSED)", label, clean.status, clean.code())
	}
	if clean.header.Get(contracts.IdempotencyKeyHeader) != first.key {
		t.Errorf("%s: clean upload did not echo the CLI's key", label)
	}
	if rep := clean.header.Get(contracts.IdempotencyReplayedHeader); rep != "" {
		t.Errorf("%s: clean upload marked replayed (%q)", label, rep)
	}
}

func famKeyedClientLostWarningCommit(t *testing.T, h *identifierRefusalsHarness, cliPath string) {
	const (
		label = "keyed/client/lost-answer-and-inflight/lost-warning-commit"
		proj  = "FKCW"
		left  = "FKCWLEFTA"
		right = "FKCWRIGHTB"
	)
	ctx := context.Background()
	tokens := []identifierSideTokenPair{{FieldID: "name", Left: left, Right: right}}
	// W can serve only a database at its own schema, so W commits the first attempt on a database
	// of its own and H migrates that database before the retry reaches it.
	db := storetest.Empty(t)
	w := startIdentifierRoleStack(t, "W-keyed-client", h.Inputs.Warning, h.Rig, db)
	defer w.stop(t)
	famKeyedCreateProject(t, w, proj)
	issueKey, _ := famKeyedCreateIssue(t, w, proj, "Client lost warning commit", "")
	uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"

	toHead := newFamClientGate()
	proxy := famClientStartProxy(t, w, uploadPath, []famClientStep{
		{Target: w, Drop: true},
		{Gate: toHead},
	})
	// The retries wait at the gate while H boots; the CLI cuts a silent attempt and asks again
	// under the same key, so its own bound, not this one, decides how long it keeps asking.
	cliDone := famClientStartCLI(t, 12*time.Minute, cliPath, proxy.server.URL, w.Creds.PersonalPersonToken,
		"artifact", "--issue", issueKey, "--name", left+"\r"+right+".md", "--content", "Committed on the warning build.\n", "--force")

	first := proxy.settledAttempt(t, 0)
	if !first.HasKey || !first.Forwarded || first.TargetRole != w.Role || first.Status != http.StatusCreated || !first.KeyEchoed || !first.Dropped {
		t.Fatalf("%s: W attempt hasKey=%t forwarded=%t role=%s status=%d keyEchoed=%t dropped=%t, want W's committed 201 with key echo, dropped",
			label, first.HasKey, first.Forwarded, first.TargetRole, first.Status, first.KeyEchoed, first.Dropped)
	}
	login := famKeyedKeyLogin(t, w.Pool, first.key)
	wRow := famKeyedKeyRowDigest(t, w.Pool, login, first.key)
	wVersions, wWrite := famKeyedArtifactWriteDigest(t, w.Pool, issueKey)
	if wVersions != 1 {
		t.Fatalf("%s: W's upload stored %d artifact versions, want 1", label, wVersions)
	}
	w.quiesce(t, label+"/W")
	w.stop(t)

	hUp := startIdentifierRoleStack(t, h.Inputs.Head.Role+"-keyed-client", h.Inputs.Head, h.Rig, db)
	defer hUp.stop(t)
	proxy.setDefaultTarget(hUp)
	if famKeyedKeyRowDigest(t, hUp.Pool, login, first.key) != wRow {
		t.Fatalf("%s: W's committed request_keys row changed across the upgrade", label)
	}
	if versions, write := famKeyedArtifactWriteDigest(t, hUp.Pool, issueKey); versions != wVersions || write != wWrite {
		t.Fatalf("%s: W's committed upload changed across the upgrade (versions=%d)", label, versions)
	}
	hUp.openWindow(t, label+"/H-before")
	beforeLog := len(hUp.Process.Output.String())
	before := captureEffectSnapshot(t, ctx, hUp.Pool, hUp.Probes, famKeyedClientTables)
	toHead.open(hUp)

	res := testwait.Receive(t, label+": the CLI to end after its retry on H", cliDone)
	if res.Err != nil {
		t.Fatalf("%s: run dispatch CLI: %v", label, res.Err)
	}
	hUp.quiesce(t, label+"/H-after")
	after := captureEffectSnapshot(t, ctx, hUp.Pool, hUp.Probes, famKeyedClientTables)
	out, err := famClientOutcome(t, label, res)

	attempts := proxy.recordedAttempts()
	var onHead []famClientAttemptRecord
	for i, a := range attempts {
		if a.KeySHA256 != first.KeySHA256 || a.BodySHA256 != first.BodySHA256 {
			t.Errorf("%s: attempt %d did not repeat the first attempt's key and body", label, i+1)
		}
		if i > 0 && a.Forwarded {
			onHead = append(onHead, a)
		}
	}
	if len(onHead) == 0 {
		t.Fatalf("%s: no retry reached H (%d attempts, none forwarded past the gate), so the CLI's outcome proves nothing of H", label, len(attempts))
	}
	for _, a := range onHead {
		if a.TargetRole != hUp.Role || a.Status != http.StatusBadRequest || a.Code != "INVALID_ARTIFACT" || a.KeyEchoed || a.Replayed != "" {
			t.Errorf("%s: retry role=%s status=%d code=%q keyEchoed=%t replayed=%q, want %s 400 INVALID_ARTIFACT with no key echo",
				label, a.TargetRole, a.Status, a.Code, a.KeyEchoed, a.Replayed, hUp.Role)
		}
	}
	if err != nil || res.ExitCode == 0 || !out.Unsettled || out.Kind != "unsettled-refusal" || !out.KeyCarried || out.Code != "INVALID_ARTIFACT" || out.Attempts != len(attempts) {
		t.Errorf("%s: CLI exit=%d outcome=%s/%s code=%q keyCarried=%t attempts=%d (proxy saw %d) err=%v, want DispatchWriteUnsettledError with its key after H's INVALID_ARTIFACT",
			label, res.ExitCode, out.ErrorClass, out.Kind, out.Code, out.KeyCarried, out.Attempts, len(attempts), err)
	}
	if famKeyedKeyRowDigest(t, hUp.Pool, login, first.key) != wRow {
		t.Errorf("%s: H's refusal changed W's committed request_keys row", label)
	}
	if versions, write := famKeyedArtifactWriteDigest(t, hUp.Pool, issueKey); versions != wVersions || write != wWrite {
		t.Errorf("%s: W's committed upload changed after H's refusal (versions=%d)", label, versions)
	}
	assertEffectSnapshotEqual(t, label, before, after)
	famClientCheckNoLeak(t, label, hUp, beforeLog, onHead[len(onHead)-1], res, tokens)
}

func famKeyedClientInFlight(t *testing.T, h *identifierRefusalsHarness, head *identifierRoleStack, cliPath, proj string) {
	const (
		label = "keyed/client/lost-answer-and-inflight/inflight-completion-on-base"
		left  = "FKCIFLEFTA"
		right = "FKCIFRIGHTB"
	)
	ctx := context.Background()
	base := h.ensureBaseOn(t, head.DatabaseURL)
	issueKey, _ := famKeyedCreateIssue(t, head, proj, "Client in-flight completion", "")
	uploadPath := "/api/v1/issues/" + issueKey + "/artifacts"
	head.openWindow(t, label)

	holder, err := head.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin owner lock tx: %v", label, err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issueKey)); err != nil {
		t.Fatalf("%s: hold issue owner lock: %v", label, err)
	}

	held := newFamClientHandoff()
	repeatBefore := newFamClientHandoff()
	repeatAnswered := newFamClientHandoff()
	proxy := famClientStartProxy(t, head, uploadPath, []famClientStep{
		{Target: base, Detach: true, Held: held.hook},
		{Target: head, BeforeForward: repeatBefore.hook, AfterAnswer: repeatAnswered.hook},
		{Target: base},
	})
	cliDone := famClientStartCLI(t, 3*time.Minute, cliPath, proxy.server.URL, head.Creds.PersonalPersonToken,
		"artifact", "--issue", issueKey, "--name", left+"\r"+right+".md", "--content", "Held in flight on the warning build.\n", "--force")

	first := testwait.Receive(t, label+": the CLI's first attempt to reach B", held.reached)
	if !first.HasKey {
		t.Fatalf("%s: the CLI's upload carried no Idempotency-Key", label)
	}
	famKeyedWaitClaimQueued(t, head.Pool, holder, first.key)
	login := famKeyedKeyLogin(t, head.Pool, first.key)
	// B renews its lease on a connection of its own while it waits; holding the claim's row keeps
	// leased_at still across the snapshots below, and the repeat's reads of the row take no lock.
	if _, err := holder.Exec(ctx, `SELECT 1 FROM request_keys WHERE login = $1 AND idempotency_key = $2 FOR UPDATE`, login, first.key); err != nil {
		t.Fatalf("%s: hold B's claim row: %v", label, err)
	}
	close(held.resume)

	repeat := testwait.Receive(t, label+": the CLI's retry to reach H", repeatBefore.reached)
	rowBefore := famKeyedKeyRowDigest(t, head.Pool, login, first.key)
	beforeLog := len(head.Process.Output.String())
	before := captureEffectSnapshot(t, ctx, head.Pool, head.Probes, famKeyedClientTables)
	close(repeatBefore.resume)

	onHead := testwait.Receive(t, label+": H's answer to the retry", repeatAnswered.reached)
	after := captureEffectSnapshot(t, ctx, head.Pool, head.Probes, famKeyedClientTables)
	rowAfter := famKeyedKeyRowDigest(t, head.Pool, login, first.key)

	bHeaders := head.credentialHeaders(t, credPersonalPerson, http.MethodPost, uploadPath)
	bHeaders.Set("Content-Type", repeat.ContentType)
	bHeaders.Set(contracts.IdempotencyKeyHeader, first.key)
	bBefore := captureEffectSnapshot(t, ctx, base.Pool, base.Probes, famKeyedClientTables)
	_, bObs, _ := famKeyedSendObserved(t, base, http.MethodPost, uploadPath, bHeaders, string(repeat.RawBody), h.nextUserAgent("keyed-client-inflight-b"))
	bAfter := captureEffectSnapshot(t, ctx, base.Pool, base.Probes, famKeyedClientTables)

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("%s: release B: %v", label, err)
	}
	completed := proxy.settledAttempt(t, 0)
	close(repeatAnswered.resume)

	res := testwait.Receive(t, label+": the CLI to settle", cliDone)
	if res.Err != nil {
		t.Fatalf("%s: run dispatch CLI: %v", label, res.Err)
	}
	out, err := famClientOutcome(t, label, res)

	var storedStatus *int
	var storedBody []byte
	if err := head.Pool.QueryRow(ctx, `SELECT status, response FROM request_keys WHERE login = $1 AND idempotency_key = $2`, login, first.key).Scan(&storedStatus, &storedBody); err != nil {
		t.Fatalf("%s: read B's stored answer: %v", label, err)
	}
	if storedStatus == nil || *storedStatus != http.StatusCreated {
		t.Fatalf("%s: B's stored status=%v, want 201", label, storedStatus)
	}
	t.Logf("%s: B's stored answer status=%d sha256=%s", label, *storedStatus, sha256HexString(string(storedBody)))

	attempts := proxy.recordedAttempts()
	if len(attempts) != 3 {
		t.Fatalf("%s: got %d attempts, want 3 (B held, H in flight, B completion)", label, len(attempts))
	}
	for i, a := range attempts {
		if a.KeySHA256 != first.KeySHA256 || a.BodySHA256 != first.BodySHA256 {
			t.Errorf("%s: attempt %d did not repeat the first attempt's key and body", label, i+1)
		}
	}
	if completed.TargetRole != base.Role || !completed.Forwarded || completed.Status != http.StatusCreated || !completed.KeyEchoed || !completed.Dropped {
		t.Errorf("%s: B's held attempt role=%s forwarded=%t status=%d keyEchoed=%t dropped=%t, want B's 201 with key echo, lost to the client",
			label, completed.TargetRole, completed.Forwarded, completed.Status, completed.KeyEchoed, completed.Dropped)
	}
	if !bytes.Equal(completed.Answer, storedBody) {
		t.Errorf("%s: B's first answer sha256=%s is not its stored answer sha256=%s", label, sha256HexString(string(completed.Answer)), sha256HexString(string(storedBody)))
	}
	if onHead.TargetRole != head.Role || onHead.Status != http.StatusConflict || onHead.Code != "KEY_IN_FLIGHT" || !onHead.KeyEchoed || onHead.Replayed != "" {
		t.Errorf("%s: H's answer role=%s status=%d code=%q keyEchoed=%t replayed=%q, want %s's pre-body 409 KEY_IN_FLIGHT with key echo",
			label, onHead.TargetRole, onHead.Status, onHead.Code, onHead.KeyEchoed, onHead.Replayed, head.Role)
	}
	if res := compareIdentifierAnswers(bObs, famClientObserved(onHead, head.Health.Commit), identifierComparisonConfig{Mode: compareBToH}); !res.Equal {
		t.Errorf("%s: B-to-H in-flight comparison found %d differences: %s", label, len(res.Differences), famKeyedComparisonSummary(res))
	}
	if rowAfter != rowBefore {
		t.Errorf("%s: H's in-flight answer changed B's claim row", label)
	}
	assertEffectSnapshotEqual(t, label+"/H", before, after)
	assertEffectSnapshotEqual(t, label+"/B-in-flight", bBefore, bAfter)
	// The CLI's settled output names the upload B stored, which is no refusal output, so only H's
	// in-flight answer and its log lines are scanned.
	famClientCheckNoLeak(t, label, head, beforeLog, onHead, famClientCLIRun{}, []identifierSideTokenPair{{FieldID: "name", Left: left, Right: right}})

	last := attempts[2]
	if last.TargetRole != base.Role || last.Status != http.StatusCreated || !last.KeyEchoed || last.Replayed != "?1" {
		t.Errorf("%s: completion retry role=%s status=%d keyEchoed=%t replayed=%q, want %s's 201 replayed under the key",
			label, last.TargetRole, last.Status, last.KeyEchoed, last.Replayed, base.Role)
	}
	if err := famKeyedSameAnswerButRecipients(storedBody, last.Answer); err != nil {
		t.Errorf("%s: completion retry is not B's kept answer: %v", label, err)
	}
	if err != nil || res.ExitCode != 0 || out.ErrorClass != "none" || out.Unsettled {
		t.Errorf("%s: CLI exit=%d class=%s unsettled=%t err=%v, want the write settled on B's kept answer", label, res.ExitCode, out.ErrorClass, out.Unsettled, err)
	}
	if versions, _ := famKeyedArtifactWriteDigest(t, head.Pool, issueKey); versions != 1 {
		t.Errorf("%s: B's write stored %d artifact versions, want exactly 1", label, versions)
	}
}

// famKeyedSameAnswerButRecipients holds a replay of a B-created object key to the stored answer.
// B refreshes only its final write_recipients member on replay (the W-to-B compatibility list's
// WB-5), so every other member must be the stored answer's, byte for byte.
func famKeyedSameAnswerButRecipients(stored, replay []byte) error {
	if bytes.Equal(stored, replay) {
		return nil
	}
	var s, r map[string]json.RawMessage
	if err := json.Unmarshal(stored, &s); err != nil {
		return fmt.Errorf("decode stored answer: %w", err)
	}
	if err := json.Unmarshal(replay, &r); err != nil {
		return fmt.Errorf("decode replay: %w", err)
	}
	if len(s) != len(r) {
		return fmt.Errorf("stored answer has %d members, replay %d", len(s), len(r))
	}
	for k, sv := range s {
		rv, ok := r[k]
		if !ok {
			return fmt.Errorf("replay lacks member %q", k)
		}
		if k != "write_recipients" && !bytes.Equal(sv, rv) {
			return fmt.Errorf("member %q differs (stored sha256=%s replay sha256=%s)", k, sha256HexString(string(sv)), sha256HexString(string(rv)))
		}
	}
	return nil
}

// famKeyedWaitClaimQueued waits until B holds key in flight (claimed, unanswered) and B's write
// waits behind holder's lock: the barrier that keeps B's first attempt running.
func famKeyedWaitClaimQueued(t *testing.T, pool *pgxpool.Pool, holder pgx.Tx, key string) {
	t.Helper()
	ctx := context.Background()
	testwait.Until(t, "B's upload to hold its key and queue behind the issue owner lock", func() (uint32, bool) {
		var claimed bool
		if err := pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM request_keys WHERE idempotency_key = $1 AND status IS NULL AND leased_at IS NOT NULL)
		`, key).Scan(&claimed); err != nil {
			t.Fatalf("read B's claim: %v", err)
		}
		if !claimed {
			return 0, false
		}
		rows, err := pool.Query(ctx, `SELECT pid FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid()`)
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

// famKeyedArtifactWriteDigest digests every version of every upload on issueKey other than its
// primary document, by columns each build of the schema keeps.
func famKeyedArtifactWriteDigest(t *testing.T, pool *pgxpool.Pool, issueKey string) (int, string) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT a.id::text, a.slug, a.name, a.kind, v.id::text, v.number, coalesce(v.sha256, ''), coalesce(v.markdown, '')
		FROM artifacts a JOIN artifact_versions v ON v.artifact_id = a.id
		WHERE a.issue_key = $1 AND NOT a.is_primary
		ORDER BY a.id, v.number
	`, issueKey)
	if err != nil {
		t.Fatalf("read uploads of %s: %v", issueKey, err)
	}
	defer rows.Close()
	h := sha256.New()
	versions := 0
	for rows.Next() {
		var artifactID, slug, name, kind, versionID, sum, markdown string
		var number int
		if err := rows.Scan(&artifactID, &slug, &name, &kind, &versionID, &number, &sum, &markdown); err != nil {
			t.Fatalf("scan upload of %s: %v", issueKey, err)
		}
		for _, field := range []string{artifactID, slug, name, kind, versionID, strconv.Itoa(number), sum, markdown} {
			fmt.Fprintf(h, "%d:%s|", len(field), field)
		}
		versions++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate uploads of %s: %v", issueKey, err)
	}
	return versions, hex.EncodeToString(h.Sum(nil))
}

const famKeyedSDKEntry = "r09-post-api-v1-projects-key-artifacts-name-json"

func famKeyedProbeDeltas(before, after identifierEffectSnapshot) map[string]int64 {
	deltas := make(map[string]int64, len(after.Probes))
	for name, value := range after.Probes {
		deltas[name] = value - before.Probes[name]
	}
	return deltas
}

// famKeyedRunSDKRefusedRun drives the refused-run row through the keyed SDK process: B keeps the
// answer of a call made under a live run, and once the run's write window has ended the identical
// call goes to B as the control and to H, both on H's database. Each must take answerRefusedRun:
// the kept answer replayed, with no new claim, stored answer or effect. A key that holds nothing
// would take withinGoingRun's own 404 instead, which does not reach that branch.
func famKeyedRunSDKRefusedRun(t *testing.T, h *identifierRefusalsHarness, head *identifierRoleStack) {
	const (
		label = "keyed/" + famKeyedSDKEntry + "/refused-run-sdk"
		proj  = "FKSD"
		left  = "FKSDLEFTA"
		right = "FKSDRIGHTB"
	)
	ctx := context.Background()
	entry, ok := h.ByID[famKeyedSDKEntry]
	if !ok || entry.Class != "refuses" || !entry.Keyed || entry.Method != http.MethodPost ||
		entry.Pattern != "/api/v1/projects/{key}/artifacts" || entry.Field != "name" {
		t.Fatalf("%s: inventory row %s is not the keyed v1 JSON project-upload name refusal", label, famKeyedSDKEntry)
	}
	tokens := []identifierSideTokenPair{{FieldID: "name", Left: left, Right: right}}
	tables := append(slices.Clone(famKeyedClientTables), famKeyedRefusedRunTables...)
	base := h.ensureBaseOn(t, head.DatabaseURL)
	famKeyedCreateProject(t, head, proj)
	uploadPath := "/api/v1/projects/" + proj + "/artifacts"
	sdk := famClientWriteSDKDriver(t, h.Inputs.Head.DispatchCLI)
	call := famClientSDKCall{
		Token:   head.Creds.PersonalPersonToken,
		Project: proj,
		Name:    left + "\r" + right + ".md",
		Content: "Clean content the SDK uploads under a going run.\n",
		Actor:   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		Key:     fmt.Sprintf("fam-keyed-sdk-refused-run-%d", h.caseCounter.Add(1)),
	}
	send := func(stack *identifierRoleStack) (famClientSDKRun, famClientAttemptRecord) {
		t.Helper()
		proxy := famClientStartProxy(t, stack, uploadPath, []famClientStep{{Target: stack}})
		sent := call
		sent.URL = proxy.server.URL
		run := famClientRunSDK(t, sdk, sent, tokens)
		attempts := proxy.recordedAttempts()
		if len(attempts) != 1 || !attempts[0].Forwarded {
			var each []string
			for index, a := range attempts {
				each = append(each, fmt.Sprintf("attempt %d: forwarded=%t dropped=%t status=%d code=%q replayed=%q at %s for %s",
					index+1, a.Forwarded, a.Dropped, a.Status, a.Code, a.Replayed, a.Window.Start.UTC().Format(time.RFC3339Nano), a.Window.End.Sub(a.Window.Start)))
			}
			t.Fatalf("%s: %s got %d SDK attempts, want exactly one, forwarded (SDK outcome %s):\n  %s", label, stack.Role, len(attempts), run.Outcome.Kind, strings.Join(each, "\n  "))
		}
		return run, attempts[0]
	}

	call.Run = famKeyedLiveRun(t, head)
	seed, seedWire := send(base)
	if seed.Outcome.Kind != "returned" || seedWire.Status != http.StatusCreated || !seedWire.KeyEchoed || seedWire.Replayed != "" {
		t.Fatalf("%s: B's answer under the live run: outcome=%s status=%d code=%q keyEchoed=%t replayed=%q, want a fresh 201 the SDK returns",
			label, seed.Outcome.Kind, seedWire.Status, seedWire.Code, seedWire.KeyEchoed, seedWire.Replayed)
	}
	if seedWire.KeySHA256 != sha256HexString(call.Key) || seedWire.RunSHA256 != sha256HexString(call.Run) {
		t.Fatalf("%s: the SDK's request did not carry the caller's key and the run", label)
	}
	if _, err := head.Pool.Exec(ctx, `UPDATE going_requests SET ends_at = now() - interval '1 second' WHERE id = $1::uuid`, call.Run); err != nil {
		t.Fatalf("%s: end the going run: %v", label, err)
	}
	login := famKeyedKeyLogin(t, head.Pool, call.Key)
	var storedBody []byte
	if err := head.Pool.QueryRow(ctx, `SELECT response FROM request_keys WHERE login = $1 AND idempotency_key = $2`, login, call.Key).Scan(&storedBody); err != nil {
		t.Fatalf("%s: read B's kept answer: %v", label, err)
	}
	rowDigest := famKeyedKeyRowDigest(t, head.Pool, login, call.Key)

	repeat := func(stack *identifierRoleStack) (famClientSDKRun, famClientAttemptRecord, identifierObservedAnswer, []string) {
		t.Helper()
		stack.openWindow(t, label+"/"+stack.Role)
		beforeLog := len(stack.Process.Output.String())
		before := captureEffectSnapshot(t, ctx, stack.Pool, stack.Probes, tables)
		run, wire := send(stack)
		after := captureEffectSnapshot(t, ctx, stack.Pool, stack.Probes, tables)
		if diffs := identifierSnapshotTableDiffs(before, after, nil); len(diffs) > 0 {
			t.Errorf("%s: %s's refused-run answer changed stored rows:\n  %s", label, stack.Role, strings.Join(diffs, "\n  "))
		}
		if famKeyedKeyRowDigest(t, head.Pool, login, call.Key) != rowDigest {
			t.Errorf("%s: %s's refused-run answer changed the kept key row", label, stack.Role)
		}
		obs := famClientObserved(wire, stack.Health.Commit)
		// The replay of a B-created upload reads the listener for its recipients (WB-5), so each
		// side's external reads are compared with the other's rather than held to zero.
		obs.Effects = famKeyedProbeDeltas(before, after)
		parsed, err := parseDispatchLogOutput([]byte(stack.Process.Output.String()[beforeLog:]))
		if err != nil {
			t.Fatalf("%s: parse %s logs: %v", label, stack.Role, err)
		}
		return run, wire, obs, parsed.AllLines
	}
	control, controlWire, controlObs, _ := repeat(base)
	target, targetWire, targetObs, targetLogs := repeat(head)

	for _, side := range []struct {
		role string
		run  famClientSDKRun
		wire famClientAttemptRecord
	}{
		{"B", control, controlWire},
		{"H", target, targetWire},
	} {
		w := side.wire
		if w.Method != seedWire.Method || w.Path != seedWire.Path || w.Query != seedWire.Query || w.ContentType != seedWire.ContentType ||
			w.BodySHA256 != seedWire.BodySHA256 || w.KeySHA256 != seedWire.KeySHA256 || w.RunSHA256 != seedWire.RunSHA256 {
			t.Errorf("%s: %s received another request than the seed's (method, path, query, Content-Type, body, key or run)", label, side.role)
		}
		if w.Status != http.StatusCreated || !w.KeyEchoed || w.Replayed != "?1" {
			t.Errorf("%s: %s answered status=%d code=%q keyEchoed=%t replayed=%q, want answerRefusedRun's kept 201 replayed under the key",
				label, side.role, w.Status, w.Code, w.KeyEchoed, w.Replayed)
		}
		if err := famKeyedSameAnswerButRecipients(storedBody, w.Answer); err != nil {
			t.Errorf("%s: %s's answer is not the kept answer: %v", label, side.role, err)
		}
		seen := side.run.Observed
		if len(seen) != 1 || seen[0].Status != w.Status || !bytes.Equal(seen[0].Body, w.Answer) ||
			seen[0].Headers[strings.ToLower(contracts.IdempotencyReplayedHeader)] != w.Replayed {
			t.Errorf("%s: what fetch handed the SDK from %s is not what the wire carried (%d answers seen)", label, side.role, len(seen))
		}
		if side.run.Outcome.Kind != "returned" {
			t.Errorf("%s: the SDK against %s %s %s (code=%q status=%d key_matches=%t), want the kept answer returned",
				label, side.role, side.run.Outcome.Kind, side.run.Outcome.Class, side.run.Outcome.Code, side.run.Outcome.Status, side.run.Outcome.KeyMatches)
		}
		t.Logf("%s: %s SDK outcome=%s class=%s result_sha256=%s wire_status=%d wire_replayed=%q stdout_sha256=%s stderr_sha256=%s",
			label, side.role, side.run.Outcome.Kind, side.run.Outcome.Class, sha256HexString(string(side.run.Outcome.Result)),
			w.Status, w.Replayed, sha256HexString(string(side.run.Stdout)), sha256HexString(string(side.run.Stderr)))
	}
	if !bytes.Equal(control.Outcome.Result, target.Outcome.Result) {
		t.Errorf("%s: the SDK returned another value from H (sha256=%s) than from B (sha256=%s)",
			label, sha256HexString(string(target.Outcome.Result)), sha256HexString(string(control.Outcome.Result)))
	}
	if res := compareIdentifierAnswers(controlObs, targetObs, identifierComparisonConfig{Mode: compareBToH}); !res.Equal {
		t.Errorf("%s: B-to-H comparison found %d differences: %s", label, len(res.Differences), famKeyedComparisonSummary(res))
	}
	// The replay is B's kept success, which holds the name B accepted: only H's log lines are
	// refusal-side output here.
	if findings := scanIdentifierLeaks(nil, nil, targetLogs, identifierLeakScanConfig{CaseID: label, Tokens: tokens}); len(findings) != 0 {
		t.Errorf("%s: layered R4 scanner detected leak in H's logs: %s", label, formatLeakFindingsSummary(findings))
	}

	// H's guard on this row: the SDK's exact request under a fresh key and no run meets the
	// field's refusal, so a guard placed ahead of the refused-run branch refuses the target too.
	guardKey := call.Key + "-guard"
	guardHeaders := head.credentialHeaders(t, credPersonalPerson, http.MethodPost, uploadPath)
	guardHeaders.Set("Content-Type", seedWire.ContentType)
	guardHeaders.Set(contracts.IdempotencyKeyHeader, guardKey)
	head.openWindow(t, label+"/guard")
	before := captureEffectSnapshot(t, ctx, head.Pool, head.Probes, tables)
	guard, guardObserved, guardLogs := famKeyedSendObserved(t, head, http.MethodPost, uploadPath, guardHeaders, string(seedWire.RawBody), h.nextUserAgent("keyed-sdk-guard"))
	after := captureEffectSnapshot(t, ctx, head.Pool, head.Probes, tables)
	guardSent := identifierBuiltRequest{Method: http.MethodPost, Path: uploadPath, Body: string(seedWire.RawBody), Headers: guardHeaders}
	famKeyedAssertHeadRefusal(t, label+"/guard",
		identifierExpectedHeadRefusalOn(t, head, guardSent, entry.Method, entry.Pattern, entry.Branch, uploadPath, entry.Status, entry.Code, entry.Field),
		guardSent, tokens, guard, guardObserved.Window, guardLogs)
	if keys, steps, msgKeys := famKeyedKeyCount(t, head.Pool, guardKey); keys != 0 || steps != 0 || msgKeys != 0 {
		t.Errorf("%s/guard: refused write left key rows (request_keys=%d steps=%d message_send_request_keys=%d)", label, keys, steps, msgKeys)
	}
	assertEffectSnapshotEqual(t, label+"/guard", before, after)
}
