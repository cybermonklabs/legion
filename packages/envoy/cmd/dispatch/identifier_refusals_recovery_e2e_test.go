//go:build e2e

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	idRefRecoveryURLEnv         = "IDENTIFIER_REFUSALS_RECOVERY_URL"
	idRefRecoveryCommitEnv      = "IDENTIFIER_REFUSALS_RECOVERY_COMMIT"
	idRefRecoveryRoleEnv        = "IDENTIFIER_REFUSALS_RECOVERY_ROLE"
	idRefRecoveryImageEnv       = "IDENTIFIER_REFUSALS_RECOVERY_IMAGE"
	idRefRecoveryIndexDigestEnv = "IDENTIFIER_REFUSALS_RECOVERY_INDEX_DIGEST"
	idRefRecoveryCoordDirEnv    = "IDENTIFIER_REFUSALS_RECOVERY_COORD_DIR"
	idRefRecoveryEvidenceDirEnv = "IDENTIFIER_REFUSALS_RECOVERY_EVIDENCE_DIR"
	idRefRecoverySigningKeyEnv  = "IDENTIFIER_REFUSALS_RECOVERY_SIGNING_KEY"
	idRefRecoveryAgentTokenEnv  = "IDENTIFIER_REFUSALS_RECOVERY_AGENT_TOKEN"

	idRefRecoveryRoleRecovery  = "recovery"
	idRefRecoveryRoleRehearsal = "rehearsal"
	idRefRehearsalBanner       = "recovery route rehearsed, not actual future image proved"

	idRefRecoveryPersonLogin = "recovery@example.test"
	idRefRecoverySession     = "0195d1a0-3242-7000-8000-00000000c001"
	idRefRecoveryProject     = "RCV"
	idRefRecoveryPreferNone  = "no-prefer"
	idRefRecoveryPreferMin   = "prefer-minimal"
	idRefRecoveryPreferRecip = "prefer-recipients"

	idRefRecoveryStoredHeaderPrefix = "successor value "
)

type recoveryInputs struct {
	Role        string
	Banner      string
	Image       string
	IndexDigest string
	Commit      string
	URL         string
	CoordDir    string
	EvidenceDir string
	SigningKey  string
	AgentToken  string
	WarningBin  string
	WarningSHA  string
	HeadBin     string
	HeadSHA     string
}

type recoveryStoredKey struct {
	Status          *int
	PublicHeaders   http.Header
	CanonicalHeader string
	Response        []byte
	HasRecovery     bool
	RecoveryRaw     string
	Digest          string
	Attempt         int
	Method          string
	Path            string
}

type recoverySeededKey struct {
	ID                 string
	WriterRole         string
	OutcomeKind        string
	FirstPrefer        string
	Method             string
	Path               string
	Body               string
	Key                string
	Login              string
	UseAgentToken      bool
	ExpectBodyExact    bool
	UseHReference      bool
	ExpectRereadBody   string
	ExpectStatusChange bool
	HasLoneCR          bool
	SideTokens         []identifierSideTokenPair
	FirstAnswer        httpAnswer
	HReference         *httpAnswer
	Stored             recoveryStoredKey
	RowDigestBefore    string
	IssueKey           string
	CommentID          string
	ArtifactID         string
	ParentKey          string
	ChildKey           string
	ChildInitialStatus string
}

type recoveryRequestRecord struct {
	Label           string              `json:"label"`
	Phase           string              `json:"phase"`
	TargetRole      string              `json:"target_role"`
	RehearsalNotice string              `json:"rehearsal_notice,omitempty"`
	Method          string              `json:"method"`
	Path            string              `json:"path"`
	IdempotencyKey  string              `json:"idempotency_key,omitempty"`
	PreferMode      string              `json:"prefer_mode"`
	Status          int                 `json:"status"`
	BodyLen         int                 `json:"body_len"`
	BodyTrailingLF  bool                `json:"body_trailing_lf"`
	BodySHA256      string              `json:"body_sha256"`
	ReplayedHeader  string              `json:"replayed_header,omitempty"`
	KeyEchoHeader   string              `json:"key_echo_header,omitempty"`
	PrefApplied     string              `json:"preference_applied,omitempty"`
	Vary            []string            `json:"vary,omitempty"`
	ContentType     string              `json:"content_type,omitempty"`
	ContentLength   string              `json:"content_length,omitempty"`
	CountsBefore    map[string]int64    `json:"counts_before,omitempty"`
	CountsAfter     map[string]int64    `json:"counts_after,omitempty"`
	Comparison      *recoveryCompDigest `json:"comparison,omitempty"`
}

type recoveryRawCapture struct {
	Label           string      `json:"label"`
	Phase           string      `json:"phase"`
	TargetRole      string      `json:"target_role"`
	RehearsalNotice string      `json:"rehearsal_notice,omitempty"`
	Method          string      `json:"method"`
	Path            string      `json:"path"`
	RequestHeaders  http.Header `json:"request_headers"`
	RequestBodyB64  string      `json:"request_body_b64,omitempty"`
	ResponseStatus  int         `json:"response_status"`
	ResponseHeaders http.Header `json:"response_headers"`
	ResponseBodyB64 string      `json:"response_body_b64,omitempty"`
	ResponseBodySHA string      `json:"response_body_sha256"`
	ResponseBodyLen int         `json:"response_body_len"`
	ResponseTrailLF bool        `json:"response_trailing_lf"`
	WindowStart     time.Time   `json:"window_start"`
	WindowEnd       time.Time   `json:"window_end"`
}

type recoveryCompDigest struct {
	Equal       bool                      `json:"equal"`
	Bindings    []identifierBindingRecord `json:"bindings,omitempty"`
	Differences []string                  `json:"differences,omitempty"`
}

type recoveryEvidenceReport struct {
	Role                    string                  `json:"role"`
	TargetLabel             string                  `json:"target_label"`
	RehearsalNotice         string                  `json:"rehearsal_notice,omitempty"`
	RecoveryImage           string                  `json:"recovery_image"`
	RecoveryIndexDigest     string                  `json:"recovery_index_digest,omitempty"`
	RecoveryCommit          string                  `json:"recovery_commit"`
	WarningCommit           string                  `json:"warning_commit"`
	HeadCommit              string                  `json:"head_commit"`
	VersionsExitCode        int                     `json:"versions_exit_code"`
	VersionsOutputSHA256    string                  `json:"versions_output_sha256"`
	HealthzCommit           string                  `json:"healthz_commit"`
	HealthzSchemaVersion    int64                   `json:"healthz_schema_version"`
	SidecarStarts           int                     `json:"sidecar_starts"`
	NegativeControlsPassed  bool                    `json:"negative_controls_passed"`
	HistoricalIdentityExact bool                    `json:"historical_identity_exact"`
	Records                 []recoveryRequestRecord `json:"records"`
	StorageDigests          map[string]string       `json:"storage_digests"`
}

func loadRecoveryInputs(t *testing.T) recoveryInputs {
	t.Helper()
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is required", storetest.DatabaseURLEnv)
	}
	role := strings.TrimSpace(os.Getenv(idRefRecoveryRoleEnv))
	if role == "" {
		role = idRefRecoveryRoleRecovery
	}
	banner := ""
	switch role {
	case idRefRecoveryRoleRecovery:
	case idRefRecoveryRoleRehearsal:
		banner = idRefRehearsalBanner
	default:
		t.Fatalf("%s=%q invalid, want %q or %q", idRefRecoveryRoleEnv, role, idRefRecoveryRoleRecovery, idRefRecoveryRoleRehearsal)
	}

	requireCommit := func(envName string) string {
		v := strings.TrimSpace(os.Getenv(envName))
		if !idRefFullCommitRe.MatchString(v) {
			t.Fatalf("%s=%q must be a 40-char lowercase hex SHA", envName, v)
		}
		return v
	}
	requireNonEmpty := func(envName string) string {
		v := strings.TrimSpace(os.Getenv(envName))
		if v == "" {
			t.Fatalf("%s is required", envName)
		}
		return v
	}

	in := recoveryInputs{
		Role:        role,
		Banner:      banner,
		Image:       requireNonEmpty(idRefRecoveryImageEnv),
		IndexDigest: strings.TrimSpace(os.Getenv(idRefRecoveryIndexDigestEnv)),
		Commit:      requireCommit(idRefRecoveryCommitEnv),
		URL:         strings.TrimRight(requireNonEmpty(idRefRecoveryURLEnv), "/"),
		CoordDir:    requireNonEmpty(idRefRecoveryCoordDirEnv),
		EvidenceDir: strings.TrimSpace(os.Getenv(idRefRecoveryEvidenceDirEnv)),
		SigningKey:  strings.TrimSpace(os.Getenv(idRefRecoverySigningKeyEnv)),
		AgentToken:  strings.TrimSpace(os.Getenv(idRefRecoveryAgentTokenEnv)),
		WarningBin:  requireExecutableFile(t, idRefWarningBinEnv, strings.TrimSpace(os.Getenv(idRefWarningBinEnv))),
		WarningSHA:  requireCommit(idRefWarningCommitEnv),
		HeadBin:     requireExecutableFile(t, idRefDispatchBinEnv, strings.TrimSpace(os.Getenv(idRefDispatchBinEnv))),
		HeadSHA:     requireCommit(idRefDispatchCommitEnv),
	}
	if in.EvidenceDir == "" {
		in.EvidenceDir = t.TempDir()
	}
	if in.SigningKey == "" {
		in.SigningKey = multiprocessSigningKey
	}
	if in.AgentToken == "" {
		in.AgentToken = dispatchTestAgentToken
	}
	return in
}

func (in recoveryInputs) targetLabel() string {
	if in.Role == idRefRecoveryRoleRehearsal {
		return "rehearsal"
	}
	return "R"
}

func recoveryPreferHeader(mode string) string {
	switch mode {
	case idRefRecoveryPreferNone:
		return ""
	case idRefRecoveryPreferMin:
		return "return=minimal"
	case idRefRecoveryPreferRecip:
		return wbRecipientPreference
	default:
		panic("unknown recovery prefer mode: " + mode)
	}
}

func recoveryWantsEnvelope(mode string) bool {
	return mode == idRefRecoveryPreferRecip
}

func recoveryJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal JSON: %v", err)
	}
	return string(raw)
}

func recoverySHA256Bytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func recoveryHeaders(in recoveryInputs, useAgent bool, idemKey, preferMode, userAgent string) http.Header {
	h := http.Header{}
	if useAgent {
		h.Set("Authorization", "Bearer "+in.AgentToken)
	} else {
		h.Set("X-Dispatch-User", idRefRecoveryPersonLogin)
	}
	if idemKey != "" {
		h.Set(contracts.IdempotencyKeyHeader, idemKey)
	}
	if pref := recoveryPreferHeader(preferMode); pref != "" {
		h.Set("Prefer", pref)
	}
	if userAgent != "" {
		h.Set("User-Agent", userAgent)
	}
	return h
}

func recoverySend(t *testing.T, client *http.Client, baseURL, method, path, body string, headers http.Header) (httpAnswer, []string, identifierTimeWindow) {
	t.Helper()
	start := time.Now().UTC().Add(-100 * time.Millisecond)
	ans, te := doHTTPRequestWithTE(t, client, method, baseURL+path, "", headers, body)
	end := time.Now().UTC().Add(100 * time.Millisecond)
	return ans, te, identifierTimeWindow{Start: start, End: end}
}

func recoveryCountTables(t *testing.T, pool *pgxpool.Pool) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	tables := []string{
		"issues",
		"artifacts",
		"artifact_versions",
		"comments",
		"asks",
		"ask_followers",
		"architecture_sources",
		"events",
		"request_keys",
		"request_key_steps",
	}
	out := make(map[string]int64, len(tables))
	for _, tbl := range tables {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1)`, tbl).Scan(&exists); err != nil {
			t.Fatalf("check table %s: %v", tbl, err)
		}
		if !exists {
			continue
		}
		var n int64
		if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s`, tbl)).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		out[tbl] = n
	}
	return out
}

func recoveryAssertCountsUnchanged(t *testing.T, label string, before, after map[string]int64) {
	t.Helper()
	for tbl, bVal := range before {
		if aVal := after[tbl]; aVal != bVal {
			t.Errorf("%s: table %s row count changed from %d to %d during pure replay", label, tbl, bVal, aVal)
		}
	}
	for tbl, aVal := range after {
		if _, ok := before[tbl]; !ok {
			t.Errorf("%s: table %s unexpectedly appeared with %d rows", label, tbl, aVal)
		}
	}
}

var recoveryEffectTables = []string{"artifacts", "artifact_versions", "comments", "asks", "ask_followers", "architecture_sources"}

type recoveryEffects struct {
	Counts map[string]int64
	Snap   identifierEffectSnapshot
}

func recoveryCaptureEffects(t *testing.T, stack *identifierRoleStack, label string) recoveryEffects {
	t.Helper()
	stack.quiesce(t, label)
	return recoveryEffects{
		Counts: recoveryCountTables(t, stack.Pool),
		Snap:   captureEffectSnapshot(t, context.Background(), stack.Pool, nil, recoveryEffectTables),
	}
}

func recoveryAssertNoEffect(t *testing.T, label string, before, after recoveryEffects) {
	t.Helper()
	recoveryAssertCountsUnchanged(t, label, before.Counts, after.Counts)
	assertEffectSnapshotEqual(t, label, before.Snap, after.Snap)
}

func recoveryReadStoredKey(t *testing.T, pool *pgxpool.Pool, login, key string) recoveryStoredKey {
	t.Helper()
	ctx := context.Background()
	var (
		out        recoveryStoredKey
		headersRaw []byte
		recovery   *string
	)
	err := pool.QueryRow(ctx, `
		SELECT request_digest, method, path, attempt, status, headers, response, recovery::text
		FROM request_keys
		WHERE login = $1 AND idempotency_key = $2
	`, login, key).Scan(&out.Digest, &out.Method, &out.Path, &out.Attempt, &out.Status, &headersRaw, &out.Response, &recovery)
	if err != nil {
		t.Fatalf("read stored request_key (%s, %s): %v", login, key, err)
	}
	if recovery != nil {
		out.HasRecovery = true
		out.RecoveryRaw = *recovery
	}
	out.PublicHeaders = http.Header{}
	if len(headersRaw) > 0 && string(headersRaw) != "null" {
		var rawMap map[string][]string
		if err := json.Unmarshal(headersRaw, &rawMap); err != nil {
			t.Fatalf("decode stored headers for %s: %v", key, err)
		}
		for k, vals := range rawMap {
			if strings.HasPrefix(k, idRefRecoveryStoredHeaderPrefix) {
				continue
			}
			canon := http.CanonicalHeaderKey(k)
			if canon == http.CanonicalHeaderKey(wbCanonicalWriteHeader) {
				if len(vals) > 0 {
					out.CanonicalHeader = vals[0]
				}
				continue
			}
			out.PublicHeaders[canon] = slices.Clone(vals)
		}
	}
	return out
}

func recoverySnapshotAllKeys(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `SELECT login, idempotency_key FROM request_keys ORDER BY login, idempotency_key`)
	if err != nil {
		t.Fatalf("list request_keys: %v", err)
	}
	type lk struct{ login, key string }
	var pairs []lk
	for rows.Next() {
		var p lk
		if err := rows.Scan(&p.login, &p.key); err != nil {
			rows.Close()
			t.Fatalf("scan request_keys pair: %v", err)
		}
		pairs = append(pairs, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate request_keys: %v", err)
	}
	out := make(map[string]string, len(pairs))
	for _, p := range pairs {
		out[p.login+"|"+p.key] = famKeyedKeyRowDigest(t, pool, p.login, p.key, true)
	}
	return out
}

func recoveryDumpRequestKeysEvidence(t *testing.T, pool *pgxpool.Pool, outPath string, in recoveryInputs) {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `
		SELECT login, idempotency_key, method, path, attempt, status,
		       coalesce(headers::text, ''), encode(coalesce(response, ''::bytea), 'base64'),
		       coalesce(recovery::text, ''), committed_at, created_at
		FROM request_keys
		ORDER BY login, idempotency_key
	`)
	if err != nil {
		t.Fatalf("dump request_keys evidence: %v", err)
	}
	defer rows.Close()
	type dumpedRow struct {
		Login       string     `json:"login"`
		Key         string     `json:"idempotency_key"`
		Method      string     `json:"method"`
		Path        string     `json:"path"`
		Attempt     int        `json:"attempt"`
		Status      *int       `json:"status"`
		HeadersJSON string     `json:"headers_json"`
		ResponseB64 string     `json:"response_b64"`
		Recovery    string     `json:"recovery_json"`
		CommittedAt *time.Time `json:"committed_at,omitempty"`
		CreatedAt   time.Time  `json:"created_at"`
	}
	var all []dumpedRow
	for rows.Next() {
		var r dumpedRow
		if err := rows.Scan(&r.Login, &r.Key, &r.Method, &r.Path, &r.Attempt, &r.Status,
			&r.HeadersJSON, &r.ResponseB64, &r.Recovery, &r.CommittedAt, &r.CreatedAt); err != nil {
			t.Fatalf("scan dumped request_keys row: %v", err)
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate dumped request_keys: %v", err)
	}
	envelope := map[string]any{
		"role":             in.Role,
		"target_label":     in.targetLabel(),
		"rehearsal_notice": in.Banner,
		"request_keys":     all,
	}
	encoded, err := json.MarshalIndent(envelope, "", "  ")
	if err != nil {
		t.Fatalf("encode request_keys evidence: %v", err)
	}
	if err := os.WriteFile(outPath, append(encoded, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", outPath, err)
	}
}

func recoveryDeriveExpectedReplayPure(stored recoveryStoredKey, idemKey, preferMode string) (wantStatus int, wantBody []byte, wantHeaders http.Header, err error) {
	if stored.Status == nil {
		return 0, nil, nil, errors.New("stored key has nil status")
	}
	wantStatus = *stored.Status
	wantBody = slices.Clone(stored.Response)
	wantHeaders = http.Header{}
	for k, vals := range stored.PublicHeaders {
		wantHeaders[k] = slices.Clone(vals)
	}
	wantHeaders.Set(contracts.IdempotencyKeyHeader, idemKey)
	wantHeaders.Set(contracts.IdempotencyReplayedHeader, "?1")
	if stored.CanonicalHeader != "" {
		wantHeaders.Add("Vary", "Prefer")
		if recoveryWantsEnvelope(preferMode) {
			wantHeaders.Set("Preference-Applied", wbRecipientPreference)
		} else {
			wantHeaders.Del("Preference-Applied")
			if stored.CanonicalHeader == http.StatusText(http.StatusNoContent) {
				wantHeaders.Del("Content-Type")
				wantStatus = http.StatusNoContent
				wantBody = nil
			} else {
				var env struct {
					Value json.RawMessage `json:"value"`
				}
				if err := json.Unmarshal(stored.Response, &env); err != nil {
					return 0, nil, nil, fmt.Errorf("unwrap canonical array envelope: %w", err)
				}
				wantBody = slices.Clone(env.Value)
			}
		}
	}
	return wantStatus, wantBody, wantHeaders, nil
}

func recoveryCheckStoredReplay(
	label string,
	stored recoveryStoredKey,
	firstAns httpAnswer,
	idemKey, preferMode string,
	got httpAnswer,
	gotTE []string,
	gotWin identifierTimeWindow,
) (identifierComparisonResult, error) {
	wantStatus, wantBody, wantHeaders, err := recoveryDeriveExpectedReplayPure(stored, idemKey, preferMode)
	if err != nil {
		return identifierComparisonResult{}, err
	}
	// Preserve outer-middleware headers (e.g. Link, X-Content-Type-Options, Vary on non-canonical
	// responses) from the writer's own first delivery without overwriting negotiated headers.
	for k, vals := range firstAns.header {
		canon := http.CanonicalHeaderKey(k)
		switch canon {
		case "Date", "Content-Length", "Idempotency-Key", "Idempotency-Replayed", "Preference-Applied", "Content-Type":
			continue
		case "Vary":
			if stored.CanonicalHeader != "" {
				continue
			}
		}
		if _, exists := wantHeaders[canon]; !exists {
			wantHeaders[canon] = slices.Clone(vals)
		}
	}
	if _, hasDate := got.header["Date"]; hasDate {
		wantHeaders.Set("Date", got.header.Get("Date"))
	}
	if _, hasCL := got.header["Content-Length"]; hasCL && wantStatus != http.StatusNoContent {
		wantHeaders.Set("Content-Length", strconv.Itoa(len(wantBody)))
	}

	left := identifierObservedAnswer{
		Method:           stored.Method,
		Status:           wantStatus,
		Header:           wantHeaders,
		TransferEncoding: gotTE,
		Body:             wantBody,
		Window:           gotWin,
	}
	right := identifierObservedAnswer{
		Method:           stored.Method,
		Status:           got.status,
		Header:           got.header,
		TransferEncoding: gotTE,
		Body:             got.body,
		Window:           gotWin,
	}
	res := compareIdentifierAnswers(left, right, identifierComparisonConfig{Mode: compareBToH})
	if !bytes.Equal(wantBody, got.body) {
		res.Differences = append(res.Differences, fmt.Sprintf("%s: raw body bytes differ (want len=%d trailingLF=%t sha=%s; got len=%d trailingLF=%t sha=%s)",
			label,
			len(wantBody), bytes.HasSuffix(wantBody, []byte{'\n'}), recoverySHA256Bytes(wantBody)[:12],
			len(got.body), bytes.HasSuffix(got.body, []byte{'\n'}), recoverySHA256Bytes(got.body)[:12]))
		res.Equal = false
	}
	for k := range got.header {
		if strings.EqualFold(k, wbCanonicalWriteHeader) || strings.HasPrefix(strings.ToLower(k), idRefRecoveryStoredHeaderPrefix) {
			res.Differences = append(res.Differences, fmt.Sprintf("%s: leaked internal header %q", label, k))
			res.Equal = false
		}
	}
	if !recoveryWantsEnvelope(preferMode) && got.header.Get("Preference-Applied") != "" {
		res.Differences = append(res.Differences, fmt.Sprintf("%s: unexpected Preference-Applied=%q without Prefer", label, got.header.Get("Preference-Applied")))
		res.Equal = false
	}
	return res, nil
}

func recoveryCheckVersionsExit(rc int, output string) error {
	if rc != 0 {
		return fmt.Errorf("envoy-dispatch versions exited %d (must be 0): %s", rc, strings.TrimSpace(output))
	}
	return nil
}

func recoveryVerifyNegativeControls(t *testing.T, sampleStored recoveryStoredKey, sampleFirst httpAnswer, sampleKey, samplePrefer string, sampleAns httpAnswer, sampleTE []string, sampleWin identifierTimeWindow) {
	t.Helper()
	t.Run("negative-controls/comparator-and-versions", func(t *testing.T) {
		corruptBody := slices.Clone(sampleAns.body)
		if len(corruptBody) > 1 {
			corruptBody = corruptBody[:len(corruptBody)-1]
		} else {
			corruptBody = []byte("x")
		}
		badLF := httpAnswer{status: sampleAns.status, header: famKeyedCloneHeaders(sampleAns.header), body: corruptBody}
		if res, err := recoveryCheckStoredReplay("neg-trailing-lf", sampleStored, sampleFirst, sampleKey, samplePrefer, badLF, sampleTE, sampleWin); err != nil || res.Equal {
			t.Fatalf("negative control failed: dropped trailing newline/byte was accepted (err=%v equal=%v)", err, res.Equal)
		}

		badHdr := famKeyedCloneHeaders(sampleAns.header)
		badHdr.Set(wbCanonicalWriteHeader, "OK")
		leaked := httpAnswer{status: sampleAns.status, header: badHdr, body: sampleAns.body}
		if res, err := recoveryCheckStoredReplay("neg-internal-header", sampleStored, sampleFirst, sampleKey, samplePrefer, leaked, sampleTE, sampleWin); err != nil || res.Equal {
			t.Fatalf("negative control failed: leaked %s header was accepted (err=%v equal=%v)", wbCanonicalWriteHeader, err, res.Equal)
		}

		var obj map[string]any
		if err := json.Unmarshal(sampleAns.body, &obj); err == nil && obj != nil {
			obj["unexpected_recovery_member"] = "corrupt"
			withExtra, _ := json.Marshal(obj)
			withExtra = append(withExtra, '\n')
			hdr := famKeyedCloneHeaders(sampleAns.header)
			hdr.Set("Content-Length", strconv.Itoa(len(withExtra)))
			extraAns := httpAnswer{status: sampleAns.status, header: hdr, body: withExtra}
			if res, err := recoveryCheckStoredReplay("neg-unknown-member", sampleStored, sampleFirst, sampleKey, samplePrefer, extraAns, sampleTE, sampleWin); err != nil || res.Equal {
				t.Fatalf("negative control failed: unknown JSON member was accepted (err=%v equal=%v)", err, res.Equal)
			}

			var recipObj map[string]any
			if err := json.Unmarshal(sampleAns.body, &recipObj); err == nil {
				if wr, ok := recipObj["write_recipients"].(map[string]any); ok {
					wr["items"] = []any{map[string]any{"kind": "session", "id": "corrupted-recipient", "state": "subscribed"}}
					corruptRecip, _ := json.Marshal(recipObj)
					corruptRecip = append(corruptRecip, '\n')
					rHdr := famKeyedCloneHeaders(sampleAns.header)
					rHdr.Set("Content-Length", strconv.Itoa(len(corruptRecip)))
					recipAns := httpAnswer{status: sampleAns.status, header: rHdr, body: corruptRecip}
					if res, err := recoveryCheckStoredReplay("neg-corrupt-recipient", sampleStored, sampleFirst, sampleKey, samplePrefer, recipAns, sampleTE, sampleWin); err != nil || res.Equal {
						t.Fatalf("negative control failed: corrupted write_recipients item was accepted (err=%v equal=%v)", err, res.Equal)
					}
				}
			}
		}

		if err := recoveryCheckVersionsExit(1, "version 99999999999999 has no file\n"); err == nil {
			t.Fatalf("negative control failed: nonzero versions exit code 1 was accepted")
		}
	})
}

func recoveryWaitLogContains(t *testing.T, logPath, needle string) string {
	t.Helper()
	return testwait.Until(t, "recovery-dispatch log to contain "+needle, func() (string, bool) {
		raw, err := os.ReadFile(logPath)
		if err != nil {
			return "", false
		}
		text := string(raw)
		if strings.Contains(text, needle) {
			return text, true
		}
		return fmt.Sprintf("log bytes=%d", len(text)), false
	})
}

func recoveryStartLocalDispatch(t *testing.T, dbURL, binary string, in recoveryInputs, testHooks bool) *dispatchProcess {
	t.Helper()
	options := dispatchOptions{
		Binary:     binary,
		SigningKey: in.SigningKey,
		Env: map[string]string{
			"DISPATCH_AGENT_TOKEN":             in.AgentToken,
			"DISPATCH_IDENTITY":                "header:X-Dispatch-User",
			"DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
		},
	}
	// The writers of every replayed answer run without DISPATCH_TEST_HOOKS, so their route table
	// and middleware match the image's; boot_config_testing refuses each DISPATCH_TEST_* setting
	// without it. Only the process a seed kills mid-call keeps the hooks, under which writeIssue
	// names its transaction (api.IssuePatchApplicationName) for famKeyedWaitPatchQueuedBehind.
	if !testHooks {
		options.Without = []string{
			"DISPATCH_TEST_HOOKS",
			"DISPATCH_TEST_POOL_BUDGET",
			"DISPATCH_TEST_HORIZON_STALL_AFTER",
			"DISPATCH_TEST_HORIZON_WARN_EVERY",
		}
	}
	proc := startDispatchProcessWith(t, dbURL, options)
	logPath := filepath.Join(in.EvidenceDir, fmt.Sprintf("%s-%d.log", filepath.Base(binary), proc.port))
	t.Cleanup(func() {
		if err := os.MkdirAll(in.EvidenceDir, 0o755); err != nil {
			t.Errorf("create evidence directory: %v", err)
			return
		}
		if err := os.WriteFile(logPath, []byte(proc.Output.String()), 0o644); err != nil {
			t.Errorf("write %s: %v", logPath, err)
		}
	})
	proc.waitHealthy(t)
	return proc
}

func recoveryStopLocalDispatch(t *testing.T, proc *dispatchProcess, label string) {
	t.Helper()
	if proc == nil {
		return
	}
	select {
	case <-proc.Exited:
		return
	default:
	}
	proc.Terminate(t)
	proc.WaitExit(t, "stop "+label)
}

func recoveryCreateIssue(t *testing.T, client *http.Client, baseURL string, in recoveryInputs, project, title, parent string, labels []string, idemKey, preferMode, ua string) (httpAnswer, []string, identifierTimeWindow, string) {
	t.Helper()
	payload := map[string]any{
		"project": project,
		"title":   title,
		"spec":    "# Recovery spec\n\nExercise seed.\n",
		"force":   true,
	}
	if parent != "" {
		payload["parent"] = parent
	}
	if len(labels) > 0 {
		payload["labels"] = labels
	}
	body := recoveryJSON(t, payload)
	headers := recoveryHeaders(in, false, idemKey, preferMode, ua)
	ans, te, win := recoverySend(t, client, baseURL, http.MethodPost, "/api/v1/issues", body, headers)
	if ans.status != http.StatusCreated {
		t.Fatalf("create issue (%s): status=%d body_len=%d body_sha256=%s", ua, ans.status, len(ans.body), recoverySHA256Bytes(ans.body))
	}
	var out struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Key == "" {
		t.Fatalf("decode created issue (%s): err=%v body_len=%d", ua, err, len(ans.body))
	}
	return ans, te, win, out.Key
}

func recoveryCreateAsk(t *testing.T, client *http.Client, baseURL string, in recoveryInputs, issueKey, question, ua string) string {
	t.Helper()
	body := recoveryJSON(t, map[string]any{"question": question})
	headers := recoveryHeaders(in, false, "", idRefRecoveryPreferNone, ua)
	ans, _, _ := recoverySend(t, client, baseURL, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", body, headers)
	if ans.status != http.StatusCreated {
		t.Fatalf("create ask (%s): status=%d body=%s", ua, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("decode created ask (%s): err=%v body=%s", ua, err, string(ans.body))
	}
	return out.ID
}

func recoveryFollowAsk(t *testing.T, client *http.Client, baseURL string, in recoveryInputs, askID, sessionID, ua string) {
	t.Helper()
	headers := recoveryHeaders(in, false, "", idRefRecoveryPreferNone, ua)
	ans, _, _ := recoverySend(t, client, baseURL, http.MethodPut, "/api/v1/asks/"+askID+"/followers/"+sessionID, "", headers)
	if ans.status != http.StatusNoContent {
		t.Fatalf("follow ask %s/%s (%s): status=%d body=%s", askID, sessionID, ua, ans.status, string(ans.body))
	}
}

func recoveryCreateComment(t *testing.T, client *http.Client, baseURL string, in recoveryInputs, issueKey, text, idemKey, preferMode, ua string) (httpAnswer, []string, identifierTimeWindow, string) {
	t.Helper()
	body := recoveryJSON(t, map[string]any{"body": text})
	headers := recoveryHeaders(in, false, idemKey, preferMode, ua)
	ans, te, win := recoverySend(t, client, baseURL, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", body, headers)
	if ans.status != http.StatusCreated {
		t.Fatalf("create comment (%s): status=%d body=%s", ua, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("decode created comment (%s): err=%v body=%s", ua, err, string(ans.body))
	}
	return ans, te, win, out.ID
}

func recoverySeedAbandonedStatusChange(
	t *testing.T,
	pool *pgxpool.Pool,
	binary string,
	dbURL string,
	in recoveryInputs,
	writerRole, parentKey, childKey, idemKey, firstPrefer string,
) recoverySeededKey {
	t.Helper()
	ctx := context.Background()
	var initChildStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM issues WHERE key = $1`, childKey).Scan(&initChildStatus); err != nil {
		t.Fatalf("%s read initial child status %s: %v", writerRole, childKey, err)
	}
	path := "/api/v1/issues/" + parentKey + "/status-change"
	body := recoveryJSON(t, map[string]any{
		"status":           "in_progress",
		"include_children": true,
		"actor":            map[string]string{"kind": "session", "id": idRefRecoverySession},
	})

	// A dedicated process runs the status-change call so SIGKILL abandons it after step 1
	// commits without draining or closing the main seeding process.
	aux := recoveryStartLocalDispatch(t, dbURL, binary, in, true)
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s begin child lock tx: %v", writerRole, err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `SELECT 1 FROM issues WHERE key = $1 FOR UPDATE`, childKey); err != nil {
		t.Fatalf("%s lock child %s: %v", writerRole, childKey, err)
	}

	headers := recoveryHeaders(in, true, idemKey, firstPrefer, "rec-seed-abandoned-"+writerRole)
	headers.Set("Content-Type", "application/json")
	answered := make(chan httpAnswer, 1)
	go func() {
		ans, sendErr := aux.trySend(http.MethodPost, path, body, headers)
		if sendErr == nil {
			answered <- ans
		}
	}()

	blockedPID := famKeyedWaitPatchQueuedBehind(t, pool, holder, answered)

	var stepCount int
	var parentStatus string
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM request_key_steps WHERE idempotency_key = $1`, idemKey).Scan(&stepCount); err != nil {
		t.Fatalf("%s count abandoned steps: %v", writerRole, err)
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM issues WHERE key = $1`, parentKey).Scan(&parentStatus); err != nil {
		t.Fatalf("%s read parent status: %v", writerRole, err)
	}
	if stepCount < 1 || parentStatus != "in_progress" {
		t.Fatalf("%s expected step 1 committed before SIGKILL (steps=%d parentStatus=%q)", writerRole, stepCount, parentStatus)
	}

	if err := aux.Cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("%s SIGKILL aux process: %v", writerRole, err)
	}
	<-aux.Exited
	// Terminate the dead process's Postgres backend before releasing the row lock so step 2
	// stays uncommitted for R to resume.
	_, _ = pool.Exec(ctx, `SELECT pg_terminate_backend($1)`, blockedPID)
	testwait.Until(t, "killed aux backend to exit", func() (int, bool) {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE pid = $1`, blockedPID).Scan(&n); err != nil {
			return 1, false
		}
		return n, n == 0
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("%s rollback child lock: %v", writerRole, err)
	}

	login := famKeyedKeyLogin(t, pool, idemKey)
	if _, err := pool.Exec(ctx, `
		UPDATE request_keys SET leased_at = now() - interval '5 minutes'
		WHERE login = $1 AND idempotency_key = $2 AND status IS NULL
	`, login, idemKey); err != nil {
		t.Fatalf("%s age abandoned lease: %v", writerRole, err)
	}

	var childStatus string
	var keyStatus *int
	if err := pool.QueryRow(ctx, `SELECT status FROM issues WHERE key = $1`, childKey).Scan(&childStatus); err != nil {
		t.Fatalf("%s verify child status: %v", writerRole, err)
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM request_keys WHERE login = $1 AND idempotency_key = $2`, login, idemKey).Scan(&keyStatus); err != nil {
		t.Fatalf("%s verify key status: %v", writerRole, err)
	}
	if childStatus != initChildStatus || keyStatus != nil {
		t.Fatalf("%s abandoned seed invalid: childStatus=%q want %q keyStatus=%v", writerRole, childStatus, initChildStatus, keyStatus)
	}

	return recoverySeededKey{
		ID:                 writerRole + "-resumed-status-change",
		WriterRole:         writerRole,
		OutcomeKind:        "resumed-status-change",
		FirstPrefer:        firstPrefer,
		Method:             http.MethodPost,
		Path:               path,
		Body:               body,
		Key:                idemKey,
		Login:              login,
		UseAgentToken:      true,
		ExpectStatusChange: true,
		Stored:             recoveryReadStoredKey(t, pool, login, idemKey),
		RowDigestBefore:    famKeyedKeyRowDigest(t, pool, login, idemKey, true),
		ParentKey:          parentKey,
		ChildKey:           childKey,
		ChildInitialStatus: initChildStatus,
	}
}

func recoverySeedArchSource(t *testing.T, pool *pgxpool.Pool, project, repo string) {
	t.Helper()
	// Insert disabled so background architecture tickers never write between replay snapshots;
	// manual POST /api/v1/projects/{key}/architecture-sources/sync still imports every project row.
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
		VALUES ($1, $2, 'main', false, 1, $3)
		ON CONFLICT (project_key, repo) DO NOTHING
	`, project, repo, `{"kind":"user","id":"`+idRefRecoveryPersonLogin+`"}`); err != nil {
		t.Fatalf("seed architecture_sources (%s, %s): %v", project, repo, err)
	}
}

func recoveryReadLogLines(t *testing.T, path string, offset int) ([]string, int) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read recovery log %s: %v", path, err)
	}
	if offset > len(raw) {
		offset = 0
	}
	parsed, err := parseDispatchLogOutput(raw[offset:])
	if err != nil {
		t.Fatalf("parse recovery log slice: %v", err)
	}
	return parsed.AllLines, len(raw)
}

func recoveryReadIdentitySnapshot(t *testing.T, pool *pgxpool.Pool, loneCRIssueKey, loneCRArtifactID string) map[string]string {
	t.Helper()
	ctx := context.Background()
	out := map[string]string{}
	var labels []string
	if err := pool.QueryRow(ctx, `SELECT labels FROM issues WHERE key = $1`, loneCRIssueKey).Scan(&labels); err != nil {
		t.Fatalf("read lone-CR issue labels %s: %v", loneCRIssueKey, err)
	}
	rawLabels, _ := json.Marshal(labels)
	out["issues.labels:"+loneCRIssueKey] = recoverySHA256Bytes(rawLabels)

	var artName, artSlug string
	if err := pool.QueryRow(ctx, `SELECT name, slug FROM artifacts WHERE id = $1::uuid`, loneCRArtifactID).Scan(&artName, &artSlug); err != nil {
		t.Fatalf("read lone-CR artifact %s: %v", loneCRArtifactID, err)
	}
	out["artifacts.name:"+loneCRArtifactID] = recoverySHA256Bytes([]byte(artName))
	out["artifacts.slug:"+loneCRArtifactID] = recoverySHA256Bytes([]byte(artSlug))
	return out
}

func recoveryStartSidecarAndCheckVersions(t *testing.T, dbURL string, in recoveryInputs, client *http.Client) (versionsRC int, versionsOut string, health dispatchHealthzSnapshot, sidecarStarts int) {
	t.Helper()
	envPath := filepath.Join(in.CoordDir, "db.env")
	startPath := filepath.Join(in.CoordDir, "start-recovery")
	donePath := filepath.Join(in.CoordDir, "done")
	stoppedPath := filepath.Join(in.CoordDir, "recovery-stopped")
	rcPath := filepath.Join(in.CoordDir, "recovery-versions.rc")
	outPath := filepath.Join(in.CoordDir, "recovery-versions.out")
	startsPath := filepath.Join(in.CoordDir, "recovery-starts")

	// Registered after storetest.Empty so t.Cleanup stops R before dropping the database.
	t.Cleanup(func() {
		_ = os.WriteFile(donePath, []byte("done\n"), 0o644)
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(stoppedPath); err == nil {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	})

	for _, value := range []string{dbURL, in.SigningKey, in.AgentToken} {
		if strings.ContainsAny(value, "\r\n") {
			t.Fatalf("a %s setting holds a line break", in.targetLabel())
		}
	}
	// The sidecar exports each row verbatim instead of sourcing the file, so no value is parsed by a shell.
	dbEnv := "DATABASE_URL=" + dbURL + "\nDISPATCH_SIGNING_KEY=" + in.SigningKey + "\nDISPATCH_AGENT_TOKEN=" + in.AgentToken + "\n"
	if err := os.WriteFile(envPath, []byte(dbEnv), 0o644); err != nil {
		t.Fatalf("write %s: %v", envPath, err)
	}
	if err := os.WriteFile(startPath, []byte("start\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", startPath, err)
	}

	rcRaw := testwait.Until(t, "recovery-dispatch versions exit code", func() (string, bool) {
		b, err := os.ReadFile(rcPath)
		if err != nil {
			return "", false
		}
		s := strings.TrimSpace(string(b))
		return s, s != ""
	})
	var err error
	versionsRC, err = strconv.Atoi(rcRaw)
	if err != nil {
		t.Fatalf("parse %s=%q: %v", rcPath, rcRaw, err)
	}
	if b, readErr := os.ReadFile(outPath); readErr == nil {
		versionsOut = string(b)
	}
	if b, readErr := os.ReadFile(startsPath); readErr == nil {
		sidecarStarts = len(strings.Fields(string(b)))
	}
	if err := recoveryCheckVersionsExit(versionsRC, versionsOut); err != nil {
		t.Fatalf("%s versions gate failed: %v", in.targetLabel(), err)
	}

	health = testwait.Until(t, in.targetLabel()+" /healthz ready", func() (dispatchHealthzSnapshot, bool) {
		resp, requestErr := client.Get(in.URL + "/healthz")
		if requestErr != nil {
			return dispatchHealthzSnapshot{}, false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return dispatchHealthzSnapshot{}, false
		}
		body, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			return dispatchHealthzSnapshot{}, false
		}
		snap, parseErr := parseDispatchHealthz(body)
		if parseErr != nil {
			return dispatchHealthzSnapshot{}, false
		}
		return snap, true
	})
	if !health.OK || !health.DB || !health.IdempotencyKeys {
		t.Fatalf("%s /healthz unhealthy: %+v", in.targetLabel(), health)
	}
	if health.Commit != in.Commit {
		t.Fatalf("%s /healthz commit=%q, want %q", in.targetLabel(), health.Commit, in.Commit)
	}
	return versionsRC, versionsOut, health, sidecarStarts
}

func TestIdentifierRefusalsRecoveryLive(t *testing.T) {
	in := loadRecoveryInputs(t)
	if in.Banner != "" {
		t.Logf("ROLE=%s NOTICE: %s", in.Role, in.Banner)
	}

	dispatchSlots.reserve(t, 2)

	dbURL := storetest.Empty(t)
	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		t.Fatalf("open pgxpool on isolated recovery database: %v", err)
	}
	t.Cleanup(pool.Close)
	// W, H and the image each skip a duty pass whose lease another session holds, so holding the
	// leases keeps their background passes out of every before/after effect snapshot.
	dbStack := &identifierRoleStack{Role: in.targetLabel(), DatabaseURL: dbURL, Pool: pool, Rig: &identifierSharedRig{}, natsDisabled: true}
	dbStack.holdIdleDuties(t)

	client := &http.Client{
		Transport:     &http.Transport{DisableCompression: true},
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	t.Cleanup(func() { client.Transport.(*http.Transport).CloseIdleConnections() })

	report := recoveryEvidenceReport{
		Role:                in.Role,
		TargetLabel:         in.targetLabel(),
		RehearsalNotice:     in.Banner,
		RecoveryImage:       in.Image,
		RecoveryIndexDigest: in.IndexDigest,
		RecoveryCommit:      in.Commit,
		WarningCommit:       in.WarningSHA,
		HeadCommit:          in.HeadSHA,
		StorageDigests:      map[string]string{},
	}
	var rawCaptures []recoveryRawCapture
	recordExchange := func(rec recoveryRequestRecord, reqHeaders http.Header, reqBody string, ans httpAnswer, win identifierTimeWindow) {
		rec.TargetRole = in.targetLabel()
		rec.RehearsalNotice = in.Banner
		report.Records = append(report.Records, rec)
		rawCaptures = append(rawCaptures, recoveryRawCapture{
			Label:           rec.Label,
			Phase:           rec.Phase,
			TargetRole:      in.targetLabel(),
			RehearsalNotice: in.Banner,
			Method:          rec.Method,
			Path:            rec.Path,
			RequestHeaders:  famKeyedCloneHeaders(reqHeaders),
			RequestBodyB64:  base64.StdEncoding.EncodeToString([]byte(reqBody)),
			ResponseStatus:  ans.status,
			ResponseHeaders: famKeyedCloneHeaders(ans.header),
			ResponseBodyB64: base64.StdEncoding.EncodeToString(ans.body),
			ResponseBodySHA: recoverySHA256Bytes(ans.body),
			ResponseBodyLen: len(ans.body),
			ResponseTrailLF: bytes.HasSuffix(ans.body, []byte{'\n'}),
			WindowStart:     win.Start,
			WindowEnd:       win.End,
		})
	}
	t.Cleanup(func() {
		_ = os.MkdirAll(in.EvidenceDir, 0o755)
		if encoded, mErr := json.MarshalIndent(report, "", "  "); mErr == nil {
			_ = os.WriteFile(filepath.Join(in.EvidenceDir, "recovery-exercise-report.json"), append(encoded, '\n'), 0o644)
		}
		if encoded, mErr := json.MarshalIndent(rawCaptures, "", "  "); mErr == nil {
			_ = os.WriteFile(filepath.Join(in.EvidenceDir, "recovery-raw-exchanges.json"), append(encoded, '\n'), 0o644)
		}
		recoveryDumpRequestKeysEvidence(t, pool, filepath.Join(in.EvidenceDir, "recovery-request-keys.json"), in)
	})

	const (
		wLoneCRLabelLeft  = "RCVWLBLAA"
		wLoneCRLabelRight = "RCVWLBLBB"
		wLoneCRDocLeft    = "RCVWDOCAA"
		wLoneCRDocRight   = "RCVWDOCBB"
		rLoneCRLabelLeft  = "RCVRLBLAA"
		rLoneCRLabelRight = "RCVRLBLBB"
	)
	wLoneCRLabel := wLoneCRLabelLeft + "\r" + wLoneCRLabelRight
	wLoneCRDocName := wLoneCRDocLeft + "\r" + wLoneCRDocRight + ".md"
	rLoneCRLabel := rLoneCRLabelLeft + "\r" + rLoneCRLabelRight

	var (
		wSeeds           []recoverySeededKey
		hSeeds           []recoverySeededKey
		wLoneCRIssueKey  string
		wLoneCRDocID     string
		wKeyDigestsAfter map[string]string
		identityAfterW   map[string]string
		allKeysAfterH    map[string]string
		abandonedKeys    = map[string]bool{}
	)

	if !t.Run("phase-1-seed-w", func(t *testing.T) {
		wProc := recoveryStartLocalDispatch(t, dbURL, in.WarningBin, in, false)
		defer recoveryStopLocalDispatch(t, wProc, "W")
		wHealth := verifyDispatchProcessHealth(t, "W", wProc, in.WarningSHA)
		t.Logf("W ready: commit=%s schema_version=%d", wHealth.Commit, wHealth.SchemaVersion)

		projAns, _, _ := recoverySend(t, client, wProc.url(""), http.MethodPost, "/api/v1/projects",
			recoveryJSON(t, map[string]any{"key": idRefRecoveryProject, "name": "Recovery", "default_assignee": idRefRecoveryPersonLogin}),
			recoveryHeaders(in, false, "", idRefRecoveryPreferNone, "rec-w-project"))
		if projAns.status != http.StatusCreated {
			t.Fatalf("W create project: status=%d body=%s", projAns.status, string(projAns.body))
		}
		recoverySeedArchSource(t, pool, idRefRecoveryProject, "acme/recovery-arch")

		wObjKey := "rec-w-object-lone-cr"
		wObjAns, _, _, issueKey := recoveryCreateIssue(t, client, wProc.url(""), in, idRefRecoveryProject, "W seeded lone-CR object", "", []string{wLoneCRLabel}, wObjKey, idRefRecoveryPreferNone, "rec-w-obj")
		wLoneCRIssueKey = issueKey
		wObjLogin := famKeyedKeyLogin(t, pool, wObjKey)
		wSeeds = append(wSeeds, recoverySeededKey{
			ID:              "w-object-lone-cr",
			WriterRole:      "W",
			OutcomeKind:     "object",
			FirstPrefer:     idRefRecoveryPreferNone,
			Method:          http.MethodPost,
			Path:            "/api/v1/issues",
			Body:            recoveryJSON(t, map[string]any{"project": idRefRecoveryProject, "title": "W seeded lone-CR object", "spec": "# Recovery spec\n\nExercise seed.\n", "force": true, "labels": []string{wLoneCRLabel}}),
			Key:             wObjKey,
			Login:           wObjLogin,
			ExpectBodyExact: true,
			HasLoneCR:       true,
			SideTokens:      []identifierSideTokenPair{{FieldID: "labels[]", Left: wLoneCRLabelLeft, Right: wLoneCRLabelRight}},
			FirstAnswer:     wObjAns,
			Stored:          recoveryReadStoredKey(t, pool, wObjLogin, wObjKey),
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, wObjLogin, wObjKey, true),
			IssueKey:        issueKey,
		})

		wAskID := recoveryCreateAsk(t, client, wProc.url(""), in, wLoneCRIssueKey, "W seeded 204 ask", "rec-w-ask")
		const wFollowerSess = "rec-w-follower-204"
		recoveryFollowAsk(t, client, wProc.url(""), in, wAskID, wFollowerSess, "rec-w-follow")
		w204Path := "/api/v2/asks/" + wAskID + "/followers/" + wFollowerSess
		w204Key := "rec-w-204"
		w204Ans, _, _ := recoverySend(t, client, wProc.url(""), http.MethodDelete, w204Path, "",
			recoveryHeaders(in, false, w204Key, idRefRecoveryPreferNone, "rec-w-204"))
		if w204Ans.status != http.StatusNoContent {
			t.Fatalf("W seed 204: status=%d body=%s", w204Ans.status, string(w204Ans.body))
		}
		w204Login := famKeyedKeyLogin(t, pool, w204Key)
		wSeeds = append(wSeeds, recoverySeededKey{
			ID:              "w-204",
			WriterRole:      "W",
			OutcomeKind:     "204",
			FirstPrefer:     idRefRecoveryPreferNone,
			Method:          http.MethodDelete,
			Path:            w204Path,
			Key:             w204Key,
			Login:           w204Login,
			ExpectBodyExact: true,
			FirstAnswer:     w204Ans,
			Stored:          recoveryReadStoredKey(t, pool, w204Login, w204Key),
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, w204Login, w204Key, true),
		})

		wArrPath := "/api/v1/projects/" + idRefRecoveryProject + "/architecture-sources/sync"
		wArrKey := "rec-w-array"
		wArrAns, _, _ := recoverySend(t, client, wProc.url(""), http.MethodPost, wArrPath, "",
			recoveryHeaders(in, false, wArrKey, idRefRecoveryPreferNone, "rec-w-array"))
		if wArrAns.status != http.StatusOK || !bytes.HasPrefix(bytes.TrimSpace(wArrAns.body), []byte("[")) {
			t.Fatalf("W seed array: status=%d body=%s", wArrAns.status, string(wArrAns.body))
		}
		wArrLogin := famKeyedKeyLogin(t, pool, wArrKey)
		wSeeds = append(wSeeds, recoverySeededKey{
			ID:              "w-array",
			WriterRole:      "W",
			OutcomeKind:     "array",
			FirstPrefer:     idRefRecoveryPreferNone,
			Method:          http.MethodPost,
			Path:            wArrPath,
			Key:             wArrKey,
			Login:           wArrLogin,
			ExpectBodyExact: true,
			FirstAnswer:     wArrAns,
			Stored:          recoveryReadStoredKey(t, pool, wArrLogin, wArrKey),
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, wArrLogin, wArrKey, true),
		})

		wUpPath := "/api/v1/issues/" + wLoneCRIssueKey + "/artifacts"
		wUpBody := recoveryJSON(t, map[string]any{"name": wLoneCRDocName, "content": "# W legacy doc\n\nStored with lone CR name.\n"})
		wUpKey := "rec-w-recovery-upload"
		wUpAns, _, _ := recoverySend(t, client, wProc.url(""), http.MethodPost, wUpPath, wUpBody,
			recoveryHeaders(in, false, wUpKey, idRefRecoveryPreferNone, "rec-w-upload"))
		if wUpAns.status != http.StatusCreated {
			t.Fatalf("W seed lone-CR upload: status=%d body_len=%d body_sha256=%s", wUpAns.status, len(wUpAns.body), recoverySHA256Bytes(wUpAns.body))
		}
		var upDecoded struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		if err := json.Unmarshal(wUpAns.body, &upDecoded); err != nil || upDecoded.Artifact.ID == "" {
			t.Fatalf("decode W upload: err=%v body_len=%d", err, len(wUpAns.body))
		}
		wLoneCRDocID = upDecoded.Artifact.ID
		wUpLogin := famKeyedKeyLogin(t, pool, wUpKey)
		famKeyedRequireRecoveryNotNull(t, pool, "w-recovery-upload", wUpLogin, wUpKey)
		wSeeds = append(wSeeds, recoverySeededKey{
			ID:              "w-recovery-upload",
			WriterRole:      "W",
			OutcomeKind:     "recovery",
			FirstPrefer:     idRefRecoveryPreferNone,
			Method:          http.MethodPost,
			Path:            wUpPath,
			Body:            wUpBody,
			Key:             wUpKey,
			Login:           wUpLogin,
			ExpectBodyExact: true,
			HasLoneCR:       true,
			SideTokens:      []identifierSideTokenPair{{FieldID: "name", Left: wLoneCRDocLeft, Right: wLoneCRDocRight}},
			FirstAnswer:     wUpAns,
			Stored:          recoveryReadStoredKey(t, pool, wUpLogin, wUpKey),
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, wUpLogin, wUpKey, true),
			ArtifactID:      wLoneCRDocID,
		})

		wCmtKey := "rec-w-recovery-comment"
		wCmtAns, _, _, wCmtID := recoveryCreateComment(t, client, wProc.url(""), in, wLoneCRIssueKey, "W seeded comment initial.", wCmtKey, idRefRecoveryPreferNone, "rec-w-cmt")
		wCmtLogin := famKeyedKeyLogin(t, pool, wCmtKey)
		famKeyedRequireRecoveryNotNull(t, pool, "w-recovery-comment", wCmtLogin, wCmtKey)
		wSeeds = append(wSeeds, recoverySeededKey{
			ID:               "w-recovery-comment",
			WriterRole:       "W",
			OutcomeKind:      "recovery",
			FirstPrefer:      idRefRecoveryPreferNone,
			Method:           http.MethodPost,
			Path:             "/api/v1/issues/" + wLoneCRIssueKey + "/comments",
			Body:             recoveryJSON(t, map[string]any{"body": "W seeded comment initial."}),
			Key:              wCmtKey,
			Login:            wCmtLogin,
			UseHReference:    true,
			ExpectRereadBody: "W seeded comment after later edit.",
			FirstAnswer:      wCmtAns,
			Stored:           recoveryReadStoredKey(t, pool, wCmtLogin, wCmtKey),
			RowDigestBefore:  famKeyedKeyRowDigest(t, pool, wCmtLogin, wCmtKey, true),
			CommentID:        wCmtID,
		})

		wEditPath := "/api/v1/comments/" + wCmtID
		wEditBody := recoveryJSON(t, map[string]any{"body": "W seeded comment keyed edit."})
		wEditKey := "rec-w-reread-comment"
		wEditAns, _, _ := recoverySend(t, client, wProc.url(""), http.MethodPatch, wEditPath, wEditBody,
			recoveryHeaders(in, false, wEditKey, idRefRecoveryPreferNone, "rec-w-edit"))
		if wEditAns.status != http.StatusOK {
			t.Fatalf("W keyed comment edit: status=%d body=%s", wEditAns.status, string(wEditAns.body))
		}
		wLaterAns, _, _ := recoverySend(t, client, wProc.url(""), http.MethodPatch, wEditPath,
			recoveryJSON(t, map[string]any{"body": "W seeded comment after later edit."}),
			recoveryHeaders(in, false, "", idRefRecoveryPreferNone, "rec-w-edit-later"))
		if wLaterAns.status != http.StatusOK {
			t.Fatalf("W later unkeyed comment edit: status=%d body=%s", wLaterAns.status, string(wLaterAns.body))
		}
		wEditLogin := famKeyedKeyLogin(t, pool, wEditKey)
		wSeeds = append(wSeeds, recoverySeededKey{
			ID:               "w-reread-comment",
			WriterRole:       "W",
			OutcomeKind:      "re-read",
			FirstPrefer:      idRefRecoveryPreferNone,
			Method:           http.MethodPatch,
			Path:             wEditPath,
			Body:             wEditBody,
			Key:              wEditKey,
			Login:            wEditLogin,
			UseHReference:    true,
			ExpectRereadBody: "W seeded comment after later edit.",
			FirstAnswer:      wEditAns,
			Stored:           recoveryReadStoredKey(t, pool, wEditLogin, wEditKey),
			RowDigestBefore:  famKeyedKeyRowDigest(t, pool, wEditLogin, wEditKey, true),
			CommentID:        wCmtID,
		})

		_, _, _, wParent := recoveryCreateIssue(t, client, wProc.url(""), in, idRefRecoveryProject, "W resumed status-change parent", "", nil, "", idRefRecoveryPreferNone, "rec-w-sc-parent")
		_, _, _, wChild := recoveryCreateIssue(t, client, wProc.url(""), in, idRefRecoveryProject, "W resumed status-change child", wParent, nil, "", idRefRecoveryPreferNone, "rec-w-sc-child")
		wResumed := recoverySeedAbandonedStatusChange(t, pool, in.WarningBin, dbURL, in, "W", wParent, wChild, "rec-w-resumed-status-change", idRefRecoveryPreferNone)
		wSeeds = append(wSeeds, wResumed)
		abandonedKeys[wResumed.Login+"|"+wResumed.Key] = true

		wKeyDigestsAfter = recoverySnapshotAllKeys(t, pool)
		identityAfterW = recoveryReadIdentitySnapshot(t, pool, wLoneCRIssueKey, wLoneCRDocID)
		maps.Copy(report.StorageDigests, identityAfterW)
	}) {
		return
	}

	if !t.Run("phase-2-migrate-and-seed-h", func(t *testing.T) {
		hProc := recoveryStartLocalDispatch(t, dbURL, in.HeadBin, in, false)
		defer recoveryStopLocalDispatch(t, hProc, "H")
		hHealth := verifyDispatchProcessHealth(t, "H", hProc, in.HeadSHA)
		t.Logf("H ready: commit=%s schema_version=%d", hHealth.Commit, hHealth.SchemaVersion)

		afterHMigKeys := recoverySnapshotAllKeys(t, pool)
		for k, want := range wKeyDigestsAfter {
			if got := afterHMigKeys[k]; got != want {
				t.Fatalf("H migration altered W request_keys row %s: got=%s want=%s", k, got, want)
			}
		}
		for k, want := range identityAfterW {
			got := recoveryReadIdentitySnapshot(t, pool, wLoneCRIssueKey, wLoneCRDocID)[k]
			if got != want {
				t.Fatalf("H migration altered W stored identifier %s: got=%s want=%s", k, got, want)
			}
		}

		var hBaseIssue string
		for _, pref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip} {
			key := "rec-h-object-" + pref
			title := "H written object " + pref
			ans, _, _, issueKey := recoveryCreateIssue(t, client, hProc.url(""), in, idRefRecoveryProject, title, "", []string{"clean-" + pref}, key, pref, "rec-h-obj-"+pref)
			if hBaseIssue == "" {
				hBaseIssue = issueKey
			}
			login := famKeyedKeyLogin(t, pool, key)
			hSeeds = append(hSeeds, recoverySeededKey{
				ID:              "h-object-" + pref,
				WriterRole:      "H",
				OutcomeKind:     "object",
				FirstPrefer:     pref,
				Method:          http.MethodPost,
				Path:            "/api/v1/issues",
				Body:            recoveryJSON(t, map[string]any{"project": idRefRecoveryProject, "title": title, "spec": "# Recovery spec\n\nExercise seed.\n", "force": true, "labels": []string{"clean-" + pref}}),
				Key:             key,
				Login:           login,
				ExpectBodyExact: true,
				FirstAnswer:     ans,
				Stored:          recoveryReadStoredKey(t, pool, login, key),
				RowDigestBefore: famKeyedKeyRowDigest(t, pool, login, key, true),
				IssueKey:        issueKey,
			})
		}

		hAskID := recoveryCreateAsk(t, client, hProc.url(""), in, hBaseIssue, "H written 204 ask", "rec-h-ask")
		for _, pref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip} {
			sess := "rec-h-follower-" + pref
			recoveryFollowAsk(t, client, hProc.url(""), in, hAskID, sess, "rec-h-follow-"+pref)
			path := "/api/v2/asks/" + hAskID + "/followers/" + sess
			key := "rec-h-204-" + pref
			ans, _, _ := recoverySend(t, client, hProc.url(""), http.MethodDelete, path, "",
				recoveryHeaders(in, false, key, pref, "rec-h-204-"+pref))
			wantFirst := http.StatusNoContent
			if recoveryWantsEnvelope(pref) {
				wantFirst = http.StatusOK
			}
			if ans.status != wantFirst {
				t.Fatalf("H seed 204 (%s): status=%d want=%d body=%s", pref, ans.status, wantFirst, string(ans.body))
			}
			login := famKeyedKeyLogin(t, pool, key)
			stored := recoveryReadStoredKey(t, pool, login, key)
			if stored.CanonicalHeader != http.StatusText(http.StatusNoContent) {
				t.Fatalf("H 204 (%s) stored canonical header=%q, want %q", pref, stored.CanonicalHeader, http.StatusText(http.StatusNoContent))
			}
			hSeeds = append(hSeeds, recoverySeededKey{
				ID:              "h-204-" + pref,
				WriterRole:      "H",
				OutcomeKind:     "204",
				FirstPrefer:     pref,
				Method:          http.MethodDelete,
				Path:            path,
				Key:             key,
				Login:           login,
				ExpectBodyExact: true,
				FirstAnswer:     ans,
				Stored:          stored,
				RowDigestBefore: famKeyedKeyRowDigest(t, pool, login, key, true),
			})
		}

		hArrPath := "/api/v1/projects/" + idRefRecoveryProject + "/architecture-sources/sync"
		for _, pref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip} {
			key := "rec-h-array-" + pref
			ans, _, _ := recoverySend(t, client, hProc.url(""), http.MethodPost, hArrPath, "",
				recoveryHeaders(in, false, key, pref, "rec-h-array-"+pref))
			if ans.status != http.StatusOK {
				t.Fatalf("H seed array (%s): status=%d body=%s", pref, ans.status, string(ans.body))
			}
			login := famKeyedKeyLogin(t, pool, key)
			stored := recoveryReadStoredKey(t, pool, login, key)
			if stored.CanonicalHeader != http.StatusText(http.StatusOK) {
				t.Fatalf("H array (%s) stored canonical header=%q, want %q", pref, stored.CanonicalHeader, http.StatusText(http.StatusOK))
			}
			hSeeds = append(hSeeds, recoverySeededKey{
				ID:              "h-array-" + pref,
				WriterRole:      "H",
				OutcomeKind:     "array",
				FirstPrefer:     pref,
				Method:          http.MethodPost,
				Path:            hArrPath,
				Key:             key,
				Login:           login,
				ExpectBodyExact: true,
				FirstAnswer:     ans,
				Stored:          stored,
				RowDigestBefore: famKeyedKeyRowDigest(t, pool, login, key, true),
			})
		}

		hUpPath := "/api/v1/issues/" + hBaseIssue + "/artifacts"
		hUpBody := recoveryJSON(t, map[string]any{"name": "h-recovery-doc.md", "content": "# H recovery doc\n\nStored by H.\n"})
		hUpKey := "rec-h-recovery-upload"
		hUpAns, _, _ := recoverySend(t, client, hProc.url(""), http.MethodPost, hUpPath, hUpBody,
			recoveryHeaders(in, false, hUpKey, idRefRecoveryPreferNone, "rec-h-upload"))
		if hUpAns.status != http.StatusCreated {
			t.Fatalf("H seed upload: status=%d body=%s", hUpAns.status, string(hUpAns.body))
		}
		hUpLogin := famKeyedKeyLogin(t, pool, hUpKey)
		famKeyedRequireRecoveryNotNull(t, pool, "h-recovery-upload", hUpLogin, hUpKey)
		hSeeds = append(hSeeds, recoverySeededKey{
			ID:              "h-recovery-upload",
			WriterRole:      "H",
			OutcomeKind:     "recovery",
			FirstPrefer:     idRefRecoveryPreferNone,
			Method:          http.MethodPost,
			Path:            hUpPath,
			Body:            hUpBody,
			Key:             hUpKey,
			Login:           hUpLogin,
			ExpectBodyExact: true,
			FirstAnswer:     hUpAns,
			Stored:          recoveryReadStoredKey(t, pool, hUpLogin, hUpKey),
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, hUpLogin, hUpKey, true),
		})

		hCmtKey := "rec-h-recovery-comment"
		hCmtAns, _, _, hCmtID := recoveryCreateComment(t, client, hProc.url(""), in, hBaseIssue, "H comment initial.", hCmtKey, idRefRecoveryPreferNone, "rec-h-cmt")
		hCmtLogin := famKeyedKeyLogin(t, pool, hCmtKey)
		famKeyedRequireRecoveryNotNull(t, pool, "h-recovery-comment", hCmtLogin, hCmtKey)
		hSeeds = append(hSeeds, recoverySeededKey{
			ID:               "h-recovery-comment",
			WriterRole:       "H",
			OutcomeKind:      "recovery",
			FirstPrefer:      idRefRecoveryPreferNone,
			Method:           http.MethodPost,
			Path:             "/api/v1/issues/" + hBaseIssue + "/comments",
			Body:             recoveryJSON(t, map[string]any{"body": "H comment initial."}),
			Key:              hCmtKey,
			Login:            hCmtLogin,
			UseHReference:    true,
			ExpectRereadBody: "H comment after later edit.",
			FirstAnswer:      hCmtAns,
			Stored:           recoveryReadStoredKey(t, pool, hCmtLogin, hCmtKey),
			RowDigestBefore:  famKeyedKeyRowDigest(t, pool, hCmtLogin, hCmtKey, true),
			CommentID:        hCmtID,
		})

		hEditPath := "/api/v1/comments/" + hCmtID
		hEditBody := recoveryJSON(t, map[string]any{"body": "H comment keyed edit."})
		hEditKey := "rec-h-reread-comment"
		hEditAns, _, _ := recoverySend(t, client, hProc.url(""), http.MethodPatch, hEditPath, hEditBody,
			recoveryHeaders(in, false, hEditKey, idRefRecoveryPreferNone, "rec-h-edit"))
		if hEditAns.status != http.StatusOK {
			t.Fatalf("H keyed comment edit: status=%d body=%s", hEditAns.status, string(hEditAns.body))
		}
		hLaterAns, _, _ := recoverySend(t, client, hProc.url(""), http.MethodPatch, hEditPath,
			recoveryJSON(t, map[string]any{"body": "H comment after later edit."}),
			recoveryHeaders(in, false, "", idRefRecoveryPreferNone, "rec-h-edit-later"))
		if hLaterAns.status != http.StatusOK {
			t.Fatalf("H later unkeyed comment edit: status=%d body=%s", hLaterAns.status, string(hLaterAns.body))
		}
		hEditLogin := famKeyedKeyLogin(t, pool, hEditKey)
		hSeeds = append(hSeeds, recoverySeededKey{
			ID:               "h-reread-comment",
			WriterRole:       "H",
			OutcomeKind:      "re-read",
			FirstPrefer:      idRefRecoveryPreferNone,
			Method:           http.MethodPatch,
			Path:             hEditPath,
			Body:             hEditBody,
			Key:              hEditKey,
			Login:            hEditLogin,
			UseHReference:    true,
			ExpectRereadBody: "H comment after later edit.",
			FirstAnswer:      hEditAns,
			Stored:           recoveryReadStoredKey(t, pool, hEditLogin, hEditKey),
			RowDigestBefore:  famKeyedKeyRowDigest(t, pool, hEditLogin, hEditKey, true),
			CommentID:        hCmtID,
		})

		_, _, _, hFinParent := recoveryCreateIssue(t, client, hProc.url(""), in, idRefRecoveryProject, "H finished status-change parent", "", nil, "", idRefRecoveryPreferNone, "rec-h-fsc-p")
		_, _, _, hFinChild := recoveryCreateIssue(t, client, hProc.url(""), in, idRefRecoveryProject, "H finished status-change child", hFinParent, nil, "", idRefRecoveryPreferNone, "rec-h-fsc-c")
		hFinPath := "/api/v1/issues/" + hFinParent + "/status-change"
		hFinBody := recoveryJSON(t, map[string]any{"status": "in_progress", "include_children": true, "actor": map[string]string{"kind": "session", "id": idRefRecoverySession}})
		hFinKey := "rec-h-status-change-finished"
		hFinAns, _, _ := recoverySend(t, client, hProc.url(""), http.MethodPost, hFinPath, hFinBody,
			recoveryHeaders(in, true, hFinKey, idRefRecoveryPreferNone, "rec-h-fsc"))
		if hFinAns.status != http.StatusOK {
			t.Fatalf("H finished status change: status=%d body=%s", hFinAns.status, string(hFinAns.body))
		}
		hFinLogin := famKeyedKeyLogin(t, pool, hFinKey)
		famKeyedRequireRecoveryNotNull(t, pool, "h-status-change-finished", hFinLogin, hFinKey)
		hSeeds = append(hSeeds, recoverySeededKey{
			ID:              "h-status-change-finished",
			WriterRole:      "H",
			OutcomeKind:     "recovery",
			FirstPrefer:     idRefRecoveryPreferNone,
			Method:          http.MethodPost,
			Path:            hFinPath,
			Body:            hFinBody,
			Key:             hFinKey,
			Login:           hFinLogin,
			UseAgentToken:   true,
			UseHReference:   true,
			FirstAnswer:     hFinAns,
			Stored:          recoveryReadStoredKey(t, pool, hFinLogin, hFinKey),
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, hFinLogin, hFinKey, true),
			ParentKey:       hFinParent,
			ChildKey:        hFinChild,
		})

		// Capture H's own replay of the clean recovery and re-read keys so R's replay is checked
		// byte-for-byte against the current-resource serialization of the migrated database.
		captureHRef := func(list []recoverySeededKey) {
			for i := range list {
				if !list[i].UseHReference {
					continue
				}
				refAns, _, _ := recoverySend(t, client, hProc.url(""), list[i].Method, list[i].Path, list[i].Body,
					recoveryHeaders(in, list[i].UseAgentToken, list[i].Key, idRefRecoveryPreferNone, "rec-h-ref-"+list[i].ID))
				if list[i].Stored.Status == nil || refAns.status != *list[i].Stored.Status {
					t.Fatalf("H reference replay %s: status=%d want %v body=%s", list[i].ID, refAns.status, list[i].Stored.Status, string(refAns.body))
				}
				list[i].HReference = &refAns
			}
		}
		captureHRef(wSeeds)
		captureHRef(hSeeds)

		_, _, _, hResParent := recoveryCreateIssue(t, client, hProc.url(""), in, idRefRecoveryProject, "H resumed status-change parent", "", nil, "", idRefRecoveryPreferNone, "rec-h-rsc-p")
		_, _, _, hResChild := recoveryCreateIssue(t, client, hProc.url(""), in, idRefRecoveryProject, "H resumed status-change child", hResParent, nil, "", idRefRecoveryPreferNone, "rec-h-rsc-c")
		hResumed := recoverySeedAbandonedStatusChange(t, pool, in.HeadBin, dbURL, in, "H", hResParent, hResChild, "rec-h-resumed-status-change", idRefRecoveryPreferNone)
		hSeeds = append(hSeeds, hResumed)
		abandonedKeys[hResumed.Login+"|"+hResumed.Key] = true

		allKeysAfterH = recoverySnapshotAllKeys(t, pool)
	}) {
		return
	}

	versionsRC, versionsOut, health, starts := recoveryStartSidecarAndCheckVersions(t, dbURL, in, client)
	report.VersionsExitCode = versionsRC
	report.VersionsOutputSHA256 = recoverySHA256Bytes([]byte(versionsOut))
	report.HealthzCommit = health.Commit
	report.HealthzSchemaVersion = health.SchemaVersion
	report.SidecarStarts = starts
	if starts != 1 {
		t.Errorf("%s sidecar started %d times, want 1", in.targetLabel(), starts)
	}
	t.Logf("%s ready: commit=%s schema_version=%d versions_rc=%d starts=%d", in.targetLabel(), health.Commit, health.SchemaVersion, versionsRC, starts)

	rLogPath := filepath.Join(in.CoordDir, "recovery-dispatch.log")

	var negSample struct {
		ready  bool
		stored recoveryStoredKey
		first  httpAnswer
		key    string
		prefer string
		ans    httpAnswer
		te     []string
		win    identifierTimeWindow
	}

	t.Run("phase-4-fresh-on-recovery", func(t *testing.T) {
		freshObjKey := "rec-r-fresh-object"
		before := recoveryCountTables(t, pool)
		freshObjAns, _, freshObjWin, freshIssueKey := recoveryCreateIssue(t, client, in.URL, in, idRefRecoveryProject, "R fresh object", "", []string{"plain-r"}, freshObjKey, idRefRecoveryPreferNone, "rec-r-fresh-obj")
		after := recoveryCountTables(t, pool)
		if after["issues"] != before["issues"]+1 || after["request_keys"] != before["request_keys"]+1 {
			t.Fatalf("fresh object write counts unexpected: before=%v after=%v", before, after)
		}
		freshObjLogin := famKeyedKeyLogin(t, pool, freshObjKey)
		freshObjStored := recoveryReadStoredKey(t, pool, freshObjLogin, freshObjKey)
		freshObjBody := recoveryJSON(t, map[string]any{"project": idRefRecoveryProject, "title": "R fresh object", "spec": "# Recovery spec\n\nExercise seed.\n", "force": true, "labels": []string{"plain-r"}})
		recordExchange(recoveryRequestRecord{
			Label: "r-fresh-object/write", Phase: "fresh-write", Method: http.MethodPost, Path: "/api/v1/issues",
			IdempotencyKey: freshObjKey, PreferMode: idRefRecoveryPreferNone, Status: freshObjAns.status, BodyLen: len(freshObjAns.body),
			BodyTrailingLF: bytes.HasSuffix(freshObjAns.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(freshObjAns.body),
			KeyEchoHeader: freshObjAns.header.Get(contracts.IdempotencyKeyHeader), CountsBefore: before, CountsAfter: after,
		}, recoveryHeaders(in, false, freshObjKey, idRefRecoveryPreferNone, "rec-r-fresh-obj"), freshObjBody, freshObjAns, freshObjWin)

		for _, pref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip, idRefRecoveryPreferMin} {
			label := "fresh-object-replay/" + pref
			rb := recoveryCaptureEffects(t, dbStack, "before "+label)
			reqHdr := recoveryHeaders(in, false, freshObjKey, pref, "rec-r-fresh-obj-rep-"+pref)
			ans, te, win := recoverySend(t, client, in.URL, http.MethodPost, "/api/v1/issues", freshObjBody, reqHdr)
			ra := recoveryCaptureEffects(t, dbStack, "after "+label)
			recoveryAssertNoEffect(t, label, rb, ra)
			comp, err := recoveryCheckStoredReplay("fresh-object-replay/"+pref, freshObjStored, freshObjAns, freshObjKey, pref, ans, te, win)
			if err != nil || !comp.Equal {
				t.Errorf("fresh-object-replay/%s mismatch: err=%v diffs=%v", pref, err, comp.Differences)
			}
			if !negSample.ready && pref == idRefRecoveryPreferNone {
				negSample.ready, negSample.stored, negSample.first, negSample.key, negSample.prefer, negSample.ans, negSample.te, negSample.win = true, freshObjStored, freshObjAns, freshObjKey, pref, ans, te, win
			}
			recordExchange(recoveryRequestRecord{
				Label: "r-fresh-object-replay/" + pref, Phase: "fresh-replay", Method: http.MethodPost, Path: "/api/v1/issues",
				IdempotencyKey: freshObjKey, PreferMode: pref, Status: ans.status, BodyLen: len(ans.body),
				BodyTrailingLF: bytes.HasSuffix(ans.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(ans.body),
				ReplayedHeader: ans.header.Get(contracts.IdempotencyReplayedHeader), KeyEchoHeader: ans.header.Get(contracts.IdempotencyKeyHeader),
				PrefApplied: ans.header.Get("Preference-Applied"), Vary: ans.header.Values("Vary"),
				ContentType: ans.header.Get("Content-Type"), ContentLength: ans.header.Get("Content-Length"),
				CountsBefore: rb.Counts, CountsAfter: ra.Counts,
				Comparison: &recoveryCompDigest{Equal: comp.Equal, Bindings: comp.Bindings, Differences: comp.Differences},
			}, reqHdr, freshObjBody, ans, win)
		}

		rAskID := recoveryCreateAsk(t, client, in.URL, in, freshIssueKey, "R fresh 204 ask", "rec-r-ask")
		for _, pref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip} {
			sess := "rec-r-unkeyed-204-" + pref
			bCnt := recoveryCountTables(t, pool)
			reqHdr := recoveryHeaders(in, false, "", pref, "rec-r-unkeyed-204-"+pref)
			uAns, _, uWin := recoverySend(t, client, in.URL, http.MethodPut, "/api/v1/asks/"+rAskID+"/followers/"+sess, "", reqHdr)
			aCnt := recoveryCountTables(t, pool)
			if aCnt["ask_followers"] != bCnt["ask_followers"]+1 || aCnt["request_keys"] != bCnt["request_keys"] {
				t.Errorf("unkeyed 204 (%s) counts unexpected: before=%v after=%v", pref, bCnt, aCnt)
			}
			if recoveryWantsEnvelope(pref) {
				if uAns.status != http.StatusOK || uAns.header.Get("Preference-Applied") != wbRecipientPreference || !bytes.HasSuffix(uAns.body, []byte{'\n'}) {
					t.Errorf("unkeyed 204 (%s) envelope mismatch: status=%d pref=%q trailingLF=%t", pref, uAns.status, uAns.header.Get("Preference-Applied"), bytes.HasSuffix(uAns.body, []byte{'\n'}))
				}
				decoded, err := decodeStrictJSON(uAns.body)
				env, ok := decoded.(map[string]any)
				if err != nil || !ok || env["value"] != nil {
					t.Errorf("unkeyed 204 (%s) expected {value:null,write_recipients:...}: err=%v", pref, err)
				} else if err := validateWriteRecipientsSchema(env["write_recipients"]); err != nil {
					t.Errorf("unkeyed 204 (%s) invalid write_recipients: %v", pref, err)
				}
			} else if uAns.status != http.StatusNoContent || len(uAns.body) != 0 || uAns.header.Get("Content-Type") != "" || uAns.header.Get("Preference-Applied") != "" {
				t.Errorf("unkeyed 204 (%s) bare mismatch: status=%d len=%d ct=%q", pref, uAns.status, len(uAns.body), uAns.header.Get("Content-Type"))
			}
			recordExchange(recoveryRequestRecord{
				Label: "r-unkeyed-204/" + pref, Phase: "fresh-unkeyed", Method: http.MethodPut, Path: "/api/v1/asks/" + rAskID + "/followers/" + sess,
				PreferMode: pref, Status: uAns.status, BodyLen: len(uAns.body),
				BodyTrailingLF: bytes.HasSuffix(uAns.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(uAns.body),
				PrefApplied: uAns.header.Get("Preference-Applied"), Vary: uAns.header.Values("Vary"),
				ContentType: uAns.header.Get("Content-Type"), ContentLength: uAns.header.Get("Content-Length"),
				CountsBefore: bCnt, CountsAfter: aCnt,
			}, reqHdr, "", uAns, uWin)
		}

		for _, firstPref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip} {
			sess := "rec-r-follower-" + firstPref
			recoveryFollowAsk(t, client, in.URL, in, rAskID, sess, "rec-r-follow-"+firstPref)
			path := "/api/v2/asks/" + rAskID + "/followers/" + sess
			key := "rec-r-fresh-204-" + firstPref
			bCnt := recoveryCountTables(t, pool)
			fHdr := recoveryHeaders(in, false, key, firstPref, "rec-r-fresh-204-"+firstPref)
			fAns, _, fWin := recoverySend(t, client, in.URL, http.MethodDelete, path, "", fHdr)
			aCnt := recoveryCountTables(t, pool)
			if aCnt["ask_followers"] != bCnt["ask_followers"]-1 || aCnt["request_keys"] != bCnt["request_keys"]+1 {
				t.Fatalf("fresh 204 (%s) write counts unexpected: before=%v after=%v", firstPref, bCnt, aCnt)
			}
			recordExchange(recoveryRequestRecord{
				Label: "r-fresh-204/" + firstPref + "/write", Phase: "fresh-write", Method: http.MethodDelete, Path: path,
				IdempotencyKey: key, PreferMode: firstPref, Status: fAns.status, BodyLen: len(fAns.body),
				BodyTrailingLF: bytes.HasSuffix(fAns.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(fAns.body),
				KeyEchoHeader: fAns.header.Get(contracts.IdempotencyKeyHeader), PrefApplied: fAns.header.Get("Preference-Applied"),
				Vary: fAns.header.Values("Vary"), CountsBefore: bCnt, CountsAfter: aCnt,
			}, fHdr, "", fAns, fWin)

			login := famKeyedKeyLogin(t, pool, key)
			stored := recoveryReadStoredKey(t, pool, login, key)
			for _, retryPref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferMin, idRefRecoveryPreferRecip} {
				label := "r-fresh-204/" + firstPref + "/retry-" + retryPref
				rb := recoveryCaptureEffects(t, dbStack, "before "+label)
				rHdr := recoveryHeaders(in, false, key, retryPref, "rec-r-fresh-204-rep-"+firstPref+"-"+retryPref)
				rAns, rTE, rWin := recoverySend(t, client, in.URL, http.MethodDelete, path, "", rHdr)
				ra := recoveryCaptureEffects(t, dbStack, "after "+label)
				recoveryAssertNoEffect(t, label, rb, ra)
				comp, err := recoveryCheckStoredReplay("r-fresh-204/"+firstPref+"/retry-"+retryPref, stored, fAns, key, retryPref, rAns, rTE, rWin)
				if err != nil || !comp.Equal {
					t.Errorf("r-fresh-204/%s/retry-%s mismatch: err=%v diffs=%v", firstPref, retryPref, err, comp.Differences)
				}
				recordExchange(recoveryRequestRecord{
					Label: "r-fresh-204/" + firstPref + "/retry-" + retryPref, Phase: "fresh-replay", Method: http.MethodDelete, Path: path,
					IdempotencyKey: key, PreferMode: retryPref, Status: rAns.status, BodyLen: len(rAns.body),
					BodyTrailingLF: bytes.HasSuffix(rAns.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(rAns.body),
					ReplayedHeader: rAns.header.Get(contracts.IdempotencyReplayedHeader), KeyEchoHeader: rAns.header.Get(contracts.IdempotencyKeyHeader),
					PrefApplied: rAns.header.Get("Preference-Applied"), Vary: rAns.header.Values("Vary"),
					ContentType: rAns.header.Get("Content-Type"), ContentLength: rAns.header.Get("Content-Length"),
					CountsBefore: rb.Counts, CountsAfter: ra.Counts,
					Comparison: &recoveryCompDigest{Equal: comp.Equal, Bindings: comp.Bindings, Differences: comp.Differences},
				}, rHdr, "", rAns, rWin)
			}
		}

		arrPath := "/api/v1/projects/" + idRefRecoveryProject + "/architecture-sources/sync"
		for _, firstPref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip} {
			key := "rec-r-fresh-array-" + firstPref
			bCnt := recoveryCountTables(t, pool)
			fHdr := recoveryHeaders(in, false, key, firstPref, "rec-r-fresh-arr-"+firstPref)
			fAns, _, fWin := recoverySend(t, client, in.URL, http.MethodPost, arrPath, "", fHdr)
			aCnt := recoveryCountTables(t, pool)
			if fAns.status != http.StatusOK || aCnt["request_keys"] != bCnt["request_keys"]+1 {
				t.Fatalf("fresh array (%s) unexpected: status=%d before=%v after=%v", firstPref, fAns.status, bCnt, aCnt)
			}
			recordExchange(recoveryRequestRecord{
				Label: "r-fresh-array/" + firstPref + "/write", Phase: "fresh-write", Method: http.MethodPost, Path: arrPath,
				IdempotencyKey: key, PreferMode: firstPref, Status: fAns.status, BodyLen: len(fAns.body),
				BodyTrailingLF: bytes.HasSuffix(fAns.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(fAns.body),
				KeyEchoHeader: fAns.header.Get(contracts.IdempotencyKeyHeader), PrefApplied: fAns.header.Get("Preference-Applied"),
				Vary: fAns.header.Values("Vary"), CountsBefore: bCnt, CountsAfter: aCnt,
			}, fHdr, "", fAns, fWin)

			login := famKeyedKeyLogin(t, pool, key)
			stored := recoveryReadStoredKey(t, pool, login, key)
			for _, retryPref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferMin, idRefRecoveryPreferRecip} {
				label := "r-fresh-array/" + firstPref + "/retry-" + retryPref
				rb := recoveryCaptureEffects(t, dbStack, "before "+label)
				rHdr := recoveryHeaders(in, false, key, retryPref, "rec-r-fresh-arr-rep-"+firstPref+"-"+retryPref)
				rAns, rTE, rWin := recoverySend(t, client, in.URL, http.MethodPost, arrPath, "", rHdr)
				ra := recoveryCaptureEffects(t, dbStack, "after "+label)
				recoveryAssertNoEffect(t, label, rb, ra)
				comp, err := recoveryCheckStoredReplay("r-fresh-array/"+firstPref+"/retry-"+retryPref, stored, fAns, key, retryPref, rAns, rTE, rWin)
				if err != nil || !comp.Equal {
					t.Errorf("r-fresh-array/%s/retry-%s mismatch: err=%v diffs=%v", firstPref, retryPref, err, comp.Differences)
				}
				recordExchange(recoveryRequestRecord{
					Label: "r-fresh-array/" + firstPref + "/retry-" + retryPref, Phase: "fresh-replay", Method: http.MethodPost, Path: arrPath,
					IdempotencyKey: key, PreferMode: retryPref, Status: rAns.status, BodyLen: len(rAns.body),
					BodyTrailingLF: bytes.HasSuffix(rAns.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(rAns.body),
					ReplayedHeader: rAns.header.Get(contracts.IdempotencyReplayedHeader), KeyEchoHeader: rAns.header.Get(contracts.IdempotencyKeyHeader),
					PrefApplied: rAns.header.Get("Preference-Applied"), Vary: rAns.header.Values("Vary"),
					ContentType: rAns.header.Get("Content-Type"), ContentLength: rAns.header.Get("Content-Length"),
					CountsBefore: rb.Counts, CountsAfter: ra.Counts,
					Comparison: &recoveryCompDigest{Equal: comp.Equal, Bindings: comp.Bindings, Differences: comp.Differences},
				}, rHdr, "", rAns, rWin)
			}
		}

		t.Run("warning-only-lone-cr-write", func(t *testing.T) {
			_, offset := recoveryReadLogLines(t, rLogPath, 0)
			ua := "rec-r-fresh-lone-cr-warn"
			warnKey := "rec-r-fresh-lone-cr"
			bCnt := recoveryCountTables(t, pool)
			ans, _, win, createdKey := recoveryCreateIssue(t, client, in.URL, in, idRefRecoveryProject, "R fresh lone-CR warning write", "", []string{rLoneCRLabel}, warnKey, idRefRecoveryPreferNone, ua)
			aCnt := recoveryCountTables(t, pool)
			if aCnt["issues"] != bCnt["issues"]+1 || aCnt["request_keys"] != bCnt["request_keys"]+1 {
				t.Fatalf("fresh lone-CR write counts unexpected: before=%v after=%v", bCnt, aCnt)
			}
			var storedLabels []string
			if err := pool.QueryRow(context.Background(), `SELECT labels FROM issues WHERE key = $1`, createdKey).Scan(&storedLabels); err != nil {
				t.Fatalf("read R stored lone-CR label: %v", err)
			}
			if !slices.Contains(storedLabels, rLoneCRLabel) {
				t.Fatalf("R did not store lone-CR label byte-for-byte on %s", createdKey)
			}
			_ = recoveryWaitLogContains(t, rLogPath, ua)
			lines, _ := recoveryReadLogLines(t, rLogPath, offset)
			parsed, err := parseDispatchLogOutput([]byte(strings.Join(lines, "\n")))
			if err != nil {
				t.Fatalf("parse R warning logs: %v", err)
			}
			if len(parsed.Warnings) != 1 {
				t.Errorf("R fresh lone-CR write logged %d warnings, want 1", len(parsed.Warnings))
			} else if parsed.Warnings[0].Route != "POST /api/v1/issues" || parsed.Warnings[0].Field != "labels" {
				t.Errorf("R warning route=%q field=%q, want POST /api/v1/issues labels", parsed.Warnings[0].Route, parsed.Warnings[0].Field)
			}
			leaks := scanDispatchLogLines(lines, identifierLeakScanConfig{
				CaseID: "r-fresh-lone-cr",
				Tokens: []identifierSideTokenPair{{FieldID: "labels[]", Left: rLoneCRLabelLeft, Right: rLoneCRLabelRight}},
			})
			if len(leaks) > 0 {
				t.Errorf("R warning log leaked lone-CR identifier: %s", formatLeakFindingsSummary(leaks))
			}
			reqBody := recoveryJSON(t, map[string]any{"project": idRefRecoveryProject, "title": "R fresh lone-CR warning write", "spec": "# Recovery spec\n\nExercise seed.\n", "force": true, "labels": []string{rLoneCRLabel}})
			recordExchange(recoveryRequestRecord{
				Label: "r-fresh-lone-cr-write", Phase: "warning-only-acceptance", Method: http.MethodPost, Path: "/api/v1/issues",
				IdempotencyKey: warnKey, PreferMode: idRefRecoveryPreferNone, Status: ans.status, BodyLen: len(ans.body),
				BodyTrailingLF: bytes.HasSuffix(ans.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(ans.body),
				KeyEchoHeader: ans.header.Get(contracts.IdempotencyKeyHeader),
				CountsBefore:  bCnt, CountsAfter: aCnt,
			}, recoveryHeaders(in, false, warnKey, idRefRecoveryPreferNone, ua), reqBody, ans, win)
		})
	})

	if !negSample.ready {
		t.Fatalf("negative-control sample was not captured")
	}
	recoveryVerifyNegativeControls(t, negSample.stored, negSample.first, negSample.key, negSample.prefer, negSample.ans, negSample.te, negSample.win)
	report.NegativeControlsPassed = !t.Failed()

	allSeeds := slices.Concat(wSeeds, hSeeds)
	t.Run("phase-5-replay-w-and-h-keys-on-recovery", func(t *testing.T) {
		for _, seed := range allSeeds {
			seed := seed
			t.Run(seed.ID, func(t *testing.T) {
				if seed.ExpectStatusChange {
					bCnt := recoveryCaptureEffects(t, dbStack, "before "+seed.ID+"/resume").Counts
					resHdr := recoveryHeaders(in, seed.UseAgentToken, seed.Key, idRefRecoveryPreferNone, "rec-r-resume-"+seed.ID)
					resAns, _, resWin := recoverySend(t, client, in.URL, seed.Method, seed.Path, seed.Body, resHdr)
					aCnt := recoveryCaptureEffects(t, dbStack, "after "+seed.ID+"/resume").Counts
					if resAns.status != http.StatusOK {
						t.Fatalf("%s resume on %s: status=%d body=%s", seed.ID, in.targetLabel(), resAns.status, string(resAns.body))
					}
					if resAns.header.Get(contracts.IdempotencyReplayedHeader) != "" {
						t.Errorf("%s resumed run unexpectedly set %s=%q", seed.ID, contracts.IdempotencyReplayedHeader, resAns.header.Get(contracts.IdempotencyReplayedHeader))
					}
					if resAns.header.Get(contracts.IdempotencyKeyHeader) != seed.Key {
						t.Errorf("%s resumed run key echo=%q want %q", seed.ID, resAns.header.Get(contracts.IdempotencyKeyHeader), seed.Key)
					}
					if !bytes.HasSuffix(resAns.body, []byte{'\n'}) {
						t.Errorf("%s resumed answer missing trailing LF", seed.ID)
					}
					if aCnt["request_key_steps"] != bCnt["request_key_steps"]+1 {
						t.Errorf("%s resumed run added %d steps, want 1", seed.ID, aCnt["request_key_steps"]-bCnt["request_key_steps"])
					}
					if aCnt["request_keys"] != bCnt["request_keys"] {
						t.Errorf("%s resumed run changed request_keys count from %d to %d", seed.ID, bCnt["request_keys"], aCnt["request_keys"])
					}
					var parentSt, childSt string
					if err := pool.QueryRow(context.Background(), `SELECT status FROM issues WHERE key = $1`, seed.ParentKey).Scan(&parentSt); err != nil {
						t.Fatalf("read parent status after resume: %v", err)
					}
					if err := pool.QueryRow(context.Background(), `SELECT status FROM issues WHERE key = $1`, seed.ChildKey).Scan(&childSt); err != nil {
						t.Fatalf("read child status after resume: %v", err)
					}
					if parentSt != "in_progress" || childSt != "in_progress" {
						t.Errorf("%s statuses after resume: parent=%q child=%q, want both in_progress", seed.ID, parentSt, childSt)
					}
					var decoded struct {
						Issue struct {
							Key string `json:"key"`
						} `json:"issue"`
						Changed []struct {
							Key    string `json:"key"`
							Status string `json:"status"`
						} `json:"changed"`
					}
					if err := json.Unmarshal(resAns.body, &decoded); err != nil {
						t.Fatalf("%s decode resumed answer: %v", seed.ID, err)
					}
					if decoded.Issue.Key != seed.ParentKey || len(decoded.Changed) != 2 {
						t.Errorf("%s resumed answer issue=%q changed=%d, want %s and 2 steps", seed.ID, decoded.Issue.Key, len(decoded.Changed), seed.ParentKey)
					}
					recordExchange(recoveryRequestRecord{
						Label: seed.ID + "/resume", Phase: "resumed-status-change", Method: seed.Method, Path: seed.Path,
						IdempotencyKey: seed.Key, PreferMode: idRefRecoveryPreferNone, Status: resAns.status, BodyLen: len(resAns.body),
						BodyTrailingLF: bytes.HasSuffix(resAns.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(resAns.body),
						KeyEchoHeader: resAns.header.Get(contracts.IdempotencyKeyHeader),
						CountsBefore:  bCnt, CountsAfter: aCnt,
					}, resHdr, seed.Body, resAns, resWin)

					finishedStored := recoveryReadStoredKey(t, pool, seed.Login, seed.Key)
					for _, pref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip, idRefRecoveryPreferMin} {
						label := seed.ID + "/post-resume-replay/" + pref
						rb := recoveryCaptureEffects(t, dbStack, "before "+label)
						repHdr := recoveryHeaders(in, seed.UseAgentToken, seed.Key, pref, "rec-r-resume-rep-"+seed.ID+"-"+pref)
						repAns, repTE, repWin := recoverySend(t, client, in.URL, seed.Method, seed.Path, seed.Body, repHdr)
						ra := recoveryCaptureEffects(t, dbStack, "after "+label)
						recoveryAssertNoEffect(t, label, rb, ra)
						comp, err := recoveryCheckStoredReplay(seed.ID+"/post-resume-replay/"+pref, finishedStored, resAns, seed.Key, pref, repAns, repTE, repWin)
						if err != nil || !comp.Equal {
							t.Errorf("%s post-resume replay (%s) mismatch: err=%v diffs=%v", seed.ID, pref, err, comp.Differences)
						}
						recordExchange(recoveryRequestRecord{
							Label: seed.ID + "/post-resume-replay/" + pref, Phase: "replay", Method: seed.Method, Path: seed.Path,
							IdempotencyKey: seed.Key, PreferMode: pref, Status: repAns.status, BodyLen: len(repAns.body),
							BodyTrailingLF: bytes.HasSuffix(repAns.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(repAns.body),
							ReplayedHeader: repAns.header.Get(contracts.IdempotencyReplayedHeader), KeyEchoHeader: repAns.header.Get(contracts.IdempotencyKeyHeader),
							PrefApplied: repAns.header.Get("Preference-Applied"), Vary: repAns.header.Values("Vary"),
							CountsBefore: rb.Counts, CountsAfter: ra.Counts,
							Comparison: &recoveryCompDigest{Equal: comp.Equal, Bindings: comp.Bindings, Differences: comp.Differences},
						}, repHdr, seed.Body, repAns, repWin)
					}
					return
				}

				modes := []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip, idRefRecoveryPreferMin}
				if seed.FirstPrefer == idRefRecoveryPreferRecip {
					modes = []string{idRefRecoveryPreferNone, idRefRecoveryPreferMin, idRefRecoveryPreferRecip}
				}
				for _, pref := range modes {
					_, logOffset := recoveryReadLogLines(t, rLogPath, 0)
					ua := "rec-r-rep-" + seed.ID + "-" + pref
					label := seed.ID + "/" + pref
					rb := recoveryCaptureEffects(t, dbStack, "before "+label)
					reqHdr := recoveryHeaders(in, seed.UseAgentToken, seed.Key, pref, ua)
					ans, te, win := recoverySend(t, client, in.URL, seed.Method, seed.Path, seed.Body, reqHdr)
					ra := recoveryCaptureEffects(t, dbStack, "after "+label)
					recoveryAssertNoEffect(t, label, rb, ra)

					var compDigest *recoveryCompDigest
					if seed.ExpectBodyExact {
						comp, err := recoveryCheckStoredReplay(seed.ID+"/"+pref, seed.Stored, seed.FirstAnswer, seed.Key, pref, ans, te, win)
						if err != nil || !comp.Equal {
							t.Errorf("%s (%s) stored-answer replay mismatch: err=%v diffs=%v", seed.ID, pref, err, comp.Differences)
						}
						compDigest = &recoveryCompDigest{Equal: comp.Equal, Bindings: comp.Bindings, Differences: comp.Differences}
					} else {
						if seed.HReference == nil {
							t.Fatalf("%s (%s): missing H reference replay", seed.ID, pref)
						}
						refHeaders := famKeyedCloneHeaders(seed.HReference.header)
						if _, hasDate := ans.header["Date"]; hasDate {
							refHeaders.Set("Date", ans.header.Get("Date"))
						}
						comp := compareIdentifierAnswers(
							identifierObservedAnswer{Method: seed.Method, Status: seed.HReference.status, Header: refHeaders, TransferEncoding: te, Body: seed.HReference.body, Window: win},
							identifierObservedAnswer{Method: seed.Method, Status: ans.status, Header: ans.header, TransferEncoding: te, Body: ans.body, Window: win},
							identifierComparisonConfig{Mode: compareBToH},
						)
						if !bytes.Equal(seed.HReference.body, ans.body) {
							comp.Differences = append(comp.Differences, fmt.Sprintf("%s/%s: re-read raw bytes differ from H reference", seed.ID, pref))
							comp.Equal = false
						}
						if seed.ExpectRereadBody != "" {
							var reread struct {
								ID   string `json:"id"`
								Body string `json:"body"`
							}
							if err := json.Unmarshal(ans.body, &reread); err != nil || reread.ID != seed.CommentID || reread.Body != seed.ExpectRereadBody {
								comp.Differences = append(comp.Differences, fmt.Sprintf("%s/%s: re-read id=%q body=%q want id=%q body=%q", seed.ID, pref, reread.ID, reread.Body, seed.CommentID, seed.ExpectRereadBody))
								comp.Equal = false
							}
						}
						if !comp.Equal {
							t.Errorf("%s (%s) recovery/re-read mismatch: diffs=%v", seed.ID, pref, comp.Differences)
						}
						compDigest = &recoveryCompDigest{Equal: comp.Equal, Bindings: comp.Bindings, Differences: comp.Differences}
					}

					_ = recoveryWaitLogContains(t, rLogPath, ua)
					lines, _ := recoveryReadLogLines(t, rLogPath, logOffset)
					parsed, err := parseDispatchLogOutput([]byte(strings.Join(lines, "\n")))
					if err != nil {
						t.Fatalf("parse R replay logs for %s/%s: %v", seed.ID, pref, err)
					}
					if len(parsed.Warnings) != 0 {
						t.Errorf("%s (%s): replay unexpectedly logged %d identifier warnings", seed.ID, pref, len(parsed.Warnings))
					}
					recordExchange(recoveryRequestRecord{
						Label: seed.ID + "/" + pref, Phase: "replay", Method: seed.Method, Path: seed.Path,
						IdempotencyKey: seed.Key, PreferMode: pref, Status: ans.status, BodyLen: len(ans.body),
						BodyTrailingLF: bytes.HasSuffix(ans.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(ans.body),
						ReplayedHeader: ans.header.Get(contracts.IdempotencyReplayedHeader), KeyEchoHeader: ans.header.Get(contracts.IdempotencyKeyHeader),
						PrefApplied: ans.header.Get("Preference-Applied"), Vary: ans.header.Values("Vary"),
						ContentType: ans.header.Get("Content-Type"), ContentLength: ans.header.Get("Content-Length"),
						CountsBefore: rb.Counts, CountsAfter: ra.Counts, Comparison: compDigest,
					}, reqHdr, seed.Body, ans, win)
				}
			})
		}
	})

	t.Run("phase-6-historical-identity-exact", func(t *testing.T) {
		afterAllKeys := recoverySnapshotAllKeys(t, pool)
		exact := true
		for k, want := range allKeysAfterH {
			if abandonedKeys[k] {
				continue
			}
			if got := afterAllKeys[k]; got != want {
				exact = false
				t.Errorf("request_keys row %s changed during recovery exercise: got=%s want=%s", k, got, want)
			}
		}
		afterIdent := recoveryReadIdentitySnapshot(t, pool, wLoneCRIssueKey, wLoneCRDocID)
		for k, want := range identityAfterW {
			if got := afterIdent[k]; got != want {
				exact = false
				t.Errorf("stored historical identifier %s changed: got=%s want=%s", k, got, want)
			}
		}
		issueAns, _, _ := recoverySend(t, client, in.URL, http.MethodGet, "/api/v1/issues/"+wLoneCRIssueKey, "",
			recoveryHeaders(in, false, "", idRefRecoveryPreferNone, "rec-r-read-legacy-issue"))
		if issueAns.status != http.StatusOK {
			exact = false
			t.Errorf("R GET legacy lone-CR issue %s: status=%d", wLoneCRIssueKey, issueAns.status)
		} else {
			var gotIssue struct {
				Labels []string `json:"labels"`
			}
			if err := json.Unmarshal(issueAns.body, &gotIssue); err != nil || !slices.Contains(gotIssue.Labels, wLoneCRLabel) {
				exact = false
				t.Errorf("R GET legacy issue %s did not preserve exact lone-CR label", wLoneCRIssueKey)
			}
		}
		artAns, _, _ := recoverySend(t, client, in.URL, http.MethodGet, "/api/v1/artifacts/"+wLoneCRDocID, "",
			recoveryHeaders(in, false, "", idRefRecoveryPreferNone, "rec-r-read-legacy-artifact"))
		if artAns.status != http.StatusOK {
			exact = false
			t.Errorf("R GET legacy lone-CR artifact %s: status=%d", wLoneCRDocID, artAns.status)
		} else {
			var gotArt struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(artAns.body, &gotArt); err != nil || gotArt.Name != wLoneCRDocName {
				exact = false
				t.Errorf("R GET legacy artifact %s did not preserve exact lone-CR name", wLoneCRDocID)
			}
		}
		report.HistoricalIdentityExact = exact
	})
}
