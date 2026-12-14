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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	WarningCommit           string                  `json:"warning_commit"`
	HeadCommit              string                  `json:"head_commit"`
	VersionsExitCode        int                     `json:"versions_exit_code"`
	VersionsOutputSHA256    string                  `json:"versions_output_sha256"`
	HealthzCommit           string                  `json:"healthz_commit"`
	HealthzSchemaVersion    int64                   `json:"healthz_schema_version"`
	SidecarStarts           int                     `json:"sidecar_starts"`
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
			res, err := recoveryCheckRunAnswerHeaders(c.writer, http.MethodPost, c.path, "control-key", c.status, c.answer, nil, win)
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
		for _, name := range []string{"wrong-link", "generic-link", "missing-link", "missing-deprecation", "missing-content-type", "wrong-key", "replay-marker", "preference-applied", "private-header", "wrong-status"} {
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
			{"object", map[string]any{"key": "RCV-4", "title": "Control", "blocked_by": []any{}, "needs": []any{}, "advice": map[string]any{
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
}

type recoveryRecordingTransport struct {
	base   *http.Transport
	mu     sync.Mutex
	role   string
	phase  string
	banner string
	raw    []recoveryRawCapture
}

func (r *recoveryRecordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now().UTC().Add(-100 * time.Millisecond)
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
		WindowStart: start, WindowEnd: time.Now().UTC().Add(100 * time.Millisecond),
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
	decoded, err := decodeStrictJSON(body)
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
	if !bytes.HasSuffix(body, []byte{'\n'}) {
		return errors.New("empty envelope must end with LF")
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
	decoded, err := decodeStrictJSON(body)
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
	if !bytes.HasSuffix(body, []byte{'\n'}) {
		return errors.New("status answer must end with LF")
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
	// No listener serves this pod's default Envoy address, so owner-topic audiences are unknown.
	want.Known = len(want.EventIDs) == 0
	if follower != "" {
		want.Items = append(want.Items, expectedRecipientItem{Kind: "session", ID: follower, State: "routed"})
	}
	return want
}

func recoveryAssertInitial204(t *testing.T, answer httpAnswer, key, prefer string, want expectedWriteRecipients) {
	t.Helper()
	if answer.header.Get(contracts.IdempotencyKeyHeader) != key || answer.header.Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Error("initial 204 has wrong key echo or unexpected replay marker")
	}
	if recoveryWantsEnvelope(prefer) {
		if answer.status != http.StatusOK || answer.header.Get("Preference-Applied") != wbRecipientPreference || answer.header.Get("Content-Type") != "application/json" {
			t.Error("initial preferred 204 has wrong status, content type or preference")
		}
		if err := recoveryCheckEmptyEnvelope(answer.body, want); err != nil {
			t.Error(err)
		}
	} else if answer.status != http.StatusNoContent || len(answer.body) != 0 || answer.header.Get("Content-Type") != "" || answer.header.Get("Preference-Applied") != "" {
		t.Error("initial bare 204 has wrong status, body, content type or preference")
	}
	var vary []string
	for _, line := range answer.header.Values("Vary") {
		vary = append(vary, strings.Split(line, ",")...)
	}
	if !slices.ContainsFunc(vary, func(v string) bool { return strings.TrimSpace(v) == "Prefer" }) {
		t.Error("initial 204 does not vary on Prefer")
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

func recoveryAssertInitialArray(t *testing.T, pool *pgxpool.Pool, answer httpAnswer, key, prefer string, want expectedWriteRecipients) {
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
	if answer.status != http.StatusOK || answer.header.Get("Content-Type") != "application/json" ||
		answer.header.Get(contracts.IdempotencyKeyHeader) != key || answer.header.Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Error("initial array has wrong status, content type or key headers")
	}
	if recoveryWantsEnvelope(prefer) {
		decoded, err := decodeStrictJSON(answer.body)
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
		if answer.header.Get("Preference-Applied") != wbRecipientPreference || !bytes.HasSuffix(answer.body, []byte{'\n'}) {
			t.Error("array envelope has wrong preference or newline")
		}
	} else if !bytes.Equal(answer.body, append(wantValue, '\n')) || answer.header.Get("Preference-Applied") != "" {
		t.Error("initial bare array differs from source-row projection or newline contract")
	}
}

// idRefRecoveryV1Deprecation is the Deprecation the router sets on every /api/v1 answer, its
// apiV1DeprecatedAt (internal/dispatch/routes/router.go), one instant at W, R and H.
var idRefRecoveryV1Deprecation = "@" + strconv.FormatInt(time.Date(2026, time.November, 28, 0, 0, 0, 0, time.UTC).Unix(), 10)

// recoveryV1Successors is the Successor the route table names for each /api/v1 route the exercise
// writes through (internal/dispatch/api/route_api_v1_*.go), the same at W, R and H.
var recoveryV1Successors = map[string]string{
	"POST /api/v1/issues":                     "/issues",
	"POST /api/v1/issues/{key}/artifacts":     "/issues/{key}/artifacts",
	"POST /api/v1/issues/{key}/comments":      "/issues/{key}/comments",
	"PATCH /api/v1/comments/{id}":             "/comments/{id}",
	"POST /api/v1/issues/{key}/status-change": "/issues/{key}",
}

// recoveryV1SuccessorLink is the Link linkSuccessor writes on a successful answer to method and
// path (internal/dispatch/api/v1_successor.go): the route's successor, each wildcard filled with
// the request's own path value escaped as a path segment.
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

// recoveryExpectedRunHeaders is every header but Date and the framing (recoveryReferenceFraming)
// that a keyed /api/v1 write answers with a JSON object when its request runs the handler, as a
// first answer or a resumed one: the router's Deprecation, the successor's Link, the compression
// layer's nosniff, the key named back and no replay marker. An object answer negotiates nothing,
// whatever the request preferred, so it carries no Preference-Applied and no Prefer in Vary
// (internal/dispatch/api/write_recipients.go writeJSON). W sends the Vary lines the outer layers
// added as they stand; H and R deliver a keyed answer's Vary as one line (deliverWriteAnswer).
func recoveryExpectedRunHeaders(writer, method, path, key string) (http.Header, error) {
	link, err := recoveryV1SuccessorLink(method, path)
	if err != nil {
		return nil, err
	}
	headers := http.Header{
		"Content-Type":                 {"application/json"},
		"Deprecation":                  {idRefRecoveryV1Deprecation},
		"Link":                         {link},
		"Vary":                         {"Accept-Encoding, Dispatch-Trees"},
		"X-Content-Type-Options":       {"nosniff"},
		contracts.IdempotencyKeyHeader: {key},
	}
	if writer == "W" {
		headers["Vary"] = []string{"Accept-Encoding", "Dispatch-Trees"}
	}
	return headers, nil
}

// recoveryCheckRunAnswerHeaders judges the status and every header of a keyed write's answer that
// ran its handler against recoveryExpectedRunHeaders, framed from the request window, the status
// and the body size. Both sides hold the answer's own body: the member oracles judge it.
func recoveryCheckRunAnswerHeaders(writer, method, path, key string, wantStatus int, got httpAnswer, gotTE []string, window identifierTimeWindow) (identifierComparisonResult, error) {
	want, err := recoveryExpectedRunHeaders(writer, method, path, key)
	if err != nil {
		return identifierComparisonResult{}, err
	}
	wantTE := recoveryReferenceFraming(wantStatus, got.body, want, window)
	return compareIdentifierAnswers(
		identifierObservedAnswer{Method: method, Status: wantStatus, Header: want, TransferEncoding: wantTE, Body: got.body, Window: window},
		identifierObservedAnswer{Method: method, Status: got.status, Header: got.header, TransferEncoding: gotTE, Body: got.body, Window: window},
		identifierComparisonConfig{Mode: compareBToH},
	), nil
}

// recoveryCheckObjectAnswer judges a JSON object answer member by member against want, its members
// as derived from what the write stored, and recipients, the audience derived from the events the
// write appended, nil for a writer whose answer names none: no member may differ, be missing or go
// unexplained, and the body ends with LF.
func recoveryCheckObjectAnswer(body []byte, want map[string]any, recipients *expectedWriteRecipients) error {
	decoded, err := decodeStrictJSON(body)
	if err != nil {
		return err
	}
	got, ok := decoded.(map[string]any)
	if !ok {
		return errors.New("answer is not a JSON object")
	}
	if !bytes.HasSuffix(body, []byte{'\n'}) {
		return errors.New("answer must end with LF")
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

// recoveryDifferingPath is the first path under path at which got differs from want, both decoded
// JSON, named by members and indexes alone: a failure says where an answer differs without
// printing what it holds, which may be a side token.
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

// recoveryFirstWrite is a keyed write whose first answer the exercise judges: its writer, its
// request, the event head read before it ran (for a writer that names its audience) and its answer
// as recoverySend observed it.
type recoveryFirstWrite struct {
	Label        string
	Writer       string
	Method       string
	Path         string
	Key          string
	Status       int
	EventsBefore int64
	Answer       httpAnswer
	TE           []string
	Window       identifierTimeWindow
}

// recoveryAssertFirstAnswer judges a first answer's status and headers, and its members against
// want; H and R name the audience its events reach, read from the database, where W names none.
func recoveryAssertFirstAnswer(t *testing.T, pool *pgxpool.Pool, write recoveryFirstWrite, want map[string]any) {
	t.Helper()
	res, err := recoveryCheckRunAnswerHeaders(write.Writer, write.Method, write.Path, write.Key, write.Status, write.Answer, write.TE, write.Window)
	if err != nil || !res.Equal {
		t.Errorf("%s first answer status or headers: err=%v differences=%v", write.Label, err, res.Differences)
	}
	var recipients *expectedWriteRecipients
	if write.Writer != "W" {
		audience := recoveryExpectedRecipients(t, pool, write.EventsBefore, "")
		recipients = &audience
	}
	if err := recoveryCheckObjectAnswer(write.Answer.body, want, recipients); err != nil {
		t.Errorf("%s first answer members: %v", write.Label, err)
	}
}

// recoveryTime is a stored instant as an answer writes it, and recoveryTimePtr a nullable one.
func recoveryTime(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}

func recoveryTimePtr(at *time.Time) any {
	if at == nil {
		return nil
	}
	return recoveryTime(*at)
}

// recoveryPersonAdvice is the advice a person's write answers (internal/dispatch/api/write_advice.go
// adviseWrite): the issue's status, with no writes and no open asks of a calling session.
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

// recoveryDecisionBlocks is a document write's decision_blocks for markdown, the version it stored
// (internal/dispatch/api/write_advice.go documentBlocksOf): a document with no typed block opening
// holds no ask block and no unparsed opener, the one count this oracle derives.
func recoveryDecisionBlocks(t *testing.T, markdown string) int {
	t.Helper()
	if strings.Contains(markdown, ":::") {
		t.Fatal("a stored document holds a typed block opening, whose blocks this oracle does not count")
	}
	return 0
}

// recoveryIssueAnswerWant is an issue create's answer as the rows the create stored give it: the
// one root issue of project titled title, as loadIssue reads it once the create's event is appended
// (internal/dispatch/api/issue_queries.go issueRowSelect), and a person's advice, whose
// decision_blocks counts the spec's blocks and whose suggestions are the related_checks row the
// create recorded, beside the near_copy_checks row of a gate that passed, which names nothing. H
// and R answer the issue's needs, the same list as blocked_by; W has no such member.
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
	// No other check is derivable: a related item carries a search snippet, and a forced or nudged
	// near copy a snippet and shared terms, that no stored row holds.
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
	}
	return want
}

// recoveryUploadAnswerWant is an upload's answer as the rows it stored give it: the one document of
// issueKey named name, as loadArtifact reads it (docs.ArtifactColumns, versionColumns), the version
// the upload wrote, and a person's advice, whose decision_blocks counts that version's blocks. A new
// document has no approval to supersede, no approval request to move and no delete mark, so the
// answer holds neither approval report and, on H and R, no deleted_at or deleted_by.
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

// recoveryCommentAnswerWant is a comment write's answer as the row it left gives it: the one comment
// of issueKey holding body, as scanComment and hydrateWrittenComment read it
// (internal/dispatch/api/comment_queries.go), a root comment with no anchor, mention, delivery
// attempt or replied block, beside a person's advice for a create; an edit answers no advice.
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

var recoveryEffectTables = []string{"artifacts", "artifact_versions", "comments", "asks", "ask_followers", "architecture_sources"}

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
	// W kept no outer-middleware headers, so its first delivery binds the ones absent from its row.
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
	// A /api/v1 replay runs no handler but records the stored successor values again, so linkSuccessor
	// links what the first answer linked, not the router fallback a later build's stored headers copied.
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

// The keyed issue creates are titled with words no other item of the project holds, so each one's
// related-item check picks no term and relates nothing (internal/dispatch/api/related_terms.go
// drops a word no other item holds): a related item carries a search snippet that no stored row
// holds, which the first-answer oracle could not derive (recoveryIssueAnswerWant).
const (
	idRefRecoveryWObjectTitle    = "Quorvex Zemblan"
	idRefRecoveryHObjectTitle    = "Pruxtal Vondrake"
	idRefRecoveryHPreferredTitle = "Gristhel Omvarra"
	idRefRecoveryRFreshTitle     = "Trevique Snalbor"
	idRefRecoveryRLoneCRTitle    = "Yorvald Kemplisk"
)

// recoveryIssueRequestBody is the body of each issue create of the exercise. Its spec repeats the
// title, so it holds no word the title does not.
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
		StatusStart:        start,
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
	if err := os.MkdirAll(in.EvidenceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	recoveryEvidenceDirectories.Store(pool, in.EvidenceDir)
	t.Cleanup(func() { recoveryEvidenceDirectories.Delete(pool) })
	// W, H and the image each skip a duty pass whose lease another session holds, so holding the
	// leases keeps their background passes out of every before/after effect snapshot.
	dbStack := &identifierRoleStack{Role: in.targetLabel(), DatabaseURL: dbURL, Pool: pool, Rig: &identifierSharedRig{}, natsDisabled: true}
	dbStack.holdIdleDuties(t)

	recording := &recoveryRecordingTransport{base: &http.Transport{DisableCompression: true}, role: "W", phase: "seed", banner: in.Banner}
	client := &http.Client{
		Transport:     recording,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	t.Cleanup(recording.base.CloseIdleConnections)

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
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, wUpLogin, wUpKey, true),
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
			RowDigestBefore:  famKeyedKeyRowDigest(t, pool, wCmtLogin, wCmtKey, true),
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
		recording.target("H", "seed-and-reference")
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
		hObjectTitles := map[string]string{idRefRecoveryPreferNone: idRefRecoveryHObjectTitle, idRefRecoveryPreferRecip: idRefRecoveryHPreferredTitle}
		for _, pref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip} {
			key := "rec-h-object-" + pref
			title := hObjectTitles[pref]
			eventsBefore := recoveryEventHead(t, pool)
			ans, te, win, issueKey := recoveryCreateIssue(t, client, hProc.url(""), in, idRefRecoveryProject, title, "", []string{"clean-" + pref}, key, pref, "rec-h-obj-"+pref)
			recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
				Label: "h-object-" + pref, Writer: "H", Method: http.MethodPost, Path: "/api/v1/issues", Key: key,
				Status: http.StatusCreated, EventsBefore: eventsBefore, Answer: ans, TE: te, Window: win,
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
			eventsBefore := recoveryEventHead(t, pool)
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
			if stored.CanonicalHeader != "" || stored.Status == nil || *stored.Status != http.StatusNoContent || len(stored.Response) != 0 || stored.Recipients == nil {
				t.Fatalf("H 204 (%s) is not a bare stored 204 with private recipient metadata", pref)
			}
			wantRecipients := recoveryExpectedRecipients(t, pool, eventsBefore, sess)
			recoveryAssertInitial204(t, ans, key, pref, wantRecipients)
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
				RowDigestBefore: famKeyedKeyRowDigest(t, pool, login, key, true),
			})
		}

		hArrPath := "/api/v1/projects/" + idRefRecoveryProject + "/architecture-sources/sync"
		for _, pref := range []string{idRefRecoveryPreferNone, idRefRecoveryPreferRecip} {
			key := "rec-h-array-" + pref
			eventsBefore := recoveryEventHead(t, pool)
			ans, _, _ := recoverySend(t, client, hProc.url(""), http.MethodPost, hArrPath, "",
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
			recoveryAssertInitialArray(t, pool, ans, key, pref, wantRecipients)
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
				RowDigestBefore: famKeyedKeyRowDigest(t, pool, login, key, true),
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
			Status: http.StatusCreated, EventsBefore: hUpEvents, Answer: hUpAns, TE: hUpTE, Window: hUpWin,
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
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, hUpLogin, hUpKey, true),
		})

		hCmtKey := "rec-h-recovery-comment"
		const hCmtText, hEditText = "H comment initial.", "H comment keyed edit."
		hCmtEvents := recoveryEventHead(t, pool)
		hCmtAns, hCmtTE, hCmtWin, hCmtID := recoveryCreateComment(t, client, hProc.url(""), in, hBaseIssue, hCmtText, hCmtKey, idRefRecoveryPreferNone, "rec-h-cmt")
		recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
			Label: "h-recovery-comment", Writer: "H", Method: http.MethodPost, Path: "/api/v1/issues/" + hBaseIssue + "/comments", Key: hCmtKey,
			Status: http.StatusCreated, EventsBefore: hCmtEvents, Answer: hCmtAns, TE: hCmtTE, Window: hCmtWin,
		}, recoveryCommentAnswerWant(t, pool, hBaseIssue, hCmtText, true))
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
			RowDigestBefore:  famKeyedKeyRowDigest(t, pool, hCmtLogin, hCmtKey, true),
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
			Status: http.StatusOK, EventsBefore: hEditEvents, Answer: hEditAns, TE: hEditTE, Window: hEditWin,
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
			RowDigestBefore:  famKeyedKeyRowDigest(t, pool, hEditLogin, hEditKey, true),
			CommentID:        hCmtID,
		})

		_, _, _, hFinParent := recoveryCreateIssue(t, client, hProc.url(""), in, idRefRecoveryProject, "H finished status-change parent", "", nil, "", idRefRecoveryPreferNone, "rec-h-fsc-p")
		_, _, _, hFinChild := recoveryCreateIssue(t, client, hProc.url(""), in, idRefRecoveryProject, "H finished status-change child", hFinParent, nil, "", idRefRecoveryPreferNone, "rec-h-fsc-c")
		hFinPath := "/api/v1/issues/" + hFinParent + "/status-change"
		hFinBody := recoveryJSON(t, map[string]any{"status": "in_progress", "include_children": true, "actor": map[string]string{"kind": "session", "id": idRefRecoverySession}})
		hFinKey := "rec-h-status-change-finished"
		hFinStart := recoveryReadStatusStart(t, pool, hFinParent, hFinChild)
		beforeFinished := recoveryCaptureEffects(t, dbStack, "before H finished status change")
		hFinAns, _, _ := recoverySend(t, client, hProc.url(""), http.MethodPost, hFinPath, hFinBody,
			recoveryHeaders(in, true, hFinKey, idRefRecoveryPreferNone, "rec-h-fsc"))
		if hFinAns.status != http.StatusOK {
			t.Fatalf("H finished status change: status=%d body=%s", hFinAns.status, string(hFinAns.body))
		}
		hFinLogin := famKeyedKeyLogin(t, pool, hFinKey)
		famKeyedRequireRecoveryNotNull(t, pool, "h-status-change-finished", hFinLogin, hFinKey)
		afterFinished := recoveryCaptureEffects(t, dbStack, "after H finished status change")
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
			RowDigestBefore: famKeyedKeyRowDigest(t, pool, hFinLogin, hFinKey, true),
			ParentKey:       hFinParent,
			ChildKey:        hFinChild,
			StatusStart:     hFinStart,
		})

		// Capture H's own replay of the clean recovery and re-read keys so R's replay is checked
		// byte-for-byte against the current-resource serialization of the migrated database.
		captureHRef := func(list []recoverySeededKey) {
			for i := range list {
				if !list[i].UseHReference {
					continue
				}
				beforeRef := recoveryCaptureEffects(t, dbStack, "before H reference "+list[i].ID)
				refAns, refTE, refWindow := recoverySend(t, client, hProc.url(""), list[i].Method, list[i].Path, list[i].Body,
					recoveryHeaders(in, list[i].UseAgentToken, list[i].Key, idRefRecoveryPreferNone, "rec-h-ref-"+list[i].ID))
				if list[i].Stored.Status == nil || refAns.status != *list[i].Stored.Status {
					t.Fatalf("H reference replay %s: status=%d want %v body=%s", list[i].ID, refAns.status, list[i].Stored.Status, string(refAns.body))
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
	}) {
		return
	}

	recording.target(in.targetLabel(), "recovery")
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
		freshEvents := recoveryEventHead(t, pool)
		before := recoveryCountTables(t, pool)
		freshObjAns, freshObjTE, freshObjWin, freshIssueKey := recoveryCreateIssue(t, client, in.URL, in, idRefRecoveryProject, idRefRecoveryRFreshTitle, "", []string{"plain-r"}, freshObjKey, idRefRecoveryPreferNone, "rec-r-fresh-obj")
		after := recoveryCountTables(t, pool)
		if after["issues"] != before["issues"]+1 || after["request_keys"] != before["request_keys"]+1 {
			t.Fatalf("fresh object write counts unexpected: before=%v after=%v", before, after)
		}
		recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
			Label: "r-fresh-object", Writer: in.targetLabel(), Method: http.MethodPost, Path: "/api/v1/issues", Key: freshObjKey,
			Status: http.StatusCreated, EventsBefore: freshEvents, Answer: freshObjAns, TE: freshObjTE, Window: freshObjWin,
		}, recoveryIssueAnswerWant(t, pool, in.targetLabel(), idRefRecoveryProject, idRefRecoveryRFreshTitle))
		freshObjLogin := famKeyedKeyLogin(t, pool, freshObjKey)
		freshObjStored := recoveryReadStoredKey(t, pool, freshObjLogin, freshObjKey)
		freshObjBody := recoveryIssueRequestBody(t, idRefRecoveryProject, idRefRecoveryRFreshTitle, "", []string{"plain-r"})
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
			eventsBefore := recoveryEventHead(t, pool)
			reqHdr := recoveryHeaders(in, false, "", pref, "rec-r-unkeyed-204-"+pref)
			uAns, _, uWin := recoverySend(t, client, in.URL, http.MethodPut, "/api/v1/asks/"+rAskID+"/followers/"+sess, "", reqHdr)
			aCnt := recoveryCountTables(t, pool)
			if aCnt["ask_followers"] != bCnt["ask_followers"]+1 || aCnt["request_keys"] != bCnt["request_keys"] || aCnt["events"] != bCnt["events"]+1 {
				t.Errorf("unkeyed 204 (%s) effects unexpected: before=%v after=%v", pref, bCnt, aCnt)
			}
			wantRecipients := recoveryExpectedRecipients(t, pool, eventsBefore, sess)
			recoveryAssertInitial204(t, uAns, "", pref, wantRecipients)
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
			fAns, _, fWin := recoverySend(t, client, in.URL, http.MethodDelete, path, "", fHdr)
			aCnt := recoveryCountTables(t, pool)
			if aCnt["ask_followers"] != bCnt["ask_followers"]-1 || aCnt["request_keys"] != bCnt["request_keys"]+1 {
				t.Fatalf("fresh 204 (%s) write counts unexpected: before=%v after=%v", firstPref, bCnt, aCnt)
			}
			wantRecipients := recoveryExpectedRecipients(t, pool, eventsBefore, sess)
			recoveryAssertInitial204(t, fAns, key, firstPref, wantRecipients)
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
			metadata, err := decodeStrictJSON(stored.Recipients)
			if err != nil {
				t.Fatal(err)
			}
			if err := validateWriteRecipients(metadata, wantRecipients, nil); err != nil {
				t.Error(err)
			}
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
			fAns, _, fWin := recoverySend(t, client, in.URL, http.MethodPost, arrPath, "", fHdr)
			aCnt := recoveryCountTables(t, pool)
			if fAns.status != http.StatusOK || aCnt["request_keys"] != bCnt["request_keys"]+1 {
				t.Fatalf("fresh array (%s) unexpected: status=%d before=%v after=%v", firstPref, fAns.status, bCnt, aCnt)
			}
			wantRecipients := recoveryExpectedRecipients(t, pool, eventsBefore, "")
			recoveryAssertInitialArray(t, pool, fAns, key, firstPref, wantRecipients)
			recordExchange(recoveryRequestRecord{
				Label: "r-fresh-array/" + firstPref + "/write", Phase: "fresh-write", Method: http.MethodPost, Path: arrPath,
				IdempotencyKey: key, PreferMode: firstPref, Status: fAns.status, BodyLen: len(fAns.body),
				BodyTrailingLF: bytes.HasSuffix(fAns.body, []byte{'\n'}), BodySHA256: recoverySHA256Bytes(fAns.body),
				KeyEchoHeader: fAns.header.Get(contracts.IdempotencyKeyHeader), PrefApplied: fAns.header.Get("Preference-Applied"),
				Vary: fAns.header.Values("Vary"), CountsBefore: bCnt, CountsAfter: aCnt,
			}, fHdr, "", fAns, fWin)

			login := famKeyedKeyLogin(t, pool, key)
			stored := recoveryReadStoredKey(t, pool, login, key)
			metadata, err := decodeStrictJSON(stored.Recipients)
			if err != nil {
				t.Fatal(err)
			}
			if err := validateWriteRecipients(metadata, wantRecipients, nil); err != nil {
				t.Error(err)
			}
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
			warnEvents := recoveryEventHead(t, pool)
			bCnt := recoveryCountTables(t, pool)
			ans, te, win, createdKey := recoveryCreateIssue(t, client, in.URL, in, idRefRecoveryProject, idRefRecoveryRLoneCRTitle, "", []string{rLoneCRLabel}, warnKey, idRefRecoveryPreferNone, ua)
			aCnt := recoveryCountTables(t, pool)
			if aCnt["issues"] != bCnt["issues"]+1 || aCnt["request_keys"] != bCnt["request_keys"]+1 {
				t.Fatalf("fresh lone-CR write counts unexpected: before=%v after=%v", bCnt, aCnt)
			}
			recoveryAssertFirstAnswer(t, pool, recoveryFirstWrite{
				Label: "r-fresh-lone-cr", Writer: in.targetLabel(), Method: http.MethodPost, Path: "/api/v1/issues", Key: warnKey,
				Status: http.StatusCreated, EventsBefore: warnEvents, Answer: ans, TE: te, Window: win,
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
					resumeBefore := recoveryCaptureEffects(t, dbStack, "before "+seed.ID+"/resume")
					bCnt := resumeBefore.Counts
					resumeAfter := recoveryEventHead(t, pool)
					resHdr := recoveryHeaders(in, seed.UseAgentToken, seed.Key, idRefRecoveryPreferNone, "rec-r-resume-"+seed.ID)
					resAns, resTE, resWin := recoverySend(t, client, in.URL, seed.Method, seed.Path, seed.Body, resHdr)
					resumeAfterState := recoveryCaptureEffects(t, dbStack, "after "+seed.ID+"/resume")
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
					if res, err := recoveryCheckRunAnswerHeaders(in.targetLabel(), seed.Method, seed.Path, seed.Key, http.StatusOK, resAns, resTE, resWin); err != nil || !res.Equal {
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
