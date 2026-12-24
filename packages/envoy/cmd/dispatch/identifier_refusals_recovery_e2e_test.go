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
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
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
	idRefRecoverySelectionEnv   = "IDENTIFIER_REFUSALS_RECOVERY_SELECTION_RECORD"
	idRefRecoveryFillPassEnv    = "IDENTIFIER_REFUSALS_RECOVERY_FILL_PASS"

	idRefRecoveryRoleRecovery  = "recovery"
	idRefRecoveryRoleRehearsal = "rehearsal"
	idRefRehearsalBanner       = "recovery route rehearsed, not actual future image proved"

	idRefRecoveryFillNatural   = "natural"
	idRefRecoveryFillForced    = "forced"
	idRefRecoveryFillRetention = "forced-retention"
	idRefRecoveryFillControl   = "negative-control"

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
	FillPass    string
	BaseBin     string
	BaseSHA     string

	SelectionSHA256 string
	Expectation     recoveryStartupExpectation
}

type recoveryStoredKey struct {
	Status          *int
	PublicHeaders   http.Header
	CanonicalHeader string
	Recipients      json.RawMessage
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
	HReferenceTE       []string
	HReferenceWindow   identifierTimeWindow
	Stored             recoveryStoredKey
	RowDigestBefore    string
	IssueKey           string
	CommentID          string
	ArtifactID         string
	ParentKey          string
	ChildKey           string
	StatusStart        recoveryStatusStart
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
	Label            string      `json:"label"`
	Phase            string      `json:"phase"`
	TargetRole       string      `json:"target_role"`
	RehearsalNotice  string      `json:"rehearsal_notice,omitempty"`
	Method           string      `json:"method"`
	Path             string      `json:"path"`
	RequestHeaders   http.Header `json:"request_headers"`
	RequestBodyB64   string      `json:"request_body_b64,omitempty"`
	ResponseStatus   int         `json:"response_status"`
	ResponseHeaders  http.Header `json:"response_headers"`
	TransferEncoding []string    `json:"transfer_encoding"`
	ResponseBodyB64  string      `json:"response_body_b64,omitempty"`
	ResponseBodySHA  string      `json:"response_body_sha256"`
	ResponseBodyLen  int         `json:"response_body_len"`
	ResponseTrailLF  bool        `json:"response_trailing_lf"`
	WindowStart      time.Time   `json:"window_start"`
	WindowEnd        time.Time   `json:"window_end"`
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
	SelectionSHA256         string                  `json:"selection_record_sha256"`
	WarningCommit           string                  `json:"warning_commit"`
	HeadCommit              string                  `json:"head_commit"`
	VersionsExitCode        int                     `json:"versions_exit_code"`
	VersionsOutputSHA256    string                  `json:"versions_output_sha256"`
	HealthzCommit           string                  `json:"healthz_commit"`
	HealthzSchemaVersion    int64                   `json:"healthz_schema_version"`
	SidecarStarts           int                     `json:"sidecar_starts"`
	StartupStateSHA256      string                  `json:"startup_state_sha256"`
	FillPass                string                  `json:"fill_pass"`
	FillPassSHA256          string                  `json:"fill_pass_sha256"`
	RetentionSHA256         string                  `json:"retention_sha256,omitempty"`
	StartupUnchanged        bool                    `json:"startup_unchanged"`
	StartupMigrations       []string                `json:"startup_migrations"`
	RecoveryOnlyTables      []string                `json:"recovery_only_tables"`
	NegativeControlsPassed  bool                    `json:"negative_controls_passed"`
	HistoricalIdentityExact bool                    `json:"historical_identity_exact"`
	RawBindingsComplete     bool                    `json:"raw_bindings_complete"`
	Records                 []recoveryRequestRecord `json:"records"`
	StorageDigests          map[string]string       `json:"storage_digests"`
}

func TestIdentifierRecoveryOraclesRejectCorruption(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC)
	win := identifierTimeWindow{Start: at, End: at.Add(time.Second)}
	body := []byte("{\"ok\":true}\n")
	stored := recoveryStoredKey{Status: new(http.StatusOK), Method: http.MethodPost, Response: body,
		PublicHeaders: http.Header{"Content-Type": {"application/json"}}}
	first := httpAnswer{status: http.StatusOK, header: stored.PublicHeaders, body: body}
	good := httpAnswer{status: http.StatusOK, body: body, header: http.Header{
		"Content-Type": {"application/json"}, "Content-Length": {strconv.Itoa(len(body))},
		"Date": {at.Format(http.TimeFormat)}, "Idempotency-Key": {"control-key"}, "Idempotency-Replayed": {"?1"},
	}}
	if res, err := recoveryCheckStoredReplay("control", stored, first, "control-key", idRefRecoveryPreferNone, good, nil, win); err != nil || !res.Equal {
		t.Fatalf("valid reference failed: err=%v differences=%v", err, res.Differences)
	}
	for _, name := range []string{"missing-date", "wrong-date", "missing-length", "wrong-length", "wrong-transfer-encoding", "missing-content-type", "wrong-content-type", "missing-key", "wrong-key", "missing-replay-marker", "wrong-replay-marker", "private-recipient-header"} {
		t.Run(name, func(t *testing.T) {
			bad := good
			bad.header = good.header.Clone()
			var te []string
			switch name {
			case "missing-date":
				bad.header.Del("Date")
			case "wrong-date":
				bad.header.Set("Date", at.Add(-time.Hour).Format(http.TimeFormat))
			case "missing-length":
				bad.header.Del("Content-Length")
			case "wrong-length":
				bad.header.Set("Content-Length", "1")
			case "wrong-transfer-encoding":
				te = []string{"chunked"}
			case "missing-content-type":
				bad.header.Del("Content-Type")
			case "wrong-content-type":
				bad.header.Set("Content-Type", "text/plain")
			case "missing-key":
				bad.header.Del(contracts.IdempotencyKeyHeader)
			case "wrong-key":
				bad.header.Set(contracts.IdempotencyKeyHeader, "wrong-key")
			case "missing-replay-marker":
				bad.header.Del(contracts.IdempotencyReplayedHeader)
			case "wrong-replay-marker":
				bad.header.Set(contracts.IdempotencyReplayedHeader, "?0")
			case "private-recipient-header":
				bad.header.Set(idRefRecoveryStoredHeaderPrefix+"write recipients", "{}")
			}
			if res, err := recoveryCheckStoredReplay(name, stored, first, "control-key", idRefRecoveryPreferNone, bad, te, win); err != nil || res.Equal {
				t.Fatalf("corruption accepted: err=%v equal=%t", err, res.Equal)
			}
		})
	}
	wantRecipients := expectedWriteRecipients{Items: []expectedRecipientItem{{Kind: "session", ID: "control-session", State: "routed"}}, EventIDs: []int64{17}}
	for _, body := range []string{
		`{"write_recipients":{"known":false,"items":[{"kind":"session","id":"control-session","state":"routed"}],"event_ids":[17]}}`,
		`{"value":null,"other":true}`,
		`{"value":false,"write_recipients":{"known":false,"items":[{"kind":"session","id":"control-session","state":"routed"}],"event_ids":[17]}}`,
		`{"value":null,"write_recipients":{"known":true,"items":[{"kind":"session","id":"control-session","state":"routed"}],"event_ids":[17]}}`,
		`{"value":null,"write_recipients":{"known":false,"items":[{"kind":"session","id":"wrong-session","state":"routed"}],"event_ids":[17]}}`,
		`{"value":null,"write_recipients":{"known":false,"items":[{"kind":"session","id":"control-session","state":"routed"}],"event_ids":[18]}}`,
		`{"value":null,"extra":true,"write_recipients":{"known":false,"items":[{"kind":"session","id":"control-session","state":"routed"}],"event_ids":[17]}}`,
	} {
		if err := recoveryCheckEmptyEnvelope([]byte(body+"\n"), wantRecipients); err == nil {
			t.Fatal("invalid initial envelope accepted")
		}
	}
	valid := []byte("{\"value\":null,\"write_recipients\":{\"known\":false,\"items\":[{\"kind\":\"session\",\"id\":\"control-session\",\"state\":\"routed\"}],\"event_ids\":[17]}}\n")
	if err := recoveryCheckEmptyEnvelope(valid, wantRecipients); err != nil {
		t.Fatalf("valid initial envelope: %v", err)
	}
	for _, format := range []string{"legacy", "wire"} {
		t.Run(format+"-stored-answer", func(t *testing.T) {
			key := recoveryStoredKey{Status: new(http.StatusNoContent), PublicHeaders: http.Header{}, Method: http.MethodDelete}
			if format == "wire" {
				key.Recipients = json.RawMessage(`{"known":false,"items":[],"event_ids":[17]}`)
			}
			status, raw, _, err := recoveryDeriveExpectedReplayPure(key, "control-key", idRefRecoveryPreferRecip)
			if err != nil || status != http.StatusOK {
				t.Fatalf("negotiate 204: status=%d err=%v", status, err)
			}
			events := []int64{}
			if format == "wire" {
				events = []int64{17}
			}
			if err := recoveryCheckEmptyEnvelope(raw, expectedWriteRecipients{Items: []expectedRecipientItem{}, EventIDs: events}); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("large-body-framing", func(t *testing.T) {
		key := stored
		key.Response = []byte(`{"body":"` + strings.Repeat("x", 3000) + `"}` + "\n")
		ans := good
		ans.body = key.Response
		ans.header = good.header.Clone()
		ans.header.Del("Content-Length")
		first := httpAnswer{status: http.StatusOK, header: key.PublicHeaders, body: key.Response}
		if res, err := recoveryCheckStoredReplay("large", key, first, "control-key", idRefRecoveryPreferNone, ans, []string{"chunked"}, win); err != nil || !res.Equal {
			t.Fatalf("large reference rejected: %v %v", err, res.Differences)
		}
		if res, err := recoveryCheckStoredReplay("missing-transfer-encoding", key, first, "control-key", idRefRecoveryPreferNone, ans, nil, win); err != nil || res.Equal {
			t.Fatal("missing chunked framing accepted")
		}
		ans.header.Set("Content-Length", strconv.Itoa(len(ans.body)))
		if res, err := recoveryCheckStoredReplay("unexpected-length", key, first, "control-key", idRefRecoveryPreferNone, ans, []string{"chunked"}, win); err != nil || res.Equal {
			t.Fatal("unexpected length on chunked answer accepted")
		}
	})
	t.Run("v1-replay-links-what-the-first-answer-linked", func(t *testing.T) {
		const generic, specific = `</api/v2>; rel="successor-version"`, `</api/v2/issues>; rel="successor-version"`
		key := stored
		key.Path = "/api/v1/issues"
		key.PublicHeaders = http.Header{"Content-Type": {"application/json"}, "Link": {generic}}
		first := httpAnswer{status: http.StatusOK, header: http.Header{"Content-Type": {"application/json"}, "Link": {specific}}, body: body}
		ans := good
		ans.header = good.header.Clone()
		ans.header.Set("Link", specific)
		if res, err := recoveryCheckStoredReplay("v1-link", key, first, "control-key", idRefRecoveryPreferNone, ans, nil, win); err != nil || !res.Equal {
			t.Fatalf("a replay that links the first answer's successor was rejected: %v %v", err, res.Differences)
		}
		ans.header.Set("Link", generic)
		if res, err := recoveryCheckStoredReplay("v1-stored-link", key, first, "control-key", idRefRecoveryPreferNone, ans, nil, win); err != nil || res.Equal {
			t.Fatal("a replay that links the stored fallback instead of the first answer's successor was accepted")
		}
	})
	t.Run("status-entry-and-audience-values", func(t *testing.T) {
		issue := model.Issue{Key: "RCV-101", Status: "in_progress", Title: "original"}
		entries := []any{map[string]any{"key": "RCV-101", "status": "in_progress", "parent": nil, "previous_last_seq": 3, "issue": issue}}
		want := expectedWriteRecipients{Items: []expectedRecipientItem{}, EventIDs: []int64{17}}
		raw, err := json.Marshal(map[string]any{"issue": issue, "changed": entries, "write_recipients": map[string]any{"known": false, "items": []any{}, "event_ids": []int{17}}})
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, '\n')
		if err := recoveryCheckStatusAnswer(raw, issue, entries, want); err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"key", "status", "parent", "previous_last_seq", "issue", "missing-entry", "recipient-value", "recipient-known", "unknown-member"} {
			t.Run(field, func(t *testing.T) {
				v, err := decodeStrictJSON(raw)
				if err != nil {
					t.Fatal(err)
				}
				obj := v.(map[string]any)
				entry := obj["changed"].([]any)[0].(map[string]any)
				switch field {
				case "key", "status", "parent":
					entry[field] = "wrong"
				case "previous_last_seq":
					entry[field] = json.Number("4")
				case "issue":
					entry["issue"].(map[string]any)["title"] = "wrong"
				case "missing-entry":
					obj["changed"] = []any{}
				case "recipient-value":
					obj["write_recipients"].(map[string]any)["event_ids"] = []int{18}
				case "recipient-known":
					obj["write_recipients"].(map[string]any)["known"] = true
				case "unknown-member":
					obj["extra"] = true
				}
				bad, _ := json.Marshal(obj)
				if err := recoveryCheckStatusAnswer(append(bad, '\n'), issue, entries, want); err == nil {
					t.Fatal("corrupt status answer accepted")
				}
			})
		}
	})
	t.Run("retained-evidence-bindings", func(t *testing.T) {
		required := []string{"original-W", "reference-H", "historical-GET"}
		captures := []recoveryRawCapture{}
		for i, label := range required {
			captures = append(captures, recoveryRawCapture{Label: label, TargetRole: []string{"W", "H", "R"}[i], Method: http.MethodGet, Path: "/control",
				ResponseStatus: http.StatusOK, ResponseBodyB64: base64.StdEncoding.EncodeToString(body), ResponseBodySHA: recoverySHA256Bytes(body), ResponseBodyLen: len(body), ResponseTrailLF: true, WindowStart: at, WindowEnd: at.Add(time.Second)})
		}
		records := []recoveryRequestRecord{{Label: "historical-GET", Method: http.MethodGet, Path: "/control", Status: http.StatusOK, BodyLen: len(body), BodyTrailingLF: true, BodySHA256: recoverySHA256Bytes(body)}}
		if err := recoveryCheckCaptureBindings(records, captures, required); err != nil {
			t.Fatal(err)
		}
		for i := range captures {
			missing := slices.Delete(slices.Clone(captures), i, i+1)
			if err := recoveryCheckCaptureBindings(records, missing, required); err == nil {
				t.Fatal("missing original/reference/historical capture accepted")
			}
		}
		corrupt := slices.Clone(captures)
		corrupt[0].ResponseBodyB64 = base64.StdEncoding.EncodeToString([]byte("wrong"))
		if err := recoveryCheckCaptureBindings(records, corrupt, required); err == nil {
			t.Fatal("unbound raw body accepted")
		}
		badRecord := slices.Clone(records)
		badRecord[0].BodyLen++
		if err := recoveryCheckCaptureBindings(badRecord, captures, required); err == nil {
			t.Fatal("record with no matching raw evidence accepted")
		}
	})
	t.Run("once-only-status-effects", func(t *testing.T) {
		before := map[string]int64{"comments": 10, "events": 20, "request_key_steps": 3, "request_keys": 4}
		for _, resumed := range []bool{false, true} {
			after := map[string]int64{"comments": 12, "events": 25, "request_key_steps": 5, "request_keys": 5}
			if resumed {
				after["events"], after["request_key_steps"], after["request_keys"] = 24, 4, 4
			}
			if err := recoveryCheckStatusEffects(before, after, resumed); err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"comments", "events", "request_key_steps", "request_keys"} {
				for _, delta := range []int64{-1, 1} {
					bad := maps.Clone(after)
					bad[table] += delta
					if err := recoveryCheckStatusEffects(before, bad, resumed); err == nil {
						t.Fatalf("wrong once-only %s effect accepted", table)
					}
				}
			}
		}
	})
	t.Run("first-and-resumed-answer-headers", func(t *testing.T) {
		const commentPath, statusPath = "/api/v1/issues/RCV-1/comments", "/api/v1/issues/RCV-2/status-change"
		first := httpAnswer{status: http.StatusCreated, body: body, header: http.Header{
			"Content-Type": {"application/json"}, "Content-Length": {strconv.Itoa(len(body))}, "Date": {at.Format(http.TimeFormat)},
			"Deprecation": {"@1795824000"}, "Idempotency-Key": {"control-key"}, "Link": {`</api/v2/issues/RCV-1/comments>; rel="successor-version"`},
			"Vary": {"Accept-Encoding", "Dispatch-Trees"}, "X-Content-Type-Options": {"nosniff"},
		}}
		resumed := httpAnswer{status: http.StatusOK, body: body, header: first.header.Clone()}
		resumed.header.Set("Link", `</api/v2/issues/RCV-2>; rel="successor-version"`)
		resumed.header["Vary"] = []string{"Accept-Encoding, Dispatch-Trees"}
		type target struct {
			writer, path string
			status       int
			answer       httpAnswer
		}
		accepted := func(c target) bool {
			res, err := recoveryCheckAnswerHeaders(recoveryHeaderCase{Writer: c.writer, Method: http.MethodPost, Path: c.path, Key: "control-key", Status: c.status}, c.answer, nil, win)
			return err == nil && res.Equal
		}
		targets := []target{{"W", commentPath, http.StatusCreated, first}, {"R", statusPath, http.StatusOK, resumed}}
		for _, valid := range targets {
			if !accepted(valid) {
				t.Fatalf("a valid %s answer was rejected", valid.writer)
			}
		}
		if accepted(target{"H", commentPath, http.StatusCreated, first}) {
			t.Fatal("an H first answer with W's separate Vary lines was accepted")
		}
		if _, err := recoveryV1SuccessorLink(http.MethodPost, "/api/v1/issues/RCV-1/unknown"); err == nil {
			t.Fatal("a path no route of the exercise serves named a successor")
		}
		for _, name := range []string{"wrong-link", "generic-link", "missing-link", "missing-deprecation", "missing-content-type", "missing-nosniff", "wrong-date", "wrong-length", "wrong-key", "replay-marker", "preference-applied", "private-header", "wrong-status"} {
			t.Run(name, func(t *testing.T) {
				for _, c := range targets {
					c.answer.header = c.answer.header.Clone()
					switch name {
					case "wrong-link":
						c.answer.header.Set("Link", `</api/v2/issues/RCV-9>; rel="successor-version"`)
					case "generic-link":
						c.answer.header.Set("Link", `</api/v2>; rel="successor-version"`)
					case "missing-link":
						c.answer.header.Del("Link")
					case "missing-deprecation":
						c.answer.header.Del("Deprecation")
					case "missing-content-type":
						c.answer.header.Del("Content-Type")
					case "wrong-key":
						c.answer.header.Set(contracts.IdempotencyKeyHeader, "wrong-key")
					case "replay-marker":
						c.answer.header.Set(contracts.IdempotencyReplayedHeader, "?1")
					case "preference-applied":
						c.answer.header.Set("Preference-Applied", wbRecipientPreference)
					case "private-header":
						c.answer.header.Set(idRefRecoveryStoredHeaderPrefix+"write recipients", "{}")
					case "missing-nosniff":
						c.answer.header.Del("X-Content-Type-Options")
					case "wrong-date":
						c.answer.header.Set("Date", at.Add(-time.Hour).Format(http.TimeFormat))
					case "wrong-length":
						c.answer.header.Set("Content-Length", strconv.Itoa(len(c.answer.body)+1))
					case "wrong-status":
						c.answer.status = http.StatusAccepted
					}
					if accepted(c) {
						t.Fatalf("a corrupt %s answer was accepted", c.writer)
					}
				}
			})
		}
	})
	t.Run("first-answer-members-and-recipients", func(t *testing.T) {
		named := map[string]any{"known": false, "items": []any{}, "event_ids": []any{21}}
		audience := expectedWriteRecipients{Items: []expectedRecipientItem{}, EventIDs: []int64{21}}
		version := map[string]any{"number": 1, "named": false, "summary": nil, "created_at": "2026-12-14T06:00:00.5Z", "size": 31,
			"authors": []any{map[string]any{"kind": "user", "id": "control@example.test", "proven": true}}}
		for _, c := range []struct {
			kind    string
			want    map[string]any
			corrupt func(map[string]any)
		}{
			{"object", map[string]any{"key": "RCV-4", "title": "Control", "blocked_by": []any{}, "needs": []any{}, "rank_revision": 0, "advice": map[string]any{
				"issue_status": "triage", "session_writes_since_human": 0, "your_open_asks": []any{}, "decision_blocks": 0,
				"suggestions": map[string]any{"outcome": "none", "search": "keywords_only", "search_note": "meaning search is off on this server", "related": []any{}},
			}}, func(obj map[string]any) {
				obj["advice"].(map[string]any)["suggestions"].(map[string]any)["outcome"] = "found"
			}},
			{"upload", map[string]any{"artifact": map[string]any{"id": "control-artifact", "kind": "doc", "versions": []any{version}}, "version": version,
				"advice": map[string]any{"issue_status": "triage", "session_writes_since_human": 0, "your_open_asks": []any{}, "decision_blocks": 0},
			}, func(obj map[string]any) { obj["version"].(map[string]any)["size"] = json.Number("30") }},
			{"comment", map[string]any{"id": "control-comment", "body": "Control.", "edited_at": nil, "mentions": []any{}, "deliveries": []any{}, "reply_block": nil,
				"advice": map[string]any{"issue_status": "triage", "session_writes_since_human": 0, "your_open_asks": []any{}},
			}, func(obj map[string]any) { obj["body"] = "Changed." }},
			{"edit", map[string]any{"id": "control-comment", "body": "Control edit.", "edited_at": "2026-12-14T06:00:01Z", "mentions": []any{}, "deliveries": []any{}, "reply_block": nil},
				func(obj map[string]any) { obj["edited_at"] = nil }},
		} {
			t.Run(c.kind, func(t *testing.T) {
				encode := func(obj map[string]any) []byte {
					raw, err := json.Marshal(obj)
					if err != nil {
						t.Fatal(err)
					}
					return append(raw, '\n')
				}
				withAudience := maps.Clone(c.want)
				withAudience["write_recipients"] = named
				valid := encode(withAudience)
				if err := recoveryCheckObjectAnswer(valid, c.want, &audience); err != nil {
					t.Fatalf("a valid answer naming its audience was rejected: %v", err)
				}
				if err := recoveryCheckObjectAnswer(encode(c.want), c.want, nil); err != nil {
					t.Fatalf("a valid W answer was rejected: %v", err)
				}
				for _, corruption := range []string{"member", "missing-member", "unexplained-member", "recipient", "recipient-known", "missing-recipients", "recipients-from-w", "missing-lf"} {
					t.Run(corruption, func(t *testing.T) {
						decoded, err := decodeStrictJSON(valid)
						if err != nil {
							t.Fatal(err)
						}
						obj, expected := decoded.(map[string]any), &audience
						switch corruption {
						case "member":
							c.corrupt(obj)
						case "missing-member":
							delete(obj, slices.Sorted(maps.Keys(c.want))[0])
						case "unexplained-member":
							obj["unexpected_member"] = true
						case "recipient":
							obj["write_recipients"].(map[string]any)["event_ids"] = []any{22}
						case "recipient-known":
							obj["write_recipients"].(map[string]any)["known"] = true
						case "missing-recipients":
							delete(obj, "write_recipients")
						case "recipients-from-w":
							expected = nil
						}
						bad := encode(obj)
						if corruption == "missing-lf" {
							bad = bad[:len(bad)-1]
						}
						if err := recoveryCheckObjectAnswer(bad, c.want, expected); err == nil {
							t.Fatalf("a corrupt %s answer was accepted", c.kind)
						}
					})
				}
			})
		}
	})
	t.Run("negotiated-and-replayed-answer-headers", func(t *testing.T) {
		const (
			askID       = "0195d1a0-3242-7000-8000-00000000a001"
			askPath     = "/api/v2/asks/" + askID + "/followers/control-follower"
			followPath  = "/api/v1/asks/" + askID + "/followers/control-follower"
			syncPath    = "/api/v1/projects/RCV/architecture-sources/sync"
			commentPath = "/api/v1/comments/0195d1a0-3242-7000-8000-00000000c0aa"
		)
		envelope := []byte("{\"value\":null,\"write_recipients\":{\"known\":false,\"items\":[],\"event_ids\":[17]}}\n")
		array := []byte("[{\"repo\":\"acme/control\"}]\n")
		arrayEnvelope := []byte("{\"value\":[{\"repo\":\"acme/control\"}],\"write_recipients\":{\"known\":true,\"items\":[],\"event_ids\":[]}}\n")
		answer := func(status int, body []byte, headers http.Header) httpAnswer {
			headers.Set("Date", at.Format(http.TimeFormat))
			if len(body) > 0 {
				headers.Set("Content-Length", strconv.Itoa(len(body)))
			}
			return httpAnswer{status: status, header: headers, body: body}
		}
		twoLines, withPrefer := []string{"Accept-Encoding", "Dispatch-Trees"}, []string{"Accept-Encoding, Dispatch-Trees, Prefer"}
		followLink := `</api/v2/asks/` + askID + `/followers/control-follower>; rel="successor-version"`
		syncLink := `</api/v2/projects/RCV/architecture-syncs>; rel="successor-version"`
		commentLink := `</api/v2/comments/0195d1a0-3242-7000-8000-00000000c0aa>; rel="successor-version"`
		cases := []struct {
			name   string
			c      recoveryHeaderCase
			answer httpAnswer
		}{
			{"w-v2-204", recoveryHeaderCase{Writer: "W", Method: http.MethodDelete, Path: askPath, Key: "control-key", Prefer: idRefRecoveryPreferNone, Status: http.StatusNoContent, Negotiated: true},
				answer(http.StatusNoContent, nil, http.Header{"Idempotency-Key": {"control-key"}, "Link": {idRefRecoveryServiceDescLink}, "Vary": twoLines, "X-Content-Type-Options": {"nosniff"}})},
			{"h-v2-204", recoveryHeaderCase{Writer: "H", Method: http.MethodDelete, Path: askPath, Key: "control-key", Prefer: idRefRecoveryPreferNone, Status: http.StatusNoContent, Negotiated: true},
				answer(http.StatusNoContent, nil, http.Header{"Idempotency-Key": {"control-key"}, "Link": {idRefRecoveryServiceDescLink}, "Vary": withPrefer, "X-Content-Type-Options": {"nosniff"}})},
			{"h-v2-204-envelope", recoveryHeaderCase{Writer: "H", Method: http.MethodDelete, Path: askPath, Key: "control-key", Prefer: idRefRecoveryPreferRecip, Status: http.StatusNoContent, Negotiated: true},
				answer(http.StatusOK, envelope, http.Header{"Content-Type": {"application/json"}, "Idempotency-Key": {"control-key"}, "Link": {idRefRecoveryServiceDescLink},
					"Preference-Applied": {wbRecipientPreference}, "Vary": withPrefer, "X-Content-Type-Options": {"nosniff"}})},
			{"r-unkeyed-follower-put", recoveryHeaderCase{Writer: "R", Method: http.MethodPut, Path: followPath, Prefer: idRefRecoveryPreferNone, Status: http.StatusNoContent, Negotiated: true},
				answer(http.StatusNoContent, nil, http.Header{"Deprecation": {idRefRecoveryV1Deprecation}, "Link": {followLink}, "Vary": withPrefer, "X-Content-Type-Options": {"nosniff"}})},
			{"r-unkeyed-follower-put-envelope", recoveryHeaderCase{Writer: "R", Method: http.MethodPut, Path: followPath, Prefer: idRefRecoveryPreferRecip, Status: http.StatusNoContent, Negotiated: true},
				answer(http.StatusOK, envelope, http.Header{"Content-Type": {"application/json"}, "Deprecation": {idRefRecoveryV1Deprecation}, "Link": {followLink},
					"Preference-Applied": {wbRecipientPreference}, "Vary": withPrefer, "X-Content-Type-Options": {"nosniff"}})},
			{"w-v1-array", recoveryHeaderCase{Writer: "W", Method: http.MethodPost, Path: syncPath, Key: "control-key", Prefer: idRefRecoveryPreferNone, Status: http.StatusOK, Negotiated: true},
				answer(http.StatusOK, array, http.Header{"Content-Type": {"application/json"}, "Deprecation": {idRefRecoveryV1Deprecation}, "Idempotency-Key": {"control-key"},
					"Link": {syncLink}, "Vary": twoLines, "X-Content-Type-Options": {"nosniff"}})},
			{"h-v1-array", recoveryHeaderCase{Writer: "H", Method: http.MethodPost, Path: syncPath, Key: "control-key", Prefer: idRefRecoveryPreferNone, Status: http.StatusOK, Negotiated: true},
				answer(http.StatusOK, array, http.Header{"Content-Type": {"application/json"}, "Deprecation": {idRefRecoveryV1Deprecation}, "Idempotency-Key": {"control-key"},
					"Link": {syncLink}, "Vary": withPrefer, "X-Content-Type-Options": {"nosniff"}})},
			{"h-v1-array-envelope", recoveryHeaderCase{Writer: "H", Method: http.MethodPost, Path: syncPath, Key: "control-key", Prefer: idRefRecoveryPreferRecip, Status: http.StatusOK, Negotiated: true},
				answer(http.StatusOK, arrayEnvelope, http.Header{"Content-Type": {"application/json"}, "Deprecation": {idRefRecoveryV1Deprecation}, "Idempotency-Key": {"control-key"},
					"Link": {syncLink}, "Preference-Applied": {wbRecipientPreference}, "Vary": withPrefer, "X-Content-Type-Options": {"nosniff"}})},
			{"h-re-read-replay", recoveryHeaderCase{Writer: "H", Method: http.MethodPatch, Path: commentPath, Key: "control-key", Status: http.StatusOK, Replayed: true},
				answer(http.StatusOK, body, http.Header{"Content-Type": {"application/json"}, "Deprecation": {idRefRecoveryV1Deprecation}, "Idempotency-Key": {"control-key"},
					"Idempotency-Replayed": {"?1"}, "Link": {commentLink}, "Vary": twoLines, "X-Content-Type-Options": {"nosniff"}})},
		}
		toggle := func(headers http.Header, name, value string) {
			if _, present := headers[name]; present {
				headers.Del(name)
			} else {
				headers.Set(name, value)
			}
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				if res, err := recoveryCheckAnswerHeaders(c.c, c.answer, nil, win); err != nil || !res.Equal {
					t.Fatalf("a valid answer was rejected: err=%v differences=%v", err, res.Differences)
				}
				for _, corruption := range []string{"deprecation", "fallback-link", "missing-link", "vary-prefer", "vary-lines", "preference-applied", "key-echo", "replay-marker", "content-type", "nosniff", "date", "content-length", "status"} {
					bad := c.answer
					bad.header = c.answer.header.Clone()
					switch corruption {
					case "deprecation":
						toggle(bad.header, "Deprecation", idRefRecoveryV1Deprecation)
					case "fallback-link":
						bad.header.Set("Link", idRefRecoveryV1FallbackLink)
					case "missing-link":
						bad.header.Del("Link")
					case "vary-prefer":
						if members := recoveryVaryMembers(bad.header.Values("Vary")); slices.Contains(members, "Prefer") {
							bad.header.Set("Vary", strings.Join(slices.DeleteFunc(members, func(member string) bool { return member == "Prefer" }), ", "))
						} else {
							bad.header.Add("Vary", "Prefer")
						}
					case "vary-lines":
						if lines := bad.header.Values("Vary"); len(lines) > 1 {
							bad.header.Set("Vary", strings.Join(lines, ", "))
						} else {
							bad.header["Vary"] = strings.Split(lines[0], ", ")
						}
					case "preference-applied":
						toggle(bad.header, "Preference-Applied", wbRecipientPreference)
					case "key-echo":
						toggle(bad.header, contracts.IdempotencyKeyHeader, "control-key")
					case "replay-marker":
						toggle(bad.header, contracts.IdempotencyReplayedHeader, "?1")
					case "content-type":
						toggle(bad.header, "Content-Type", "application/json")
					case "nosniff":
						bad.header.Del("X-Content-Type-Options")
					case "date":
						bad.header.Set("Date", at.Add(-time.Hour).Format(http.TimeFormat))
					case "content-length":
						bad.header.Set("Content-Length", strconv.Itoa(len(bad.body)+1))
					case "status":
						bad.status = http.StatusAccepted
					}
					if res, err := recoveryCheckAnswerHeaders(c.c, bad, nil, win); err == nil && res.Equal {
						t.Errorf("a %s corruption was accepted", corruption)
					}
				}
			})
		}
		if _, _, err := recoveryExpectedHeaders(recoveryHeaderCase{Writer: "W", Method: http.MethodDelete, Path: askPath, Key: "control-key", Prefer: idRefRecoveryPreferRecip, Status: http.StatusNoContent, Negotiated: true}); err == nil {
			t.Error("a W negotiation the exercise never sends was derived")
		}
	})
	t.Run("stored-row-holds-first-answer", func(t *testing.T) {
		const (
			askPath  = "/api/v2/asks/0195d1a0-3242-7000-8000-00000000a001/followers/control-follower"
			syncPath = "/api/v1/projects/RCV/architecture-sources/sync"
			syncLink = `</api/v2/projects/RCV/architecture-syncs>; rel="successor-version"`
			metadata = `{"known":false,"items":[{"kind":"session","id":"control-follower","state":"routed"}],"event_ids":[17]}`
			oneLine  = "Accept-Encoding, Dispatch-Trees"
			prefer   = "Accept-Encoding, Dispatch-Trees, Prefer"
		)
		v1Headers := func(link string, vary ...string) http.Header {
			return http.Header{"Content-Type": {"application/json"}, "Deprecation": {idRefRecoveryV1Deprecation}, "Idempotency-Key": {"control-key"},
				"Link": {link}, "Vary": vary, "X-Content-Type-Options": {"nosniff"}}
		}
		cases := []struct {
			name   string
			stored recoveryStoredKey
			prefer string
			first  httpAnswer
		}{
			{"object", recoveryStoredKey{Status: new(http.StatusCreated), Method: http.MethodPost, Path: "/api/v1/issues", Response: body,
				PublicHeaders: v1Headers(idRefRecoveryV1FallbackLink, "Accept-Encoding", "Dispatch-Trees")}, idRefRecoveryPreferRecip,
				httpAnswer{status: http.StatusCreated, body: body, header: v1Headers(`</api/v2/issues>; rel="successor-version"`, oneLine)}},
			{"204-envelope", recoveryStoredKey{Status: new(http.StatusNoContent), Method: http.MethodDelete, Path: askPath, Recipients: json.RawMessage(metadata),
				PublicHeaders: http.Header{"Idempotency-Key": {"control-key"}, "Link": {idRefRecoveryServiceDescLink}, "Vary": {prefer}, "X-Content-Type-Options": {"nosniff"}}}, idRefRecoveryPreferRecip,
				httpAnswer{status: http.StatusOK, body: []byte(`{"value":null,"write_recipients":` + metadata + "}\n"), header: http.Header{"Content-Type": {"application/json"},
					"Idempotency-Key": {"control-key"}, "Link": {idRefRecoveryServiceDescLink}, "Preference-Applied": {wbRecipientPreference}, "Vary": {prefer}, "X-Content-Type-Options": {"nosniff"}}}},
			{"array-envelope", recoveryStoredKey{Status: new(http.StatusOK), Method: http.MethodPost, Path: syncPath, Response: []byte("[{\"repo\":\"acme/control\"}]\n"),
				Recipients: json.RawMessage(metadata), PublicHeaders: v1Headers(idRefRecoveryV1FallbackLink, prefer)}, idRefRecoveryPreferRecip,
				httpAnswer{status: http.StatusOK, body: []byte(`{"value":[{"repo":"acme/control"}],"write_recipients":` + metadata + "}\n"), header: v1Headers(syncLink, prefer)}},
			{"204-without-prefer", recoveryStoredKey{Status: new(http.StatusNoContent), Method: http.MethodDelete, Path: askPath, Recipients: json.RawMessage(metadata),
				PublicHeaders: http.Header{"Idempotency-Key": {"control-key"}, "Link": {idRefRecoveryServiceDescLink}, "Vary": {"Accept-Encoding", "Dispatch-Trees"}, "X-Content-Type-Options": {"nosniff"}}}, idRefRecoveryPreferNone,
				httpAnswer{status: http.StatusNoContent, header: http.Header{"Idempotency-Key": {"control-key"}, "Link": {idRefRecoveryServiceDescLink}, "Vary": {prefer}, "X-Content-Type-Options": {"nosniff"}}}},
			{"array-without-prefer", recoveryStoredKey{Status: new(http.StatusOK), Method: http.MethodPost, Path: syncPath, Response: []byte("[{\"repo\":\"acme/control\"}]\n"),
				Recipients: json.RawMessage(metadata), PublicHeaders: v1Headers(idRefRecoveryV1FallbackLink, "Accept-Encoding", "Dispatch-Trees")}, idRefRecoveryPreferNone,
				httpAnswer{status: http.StatusOK, body: []byte("[{\"repo\":\"acme/control\"}]\n"), header: v1Headers(syncLink, prefer)}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				if err := recoveryCheckStoredAnswer(c.stored, "control-key", c.prefer, c.first); err != nil {
					t.Fatalf("a stored row holding its first answer was rejected: %v", err)
				}
				corruptions := []string{"status", "response", "header-value", "vary-member", "successor-link", "first-vary-prefer"}
				if recoveryWantsEnvelope(c.prefer) {
					corruptions = append(corruptions, "recipients")
				}
				for _, corruption := range corruptions {
					bad, first := c.stored, c.first
					bad.PublicHeaders = c.stored.PublicHeaders.Clone()
					first.header = c.first.header.Clone()
					switch corruption {
					case "status":
						bad.Status = new(http.StatusAccepted)
					case "response":
						bad.Response = append(slices.Clone(c.stored.Response), ' ')
					case "recipients":
						bad.Recipients = json.RawMessage(`{"known":false,"items":[],"event_ids":[18]}`)
					case "header-value":
						bad.PublicHeaders.Set("X-Content-Type-Options", "sniff")
					case "vary-member":
						bad.PublicHeaders.Add("Vary", "Origin")
					case "successor-link":
						bad.PublicHeaders.Set("Link", `</api/v2/issues/RCV-9>; rel="successor-version"`)
					case "first-vary-prefer":
						if members := recoveryVaryMembers(first.header.Values("Vary")); slices.Contains(members, "Prefer") {
							first.header.Set("Vary", strings.Join(slices.DeleteFunc(members, func(member string) bool { return member == "Prefer" }), ", "))
						} else {
							first.header.Set("Vary", strings.Join(append(members, "Prefer"), ", "))
						}
					}
					if err := recoveryCheckStoredAnswer(bad, "control-key", c.prefer, first); err == nil {
						t.Errorf("a stored row with a %s corruption was accepted", corruption)
					}
				}
			})
		}
	})
	t.Run("written-event-types", func(t *testing.T) {
		for _, kind := range recoveryCountedEventTypes {
			if err := recoveryCheckWrittenTypes([]string{kind}, []string{kind}); err != nil {
				t.Fatalf("a write of one %s event was rejected: %v", kind, err)
			}
		}
		for name, c := range map[string]struct{ got, want []string }{
			"other-type":       {[]string{"comment.edited"}, []string{"comment.created"}},
			"extra-event":      {[]string{"comment.created", "comment.edited"}, []string{"comment.created"}},
			"missing-event":    {nil, []string{"issue.created"}},
			"order":            {[]string{"comment.edited", "comment.created"}, []string{"comment.created", "comment.edited"}},
			"undeclared":       {nil, nil},
			"type-not-counted": {[]string{"comment.resolved"}, []string{"comment.resolved"}},
		} {
			if err := recoveryCheckWrittenTypes(c.got, c.want); err == nil {
				t.Errorf("a write with a %s corruption was accepted", name)
			}
		}
	})
	t.Run("answer-body-format", func(t *testing.T) {
		recipients := expectedWriteRecipients{Items: []expectedRecipientItem{}, EventIDs: []int64{17}}
		const audience = `"write_recipients":{"event_ids":[17],"items":[],"known":false}`
		issue := model.Issue{Key: "RCV-101", Status: "in_progress", Title: "original"}
		entries := []any{map[string]any{"key": "RCV-101", "status": "in_progress", "parent": nil, "previous_last_seq": 3, "issue": issue}}
		status, err := json.Marshal(map[string]any{"issue": issue, "changed": entries, "write_recipients": map[string]any{"known": false, "items": []any{}, "event_ids": []int{17}}})
		if err != nil {
			t.Fatal(err)
		}
		for _, oracle := range []struct {
			name, valid, member string
			check               func([]byte) error
		}{
			{"first-answer", `{"body":"Control.",` + audience + "}\n", `"body":"Control."`, func(b []byte) error {
				return recoveryCheckObjectAnswer(b, map[string]any{"body": "Control."}, &recipients)
			}},
			{"envelope", `{"value":null,` + audience + "}\n", `"value":null`, func(b []byte) error { return recoveryCheckEmptyEnvelope(b, recipients) }},
			{"status-answer", string(status) + "\n", audience, func(b []byte) error { return recoveryCheckStatusAnswer(b, issue, entries, recipients) }},
		} {
			t.Run(oracle.name, func(t *testing.T) {
				if err := oracle.check([]byte(oracle.valid)); err != nil {
					t.Fatalf("a valid body was rejected: %v", err)
				}
				value := strings.TrimSuffix(oracle.valid, "\n")
				for corruption, bad := range map[string]string{
					"trailing-bytes":         value + "x\n",
					"second-close":           value + "}\n",
					"space-before-lf":        value + " \n",
					"second-lf":              oracle.valid + "\n",
					"leading-space":          " " + oracle.valid,
					"repeated-member":        strings.Replace(oracle.valid, oracle.member, oracle.member+","+oracle.member, 1),
					"repeated-nested-member": strings.Replace(oracle.valid, `"known":false`, `"known":false,"known":false`, 1),
				} {
					if err := oracle.check([]byte(bad)); err == nil {
						t.Errorf("a body with a %s corruption was accepted", corruption)
					}
				}
			})
		}
	})
	t.Run("recipient-sources", func(t *testing.T) {
		none := map[string]int64{}
		for _, source := range recoveryRecipientSources {
			none[source] = 0
		}
		if err := recoveryCheckNoRecipientSources(none); err != nil {
			t.Fatalf("events with no recipient source were rejected: %v", err)
		}
		for _, source := range recoveryRecipientSources {
			found := maps.Clone(none)
			found[source] = 1
			if err := recoveryCheckNoRecipientSources(found); err == nil {
				t.Errorf("a nonzero %s count was accepted", source)
			}
			uncounted := maps.Clone(none)
			delete(uncounted, source)
			if err := recoveryCheckNoRecipientSources(uncounted); err == nil {
				t.Errorf("counts lacking the %s count were accepted", source)
			}
		}
	})
	t.Run("startup-snapshots", func(t *testing.T) {
		type startupFixture struct {
			primaryKey  []string
			partitionOf string
			partitioned bool
			rows        []string
			schema      map[string]map[string]string
			treeFrom    *int
			treeTo      int
		}
		type startupInputs map[string]*startupFixture
		const (
			hCommit     = "00000000000000000000000000000000000c0a01"
			otherCommit = "00000000000000000000000000000000000c0a02"
			rCommit     = "00000000000000000000000000000000000c0a03"
			killed      = "0195d1a0-3242-7000-8000-0000000000a1"
			live        = "0195d1a0-3242-7000-8000-0000000000a2"
			own         = "0195d1a0-3242-7000-8000-0000000000a3"
		)
		now := time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC)
		at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339Nano) }
		treeKey, ten := []string{"sum", "mode", "version"}, 10
		row := func(t *testing.T, columns map[string]any) string {
			t.Helper()
			encoded, err := json.Marshal(columns)
			if err != nil {
				t.Fatal(err)
			}
			return string(encoded)
		}
		with := func(t *testing.T, line, column string, value any) string {
			t.Helper()
			var columns map[string]any
			if err := json.Unmarshal([]byte(line), &columns); err != nil {
				t.Fatal(err)
			}
			columns[column] = value
			return row(t, columns)
		}
		base := func(t *testing.T) startupInputs {
			return startupInputs{
				"issues": {primaryKey: []string{"key"},
					rows: []string{row(t, map[string]any{"key": "RCV-1", "labels": []string{"RCVCTLAA\rRCVCTLBB"}}), row(t, map[string]any{"key": "RCV-2", "labels": []string{}})},
					schema: map[string]map[string]string{
						"column":  {"key": "text not null", "labels": "text[] not null default '{}'::text[]"},
						"trigger": {"issues_search_coverage": "CREATE TRIGGER  AFTER INSERT ON public.issues FOR EACH ROW EXECUTE FUNCTION search_coverage_issue() enabled O"},
					}},
				"search_items": {primaryKey: []string{"kind", "id"},
					rows: []string{row(t, map[string]any{"kind": "issue", "id": "RCV-1", "text": "# Control\n"})},
					schema: map[string]map[string]string{
						"column": {"id": "text not null", "kind": "text not null", "text": "text not null"},
						"index":  {"search_items_pkey": "CREATE UNIQUE INDEX search_items_pkey ON public.search_items USING btree (kind, id)"},
					}},
				"merge_window_post_attempts": {primaryKey: []string{"id"},
					rows:   []string{row(t, map[string]any{"id": 1, "installation": "control"})},
					schema: map[string]map[string]string{"column": {"id": "bigint not null identity a", "installation": "text not null"}}},
				"events": {primaryKey: []string{"id"}, rows: []string{row(t, map[string]any{"id": 40}), row(t, map[string]any{"id": 41})},
					schema: map[string]map[string]string{"column": {"id": "bigint not null"}}},
				"schema_migrations": {primaryKey: []string{"version"},
					rows: []string{row(t, map[string]any{"version": 1, "name": "0001_control.up.sql", "checksum": "aa"})}},
				"server_processes": {primaryKey: []string{"instance"}, rows: []string{
					row(t, map[string]any{"instance": killed, "commit": hCommit, "heartbeat_at": at(-11 * time.Minute)}),
					row(t, map[string]any{"instance": live, "commit": hCommit, "dashboard_build": "h-build", "heartbeat_at": at(-time.Minute)}),
				}},
				"server_process_keyword_spec_vectors": {primaryKey: []string{"instance"}, rows: []string{
					row(t, map[string]any{"instance": killed, "keyword_spec_vectors": 1}),
					row(t, map[string]any{"instance": live, "keyword_spec_vectors": 1}),
				}},
				"duty_holds": {primaryKey: []string{"name"}, rows: []string{
					row(t, map[string]any{"name": "delivery-intake-delivery-events", "holder": "h0", "token": "", "expires_at": at(-time.Minute)}),
					row(t, map[string]any{"name": recoveryStartupFillHold, "holder": "h1", "token": "t1", "expires_at": at(-time.Minute)}),
				}},
				"duty_passes": {primaryKey: []string{"lease"}, rows: []string{
					row(t, map[string]any{"lease": "block-index", "boundary": at(-2 * time.Minute), "period_ns": 60000000000}),
					row(t, map[string]any{"lease": "server-processes", "boundary": at(-2 * time.Minute), "period_ns": 60000000000}),
				}},
				"text_tree_builds": {primaryKey: []string{"build_commit"},
					rows: []string{row(t, map[string]any{"build_commit": hCommit, "version": 10, "last_started": at(-30 * time.Minute)})}},
				"dashboard_builds":       {primaryKey: []string{"build"}, rows: []string{row(t, map[string]any{"build": "h-build", "entry": "/assets/index-h.js", "commit": ""})}},
				"dashboard_build_assets": {primaryKey: []string{"build", "path"}, rows: []string{row(t, map[string]any{"build": "h-build", "path": "/a.js"})}},
				"dashboard_assets":       {primaryKey: []string{"path"}, rows: []string{row(t, map[string]any{"path": "/a.js", "size": 1})}},
				"server_build_announcements": {primaryKey: []string{"seq"},
					rows: []string{row(t, map[string]any{"seq": 1, "commit": hCommit, "published_at": nil})}},
				"release_pass_receipts": {primaryKey: []string{"pass", "build"}, rows: []string{
					row(t, map[string]any{"pass": "decisions-phase-1", "build": hCommit, "completed_at": at(-5 * time.Minute)}),
					row(t, map[string]any{"pass": "version-counts-fill", "build": hCommit, "completed_at": at(-5 * time.Minute)}),
				}},
				"issue_facts_cursor": {primaryKey: []string{"name"}, rows: []string{
					row(t, map[string]any{"name": "events", "position": 41, "at": nil, "updated_at": at(-5 * time.Minute)}),
					row(t, map[string]any{"name": recoveryFactsAheadCursor, "position": 0, "at": at(-5 * time.Minute), "updated_at": at(-5 * time.Minute)}),
					row(t, map[string]any{"name": "stamped_builds_roll", "position": 0, "at": at(-5 * time.Minute), "updated_at": at(-5 * time.Minute)}),
				}},
				"search_text_versions_fill": {primaryKey: []string{"id"}, rows: []string{row(t, map[string]any{
					"id": 1, "event_id": 41, "event_at": at(-5 * time.Minute), "reach": at(-5 * time.Minute), "holder": "h1", "token": "t1", "rules": 3,
					"updated_at": at(-5 * time.Minute),
				})}},
				"suggestion_outcome_cursor": {primaryKey: []string{"singleton"}, rows: []string{row(t, map[string]any{"singleton": true, "event_id": 41})}},
				"write_suggestions": {primaryKey: []string{"id"}, rows: []string{
					row(t, map[string]any{"id": "w1", "swept": true, "outcome": "ignored"}),
					row(t, map[string]any{"id": "w2", "swept": true, "outcome": "acted_on"}),
				}},
				"meaning_vectors":         {partitioned: true, schema: map[string]map[string]string{"column": {"project_key": "text not null"}}},
				"meaning_vectors_default": {primaryKey: []string{"id"}, partitionOf: "meaning_vectors"},
				"text_trees": {primaryKey: treeKey, partitioned: true, rows: []string{
					row(t, map[string]any{"sum": `\x01`, "mode": 0, "version": 8, "tableoid": "text_trees_legacy"}),
					row(t, map[string]any{"sum": `\x02`, "mode": 0, "version": 10, "tableoid": "text_trees_v10"}),
				}},
				"text_trees_legacy": {primaryKey: treeKey, partitionOf: "text_trees", treeTo: 9},
				"text_trees_v10":    {primaryKey: treeKey, partitionOf: "text_trees", treeFrom: &ten, treeTo: 11},
			}
		}
		snapshot := func(t *testing.T, in startupInputs) recoveryStartupSnapshot {
			t.Helper()
			snap := recoveryStartupSnapshot{Now: now, Tables: map[string]recoveryStartupTable{}}
			for name, fixture := range in {
				schema := fixture.schema
				if schema == nil && len(fixture.primaryKey) > 0 {
					schema = map[string]map[string]string{"column": {fixture.primaryKey[0]: "text not null"}}
				}
				read, err := recoveryStartupTableOf(fixture.primaryKey, fixture.rows, schema)
				if err != nil {
					t.Fatal(err)
				}
				read.Kind, read.PartitionOf = "r", fixture.partitionOf
				if fixture.partitioned {
					read.Kind = "p"
				}
				snap.Tables[name] = read
			}
			for name, fixture := range in {
				if fixture.partitionOf != "text_trees" {
					continue
				}
				p := recoveryTreePartition{Name: name, From: fixture.treeFrom, To: fixture.treeTo, Rows: []string{}}
				for _, row := range snap.Tables["text_trees"].Rows {
					if recoveryStartupString(recoveryStartupDecode(row), "tableoid") == name {
						p.Rows = append(p.Rows, row.Key)
					}
				}
				snap.TextTreePartitions = append(snap.TextTreePartitions, p)
			}
			return snap
		}
		record := func(t *testing.T, commit string, expectation any) []byte {
			t.Helper()
			selection := map[string]any{"selected": map[string]any{"tag": "legion-envoy-v0.0.1", "tag_commit": commit,
				"index_digest": "sha256:" + strings.Repeat("1", 64), "amd64_platform_digest": "sha256:" + strings.Repeat("2", 64)}}
			if expectation != nil {
				selection["startup_expectation"] = expectation
			}
			return []byte(row(t, selection))
		}
		t.Run("selection-record", func(t *testing.T) {
			want := recoveryStartupExpectation{Migrations: []string{"20261220000000_control.up.sql"}, RecoveryOnly: []string{"control_recovery_only"}}
			got, err := recoveryParseSelectionRecord(record(t, rCommit, want), rCommit)
			if err != nil || !slices.Equal(got.Migrations, want.Migrations) || !slices.Equal(got.RecoveryOnly, want.RecoveryOnly) {
				t.Fatalf("the record of the run's commit was read as %+v, %v; want %+v", got, err, want)
			}
			for name, refused := range map[string]struct {
				raw   []byte
				named string
			}{
				"of-another-commit":     {record(t, otherCommit, want), `selects commit "` + otherCommit + `"`},
				"without-expectation":   {record(t, rCommit, nil), "holds no startup_expectation"},
				"without-migrations":    {record(t, rCommit, map[string]any{"recovery_only": []string{}}), "holds no migrations list"},
				"without-recovery-only": {record(t, rCommit, map[string]any{"migrations": []string{}}), "holds no recovery_only list"},
				"not-json":              {[]byte("{"), "read the selection record"},
			} {
				if _, err := recoveryParseSelectionRecord(refused.raw, rCommit); err == nil || !strings.Contains(err.Error(), refused.named) {
					t.Errorf("a record %s was not refused naming %q: %v", name, refused.named, err)
				}
			}
		})
		for name, selected := range map[string]recoveryStartupExpectation{
			"applies-none": {Migrations: []string{}, RecoveryOnly: []string{}},
			"applies-two-and-creates-a-table": {
				Migrations:   []string{"20261220000000_control_first.up.sql", "20261220000001_control_second.up.sql"},
				RecoveryOnly: []string{"control_recovery_only"},
			},
		} {
			t.Run(name, func(t *testing.T) {
				expectation, err := recoveryParseSelectionRecord(record(t, rCommit, selected), rCommit)
				if err != nil {
					t.Fatal(err)
				}
				startup := func(t *testing.T) startupInputs {
					in := base(t)
					for _, name := range expectation.Migrations {
						version, _, _ := strings.Cut(name, "_")
						number, err := strconv.ParseInt(version, 10, 64)
						if err != nil {
							t.Fatalf("migration %s names no version: %v", name, err)
						}
						in["schema_migrations"].rows = append(in["schema_migrations"].rows, row(t, map[string]any{"version": number, "name": name, "checksum": "bb"}))
					}
					in["server_processes"].rows = []string{
						in["server_processes"].rows[1],
						row(t, map[string]any{"instance": own, "commit": rCommit, "dashboard_build": "r-build", "heartbeat_at": at(0)}),
					}
					in["server_process_keyword_spec_vectors"].rows = []string{
						in["server_process_keyword_spec_vectors"].rows[1],
						row(t, map[string]any{"instance": own, "keyword_spec_vectors": 2}),
					}
					fill := in["duty_holds"].rows[1]
					in["duty_holds"].rows[1] = with(t, with(t, with(t, fill, "holder", "r1"), "token", "t2"), "expires_at", at(time.Minute))
					in["duty_holds"].rows = append(in["duty_holds"].rows, row(t, map[string]any{
						"name": recoveryStartupOutboxHold, "holder": "r2", "token": "r-host/1", "expires_at": at(6 * time.Second), "token_write": "w2"}))
					in["duty_passes"].rows = []string{
						in["duty_passes"].rows[0],
						row(t, map[string]any{"lease": "maintenance-sweep", "boundary": at(0), "period_ns": 60000000000}),
						with(t, in["duty_passes"].rows[1], "boundary", at(-time.Minute)),
						row(t, map[string]any{"lease": "refs-forms-result", "boundary": at(0), "period_ns": 30000000000}),
					}
					in["text_tree_builds"].rows = []string{
						row(t, map[string]any{"build_commit": "00000000000000000000000000000000000c0a00", "version": nil, "last_started": at(-time.Hour)}),
						with(t, in["text_tree_builds"].rows[0], "last_started", at(0)),
						row(t, map[string]any{"build_commit": rCommit, "version": 10, "last_started": at(0)}),
					}
					in["dashboard_builds"].rows = append(in["dashboard_builds"].rows, row(t, map[string]any{"build": "r-build", "entry": "/assets/index-r.js", "commit": ""}))
					in["dashboard_build_assets"].rows = append(in["dashboard_build_assets"].rows, row(t, map[string]any{"build": "r-build", "path": "/b.js"}))
					in["dashboard_assets"].rows = append(in["dashboard_assets"].rows, row(t, map[string]any{"path": "/b.js", "size": 2}))
					in["server_build_announcements"].rows = append(in["server_build_announcements"].rows, row(t, map[string]any{"seq": 2, "commit": rCommit, "published_at": nil}))
					in["release_pass_receipts"].rows = append(in["release_pass_receipts"].rows,
						row(t, map[string]any{"pass": "decisions-phase-1", "build": rCommit, "completed_at": at(-30 * time.Second)}),
						row(t, map[string]any{"pass": "version-counts-fill", "build": rCommit, "completed_at": at(-30 * time.Second)}))
					for i, line := range in["issue_facts_cursor"].rows {
						in["issue_facts_cursor"].rows[i] = with(t, line, "updated_at", at(-30*time.Second))
					}
					in["issue_facts_cursor"].rows[1] = with(t, in["issue_facts_cursor"].rows[1], "at", at(-30*time.Second))
					held := with(t, with(t, in["search_text_versions_fill"].rows[0], "holder", "r1"), "reach", at(-2*time.Second))
					in["search_text_versions_fill"].rows[0] = with(t, held, "updated_at", at(-30*time.Second))
					for _, table := range expectation.RecoveryOnly {
						in[table] = &startupFixture{primaryKey: []string{"id"}, rows: []string{row(t, map[string]any{"id": 1})}}
					}
					in["meaning_vectors_rcv"] = &startupFixture{primaryKey: []string{"id"}, partitionOf: "meaning_vectors"}
					return in
				}
				changesOf := func(t *testing.T, expectation recoveryStartupExpectation, before, after startupInputs) []string {
					t.Helper()
					old := snapshot(t, before)
					old.Now = now.Add(-time.Minute)
					return recoveryStartupChanges(newRecoveryStartupContext(rCommit, expectation, old, snapshot(t, after)))
				}
				if changes := changesOf(t, recoveryStartupExpectation{}, base(t), base(t)); len(changes) != 0 {
					t.Fatalf("two equal snapshots differ: %v", changes)
				}
				if changes := changesOf(t, expectation, base(t), startup(t)); len(changes) != 0 {
					t.Fatalf("a startup that did only what its allowances and expectation permit was refused: %v", changes)
				}
				released := base(t)
				released["duty_holds"].rows = released["duty_holds"].rows[:1]
				if changes := changesOf(t, expectation, released, startup(t)); len(changes) != 0 {
					t.Fatalf("a startup that took the keyword fill's hold and the outbox's publisher hold where neither had a row was refused: %v", changes)
				}
				type control struct {
					name, table   string
					dependent     string
					before, after func(t *testing.T, in startupInputs)
				}
				var controls []control
				for _, table := range []string{"issues", "search_items", "merge_window_post_attempts", "events"} {
					first := func(in startupInputs) string { return in[table].rows[0] }
					controls = append(controls,
						control{name: "changed-row", table: table, after: func(t *testing.T, in startupInputs) {
							in[table].rows[0] = with(t, first(in), "control", "RCVCTLCC")
						}},
						control{name: "added-row", table: table, after: func(t *testing.T, in startupInputs) {
							in[table].rows = append(in[table].rows, with(t, first(in), in[table].primaryKey[0], "RCV-9"))
						}},
						control{name: "deleted-row", table: table, after: func(t *testing.T, in startupInputs) { in[table].rows = in[table].rows[1:] }},
						control{name: "added-column", table: table, after: func(t *testing.T, in startupInputs) {
							in[table].schema["column"]["control_added"] = "text"
						}},
						control{name: "redefined-column", table: table, after: func(t *testing.T, in startupInputs) {
							in[table].schema["column"][in[table].primaryKey[0]] += ` collate "C"`
						}},
						control{name: "added-trigger", table: table, after: func(t *testing.T, in startupInputs) {
							if in[table].schema["trigger"] == nil {
								in[table].schema["trigger"] = map[string]string{}
							}
							in[table].schema["trigger"]["control_added"] = "CREATE TRIGGER  AFTER UPDATE ON public." + table + " FOR EACH ROW EXECUTE FUNCTION control() enabled O"
						}},
						control{name: "dropped-table", table: table, after: func(t *testing.T, in startupInputs) { delete(in, table) }},
					)
				}
				addSchema := func(table, kind, name, definition string) func(*testing.T, startupInputs) {
					return func(t *testing.T, in startupInputs) {
						if in[table].schema[kind] == nil {
							in[table].schema[kind] = map[string]string{}
						}
						in[table].schema[kind][name] = definition
					}
				}
				controls = append(controls,
					control{name: "nullable-column-added", table: "merge_window_post_attempts", after: func(t *testing.T, in startupInputs) {
						addSchema("merge_window_post_attempts", "column", "success_held_until", "timestamp with time zone")(t, in)
						for i, line := range in["merge_window_post_attempts"].rows {
							in["merge_window_post_attempts"].rows[i] = with(t, line, "success_held_until", nil)
						}
					}},
				)
				set := func(table string, i int, column string, value any) func(*testing.T, startupInputs) {
					return func(t *testing.T, in startupInputs) { in[table].rows[i] = with(t, in[table].rows[i], column, value) }
				}
				add := func(table string, columns map[string]any) func(*testing.T, startupInputs) {
					return func(t *testing.T, in startupInputs) { in[table].rows = append(in[table].rows, row(t, columns)) }
				}
				controls = append(controls,
					control{name: "changed-row", table: "schema_migrations", after: set("schema_migrations", 0, "checksum", "cc")},
					control{name: "row-of-no-expected-migration", table: "schema_migrations",
						after: add("schema_migrations", map[string]any{"version": 20991231235959, "name": "20991231235959_unreviewed.up.sql"})},
					control{name: "pruned-before-ten-minutes", table: "server_processes", after: func(t *testing.T, in startupInputs) {
						in["server_processes"].rows = in["server_processes"].rows[1:]
					}},
					control{name: "heartbeat-of-another-instance", table: "server_processes", after: set("server_processes", 0, "heartbeat_at", at(0))},
					control{name: "row-of-another-commit", table: "server_processes",
						after: add("server_processes", map[string]any{"instance": "0195d1a0-3242-7000-8000-0000000000a4", "commit": otherCommit, "heartbeat_at": at(0)})},
					control{name: "second-row-of-its-commit", table: "server_processes",
						after: add("server_processes", map[string]any{"instance": "0195d1a0-3242-7000-8000-0000000000a5", "commit": rCommit, "heartbeat_at": at(0)})},
					control{name: "row-of-a-live-instance-deleted", table: "server_process_keyword_spec_vectors", after: func(t *testing.T, in startupInputs) {
						in["server_process_keyword_spec_vectors"].rows = in["server_process_keyword_spec_vectors"].rows[1:]
					}},
					control{name: "row-of-another-instance", table: "server_process_keyword_spec_vectors",
						after: add("server_process_keyword_spec_vectors", map[string]any{"instance": "0195d1a0-3242-7000-8000-0000000000a4", "keyword_spec_vectors": 2})},
					control{name: "another-hold-changed", table: "duty_holds", after: set("duty_holds", 0, "token", "t9")},
					control{name: "another-hold-added", table: "duty_holds",
						after: add("duty_holds", map[string]any{"name": "delivery-intake-delivery-jobs", "holder": "r3", "token": "", "expires_at": at(time.Minute)})},
					control{name: "outbox-hold-taken-over", table: "duty_holds", before: add("duty_holds", map[string]any{
						"name": recoveryStartupOutboxHold, "holder": "h2", "token": "h-host/2", "expires_at": at(-time.Minute), "token_write": "w1"})},
					control{name: "fill-hold-released", table: "duty_holds", dependent: "search_text_versions_fill", after: func(t *testing.T, in startupInputs) {
						in["duty_holds"].rows = slices.Delete(in["duty_holds"].rows, 1, 2)
					}},
					control{name: "boundary-moved-backward", table: "duty_passes", after: set("duty_passes", 2, "boundary", at(-3*time.Minute))},
					control{name: "held-lease-passed", table: "duty_passes", after: set("duty_passes", 0, "boundary", at(0))},
					control{name: "period-changed", table: "duty_passes", after: set("duty_passes", 2, "period_ns", 1)},
					control{name: "row-of-another-commit", table: "text_tree_builds",
						after: add("text_tree_builds", map[string]any{"build_commit": otherCommit, "version": 10, "last_started": at(0)})},
					control{name: "version-changed", table: "text_tree_builds", after: set("text_tree_builds", 1, "version", 11)},
					control{name: "build-no-own-registry-row-names", table: "dashboard_builds",
						after: add("dashboard_builds", map[string]any{"build": "x-build", "entry": "/assets/index-x.js", "commit": ""})},
					control{name: "build-of-its-commit-no-own-registry-row-names", table: "dashboard_builds",
						after: add("dashboard_builds", map[string]any{"build": "x-build", "entry": "/assets/index-x.js", "commit": rCommit})},
					control{name: "existing-build-restamped", table: "dashboard_builds", after: set("dashboard_builds", 0, "last_started_at", at(0))},
					control{name: "asset-row-of-another-build", table: "dashboard_build_assets", after: add("dashboard_build_assets", map[string]any{"build": "h-build", "path": "/b.js"})},
					control{name: "asset-of-no-own-build", table: "dashboard_assets", after: add("dashboard_assets", map[string]any{"path": "/c.js", "size": 3})},
					control{name: "row-of-another-commit", table: "server_build_announcements",
						after: add("server_build_announcements", map[string]any{"seq": 3, "commit": otherCommit, "published_at": nil})},
					control{name: "earlier-row-published", table: "server_build_announcements", after: set("server_build_announcements", 0, "published_at", at(0))},
					control{name: "receipt-of-another-build", table: "release_pass_receipts",
						after: add("release_pass_receipts", map[string]any{"pass": "version-counts-fill", "build": otherCommit, "completed_at": at(-30 * time.Second)})},
					control{name: "existing-receipt-renewed", table: "release_pass_receipts", after: set("release_pass_receipts", 0, "completed_at", at(-30*time.Second))},
					control{name: "position-moved", table: "issue_facts_cursor", after: set("issue_facts_cursor", 0, "position", 42)},
					control{name: "events-at-set", table: "issue_facts_cursor", after: set("issue_facts_cursor", 0, "at", at(-30*time.Second))},
					control{name: "ahead-at-moved-backward", table: "issue_facts_cursor", after: set("issue_facts_cursor", 1, "at", at(-10*time.Minute))},
					control{name: "ahead-at-past-the-after-snapshot", table: "issue_facts_cursor", after: set("issue_facts_cursor", 1, "at", at(time.Second))},
					control{name: "stamped-before-the-before-snapshot", table: "issue_facts_cursor", after: set("issue_facts_cursor", 0, "updated_at", at(-2*time.Minute))},
					control{name: "roll-at-moved", table: "issue_facts_cursor", after: set("issue_facts_cursor", 2, "at", at(-30*time.Second))},
					control{name: "event-id-moved", table: "search_text_versions_fill", after: set("search_text_versions_fill", 0, "event_id", 42)},
					control{name: "event-at-moved", table: "search_text_versions_fill", after: set("search_text_versions_fill", 0, "event_at", at(-30*time.Second))},
					control{name: "reach-within-the-margin-of-the-after-snapshot", table: "search_text_versions_fill",
						after: set("search_text_versions_fill", 0, "reach", at(-recoveryStartupReachMargin/2))},
					control{name: "reach-moved-backward", table: "search_text_versions_fill", after: set("search_text_versions_fill", 0, "reach", at(-10*time.Minute))},
					control{name: "token-changed", table: "search_text_versions_fill", after: set("search_text_versions_fill", 0, "token", "t2")},
					control{name: "holder-of-no-fill-hold", table: "search_text_versions_fill", after: set("search_text_versions_fill", 0, "holder", "h9")},
					control{name: "rules-changed", table: "search_text_versions_fill", after: set("search_text_versions_fill", 0, "rules", 2)},
					control{name: "cursor-moved", table: "suggestion_outcome_cursor", after: set("suggestion_outcome_cursor", 0, "event_id", 40)},
					control{name: "swept-true-to-false", table: "write_suggestions", after: set("write_suggestions", 1, "swept", false)},
					control{name: "outcome-changed", table: "write_suggestions", after: set("write_suggestions", 0, "outcome", "overridden")},
					control{name: "table-no-expectation-creates", table: "control_new", after: func(t *testing.T, in startupInputs) {
						in["control_new"] = &startupFixture{primaryKey: []string{"id"}}
					}},
					control{name: "partition-of-another-table", table: "issues_p1", after: func(t *testing.T, in startupInputs) {
						in["issues_p1"] = &startupFixture{primaryKey: []string{"id"}, partitionOf: "issues"}
					}},
					control{name: "partition-gone", table: "meaning_vectors_default", after: func(t *testing.T, in startupInputs) { delete(in, "meaning_vectors_default") }},
					control{name: "partition-dropped", table: "text_trees_legacy", dependent: "text_trees", after: func(t *testing.T, in startupInputs) {
						delete(in, "text_trees_legacy")
						in["text_trees"].rows = in["text_trees"].rows[1:]
					}},
					control{name: "partition-of-another-version", table: "text_trees_v11", after: func(t *testing.T, in startupInputs) {
						eleven := 11
						in["text_trees_v11"] = &startupFixture{primaryKey: treeKey, partitionOf: "text_trees", treeFrom: &eleven, treeTo: 12}
					}},
					control{name: "bound-changed", table: "text_trees_legacy", after: func(t *testing.T, in startupInputs) { in["text_trees_legacy"].treeTo = 10 }},
					control{name: "row-moved-to-another-partition", table: "text_trees", after: set("text_trees", 0, "tableoid", "text_trees_v10")},
					control{name: "tree-added", table: "text_trees",
						after: add("text_trees", map[string]any{"sum": `\x03`, "mode": 0, "version": 10, "tableoid": "text_trees_v10"})},
				)
				for _, c := range controls {
					t.Run(c.table+"/"+c.name, func(t *testing.T) {
						old, next := base(t), startup(t)
						if c.before != nil {
							c.before(t, old)
						}
						if c.after != nil {
							c.after(t, next)
						}
						changes := changesOf(t, expectation, old, next)
						if len(changes) == 0 {
							t.Fatal("the change was accepted")
						}
						named := map[string]bool{}
						for _, change := range changes {
							table, _, _ := strings.Cut(strings.TrimPrefix(change, "table "), ": ")
							named[table] = true
							if table != c.table && (c.dependent == "" || table != c.dependent) {
								t.Errorf("a change to table %s was named %q", c.table, change)
							}
							if strings.Contains(change, "RCVCTL") {
								t.Errorf("a change holds a stored value: %q", change)
							}
						}
						for _, table := range []string{c.table, c.dependent} {
							if table != "" && !named[table] {
								t.Errorf("the change was not named under table %s: %v", table, changes)
							}
						}
					})
				}
				withoutOwn := func(in startupInputs, trees int) startupInputs {
					delete(in, "text_trees_v10")
					in["text_trees"].rows = in["text_trees"].rows[:trees]
					return in
				}
				ownPartition := func(t *testing.T) startupInputs {
					in := startup(t)
					in["text_trees"].rows = in["text_trees"].rows[:1]
					return in
				}
				if changes := changesOf(t, expectation, withoutOwn(base(t), 1), ownPartition(t)); len(changes) != 0 {
					t.Errorf("the partition the image's boot makes for its own display tree version was refused: %v", changes)
				}
				if changes := changesOf(t, expectation, withoutOwn(base(t), 1), startup(t)); len(changes) != 1 ||
					!strings.HasPrefix(changes[0], "table text_trees: row {") || !strings.Contains(changes[0], "version=10} added") {
					t.Errorf("a tree the startup stored in the partition of its own version was not judged as a row of text_trees: %v", changes)
				}
				otherVersion := ownPartition(t)
				otherVersion["text_tree_builds"].rows[2] = with(t, otherVersion["text_tree_builds"].rows[2], "version", 11)
				if changes := changesOf(t, expectation, withoutOwn(base(t), 1), otherVersion); !slices.Contains(changes, "table text_trees_v10: absent before the startup and present after it") {
					t.Errorf("a partition of a version other than the image's own was not refused by name: %v", changes)
				}
				if added, err := recoveryStartupMigrationsAdded(recoveryStartupMigrations(snapshot(t, base(t))), recoveryStartupMigrations(snapshot(t, startup(t))), expectation.Migrations); err != nil || len(added) != len(expectation.Migrations) {
					t.Fatalf("exactly the expected migrations, read from schema_migrations, were refused: added %d of %d, %v", len(added), len(expectation.Migrations), err)
				}
				recorded := []recoveryMigration{{Version: 1, Name: "0001_control.up.sql"}}
				applied := recoveryStartupMigrations(snapshot(t, startup(t)))[1:]
				unreviewed := []recoveryMigration{{Version: 20991231235959, Name: "20991231235959_unreviewed.up.sql"}}
				type variant struct {
					after []recoveryMigration
					named string
				}
				variants := map[string]variant{
					"one-more":            {slices.Concat(recorded, applied, unreviewed), "applied " + unreviewed[0].Name + ", which the expectation does not name"},
					"an-earlier-one-gone": {applied, "version 1 (0001_control.up.sql) is recorded no longer"},
				}
				if len(applied) > 0 {
					variants["one-fewer"] = variant{slices.Concat(recorded, applied[1:]), "did not apply " + applied[0].Name}
					variants["another"] = variant{slices.Concat(recorded, applied[1:], unreviewed), "did not apply " + applied[0].Name}
				}
				for name, v := range variants {
					if _, err := recoveryStartupMigrationsAdded(recorded, v.after, expectation.Migrations); err == nil || !strings.Contains(err.Error(), v.named) {
						t.Errorf("schema_migrations with %s migration was not refused naming %q: %v", name, v.named, err)
					}
				}
			})
		}
	})
	t.Run("owed-work", func(t *testing.T) {
		none := identifierOwed{}
		for _, entry := range recoveryOwedWork {
			none[entry.work] = 0
		}
		if names := none.names(); len(names) != 0 {
			t.Fatalf("a drained database was named as owing %v", names)
		}
		for _, entry := range recoveryOwedWork {
			owed := maps.Clone(none)
			owed[entry.work] = 2
			if names := owed.names(); !slices.Equal(names, []string{entry.work + ": 2"}) {
				t.Errorf("a database whose %s owes two rows was named as owing %v", entry.work, names)
			}
		}
		all := maps.Clone(none)
		for work := range all {
			all[work] = 1
		}
		if names := all.names(); len(names) != len(recoveryOwedWork) || !slices.IsSorted(names) {
			t.Errorf("every work owing a row was named as %v, not each once in name order", names)
		}
	})
	t.Run("window-opened-with-work-owed", func(t *testing.T) {
		owed := identifierOwed{"write_suggestions not swept": 1, "events past the suggestion outcome cursor": 0}
		_, _, err := identifierDrain(0, identifierRealDrainClock(t), func() (identifierOwed, error) { return owed, nil })
		if err == nil || !strings.Contains(err.Error(), "write_suggestions not swept: 1") || strings.Contains(err.Error(), "events past") {
			t.Errorf("a window opened with one suggestion owed was not refused naming it alone: %v", err)
		}
		reads := 0
		if _, _, err := identifierDrain(time.Minute, identifierRealDrainClock(t), func() (identifierOwed, error) {
			if reads++; reads == 1 {
				return owed, nil
			}
			return identifierOwed{"write_suggestions not swept": 0}, nil
		}); err != nil || reads != 2 {
			t.Errorf("a window whose owed suggestion was swept while it waited did not open after the sweep (reads %d): %v", reads, err)
		}
		failed := errors.New("control read failure")
		if _, _, err := identifierDrain(time.Minute, identifierRealDrainClock(t), func() (identifierOwed, error) { return nil, failed }); !errors.Is(err, failed) {
			t.Errorf("a read that failed was not answered: %v", err)
		}
	})
	t.Run("live-registry-rows", func(t *testing.T) {
		rows := []recoveryRegistryRow{
			{Instance: "0195d1a0-3242-7000-8000-0000000000b1", Commit: "c4e89ca54fe3c57179dc6560543df4f02b3ec28b", Age: recoveryStartupLiveWindow - time.Second},
			{Instance: "0195d1a0-3242-7000-8000-0000000000b2", Commit: "6cece6d2631cdcae657df24b08c873a9acc6e08d", Age: recoveryStartupLiveWindow},
		}
		live := recoveryLiveRegistryRows(rows)
		if len(live) != 1 || !strings.Contains(live[0], rows[0].Instance) || !strings.Contains(live[0], rows[0].Commit) {
			t.Errorf("a row that beat within the live window was not named alone, with its instance and commit: %v", live)
		}
		if live := recoveryLiveRegistryRows(rows[1:]); len(live) != 0 {
			t.Errorf("a row that last beat a live window ago was named live: %v", live)
		}
	})
	t.Run("fill-period-rows", func(t *testing.T) {
		boundary := time.Date(2026, time.December, 21, 7, 0, 0, 0, time.UTC)
		hour := recoveryFillPeriod.Nanoseconds()
		own := recoveryFillPassRow{Lease: recoveryFillLease, Boundary: boundary, PeriodNS: hour}
		period := recoveryFillPassRow{Lease: recoveryFillPeriodKey, Boundary: boundary, PeriodNS: hour}
		if err := recoveryFillRowsRefusal([]recoveryFillPassRow{own, period}, boundary); err != nil {
			t.Fatalf("the two rows a pass of the fill records were refused: %v", err)
		}
		laterPeriod, minutePeriod := period, own
		laterPeriod.Boundary = boundary.Add(time.Hour)
		minutePeriod.PeriodNS = time.Minute.Nanoseconds()
		another := recoveryFillPassRow{Lease: recoveryFillLease + "/60000000000", Boundary: boundary, PeriodNS: time.Minute.Nanoseconds()}
		for name, c := range map[string]struct {
			rows  []recoveryFillPassRow
			named string
		}{
			"no row":             {nil, "row " + recoveryFillLease + " is missing"},
			"the lease's row":    {[]recoveryFillPassRow{period}, "row " + recoveryFillLease + " is missing"},
			"the period's row":   {[]recoveryFillPassRow{own}, "row " + recoveryFillPeriodKey + " is missing"},
			"another hour":       {[]recoveryFillPassRow{own, laterPeriod}, "row " + recoveryFillPeriodKey + " holds boundary 2026-12-21T08:00:00Z, not 2026-12-21T07:00:00Z"},
			"another period":     {[]recoveryFillPassRow{minutePeriod, period}, "row " + recoveryFillLease + " holds period_ns 60000000000, not 3600000000000"},
			"a row of a minute":  {[]recoveryFillPassRow{own, period, another}, "row " + another.Lease + " records another period than the fill's"},
			"one row of the two": {[]recoveryFillPassRow{own, own}, "row " + recoveryFillPeriodKey + " is missing"},
		} {
			if err := recoveryFillRowsRefusal(c.rows, boundary); err == nil || !strings.Contains(err.Error(), c.named) {
				t.Errorf("%s: the fill's rows were not refused naming %q: %v", name, c.named, err)
			}
		}
	})
	t.Run("fill-pass-lines", func(t *testing.T) {
		const logged = `time=2026-12-21T07:54:42.389Z level=INFO msg="dispatch: display tree fill" version=8 texts=66 batches=1 finished=true seconds=0.169826953
time=2026-12-21T07:54:42.391Z level=INFO msg="dispatch duty: leased pass ran" lease=text-tree-fill due=2026-12-21T07:54:41.328785701Z period=2026-12-21T07:00:00Z
time=2026-12-21T07:54:46.457Z level=INFO msg="dispatch duty: leased pass skipped" lease=text-tree-fill due=2026-12-21T07:54:45.482965416Z period=2026-12-21T07:00:00Z
time=2026-12-21T07:55:00.002Z level=INFO msg="dispatch duty: leased pass ran" lease=refs-forms-result due=2026-12-21T07:55:00Z period=2026-12-21T07:55:00Z
time=2026-12-21T08:01:02.004Z level=INFO msg="dispatch duty: leased pass skipped" lease=text-tree-fill
time=2026-12-21T08:01:03.005Z level=INFO msg="dispatch duty: leased pass ran" lease=text-tree-fill due=2026-12-21T08:01:01.5Z period=2026-12-21T08:00:00Z`
		lines, err := recoveryParseFillPassLines("bin-w-1.log", logged)
		if err != nil || len(lines) != 2 || lines[0].Log != "bin-w-1.log" ||
			!lines[0].Period.Equal(time.Date(2026, time.December, 21, 7, 0, 0, 0, time.UTC)) ||
			!lines[1].Period.Equal(time.Date(2026, time.December, 21, 8, 0, 0, 0, time.UTC)) {
			t.Fatalf("the two passes of the fill that ran were not read alone, with their periods: %v %+v", err, lines)
		}
		if period, passes, err := recoveryFillPassSince(lines, time.Time{}); err != nil || !period.Equal(lines[1].Period) || len(passes) != 2 {
			t.Errorf("the period of the last pass was not read with every pass since the start: %v %v %d", err, period, len(passes))
		}
		if period, passes, err := recoveryFillPassSince(lines, lines[0].At); err != nil || !period.Equal(lines[1].Period) || len(passes) != 1 || passes[0].Line != lines[1].Line {
			t.Errorf("the pass logged after a removal was not read alone: %v %v %+v", err, period, passes)
		}
		if _, _, err := recoveryFillPassSince(lines, lines[1].At); err == nil || !strings.Contains(err.Error(), "no W or H process logged a pass of "+recoveryFillLease+" after") {
			t.Errorf("a removal with no pass logged since the last was not refused by name: %v", err)
		}
		if _, err := recoveryParseFillPassLines("bin-h-2.log", `time=later level=INFO msg="dispatch duty: leased pass ran" lease=text-tree-fill due=x period=2026-12-21T08:00:00Z`); err == nil ||
			!strings.Contains(err.Error(), "bin-h-2.log") {
			t.Errorf("a pass whose time does not parse was not refused naming its log: %v", err)
		}
	})
	t.Run("fill-owed-work", func(t *testing.T) {
		works := func(work []struct{ work, count string }) []string {
			names := make([]string, len(work))
			for i, entry := range work {
				names[i] = entry.work
			}
			return names
		}
		all := works(recoveryOwedWork)
		for _, work := range recoveryFillOwedWork {
			if !slices.Contains(all, work) {
				t.Errorf("the fill's %q is not owed work", work)
			}
		}
		for _, fillPass := range []string{idRefRecoveryFillNatural, idRefRecoveryFillForced, idRefRecoveryFillRetention} {
			if got := works(recoveryOwedWorkFor(fillPass)); !slices.Equal(got, all) {
				t.Errorf("a %s run waits on %v, not every owed work", fillPass, got)
			}
		}
		want := slices.DeleteFunc(slices.Clone(all), func(work string) bool { return slices.Contains(recoveryFillOwedWork, work) })
		if got := works(recoveryOwedWorkFor(idRefRecoveryFillControl)); !slices.Equal(got, want) {
			t.Errorf("the negative control waits on %v, not every owed work but the fill's", got)
		}
	})
	t.Run("fill-control-finding", func(t *testing.T) {
		table := func(primaryKey []string, rows ...string) recoveryStartupTable {
			t.Helper()
			built, err := recoveryStartupTableOf(primaryKey, rows, map[string]map[string]string{})
			if err != nil {
				t.Fatal(err)
			}
			return built
		}
		tree := []string{"sum", "mode", "version"}
		snapshot := func(trees, cursors []string) recoveryStartupSnapshot {
			return recoveryStartupSnapshot{Tables: map[string]recoveryStartupTable{
				"text_trees": table(tree, trees...), "text_tree_rebuild": table([]string{"version"}, cursors...),
			}}
		}
		wTree, wCursor := `{"sum":"\\x01","mode":0,"version":8,"tableoid":"text_trees_legacy"}`, `{"version":8,"through":"2026-12-21T07:54:42Z","done":true}`
		before := snapshot([]string{wTree}, []string{wCursor})
		after := snapshot([]string{wTree, `{"sum":"\\x02","mode":0,"version":10,"tableoid":"text_trees_v10"}`, `{"sum":"\\x03","mode":2,"version":10,"tableoid":"text_trees_v10"}`},
			[]string{wCursor, `{"version":10,"through":"2026-12-21T08:01:02Z","done":true}`})
		if finding := recoveryFillControlFinding(before, after, 10); !strings.HasPrefix(finding, "added 2 display trees at version 10, the first text_trees row {sum=sha256=") ||
			!strings.HasSuffix(finding, ", and the cursor of its fill, text_tree_rebuild row {version=10}") {
			t.Errorf("the trees and cursor a startup added were not named: %q", finding)
		}
		if finding := recoveryFillControlFinding(before, before, 10); finding != "" {
			t.Errorf("a startup that added nothing was named as adding %q", finding)
		}
		older := snapshot([]string{wTree, `{"sum":"\\x02","mode":0,"version":8,"tableoid":"text_trees_legacy"}`}, []string{wCursor})
		if finding := recoveryFillControlFinding(before, older, 10); finding != "" {
			t.Errorf("a tree of another version was named as one of version 10: %q", finding)
		}
	})
	t.Run("forced-retention", func(t *testing.T) {
		table := func(primaryKey []string, rows ...string) recoveryStartupTable {
			t.Helper()
			built, err := recoveryStartupTableOf(primaryKey, rows, map[string]map[string]string{})
			if err != nil {
				t.Fatal(err)
			}
			return built
		}
		tree := []string{"sum", "mode", "version"}
		snapshot := func(partitions []recoveryTreePartition, trees, cursors []string) recoveryStartupSnapshot {
			t.Helper()
			snap := recoveryStartupSnapshot{Tables: map[string]recoveryStartupTable{
				"text_trees": table(tree, trees...), "text_tree_rebuild": table([]string{"version"}, cursors...),
			}}
			parent := snap.Tables["text_trees"]
			parent.Kind = "p"
			snap.Tables["text_trees"] = parent
			for _, p := range partitions {
				p.Rows = []string{}
				for _, row := range parent.Rows {
					if recoveryStartupString(recoveryStartupDecode(row), "tableoid") == p.Name {
						p.Rows = append(p.Rows, row.Key)
					}
				}
				snap.TextTreePartitions = append(snap.TextTreePartitions, p)
				partition := table(tree)
				partition.Kind, partition.PartitionOf = "r", "text_trees"
				snap.Tables[p.Name] = partition
			}
			return snap
		}
		ten := 10
		legacy, v10 := recoveryTreePartition{Name: "text_trees_legacy", To: 9}, recoveryTreePartition{Name: "text_trees_v10", From: &ten, To: 11}
		w1, w2 := `{"sum":"\\x01","mode":0,"version":8,"tableoid":"text_trees_legacy"}`, `{"sum":"\\x02","mode":2,"version":8,"tableoid":"text_trees_legacy"}`
		h1 := `{"sum":"\\x03","mode":0,"version":10,"tableoid":"text_trees_v10"}`
		c8, c10 := `{"version":8,"through":"2026-12-21T08:55:28Z","done":true}`, `{"version":10,"through":"2026-12-21T08:55:37Z","done":true}`
		before := snapshot([]recoveryTreePartition{legacy, v10}, []string{w1, w2, h1}, []string{c8, c10})
		retained := snapshot([]recoveryTreePartition{v10}, []string{h1}, []string{c10})
		keyOf := func(table string, row int) string { return before.Tables[table].Rows[row].Key }
		const body = `{"id":"c1","body":"W seeded comment initial."}`
		judged := func(from, to recoveryStartupSnapshot, predict func(recoveryStartupSnapshot, int64) ([]string, map[string][]string), edit func(r *recoveryRetention)) []string {
			r := &recoveryRetention{Bound: 10, Partitions: from.TextTreePartitions}
			r.SelectedPartitions, r.Selected = predict(from, 10)
			r.RDropped, r.R = recoveryDroppedPartitions(from, to), recoveryDeletedRows(from.Tables, to.Tables)
			r.BDropped, r.B = recoveryDroppedPartitions(from, to), recoveryDeletedRows(from.Tables, to.Tables)
			for _, row := range from.Tables["text_trees"].Rows {
				if version, _ := recoveryStartupInt(recoveryStartupDecode(row), "version"); version == 10 {
					r.Kept = append(r.Kept, row.Key)
				}
			}
			r.Owners = []recoveryRetentionOwner{{Kind: "comment", ID: "c1", Read: "/api/v2/comments/c1", texts: []string{"W seeded comment initial."}}}
			r.Reads = recoveryRetentionReads(r.Owners)
			r.Reads[0].BStatus, r.Reads[0].RStatus, r.Reads[0].bBody, r.Reads[0].rBody = http.StatusOK, http.StatusOK, []byte(body), []byte(body)
			if edit != nil {
				edit(r)
			}
			return recoveryRetentionProblems(r, 10)
		}
		rowRule := func(from recoveryStartupSnapshot, bound int64) ([]string, map[string][]string) {
			rows := map[string][]string{}
			for _, table := range recoveryRetentionTables {
				rows[table] = []string{}
				for _, row := range from.Tables[table].Rows {
					if version, _ := recoveryStartupInt(recoveryStartupDecode(row), "version"); version < bound {
						rows[table] = append(rows[table], row.Key)
					}
				}
			}
			return []string{}, rows
		}
		if problems := judged(before, retained, recoveryRetentionSelection, nil); problems == nil || len(problems) != 0 {
			t.Fatalf("a retention that dropped exactly the partitions at or below the bound and deleted exactly the cursors below it, the same on R and B, was refused, or its record would hold null for its problems: %#v", problems)
		}
		if partitions, selected := recoveryRetentionSelection(before, 10); !slices.Equal(partitions, []string{legacy.Name}) ||
			!slices.Equal(selected["text_trees"], []string{keyOf("text_trees", 0), keyOf("text_trees", 1)}) || !slices.Equal(selected["text_tree_rebuild"], []string{keyOf("text_tree_rebuild", 0)}) {
			t.Fatalf("the legacy partition, its trees and the cursor below version 10 were not predicted alone: %v %v", partitions, selected)
		}
		for name, c := range map[string]struct {
			edit  func(r *recoveryRetention)
			named []string
		}{
			"an extra deleted row": {
				edit: func(r *recoveryRetention) { r.R["text_trees"] = append(r.R["text_trees"], keyOf("text_trees", 2)) },
				named: []string{
					"R deleted row " + keyOf("text_trees", 2) + " of text_trees, which the prediction keeps",
					"R deleted row " + keyOf("text_trees", 2) + " of text_trees, which B kept",
					"R deleted the tree " + keyOf("text_trees", 2) + " at version 10, which H wrote"},
			},
			"a predicted row kept": {
				edit: func(r *recoveryRetention) { r.R["text_trees"] = r.R["text_trees"][1:] },
				named: []string{
					"R kept row " + keyOf("text_trees", 0) + " of text_trees, which the prediction deletes",
					"B deleted row " + keyOf("text_trees", 0) + " of text_trees, which R kept"},
			},
			"B kept a cursor": {
				edit: func(r *recoveryRetention) { r.B["text_tree_rebuild"] = nil },
				named: []string{
					"B kept row " + keyOf("text_tree_rebuild", 0) + " of text_tree_rebuild, which the prediction deletes",
					"R deleted row " + keyOf("text_tree_rebuild", 0) + " of text_tree_rebuild, which B kept"},
			},
			"a partition above the bound dropped": {
				edit:  func(r *recoveryRetention) { r.BDropped = append(r.BDropped, v10.Name) },
				named: []string{"B dropped text_trees_v10 [10, 11), whose upper bound 11 is above the bound 10"},
			},
			"a prediction that keeps a partition at or below the bound": {
				edit:  func(r *recoveryRetention) { r.SelectedPartitions = []string{} },
				named: []string{"the prediction keeps text_trees_legacy [MINVALUE, 9), whose upper bound 9 is at or below the bound 10"},
			},
			"a prediction that drops a partition above the bound": {
				edit:  func(r *recoveryRetention) { r.SelectedPartitions = append(r.SelectedPartitions, v10.Name) },
				named: []string{"the prediction drops text_trees_v10 [10, 11), whose upper bound 11 is above the bound 10"},
			},
			"a planted answer difference": {
				edit: func(r *recoveryRetention) {
					r.Reads[0].rBody = []byte(`{"id":"c1","body":"W seeded comment initial.","planted":1}`)
				},
				named: []string{"display read /api/v2/comments/c1: R's answer differs from B's at $.planted"},
			},
			"an answer without the text": {
				edit: func(r *recoveryRetention) {
					r.Reads[0].rBody, r.Reads[0].bBody = []byte(`{"id":"c1"}`), []byte(`{"id":"c1"}`)
				},
				named: []string{"display read /api/v2/comments/c1 does not answer every text of comment c1"},
			},
			"a read refused": {
				edit:  func(r *recoveryRetention) { r.Reads[0].RStatus = http.StatusNotFound },
				named: []string{"display read /api/v2/comments/c1: R answered 404 and B 200"},
			},
			"a row no read answers": {
				edit: func(r *recoveryRetention) {
					r.Owners = append(r.Owners, recoveryRetentionOwner{Kind: "message", ID: "m1"})
				},
				named: []string{"no display read of the case answers message m1, which holds the text of a tree retention deletes"},
			},
			"an unaged window": {
				edit:  func(r *recoveryRetention) { r.Bound = 8 },
				named: []string{"retainBoundQuery keeps version 8 before R starts, not 10: the legacy window has not aged"},
			},
		} {
			problems := judged(before, retained, recoveryRetentionSelection, c.edit)
			for _, named := range c.named {
				if !slices.Contains(problems, named) {
					t.Errorf("%s: not refused naming %q: %v", name, named, problems)
				}
			}
		}

		wide := recoveryTreePartition{Name: "text_trees_legacy", To: 11}
		inWide := strings.Replace(h1, `"tableoid":"text_trees_v10"`, `"tableoid":"text_trees_legacy"`, 1)
		straddled := snapshot([]recoveryTreePartition{wide}, []string{w1, w2, inWide}, []string{c8, c10})
		straddledAfter := snapshot([]recoveryTreePartition{wide}, []string{w1, w2, inWide}, []string{c10})
		byRowRule := judged(straddled, straddledAfter, rowRule, nil)
		for _, row := range []int{0, 1} {
			named := "the prediction deletes row " + straddled.Tables["text_trees"].Rows[row].Key +
				" of text_trees_legacy [MINVALUE, 11), whose upper bound 11 is above the bound 10, so retention keeps it whole"
			if !slices.Contains(byRowRule, named) {
				t.Errorf("a prediction by the row rule that deletes a tree of a partition the bound keeps was not refused naming %q: %v", named, byRowRule)
			}
		}
		if byPartition := judged(straddled, straddledAfter, recoveryRetentionSelection, nil); !slices.Equal(byPartition,
			[]string{"retention at bound 10 drops no partition of text_trees that holds a tree"}) {
			t.Errorf("the prediction by partition of a retention that keeps a legacy partition above the bound was refused for more than dropping no tree: %v", byPartition)
		}

		rowsDeleted := judged(before, snapshot([]recoveryTreePartition{legacy, v10}, []string{h1}, []string{c10}), recoveryRetentionSelection, nil)
		if want := []string{
			"R left text_trees_legacy [MINVALUE, 9) undropped, though its upper bound 9 is at or below the bound 10",
			"B left text_trees_legacy [MINVALUE, 9) undropped, though its upper bound 9 is at or below the bound 10",
		}; !slices.Equal(rowsDeleted, want) {
			t.Errorf("a retention that deleted the rows of a partition at or below the bound and left the partition was not refused naming it alone: %v", rowsDeleted)
		}
		kept := judged(before, snapshot([]recoveryTreePartition{legacy, v10}, []string{w1, w2, h1}, []string{c10}), recoveryRetentionSelection, nil)
		for _, named := range []string{
			"R left text_trees_legacy [MINVALUE, 9) undropped, though its upper bound 9 is at or below the bound 10",
			"R kept row " + keyOf("text_trees", 0) + " of text_trees, which the prediction deletes",
		} {
			if !slices.Contains(kept, named) {
				t.Errorf("a retention that left a partition at or below the bound with its trees was not refused naming %q: %v", named, kept)
			}
		}

		initial := sha256.Sum256([]byte("W seeded comment initial."))
		initialSum := hex.EncodeToString(initial[:])
		history := map[string]recoveryStartupTable{
			"post_body_history":    table([]string{"id"}, `{"id":1,"body":"W seeded comment initial."}`),
			"events":               table([]string{"id"}, `{"id":8,"payload":{"body":"W seeded comment initial."}}`),
			"outbox":               table([]string{"id"}, `{"id":3,"data":"{\"body\":\"W seeded comment initial.\"}"}`),
			"search_text_versions": table([]string{"id"}, `{"id":"c1","body":"W seeded comment initial."}`),
		}
		replaced := recoveryUnheldTrees(recoveryStartupSnapshot{Tables: history}, []string{initialSum})
		if got, want := recoveryJSON(t, replaced), recoveryJSON(t, []recoveryUnheldTree{{Sum: initialSum,
			HeldBy: []string{"events.payload.body", "outbox.data.body", "post_body_history.body", "search_text_versions.body"}}}); got != want {
			t.Errorf("the places that hold a replaced text were read as %s, not %s", got, want)
		}
		if problems := judged(before, retained, recoveryRetentionSelection, func(r *recoveryRetention) { r.Unheld = replaced }); len(problems) != 0 {
			t.Errorf("a dropped tree whose text only tables the fill does not read hold was refused: %v", problems)
		}
		history["comments"] = table([]string{"id"}, `{"id":"c9","body":"W seeded comment initial."}`)
		planted := recoveryUnheldTrees(recoveryStartupSnapshot{Tables: history}, []string{initialSum})
		if problems, named := judged(before, retained, recoveryRetentionSelection, func(r *recoveryRetention) { r.Unheld = planted }),
			"the text of the dropped tree "+initialSum+" is held at comments.body, in a table the display tree fill reads, and no read of the case answers it"; !slices.Equal(problems, []string{named}) {
			t.Errorf("a planted comment that holds the text of a dropped tree no read answers was not refused naming it alone: %v", problems)
		}

		changesOf := func(r *recoveryRetention, after recoveryStartupSnapshot) []string {
			c := newRecoveryStartupContext("6d9d8ebba9fa8c37bd7f828426d5f602a61fccbe", recoveryStartupExpectation{}, before, after)
			if r != nil {
				c.allowRetention(r)
			}
			return recoveryStartupChanges(c)
		}
		predicted := &recoveryRetention{}
		predicted.SelectedPartitions, predicted.Selected = recoveryRetentionSelection(before, 10)
		if changes := changesOf(predicted, retained); len(changes) != 0 {
			t.Errorf("the startup check refused the partition and the rows the prediction drops in the forced-retention case: %v", changes)
		}
		if changes := changesOf(nil, retained); len(changes) != 3 || !strings.HasPrefix(changes[0], "table text_tree_rebuild: row {version=8} deleted") ||
			!strings.HasPrefix(changes[1], "table text_trees: row {") || !strings.Contains(changes[1], "version=8} deleted") || !strings.HasSuffix(changes[1], "(and 1 more rows)") ||
			changes[2] != "table text_trees_legacy: present before the startup and absent after it" {
			t.Errorf("outside the forced-retention case, the startup check did not refuse the dropped partition and its rows by name: %v", changes)
		}
		if changes := changesOf(predicted, snapshot([]recoveryTreePartition{legacy}, []string{w1, w2}, []string{c10})); len(changes) != 2 ||
			!strings.HasPrefix(changes[0], "table text_trees: row {") || !strings.Contains(changes[0], "version=10} deleted") ||
			changes[1] != "table text_trees_v10: present before the startup and absent after it" {
			t.Errorf("the startup check did not refuse, by name, a partition and a tree the prediction keeps: %v", changes)
		}
	})
}

// TestIdentifierRecoveryFillPassAgainstARealFill holds the recovery exercise's display tree fill
// helpers to this build's own fill, which a Dispatch process of this build runs on a database of
// its own. The fill is owed on a database no pass has filled (recoveryFillOwedWork) and owes nothing
// once the process's first pass has run. The removal of the record of that pass's period
// (recoveryRemoveFillPeriod) binds the rows to the pass's line, and afterwards refuses, removing
// nothing, a removal no pass ran since and rows that differ from the pass's. The next process's
// first tick runs a pass, which writes nothing in the fill. A process that starts while the lease is
// held (recoveryHoldFill) skips its pass and records no period. With the trees and cursor of an
// older version planted in that version's partition, a process of a build with no version that beat
// within the legacy window keeps retention at that version (recoveryLegacyRows,
// recoveryRetainBoundQuery); once the window has aged, a pass drops exactly the partitions of
// text_trees at or below the bound and deletes exactly the cursors below it, as
// recoveryRetentionSelection predicts and recoveryRetentionProblems accepts, and the lens
// catalogue's display read answers every text of the rows that hold the dropped trees' texts
// (recoveryRetentionOwners).
func TestIdentifierRecoveryFillPassAgainstARealFill(t *testing.T) {
	database := storetest.Open(t)
	dbURL := database.Pool.Config().ConnString()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	fillWork := slices.DeleteFunc(slices.Clone(recoveryOwedWork), func(entry struct{ work, count string }) bool {
		return !slices.Contains(recoveryFillOwedWork, entry.work)
	})
	owed := func() identifierOwed {
		t.Helper()
		read, err := identifierReadOwed(ctx, pool, fillWork)
		if err != nil {
			t.Fatal(err)
		}
		return read
	}
	if fresh := owed(); fresh[recoveryFillOwedWork[0]] != 1 || fresh[recoveryFillOwedWork[1]] == 0 {
		t.Fatalf("a database no pass of the fill has read was not named as owing the fill: %v", fresh)
	}
	digest := func() string {
		t.Helper()
		var sum string
		if err := pool.QueryRow(ctx, `SELECT
			coalesce((SELECT md5(string_agg(t::text, ',' ORDER BY t.sum, t.mode, t.version)) FROM text_trees t), '') || ' ' ||
			coalesce((SELECT md5(string_agg(r::text, ',' ORDER BY r.version)) FROM text_tree_rebuild r), '')`).Scan(&sum); err != nil {
			t.Fatal(err)
		}
		return sum
	}
	fillRows := func() int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM duty_passes WHERE lease = $1 OR starts_with(lease, $1 || '/')`, recoveryFillLease).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	in := recoveryInputs{EvidenceDir: t.TempDir(), WarningBin: binary, HeadBin: binary, FillPass: idRefRecoveryFillForced}
	record, report := newRecoveryFillRecord(in), &recoveryEvidenceReport{}
	runs := 0
	run := func(label, line string) {
		t.Helper()
		proc := startDispatchProcessWith(t, dbURL, dispatchOptions{Binary: binary})
		proc.waitHealthy(t)
		testwait.Until(t, label, func() (string, bool) {
			return "a line holding " + line, strings.Contains(proc.Output.String(), line)
		})
		proc.Terminate(t)
		proc.WaitExit(t, "stop "+label)
		runs++
		if err := os.WriteFile(filepath.Join(in.EvidenceDir, fmt.Sprintf("%s-%d.log", filepath.Base(binary), runs)), []byte(proc.Output.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const ran, held = `msg="dispatch duty: leased pass ran" lease=` + recoveryFillLease + ` `, `msg="dispatch duty: leased pass skipped" lease=` + recoveryFillLease + "\n"

	run("the first pass of the fill", ran)
	if after := owed(); len(after.names()) != 0 {
		t.Fatalf("the fill was still named as owed once its pass had run: %v", after.names())
	}
	filled := digest()
	removed := recoveryRemoveFillPeriod(t, pool, in, record, report, time.Time{}, "after the first process")
	if step := record.Steps[0]; fillRows() != 0 || len(step.Rows) != 2 || len(step.PassLines) != 1 || !step.Rows[0].Boundary.Equal(*step.Boundary) {
		t.Fatalf("the removal did not take the two rows its pass recorded, bound to that pass's line: %d rows left, %+v", fillRows(), step)
	}
	lines, err := recoveryFillPassLines(in)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := recoveryFillPassSince(lines, removed); err == nil {
		t.Error("a removal with no pass since the last was not refused")
	}
	if _, _, err := recoveryDeleteFillPeriod(ctx, pool, *record.Steps[0].Boundary); err == nil || !strings.Contains(err.Error(), "row "+recoveryFillLease+" is missing") {
		t.Errorf("a removal of rows already removed was not refused naming them: %v", err)
	}

	run("the forced pass of the fill", ran)
	if after := digest(); after != filled {
		t.Errorf("the forced pass wrote in the fill's tables: %s, then %s", filled, after)
	}
	if after := owed(); len(after.names()) != 0 || fillRows() != 2 {
		t.Fatalf("the forced pass did not leave the fill done and its period recorded: %v, %d rows", after.names(), fillRows())
	}
	lines, err = recoveryFillPassLines(in)
	if err != nil {
		t.Fatal(err)
	}
	boundary, _, err := recoveryFillPassSince(lines, removed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE duty_passes SET boundary = boundary - interval '1 hour' WHERE lease = $1`, recoveryFillPeriodKey); err != nil {
		t.Fatal(err)
	}
	if _, _, err := recoveryDeleteFillPeriod(ctx, pool, boundary); err == nil || !strings.Contains(err.Error(), "row "+recoveryFillPeriodKey+" holds boundary") || fillRows() != 2 {
		t.Errorf("a period row that differs from its pass's was not refused by name, with both rows kept: %v, %d rows", err, fillRows())
	}
	if _, err := pool.Exec(ctx, `UPDATE duty_passes SET boundary = boundary + interval '1 hour' WHERE lease = $1`, recoveryFillPeriodKey); err != nil {
		t.Fatal(err)
	}
	removed = recoveryRemoveFillPeriod(t, pool, in, record, report, removed, "after the forced pass")

	release := recoveryHoldFill(t, dbURL, in, record, report, "while a process starts")
	run("the held lease of the fill", held)
	release()
	if lines, err = recoveryFillPassLines(in); err != nil {
		t.Fatal(err)
	}
	if _, _, err := recoveryFillPassSince(lines, removed); err == nil || fillRows() != 0 {
		t.Errorf("a process that started while the fill's lease was held ran a pass or recorded a period: %v, %d rows", err, fillRows())
	}
	written, err := os.ReadFile(filepath.Join(in.EvidenceDir, "recovery-fill-pass.json"))
	if err != nil {
		t.Fatal(err)
	}
	if recoverySHA256Bytes(written) != report.FillPassSHA256 || len(record.Steps) != 3 || record.Steps[2].Action != "held" {
		t.Errorf("the fill pass record does not hold its three steps under the digest the report binds: %+v", record.Steps)
	}

	if err := store.EnsureTextTreePartition(ctx, database.Pool, 8); err != nil {
		t.Fatalf("make the text_trees partition of version 8: %v", err)
	}
	for _, planted := range []string{
		`INSERT INTO text_trees (sum, mode, version, tree) SELECT sum, mode, 8, tree FROM text_trees WHERE version = ` + strconv.Itoa(pmdoc.DisplayTreeVersion),
		`INSERT INTO text_tree_rebuild (version, through, done) VALUES (8, now(), true)`,
		`INSERT INTO text_tree_builds (build_commit, version, last_started) VALUES ('w-build', NULL, now() - interval '1 hour'), ('h-build', ` +
			strconv.Itoa(pmdoc.DisplayTreeVersion) + `, now() - interval '1 minute')`,
		`INSERT INTO server_processes (instance, commit, started_at, heartbeat_at, owner_lock_protocol) VALUES (gen_random_uuid(), 'w-build', now(), now(), ` +
			strconv.Itoa(store.OwnerLockProtocol) + `)`,
	} {
		if _, err := pool.Exec(ctx, planted); err != nil {
			t.Fatalf("plant the older version's rows: %v", err)
		}
	}
	bound := func() int64 {
		t.Helper()
		var kept int64
		if err := pool.QueryRow(ctx, recoveryRetainBoundQuery, pmdoc.DisplayTreeVersion, "", recoveryLegacyWindow.Seconds()).Scan(&kept); err != nil {
			t.Fatal(err)
		}
		return kept
	}
	legacy := func() int64 {
		t.Helper()
		var held int64
		if err := pool.QueryRow(ctx, recoveryLegacyRows, recoveryLegacyWindow.Seconds()).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	if held, kept := legacy(), bound(); held != 1 || kept != 8 {
		t.Fatalf("a process of the build with no version that beat just now did not keep retention at version 8: %d rows, bound %d", held, kept)
	}
	if _, err := pool.Exec(ctx, `UPDATE server_processes SET heartbeat_at = now() - make_interval(secs => $1) WHERE commit = 'w-build'`,
		(recoveryLegacyWindow + time.Minute).Seconds()); err != nil {
		t.Fatal(err)
	}
	if held, kept := legacy(), bound(); held != 0 || kept != pmdoc.DisplayTreeVersion {
		t.Fatalf("once the legacy window aged, retention was not at version %d: %d rows, bound %d", pmdoc.DisplayTreeVersion, held, kept)
	}
	before, err := recoveryReadRetentionSnapshot(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	r := &recoveryRetention{Bound: bound(), Partitions: before.TextTreePartitions}
	r.SelectedPartitions, r.Selected = recoveryRetentionSelection(before, r.Bound)
	plantedPartition, _ := recoveryTreePartitionNamed(before.TextTreePartitions, "text_trees_v8")
	deleted, sums := map[string]bool{}, map[string]bool{}
	for _, key := range r.Selected["text_trees"] {
		deleted[key] = true
	}
	for _, row := range before.Tables["text_trees"].Rows {
		columns := recoveryStartupDecode(row)
		if version, _ := recoveryStartupInt(columns, "version"); version == pmdoc.DisplayTreeVersion {
			r.Kept = append(r.Kept, row.Key)
		}
		if deleted[row.Key] {
			sums[strings.TrimPrefix(recoveryStartupString(columns, "sum"), `\x`)] = true
		}
	}
	owners, unheld, err := recoveryRetentionOwners(ctx, pool, sums)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.SelectedPartitions, plantedPartition.Name) || len(r.Selected["text_trees"]) == 0 || len(r.Selected["text_trees"]) != len(plantedPartition.Rows) ||
		len(r.Selected["text_tree_rebuild"]) != 1 || len(sums) != len(r.Selected["text_trees"]) || len(r.Kept) == 0 || len(unheld) != 0 || len(owners) == 0 {
		t.Fatalf("the older version's partition, its rows and the rows that hold their texts were not read: partitions %s of %s, %d trees, %d cursors, %d sums, %d kept, %d unheld, %d owners",
			recoveryDescribePartitions(before.TextTreePartitions, r.SelectedPartitions), recoveryDescribePartitions(before.TextTreePartitions, nil),
			len(r.Selected["text_trees"]), len(r.Selected["text_tree_rebuild"]), len(sums), len(r.Kept), len(unheld), len(owners))
	}
	r.Owners, r.Reads = owners, recoveryRetentionReads(owners)
	proc := startDispatchProcessWith(t, dbURL, dispatchOptions{Binary: binary})
	proc.waitHealthy(t)
	testwait.Until(t, "the retaining pass of the fill", func() (string, bool) {
		return "a line holding " + ran, strings.Contains(proc.Output.String(), ran)
	})
	for _, read := range r.Reads {
		if read.RStatus, read.rBody, err = recoveryDisplayRead(&http.Client{Timeout: 30 * time.Second}, proc.url(""), in, read.Path); err != nil {
			t.Fatalf("display read %s: %v", read.Path, err)
		}
		read.BStatus, read.bBody = read.RStatus, read.rBody
	}
	proc.Terminate(t)
	proc.WaitExit(t, "stop the retaining pass")
	after, err := recoveryReadRetentionSnapshot(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	r.RDropped, r.R = recoveryDroppedPartitions(before, after), recoveryDeletedRows(before.Tables, after.Tables)
	r.BDropped, r.B = r.RDropped, r.R
	if problems := recoveryRetentionProblems(r, pmdoc.DisplayTreeVersion); len(problems) != 0 {
		t.Errorf("the retention of a real pass was refused:\n  %s", strings.Join(problems, "\n  "))
	}
	t.Logf("the retaining pass at bound %d dropped %s of %s and deleted %d trees and %d cursors", r.Bound, recoveryDescribePartitions(r.Partitions, r.RDropped),
		recoveryDescribePartitions(r.Partitions, nil), len(r.R["text_trees"]), len(r.R["text_tree_rebuild"]))
}

type recoveryRecordingTransport struct {
	base   http.RoundTripper
	mu     sync.Mutex
	role   string
	phase  string
	banner string
	raw    []recoveryRawCapture
}

func (r *recoveryRecordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now().UTC().Add(-identifierWindowMargin)
	var requestBody []byte
	if req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		requestBody, err = io.ReadAll(body)
		_ = body.Close()
		if err != nil {
			return nil, err
		}
	}
	resp, err := r.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	r.mu.Lock()
	defer r.mu.Unlock()
	label := req.UserAgent()
	if label == "" {
		label = fmt.Sprintf("probe-%d", len(r.raw))
	}
	r.raw = append(r.raw, recoveryRawCapture{
		Label: label, Phase: r.phase, TargetRole: r.role, RehearsalNotice: r.banner,
		Method: req.Method, Path: req.URL.RequestURI(), RequestHeaders: req.Header.Clone(),
		RequestBodyB64: base64.StdEncoding.EncodeToString(requestBody), ResponseStatus: resp.StatusCode,
		ResponseHeaders: resp.Header.Clone(), TransferEncoding: slices.Clone(resp.TransferEncoding),
		ResponseBodyB64: base64.StdEncoding.EncodeToString(body), ResponseBodySHA: recoverySHA256Bytes(body),
		ResponseBodyLen: len(body), ResponseTrailLF: bytes.HasSuffix(body, []byte{'\n'}),
		WindowStart: start, WindowEnd: time.Now().UTC().Add(identifierWindowMargin),
	})
	return resp, nil
}

func (r *recoveryRecordingTransport) target(role, phase string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.role, r.phase = role, phase
}

var recoveryEvidenceDirectories sync.Map

func recoveryRetainSnapshot(t *testing.T, pool *pgxpool.Pool, label string, snap identifierEffectSnapshot) {
	t.Helper()
	dir, ok := recoveryEvidenceDirectories.Load(pool)
	if !ok {
		t.Fatal("missing recovery state evidence directory")
	}
	encoded, err := json.Marshal(struct {
		Label    string                             `json:"label"`
		Snapshot identifierEffectSnapshot           `json:"snapshot"`
		Rows     map[string]identifierSnapshotTable `json:"rows"`
	}{label, snap, snap.Rows})
	if err != nil {
		t.Fatalf("encode recovery state: %v", err)
	}
	path := filepath.Join(dir.(string), "state-"+recoverySHA256Bytes(encoded)+".json")
	if err := os.WriteFile(path, append(encoded, '\n'), 0o600); err != nil {
		t.Fatalf("retain recovery state: %v", err)
	}
	index, err := os.OpenFile(filepath.Join(dir.(string), "recovery-state-index.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := json.Marshal(map[string]any{"label": label, "file": filepath.Base(path), "sha256": recoverySHA256Bytes(append(slices.Clone(encoded), '\n')), "counts": snap.Counts, "table_digests": snap.Tables})
	if err == nil {
		_, err = index.Write(append(entry, '\n'))
	}
	closeErr := index.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("retain state index: write=%v close=%v", err, closeErr)
	}
}

func recoveryReferenceFraming(status int, body []byte, headers http.Header, window identifierTimeWindow) []string {
	headers.Set("Date", window.Start.UTC().Format(http.TimeFormat))
	headers.Del("Transfer-Encoding")
	if status == http.StatusNoContent {
		headers.Del("Content-Length")
		return nil
	}
	if len(body) <= 2048 {
		headers.Set("Content-Length", strconv.Itoa(len(body)))
		return nil
	}
	headers.Del("Content-Length")
	return []string{"chunked"}
}

func recoveryCheckEmptyEnvelope(body []byte, want expectedWriteRecipients) error {
	decoded, err := recoveryDecodeAnswerBody(body)
	if err != nil {
		return err
	}
	obj, ok := decoded.(map[string]any)
	if !ok || len(obj) != 2 {
		return errors.New("empty envelope must hold exactly value and write_recipients")
	}
	if value, present := obj["value"]; !present || value != nil {
		return errors.New("empty envelope must hold a present null value")
	}
	return validateWriteRecipients(obj["write_recipients"], want, nil)
}

func recoveryCheckStatusEffects(before, after map[string]int64, resumed bool) error {
	want := map[string]int64{"comments": 2, "events": 5, "request_key_steps": 2, "request_keys": 1}
	if resumed {
		want["events"], want["request_key_steps"], want["request_keys"] = 4, 1, 0
	}
	for table, count := range want {
		if after[table]-before[table] != count {
			return fmt.Errorf("status change %s delta=%d, want=%d", table, after[table]-before[table], count)
		}
	}
	return nil
}

type recoveryStatusStart struct {
	EventID     int64
	ParentSeq   int
	ChildSeq    int
	ChildStatus string
}

func recoveryRetainCurrentState(t *testing.T, pool *pgxpool.Pool, label string) {
	t.Helper()
	snapshot := captureEffectSnapshot(t, context.Background(), pool, nil, recoveryEffectTables)
	recoveryRetainSnapshot(t, pool, t.Name()+"/"+label, snapshot)
}

func recoveryReadStatusStart(t *testing.T, pool *pgxpool.Pool, parent, child string) recoveryStatusStart {
	t.Helper()
	recoveryRetainCurrentState(t, pool, "before-status-plan")
	var start recoveryStatusStart
	if err := pool.QueryRow(context.Background(), `
		SELECT (SELECT coalesce(max(id),0) FROM events), p.last_seq, c.last_seq, c.status
		FROM issues p, issues c WHERE p.key=$1 AND c.key=$2
	`, parent, child).Scan(&start.EventID, &start.ParentSeq, &start.ChildSeq, &start.ChildStatus); err != nil {
		t.Fatalf("read status-change initial storage: %v", err)
	}
	return start
}

func recoveryCheckStatusAnswer(body []byte, issue model.Issue, entries []any, recipients expectedWriteRecipients) error {
	decoded, err := recoveryDecodeAnswerBody(body)
	if err != nil {
		return err
	}
	actual, ok := decoded.(map[string]any)
	if !ok || len(actual) != 3 {
		return errors.New("status answer must hold exactly issue, changed and write_recipients")
	}
	wantRaw, err := json.Marshal(map[string]any{"issue": issue, "changed": entries})
	if err != nil {
		return err
	}
	want, err := decodeStrictJSON(wantRaw)
	if err != nil {
		return err
	}
	for _, field := range []string{"issue", "changed"} {
		left, _ := json.Marshal(want.(map[string]any)[field])
		right, _ := json.Marshal(actual[field])
		if !bytes.Equal(left, right) {
			return fmt.Errorf("status answer %s differs from independently read step effects", field)
		}
	}
	return validateWriteRecipients(actual["write_recipients"], recipients, nil)
}

func recoveryAssertStatusOutcome(t *testing.T, pool *pgxpool.Pool, seed recoverySeededKey, answer httpAnswer, observedAfter int64) {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `
		SELECT id, issue_key, type, seq, payload FROM events
		WHERE id > $1 AND issue_key=any($2) ORDER BY id
	`, seed.StatusStart.EventID, []string{seed.ParentKey, seed.ChildKey})
	if err != nil {
		t.Fatal(err)
	}
	type event struct {
		id        int64
		key, kind string
		seq       int
		payload   []byte
	}
	var events []event
	for rows.Next() {
		var e event
		if err := rows.Scan(&e.id, &e.key, &e.kind, &e.seq, &e.payload); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		events = append(events, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{seed.ParentKey + "/issue.updated", seed.ChildKey + "/issue.updated", seed.ParentKey + "/child.status", seed.ChildKey + "/comment.created", seed.ParentKey + "/comment.created"}
	gotEvents := make([]string, 0, len(events))
	for _, e := range events {
		gotEvents = append(gotEvents, e.key+"/"+e.kind)
	}
	if !slices.Equal(gotEvents, wantEvents) {
		t.Fatalf("status change event effects=%v, want=%v", gotEvents, wantEvents)
	}
	var parent, child model.Issue
	if err := json.Unmarshal(events[0].payload, &parent); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(events[1].payload, &child); err != nil {
		t.Fatal(err)
	}
	model.NormalizeIssueDependencies(&parent.BlockedBy, &parent.Needs)
	model.NormalizeIssueDependencies(&child.BlockedBy, &child.Needs)
	child.LastSeq = seed.StatusStart.ChildSeq + 2
	if parent.Key != seed.ParentKey || child.Key != seed.ChildKey || parent.Status != "in_progress" || child.Status != "in_progress" ||
		parent.Parent != nil || child.Parent == nil || *child.Parent != seed.ParentKey ||
		events[0].seq != seed.StatusStart.ParentSeq+1 || events[1].seq != seed.StatusStart.ChildSeq+1 ||
		events[2].seq != seed.StatusStart.ParentSeq+2 || events[3].seq != seed.StatusStart.ChildSeq+2 || events[4].seq != seed.StatusStart.ParentSeq+3 {
		t.Fatal("status change stored statuses, parents or event sequences differ from its two-step plan")
	}
	entries := []any{
		map[string]any{"key": seed.ParentKey, "status": "in_progress", "parent": nil, "previous_last_seq": seed.StatusStart.ParentSeq, "issue": parent},
		map[string]any{"key": seed.ChildKey, "status": "in_progress", "parent": seed.ParentKey, "previous_last_seq": seed.StatusStart.ChildSeq, "issue": child},
	}
	recipients := expectedWriteRecipients{Items: []expectedRecipientItem{}, EventIDs: []int64{}}
	for _, e := range events {
		if e.id > observedAfter {
			recipients.EventIDs = append(recipients.EventIDs, e.id)
		}
	}
	if err := recoveryCheckStatusAnswer(answer.body, parent, entries, recipients); err != nil {
		t.Error(err)
	}
	for _, field := range []string{"previous_last_seq", "issue", "write_recipients"} {
		v, err := decodeStrictJSON(answer.body)
		if err != nil {
			t.Fatal(err)
		}
		obj := v.(map[string]any)
		switch field {
		case "previous_last_seq":
			obj["changed"].([]any)[1].(map[string]any)[field] = json.Number("-1")
		case "issue":
			obj["changed"].([]any)[1].(map[string]any)["issue"].(map[string]any)["title"] = "wrong recovery snapshot"
		case "write_recipients":
			obj[field].(map[string]any)["event_ids"] = []int64{-1}
		}
		mutated, _ := json.Marshal(obj)
		if err := recoveryCheckStatusAnswer(append(mutated, '\n'), parent, entries, recipients); err == nil {
			t.Errorf("status oracle accepted %s corruption", field)
		}
	}
	for i, entry := range entries {
		var stored, moved []byte
		if err := pool.QueryRow(ctx, `SELECT entry, coalesce(moved,'null'::jsonb) FROM request_key_steps WHERE login=$1 AND idempotency_key=$2 AND entry->>'key'=$3`, seed.Login, seed.Key, []string{seed.ParentKey, seed.ChildKey}[i]).Scan(&stored, &moved); err != nil {
			t.Fatal(err)
		}
		var got struct {
			Key      string      `json:"key"`
			Status   string      `json:"status"`
			Parent   *string     `json:"parent"`
			Previous int         `json:"previous_last_seq"`
			Issue    model.Issue `json:"issue"`
		}
		if err := json.Unmarshal(stored, &got); err != nil {
			t.Fatal(err)
		}
		model.NormalizeIssueDependencies(&got.Issue.BlockedBy, &got.Issue.Needs)
		gotRaw, _ := json.Marshal(map[string]any{"key": got.Key, "status": got.Status, "parent": got.Parent, "previous_last_seq": got.Previous, "issue": got.Issue})
		wantRaw, _ := json.Marshal(entry)
		if !bytes.Equal(gotRaw, wantRaw) {
			t.Error("persisted status entry differs from independent event and initial-state expectation")
		}
		var wantMoved any
		if i == 1 {
			wantMoved = map[string]any{"key": seed.ChildKey, "option": "include_children", "from": seed.StatusStart.ChildStatus, "to": "in_progress"}
		}
		gotMoved, err := decodeStrictJSON(moved)
		if err != nil {
			t.Fatal(err)
		}
		gotMoveRaw, _ := json.Marshal(gotMoved)
		wantMoveRaw, _ := json.Marshal(wantMoved)
		if !bytes.Equal(gotMoveRaw, wantMoveRaw) {
			t.Error("persisted move differs from the two-step plan")
		}
	}
	for index, named := range map[int]string{3: seed.ParentKey, 4: seed.ChildKey} {
		key := events[index].key
		var payload struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(events[index].payload, &payload); err != nil || payload.ID == "" {
			t.Fatalf("status comment event has no comment id: %v", err)
		}
		var count, matching int
		if err := pool.QueryRow(ctx, `
			SELECT count(*), count(*) FILTER (WHERE id::text=$2 AND author='{"kind":"system","id":"parent-status-rule"}'::jsonb AND strpos(body,$3)>0)
			FROM comments WHERE issue_key=$1
		`, key, payload.ID, named).Scan(&count, &matching); err != nil {
			t.Fatal(err)
		}
		if count != 1 || matching != 1 {
			t.Errorf("status change on %s has %d comments and %d system comments naming its counterpart, want one each", key, count, matching)
		}
	}
}

func recoveryEventHead(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	recoveryRetainCurrentState(t, pool, "event-head")
	var id int64
	if err := pool.QueryRow(context.Background(), `SELECT coalesce(max(id),0) FROM events`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func recoveryExpectedRecipients(t *testing.T, pool *pgxpool.Pool, after int64, follower string) expectedWriteRecipients {
	t.Helper()
	recoveryRetainCurrentState(t, pool, "recipient-expectation")
	want := expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{}}
	rows, err := pool.Query(context.Background(), `SELECT id FROM events WHERE id>$1 ORDER BY id`, after)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		want.EventIDs = append(want.EventIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want.Known = len(want.EventIDs) == 0
	if follower != "" {
		want.Items = append(want.Items, expectedRecipientItem{Kind: "session", ID: follower, State: "routed"})
	}
	return want
}

func recoveryAssertInitial204(t *testing.T, c recoveryHeaderCase, answer httpAnswer, te []string, window identifierTimeWindow, want expectedWriteRecipients) {
	t.Helper()
	if res, err := recoveryCheckAnswerHeaders(c, answer, te, window); err != nil || !res.Equal {
		t.Errorf("initial 204 %s %s status or headers: err=%v differences=%v", c.Method, c.Path, err, res.Differences)
	}
	if recoveryWantsEnvelope(c.Prefer) {
		if err := recoveryCheckEmptyEnvelope(answer.body, want); err != nil {
			t.Error(err)
		}
	} else if len(answer.body) != 0 {
		t.Error("initial bare 204 has a body")
	}
}

func recoveryMergeVary(headers http.Header, groups ...[]string) {
	var members []string
	for _, group := range groups {
		for _, line := range group {
			for _, member := range strings.Split(line, ",") {
				member = strings.TrimSpace(member)
				if member != "" && !slices.ContainsFunc(members, func(existing string) bool { return strings.EqualFold(existing, member) }) {
					members = append(members, member)
				}
			}
		}
	}
	if len(members) > 0 {
		headers.Set("Vary", strings.Join(members, ", "))
	}
}

func recoveryAssertInitialArray(t *testing.T, pool *pgxpool.Pool, c recoveryHeaderCase, answer httpAnswer, te []string, window identifierTimeWindow, want expectedWriteRecipients) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT project_key,repo,branch,enabled,created_by,created_at,last_sync_at,last_commit,last_error,
		       (SELECT count(*) FROM components c WHERE c.project_key=s.project_key AND c.source_id=s.id)
		FROM architecture_sources s WHERE project_key=$1 ORDER BY id`, idRefRecoveryProject)
	if err != nil {
		t.Fatal(err)
	}
	sources := []model.ArchitectureSource{}
	for rows.Next() {
		var source model.ArchitectureSource
		if err := rows.Scan(&source.Project, &source.Repo, &source.Branch, &source.Enabled, &source.CreatedBy, &source.CreatedAt, &source.LastSyncAt, &source.LastCommit, &source.LastError, &source.Components); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		sources = append(sources, source)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(sources) != 1 || sources[0].Repo != "acme/recovery-arch" || sources[0].Branch != "main" || sources[0].Enabled || sources[0].LastError == nil || *sources[0].LastError != "the app has no private key configured" || sources[0].Components != 0 {
		t.Fatal("architecture fixture differs from its independent no-key failure contract")
	}
	wantValue, err := json.Marshal(sources)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := recoveryCheckAnswerHeaders(c, answer, te, window); err != nil || !res.Equal {
		t.Errorf("initial array %s status or headers: err=%v differences=%v", c.Key, err, res.Differences)
	}
	if recoveryWantsEnvelope(c.Prefer) {
		decoded, err := recoveryDecodeAnswerBody(answer.body)
		if err != nil {
			t.Fatal(err)
		}
		obj, ok := decoded.(map[string]any)
		if !ok || len(obj) != 2 {
			t.Fatal("array envelope must hold exactly value and write_recipients")
		}
		wantDecoded, err := decodeStrictJSON(wantValue)
		if err != nil {
			t.Fatal(err)
		}
		wantJSON, _ := json.Marshal(wantDecoded)
		gotJSON, _ := json.Marshal(obj["value"])
		if !bytes.Equal(wantJSON, gotJSON) {
			t.Error("initial array value differs from source-row projection")
		}
		if err := validateWriteRecipients(obj["write_recipients"], want, nil); err != nil {
			t.Error(err)
		}
	} else if !bytes.Equal(answer.body, append(wantValue, '\n')) {
		t.Error("initial bare array differs from source-row projection or newline contract")
	}
}

var idRefRecoveryV1Deprecation = "@" + strconv.FormatInt(time.Date(2026, time.November, 28, 0, 0, 0, 0, time.UTC).Unix(), 10)

const (
	idRefRecoveryV1FallbackLink  = `</api/v2>; rel="successor-version"`
	idRefRecoveryServiceDescLink = `</api/v2/openapi>; rel="service-desc"`
)

var recoveryV1Successors = map[string]string{
	"POST /api/v1/issues":                                   "/issues",
	"POST /api/v1/issues/{key}/artifacts":                   "/issues/{key}/artifacts",
	"POST /api/v1/issues/{key}/comments":                    "/issues/{key}/comments",
	"PATCH /api/v1/comments/{id}":                           "/comments/{id}",
	"POST /api/v1/issues/{key}/status-change":               "/issues/{key}",
	"POST /api/v1/projects/{key}/architecture-sources/sync": "/projects/{key}/architecture-syncs",
	"PUT /api/v1/asks/{id}/followers/{session_id}":          "/asks/{id}/followers/{session_id}",
}

func recoveryV1SuccessorLink(method, path string) (string, error) {
	segments := strings.Split(path, "/")
	for route, successor := range recoveryV1Successors {
		routeMethod, pattern, _ := strings.Cut(route, " ")
		parts := strings.Split(pattern, "/")
		if routeMethod != method || len(parts) != len(segments) {
			continue
		}
		link, matched := successor, true
		for i, part := range parts {
			if !strings.HasPrefix(part, "{") {
				matched = matched && part == segments[i]
				continue
			}
			value, err := url.PathUnescape(segments[i])
			matched = matched && err == nil && value != ""
			link = strings.ReplaceAll(link, part, url.PathEscape(value))
		}
		if matched {
			return "</api/v2" + link + `>; rel="successor-version"`, nil
		}
	}
	return "", fmt.Errorf("no /api/v1 route of the exercise serves %s %s", method, path)
}

type recoveryHeaderCase struct {
	Writer, Method, Path, Key, Prefer string
	Status                            int
	Negotiated, Replayed              bool
}

func recoveryExpectedHeaders(c recoveryHeaderCase) (int, http.Header, error) {
	if c.Negotiated && c.Writer == "W" && c.Prefer != idRefRecoveryPreferNone {
		return 0, nil, errors.New("the exercise sends W no Prefer, so this oracle derives no negotiation of W's")
	}
	if c.Negotiated && c.Replayed {
		return 0, nil, errors.New("recoveryCheckStoredReplay judges a negotiated replay")
	}
	envelope := c.Negotiated && recoveryWantsEnvelope(c.Prefer)
	status, headers := c.Status, http.Header{"X-Content-Type-Options": {"nosniff"}}
	if envelope && status == http.StatusNoContent {
		status = http.StatusOK
	}
	if status != http.StatusNoContent {
		headers.Set("Content-Type", "application/json")
	}
	switch {
	case strings.HasPrefix(c.Path, "/api/v1/"):
		link, err := recoveryV1SuccessorLink(c.Method, c.Path)
		if err != nil {
			return 0, nil, err
		}
		headers.Set("Deprecation", idRefRecoveryV1Deprecation)
		headers.Set("Link", link)
	case strings.HasPrefix(c.Path, "/api/v2/"):
		headers.Set("Link", idRefRecoveryServiceDescLink)
	default:
		return 0, nil, fmt.Errorf("no API version serves %s", c.Path)
	}
	if c.Key != "" {
		headers.Set(contracts.IdempotencyKeyHeader, c.Key)
	}
	if c.Replayed {
		headers.Set(contracts.IdempotencyReplayedHeader, "?1")
	}
	switch {
	case c.Writer == "W" || c.Replayed:
		headers["Vary"] = []string{"Accept-Encoding", "Dispatch-Trees"}
	case c.Negotiated:
		headers.Set("Vary", "Accept-Encoding, Dispatch-Trees, Prefer")
	case c.Key != "":
		headers.Set("Vary", "Accept-Encoding, Dispatch-Trees")
	default:
		return 0, nil, errors.New("this oracle derives no unkeyed object answer")
	}
	if envelope {
		headers.Set("Preference-Applied", wbRecipientPreference)
	}
	return status, headers, nil
}

func recoveryCheckAnswerHeaders(c recoveryHeaderCase, got httpAnswer, gotTE []string, window identifierTimeWindow) (identifierComparisonResult, error) {
	status, want, err := recoveryExpectedHeaders(c)
	if err != nil {
		return identifierComparisonResult{}, err
	}
	wantTE := recoveryReferenceFraming(status, got.body, want, window)
	return compareIdentifierAnswers(
		identifierObservedAnswer{Method: c.Method, Status: status, Header: want, TransferEncoding: wantTE, Body: got.body, Window: window},
		identifierObservedAnswer{Method: c.Method, Status: got.status, Header: got.header, TransferEncoding: gotTE, Body: got.body, Window: window},
		identifierComparisonConfig{Mode: compareBToH},
	), nil
}

func recoveryCheckObjectAnswer(body []byte, want map[string]any, recipients *expectedWriteRecipients) error {
	decoded, err := recoveryDecodeAnswerBody(body)
	if err != nil {
		return err
	}
	got, ok := decoded.(map[string]any)
	if !ok {
		return errors.New("answer is not a JSON object")
	}
	audience, named := got["write_recipients"]
	switch {
	case recipients == nil && named:
		return errors.New("answer names write_recipients, which its writer does not answer")
	case recipients != nil && !named:
		return errors.New("answer lacks write_recipients")
	case recipients != nil:
		if err := validateWriteRecipients(audience, *recipients, nil); err != nil {
			return err
		}
		delete(got, "write_recipients")
	}
	wantRaw, err := json.Marshal(want)
	if err != nil {
		return err
	}
	wantDecoded, err := decodeStrictJSON(wantRaw)
	if err != nil {
		return err
	}
	wantObj := wantDecoded.(map[string]any)
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(wantObj)) {
		value, present := got[name]
		if !present {
			problems = append(problems, "missing member "+name)
			continue
		}
		if at := recoveryDifferingPath(name, wantObj[name], value); at != "" {
			problems = append(problems, at+" differs from what the write stored")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if _, explained := wantObj[name]; !explained {
			problems = append(problems, "unexplained member "+name)
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

func recoveryDifferingPath(path string, want, got any) string {
	switch wanted := want.(type) {
	case map[string]any:
		held, ok := got.(map[string]any)
		if !ok {
			return path
		}
		for _, name := range slices.Sorted(maps.Keys(wanted)) {
			value, present := held[name]
			if !present {
				return path + "." + name
			}
			if at := recoveryDifferingPath(path+"."+name, wanted[name], value); at != "" {
				return at
			}
		}
		for _, name := range slices.Sorted(maps.Keys(held)) {
			if _, present := wanted[name]; !present {
				return path + "." + name
			}
		}
		return ""
	case []any:
		held, ok := got.([]any)
		if !ok || len(held) != len(wanted) {
			return path
		}
		for i := range wanted {
			if at := recoveryDifferingPath(fmt.Sprintf("%s[%d]", path, i), wanted[i], held[i]); at != "" {
				return at
			}
		}
		return ""
	}
	left, _ := json.Marshal(want)
	right, _ := json.Marshal(got)
	if !bytes.Equal(left, right) {
		return path
	}
	return ""
}

func recoveryDecodeAnswerBody(body []byte) (any, error) {
	value, found := bytes.CutSuffix(body, []byte{'\n'})
	if !found {
		return nil, errors.New("answer must end with LF")
	}
	dec := json.NewDecoder(bytes.NewReader(value))
	dec.UseNumber()
	if err := recoveryCheckMembersOnce(dec, "$"); err != nil {
		return nil, err
	}
	if dec.InputOffset() != int64(len(value)) || strings.ContainsRune(" \t\r\n", rune(value[0])) {
		return nil, errors.New("answer must be one JSON value and one LF, with nothing around the value")
	}
	return decodeStrictJSON(value)
}

func recoveryCheckMembersOnce(dec *json.Decoder, path string) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			name, err := dec.Token()
			if err != nil {
				return err
			}
			member, _ := name.(string)
			if seen[member] {
				return fmt.Errorf("answer names member %s.%s twice", path, member)
			}
			seen[member] = true
			if err := recoveryCheckMembersOnce(dec, path+"."+member); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for i := 0; dec.More(); i++ {
			if err := recoveryCheckMembersOnce(dec, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = dec.Token()
	return err
}

func recoveryCheckStoredAnswer(stored recoveryStoredKey, key, firstPrefer string, first httpAnswer) error {
	status, body, headers, err := recoveryDeriveExpectedReplayPure(stored, key, firstPrefer)
	if err != nil {
		return err
	}
	var problems []string
	if status != first.status {
		problems = append(problems, fmt.Sprintf("stored row answers %d where the first answer was %d", status, first.status))
	}
	if !bytes.Equal(body, first.body) {
		problems = append(problems, fmt.Sprintf("stored row answers %d body bytes (sha256 %s) where the first answer had %d (sha256 %s)",
			len(body), recoverySHA256Bytes(body)[:12], len(first.body), recoverySHA256Bytes(first.body)[:12]))
	}
	if len(stored.Response) != 0 {
		var compact bytes.Buffer
		if *stored.Status == http.StatusNoContent {
			problems = append(problems, "stored 204 holds a body")
		} else if err := json.Compact(&compact, stored.Response); err != nil || !bytes.Equal(append(compact.Bytes(), '\n'), stored.Response) {
			problems = append(problems, "stored response is not one compact JSON value and one LF")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(stored.PublicHeaders)) {
		switch {
		case name == "Date" || name == "Content-Length" || name == "Transfer-Encoding":
		case name == "Link" && strings.HasPrefix(stored.Path, "/api/v1/") && slices.Equal(stored.PublicHeaders[name], []string{idRefRecoveryV1FallbackLink}):
		case name == "Vary":
			if !slices.Equal(recoveryVaryMembers(headers.Values(name)), recoveryVaryMembers(first.header.Values(name))) {
				problems = append(problems, "stored Vary names other members than the first answer's")
			}
		case !slices.Equal(headers.Values(name), first.header.Values(name)):
			problems = append(problems, "stored "+name+" differs from the first answer's")
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

func recoveryVaryMembers(lines []string) []string {
	var members []string
	for _, line := range lines {
		for _, member := range strings.Split(line, ",") {
			if member = strings.TrimSpace(member); member != "" {
				members = append(members, member)
			}
		}
	}
	return members
}

var recoveryCountedEventTypes = []string{"issue.created", "artifact.created", "comment.created", "comment.edited"}

func recoveryCheckWrittenTypes(got, want []string) error {
	if len(want) == 0 {
		return errors.New("a judged write names no event types")
	}
	for _, kind := range want {
		if !slices.Contains(recoveryCountedEventTypes, kind) {
			return fmt.Errorf("event type %s reaches recipient sources the oracle does not count", kind)
		}
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("the write appended events of types %v, want %v", got, want)
	}
	return nil
}

var recoveryRecipientSources = []string{"route", "session claimant", "primary document session credit",
	"comment reply, anchor or document", "ask, party or session event", "comment delivery attempt", "thread Inbox row"}

type recoveryQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func recoveryWrittenEvents(t *testing.T, pool *pgxpool.Pool, head int64) ([]int64, []string) {
	t.Helper()
	recoveryRetainCurrentState(t, pool, "recipient-sources")
	rows, err := pool.Query(context.Background(), `SELECT id, type FROM events WHERE id > $1 ORDER BY id`, head)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var (
		ids   []int64
		types []string
	)
	for rows.Next() {
		var (
			id   int64
			kind string
		)
		if err := rows.Scan(&id, &kind); err != nil {
			t.Fatal(err)
		}
		ids, types = append(ids, id), append(types, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids, types
}

func recoveryCountRecipientSources(ctx context.Context, q recoveryQueryer, events []int64) (map[string]int64, error) {
	counts := make([]int64, len(recoveryRecipientSources))
	targets := make([]any, len(counts))
	for i := range counts {
		targets[i] = &counts[i]
	}
	if err := q.QueryRow(ctx, `
		WITH written AS (
			SELECT e.type, e.payload, e.actor, e.artifact_id, e.issue_key,
			       coalesce(i.route, ai.route, '') AS route, coalesce(i.claimed_by->>'kind', '') AS claimant
			FROM events e
			LEFT JOIN issues i ON i.key = e.issue_key
			LEFT JOIN artifacts ar ON ar.id = e.artifact_id
			LEFT JOIN issues ai ON ai.key = ar.issue_key
			WHERE e.id = any($1::bigint[])
		)
		SELECT
			(SELECT count(*) FROM written WHERE route <> ''),
			(SELECT count(*) FROM written WHERE claimant = 'session'),
			(SELECT count(*) FROM written w
			 JOIN artifacts a ON a.issue_key = w.issue_key AND a.is_primary
			 CROSS JOIN LATERAL (
			     SELECT a.created_by
			     UNION ALL
			     SELECT credit FROM artifact_versions v, jsonb_array_elements(nullif(v.authors, 'null'::jsonb)) credit
			     WHERE v.artifact_id = a.id
			 ) c(author)
			 WHERE w.type LIKE 'comment.%' AND c.author->>'kind' = 'session'),
			(SELECT count(*) FROM written WHERE type LIKE 'comment.%'
			   AND (coalesce(payload->>'reply_to', '') <> '' OR jsonb_typeof(payload->'anchor') = 'object' OR artifact_id IS NOT NULL)),
			(SELECT count(*) FROM written WHERE type LIKE 'ask.%' OR type LIKE 'message.%' OR type IN ('artifact.human_edited', 'issue.claimed', 'issue.released')
			   OR coalesce(payload->>'ask_id', '') <> '' OR coalesce(payload->>'session_id', '') <> ''),
			(SELECT count(*) FROM written w JOIN comment_deliveries d ON d.comment_id::text = w.payload->>'id' WHERE w.type = 'comment.created'),
			(SELECT count(*) FROM written w JOIN user_threads u ON u.thread_id::text = w.payload->>'id'
			 WHERE w.type = 'comment.created' AND u.replied_at IS NOT NULL
			   AND u.login IS DISTINCT FROM CASE WHEN w.actor->>'kind' = 'user' THEN lower(btrim(w.actor->>'id')) END)
	`, events).Scan(targets...); err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(counts))
	for i, source := range recoveryRecipientSources {
		out[source] = counts[i]
	}
	return out, nil
}

func recoveryCheckSourceCountsSeeEachSource(t *testing.T, pool *pgxpool.Pool, project, issueKey, commentID string) {
	t.Helper()
	ctx := context.Background()
	var event int64
	if err := pool.QueryRow(ctx, `SELECT id FROM events WHERE type = 'comment.created' AND payload->>'id' = $1`, commentID).Scan(&event); err != nil {
		t.Fatalf("read the event of the judged comment: %v", err)
	}
	plants := []struct {
		source, statement string
		args              []any
	}{
		{"route", `UPDATE issues SET route = 'role:control-reviewer' WHERE key = $1`, []any{issueKey}},
		{"session claimant", `UPDATE issues SET claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() WHERE key = $1`,
			[]any{issueKey, idRefRecoverySession}},
		{"primary document session credit", `
			INSERT INTO artifact_versions (artifact_id, number, markdown, authors)
			SELECT a.id, (SELECT max(v.number) + 1 FROM artifact_versions v WHERE v.artifact_id = a.id), '# Control',
			       jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $2::text))
			FROM artifacts a WHERE a.issue_key = $1 AND a.is_primary`, []any{issueKey, idRefRecoverySession}},
		{"comment reply, anchor or document", `UPDATE events SET payload = payload || jsonb_build_object('reply_to', $2::text) WHERE id = $1`,
			[]any{event, "0195d1a0-3242-7000-8000-0000000000c9"}},
		{"ask, party or session event", `UPDATE events SET payload = payload || jsonb_build_object('session_id', $2::text) WHERE id = $1`,
			[]any{event, idRefRecoverySession}},
		{"comment delivery attempt", `INSERT INTO comment_deliveries (comment_id, target, attempt, delivery, state) VALUES ($1::uuid, $2, 1, 'steer', 'sent')`,
			[]any{commentID, "session:" + idRefRecoverySession}},
		{"thread Inbox row", `
			INSERT INTO user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at)
			VALUES ('control@example.test', $1::uuid, 'comment', $2, $3, now() - interval '1 hour', now())`, []any{commentID, project, issueKey}},
	}
	if len(plants) != len(recoveryRecipientSources) {
		t.Fatalf("%d plants for %d recipient sources", len(plants), len(recoveryRecipientSources))
	}
	if counts, err := recoveryCountRecipientSources(ctx, pool, []int64{event}); err != nil {
		t.Fatal(err)
	} else if err := recoveryCheckNoRecipientSources(counts); err != nil {
		t.Fatalf("the judged comment's event before any plant: %v", err)
	}
	for _, plant := range plants {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var counts map[string]int64
		_, err = tx.Exec(ctx, plant.statement, plant.args...)
		if err == nil {
			counts, err = recoveryCountRecipientSources(ctx, tx, []int64{event})
		}
		if rollbackErr := tx.Rollback(ctx); err != nil || rollbackErr != nil {
			t.Fatalf("plant a %s: err=%v rollback=%v", plant.source, err, rollbackErr)
		}
		for _, source := range recoveryRecipientSources {
			want := int64(0)
			if source == plant.source {
				want = 1
			}
			if counts[source] != want {
				t.Errorf("with a planted %s, the %s count is %d, want %d", plant.source, source, counts[source], want)
			}
		}
	}
}

func recoveryCheckNoRecipientSources(counts map[string]int64) error {
	var problems []string
	for _, source := range recoveryRecipientSources {
		count, counted := counts[source]
		switch {
		case !counted:
			problems = append(problems, source+" not counted")
		case count != 0:
			problems = append(problems, fmt.Sprintf("%s counted %d", source, count))
		}
	}
	if len(problems) > 0 {
		return errors.New("the write's events hold a recipient source the oracle names no item for: " + strings.Join(problems, "; "))
	}
	return nil
}

type recoveryFirstWrite struct {
	Label        string
	Writer       string
	Method       string
	Path         string
	Key          string
	Status       int
	EventsBefore int64
	Events       []string
	Answer       httpAnswer
	TE           []string
	Window       identifierTimeWindow
}

func recoveryAssertFirstAnswer(t *testing.T, pool *pgxpool.Pool, write recoveryFirstWrite, want map[string]any) {
	t.Helper()
	res, err := recoveryCheckAnswerHeaders(recoveryHeaderCase{Writer: write.Writer, Method: write.Method, Path: write.Path, Key: write.Key, Status: write.Status}, write.Answer, write.TE, write.Window)
	if err != nil || !res.Equal {
		t.Errorf("%s first answer status or headers: err=%v differences=%v", write.Label, err, res.Differences)
	}
	var recipients *expectedWriteRecipients
	if write.Writer != "W" {
		events, types := recoveryWrittenEvents(t, pool, write.EventsBefore)
		if err := recoveryCheckWrittenTypes(types, write.Events); err != nil {
			t.Errorf("%s events: %v", write.Label, err)
		}
		counts, err := recoveryCountRecipientSources(context.Background(), pool, events)
		if err != nil {
			t.Fatalf("count the recipient sources of %s: %v", write.Label, err)
		}
		if err := recoveryCheckNoRecipientSources(counts); err != nil {
			t.Errorf("%s first answer audience: %v", write.Label, err)
		}
		audience := recoveryExpectedRecipients(t, pool, write.EventsBefore, "")
		recipients = &audience
	}
	if err := recoveryCheckObjectAnswer(write.Answer.body, want, recipients); err != nil {
		t.Errorf("%s first answer members: %v", write.Label, err)
	}
}

func recoveryTime(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}

func recoveryTimePtr(at *time.Time) any {
	if at == nil {
		return nil
	}
	return recoveryTime(*at)
}

func recoveryPersonAdvice(t *testing.T, actor []byte, issueStatus string) map[string]any {
	t.Helper()
	var writer struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(actor, &writer); err != nil || writer.Kind != "user" {
		t.Fatalf("a judged first answer is a person's write, but its stored actor is of kind %q: %v", writer.Kind, err)
	}
	return map[string]any{"issue_status": issueStatus, "session_writes_since_human": 0, "your_open_asks": []any{}}
}

func recoveryDecisionBlocks(t *testing.T, markdown string) int {
	t.Helper()
	if strings.Contains(markdown, ":::") {
		t.Fatal("a stored document holds a typed block opening, whose blocks this oracle does not count")
	}
	return 0
}

func recoveryIssueAnswerWant(t *testing.T, pool *pgxpool.Pool, writer, project, title string) map[string]any {
	t.Helper()
	recoveryRetainCurrentState(t, pool, "first-answer-issue")
	ctx := context.Background()
	var (
		matched, relations, attachments, links, artifacts, checks, nearCopies         int64
		key, storedProject, storedTitle, status, rank, primaryID, outcome, nearCopy   string
		number, lastSeq, terms, related                                               int
		priority                                                                      *int
		labels, blockedBy                                                             []string
		parent, assignee, route, repo, defaultRepo, dueDate, markdown, search, reason *string
		createdBy                                                                     []byte
		createdAt, updatedAt                                                          time.Time
		closedAt                                                                      *time.Time
		claimed                                                                       bool
	)
	if err := pool.QueryRow(ctx, `
		SELECT count(*) OVER (), i.key, i.project_key, i.number, i.title, i.status, i.priority, i.rank, i.labels,
		       i.parent_key, i.assignee, i.route, i.repo, p.default_repo, to_char(i.due_date, 'YYYY-MM-DD'),
		       i.created_by, i.created_at, i.updated_at, i.closed_at, i.last_seq, i.claimed_by IS NOT NULL,
		       coalesce((SELECT array_agg(l.target_key ORDER BY l.target_key) FROM issue_links l
		                 WHERE l.issue_key = i.key AND l.kind = 'blocked_by'), '{}'),
		       (SELECT count(*) FROM priority_tuples r WHERE r.from_kind = 'issue' AND r.from_id = i.key AND r.kind = 'advances'),
		       (SELECT count(*) FROM issue_components c WHERE c.issue_key = i.key),
		       (SELECT count(*) FROM issue_external_links x WHERE x.issue_key = i.key)
		FROM issues i JOIN projects p ON p.key = i.project_key
		WHERE i.project_key = $1 AND i.title = $2
	`, project, title).Scan(&matched, &key, &storedProject, &number, &storedTitle, &status, &priority, &rank, &labels,
		&parent, &assignee, &route, &repo, &defaultRepo, &dueDate, &createdBy, &createdAt, &updatedAt, &closedAt, &lastSeq,
		&claimed, &blockedBy, &relations, &attachments, &links); err != nil {
		t.Fatalf("read the issue a create stored: %v", err)
	}
	if matched != 1 || parent != nil || claimed || relations != 0 || attachments != 0 || links != 0 {
		t.Fatalf("issue %s is not the one unclaimed root issue its create named, with no advanced priority, component attachment or external link", key)
	}
	if err := pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM artifacts WHERE issue_key = $1), a.id::text,
		       (SELECT v.markdown FROM artifact_versions v WHERE v.artifact_id = a.id ORDER BY v.number DESC LIMIT 1)
		FROM artifacts a WHERE a.issue_key = $1 AND a.is_primary
	`, key).Scan(&artifacts, &primaryID, &markdown); err != nil || artifacts != 1 {
		t.Fatalf("issue %s holds %d artifacts, want its spec alone: %v", key, artifacts, err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*), coalesce(min(outcome), ''), min(search), min(reason),
		       coalesce(max(cardinality(terms)), 0), coalesce(max(related_count), 0)
		FROM related_checks WHERE source_kind = 'issue' AND source_issue_key = $1
	`, key).Scan(&checks, &outcome, &search, &reason, &terms, &related); err != nil {
		t.Fatalf("read the related-item check of issue %s: %v", key, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*), coalesce(min(outcome), '') FROM near_copy_checks WHERE issue_key = $1`, key).Scan(&nearCopies, &nearCopy); err != nil {
		t.Fatalf("read the near-copy check of issue %s: %v", key, err)
	}
	if checks != 1 || outcome != "none" || terms != 0 || related != 0 || search == nil || nearCopies != 1 || nearCopy != "passed" {
		t.Fatalf("issue %s recorded %d related-item checks (outcome %q, %d terms, %d related) and %d near-copy checks (outcome %q), not one check that searched, picked no term and related nothing beside one gate that passed",
			key, checks, outcome, terms, related, nearCopies, nearCopy)
	}
	suggestions := map[string]any{"outcome": outcome, "search": *search, "related": []any{}}
	switch {
	case reason == nil:
	case *reason == "no_embedder":
		suggestions["search_note"] = "meaning search is off on this server"
	default:
		t.Fatalf("issue %s searched by keywords alone for %q, a reason whose note this oracle does not derive", key, *reason)
	}
	advice := recoveryPersonAdvice(t, createdBy, status)
	if markdown != nil && strings.TrimSpace(*markdown) != "" {
		advice["decision_blocks"] = recoveryDecisionBlocks(t, *markdown)
	}
	advice["suggestions"] = suggestions
	if blockedBy == nil {
		blockedBy = []string{}
	}
	resolvedRepo := repo
	if resolvedRepo == nil {
		resolvedRepo = defaultRepo
	}
	want := map[string]any{
		"key": key, "project": storedProject, "number": number, "title": storedTitle, "status": status,
		"priority": priority, "resolved_priority": priority, "priority_from": nil, "rank": rank, "labels": labels,
		"parent": nil, "blocked_by": blockedBy, "advances": []any{}, "advances_revision": 0, "assignee": assignee,
		"claim": nil, "components": map[string]any{"mode": "inherit", "ids": []any{}, "unknown": []any{}, "reason": nil, "inherited_from": nil},
		"external_links": []any{}, "route": route, "repo": repo, "resolved_repo": resolvedRepo, "due_date": dueDate,
		"created_by": json.RawMessage(createdBy), "created_at": recoveryTime(createdAt), "updated_at": recoveryTime(updatedAt),
		"closed_at": recoveryTimePtr(closedAt), "primary_artifact_id": primaryID, "verification_artifact_id": "",
		"plan_artifact_id": "", "decisions_artifact_id": "", "last_seq": lastSeq, "advice": advice,
	}
	if writer != "W" {
		want["needs"] = blockedBy
		var revision int64
		if err := pool.QueryRow(ctx, `SELECT coalesce((SELECT revision FROM delivery_rank_issue_revisions WHERE issue_key = $1), 0)`, key).Scan(&revision); err != nil {
			t.Fatalf("read the delivery-rank revision of issue %s: %v", key, err)
		}
		want["rank_revision"] = revision
	}
	return want
}

func recoveryUploadAnswerWant(t *testing.T, pool *pgxpool.Pool, writer, issueKey, name string) map[string]any {
	t.Helper()
	recoveryRetainCurrentState(t, pool, "first-answer-upload")
	ctx := context.Background()
	var (
		matched                                                        int64
		id, project, refKey, slug, storedName, kind, role, issueStatus string
		owner, sessionID                                               *string
		primary                                                        bool
		createdBy                                                      []byte
		createdAt                                                      time.Time
	)
	if err := pool.QueryRow(ctx, `
		SELECT count(*) OVER (), a.id::text, a.issue_key, a.project_key, a.session_id, a.ref_key, a.slug, a.name, a.kind,
		       a.is_primary, coalesce(a.role, ''), a.created_by, a.created_at, i.status
		FROM artifacts a JOIN issues i ON i.key = a.issue_key
		WHERE a.issue_key = $1 AND a.name = $2
	`, issueKey, name).Scan(&matched, &id, &owner, &project, &sessionID, &refKey, &slug, &storedName, &kind, &primary,
		&role, &createdBy, &createdAt, &issueStatus); err != nil || matched != 1 || kind != "doc" {
		t.Fatalf("an upload to issue %s stored %d artifacts of its name, want one document: %v", issueKey, matched, err)
	}
	if writer != "W" {
		var deleted int64
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM artifact_deletions WHERE artifact_id = $1::uuid AND deleted_at IS NOT NULL`, id).Scan(&deleted); err != nil || deleted != 0 {
			t.Fatalf("read the deletion of the document an upload stored: deleted=%d err=%v", deleted, err)
		}
	}
	rows, err := pool.Query(ctx, `
		SELECT v.number, v.named, v.summary, v.authors, v.created_at, coalesce(v.size, octet_length(v.markdown)),
		       v.mime, v.sha256, coalesce(v.markdown, '')
		FROM artifact_versions v WHERE v.artifact_id = $1::uuid ORDER BY v.number
	`, id)
	if err != nil {
		t.Fatal(err)
	}
	versions := []any{}
	var markdown string
	for rows.Next() {
		var (
			number             int
			named              bool
			summary, mime, sha *string
			size               *int
			authors            []byte
			at                 time.Time
		)
		if err := rows.Scan(&number, &named, &summary, &authors, &at, &size, &mime, &sha, &markdown); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		version := map[string]any{"number": number, "named": named, "summary": summary, "authors": json.RawMessage(authors), "created_at": recoveryTime(at)}
		if size != nil {
			version["size"] = *size
		}
		if mime != nil {
			version["mime"] = *mime
		}
		if sha != nil {
			version["sha256"] = *sha
		}
		versions = append(versions, version)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(versions) != 1 {
		t.Fatalf("an upload of a new document stored %d versions, want 1", len(versions))
	}
	artifact := map[string]any{
		"id": id, "issue_key": owner, "project": project, "session_id": sessionID, "ref_key": refKey, "slug": slug,
		"name": storedName, "kind": kind, "primary": primary, "created_by": json.RawMessage(createdBy),
		"created_at": recoveryTime(createdAt), "versions": versions,
	}
	if role != "" {
		artifact["role"] = role
	}
	advice := recoveryPersonAdvice(t, createdBy, issueStatus)
	advice["decision_blocks"] = recoveryDecisionBlocks(t, markdown)
	return map[string]any{"artifact": artifact, "version": versions[0], "advice": advice}
}

func recoveryCommentAnswerWant(t *testing.T, pool *pgxpool.Pool, issueKey, body string, created bool) map[string]any {
	t.Helper()
	recoveryRetainCurrentState(t, pool, "first-answer-comment")
	var (
		matched, sides                   int64
		id, storedBody, issueStatus      string
		owner, artifactID, answers, turn *string
		author                           []byte
		resolved, plain                  bool
		resolvedAt, editedAt             *time.Time
		createdAt                        time.Time
	)
	if err := pool.QueryRow(context.Background(), `
		SELECT count(*) OVER (), c.id::text, c.issue_key, c.artifact_id::text, c.author, c.body, c.answers::text, c.turn,
		       c.resolved, c.resolved_at, c.edited_at, c.created_at, i.status,
		       c.anchor IS NULL AND c.reply_to IS NULL AND c.ask_id IS NULL AND c.resolved_by IS NULL AND c.suggestion IS NULL
		         AND c.replies_to_block IS NULL AND c.deleted_at IS NULL AND c.deleted_by IS NULL,
		       (SELECT count(*) FROM comment_mentions m WHERE m.comment_id = c.id)
		         + (SELECT count(*) FROM comment_deliveries d WHERE d.comment_id = c.id)
		FROM comments c JOIN issues i ON i.key = c.issue_key
		WHERE c.issue_key = $1 AND c.body = $2
	`, issueKey, body).Scan(&matched, &id, &owner, &artifactID, &author, &storedBody, &answers, &turn, &resolved,
		&resolvedAt, &editedAt, &createdAt, &issueStatus, &plain, &sides); err != nil {
		t.Fatalf("read the comment a write left on issue %s: %v", issueKey, err)
	}
	if matched != 1 || !plain || sides != 0 {
		t.Fatalf("issue %s holds %d comments of the written body, want one root comment with no anchor, mention, delivery, resolution, suggestion or deletion", issueKey, matched)
	}
	want := map[string]any{
		"id": id, "issue_key": owner, "artifact_id": artifactID, "author": json.RawMessage(author), "body": storedBody,
		"anchor": nil, "reply_to": nil, "answers": answers, "ask_id": nil, "turn": turn, "resolved": resolved,
		"resolved_by": nil, "resolved_at": recoveryTimePtr(resolvedAt), "edited_at": recoveryTimePtr(editedAt),
		"deleted_at": nil, "deleted_by": nil, "suggestion": nil, "created_at": recoveryTime(createdAt),
		"mentions": []any{}, "deliveries": []any{}, "reply_block": nil,
	}
	if created {
		want["advice"] = recoveryPersonAdvice(t, author, issueStatus)
	}
	return want
}

func recoveryCheckCaptureBindings(records []recoveryRequestRecord, raw []recoveryRawCapture, required []string) error {
	byLabel := map[string]recoveryRawCapture{}
	for _, capture := range raw {
		if _, duplicate := byLabel[capture.Label]; duplicate {
			return errors.New("raw exchange labels must be unique")
		}
		byLabel[capture.Label] = capture
		body, err := base64.StdEncoding.DecodeString(capture.ResponseBodyB64)
		if err != nil || len(body) != capture.ResponseBodyLen || recoverySHA256Bytes(body) != capture.ResponseBodySHA || bytes.HasSuffix(body, []byte{'\n'}) != capture.ResponseTrailLF {
			return errors.New("raw exchange body binding is incomplete")
		}
		if capture.TargetRole == "" || capture.WindowStart.IsZero() || capture.WindowEnd.Before(capture.WindowStart) {
			return errors.New("raw exchange lacks its role or request window")
		}
	}
	for _, label := range required {
		if _, present := byLabel[label]; !present {
			return errors.New("required original, reference or historical exchange is missing")
		}
	}
	for _, record := range records {
		capture, present := byLabel[record.Label]
		if !present || capture.ResponseStatus != record.Status || capture.ResponseBodySHA != record.BodySHA256 || capture.ResponseBodyLen != record.BodyLen || capture.ResponseTrailLF != record.BodyTrailingLF ||
			capture.Method != record.Method || capture.Path != record.Path || capture.RequestHeaders.Get(contracts.IdempotencyKeyHeader) != record.IdempotencyKey {
			return errors.New("report record is not bound to its retained exchange")
		}
	}
	return nil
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
		FillPass:    strings.TrimSpace(os.Getenv(idRefRecoveryFillPassEnv)),
	}
	switch in.FillPass {
	case "":
		in.FillPass = idRefRecoveryFillNatural
	case idRefRecoveryFillNatural, idRefRecoveryFillForced, idRefRecoveryFillControl:
	case idRefRecoveryFillRetention:
		in.BaseBin = requireExecutableFile(t, idRefBaseBinEnv, strings.TrimSpace(os.Getenv(idRefBaseBinEnv)))
		in.BaseSHA = requireCommit(idRefBaseCommitEnv)
	default:
		t.Fatalf("%s=%q invalid, want %q, %q, %q or %q", idRefRecoveryFillPassEnv, in.FillPass, idRefRecoveryFillNatural, idRefRecoveryFillForced,
			idRefRecoveryFillRetention, idRefRecoveryFillControl)
	}
	recordPath := requireNonEmpty(idRefRecoverySelectionEnv)
	record, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatalf("%s: %v", idRefRecoverySelectionEnv, err)
	}
	if in.Expectation, err = recoveryParseSelectionRecord(record, in.Commit); err != nil {
		t.Fatalf("%s=%s: %v", idRefRecoverySelectionEnv, recordPath, err)
	}
	in.SelectionSHA256 = recoverySHA256Bytes(record)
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
	start := time.Now().UTC().Add(-identifierWindowMargin)
	ans, te := doHTTPRequestWithTE(t, client, method, baseURL+path, "", headers, body)
	end := time.Now().UTC().Add(identifierWindowMargin)
	window := identifierTimeWindow{Start: start, End: end}
	wantHeaders := ans.header.Clone()
	wantTE := recoveryReferenceFraming(ans.status, ans.body, wantHeaders, window)
	framing := compareIdentifierAnswers(
		identifierObservedAnswer{Method: method, Status: ans.status, Header: wantHeaders, TransferEncoding: wantTE, Body: ans.body, Window: window},
		identifierObservedAnswer{Method: method, Status: ans.status, Header: ans.header, TransferEncoding: te, Body: ans.body, Window: window},
		identifierComparisonConfig{Mode: compareBToH},
	)
	if !framing.Equal {
		t.Errorf("response framing differs from buffered HTTP/1.1 contract: %v", framing.Differences)
	}
	return ans, te, window
}

func recoveryCountTables(t *testing.T, pool *pgxpool.Pool) map[string]int64 {
	t.Helper()
	snap := captureEffectSnapshot(t, context.Background(), pool, nil, recoveryEffectTables)
	recoveryRetainSnapshot(t, pool, t.Name()+"/counts", snap)
	out := make(map[string]int64, len(snap.Counts))
	for table, count := range snap.Counts {
		out[table] = int64(count)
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

var recoveryEffectTables = []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms", "comments", "asks", "ask_followers", "architecture_sources"}

var recoveryStatusChangeTables = []string{"comments", "events", "issues", "request_keys", "request_key_steps"}

var recoveryStatusChangeWrites = func() []string {
	tables := identifierRouteWrites(http.MethodPost, "/api/v1/issues/{key}/status-change")
	for _, set := range slices.Concat(identifierCommentWrite, [][]string{{"refs", "comment_block_refs"}, {"graph_nodes", "graph_tuples"}}) {
		tables = identifierWithTables(tables, set)
	}
	return tables
}()

type recoveryEffects struct {
	Counts map[string]int64
	Snap   identifierEffectSnapshot
}

func recoveryCaptureEffects(t *testing.T, stack *identifierRoleStack, label string) recoveryEffects {
	t.Helper()
	stack.quiesce(t, label)
	snap := captureEffectSnapshot(t, context.Background(), stack.Pool, nil, recoveryEffectTables)
	recoveryRetainSnapshot(t, stack.Pool, label, snap)
	counts := make(map[string]int64, len(snap.Counts))
	for table, count := range snap.Counts {
		counts[table] = int64(count)
	}
	return recoveryEffects{Counts: counts, Snap: snap}
}

func recoveryAssertNoEffect(t *testing.T, label string, before, after recoveryEffects) {
	t.Helper()
	recoveryAssertCountsUnchanged(t, label, before.Counts, after.Counts)
	assertEffectSnapshotEqual(t, label, before.Snap, after.Snap)
}

func recoveryReadStoredKey(t *testing.T, pool *pgxpool.Pool, login, key string) recoveryStoredKey {
	t.Helper()
	recoveryRetainCurrentState(t, pool, "stored-key-read")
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
			if k == idRefRecoveryStoredHeaderPrefix+"write recipients" {
				if len(vals) != 1 {
					t.Fatal("stored recipient metadata must hold exactly one value")
				}
				value, err := decodeStrictJSON([]byte(vals[0]))
				if err != nil || validateWriteRecipientsSchema(value) != nil {
					t.Fatal("stored recipient metadata must hold a complete recipient object")
				}
				out.Recipients = json.RawMessage(vals[0])
				continue
			}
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
	snap := captureEffectSnapshot(t, context.Background(), pool, nil, recoveryEffectTables)
	recoveryRetainSnapshot(t, pool, t.Name()+"/all-keys", snap)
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
		out[p.login+"|"+p.key] = famKeyedKeyRowDigest(t, pool, p.login, p.key)
	}
	return out
}

func recoveryDumpRequestKeysEvidence(t *testing.T, pool *pgxpool.Pool, outPath string, in recoveryInputs) {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `
		SELECT login, idempotency_key, method, path, attempt, status,
		       coalesce(headers::text, ''), encode(coalesce(response, ''::bytea), 'base64'),
		       coalesce(recovery::text, ''), committed_at, created_at, request_digest, leased_at,
		       row_to_json(request_keys)
		FROM request_keys
		ORDER BY login, idempotency_key
	`)
	if err != nil {
		t.Fatalf("dump request_keys evidence: %v", err)
	}
	defer rows.Close()
	type dumpedRow struct {
		Login         string          `json:"login"`
		Key           string          `json:"idempotency_key"`
		Method        string          `json:"method"`
		Path          string          `json:"path"`
		Attempt       int             `json:"attempt"`
		Status        *int            `json:"status"`
		HeadersJSON   string          `json:"headers_json"`
		ResponseB64   string          `json:"response_b64"`
		Recovery      string          `json:"recovery_json"`
		CommittedAt   *time.Time      `json:"committed_at,omitempty"`
		CreatedAt     time.Time       `json:"created_at"`
		RequestDigest string          `json:"request_digest"`
		LeasedAt      *time.Time      `json:"leased_at"`
		FullRow       json.RawMessage `json:"full_row"`
	}
	var all []dumpedRow
	for rows.Next() {
		var r dumpedRow
		if err := rows.Scan(&r.Login, &r.Key, &r.Method, &r.Path, &r.Attempt, &r.Status,
			&r.HeadersJSON, &r.ResponseB64, &r.Recovery, &r.CommittedAt, &r.CreatedAt, &r.RequestDigest, &r.LeasedAt, &r.FullRow); err != nil {
			t.Fatalf("scan dumped request_keys row: %v", err)
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate dumped request_keys: %v", err)
	}
	rows.Close()
	stepRows, err := pool.Query(ctx, `SELECT row_to_json(s) FROM request_key_steps s ORDER BY login, idempotency_key, entry->>'key'`)
	if err != nil {
		t.Fatalf("dump request_key_steps evidence: %v", err)
	}
	var steps []json.RawMessage
	for stepRows.Next() {
		var row json.RawMessage
		if err := stepRows.Scan(&row); err != nil {
			stepRows.Close()
			t.Fatal(err)
		}
		steps = append(steps, row)
	}
	stepRows.Close()
	if err := stepRows.Err(); err != nil {
		t.Fatal(err)
	}
	envelope := map[string]any{
		"role":              in.Role,
		"target_label":      in.targetLabel(),
		"rehearsal_notice":  in.Banner,
		"request_keys":      all,
		"request_key_steps": steps,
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
		return 0, nil, nil, errors.New("wire-answer migration left a canonical-write marker in storage")
	}
	if wantStatus >= 200 && wantStatus < 300 &&
		(wantStatus == http.StatusNoContent || stored.Recipients != nil || bytes.HasPrefix(bytes.TrimSpace(wantBody), []byte("["))) {
		if recoveryWantsEnvelope(preferMode) {
			recipients := stored.Recipients
			if recipients == nil {
				recipients = json.RawMessage(`{"known":false,"items":[],"event_ids":[]}`)
			}
			value := json.RawMessage(wantBody)
			if wantStatus == http.StatusNoContent {
				wantStatus, value = http.StatusOK, json.RawMessage("null")
			}
			encoded, encodeErr := json.Marshal(struct {
				Value      json.RawMessage `json:"value"`
				Recipients json.RawMessage `json:"write_recipients"`
			}{value, recipients})
			if encodeErr != nil {
				return 0, nil, nil, encodeErr
			}
			wantBody = append(encoded, '\n')
			wantHeaders.Set("Content-Type", "application/json")
			wantHeaders.Del("Content-Length")
			wantHeaders.Set("Preference-Applied", wbRecipientPreference)
		} else {
			wantHeaders.Del("Preference-Applied")
		}
		recoveryMergeVary(wantHeaders, wantHeaders.Values("Vary"), []string{"Prefer"})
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
	for k, vals := range firstAns.header {
		canon := http.CanonicalHeaderKey(k)
		switch canon {
		case "Date", "Content-Length", "Idempotency-Key", "Idempotency-Replayed", "Preference-Applied", "Content-Type":
			continue
		case "Vary":
			if stored.CanonicalHeader != "" || stored.Recipients != nil || wantStatus == http.StatusNoContent || bytes.HasPrefix(bytes.TrimSpace(stored.Response), []byte("[")) {
				continue
			}
		}
		if _, exists := wantHeaders[canon]; !exists {
			wantHeaders[canon] = slices.Clone(vals)
		}
	}
	if strings.HasPrefix(stored.Path, "/api/v1/") {
		if link, linked := firstAns.header["Link"]; linked {
			wantHeaders["Link"] = slices.Clone(link)
		}
	}
	if stored.CanonicalHeader == "" && (len(stored.PublicHeaders.Values("Vary")) > 0 || stored.Recipients != nil || *stored.Status == http.StatusNoContent || bytes.HasPrefix(bytes.TrimSpace(stored.Response), []byte("["))) {
		if strings.Contains(stored.Path, "/status-change") {
			wantHeaders["Vary"] = []string{"Accept-Encoding", "Dispatch-Trees"}
		} else {
			recoveryMergeVary(wantHeaders, firstAns.header.Values("Vary"), wantHeaders.Values("Vary"))
		}
	}
	wantTE := recoveryReferenceFraming(wantStatus, wantBody, wantHeaders, gotWin)

	left := identifierObservedAnswer{
		Method:           stored.Method,
		Status:           wantStatus,
		Header:           wantHeaders,
		TransferEncoding: wantTE,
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
		for _, field := range []string{"Date", "Content-Length"} {
			if _, present := sampleAns.header[field]; !present {
				t.Fatalf("negative-control sample lacks required %s", field)
			}
			bad := sampleAns
			bad.header = sampleAns.header.Clone()
			bad.header.Del(field)
			if res, err := recoveryCheckStoredReplay("neg-missing-"+field, sampleStored, sampleFirst, sampleKey, samplePrefer, bad, sampleTE, sampleWin); err != nil || res.Equal {
				t.Fatalf("missing %s accepted", field)
			}
		}
		badDate := sampleAns
		badDate.header = sampleAns.header.Clone()
		badDate.header.Set("Date", sampleWin.Start.Add(-time.Hour).Format(http.TimeFormat))
		if res, err := recoveryCheckStoredReplay("neg-wrong-date", sampleStored, sampleFirst, sampleKey, samplePrefer, badDate, sampleTE, sampleWin); err != nil || res.Equal {
			t.Fatal("wrong Date accepted")
		}
		if res, err := recoveryCheckStoredReplay("neg-wrong-te", sampleStored, sampleFirst, sampleKey, samplePrefer, sampleAns, []string{"chunked"}, sampleWin); err != nil || res.Equal {
			t.Fatal("wrong transfer encoding accepted")
		}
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
	identifierServesDatabase(proc.url(""), dbURL)
	identifierRecordLaunch(dbURL, proc.Output)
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

const (
	idRefRecoveryWObjectTitle    = "Quorvex Zemblan"
	idRefRecoveryHObjectTitle    = "Pruxtal Vondrake"
	idRefRecoveryHPreferredTitle = "Gristhel Omvarra"
	idRefRecoveryRFreshTitle     = "Trevique Snalbor"
	idRefRecoveryRLoneCRTitle    = "Yorvald Kemplisk"
)

func recoveryIssueRequestBody(t *testing.T, project, title, parent string, labels []string) string {
	t.Helper()
	payload := map[string]any{"project": project, "title": title, "spec": "# " + title + "\n", "force": true}
	if parent != "" {
		payload["parent"] = parent
	}
	if len(labels) > 0 {
		payload["labels"] = labels
	}
	return recoveryJSON(t, payload)
}

func recoveryCreateIssue(t *testing.T, client *http.Client, baseURL string, in recoveryInputs, project, title, parent string, labels []string, idemKey, preferMode, ua string) (httpAnswer, []string, identifierTimeWindow, string) {
	t.Helper()
	body := recoveryIssueRequestBody(t, project, title, parent, labels)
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
	start := recoveryReadStatusStart(t, pool, parentKey, childKey)
	initChildStatus := start.ChildStatus
	path := "/api/v1/issues/" + parentKey + "/status-change"
	body := recoveryJSON(t, map[string]any{
		"status":           "in_progress",
		"include_children": true,
		"actor":            map[string]string{"kind": "session", "id": idRefRecoverySession},
	})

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
		RowDigestBefore:    famKeyedKeyRowDigest(t, pool, login, idemKey),
		ParentKey:          parentKey,
		ChildKey:           childKey,
		StatusStart:        start,
	}
}

func recoverySeedArchSource(t *testing.T, pool *pgxpool.Pool, project, repo string) {
	t.Helper()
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
	recoveryRetainCurrentState(t, pool, "historical-identity")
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

	t.Cleanup(func() {
		_ = os.WriteFile(donePath, []byte("done\n"), 0o644)
		deadline := time.Now().Add(30 * time.Second)
		testwait.Until(t, "the recovery sidecar to write "+stoppedPath+", or 30s to pass", func() (string, bool) {
			_, err := os.Stat(stoppedPath)
			return fmt.Sprint(err), err == nil || !time.Now().Before(deadline)
		})
	})

	for _, value := range []string{dbURL, in.SigningKey, in.AgentToken} {
		if strings.ContainsAny(value, "\r\n") {
			t.Fatalf("a %s setting holds a line break", in.targetLabel())
		}
	}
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

type recoveryStartupExpectation struct {
	Migrations   []string `json:"migrations"`
	RecoveryOnly []string `json:"recovery_only"`
}

type recoverySelectionRecord struct {
	Selected struct {
		TagCommit string `json:"tag_commit"`
	} `json:"selected"`
	StartupExpectation *recoveryStartupExpectation `json:"startup_expectation"`
}

func recoveryParseSelectionRecord(raw []byte, commit string) (recoveryStartupExpectation, error) {
	var record recoverySelectionRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return recoveryStartupExpectation{}, fmt.Errorf("read the selection record: %w", err)
	}
	expectation := record.StartupExpectation
	switch {
	case record.Selected.TagCommit != commit:
		return recoveryStartupExpectation{}, fmt.Errorf("the selection record selects commit %q, not the recovery commit %s", record.Selected.TagCommit, commit)
	case expectation == nil:
		return recoveryStartupExpectation{}, errors.New("the selection record holds no startup_expectation")
	case expectation.Migrations == nil:
		return recoveryStartupExpectation{}, errors.New("the selection record's startup_expectation holds no migrations list")
	case expectation.RecoveryOnly == nil:
		return recoveryStartupExpectation{}, errors.New("the selection record's startup_expectation holds no recovery_only list")
	}
	return *expectation, nil
}

type recoveryStartupRow struct {
	Key  string `json:"key"`
	JSON string `json:"json"`
}

type recoveryStartupTable struct {
	Kind         string                       `json:"kind"`
	PartitionOf  string                       `json:"partition_of,omitempty"`
	PrimaryKey   []string                     `json:"primary_key"`
	Rows         []recoveryStartupRow         `json:"rows"`
	RowsSHA256   string                       `json:"rows_sha256"`
	Schema       map[string]map[string]string `json:"schema"`
	SchemaSHA256 string                       `json:"schema_sha256"`
}

type recoveryMigration struct {
	Version int64  `json:"version"`
	Name    string `json:"name"`
}

type recoveryStartupSnapshot struct {
	Label              string                          `json:"label"`
	Now                time.Time                       `json:"now"`
	Tables             map[string]recoveryStartupTable `json:"tables"`
	TextTreePartitions []recoveryTreePartition         `json:"text_tree_partitions"`
}

const recoveryStartupLargeValue = 4096

const recoveryStartupFillHold = "search-text-versions-fill"

const recoveryStartupOutboxHold = "dispatch-outbox"

const recoveryStartupPruneAge = 10 * time.Minute

const recoveryFactsAheadCursor = "legion_observations_ahead"

const recoveryStartupReachMargin = time.Second

const recoveryStartupLiveWindow = 15 * time.Second

const recoveryStartupSchemaSQL = `
	WITH rel AS (SELECT (quote_ident('public') || '.' || quote_ident($1::text))::regclass AS oid)
	SELECT 'column', a.attname::text, format_type(a.atttypid, a.atttypmod)
	       || CASE WHEN a.attnotnull THEN ' not null' ELSE '' END
	       || coalesce(' default ' || pg_get_expr(d.adbin, d.adrelid), '')
	       || CASE WHEN a.attidentity <> '' THEN ' identity ' || a.attidentity::text ELSE '' END
	       || CASE WHEN a.attgenerated <> '' THEN ' generated ' || a.attgenerated::text ELSE '' END
	FROM rel, pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
	WHERE a.attrelid = rel.oid AND a.attnum > 0 AND NOT a.attisdropped
	UNION ALL
	SELECT 'constraint', c.conname::text, pg_get_constraintdef(c.oid) FROM rel, pg_constraint c WHERE c.conrelid = rel.oid
	UNION ALL
	SELECT 'index', i.indexrelid::regclass::text, pg_get_indexdef(i.indexrelid) FROM rel, pg_index i WHERE i.indrelid = rel.oid
	UNION ALL
	SELECT 'trigger',
	       CASE WHEN t.tgisinternal AND c.oid IS NOT NULL THEN rc.relname || '.' || c.conname || ' ' || p.proname ELSE t.tgname::text END,
	       replace(pg_get_triggerdef(t.oid), quote_ident(t.tgname), '') || ' enabled ' || t.tgenabled::text
	FROM rel, pg_trigger t
	JOIN pg_proc p ON p.oid = t.tgfoid
	LEFT JOIN pg_constraint c ON c.oid = t.tgconstraint
	LEFT JOIN pg_class rc ON rc.oid = c.conrelid
	WHERE t.tgrelid = rel.oid`

func recoveryStartupTableOf(primaryKey, rows []string, schema map[string]map[string]string) (recoveryStartupTable, error) {
	table := recoveryStartupTable{PrimaryKey: primaryKey, Rows: make([]recoveryStartupRow, 0, len(rows)), Schema: schema}
	digest := sha256.New()
	for _, line := range rows {
		var columns map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &columns); err != nil {
			return recoveryStartupTable{}, err
		}
		key, err := identifierSnapshotRowKey(primaryKey, columns)
		if err != nil {
			return recoveryStartupTable{}, err
		}
		kept, large := line, false
		for column, value := range columns {
			if len(value) > recoveryStartupLargeValue {
				columns[column], _ = json.Marshal(fmt.Sprintf("sha256=%s bytes=%d", recoverySHA256Bytes(value), len(value)))
				large = true
			}
		}
		if large {
			encoded, err := json.Marshal(columns)
			if err != nil {
				return recoveryStartupTable{}, err
			}
			kept = string(encoded)
		}
		table.Rows = append(table.Rows, recoveryStartupRow{Key: key, JSON: kept})
		_, _ = digest.Write([]byte(kept))
		_, _ = digest.Write([]byte{'\n'})
	}
	encoded, err := json.Marshal(schema)
	if err != nil {
		return recoveryStartupTable{}, err
	}
	table.RowsSHA256 = hex.EncodeToString(digest.Sum(nil))
	table.SchemaSHA256 = recoverySHA256Bytes(encoded)
	return table, nil
}

func recoveryReadStartupSnapshot(t *testing.T, pool *pgxpool.Pool, label string) recoveryStartupSnapshot {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("startup snapshot %s: %v", label, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	snap := recoveryStartupSnapshot{Label: label, Tables: map[string]recoveryStartupTable{}}
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&snap.Now); err != nil {
		t.Fatalf("startup snapshot %s: read now(): %v", label, err)
	}
	listed, err := tx.Query(ctx, `
		SELECT c.relname::text, c.relkind::text,
		       coalesce((SELECT p.relname::text FROM pg_inherits i JOIN pg_class p ON p.oid = i.inhparent WHERE i.inhrelid = c.oid), '')
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') ORDER BY c.relname`)
	if err != nil {
		t.Fatalf("startup snapshot %s: list the tables of schema public: %v", label, err)
	}
	type listedTable struct{ Name, Kind, PartitionOf string }
	tables, err := pgx.CollectRows(listed, pgx.RowToStructByPos[listedTable])
	if err != nil {
		t.Fatalf("startup snapshot %s: list the tables of schema public: %v", label, err)
	}
	for _, table := range tables {
		read, err := recoveryReadStartupTable(ctx, tx, table.Name, table.Kind, table.PartitionOf)
		if err != nil {
			t.Fatalf("startup snapshot %s: table %s: %v", label, table.Name, err)
		}
		read.Kind, read.PartitionOf = table.Kind, table.PartitionOf
		snap.Tables[table.Name] = read
	}
	if snap.TextTreePartitions, err = recoveryReadTreePartitions(ctx, tx, snap.Tables["text_trees"]); err != nil {
		t.Fatalf("startup snapshot %s: %v", label, err)
	}
	return snap
}

func recoveryReadStartupTable(ctx context.Context, tx pgx.Tx, table, kind, partitionOf string) (recoveryStartupTable, error) {
	keyRows, err := tx.Query(ctx, `
		SELECT a.attname::text
		FROM pg_index i
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
		WHERE i.indrelid = (quote_ident('public') || '.' || quote_ident($1::text))::regclass
		  AND i.indisprimary
		ORDER BY array_position(i.indkey, a.attnum)`, table)
	if err != nil {
		return recoveryStartupTable{}, fmt.Errorf("read the primary key: %w", err)
	}
	primaryKey, err := pgx.CollectRows(keyRows, pgx.RowTo[string])
	if err != nil {
		return recoveryStartupTable{}, fmt.Errorf("read the primary key: %w", err)
	}
	var rows []string
	if partitionOf == "" {
		order := "1"
		if len(primaryKey) > 0 {
			columns := make([]string, len(primaryKey))
			for i, column := range primaryKey {
				columns[i] = pgx.Identifier{"r", column}.Sanitize()
			}
			order = strings.Join(columns, ", ")
		}
		from := pgx.Identifier{"public", table}.Sanitize() + " r"
		if kind == "p" {
			from = fmt.Sprintf(`(SELECT t.*, c.relname::text AS tableoid FROM %s t JOIN pg_class c ON c.oid = t.tableoid) r`, pgx.Identifier{"public", table}.Sanitize())
		}
		rowRows, err := tx.Query(ctx, fmt.Sprintf(`SELECT row_to_json(r)::text FROM %s ORDER BY %s`, from, order))
		if err != nil {
			return recoveryStartupTable{}, fmt.Errorf("read the rows: %w", err)
		}
		if rows, err = pgx.CollectRows(rowRows, pgx.RowTo[string]); err != nil {
			return recoveryStartupTable{}, fmt.Errorf("read the rows: %w", err)
		}
	}
	schemaRows, err := tx.Query(ctx, recoveryStartupSchemaSQL, table)
	if err != nil {
		return recoveryStartupTable{}, fmt.Errorf("read the schema: %w", err)
	}
	schema := map[string]map[string]string{}
	var entry, name, definition string
	if _, err := pgx.ForEachRow(schemaRows, []any{&entry, &name, &definition}, func() error {
		if schema[entry] == nil {
			schema[entry] = map[string]string{}
		}
		if _, named := schema[entry][name]; named {
			return fmt.Errorf("two %s entries are named %s", entry, name)
		}
		schema[entry][name] = definition
		return nil
	}); err != nil {
		return recoveryStartupTable{}, fmt.Errorf("read the schema: %w", err)
	}
	return recoveryStartupTableOf(primaryKey, rows, schema)
}

type recoveryStartupDelta struct {
	Key           string
	Before, After map[string]json.RawMessage
	Columns       []string
}

func (d recoveryStartupDelta) row() map[string]json.RawMessage {
	if d.After != nil {
		return d.After
	}
	return d.Before
}

func recoveryStartupDecode(row recoveryStartupRow) map[string]json.RawMessage {
	columns := map[string]json.RawMessage{}
	_ = json.Unmarshal([]byte(row.JSON), &columns)
	return columns
}

func recoveryStartupDeltas(before, after recoveryStartupTable) []recoveryStartupDelta {
	afterRows := map[string][]map[string]json.RawMessage{}
	for _, row := range after.Rows {
		afterRows[row.Key] = append(afterRows[row.Key], recoveryStartupDecode(row))
	}
	var deltas []recoveryStartupDelta
	matched := map[string]int{}
	for _, row := range before.Rows {
		was := recoveryStartupDecode(row)
		if matched[row.Key] >= len(afterRows[row.Key]) {
			deltas = append(deltas, recoveryStartupDelta{Key: row.Key, Before: was})
			continue
		}
		is := afterRows[row.Key][matched[row.Key]]
		matched[row.Key]++
		if columns := recoveryStartupChangedColumns(was, is); len(columns) > 0 {
			deltas = append(deltas, recoveryStartupDelta{Key: row.Key, Before: was, After: is, Columns: columns})
		}
	}
	seen := map[string]int{}
	for _, row := range after.Rows {
		if seen[row.Key]++; seen[row.Key] > matched[row.Key] {
			deltas = append(deltas, recoveryStartupDelta{Key: row.Key, After: recoveryStartupDecode(row)})
		}
	}
	return deltas
}

func recoveryStartupChangedColumns(was, is map[string]json.RawMessage) []string {
	var columns []string
	for _, column := range sortedMapKeys(was, is) {
		old, had := was[column]
		next, has := is[column]
		if !had || !has || !bytes.Equal(old, next) {
			columns = append(columns, column)
		}
	}
	return columns
}

type recoveryStartupContext struct {
	commit        string
	expectation   recoveryStartupExpectation
	before, after recoveryStartupSnapshot
	instances     map[string]bool
	registered    map[string]bool
	builds        map[string]bool
	assets        map[string]bool
	fillHolder    string
	retained      map[string]map[string]bool
	dropped       map[string]bool
}

func (c *recoveryStartupContext) allowRetention(r *recoveryRetention) {
	c.retained, c.dropped = map[string]map[string]bool{}, map[string]bool{}
	for table, keys := range r.Selected {
		c.retained[table] = map[string]bool{}
		for _, key := range keys {
			c.retained[table][key] = true
		}
	}
	for _, name := range r.SelectedPartitions {
		c.dropped[name] = true
	}
}

func newRecoveryStartupContext(commit string, expectation recoveryStartupExpectation, before, after recoveryStartupSnapshot) *recoveryStartupContext {
	c := &recoveryStartupContext{commit: commit, expectation: expectation, before: before, after: after,
		instances: map[string]bool{}, registered: map[string]bool{}, builds: map[string]bool{}, assets: map[string]bool{}}
	for _, d := range recoveryStartupDeltas(before.Tables["server_processes"], after.Tables["server_processes"]) {
		if d.Before == nil && recoveryStartupString(d.After, "commit") == commit {
			c.instances[recoveryStartupString(d.After, "instance")] = true
			if build := recoveryStartupString(d.After, "dashboard_build"); build != "" {
				c.builds[build] = true
			}
		}
	}
	for _, row := range after.Tables["server_processes"].Rows {
		c.registered[recoveryStartupString(recoveryStartupDecode(row), "instance")] = true
	}
	for _, row := range after.Tables["dashboard_build_assets"].Rows {
		if columns := recoveryStartupDecode(row); c.builds[recoveryStartupString(columns, "build")] {
			c.assets[recoveryStartupString(columns, "path")] = true
		}
	}
	for _, row := range after.Tables["duty_holds"].Rows {
		if columns := recoveryStartupDecode(row); recoveryStartupString(columns, "name") == recoveryStartupFillHold {
			c.fillHolder = recoveryStartupString(columns, "holder")
		}
	}
	return c
}

func recoveryStartupString(row map[string]json.RawMessage, column string) string {
	var value string
	_ = json.Unmarshal(row[column], &value)
	return value
}

func recoveryStartupInt(row map[string]json.RawMessage, column string) (int64, bool) {
	raw := row[column]
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	var value int64
	return value, json.Unmarshal(raw, &value) == nil
}

func recoveryStartupTime(row map[string]json.RawMessage, column string) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339Nano, recoveryStartupString(row, column))
	return at, err == nil
}

func recoveryStartupMovedWithin(d recoveryStartupDelta, column string, from, to time.Time) bool {
	is, ok := recoveryStartupTime(d.After, column)
	if !ok || is.Before(from) || is.After(to) {
		return false
	}
	if string(d.Before[column]) == "null" {
		return true
	}
	was, had := recoveryStartupTime(d.Before, column)
	return had && !is.Before(was)
}

func recoveryStartupOnly(columns []string, allowed ...string) bool {
	return !slices.ContainsFunc(columns, func(column string) bool { return !slices.Contains(allowed, column) })
}

type recoveryStartupAllowance struct {
	rule   string
	allows func(c *recoveryStartupContext, d recoveryStartupDelta) bool
}

var recoveryStartupSideAllowance = recoveryStartupAllowance{
	rule: "rows of its own registry instance added, and a row deleted only with its instance's registry row",
	allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
		instance := recoveryStartupString(d.row(), "instance")
		switch {
		case d.Before == nil:
			return c.instances[instance]
		case d.After == nil:
			return !c.registered[instance]
		}
		return false
	},
}

func recoveryStartupRetainedAllowance(table string) recoveryStartupAllowance {
	return recoveryStartupAllowance{
		rule: "in the forced-retention case alone, a row deleted that the prediction of its retention deletes",
		allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
			return d.Before != nil && d.After == nil && c.retained[table][d.Key]
		},
	}
}

var recoveryStartupAllowances = map[string]recoveryStartupAllowance{
	"schema_migrations": {
		rule: "rows added only for the expectation's migrations",
		allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
			return d.Before == nil && slices.Contains(c.expectation.Migrations, recoveryStartupString(d.After, "name"))
		},
	},
	"server_processes": {
		rule: "its own registry row added, one, and a row deleted only once its heartbeat is more than ten minutes old",
		allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
			switch {
			case d.Before == nil:
				return len(c.instances) == 1 && c.instances[recoveryStartupString(d.After, "instance")]
			case d.After == nil:
				heartbeat, ok := recoveryStartupTime(d.Before, "heartbeat_at")
				return ok && heartbeat.Before(c.after.Now.Add(-recoveryStartupPruneAge))
			}
			return false
		},
	},
	"server_process_keyword_spec_vectors":      recoveryStartupSideAllowance,
	"server_process_excerpts_owed_by_document": recoveryStartupSideAllowance,
	"server_process_mergeable_barriers":        recoveryStartupSideAllowance,
	"server_process_rank_lock_order":           recoveryStartupSideAllowance,
	"server_process_version_forms":             recoveryStartupSideAllowance,
	"duty_holds": {
		rule: "the keyword fill's hold " + recoveryStartupFillHold + " taken: its row added, or changed in holder, token and expires_at; " +
			"the outbox's publisher hold " + recoveryStartupOutboxHold + " taken: its row added",
		allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
			if d.After == nil {
				return false
			}
			switch recoveryStartupString(d.After, "name") {
			case recoveryStartupFillHold:
				return recoveryStartupOnly(d.Columns, "holder", "token", "expires_at")
			case recoveryStartupOutboxHold:
				return d.Before == nil
			}
			return false
		},
	},
	"duty_passes": {
		rule: "a pass of a lease the exercise does not hold: its row added, or its boundary moved forward",
		allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
			if d.After == nil {
				return false
			}
			if lease := recoveryStartupString(d.After, "lease"); slices.Contains(identifierIdleDuties, lease) && !slices.Contains(recoveryDrivenDuties, lease) {
				return false
			}
			if d.Before == nil {
				return true
			}
			was, hadTime := recoveryStartupTime(d.Before, "boundary")
			is, hasTime := recoveryStartupTime(d.After, "boundary")
			return recoveryStartupOnly(d.Columns, "boundary") && hadTime && hasTime && !is.Before(was)
		},
	},
	"text_tree_builds": {
		rule: "its own build's row added, a null-version row added for a build that served unrecorded, and last_started moved",
		allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
			switch {
			case d.After == nil:
				return false
			case d.Before == nil:
				return recoveryStartupString(d.After, "build_commit") == c.commit || string(d.After["version"]) == "null"
			}
			return recoveryStartupOnly(d.Columns, "last_started")
		},
	},
	"text_trees":        recoveryStartupRetainedAllowance("text_trees"),
	"text_tree_rebuild": recoveryStartupRetainedAllowance("text_tree_rebuild"),
	"dashboard_builds": {
		rule: "the row of its own build, the one its registry row names, added",
		allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
			return d.Before == nil && c.builds[recoveryStartupString(d.After, "build")]
		},
	},
	"dashboard_build_assets": {
		rule: "rows of its own build added",
		allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
			return d.Before == nil && c.builds[recoveryStartupString(d.After, "build")]
		},
	},
	"dashboard_assets": {
		rule: "assets of its own build added",
		allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
			return d.Before == nil && c.assets[recoveryStartupString(d.After, "path")]
		},
	},
	"server_build_announcements": {
		rule: "an announcement of its own commit added",
		allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
			return d.Before == nil && recoveryStartupString(d.After, "commit") == c.commit
		},
	},
	"release_pass_receipts": {
		rule: "a receipt of its own build added",
		allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
			return d.Before == nil && recoveryStartupString(d.After, "build") == c.commit
		},
	},
	"issue_facts_cursor": {
		rule: "updated_at, and the at of " + recoveryFactsAheadCursor + ", moved forward to a time between the snapshots",
		allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
			if d.Before == nil || d.After == nil {
				return false
			}
			stamps := []string{"updated_at"}
			if recoveryStartupString(d.After, "name") == recoveryFactsAheadCursor {
				stamps = append(stamps, "at")
			}
			if !recoveryStartupOnly(d.Columns, stamps...) {
				return false
			}
			for _, column := range d.Columns {
				if !recoveryStartupMovedWithin(d, column, c.before.Now, c.after.Now) {
					return false
				}
			}
			return true
		},
	},
	"search_text_versions_fill": {
		rule: "holder set to the keyword fill hold's holder, reach moved forward to no later than " + recoveryStartupReachMargin.String() +
			" before the after snapshot, and updated_at moved forward to a time between the snapshots",
		allows: func(c *recoveryStartupContext, d recoveryStartupDelta) bool {
			if d.Before == nil || d.After == nil || !recoveryStartupOnly(d.Columns, "holder", "reach", "updated_at") {
				return false
			}
			for _, column := range d.Columns {
				var ok bool
				switch column {
				case "holder":
					ok = c.fillHolder != "" && recoveryStartupString(d.After, "holder") == c.fillHolder
				case "reach":
					ok = recoveryStartupMovedWithin(d, column, time.Time{}, c.after.Now.Add(-recoveryStartupReachMargin))
				case "updated_at":
					ok = recoveryStartupMovedWithin(d, column, c.before.Now, c.after.Now)
				}
				if !ok {
					return false
				}
			}
			return true
		},
	},
}

func recoveryStartupChanges(c *recoveryStartupContext) []string {
	changes := []string{}
	for _, table := range sortedMapKeys(c.before.Tables, c.after.Tables) {
		old, had := c.before.Tables[table]
		next, has := c.after.Tables[table]
		switch {
		case !has:
			if !c.dropped[table] {
				changes = append(changes, fmt.Sprintf("table %s: present before the startup and absent after it", table))
			}
			continue
		case !had:
			if !slices.Contains(c.expectation.RecoveryOnly, table) && next.PartitionOf != "meaning_vectors" && !recoveryStartupOwnTreePartition(c, table) {
				changes = append(changes, fmt.Sprintf("table %s: absent before the startup and present after it", table))
			}
			continue
		}
		if bound := recoveryStartupTreeBoundChange(c, table); bound != "" {
			changes = append(changes, fmt.Sprintf("table %s: %s", table, bound))
		}
		changes = append(changes, recoveryStartupSchemaChanges(table, old, next)...)
		if row := recoveryStartupRowChanges(c, table, old, next); row != "" {
			changes = append(changes, fmt.Sprintf("table %s: %s", table, row))
		}
	}
	return changes
}

func recoveryStartupOwnTreePartition(c *recoveryStartupContext, table string) bool {
	p, held := recoveryTreePartitionNamed(c.after.TextTreePartitions, table)
	if !held || p.From == nil || p.DetachPending {
		return false
	}
	for _, row := range c.after.Tables["text_tree_builds"].Rows {
		columns := recoveryStartupDecode(row)
		if version, ok := recoveryStartupInt(columns, "version"); ok && recoveryStartupString(columns, "build_commit") == c.commit {
			return table == fmt.Sprintf("text_trees_v%d", version) && int64(*p.From) == version && int64(p.To) == version+1
		}
	}
	return false
}

func recoveryStartupTreeBoundChange(c *recoveryStartupContext, table string) string {
	was, had := recoveryTreePartitionNamed(c.before.TextTreePartitions, table)
	is, has := recoveryTreePartitionNamed(c.after.TextTreePartitions, table)
	if !had || !has || was.bound() == is.bound() {
		return ""
	}
	return fmt.Sprintf("a partition of text_trees for %s before the startup and for %s after it", was.bound(), is.bound())
}

func recoveryStartupSchemaChanges(table string, old, next recoveryStartupTable) []string {
	var changes []string
	for _, kind := range sortedMapKeys(old.Schema, next.Schema) {
		for _, name := range sortedMapKeys(old.Schema[kind], next.Schema[kind]) {
			was, held := old.Schema[kind][name]
			is, holds := next.Schema[kind][name]
			switch {
			case !held:
				changes = append(changes, fmt.Sprintf("table %s: %s %s added", table, kind, name))
			case !holds:
				changes = append(changes, fmt.Sprintf("table %s: %s %s removed", table, kind, name))
			case was != is:
				changes = append(changes, fmt.Sprintf("table %s: %s %s redefined", table, kind, name))
			}
		}
	}
	return changes
}

func recoveryStartupRowChanges(c *recoveryStartupContext, table string, old, next recoveryStartupTable) string {
	allowance, allowed := recoveryStartupAllowances[table]
	var first string
	refused := 0
	for _, d := range recoveryStartupDeltas(old, next) {
		if allowed && allowance.allows(c, d) {
			continue
		}
		if refused++; first != "" {
			continue
		}
		switch {
		case d.Before == nil:
			first = recoveryStartupRowName(next, d) + " added"
		case d.After == nil:
			first = recoveryStartupRowName(old, d) + " deleted"
		default:
			first = recoveryStartupRowName(old, d) + " changed in " + strings.Join(d.Columns, ", ")
		}
	}
	if first == "" {
		return ""
	}
	if allowed {
		first += ", beyond what the startup may do: " + allowance.rule
	}
	if refused > 1 {
		first += fmt.Sprintf(" (and %d more rows)", refused-1)
	}
	return first
}

func recoveryStartupRowName(table recoveryStartupTable, d recoveryStartupDelta) string {
	if len(table.PrimaryKey) == 0 {
		return "no-primary-key row " + d.Key
	}
	values := make([]string, len(table.PrimaryKey))
	for i, column := range table.PrimaryKey {
		values[i] = column + "=" + identifierSnapshotValue(d.row()[column])
	}
	return "row {" + strings.Join(values, ", ") + "}"
}

func recoveryStartupMigrations(snapshot recoveryStartupSnapshot) []recoveryMigration {
	var migrations []recoveryMigration
	for _, row := range snapshot.Tables["schema_migrations"].Rows {
		columns := recoveryStartupDecode(row)
		version, _ := recoveryStartupInt(columns, "version")
		migrations = append(migrations, recoveryMigration{Version: version, Name: recoveryStartupString(columns, "name")})
	}
	slices.SortFunc(migrations, func(a, b recoveryMigration) int {
		switch {
		case a.Version < b.Version:
			return -1
		case a.Version > b.Version:
			return 1
		}
		return 0
	})
	return migrations
}

func recoveryStartupMigrationsAdded(before, after []recoveryMigration, expected []string) ([]recoveryMigration, error) {
	had, recorded := map[int64]bool{}, map[int64]bool{}
	for _, migration := range before {
		had[migration.Version] = true
	}
	for _, migration := range after {
		recorded[migration.Version] = true
	}
	var problems []string
	for _, migration := range before {
		if !recorded[migration.Version] {
			problems = append(problems, fmt.Sprintf("version %d (%s) is recorded no longer", migration.Version, migration.Name))
		}
	}
	added := []recoveryMigration{}
	var names []string
	for _, migration := range after {
		if !had[migration.Version] {
			added, names = append(added, migration), append(names, migration.Name)
		}
	}
	for _, name := range names {
		if !slices.Contains(expected, name) {
			problems = append(problems, "applied "+name+", which the expectation does not name")
		}
	}
	for _, name := range expected {
		if !slices.Contains(names, name) {
			problems = append(problems, "did not apply "+name)
		}
	}
	if len(problems) > 0 {
		return added, errors.New(strings.Join(problems, "; "))
	}
	return added, nil
}

func recoveryJudgeStartup(t *testing.T, in recoveryInputs, report *recoveryEvidenceReport, before, after recoveryStartupSnapshot, retention *recoveryRetention) {
	t.Helper()
	expectation := in.Expectation
	judged := newRecoveryStartupContext(in.Commit, expectation, before, after)
	if retention != nil {
		judged.allowRetention(retention)
	}
	changes := recoveryStartupChanges(judged)
	problems := slices.Clone(changes)
	added, err := recoveryStartupMigrationsAdded(recoveryStartupMigrations(before), recoveryStartupMigrations(after), expectation.Migrations)
	if err != nil {
		problems = append(problems, "schema_migrations: "+err.Error())
	}
	compared, recoveryOnly, partitions, dropped := []string{}, []string{}, []string{}, []string{}
	for _, table := range sortedMapKeys(before.Tables, after.Tables) {
		_, had := before.Tables[table]
		next, has := after.Tables[table]
		switch {
		case had && has:
			compared = append(compared, table)
		case had:
			dropped = append(dropped, table)
		case slices.Contains(expectation.RecoveryOnly, table):
			recoveryOnly = append(recoveryOnly, table)
		case next.PartitionOf == "meaning_vectors" || recoveryStartupOwnTreePartition(judged, table):
			partitions = append(partitions, table)
		}
	}
	applied := make([]string, len(added))
	for i, migration := range added {
		applied[i] = migration.Name
	}
	encoded, err := json.MarshalIndent(map[string]any{
		"role": in.Role, "target_label": in.targetLabel(), "rehearsal_notice": in.Banner, "recovery_commit": in.Commit,
		"compared_tables": compared, "recovery_only_tables": recoveryOnly, "created_partitions": partitions, "dropped_tables": dropped,
		"expectation": expectation, "selection_record_sha256": in.SelectionSHA256, "before": before, "after": after,
		"changes": changes, "added_migrations": added, "problems": append([]string{}, problems...),
	}, "", "  ")
	if err != nil {
		t.Fatalf("encode the startup state: %v", err)
	}
	encoded = append(encoded, '\n')
	if err := os.WriteFile(filepath.Join(in.EvidenceDir, "recovery-startup-state.json"), encoded, 0o600); err != nil {
		t.Fatalf("retain the startup state: %v", err)
	}
	report.StartupStateSHA256 = recoverySHA256Bytes(encoded)
	report.StartupMigrations = applied
	report.RecoveryOnlyTables = recoveryOnly
	report.StartupUnchanged = len(problems) == 0
	if len(problems) > 0 {
		t.Fatalf("%s startup changed what the exercise reads or applied other migrations:\n  %s", in.targetLabel(), strings.Join(problems, "\n  "))
	}
	t.Logf("%s startup kept the %d tables of schema public it found, but what its allowances permit, applied %d migrations, made the tables %s and dropped the tables %s",
		in.targetLabel(), len(compared), len(applied), strings.Join(slices.Concat(recoveryOnly, partitions), ", "), strings.Join(dropped, ", "))
}

const recoveryWindowSpan = time.Minute

const recoveryPruneInterval = time.Minute

const (
	recoveryFillLease  = "text-tree-fill"
	recoveryFillPeriod = time.Hour
)

var recoveryFillPeriodKey = recoveryFillLease + "/" + strconv.FormatInt(recoveryFillPeriod.Nanoseconds(), 10)

type recoveryFillSource struct {
	kind, from, filter, after string
	pair                      bool
	owner, texts              string
}

var recoveryFillNodeTexts = map[string][]string{
	graphstore.KindRisk:        {graphstore.AttributeHeading, graphstore.AttributeEarlyWarning, graphstore.AttributePrevention},
	graphstore.KindConstraint:  {graphstore.AttributeStandard, graphstore.AttributeReference, graphstore.AttributeMeasurement, graphstore.AttributeValue, graphstore.AttributeTakenWhere},
	graphstore.KindLens:        {graphstore.AttributeVerdict},
	graphstore.KindInteraction: {graphstore.AttributeWords},
	graphstore.KindLensKind:    {graphstore.AttributeWords},
}

var recoveryFillSources = func() []recoveryFillSource {
	text := func(kind, table, column string) recoveryFillSource {
		return recoveryFillSource{kind: kind, from: table + ` stored`,
			filter: `stored.` + column + ` <> '' and stored.created_at < $1`, after: `stored.id > $2::uuid`,
			owner: `stored.id::text`, texts: `array[stored.` + column + `]`}
	}
	node := func(kind string) recoveryFillSource {
		quoted := make([]string, len(recoveryFillNodeTexts[kind]))
		for i, attribute := range recoveryFillNodeTexts[kind] {
			quoted[i] = "'" + attribute + "'"
		}
		texts := `array(select held.value from jsonb_each_text(stored.attributes) held where held.key = any(array[` +
			strings.Join(quoted, ",") + `]::text[]) and held.value <> '')`
		return recoveryFillSource{kind: kind, from: `graph_nodes stored`,
			filter: `stored.kind = '` + kind + `' and stored.made_at < $1 and cardinality(` + texts + `) > 0`, after: `stored.id > $2::text`,
			owner: `stored.id`, texts: texts}
	}
	finding := `stored.kind = '` + refs.BlockNodeKind + `' and stored.id in (
		select placed.from_id from graph_nodes lens
		join graph_tuples placed on placed.to_kind = '` + graphstore.KindLens + `' and placed.to_id = lens.id
		 and placed.kind = '` + graphstore.TuplePartOf + `' and placed.from_kind = '` + refs.BlockNodeKind + `'
		 and placed.to_kind <> '` + graphstore.KindValue + `'
		where lens.kind = '` + graphstore.KindLens + `'
	) and ` + graphstore.FindingIDSQL("stored.id") + ` and ` + refs.FindingTextSQL("stored") + ` <> '' and stored.made_at < $1`
	version := text("version", "artifact_versions", "markdown")
	version.owner = `stored.artifact_id::text || '/versions/' || stored.number`
	return []recoveryFillSource{
		text("comment", "comments", "body"),
		text("message", "messages", "body"),
		text("broadcast", "broadcasts", "body"),
		{kind: "ask", from: `asks stored`, filter: `stored.created_at < $1`, after: `stored.id > $2::uuid`, owner: `stored.id::text`},
		version,
		text("review", "artifact_reviews", "reason"),
		text("result", "check_results", "observed"),
		{kind: "component", from: `components stored join architecture_snapshots snapshot on snapshot.id = stored.snapshot_id`,
			filter: `stored.prose <> '' and snapshot.imported_at < $1`, after: `(stored.project_key, stored.id) > ($2, $3)`, pair: true,
			owner: `stored.project_key || '/' || stored.id`, texts: `array[stored.prose]`},
		node(graphstore.KindRisk),
		node(graphstore.KindConstraint),
		node(graphstore.KindLens),
		node(graphstore.KindInteraction),
		node(graphstore.KindLensKind),
		{kind: graphstore.KindLensBlock, from: `graph_nodes stored`, filter: finding, after: `stored.id > $2::text`,
			owner: `stored.id`, texts: `array[` + refs.FindingTextSQL("stored") + `]`},
	}
}()

func recoveryFillOwedRows(version int) string {
	at := make([]string, len(recoveryFillSources))
	counts := make([]string, len(recoveryFillSources))
	for i, source := range recoveryFillSources {
		at[i] = fmt.Sprintf(`WHEN '%s' THEN %d`, source.kind, i)
		args := strings.NewReplacer("$1", "pass.bound", "$2", "pass.id")
		if source.pair {
			args = strings.NewReplacer("$1", "pass.bound", "$2", "pass.owner", "$3", "pass.id")
		}
		count := `SELECT count(*) FROM ` + source.from + ` WHERE ` + args.Replace(source.filter)
		counts[i] = fmt.Sprintf(`CASE WHEN pass.at > %[1]d THEN 0 WHEN pass.at = %[1]d AND pass.id <> '' THEN (%[2]s AND %[3]s) ELSE (%[2]s) END`,
			i, count, args.Replace(source.after))
	}
	return fmt.Sprintf(`WITH pass AS (
		SELECT coalesce(r.through, now()) AS bound, coalesce(r.done, false) AS done,
		       CASE coalesce(r.kind, '') WHEN '' THEN 0 %s END AS at,
		       coalesce(r.after_owner, '') AS owner, coalesce(r.after_id, '') AS id
		  FROM (SELECT 1) one LEFT JOIN text_tree_rebuild r ON r.version = %d)
		SELECT CASE WHEN pass.done THEN 0 ELSE %s END FROM pass`, strings.Join(at, " "), version, strings.Join(counts, " + "))
}

var recoveryFillOwedWork = []string{
	fmt.Sprintf("display tree fill of version %d unfinished", pmdoc.DisplayTreeVersion),
	fmt.Sprintf("rows of texts without a tree at display tree version %d", pmdoc.DisplayTreeVersion),
}

const recoveryPruneOwedWork = "server_processes rows the prune comes due for"

var recoveryOwedWork = []struct{ work, count string }{
	{"events past the suggestion outcome cursor", `SELECT count(*) FROM events WHERE id > coalesce((SELECT event_id FROM suggestion_outcome_cursor), 0)`},
	{"write_suggestions not swept", `SELECT count(*) FROM write_suggestions WHERE NOT swept`},
	{"document_edit_notices due", `SELECT count(*) FROM document_edit_notices WHERE due_at IS NOT NULL`},
	{recoveryPruneOwedWork, fmt.Sprintf(`SELECT count(*) FROM server_processes WHERE heartbeat_at < now() - make_interval(secs => %d)`,
		int((recoveryStartupPruneAge-recoveryWindowSpan)/time.Second))},
	{"meaning_vectors_owner_repairs", `SELECT count(*) FROM meaning_vectors_owner_repairs`},
	{"comment_deliveries pending", `SELECT count(*) FROM comment_deliveries WHERE state = 'pending'`},
	{"message_deliveries pending", `SELECT count(*) FROM message_deliveries WHERE state = 'pending'`},
	{"events past the Legion facts cursor", `SELECT count(*) FROM events WHERE id > coalesce((SELECT position FROM issue_facts_cursor WHERE name = 'events'), 0)`},
	{"legion_observations past the Legion facts cursor", `SELECT count(*) FROM legion_observations WHERE id > coalesce((SELECT position FROM issue_facts_cursor WHERE name = 'legion_observations'), 0)`},
	{"delivery_changes past the Legion facts cursor", `SELECT count(*) FROM delivery_changes WHERE seq > coalesce((SELECT position FROM issue_facts_cursor WHERE name = 'delivery_changes'), 0)`},
	{"doc_compaction_owed", `SELECT count(*) FROM doc_compaction_owed`},
	{"reference_excerpt_owed", `SELECT count(*) FROM reference_excerpt_owed`},
	{"reference_excerpt_backoff", `SELECT count(*) FROM reference_excerpt_backoff`},
	{"refs_forms_owed", `SELECT count(*) FROM refs_forms_owed`},
	{"refs_decisions_forms_owed", `SELECT count(*) FROM refs_decisions_forms_owed`},
	{"refs_decisions_forms_seed_owed", `SELECT count(*) FROM refs_decisions_forms_seed_owed`},
	{"refs_result_forms_owed", `SELECT count(*) FROM refs_result_forms_owed`},
	{"refs_store_forms_owed", `SELECT count(*) FROM refs_store_forms_owed`},
	{"delivery_changes_pending", `SELECT count(*) FROM delivery_changes_pending`},
	{"check_states_owed due", `SELECT count(*) FROM check_states_owed WHERE due_at <= now()`},
	{recoveryFillOwedWork[0], fmt.Sprintf(`SELECT count(*) FROM (SELECT 1) one WHERE NOT EXISTS (SELECT FROM text_tree_rebuild WHERE version = %d AND done)`,
		pmdoc.DisplayTreeVersion)},
	{recoveryFillOwedWork[1], recoveryFillOwedRows(pmdoc.DisplayTreeVersion)},
	{"backlink_marks", `SELECT count(*) FROM backlink_marks`},
	{"backlink_pending", `SELECT count(*) FROM backlink_pending`},
	{"asks with no backlink_counts row", `SELECT count(*) FROM asks a WHERE NOT EXISTS (SELECT FROM backlink_counts c WHERE c.target_kind = 'ask' AND c.target_id = a.id::text)`},
}

func recoveryOwedWorkFor(fillPass string) []struct{ work, count string } {
	if fillPass != idRefRecoveryFillControl {
		return recoveryOwedWork
	}
	return slices.DeleteFunc(slices.Clone(recoveryOwedWork), func(entry struct{ work, count string }) bool {
		return slices.Contains(recoveryFillOwedWork, entry.work)
	})
}

const recoveryDrainBound = 30*time.Second + identifierSuggestionSettle + identifierSuggestionPassGrace

var recoveryDrivenDuties = []string{"refs-forms-result"}

func recoveryAwaitNothingOwed(t *testing.T, pool *pgxpool.Pool, work []struct{ work, count string }, label string) {
	t.Helper()
	if _, _, err := identifierDrain(recoveryDrainBound, identifierRealDrainClock(t), func() (identifierOwed, error) {
		return identifierReadOwed(context.Background(), pool, work)
	}); err != nil {
		t.Fatalf("before %s: %v", label, err)
	}
}

func recoveryOpenWindow(t *testing.T, stack *identifierRoleStack, work []struct{ work, count string }, label string) recoveryEffects {
	t.Helper()
	recoveryAwaitNothingOwed(t, stack.Pool, work, label)
	return recoveryCaptureEffects(t, stack, label)
}

func recoveryProcessLines(proc *dispatchProcess) func(string) (string, error) {
	return func(text string) (string, error) { return proc.Output.Lines(text), nil }
}

func recoveryLogFileLines(path string) func(string) (string, error) {
	return func(text string) (string, error) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read the recovery target's log: %w", err)
		}
		var lines strings.Builder
		for line := range strings.Lines(string(raw)) {
			if strings.Contains(line, text) {
				lines.WriteString(line)
			}
		}
		return lines.String(), nil
	}
}

type recoveryRegistryRow struct {
	Instance, Commit string
	Age              time.Duration
}

func recoveryLiveRegistryRows(rows []recoveryRegistryRow) []string {
	var live []string
	for _, row := range rows {
		if row.Age < recoveryStartupLiveWindow {
			live = append(live, fmt.Sprintf("instance %s of commit %s, which beat %s ago", row.Instance, row.Commit, row.Age.Round(time.Millisecond)))
		}
	}
	return live
}

func recoveryAwaitNoLiveRegistryRow(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	r4PreparedPoll(t, "no live registry row before the recovery target starts", recoveryStartupLiveWindow+5*time.Second, func() (string, bool) {
		rows, err := pool.Query(context.Background(), `
			SELECT instance::text, coalesce(commit, ''), extract(epoch FROM now() - heartbeat_at)::float8
			FROM server_processes ORDER BY started_at, instance`)
		if err != nil {
			t.Fatalf("read the registry: %v", err)
		}
		var registry []recoveryRegistryRow
		var row recoveryRegistryRow
		var seconds float64
		if _, err := pgx.ForEachRow(rows, []any{&row.Instance, &row.Commit, &seconds}, func() error {
			row.Age = time.Duration(seconds * float64(time.Second))
			registry = append(registry, row)
			return nil
		}); err != nil {
			t.Fatalf("read the registry: %v", err)
		}
		live := recoveryLiveRegistryRows(registry)
		return strings.Join(live, "; "), len(live) == 0
	})
}

type recoveryFillPassLine struct {
	Log    string    `json:"log"`
	Line   string    `json:"line"`
	At     time.Time `json:"at"`
	Period time.Time `json:"period"`
}

var recoveryFillPassRan = regexp.MustCompile(`^time=(\S+) level=INFO msg="dispatch duty: leased pass ran" lease=` +
	regexp.QuoteMeta(recoveryFillLease) + ` due=\S+ period=(\S+)$`)

func recoveryParseFillPassLines(log, text string) ([]recoveryFillPassLine, error) {
	var lines []recoveryFillPassLine
	for line := range strings.SplitSeq(text, "\n") {
		match := recoveryFillPassRan.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, match[1])
		if err != nil {
			return nil, fmt.Errorf("%s: the time of a pass of %s: %w", log, recoveryFillLease, err)
		}
		period, err := time.Parse(time.RFC3339Nano, match[2])
		if err != nil {
			return nil, fmt.Errorf("%s: the period of a pass of %s: %w", log, recoveryFillLease, err)
		}
		lines = append(lines, recoveryFillPassLine{Log: log, Line: line, At: at, Period: period})
	}
	return lines, nil
}

func recoveryFillPassLines(in recoveryInputs) ([]recoveryFillPassLine, error) {
	var logs []string
	for _, binary := range []string{in.WarningBin, in.HeadBin} {
		found, err := filepath.Glob(filepath.Join(in.EvidenceDir, filepath.Base(binary)+"-*.log"))
		if err != nil {
			return nil, err
		}
		logs = append(logs, found...)
	}
	slices.Sort(logs)
	var lines []recoveryFillPassLine
	for _, path := range slices.Compact(logs) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		found, err := recoveryParseFillPassLines(filepath.Base(path), string(raw))
		if err != nil {
			return nil, err
		}
		lines = append(lines, found...)
	}
	slices.SortStableFunc(lines, func(a, b recoveryFillPassLine) int { return a.At.Compare(b.At) })
	return lines, nil
}

func recoveryFillPassSince(lines []recoveryFillPassLine, since time.Time) (time.Time, []recoveryFillPassLine, error) {
	var after []recoveryFillPassLine
	for _, line := range lines {
		if line.At.After(since) {
			after = append(after, line)
		}
	}
	if len(after) == 0 {
		return time.Time{}, nil, fmt.Errorf("no W or H process logged a pass of %s after %s", recoveryFillLease, since.UTC().Format(time.RFC3339Nano))
	}
	return after[len(after)-1].Period, after, nil
}

type recoveryFillPassRow struct {
	Lease    string    `json:"lease"`
	Boundary time.Time `json:"boundary"`
	PeriodNS int64     `json:"period_ns"`
}

func recoveryFillRowsRefusal(rows []recoveryFillPassRow, boundary time.Time) error {
	var problems []string
	held := map[string]bool{}
	for _, row := range rows {
		held[row.Lease] = true
		switch {
		case row.Lease != recoveryFillLease && row.Lease != recoveryFillPeriodKey:
			problems = append(problems, fmt.Sprintf("row %s records another period than the fill's", row.Lease))
		case row.PeriodNS != recoveryFillPeriod.Nanoseconds():
			problems = append(problems, fmt.Sprintf("row %s holds period_ns %d, not %d", row.Lease, row.PeriodNS, recoveryFillPeriod.Nanoseconds()))
		case !row.Boundary.Equal(boundary):
			problems = append(problems, fmt.Sprintf("row %s holds boundary %s, not %s, the period of the pass that ran", row.Lease,
				row.Boundary.UTC().Format(time.RFC3339Nano), boundary.UTC().Format(time.RFC3339Nano)))
		}
	}
	for _, key := range []string{recoveryFillLease, recoveryFillPeriodKey} {
		if !held[key] {
			problems = append(problems, "row "+key+" is missing")
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

type recoveryFillStep struct {
	Label       string                 `json:"label"`
	Action      string                 `json:"action"`
	DatabaseNow time.Time              `json:"database_now"`
	Boundary    *time.Time             `json:"boundary,omitempty"`
	PassLines   []recoveryFillPassLine `json:"pass_lines,omitempty"`
	Rows        []recoveryFillPassRow  `json:"rows,omitempty"`
}

type recoveryFillRecord struct {
	FillPass           string             `json:"fill_pass"`
	Lease              string             `json:"lease"`
	PeriodNS           int64              `json:"period_ns"`
	DisplayTreeVersion int                `json:"display_tree_version"`
	WarningCommit      string             `json:"warning_commit"`
	HeadCommit         string             `json:"head_commit"`
	RecoveryCommit     string             `json:"recovery_commit"`
	SelectionSHA256    string             `json:"selection_record_sha256"`
	Steps              []recoveryFillStep `json:"steps"`
}

func newRecoveryFillRecord(in recoveryInputs) *recoveryFillRecord {
	return &recoveryFillRecord{FillPass: in.FillPass, Lease: recoveryFillLease, PeriodNS: recoveryFillPeriod.Nanoseconds(),
		DisplayTreeVersion: pmdoc.DisplayTreeVersion, WarningCommit: in.WarningSHA, HeadCommit: in.HeadSHA,
		RecoveryCommit: in.Commit, SelectionSHA256: in.SelectionSHA256, Steps: []recoveryFillStep{}}
}

func (r *recoveryFillRecord) add(t testing.TB, dir string, report *recoveryEvidenceReport, step recoveryFillStep) {
	t.Helper()
	r.Steps = append(r.Steps, step)
	encoded, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		t.Fatalf("encode the fill pass record: %v", err)
	}
	encoded = append(encoded, '\n')
	if err := os.WriteFile(filepath.Join(dir, "recovery-fill-pass.json"), encoded, 0o600); err != nil {
		t.Fatalf("retain the fill pass record: %v", err)
	}
	report.FillPassSHA256 = recoverySHA256Bytes(encoded)
}

func recoveryDeleteFillPeriod(ctx context.Context, pool *pgxpool.Pool, boundary time.Time) ([]recoveryFillPassRow, time.Time, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT lease, boundary, period_ns FROM duty_passes
		WHERE lease = $1 OR starts_with(lease, $1 || '/') ORDER BY lease FOR UPDATE`, recoveryFillLease)
	if err != nil {
		return nil, time.Time{}, err
	}
	held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[recoveryFillPassRow])
	if err != nil {
		return nil, time.Time{}, err
	}
	if err := recoveryFillRowsRefusal(held, boundary); err != nil {
		return nil, time.Time{}, err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM duty_passes WHERE lease = ANY($1) AND boundary = $2 AND period_ns = $3`,
		[]string{recoveryFillLease, recoveryFillPeriodKey}, boundary, recoveryFillPeriod.Nanoseconds())
	if err != nil {
		return nil, time.Time{}, err
	}
	if tag.RowsAffected() != int64(len(held)) {
		return nil, time.Time{}, fmt.Errorf("deleted %d rows of the %d read", tag.RowsAffected(), len(held))
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return nil, time.Time{}, err
	}
	return held, now, tx.Commit(ctx)
}

func recoveryRemoveFillPeriod(t testing.TB, pool *pgxpool.Pool, in recoveryInputs, record *recoveryFillRecord, report *recoveryEvidenceReport, since time.Time, label string) time.Time {
	t.Helper()
	lines, err := recoveryFillPassLines(in)
	if err != nil {
		t.Fatalf("%s: read the passes of %s: %v", label, recoveryFillLease, err)
	}
	boundary, passes, err := recoveryFillPassSince(lines, since)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	removed, now, err := recoveryDeleteFillPeriod(context.Background(), pool, boundary)
	if err != nil {
		t.Fatalf("%s: the rows of duty_passes of %s are not those its pass of %s recorded: %v", label, recoveryFillLease,
			boundary.UTC().Format(time.RFC3339Nano), err)
	}
	at := time.Now()
	record.add(t, in.EvidenceDir, report, recoveryFillStep{Label: label, Action: "removed", DatabaseNow: now, Boundary: &boundary, PassLines: passes, Rows: removed})
	t.Logf("%s: removed the rows %s and %s of duty_passes, which record the period %s that the pass %s logged in %s served",
		label, recoveryFillLease, recoveryFillPeriodKey, boundary.UTC().Format(time.RFC3339Nano), passes[len(passes)-1].At.UTC().Format(time.RFC3339Nano), passes[len(passes)-1].Log)
	return at
}

func recoveryHoldFill(t testing.TB, dbURL string, in recoveryInputs, record *recoveryFillRecord, report *recoveryEvidenceReport, label string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("%s: open the holder of %s: %v", label, recoveryFillLease, err)
	}
	release := func() { _ = conn.Close(context.Background()) }
	t.Cleanup(release)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1, hashtext($2))`, int32(0x4C4F4F50), recoveryFillLease); err != nil {
		t.Fatalf("%s: hold %s: %v", label, recoveryFillLease, err)
	}
	var now time.Time
	if err := conn.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		t.Fatalf("%s: read the database's clock: %v", label, err)
	}
	record.add(t, in.EvidenceDir, report, recoveryFillStep{Label: label, Action: "held", DatabaseNow: now})
	t.Logf("%s: holding %s on backend %d", label, recoveryFillLease, conn.PgConn().PID())
	return release
}

func recoveryFillControlFinding(before, after recoveryStartupSnapshot, version int) string {
	at := strconv.Itoa(version)
	addedAt := func(table string) (int, string) {
		count, first := 0, ""
		for _, d := range recoveryStartupDeltas(before.Tables[table], after.Tables[table]) {
			if d.Before == nil && string(d.After["version"]) == at {
				if count++; first == "" {
					first = table + " " + recoveryStartupRowName(after.Tables[table], d)
				}
			}
		}
		return count, first
	}
	trees, firstTree := addedAt("text_trees")
	if trees == 0 {
		return ""
	}
	finding := fmt.Sprintf("added %d display trees at version %d, the first %s", trees, version, firstTree)
	if cursors, cursor := addedAt("text_tree_rebuild"); cursors > 0 {
		finding += ", and the cursor of its fill, " + cursor
	}
	return finding
}

var recoveryLegacyWindow = store.OwnerLockLegacyWindow

const recoveryLegacyRows = `SELECT count(*) FROM server_processes p
	WHERE p.heartbeat_at > now() - make_interval(secs => $1)
	  AND NOT EXISTS (SELECT FROM text_tree_builds b WHERE b.build_commit = p.commit AND b.version IS NOT NULL)`

const recoveryRetainBoundQuery = `
	with fallback as (
	  select coalesce(
	    (select max(version) from text_trees where version < (select max(version) from text_trees)),
	    (select max(version) from text_trees),
	    $1::integer) as version)
	select least($1::integer,
	  coalesce(
	    (select version from text_tree_builds where build_commit <> $2 order by last_started desc, build_commit desc limit 1),
	    fallback.version),
	  case when exists (
	    select from server_processes p
	     where p.heartbeat_at > now() - make_interval(secs => $3)
	       and not exists (select from text_tree_builds b where b.build_commit = p.commit and b.version is not null))
	  then fallback.version end,
	  case when (
	    select b.version is null from server_build_announcements a
	    left join text_tree_builds b on b.build_commit = a.commit
	    where a.commit <> $2
	    order by a.seq desc limit 1)
	  then fallback.version end)
	  from fallback`

func recoveryAgeLegacyWindow(t *testing.T, pool *pgxpool.Pool, in recoveryInputs, record *recoveryFillRecord, report *recoveryEvidenceReport, label string) {
	t.Helper()
	ctx := context.Background()
	began := time.Now()
	r4PreparedPoll(t, label+": no registry row that beat within the legacy window", recoveryLegacyWindow+time.Minute, func() (string, bool) {
		var held, beat int64
		if err := pool.QueryRow(ctx, recoveryLegacyRows, recoveryLegacyWindow.Seconds()).Scan(&held); err != nil {
			t.Fatalf("%s: read the registry: %v", label, err)
		}
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM server_processes WHERE heartbeat_at > now() - make_interval(secs => $1)`,
			recoveryLegacyWindow.Seconds()).Scan(&beat); err != nil {
			t.Fatalf("%s: read the registry: %v", label, err)
		}
		return fmt.Sprintf("%d rows beat within %s, %d of them of a build with no recorded display tree version", beat, recoveryLegacyWindow, held), beat == 0
	})
	work := slices.DeleteFunc(slices.Clone(recoveryOwedWork), func(entry struct{ work, count string }) bool { return entry.work == recoveryPruneOwedWork })
	owed, err := identifierReadOwed(ctx, pool, work)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	if names := owed.names(); len(names) > 0 {
		t.Fatalf("%s: work came due while the legacy window aged, which R's startup would take up: %s", label, strings.Join(names, "; "))
	}
	var now time.Time
	if err := pool.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		t.Fatalf("%s: read the database's clock: %v", label, err)
	}
	record.add(t, in.EvidenceDir, report, recoveryFillStep{Label: label, Action: "aged", DatabaseNow: now})
	t.Logf("%s: waited %s for no registry row to have beaten within the legacy window", label, time.Since(began).Round(time.Second))
}

var recoveryRetentionTables = []string{"text_trees", "text_tree_rebuild"}

type recoveryTreePartition struct {
	Name          string   `json:"name"`
	From          *int     `json:"from"`
	To            int      `json:"to"`
	DetachPending bool     `json:"detach_pending"`
	Rows          []string `json:"rows"`
}

func (p recoveryTreePartition) bound() string {
	from := "MINVALUE"
	if p.From != nil {
		from = strconv.Itoa(*p.From)
	}
	bound := fmt.Sprintf("[%s, %d)", from, p.To)
	if p.DetachPending {
		bound += ", its detach pending"
	}
	return bound
}

func (p recoveryTreePartition) describe() string {
	return p.Name + " " + p.bound()
}

func recoveryTreePartitionNamed(partitions []recoveryTreePartition, name string) (recoveryTreePartition, bool) {
	i := slices.IndexFunc(partitions, func(p recoveryTreePartition) bool { return p.Name == name })
	if i < 0 {
		return recoveryTreePartition{}, false
	}
	return partitions[i], true
}

func recoveryDescribePartitions(partitions []recoveryTreePartition, names []string) string {
	described := []string{}
	for _, p := range partitions {
		if names == nil || slices.Contains(names, p.Name) {
			described = append(described, fmt.Sprintf("%s with %d rows", p.describe(), len(p.Rows)))
		}
	}
	return "[" + strings.Join(described, "; ") + "]"
}

func recoveryReadTreePartitions(ctx context.Context, q store.Queryer, trees recoveryStartupTable) ([]recoveryTreePartition, error) {
	read, err := store.TextTreePartitions(ctx, q)
	if err != nil {
		return nil, err
	}
	partitions := make([]recoveryTreePartition, len(read))
	at := map[string]int{}
	for i, p := range read {
		partitions[i] = recoveryTreePartition{Name: p.Name, To: p.To, DetachPending: p.DetachPending, Rows: []string{}}
		if p.From != math.MinInt {
			from := p.From
			partitions[i].From = &from
		}
		at[p.Name] = i
	}
	for _, row := range trees.Rows {
		name := recoveryStartupString(recoveryStartupDecode(row), "tableoid")
		i, held := at[name]
		if !held {
			return nil, fmt.Errorf("text_trees row %s lies in %q, which is no partition of text_trees", row.Key, name)
		}
		partitions[i].Rows = append(partitions[i].Rows, row.Key)
	}
	return partitions, nil
}

func recoveryReadRetentionSnapshot(ctx context.Context, pool *pgxpool.Pool) (recoveryStartupSnapshot, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return recoveryStartupSnapshot{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	snap := recoveryStartupSnapshot{Tables: map[string]recoveryStartupTable{}}
	for _, table := range recoveryRetentionTables {
		var kind string
		if err := tx.QueryRow(ctx, `SELECT relkind::text FROM pg_class WHERE oid = (quote_ident('public') || '.' || quote_ident($1::text))::regclass`,
			table).Scan(&kind); err != nil {
			return recoveryStartupSnapshot{}, fmt.Errorf("table %s: read its kind: %w", table, err)
		}
		read, err := recoveryReadStartupTable(ctx, tx, table, kind, "")
		if err != nil {
			return recoveryStartupSnapshot{}, fmt.Errorf("table %s: %w", table, err)
		}
		read.Kind = kind
		snap.Tables[table] = read
	}
	if snap.TextTreePartitions, err = recoveryReadTreePartitions(ctx, tx, snap.Tables["text_trees"]); err != nil {
		return recoveryStartupSnapshot{}, err
	}
	return snap, nil
}

func recoveryRetentionSelection(before recoveryStartupSnapshot, bound int64) ([]string, map[string][]string) {
	partitions, rows := []string{}, map[string][]string{"text_trees": {}, "text_tree_rebuild": {}}
	for _, p := range before.TextTreePartitions {
		if int64(p.To) <= bound {
			partitions = append(partitions, p.Name)
		}
	}
	for _, row := range before.Tables["text_trees"].Rows {
		if slices.Contains(partitions, recoveryStartupString(recoveryStartupDecode(row), "tableoid")) {
			rows["text_trees"] = append(rows["text_trees"], row.Key)
		}
	}
	for _, row := range before.Tables["text_tree_rebuild"].Rows {
		if version, _ := recoveryStartupInt(recoveryStartupDecode(row), "version"); version < bound {
			rows["text_tree_rebuild"] = append(rows["text_tree_rebuild"], row.Key)
		}
	}
	return partitions, rows
}

func recoveryDroppedPartitions(before, after recoveryStartupSnapshot) []string {
	dropped := []string{}
	for _, p := range before.TextTreePartitions {
		if _, held := recoveryTreePartitionNamed(after.TextTreePartitions, p.Name); !held {
			dropped = append(dropped, p.Name)
		}
	}
	return dropped
}

func recoveryDeletedRows(before, after map[string]recoveryStartupTable) map[string][]string {
	deleted := map[string][]string{}
	for _, table := range recoveryRetentionTables {
		deleted[table] = []string{}
		for _, d := range recoveryStartupDeltas(before[table], after[table]) {
			if d.After == nil {
				deleted[table] = append(deleted[table], d.Key)
			}
		}
	}
	return deleted
}

func recoveryRowsByVersion(tables map[string]recoveryStartupTable, keys map[string][]string) map[string]map[int64]int {
	counted := map[string]map[int64]int{}
	for _, table := range recoveryRetentionTables {
		versions := map[string]int64{}
		for _, row := range tables[table].Rows {
			versions[row.Key], _ = recoveryStartupInt(recoveryStartupDecode(row), "version")
		}
		counted[table] = map[int64]int{}
		for _, key := range keys[table] {
			counted[table][versions[key]]++
		}
	}
	return counted
}

type recoveryRetentionOwner struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Read  string `json:"read,omitempty"`
	texts []string
}

var recoveryRetentionReadOf = map[string]func(owner string) string{
	"comment":                 func(id string) string { return "/api/v2/comments/" + id },
	"ask":                     func(id string) string { return "/api/v2/asks/" + id },
	"version":                 func(version string) string { return "/api/v1/artifacts/" + version },
	graphstore.KindConstraint: func(string) string { return "/api/v2/lens-kinds" },
	graphstore.KindLensKind:   func(string) string { return "/api/v2/lens-kinds" },
}

func recoveryRetentionOwners(ctx context.Context, pool *pgxpool.Pool, sums map[string]bool) ([]recoveryRetentionOwner, []string, error) {
	var owners []recoveryRetentionOwner
	held := map[string]bool{}
	hold := func(kind, owner string, texts []string) {
		var affected []string
		for _, text := range texts {
			sum := sha256.Sum256([]byte(text))
			if key := hex.EncodeToString(sum[:]); sums[key] {
				affected, held[key] = append(affected, text), true
			}
		}
		if len(affected) == 0 {
			return
		}
		owned := recoveryRetentionOwner{Kind: kind, ID: owner, texts: affected}
		if read, ok := recoveryRetentionReadOf[kind]; ok {
			owned.Read = read(owner)
		}
		owners = append(owners, owned)
	}
	for _, source := range recoveryFillSources {
		filter := strings.ReplaceAll(source.filter, "$1", "'infinity'::timestamptz")
		if source.kind == "ask" {
			rows, err := pool.Query(ctx, `SELECT `+source.owner+`, stored.question, stored.options, stored.answer, stored.resolution FROM `+source.from+` WHERE `+filter)
			if err != nil {
				return nil, nil, fmt.Errorf("read the asks: %w", err)
			}
			var id, question string
			var options, answer, resolution []byte
			if _, err := pgx.ForEachRow(rows, []any{&id, &question, &options, &answer, &resolution}, func() error {
				content := texttrees.AskContent{Question: question}
				if err := json.Unmarshal(options, &content.Options); err != nil {
					return fmt.Errorf("ask %s's options: %w", id, err)
				}
				if len(answer) > 0 && string(answer) != "null" {
					content.Answer = &model.AskAnswer{}
					if err := json.Unmarshal(answer, content.Answer); err != nil {
						return fmt.Errorf("ask %s's answer: %w", id, err)
					}
				}
				if len(resolution) > 0 && string(resolution) != "null" {
					content.Resolution = &model.AskResolution{}
					if err := json.Unmarshal(resolution, content.Resolution); err != nil {
						return fmt.Errorf("ask %s's resolution: %w", id, err)
					}
				}
				hold(source.kind, id, texttrees.AppendAskTexts(nil, content))
				return nil
			}); err != nil {
				return nil, nil, fmt.Errorf("read the asks: %w", err)
			}
			continue
		}
		rows, err := pool.Query(ctx, `SELECT `+source.owner+`, `+source.texts+` FROM `+source.from+` WHERE `+filter)
		if err != nil {
			return nil, nil, fmt.Errorf("read the rows of %s: %w", source.kind, err)
		}
		var owner string
		var texts []string
		if _, err := pgx.ForEachRow(rows, []any{&owner, &texts}, func() error {
			hold(source.kind, owner, texts)
			return nil
		}); err != nil {
			return nil, nil, fmt.Errorf("read the rows of %s: %w", source.kind, err)
		}
	}
	unheld := []string{}
	for _, sum := range slices.Sorted(maps.Keys(sums)) {
		if !held[sum] {
			unheld = append(unheld, sum)
		}
	}
	return owners, unheld, nil
}

type recoveryUnheldTree struct {
	Sum    string   `json:"sum"`
	HeldBy []string `json:"held_by"`
}

func recoveryUnheldTrees(before recoveryStartupSnapshot, sums []string) []recoveryUnheldTree {
	places := map[string]map[string]bool{}
	for _, sum := range sums {
		places[sum] = map[string]bool{}
	}
	var walk func(value any, at string)
	walk = func(value any, at string) {
		switch value := value.(type) {
		case string:
			sum := sha256.Sum256([]byte(value))
			if held, wanted := places[hex.EncodeToString(sum[:])]; wanted {
				held[at] = true
			}
			var nested any
			if json.Unmarshal([]byte(value), &nested) == nil {
				switch nested.(type) {
				case map[string]any, []any:
					walk(nested, at)
				}
			}
		case map[string]any:
			for key, inner := range value {
				walk(inner, at+"."+key)
			}
		case []any:
			for _, inner := range value {
				walk(inner, at)
			}
		}
	}
	for table, read := range before.Tables {
		for _, row := range read.Rows {
			for column, raw := range recoveryStartupDecode(row) {
				var value any
				if json.Unmarshal(raw, &value) == nil {
					walk(value, table+"."+column)
				}
			}
		}
	}
	trees := []recoveryUnheldTree{}
	for _, sum := range sums {
		trees = append(trees, recoveryUnheldTree{Sum: sum, HeldBy: slices.Sorted(maps.Keys(places[sum]))})
	}
	return trees
}

var recoveryFillTables = func() map[string]bool {
	tables := map[string]bool{}
	for _, source := range recoveryFillSources {
		table, _, _ := strings.Cut(source.from, " ")
		tables[table] = true
	}
	return tables
}()

type recoveryRetentionRead struct {
	Path         string   `json:"path"`
	Owners       []string `json:"owners"`
	BStatus      int      `json:"b_status"`
	BSHA256      string   `json:"b_body_sha256"`
	RStatus      int      `json:"r_status"`
	RSHA256      string   `json:"r_body_sha256"`
	texts        []string
	bBody, rBody []byte
}

func recoveryRetentionReads(owners []recoveryRetentionOwner) []*recoveryRetentionRead {
	var reads []*recoveryRetentionRead
	byPath := map[string]*recoveryRetentionRead{}
	for _, owner := range owners {
		if owner.Read == "" {
			continue
		}
		read := byPath[owner.Read]
		if read == nil {
			read = &recoveryRetentionRead{Path: owner.Read}
			byPath[owner.Read], reads = read, append(reads, read)
		}
		read.Owners = append(read.Owners, owner.Kind+" "+owner.ID)
		read.texts = append(read.texts, owner.texts...)
	}
	return reads
}

func recoveryDisplayRead(client *http.Client, base string, in recoveryInputs, path string) (int, []byte, error) {
	request, err := http.NewRequest(http.MethodGet, base+path, nil)
	if err != nil {
		return 0, nil, err
	}
	request.Header = recoveryHeaders(in, false, "", idRefRecoveryPreferNone, "rec-retention-read")
	request.Header.Set("Dispatch-Trees", "1")
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

func recoveryAnswerHolds(body []byte, text string) bool {
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return false
	}
	var holds func(value any) bool
	holds = func(value any) bool {
		switch v := value.(type) {
		case string:
			return v == text
		case map[string]any:
			for _, member := range v {
				if holds(member) {
					return true
				}
			}
		case []any:
			for _, item := range v {
				if holds(item) {
					return true
				}
			}
		}
		return false
	}
	return holds(decoded)
}

type recoveryRetention struct {
	BaseCommit         string                   `json:"base_commit"`
	Bound              int64                    `json:"bound"`
	Partitions         []recoveryTreePartition  `json:"partitions"`
	SelectedPartitions []string                 `json:"selected_partitions"`
	Selected           map[string][]string      `json:"selected"`
	SelectedVersions   map[string]map[int64]int `json:"selected_by_version"`
	BDropped           []string                 `json:"b_dropped"`
	B                  map[string][]string      `json:"b_deleted"`
	BVersions          map[string]map[int64]int `json:"b_deleted_by_version"`
	RDropped           []string                 `json:"r_dropped"`
	R                  map[string][]string      `json:"r_deleted"`
	RVersions          map[string]map[int64]int `json:"r_deleted_by_version"`
	Kept               []string                 `json:"kept"`
	Owners             []recoveryRetentionOwner `json:"owners"`
	Unheld             []recoveryUnheldTree     `json:"unheld_trees"`
	Reads              []*recoveryRetentionRead `json:"reads"`
	Problems           []string                 `json:"problems"`
}

func recoveryRetentionProblems(r *recoveryRetention, version int64) []string {
	problems := []string{}
	if r.Bound != version {
		problems = append(problems, fmt.Sprintf("retainBoundQuery keeps version %d before R starts, not %d: the legacy window has not aged", r.Bound, version))
	}
	if len(r.Selected["text_trees"]) == 0 {
		problems = append(problems, fmt.Sprintf("retention at bound %d drops no partition of text_trees that holds a tree", r.Bound))
	}
	setOf := func(keys []string) map[string]bool {
		set := map[string]bool{}
		for _, key := range keys {
			set[key] = true
		}
		return set
	}
	predicted, predictedTrees := setOf(r.SelectedPartitions), setOf(r.Selected["text_trees"])
	holder := map[string]recoveryTreePartition{}
	for _, p := range r.Partitions {
		drops := int64(p.To) <= r.Bound
		switch {
		case drops && !predicted[p.Name]:
			problems = append(problems, fmt.Sprintf("the prediction keeps %s, whose upper bound %d is at or below the bound %d", p.describe(), p.To, r.Bound))
		case !drops && predicted[p.Name]:
			problems = append(problems, fmt.Sprintf("the prediction drops %s, whose upper bound %d is above the bound %d", p.describe(), p.To, r.Bound))
		}
		for _, key := range p.Rows {
			holder[key] = p
			if drops && !predictedTrees[key] {
				problems = append(problems, fmt.Sprintf("the prediction keeps row %s of %s, which retention drops whole", key, p.describe()))
			}
		}
	}
	for _, name := range r.SelectedPartitions {
		if _, held := recoveryTreePartitionNamed(r.Partitions, name); !held {
			problems = append(problems, fmt.Sprintf("the prediction drops %s, which is no partition of text_trees", name))
		}
	}
	for _, key := range r.Selected["text_trees"] {
		switch p, held := holder[key]; {
		case !held:
			problems = append(problems, fmt.Sprintf("the prediction deletes row %s of text_trees, which no partition holds", key))
		case int64(p.To) > r.Bound:
			problems = append(problems, fmt.Sprintf("the prediction deletes row %s of %s, whose upper bound %d is above the bound %d, so retention keeps it whole",
				key, p.describe(), p.To, r.Bound))
		}
	}
	for _, build := range []struct {
		name    string
		dropped []string
	}{{"R", r.RDropped}, {"B", r.BDropped}} {
		gone := setOf(build.dropped)
		for _, p := range r.Partitions {
			drops := int64(p.To) <= r.Bound
			switch {
			case drops && !gone[p.Name]:
				problems = append(problems, fmt.Sprintf("%s left %s undropped, though its upper bound %d is at or below the bound %d", build.name, p.describe(), p.To, r.Bound))
			case !drops && gone[p.Name]:
				problems = append(problems, fmt.Sprintf("%s dropped %s, whose upper bound %d is above the bound %d", build.name, p.describe(), p.To, r.Bound))
			}
		}
	}
	for _, table := range recoveryRetentionTables {
		selected := setOf(r.Selected[table])
		deleted := map[string]map[string]bool{"R": setOf(r.R[table]), "B": setOf(r.B[table])}
		for _, build := range []string{"R", "B"} {
			for _, key := range r.Selected[table] {
				if !deleted[build][key] {
					problems = append(problems, fmt.Sprintf("%s kept row %s of %s, which the prediction deletes", build, key, table))
				}
			}
			for _, key := range slices.Sorted(maps.Keys(deleted[build])) {
				if !selected[key] {
					problems = append(problems, fmt.Sprintf("%s deleted row %s of %s, which the prediction keeps", build, key, table))
				}
			}
		}
		for _, pair := range [][2]string{{"R", "B"}, {"B", "R"}} {
			for _, key := range slices.Sorted(maps.Keys(deleted[pair[0]])) {
				if !deleted[pair[1]][key] {
					problems = append(problems, fmt.Sprintf("%s deleted row %s of %s, which %s kept", pair[0], key, table, pair[1]))
				}
			}
		}
	}
	for _, build := range []struct {
		name    string
		deleted []string
	}{{"R", r.R["text_trees"]}, {"B", r.B["text_trees"]}} {
		gone := setOf(build.deleted)
		for _, key := range r.Kept {
			if gone[key] {
				problems = append(problems, fmt.Sprintf("%s deleted the tree %s at version %d, which H wrote", build.name, key, version))
			}
		}
	}
	for _, owner := range r.Owners {
		if owner.Read == "" {
			problems = append(problems, fmt.Sprintf("no display read of the case answers %s %s, which holds the text of a tree retention deletes", owner.Kind, owner.ID))
		}
	}
	for _, tree := range r.Unheld {
		for _, place := range tree.HeldBy {
			if table, _, _ := strings.Cut(place, "."); recoveryFillTables[table] {
				problems = append(problems, fmt.Sprintf("the text of the dropped tree %s is held at %s, in a table the display tree fill reads, and no read of the case answers it", tree.Sum, place))
			}
		}
	}
	for _, read := range r.Reads {
		if read.RStatus != http.StatusOK || read.BStatus != http.StatusOK {
			problems = append(problems, fmt.Sprintf("display read %s: R answered %d and B %d", read.Path, read.RStatus, read.BStatus))
			continue
		}
		if !bytes.Equal(read.rBody, read.bBody) {
			var fromR, fromB any
			at := "the body, which is not JSON"
			if json.Unmarshal(read.rBody, &fromR) == nil && json.Unmarshal(read.bBody, &fromB) == nil {
				if at = recoveryDifferingPath("$", fromB, fromR); at == "" {
					at = "the body's bytes, its values equal"
				}
			}
			problems = append(problems, fmt.Sprintf("display read %s: R's answer differs from B's at %s", read.Path, at))
		}
		for _, text := range read.texts {
			if !recoveryAnswerHolds(read.rBody, text) {
				problems = append(problems, fmt.Sprintf("display read %s does not answer every text of %s", read.Path, strings.Join(read.Owners, ", ")))
				break
			}
		}
	}
	return problems
}

func recoveryCopyDatabase(t *testing.T, stack *identifierRoleStack, suffix string) string {
	t.Helper()
	server, err := url.Parse(stack.DatabaseURL)
	if err != nil {
		t.Fatal("the URL of the database to copy does not parse")
	}
	from := strings.TrimPrefix(server.Path, "/")
	name := from + suffix
	ctx := context.Background()
	admin := famMiscAdmin(t, *server)
	defer func() { _ = admin.Close(ctx) }()
	stack.releaseIdleDuties(t)
	stack.Pool.Reset()
	testwait.Until(t, "no client connected to the database to copy", func() (string, bool) {
		var clients []string
		rows, err := admin.Query(ctx, `SELECT pid::text || ' ' || coalesce(application_name, '') FROM pg_stat_activity
			WHERE datname = $1 AND backend_type = 'client backend' ORDER BY pid`, from)
		if err == nil {
			clients, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			return err.Error(), false
		}
		return strings.Join(clients, "; "), len(clients) == 0
	})
	if _, err := admin.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+" template "+pgx.Identifier{from}.Sanitize()+" strategy file_copy"); err != nil {
		t.Fatalf("copy the database R starts on: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := testdb.DropContext(t)
		defer cancel()
		admin := famMiscAdmin(t, *server)
		defer func() { _ = admin.Close(ctx) }()
		if _, err := admin.Exec(ctx, "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)"); err != nil {
			t.Errorf("drop the copy %s: %v", name, err)
		}
	})
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		t.Fatalf("turn JIT off on the copy %s: %v", name, err)
	}
	stack.holdIdleDuties(t, recoveryDrivenDuties...)
	return testdb.WithConnectDeadline(t, testdb.DatabaseURL(*server, name))
}

func recoveryRetainOnB(t *testing.T, stack *identifierRoleStack, in recoveryInputs, before recoveryStartupSnapshot) *recoveryRetention {
	t.Helper()
	ctx := context.Background()
	r := &recoveryRetention{BaseCommit: in.BaseSHA, Partitions: before.TextTreePartitions}
	if err := stack.Pool.QueryRow(ctx, recoveryRetainBoundQuery, pmdoc.DisplayTreeVersion, in.Commit, recoveryLegacyWindow.Seconds()).Scan(&r.Bound); err != nil {
		t.Fatalf("forced retention: read the bound R's retention keeps: %v", err)
	}
	r.SelectedPartitions, r.Selected = recoveryRetentionSelection(before, r.Bound)
	r.SelectedVersions = recoveryRowsByVersion(before.Tables, r.Selected)
	deleted, sums := map[string]bool{}, map[string]bool{}
	for _, key := range r.Selected["text_trees"] {
		deleted[key] = true
	}
	for _, row := range before.Tables["text_trees"].Rows {
		columns := recoveryStartupDecode(row)
		if version, _ := recoveryStartupInt(columns, "version"); version == pmdoc.DisplayTreeVersion {
			r.Kept = append(r.Kept, row.Key)
		}
		if deleted[row.Key] {
			sums[strings.TrimPrefix(recoveryStartupString(columns, "sum"), `\x`)] = true
		}
	}
	owners, unheld, err := recoveryRetentionOwners(ctx, stack.Pool, sums)
	if err != nil {
		t.Fatalf("forced retention: %v", err)
	}
	r.Owners, r.Unheld, r.Reads = owners, recoveryUnheldTrees(before, unheld), recoveryRetentionReads(owners)

	copyURL := recoveryCopyDatabase(t, stack, "_b")
	copyPool, err := pgxpool.New(ctx, copyURL)
	if err != nil {
		t.Fatalf("forced retention: open the copy B starts on: %v", err)
	}
	defer copyPool.Close()
	copyStack := &identifierRoleStack{Role: "B", DatabaseURL: copyURL, Pool: copyPool, Rig: &identifierSharedRig{}, natsDisabled: true}
	copyStack.holdIdleDuties(t, recoveryDrivenDuties...)
	defer copyStack.releaseIdleDuties(t)
	copied, err := recoveryReadRetentionSnapshot(ctx, copyPool)
	if err != nil {
		t.Fatalf("forced retention: read the copy B starts on: %v", err)
	}
	for _, table := range recoveryRetentionTables {
		if copied.Tables[table].RowsSHA256 != before.Tables[table].RowsSHA256 {
			t.Fatalf("forced retention: the copy B starts on does not hold the rows of %s that R's startup finds", table)
		}
	}
	if fromCopy, fromR := recoveryJSON(t, copied.TextTreePartitions), recoveryJSON(t, before.TextTreePartitions); fromCopy != fromR {
		t.Fatalf("forced retention: the copy B starts on holds the partitions of text_trees %s, and R's startup finds %s", fromCopy, fromR)
	}
	proc := recoveryStartLocalDispatch(t, copyURL, in.BaseBin, in, false)
	defer recoveryStopLocalDispatch(t, proc, "B")
	verifyDispatchProcessHealth(t, "B", proc, in.BaseSHA)
	ran := `msg="dispatch duty: leased pass ran" lease=` + recoveryFillLease + ` `
	testwait.Until(t, "B's pass of the display tree fill", func() (string, bool) {
		lines := proc.Output.Lines(ran)
		return lines, lines != ""
	})
	after, err := recoveryReadRetentionSnapshot(ctx, copyPool)
	if err != nil {
		t.Fatalf("forced retention: read what B's pass left: %v", err)
	}
	r.BDropped = recoveryDroppedPartitions(copied, after)
	r.B = recoveryDeletedRows(copied.Tables, after.Tables)
	r.BVersions = recoveryRowsByVersion(copied.Tables, r.B)
	client := &http.Client{Timeout: 30 * time.Second}
	for _, read := range r.Reads {
		if read.BStatus, read.bBody, err = recoveryDisplayRead(client, proc.url(""), in, read.Path); err != nil {
			t.Fatalf("forced retention: B's display read %s: %v", read.Path, err)
		}
		read.BSHA256 = recoverySHA256Bytes(read.bBody)
	}
	return r
}

func recoveryJudgeRetention(t *testing.T, in recoveryInputs, report *recoveryEvidenceReport, r *recoveryRetention, before, after recoveryStartupSnapshot) {
	t.Helper()
	r.RDropped = recoveryDroppedPartitions(before, after)
	r.R = recoveryDeletedRows(before.Tables, after.Tables)
	r.RVersions = recoveryRowsByVersion(before.Tables, r.R)
	client := &http.Client{Timeout: 30 * time.Second}
	for _, read := range r.Reads {
		var err error
		if read.RStatus, read.rBody, err = recoveryDisplayRead(client, in.URL, in, read.Path); err != nil {
			t.Fatalf("forced retention: R's display read %s: %v", read.Path, err)
		}
		read.RSHA256 = recoverySHA256Bytes(read.rBody)
	}
	r.Problems = recoveryRetentionProblems(r, pmdoc.DisplayTreeVersion)
	encoded, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		t.Fatalf("encode the retention record: %v", err)
	}
	encoded = append(encoded, '\n')
	if err := os.WriteFile(filepath.Join(in.EvidenceDir, "recovery-retention.json"), encoded, 0o600); err != nil {
		t.Fatalf("retain the retention record: %v", err)
	}
	report.RetentionSHA256 = recoverySHA256Bytes(encoded)
	unheld := []string{}
	for _, tree := range r.Unheld {
		unheld = append(unheld, tree.Sum+" held at ["+strings.Join(tree.HeldBy, ", ")+"]")
	}
	t.Logf("forced retention: bound %d; partitions %s; selected %s, rows %v; B dropped %s, deleted %v; R dropped %s, deleted %v; %d version-%d trees kept; %d reads of %d rows; %d selected trees no fill-source row holds the text of: %s",
		r.Bound, recoveryDescribePartitions(r.Partitions, nil), recoveryDescribePartitions(r.Partitions, r.SelectedPartitions), r.SelectedVersions,
		recoveryDescribePartitions(r.Partitions, r.BDropped), r.BVersions, recoveryDescribePartitions(r.Partitions, r.RDropped), r.RVersions,
		len(r.Kept), pmdoc.DisplayTreeVersion, len(r.Reads), len(r.Owners), len(r.Unheld), strings.Join(unheld, "; "))
	for _, problem := range r.Problems {
		t.Errorf("forced retention: %s", problem)
	}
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
	if err := os.MkdirAll(in.EvidenceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	recoveryEvidenceDirectories.Store(pool, in.EvidenceDir)
	t.Cleanup(func() { recoveryEvidenceDirectories.Delete(pool) })
	dbStack := &identifierRoleStack{Role: in.targetLabel(), DatabaseURL: dbURL, Pool: pool, Rig: &identifierSharedRig{}, natsDisabled: true}
	dbStack.holdIdleDuties(t, recoveryDrivenDuties...)

	recording := &recoveryRecordingTransport{base: identifierOneConnectionEach{}, role: "W", phase: "seed", banner: in.Banner}
	client := &http.Client{
		Transport:     recording,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	report := recoveryEvidenceReport{
		Role:                in.Role,
		TargetLabel:         in.targetLabel(),
		RehearsalNotice:     in.Banner,
		RecoveryImage:       in.Image,
		RecoveryIndexDigest: in.IndexDigest,
		RecoveryCommit:      in.Commit,
		SelectionSHA256:     in.SelectionSHA256,
		WarningCommit:       in.WarningSHA,
		HeadCommit:          in.HeadSHA,
		FillPass:            in.FillPass,
		StorageDigests:      map[string]string{},
	}
	owed := recoveryOwedWorkFor(in.FillPass)
	fill := newRecoveryFillRecord(in)
	recordExchange := func(rec recoveryRequestRecord, reqHeaders http.Header, reqBody string, ans httpAnswer, win identifierTimeWindow) {
		rec.TargetRole = in.targetLabel()
		rec.RehearsalNotice = in.Banner
		report.Records = append(report.Records, rec)
		recording.mu.Lock()
		defer recording.mu.Unlock()
		for i := len(recording.raw) - 1; i >= 0; i-- {
			if recording.raw[i].RequestHeaders.Get("User-Agent") == reqHeaders.Get("User-Agent") {
				recording.raw[i].Label, recording.raw[i].Phase = rec.Label, rec.Phase
				recording.raw[i].WindowStart, recording.raw[i].WindowEnd = win.Start, win.End
				if recording.raw[i].RequestBodyB64 != base64.StdEncoding.EncodeToString([]byte(reqBody)) || recording.raw[i].ResponseBodySHA != recoverySHA256Bytes(ans.body) || recording.raw[i].ResponseStatus != ans.status {
					t.Errorf("raw evidence differs from asserted exchange %s", rec.Label)
				}
				return
			}
		}
		t.Errorf("raw exchange missing for %s", rec.Label)
	}
	t.Cleanup(func() {
		for name, value := range map[string]any{"recovery-exercise-report.json": report, "recovery-raw-exchanges.json": recording.raw} {
			encoded, err := json.MarshalIndent(value, "", "  ")
			if err != nil {
				t.Errorf("encode %s: %v", name, err)
				continue
			}
			if err := os.WriteFile(filepath.Join(in.EvidenceDir, name), append(encoded, '\n'), 0o600); err != nil {
				t.Errorf("retain %s: %v", name, err)
			}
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
		hJudgedIssue     string
		hJudgedComment   string
		abandonedKeys    = map[string]bool{}
	)

	if !t.Run("phase-1-seed-w", func(t *testing.T) {
		wProc := recoveryStartLocalDispatch(t, dbURL, in.WarningBin, in, false)
		defer recoveryStopLocalDispatch(t, wProc, "W")
		dbStack.servingOutput, dbStack.servingAPI = recoveryProcessLines(wProc), identifierServingAPI{URL: wProc.url(""), AgentToken: in.AgentToken}
		dbStack.Input = identifierRoleInput{Role: "W", DispatchCommit: in.WarningSHA}
		defer func() {
			dbStack.servingOutput, dbStack.servingAPI, dbStack.Input = nil, identifierServingAPI{}, identifierRoleInput{}
		}()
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
		wObjAns, wObjTE, wObjWin, issueKey := recoveryCreateIssue(t, client, wProc.url(""), in, idRefRecoveryProject, idRefRecoveryWObjectTitle, "", []string{wLoneCRLabel}, wObjKey, idRefRecoveryPreferNone, "rec-w-obj")
		recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
			Label: "w-object-lone-cr", Writer: "W", Method: http.MethodPost, Path: "/api/v1/issues", Key: wObjKey,
			Status: http.StatusCreated, Answer: wObjAns, TE: wObjTE, Window: wObjWin,
		}, recoveryIssueAnswerWant(t, pool, "W", idRefRecoveryProject, idRefRecoveryWObjectTitle))
		wLoneCRIssueKey = issueKey
		wObjLogin := famKeyedKeyLogin(t, pool, wObjKey)
		wSeeds = append(wSeeds, recoverySeededKey{
			ID:              "w-object-lone-cr",
			WriterRole:      "W",
			OutcomeKind:     "object",
			FirstPrefer:     idRefRecoveryPreferNone,
			Method:          http.MethodPost,
			Path:            "/api/v1/issues",
			Body:            recoveryIssueRequestBody(t, idRefRecoveryProject, idRefRecoveryWObjectTitle, "", []string{wLoneCRLabel}),
			Key:             wObjKey,
			Login:           wObjLogin,
			ExpectBodyExact: true,
			HasLoneCR:       true,
			SideTokens:      []identifierSideTokenPair{{FieldID: "labels[]", Left: wLoneCRLabelLeft, Right: wLoneCRLabelRight}},
			FirstAnswer:     wObjAns,
			Stored:          recoveryReadStoredKey(t, pool, wObjLogin, wObjKey),
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, wObjLogin, wObjKey),
			IssueKey:        issueKey,
		})

		wAskID := recoveryCreateAsk(t, client, wProc.url(""), in, wLoneCRIssueKey, "W seeded 204 ask", "rec-w-ask")
		const wFollowerSess = "rec-w-follower-204"
		recoveryFollowAsk(t, client, wProc.url(""), in, wAskID, wFollowerSess, "rec-w-follow")
		w204Path := "/api/v2/asks/" + wAskID + "/followers/" + wFollowerSess
		w204Key := "rec-w-204"
		w204Ans, w204TE, w204Win := recoverySend(t, client, wProc.url(""), http.MethodDelete, w204Path, "",
			recoveryHeaders(in, false, w204Key, idRefRecoveryPreferNone, "rec-w-204"))
		if w204Ans.status != http.StatusNoContent {
			t.Fatalf("W seed 204: status=%d body=%s", w204Ans.status, string(w204Ans.body))
		}
		recoveryAssertInitial204(t, recoveryHeaderCase{Writer: "W", Method: http.MethodDelete, Path: w204Path, Key: w204Key, Prefer: idRefRecoveryPreferNone, Status: http.StatusNoContent, Negotiated: true},
			w204Ans, w204TE, w204Win, expectedWriteRecipients{})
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
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, w204Login, w204Key),
		})

		wArrPath := "/api/v1/projects/" + idRefRecoveryProject + "/architecture-sources/sync"
		wArrKey := "rec-w-array"
		wArrAns, wArrTE, wArrWin := recoverySend(t, client, wProc.url(""), http.MethodPost, wArrPath, "",
			recoveryHeaders(in, false, wArrKey, idRefRecoveryPreferNone, "rec-w-array"))
		if wArrAns.status != http.StatusOK || !bytes.HasPrefix(bytes.TrimSpace(wArrAns.body), []byte("[")) {
			t.Fatalf("W seed array: status=%d body=%s", wArrAns.status, string(wArrAns.body))
		}
		recoveryAssertInitialArray(t, pool, recoveryHeaderCase{Writer: "W", Method: http.MethodPost, Path: wArrPath, Key: wArrKey, Prefer: idRefRecoveryPreferNone, Status: http.StatusOK, Negotiated: true},
			wArrAns, wArrTE, wArrWin, expectedWriteRecipients{})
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
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, wArrLogin, wArrKey),
		})

		wUpPath := "/api/v1/issues/" + wLoneCRIssueKey + "/artifacts"
		wUpBody := recoveryJSON(t, map[string]any{"name": wLoneCRDocName, "content": "# W legacy doc\n\nStored with lone CR name.\n"})
		wUpKey := "rec-w-recovery-upload"
		wUpAns, wUpTE, wUpWin := recoverySend(t, client, wProc.url(""), http.MethodPost, wUpPath, wUpBody,
			recoveryHeaders(in, false, wUpKey, idRefRecoveryPreferNone, "rec-w-upload"))
		if wUpAns.status != http.StatusCreated {
			t.Fatalf("W seed lone-CR upload: status=%d body_len=%d body_sha256=%s", wUpAns.status, len(wUpAns.body), recoverySHA256Bytes(wUpAns.body))
		}
		recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
			Label: "w-recovery-upload", Writer: "W", Method: http.MethodPost, Path: wUpPath, Key: wUpKey,
			Status: http.StatusCreated, Answer: wUpAns, TE: wUpTE, Window: wUpWin,
		}, recoveryUploadAnswerWant(t, pool, "W", wLoneCRIssueKey, wLoneCRDocName))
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
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, wUpLogin, wUpKey),
			ArtifactID:      wLoneCRDocID,
		})

		wCmtKey := "rec-w-recovery-comment"
		const wCmtText, wEditText = "W seeded comment initial.", "W seeded comment keyed edit."
		wCmtAns, wCmtTE, wCmtWin, wCmtID := recoveryCreateComment(t, client, wProc.url(""), in, wLoneCRIssueKey, wCmtText, wCmtKey, idRefRecoveryPreferNone, "rec-w-cmt")
		recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
			Label: "w-recovery-comment", Writer: "W", Method: http.MethodPost, Path: "/api/v1/issues/" + wLoneCRIssueKey + "/comments", Key: wCmtKey,
			Status: http.StatusCreated, Answer: wCmtAns, TE: wCmtTE, Window: wCmtWin,
		}, recoveryCommentAnswerWant(t, pool, wLoneCRIssueKey, wCmtText, true))
		wCmtLogin := famKeyedKeyLogin(t, pool, wCmtKey)
		famKeyedRequireRecoveryNotNull(t, pool, "w-recovery-comment", wCmtLogin, wCmtKey)
		wSeeds = append(wSeeds, recoverySeededKey{
			ID:               "w-recovery-comment",
			WriterRole:       "W",
			OutcomeKind:      "recovery",
			FirstPrefer:      idRefRecoveryPreferNone,
			Method:           http.MethodPost,
			Path:             "/api/v1/issues/" + wLoneCRIssueKey + "/comments",
			Body:             recoveryJSON(t, map[string]any{"body": wCmtText}),
			Key:              wCmtKey,
			Login:            wCmtLogin,
			UseHReference:    true,
			ExpectRereadBody: "W seeded comment after later edit.",
			FirstAnswer:      wCmtAns,
			Stored:           recoveryReadStoredKey(t, pool, wCmtLogin, wCmtKey),
			RowDigestBefore:  famKeyedKeyRowDigest(t, pool, wCmtLogin, wCmtKey),
			CommentID:        wCmtID,
		})

		wEditPath := "/api/v1/comments/" + wCmtID
		wEditBody := recoveryJSON(t, map[string]any{"body": wEditText})
		wEditKey := "rec-w-reread-comment"
		wEditAns, wEditTE, wEditWin := recoverySend(t, client, wProc.url(""), http.MethodPatch, wEditPath, wEditBody,
			recoveryHeaders(in, false, wEditKey, idRefRecoveryPreferNone, "rec-w-edit"))
		if wEditAns.status != http.StatusOK {
			t.Fatalf("W keyed comment edit: status=%d body=%s", wEditAns.status, string(wEditAns.body))
		}
		recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
			Label: "w-reread-comment", Writer: "W", Method: http.MethodPatch, Path: wEditPath, Key: wEditKey,
			Status: http.StatusOK, Answer: wEditAns, TE: wEditTE, Window: wEditWin,
		}, recoveryCommentAnswerWant(t, pool, wLoneCRIssueKey, wEditText, false))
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
			RowDigestBefore:  famKeyedKeyRowDigest(t, pool, wEditLogin, wEditKey),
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

	var fillRemoved time.Time
	releaseFill := func() {}
	if in.FillPass == idRefRecoveryFillControl {
		releaseFill = recoveryHoldFill(t, dbURL, in, fill, &report, "while H runs")
	} else {
		fillRemoved = recoveryRemoveFillPeriod(t, pool, in, fill, &report, time.Time{}, "after W stops, before H starts")
	}

	if !t.Run("phase-2-migrate-and-seed-h", func(t *testing.T) {
		recording.target("H", "seed-and-reference")
		hProc := recoveryStartLocalDispatch(t, dbURL, in.HeadBin, in, false)
		defer recoveryStopLocalDispatch(t, hProc, "H")
		dbStack.servingOutput, dbStack.servingAPI = recoveryProcessLines(hProc), identifierServingAPI{URL: hProc.url(""), AgentToken: in.AgentToken}
		dbStack.Input = identifierRoleInput{Role: "H", DispatchCommit: in.HeadSHA}
		defer func() {
			dbStack.servingOutput, dbStack.servingAPI, dbStack.Input = nil, identifierServingAPI{}, identifierRoleInput{}
		}()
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
		hObjectTitles := map[string]string{idRefRecoveryPreferNone: idRefRecoveryHObjectTitle, idRefRecoveryPreferRecip: idRefRecoveryHPreferredTitle}
		for _, pref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip} {
			key := "rec-h-object-" + pref
			title := hObjectTitles[pref]
			eventsBefore := recoveryEventHead(t, pool)
			ans, te, win, issueKey := recoveryCreateIssue(t, client, hProc.url(""), in, idRefRecoveryProject, title, "", []string{"clean-" + pref}, key, pref, "rec-h-obj-"+pref)
			recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
				Label: "h-object-" + pref, Writer: "H", Method: http.MethodPost, Path: "/api/v1/issues", Key: key,
				Status: http.StatusCreated, EventsBefore: eventsBefore, Events: []string{"issue.created"}, Answer: ans, TE: te, Window: win,
			}, recoveryIssueAnswerWant(t, pool, "H", idRefRecoveryProject, title))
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
				Body:            recoveryIssueRequestBody(t, idRefRecoveryProject, title, "", []string{"clean-" + pref}),
				Key:             key,
				Login:           login,
				ExpectBodyExact: true,
				FirstAnswer:     ans,
				Stored:          recoveryReadStoredKey(t, pool, login, key),
				RowDigestBefore: famKeyedKeyRowDigest(t, pool, login, key),
				IssueKey:        issueKey,
			})
		}

		hAskID := recoveryCreateAsk(t, client, hProc.url(""), in, hBaseIssue, "H written 204 ask", "rec-h-ask")
		for _, pref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip} {
			sess := "rec-h-follower-" + pref
			recoveryFollowAsk(t, client, hProc.url(""), in, hAskID, sess, "rec-h-follow-"+pref)
			path := "/api/v2/asks/" + hAskID + "/followers/" + sess
			key := "rec-h-204-" + pref
			eventsBefore := recoveryEventHead(t, pool)
			ans, te, win := recoverySend(t, client, hProc.url(""), http.MethodDelete, path, "",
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
			if stored.CanonicalHeader != "" || stored.Status == nil || *stored.Status != http.StatusNoContent || len(stored.Response) != 0 || stored.Recipients == nil {
				t.Fatalf("H 204 (%s) is not a bare stored 204 with private recipient metadata", pref)
			}
			wantRecipients := recoveryExpectedRecipients(t, pool, eventsBefore, sess)
			recoveryAssertInitial204(t, recoveryHeaderCase{Writer: "H", Method: http.MethodDelete, Path: path, Key: key, Prefer: pref, Status: http.StatusNoContent, Negotiated: true},
				ans, te, win, wantRecipients)
			metadata, err := decodeStrictJSON(stored.Recipients)
			if err != nil {
				t.Fatal(err)
			}
			if err := validateWriteRecipients(metadata, wantRecipients, nil); err != nil {
				t.Error(err)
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
				RowDigestBefore: famKeyedKeyRowDigest(t, pool, login, key),
			})
		}

		hArrPath := "/api/v1/projects/" + idRefRecoveryProject + "/architecture-sources/sync"
		for _, pref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip} {
			key := "rec-h-array-" + pref
			eventsBefore := recoveryEventHead(t, pool)
			ans, te, win := recoverySend(t, client, hProc.url(""), http.MethodPost, hArrPath, "",
				recoveryHeaders(in, false, key, pref, "rec-h-array-"+pref))
			if ans.status != http.StatusOK {
				t.Fatalf("H seed array (%s): status=%d body=%s", pref, ans.status, string(ans.body))
			}
			login := famKeyedKeyLogin(t, pool, key)
			stored := recoveryReadStoredKey(t, pool, login, key)
			if stored.CanonicalHeader != "" || stored.Status == nil || *stored.Status != http.StatusOK || !bytes.HasPrefix(bytes.TrimSpace(stored.Response), []byte("[")) || !bytes.HasSuffix(stored.Response, []byte{'\n'}) || stored.Recipients == nil {
				t.Fatalf("H array (%s) is not a bare stored array with private recipient metadata", pref)
			}
			wantRecipients := recoveryExpectedRecipients(t, pool, eventsBefore, "")
			recoveryAssertInitialArray(t, pool, recoveryHeaderCase{Writer: "H", Method: http.MethodPost, Path: hArrPath, Key: key, Prefer: pref, Status: http.StatusOK, Negotiated: true},
				ans, te, win, wantRecipients)
			metadata, err := decodeStrictJSON(stored.Recipients)
			if err != nil {
				t.Fatal(err)
			}
			if err := validateWriteRecipients(metadata, wantRecipients, nil); err != nil {
				t.Error(err)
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
				RowDigestBefore: famKeyedKeyRowDigest(t, pool, login, key),
			})
		}

		hUpPath := "/api/v1/issues/" + hBaseIssue + "/artifacts"
		const hUpName = "h-recovery-doc.md"
		hUpBody := recoveryJSON(t, map[string]any{"name": hUpName, "content": "# H recovery doc\n\nStored by H.\n"})
		hUpKey := "rec-h-recovery-upload"
		hUpEvents := recoveryEventHead(t, pool)
		hUpAns, hUpTE, hUpWin := recoverySend(t, client, hProc.url(""), http.MethodPost, hUpPath, hUpBody,
			recoveryHeaders(in, false, hUpKey, idRefRecoveryPreferNone, "rec-h-upload"))
		if hUpAns.status != http.StatusCreated {
			t.Fatalf("H seed upload: status=%d body=%s", hUpAns.status, string(hUpAns.body))
		}
		recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
			Label: "h-recovery-upload", Writer: "H", Method: http.MethodPost, Path: hUpPath, Key: hUpKey,
			Status: http.StatusCreated, EventsBefore: hUpEvents, Events: []string{"artifact.created"}, Answer: hUpAns, TE: hUpTE, Window: hUpWin,
		}, recoveryUploadAnswerWant(t, pool, "H", hBaseIssue, hUpName))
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
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, hUpLogin, hUpKey),
		})

		hCmtKey := "rec-h-recovery-comment"
		const hCmtText, hEditText = "H comment initial.", "H comment keyed edit."
		hCmtEvents := recoveryEventHead(t, pool)
		hCmtAns, hCmtTE, hCmtWin, hCmtID := recoveryCreateComment(t, client, hProc.url(""), in, hBaseIssue, hCmtText, hCmtKey, idRefRecoveryPreferNone, "rec-h-cmt")
		recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
			Label: "h-recovery-comment", Writer: "H", Method: http.MethodPost, Path: "/api/v1/issues/" + hBaseIssue + "/comments", Key: hCmtKey,
			Status: http.StatusCreated, EventsBefore: hCmtEvents, Events: []string{"comment.created"}, Answer: hCmtAns, TE: hCmtTE, Window: hCmtWin,
		}, recoveryCommentAnswerWant(t, pool, hBaseIssue, hCmtText, true))
		hJudgedIssue, hJudgedComment = hBaseIssue, hCmtID
		hCmtLogin := famKeyedKeyLogin(t, pool, hCmtKey)
		famKeyedRequireRecoveryNotNull(t, pool, "h-recovery-comment", hCmtLogin, hCmtKey)
		hSeeds = append(hSeeds, recoverySeededKey{
			ID:               "h-recovery-comment",
			WriterRole:       "H",
			OutcomeKind:      "recovery",
			FirstPrefer:      idRefRecoveryPreferNone,
			Method:           http.MethodPost,
			Path:             "/api/v1/issues/" + hBaseIssue + "/comments",
			Body:             recoveryJSON(t, map[string]any{"body": hCmtText}),
			Key:              hCmtKey,
			Login:            hCmtLogin,
			UseHReference:    true,
			ExpectRereadBody: "H comment after later edit.",
			FirstAnswer:      hCmtAns,
			Stored:           recoveryReadStoredKey(t, pool, hCmtLogin, hCmtKey),
			RowDigestBefore:  famKeyedKeyRowDigest(t, pool, hCmtLogin, hCmtKey),
			CommentID:        hCmtID,
		})

		hEditPath := "/api/v1/comments/" + hCmtID
		hEditBody := recoveryJSON(t, map[string]any{"body": hEditText})
		hEditKey := "rec-h-reread-comment"
		hEditEvents := recoveryEventHead(t, pool)
		hEditAns, hEditTE, hEditWin := recoverySend(t, client, hProc.url(""), http.MethodPatch, hEditPath, hEditBody,
			recoveryHeaders(in, false, hEditKey, idRefRecoveryPreferNone, "rec-h-edit"))
		if hEditAns.status != http.StatusOK {
			t.Fatalf("H keyed comment edit: status=%d body=%s", hEditAns.status, string(hEditAns.body))
		}
		recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
			Label: "h-reread-comment", Writer: "H", Method: http.MethodPatch, Path: hEditPath, Key: hEditKey,
			Status: http.StatusOK, EventsBefore: hEditEvents, Events: []string{"comment.edited"}, Answer: hEditAns, TE: hEditTE, Window: hEditWin,
		}, recoveryCommentAnswerWant(t, pool, hBaseIssue, hEditText, false))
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
			RowDigestBefore:  famKeyedKeyRowDigest(t, pool, hEditLogin, hEditKey),
			CommentID:        hCmtID,
		})

		_, _, _, hFinParent := recoveryCreateIssue(t, client, hProc.url(""), in, idRefRecoveryProject, "H finished status-change parent", "", nil, "", idRefRecoveryPreferNone, "rec-h-fsc-p")
		_, _, _, hFinChild := recoveryCreateIssue(t, client, hProc.url(""), in, idRefRecoveryProject, "H finished status-change child", hFinParent, nil, "", idRefRecoveryPreferNone, "rec-h-fsc-c")
		hFinPath := "/api/v1/issues/" + hFinParent + "/status-change"
		hFinBody := recoveryJSON(t, map[string]any{"status": "in_progress", "include_children": true, "actor": map[string]string{"kind": "session", "id": idRefRecoverySession}})
		hFinKey := "rec-h-status-change-finished"
		beforeFinished := recoveryOpenWindow(t, dbStack, owed, "before H finished status change")
		hFinStart := recoveryReadStatusStart(t, pool, hFinParent, hFinChild)
		hFinGuard := beginTableGuard(t, pool, slices.Concat(recoveryStatusChangeTables, recoveryStatusChangeWrites)...)
		hFinAns, hFinTE, hFinWin := recoverySend(t, client, hProc.url(""), http.MethodPost, hFinPath, hFinBody,
			recoveryHeaders(in, true, hFinKey, idRefRecoveryPreferNone, "rec-h-fsc"))
		if hFinAns.status != http.StatusOK {
			t.Fatalf("H finished status change: status=%d body=%s", hFinAns.status, string(hFinAns.body))
		}
		if res, err := recoveryCheckAnswerHeaders(recoveryHeaderCase{Writer: "H", Method: http.MethodPost, Path: hFinPath, Key: hFinKey, Status: http.StatusOK}, hFinAns, hFinTE, hFinWin); err != nil || !res.Equal {
			t.Errorf("H finished status change status or headers: err=%v differences=%v", err, res.Differences)
		}
		hFinLogin := famKeyedKeyLogin(t, pool, hFinKey)
		famKeyedRequireRecoveryNotNull(t, pool, "h-status-change-finished", hFinLogin, hFinKey)
		afterFinished := recoveryCaptureEffects(t, dbStack, "after H finished status change")
		hFinGuard.endTableGuard(t, "H finished status change")
		if err := recoveryCheckStatusEffects(beforeFinished.Counts, afterFinished.Counts, false); err != nil {
			t.Error(err)
		}
		recoveryAssertStatusOutcome(t, pool, recoverySeededKey{ParentKey: hFinParent, ChildKey: hFinChild, Key: hFinKey, Login: hFinLogin, StatusStart: hFinStart}, hFinAns, hFinStart.EventID)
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
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, hFinLogin, hFinKey),
			ParentKey:       hFinParent,
			ChildKey:        hFinChild,
			StatusStart:     hFinStart,
		})

		for _, seed := range slices.Concat(wSeeds, hSeeds) {
			if seed.ExpectStatusChange {
				continue
			}
			if err := recoveryCheckStoredAnswer(seed.Stored, seed.Key, seed.FirstPrefer, seed.FirstAnswer); err != nil {
				t.Errorf("%s stored row: %v", seed.ID, err)
			}
		}

		captureHRef := func(list []recoverySeededKey) {
			for i := range list {
				if !list[i].UseHReference {
					continue
				}
				beforeRef := recoveryOpenWindow(t, dbStack, owed, "before H reference "+list[i].ID)
				refAns, refTE, refWindow := recoverySend(t, client, hProc.url(""), list[i].Method, list[i].Path, list[i].Body,
					recoveryHeaders(in, list[i].UseAgentToken, list[i].Key, idRefRecoveryPreferNone, "rec-h-ref-"+list[i].ID))
				if list[i].Stored.Status == nil || refAns.status != *list[i].Stored.Status {
					t.Fatalf("H reference replay %s: status=%d want %v body=%s", list[i].ID, refAns.status, list[i].Stored.Status, string(refAns.body))
				}
				var (
					res identifierComparisonResult
					err error
				)
				if list[i].ExpectRereadBody != "" {
					res, err = recoveryCheckAnswerHeaders(recoveryHeaderCase{Writer: "H", Method: list[i].Method, Path: list[i].Path, Key: list[i].Key, Status: *list[i].Stored.Status, Replayed: true},
						refAns, refTE, refWindow)
				} else {
					res, err = recoveryCheckStoredReplay("H reference "+list[i].ID, list[i].Stored, list[i].FirstAnswer, list[i].Key, idRefRecoveryPreferNone, refAns, refTE, refWindow)
				}
				if err != nil || !res.Equal {
					t.Errorf("H reference %s status or headers: err=%v differences=%v", list[i].ID, err, res.Differences)
				}
				list[i].HReference = &refAns
				list[i].HReferenceTE, list[i].HReferenceWindow = refTE, refWindow
				afterRef := recoveryCaptureEffects(t, dbStack, "after H reference "+list[i].ID)
				recoveryAssertNoEffect(t, "H reference "+list[i].ID, beforeRef, afterRef)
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
		recoveryAwaitNothingOwed(t, pool, owed, "H stops")
		dbStack.quiesce(t, "before H stops")
	}) {
		return
	}
	releaseFill()

	t.Run("recipient-source-counts-see-each-source", func(t *testing.T) {
		recoveryCheckSourceCountsSeeEachSource(t, pool, idRefRecoveryProject, hJudgedIssue, hJudgedComment)
	})
	recoveryAwaitNoLiveRegistryRow(t, pool)
	if in.FillPass == idRefRecoveryFillRetention {
		recoveryAgeLegacyWindow(t, pool, in, fill, &report, "after H stops, the legacy window aged")
	}
	if in.FillPass != idRefRecoveryFillNatural {
		recoveryRemoveFillPeriod(t, pool, in, fill, &report, fillRemoved, "after H stops, before "+in.targetLabel()+" starts")
	}
	startupBefore := recoveryReadStartupSnapshot(t, pool, "before "+in.targetLabel()+" starts")
	var retention *recoveryRetention
	if in.FillPass == idRefRecoveryFillRetention {
		retention = recoveryRetainOnB(t, dbStack, in, startupBefore)
	}

	recording.target(in.targetLabel(), "recovery")
	rLogPath := filepath.Join(in.CoordDir, "recovery-dispatch.log")
	dbStack.servingOutput, dbStack.servingAPI = recoveryLogFileLines(rLogPath), identifierServingAPI{URL: in.URL, AgentToken: in.AgentToken}
	dbStack.Input = identifierRoleInput{Role: in.targetLabel(), DispatchCommit: in.Commit}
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
	dbStack.quiesce(t, "after "+in.targetLabel()+" startup")
	startupAfter := recoveryReadStartupSnapshot(t, pool, "after "+in.targetLabel()+" startup")
	if in.FillPass == idRefRecoveryFillControl {
		if finding := recoveryFillControlFinding(startupBefore, startupAfter, pmdoc.DisplayTreeVersion); finding != "" {
			t.Errorf("negative control, never a proof: %s startup %s: the display tree fill H left owed", in.targetLabel(), finding)
		} else {
			t.Errorf("negative control, never a proof: %s startup added no display tree at version %d, so the control shows nothing", in.targetLabel(), pmdoc.DisplayTreeVersion)
		}
	}
	if retention != nil {
		recoveryJudgeRetention(t, in, &report, retention, startupBefore, startupAfter)
	}
	recoveryJudgeStartup(t, in, &report, startupBefore, startupAfter, retention)
	if in.FillPass == idRefRecoveryFillControl {
		return
	}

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
		freshEvents := recoveryEventHead(t, pool)
		before := recoveryCountTables(t, pool)
		freshObjAns, freshObjTE, freshObjWin, freshIssueKey := recoveryCreateIssue(t, client, in.URL, in, idRefRecoveryProject, idRefRecoveryRFreshTitle, "", []string{"plain-r"}, freshObjKey, idRefRecoveryPreferNone, "rec-r-fresh-obj")
		after := recoveryCountTables(t, pool)
		if after["issues"] != before["issues"]+1 || after["request_keys"] != before["request_keys"]+1 {
			t.Fatalf("fresh object write counts unexpected: before=%v after=%v", before, after)
		}
		recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
			Label: "r-fresh-object", Writer: in.targetLabel(), Method: http.MethodPost, Path: "/api/v1/issues", Key: freshObjKey,
			Status: http.StatusCreated, EventsBefore: freshEvents, Events: []string{"issue.created"}, Answer: freshObjAns, TE: freshObjTE, Window: freshObjWin,
		}, recoveryIssueAnswerWant(t, pool, in.targetLabel(), idRefRecoveryProject, idRefRecoveryRFreshTitle))
		freshObjLogin := famKeyedKeyLogin(t, pool, freshObjKey)
		freshObjStored := recoveryReadStoredKey(t, pool, freshObjLogin, freshObjKey)
		if err := recoveryCheckStoredAnswer(freshObjStored, freshObjKey, idRefRecoveryPreferNone, freshObjAns); err != nil {
			t.Errorf("fresh object stored row: %v", err)
		}
		freshObjBody := recoveryIssueRequestBody(t, idRefRecoveryProject, idRefRecoveryRFreshTitle, "", []string{"plain-r"})
		recordExchange(recoveryRequestRecord{
			Label: "r-fresh-object/write", Phase: "fresh-write", Method: http.MethodPost, Path: "/api/v1/issues",
			IdempotencyKey: freshObjKey, PreferMode: idRefRecoveryPreferNone, Status: freshObjAns.status, BodyLen: len(freshObjAns.body),
			BodyTrailingLF: bytes.HasSuffix(freshObjAns.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(freshObjAns.body),
			KeyEchoHeader: freshObjAns.header.Get(contracts.IdempotencyKeyHeader), CountsBefore: before, CountsAfter: after,
		}, recoveryHeaders(in, false, freshObjKey, idRefRecoveryPreferNone, "rec-r-fresh-obj"), freshObjBody, freshObjAns, freshObjWin)

		for _, pref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip, idRefRecoveryPreferMin} {
			label := "fresh-object-replay/" + pref
			rb := recoveryOpenWindow(t, dbStack, owed, "before "+label)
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
			eventsBefore := recoveryEventHead(t, pool)
			reqHdr := recoveryHeaders(in, false, "", pref, "rec-r-unkeyed-204-"+pref)
			uAns, uTE, uWin := recoverySend(t, client, in.URL, http.MethodPut, "/api/v1/asks/"+rAskID+"/followers/"+sess, "", reqHdr)
			aCnt := recoveryCountTables(t, pool)
			if aCnt["ask_followers"] != bCnt["ask_followers"]+1 || aCnt["request_keys"] != bCnt["request_keys"] || aCnt["events"] != bCnt["events"]+1 {
				t.Errorf("unkeyed 204 (%s) effects unexpected: before=%v after=%v", pref, bCnt, aCnt)
			}
			wantRecipients := recoveryExpectedRecipients(t, pool, eventsBefore, sess)
			recoveryAssertInitial204(t, recoveryHeaderCase{Writer: in.targetLabel(), Method: http.MethodPut, Path: "/api/v1/asks/" + rAskID + "/followers/" + sess, Prefer: pref, Status: http.StatusNoContent, Negotiated: true},
				uAns, uTE, uWin, wantRecipients)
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
			eventsBefore := recoveryEventHead(t, pool)
			fHdr := recoveryHeaders(in, false, key, firstPref, "rec-r-fresh-204-"+firstPref)
			fAns, fTE, fWin := recoverySend(t, client, in.URL, http.MethodDelete, path, "", fHdr)
			aCnt := recoveryCountTables(t, pool)
			if aCnt["ask_followers"] != bCnt["ask_followers"]-1 || aCnt["request_keys"] != bCnt["request_keys"]+1 {
				t.Fatalf("fresh 204 (%s) write counts unexpected: before=%v after=%v", firstPref, bCnt, aCnt)
			}
			wantRecipients := recoveryExpectedRecipients(t, pool, eventsBefore, sess)
			recoveryAssertInitial204(t, recoveryHeaderCase{Writer: in.targetLabel(), Method: http.MethodDelete, Path: path, Key: key, Prefer: firstPref, Status: http.StatusNoContent, Negotiated: true},
				fAns, fTE, fWin, wantRecipients)
			if aCnt["events"] != bCnt["events"]+1 {
				t.Error("fresh 204 did not append exactly one follower event")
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
			if err := recoveryCheckStoredAnswer(stored, key, firstPref, fAns); err != nil {
				t.Errorf("fresh 204 (%s) stored row: %v", firstPref, err)
			}
			metadata, err := decodeStrictJSON(stored.Recipients)
			if err != nil {
				t.Fatal(err)
			}
			if err := validateWriteRecipients(metadata, wantRecipients, nil); err != nil {
				t.Error(err)
			}
			for _, retryPref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferMin, idRefRecoveryPreferRecip} {
				label := "r-fresh-204/" + firstPref + "/retry-" + retryPref
				rb := recoveryOpenWindow(t, dbStack, owed, "before "+label)
				rHdr := recoveryHeaders(in, false, key, retryPref, "rec-r-fresh-204-rep-"+firstPref+"-"+retryPref)
				rAns, rTE, rWin := recoverySend(t, client, in.URL, http.MethodDelete, path, "", rHdr)
				ra := recoveryCaptureEffects(t, dbStack, "after "+label)
				recoveryAssertNoEffect(t, label, rb, ra)
				comp, err := recoveryCheckStoredReplay("r-fresh-204/"+firstPref+"/retry-"+retryPref, stored, fAns, key, retryPref, rAns, rTE, rWin)
				if err != nil || !comp.Equal {
					t.Errorf("r-fresh-204/%s/retry-%s mismatch: err=%v diffs=%v", firstPref, retryPref, err, comp.Differences)
				}
				if firstPref == idRefRecoveryPreferNone && retryPref == idRefRecoveryPreferRecip {
					negSample.ready, negSample.stored, negSample.first, negSample.key, negSample.prefer, negSample.ans, negSample.te, negSample.win = true, stored, fAns, key, retryPref, rAns, rTE, rWin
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
			eventsBefore := recoveryEventHead(t, pool)
			fHdr := recoveryHeaders(in, false, key, firstPref, "rec-r-fresh-arr-"+firstPref)
			fAns, fTE, fWin := recoverySend(t, client, in.URL, http.MethodPost, arrPath, "", fHdr)
			aCnt := recoveryCountTables(t, pool)
			if fAns.status != http.StatusOK || aCnt["request_keys"] != bCnt["request_keys"]+1 {
				t.Fatalf("fresh array (%s) unexpected: status=%d before=%v after=%v", firstPref, fAns.status, bCnt, aCnt)
			}
			wantRecipients := recoveryExpectedRecipients(t, pool, eventsBefore, "")
			recoveryAssertInitialArray(t, pool, recoveryHeaderCase{Writer: in.targetLabel(), Method: http.MethodPost, Path: arrPath, Key: key, Prefer: firstPref, Status: http.StatusOK, Negotiated: true},
				fAns, fTE, fWin, wantRecipients)
			recordExchange(recoveryRequestRecord{
				Label: "r-fresh-array/" + firstPref + "/write", Phase: "fresh-write", Method: http.MethodPost, Path: arrPath,
				IdempotencyKey: key, PreferMode: firstPref, Status: fAns.status, BodyLen: len(fAns.body),
				BodyTrailingLF: bytes.HasSuffix(fAns.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(fAns.body),
				KeyEchoHeader: fAns.header.Get(contracts.IdempotencyKeyHeader), PrefApplied: fAns.header.Get("Preference-Applied"),
				Vary: fAns.header.Values("Vary"), CountsBefore: bCnt, CountsAfter: aCnt,
			}, fHdr, "", fAns, fWin)

			login := famKeyedKeyLogin(t, pool, key)
			stored := recoveryReadStoredKey(t, pool, login, key)
			if err := recoveryCheckStoredAnswer(stored, key, firstPref, fAns); err != nil {
				t.Errorf("fresh array (%s) stored row: %v", firstPref, err)
			}
			metadata, err := decodeStrictJSON(stored.Recipients)
			if err != nil {
				t.Fatal(err)
			}
			if err := validateWriteRecipients(metadata, wantRecipients, nil); err != nil {
				t.Error(err)
			}
			for _, retryPref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferMin, idRefRecoveryPreferRecip} {
				label := "r-fresh-array/" + firstPref + "/retry-" + retryPref
				rb := recoveryOpenWindow(t, dbStack, owed, "before "+label)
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
			warnEvents := recoveryEventHead(t, pool)
			bCnt := recoveryCountTables(t, pool)
			ans, te, win, createdKey := recoveryCreateIssue(t, client, in.URL, in, idRefRecoveryProject, idRefRecoveryRLoneCRTitle, "", []string{rLoneCRLabel}, warnKey, idRefRecoveryPreferNone, ua)
			aCnt := recoveryCountTables(t, pool)
			if aCnt["issues"] != bCnt["issues"]+1 || aCnt["request_keys"] != bCnt["request_keys"]+1 {
				t.Fatalf("fresh lone-CR write counts unexpected: before=%v after=%v", bCnt, aCnt)
			}
			recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
				Label: "r-fresh-lone-cr", Writer: in.targetLabel(), Method: http.MethodPost, Path: "/api/v1/issues", Key: warnKey,
				Status: http.StatusCreated, EventsBefore: warnEvents, Events: []string{"issue.created"}, Answer: ans, TE: te, Window: win,
			}, recoveryIssueAnswerWant(t, pool, in.targetLabel(), idRefRecoveryProject, idRefRecoveryRLoneCRTitle))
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
			reqBody := recoveryIssueRequestBody(t, idRefRecoveryProject, idRefRecoveryRLoneCRTitle, "", []string{rLoneCRLabel})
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
					resumeBefore := recoveryOpenWindow(t, dbStack, owed, "before "+seed.ID+"/resume")
					bCnt := resumeBefore.Counts
					resumeAfter := recoveryEventHead(t, pool)
					resHdr := recoveryHeaders(in, seed.UseAgentToken, seed.Key, idRefRecoveryPreferNone, "rec-r-resume-"+seed.ID)
					resGuard := beginTableGuard(t, pool, slices.Concat(recoveryStatusChangeTables, recoveryStatusChangeWrites)...)
					resAns, resTE, resWin := recoverySend(t, client, in.URL, seed.Method, seed.Path, seed.Body, resHdr)
					resumeAfterState := recoveryCaptureEffects(t, dbStack, "after "+seed.ID+"/resume")
					resGuard.endTableGuard(t, seed.ID+" resume on "+in.targetLabel())
					aCnt := resumeAfterState.Counts
					for rowKey, old := range resumeBefore.Snap.Rows["request_key_steps"].Rows {
						got, exists := resumeAfterState.Snap.Rows["request_key_steps"].Rows[rowKey]
						wantJSON, _ := json.Marshal(old)
						gotJSON, _ := json.Marshal(got)
						if !exists || !bytes.Equal(wantJSON, gotJSON) {
							t.Error("resume rewrote an existing step row")
						}
					}
					if err := recoveryCheckStatusEffects(bCnt, aCnt, true); err != nil {
						t.Error(err)
					}
					if resAns.status != http.StatusOK {
						t.Fatalf("%s resume on %s: status=%d body=%s", seed.ID, in.targetLabel(), resAns.status, string(resAns.body))
					}
					if res, err := recoveryCheckAnswerHeaders(recoveryHeaderCase{Writer: in.targetLabel(), Method: seed.Method, Path: seed.Path, Key: seed.Key, Status: http.StatusOK}, resAns, resTE, resWin); err != nil || !res.Equal {
						t.Errorf("%s resumed answer status or headers: err=%v differences=%v", seed.ID, err, res.Differences)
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
					recoveryAssertStatusOutcome(t, pool, seed, resAns, resumeAfter)
					afterStored := recoveryReadStoredKey(t, pool, seed.Login, seed.Key)
					if afterStored.Attempt != seed.Stored.Attempt+1 || afterStored.Digest != seed.Stored.Digest || afterStored.Method != seed.Method || afterStored.Path != seed.Path {
						t.Error("resume changed key identity or did not take exactly one new attempt")
					}
					recordExchange(recoveryRequestRecord{
						Label: seed.ID + "/resume", Phase: "resumed-status-change", Method: seed.Method, Path: seed.Path,
						IdempotencyKey: seed.Key, PreferMode: idRefRecoveryPreferNone, Status: resAns.status, BodyLen: len(resAns.body),
						BodyTrailingLF: bytes.HasSuffix(resAns.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(resAns.body),
						KeyEchoHeader: resAns.header.Get(contracts.IdempotencyKeyHeader),
						CountsBefore:  bCnt, CountsAfter: aCnt,
					}, resHdr, seed.Body, resAns, resWin)

					finishedStored := recoveryReadStoredKey(t, pool, seed.Login, seed.Key)
					if err := recoveryCheckStoredAnswer(finishedStored, seed.Key, idRefRecoveryPreferNone, resAns); err != nil {
						t.Errorf("%s stored row after resume: %v", seed.ID, err)
					}
					for _, pref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip, idRefRecoveryPreferMin} {
						label := seed.ID + "/post-resume-replay/" + pref
						rb := recoveryOpenWindow(t, dbStack, owed, "before "+label)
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
					rb := recoveryOpenWindow(t, dbStack, owed, "before "+label)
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
						refTE := seed.HReferenceTE
						comp := compareIdentifierAnswers(
							identifierObservedAnswer{Method: seed.Method, Status: seed.HReference.status, Header: refHeaders, TransferEncoding: refTE, Body: seed.HReference.body, Window: seed.HReferenceWindow},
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
	recording.mu.Lock()
	defer recording.mu.Unlock()
	required := []string{"rec-r-read-legacy-issue", "rec-r-read-legacy-artifact"}
	for _, seed := range allSeeds {
		if seed.ExpectStatusChange {
			continue
		}
		found := false
		for _, raw := range recording.raw {
			if raw.TargetRole == seed.WriterRole && raw.RequestHeaders.Get(contracts.IdempotencyKeyHeader) == seed.Key &&
				raw.ResponseStatus == seed.FirstAnswer.status && raw.ResponseBodySHA == recoverySHA256Bytes(seed.FirstAnswer.body) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("original %s answer is not retained", seed.ID)
		}
		if seed.UseHReference {
			required = append(required, "rec-h-ref-"+seed.ID)
		}
	}
	if err := recoveryCheckCaptureBindings(report.Records, recording.raw, required); err != nil {
		t.Error(err)
	}
	report.RawBindingsComplete = !t.Failed()
}
