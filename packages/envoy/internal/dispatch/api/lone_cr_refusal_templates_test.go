package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	heldLoneCRPlaceholder         = "a value that holds a lone carriage return"
	heldLoneCRPathPlaceholder     = "a path that holds a lone carriage return"
	heldLoneCRQuestionPlaceholder = "a question that holds a lone carriage return"
)

func digestSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func stringHoldsLoneCR(value string) bool {
	for i := range len(value) {
		if value[i] == '\r' && (i+1 == len(value) || value[i+1] != '\n') {
			return true
		}
	}
	return false
}

// assertNoLoneCRInResponse checks response body, decoded JSON error text and every header for any
// fragment of a lone-CR identifier without printing the leaked value in failure messages.
func assertNoLoneCRInResponse(t *testing.T, label string, headers http.Header, body []byte, sideA, sideB string) {
	t.Helper()
	checkText := func(surface, text string) {
		t.Helper()
		lower := strings.ToLower(text)
		if sideA != "" && strings.Contains(lower, strings.ToLower(sideA)) {
			t.Errorf("%s (%s): leaked side-a token (sha256=%s)", label, surface, digestSHA256([]byte(text)))
		}
		if sideB != "" && strings.Contains(lower, strings.ToLower(sideB)) {
			t.Errorf("%s (%s): leaked side-b token (sha256=%s)", label, surface, digestSHA256([]byte(text)))
		}
		if stringHoldsLoneCR(text) {
			t.Errorf("%s (%s): holds a raw lone CR (sha256=%s)", label, surface, digestSHA256([]byte(text)))
		}
		if strings.Contains(lower, "%0d") && !strings.Contains(lower, "%0d%0a") {
			t.Errorf("%s (%s): holds percent-encoded lone CR (sha256=%s)", label, surface, digestSHA256([]byte(text)))
		}
		if strings.Contains(lower, `\u000d`) {
			t.Errorf("%s (%s): holds unicode-escaped CR (sha256=%s)", label, surface, digestSHA256([]byte(text)))
		}
	}
	for name, values := range headers {
		for _, value := range values {
			checkText("header "+name, value)
		}
	}
	var parsed struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil {
		checkText("error", parsed.Error)
		if strings.Contains(parsed.Error, `\r`) && !strings.Contains(parsed.Error, `\r\n`) && !strings.Contains(parsed.Error, `\\r`) {
			t.Errorf("%s (error): holds escaped lone CR (sha256=%s)", label, digestSHA256([]byte(parsed.Error)))
		}
	} else {
		checkText("raw-body", string(body))
	}
}

func requestKeyRowDigest(t *testing.T, database *store.Store, login, key string) string {
	t.Helper()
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
	if err := database.Pool.QueryRow(context.Background(), `
		select request_digest, method, path, attempt, leased_at, status,
		       coalesce(headers::text, ''), response, coalesce(recovery::text, ''), committed_at, created_at
		from request_keys where login = $1 and idempotency_key = $2
	`, login, key).Scan(&digest, &method, &path, &attempt, &leasedAt, &status, &headers, &response, &recovery, &committedAt, &createdAt); err != nil {
		t.Fatalf("read request_keys row (%s, %s): %v", login, key, err)
	}
	h := sha256.New()
	write := func(part string) {
		fmt.Fprintf(h, "%d:%s|", len(part), part)
	}
	write(digest)
	write(method)
	write(path)
	write(strconv.Itoa(attempt))
	if leasedAt != nil {
		write(leasedAt.UTC().Format(time.RFC3339Nano))
	} else {
		write("<nil>")
	}
	if status != nil {
		write(strconv.Itoa(*status))
	} else {
		write("<nil>")
	}
	write(headers)
	h.Write(response)
	h.Write([]byte("|"))
	write(recovery)
	if committedAt != nil {
		write(committedAt.UTC().Format(time.RFC3339Nano))
	} else {
		write("<nil>")
	}
	write(createdAt.UTC().Format(time.RFC3339Nano))
	return hex.EncodeToString(h.Sum(nil))
}

func TestAKeyHeldForAPathWithALoneCRIsNamedWithoutItsPath(t *testing.T) {
	t.Parallel()
	const (
		sideA = "KEYPATHAA"
		sideB = "KEYPATHBB"
	)

	t.Run("KEY_REUSED", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name       string
			heldPath   string
			wantPath   string
			forbidLeak bool
		}{
			{
				name:       "lone-cr",
				heldPath:   "/api/v1/asks/ask-1/followers/" + sideA + "\r" + sideB,
				wantPath:   heldLoneCRPathPlaceholder,
				forbidLeak: true,
			},
			{
				name:     "crlf",
				heldPath: "/api/v1/asks/ask-1/followers/" + sideA + "\r\n" + sideB,
				wantPath: "/api/v1/asks/ask-1/followers/" + sideA + "\r\n" + sideB,
			},
			{
				name:     "ordinary",
				heldPath: "/api/v1/asks/ask-1/followers/clean-follower",
				wantPath: "/api/v1/asks/ask-1/followers/clean-follower",
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				createTestProject(t, handler, "KREU")
				key := "k-reused-" + row.name + "-" + uuid.NewString()[:8]
				seedExec(t, database, "held request key with path", `
					insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, headers, response)
					values ('alice', $1, repeat('a', 64), 'PUT', $2, null, 200, '{"Content-Type":["application/json"]}'::jsonb, '{"ok":true}'::bytea)
				`, key, row.heldPath)
				beforeRow := requestKeyRowDigest(t, database, "alice", key)

				response := keyedRequest(t, handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": "KREU", "title": "Clean issue", "force": true}, "alice", key)
				if response.Code != http.StatusUnprocessableEntity {
					t.Fatalf("status=%d, want 422", response.Code)
				}
				code, msg := refusalOf(t, response)
				if code != apicode.KeyReused.V1Name() {
					t.Fatalf("code=%q, want %s", code, apicode.KeyReused.V1Name())
				}
				if echoed := response.Header().Get(contracts.IdempotencyKeyHeader); echoed != key {
					t.Errorf("Idempotency-Key echo=%q, want %q", echoed, key)
				}
				wantMsg := fmt.Sprintf("%s %q was already used for PUT %s with different content; this request was not run: a changed request needs a new key",
					contracts.IdempotencyKeyHeader, key, row.wantPath)
				if msg != wantMsg {
					t.Errorf("KEY_REUSED message mismatch (got sha256=%s, want sha256=%s, holdsPlaceholder=%t)",
						digestSHA256([]byte(msg)), digestSHA256([]byte(wantMsg)), strings.Contains(msg, heldLoneCRPathPlaceholder))
				}
				if row.forbidLeak {
					assertNoLoneCRInResponse(t, "KEY_REUSED/"+row.name, response.Header(), response.Body.Bytes(), sideA, sideB)
				}
				if afterRow := requestKeyRowDigest(t, database, "alice", key); afterRow != beforeRow {
					t.Errorf("request_keys row changed: before=%s after=%s", beforeRow, afterRow)
				}
			})
		}
	})

	t.Run("KEY_COMMITTED", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name       string
			thing      string
			escaped    string
			wantPath   string
			forbidLeak bool
		}{
			{
				name:       "lone-cr",
				thing:      sideA + "\r" + sideB,
				escaped:    sideA + "%0D" + sideB,
				wantPath:   heldLoneCRPathPlaceholder,
				forbidLeak: true,
			},
			{
				name:     "crlf",
				thing:    sideA + "\r\n" + sideB,
				escaped:  sideA + "%0D%0A" + sideB,
				wantPath: "/test/" + sideA + "\r\n" + sideB + "/writes",
			},
			{
				name:     "ordinary",
				thing:    "clean-thing",
				escaped:  "clean-thing",
				wantPath: "/test/clean-thing/writes",
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				rig := newKeyedRigAt(t, keyedRigPattern, answerRun)
				key := "k-committed-" + row.name + "-" + uuid.NewString()[:8]
				target := "/test/" + row.escaped + "/writes"
				bodyBytes := []byte(`{"n":1}`)
				digestReq := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(bodyBytes))
				digestReq.Header.Set("Content-Type", "application/json")
				digestReq.SetPathValue("thing", row.thing)
				digest := requestDigestOf(t, digestReq, keyedRigPattern)
				decodedPath := "/test/" + row.thing + "/writes"

				seedExec(t, rig.database, "committed request key with path", `
					insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, committed_at)
					values ('alice', $1, $2, 'POST', $3, now() - interval '2 minutes', null, now() - interval '2 minutes')
				`, key, digest, decodedPath)
				beforeRow := requestKeyRowDigest(t, rig.database, "alice", key)

				req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(bodyBytes))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Dispatch-User", "alice")
				req.Header.Set(contracts.IdempotencyKeyHeader, key)
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, req)

				if response.Code != http.StatusConflict {
					t.Fatalf("status=%d, want 409", response.Code)
				}
				code, msg := refusalOf(t, response)
				if code != apicode.KeyCommitted.V1Name() {
					t.Fatalf("code=%q, want %s", code, apicode.KeyCommitted.V1Name())
				}
				if echoed := response.Header().Get(contracts.IdempotencyKeyHeader); echoed != key {
					t.Errorf("Idempotency-Key echo=%q, want %q", echoed, key)
				}
				wantMsg := fmt.Sprintf("the write under %s %q (POST %s) landed, but Dispatch lost its answer, so it is not run again and has no answer to replay: read what it wrote",
					contracts.IdempotencyKeyHeader, key, row.wantPath)
				if msg != wantMsg {
					t.Errorf("KEY_COMMITTED message mismatch (got sha256=%s, want sha256=%s, holdsPlaceholder=%t)",
						digestSHA256([]byte(msg)), digestSHA256([]byte(wantMsg)), strings.Contains(msg, heldLoneCRPathPlaceholder))
				}
				if row.forbidLeak {
					assertNoLoneCRInResponse(t, "KEY_COMMITTED/"+row.name, response.Header(), response.Body.Bytes(), sideA, sideB)
				}
				if afterRow := requestKeyRowDigest(t, rig.database, "alice", key); afterRow != beforeRow {
					t.Errorf("request_keys row changed: before=%s after=%s", beforeRow, afterRow)
				}
			})
		}
	})
}

type slotForm struct {
	name   string
	sep    string
	loneCR bool
}

var fourSlotForms = []slotForm{
	{name: "lone-cr", sep: "\r", loneCR: true},
	{name: "crlf", sep: "\r\n"},
	{name: "backslash-r", sep: `\r`},
	{name: "ordinary", sep: "-"},
}

// assertFreshSlotBehavior verifies that lone CR replaces the identifier slot with
// heldLoneCRPlaceholder (with no value leak), while CRLF, literal backslash-r and ordinary keep
// the value printed verbatim (both raw %s and quoted %q forms).
func assertFreshSlotBehavior(t *testing.T, label string, form slotForm, resp *httptest.ResponseRecorder, wantStatus int, wantCode, sideA, sideB, value string, quoted bool) {
	t.Helper()
	if resp.Code != wantStatus {
		t.Fatalf("%s/%s: status=%d, want %d", label, form.name, resp.Code, wantStatus)
	}
	code, msg := refusalOf(t, resp)
	if code != wantCode {
		t.Fatalf("%s/%s: code=%q, want %q", label, form.name, code, wantCode)
	}
	if form.loneCR {
		wantSlot := heldLoneCRPlaceholder
		if quoted {
			wantSlot = strconv.Quote(heldLoneCRPlaceholder)
		}
		if !strings.Contains(msg, wantSlot) {
			t.Errorf("%s/%s: error missing placeholder (quoted=%t, sha256=%s)", label, form.name, quoted, digestSHA256([]byte(msg)))
		}
		assertNoLoneCRInResponse(t, label+"/"+form.name, resp.Header(), resp.Body.Bytes(), sideA, sideB)
		return
	}
	wantSlot := value
	if quoted {
		wantSlot = strconv.Quote(value)
	}
	if !strings.Contains(msg, wantSlot) {
		t.Errorf("%s/%s: control error missing exact slot (quoted=%t, sha256=%s)", label, form.name, quoted, digestSHA256([]byte(msg)))
	}
	if strings.Contains(msg, heldLoneCRPlaceholder) {
		t.Errorf("%s/%s: control error unexpectedly contains placeholder", label, form.name)
	}
}

func TestARefusalThatPrintsAnIdentifierHoldsNoLoneCRValue(t *testing.T) {
	t.Parallel()
	const (
		sideA = "TMPLAA"
		sideB = "TMPLBB"
	)

	// T8: ARTIFACT_KIND_MISMATCH (stored slot 3 %s name via slug collision with clean request name).
	t.Run("T8-stored-name", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T8P", "T8 issue", "# Spec\n")
				storedName := sideA + form.sep + sideB + ".png"
				seedExec(t, database, "image artifact", `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, $2, 'T8P', 't8-slot-png', $3, 'image', '{"kind":"user","id":"alice"}'::jsonb)
				`, uuid.NewString(), issue.Key, storedName)
				resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
					map[string]any{"name": "t8-slot-png", "content": "# Doc\n"}, "alice")
				assertFreshSlotBehavior(t, "T8", form, resp, http.StatusBadRequest, apicode.ArtifactKindMismatch.V1Name(), sideA, sideB, storedName, false)
			})
		}
	})

	// T9: ARTIFACT_INPUT (stored slot 3 %s name via blank JSON upload hitting existing slug).
	t.Run("T9-stored-name", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T9P", "T9 issue", "# Spec\n")
				storedName := sideA + form.sep + sideB + ".md"
				id := uuid.NewString()
				seedExec(t, database, "doc artifact", `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, $2, 'T9P', 't9-slot-md', $3, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
				`, id, issue.Key, storedName)
				seedExec(t, database, "doc version", `
					insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, '# Existing')
				`, id)
				resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
					map[string]any{"name": "t9-slot-md"}, "alice")
				assertFreshSlotBehavior(t, "T9", form, resp, http.StatusBadRequest, apicode.ArtifactInput.V1Name(), sideA, sideB, storedName, false)
			})
		}
	})

	// T12: ARTIFACT_NAME_TAKEN (stored slot 3 %s name via clean rename colliding on slug).
	t.Run("T12-stored-name", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T12P", "T12 issue", "# Spec\n")
				storedName := sideA + form.sep + sideB + ".md"
				heldID := uuid.NewString()
				seedExec(t, database, "held doc", `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, $2, 'T12P', 't12-held-md', $3, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
				`, heldID, issue.Key, storedName)
				seedExec(t, database, "held doc version", `
					insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, '# Held')
				`, heldID)
				other := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "other.md", "# Other\n")
				resp := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/artifacts/"+other.Artifact.ID,
					map[string]any{"name": "t12-held-md"}, "alice")
				assertFreshSlotBehavior(t, "T12", form, resp, http.StatusConflict, apicode.ArtifactNameTaken.V1Name(), sideA, sideB, storedName, false)
			})
		}
	})

	// T14: DELIVERY_SETTINGS_INPUT on PUT /api/v2/settings/delivery (OfINFRA979: unkeyed on both versions).
	t.Run("T14-unkeyed-delivery-settings", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				jobName := sideA + form.sep + sideB
				key := "t14-unkeyed-" + form.name
				resp := keyedRequest(t, handler, http.MethodPut, "/api/v2/settings/delivery", map[string]any{
					"deploy_repo":             "acme/widgets",
					"deploy_workflow_path":    ".github/workflows/deploy.yml",
					"pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
					"production_job_names":    []string{jobName, jobName},
					"population_authors":      []string{"alice"},
				}, "alice", key)
				if resp.Code != http.StatusBadRequest {
					t.Fatalf("T14/%s: status=%d, want 400", form.name, resp.Code)
				}
				code, msg := refusalOf(t, resp)
				if code != apicode.DeliverySettingsInput.Name() {
					t.Fatalf("T14/%s: code=%q, want %s", form.name, code, apicode.DeliverySettingsInput.Name())
				}
				if echoed := resp.Header().Get(contracts.IdempotencyKeyHeader); echoed != "" {
					t.Errorf("T14/%s: unkeyed route echoed Idempotency-Key %q", form.name, echoed)
				}
				if rows := countRequestKeys(t, database); rows != 0 {
					t.Errorf("T14/%s: unkeyed route stored %d request_keys rows", form.name, rows)
				}
				if form.loneCR {
					assertNoLoneCRInResponse(t, "T14/"+form.name, resp.Header(), resp.Body.Bytes(), sideA, sideB)
				} else if !strings.Contains(msg, strconv.Quote(jobName)) {
					t.Errorf("T14/%s: control error missing quoted job name (sha256=%s)", form.name, digestSHA256([]byte(msg)))
				}
			})
		}
	})

	// T15: RESULT_INPUT compatibility screenshot forms on v1 and v2 recording routes.
	t.Run("T15-screenshots", func(t *testing.T) {
		t.Parallel()
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			for _, form := range []struct {
				name   string
				shot   func(key string) string
				loneCR bool
			}{
				{name: "interior-lone-cr", shot: func(key string) string { return "dispatch://" + key + "/" + sideA + "\r" + sideB + "/shot" }, loneCR: true},
				{name: "leading-lone-cr", shot: func(key string) string { return "\rdispatch://" + key + "/artifact/" + sideA + sideB }, loneCR: true},
				{name: "crlf", shot: func(key string) string { return "dispatch://" + key + "/" + sideA + "\r\n" + sideB + "/shot" }},
				{name: "backslash-r", shot: func(key string) string { return "dispatch://" + key + "/" + sideA + `\r` + sideB + "/shot" }},
				{name: "ordinary", shot: func(key string) string { return "dispatch://" + key + "/artifact/missing-shot" }},
			} {
				t.Run(prefix+"-"+form.name, func(t *testing.T) {
					t.Parallel()
					handler, _ := newTestHandlerWithStore(t)
					key := createInteractionIssue(t, handler, "T15P", "T15 issue", "# Spec\n").Key
					uploadDocument(t, handler, "/api/v1/issues/"+key, "verification.md", twoChecks)
					shot := form.shot(key)
					body := resultBody("k1", "pass", headCommit, map[string]any{"screenshots": []string{shot}})
					delete(body, "role")
					resp := dispatchRequest(t, handler, http.MethodPost, prefix+"/issues/"+key+"/results", body, "alice")
					assertFreshSlotBehavior(t, "T15"+prefix, slotForm{name: form.name, loneCR: form.loneCR}, resp,
						http.StatusBadRequest, apicode.ResultInput.V1Name(), sideA, sideB, shot, true)
				})
			}
		}
	})

	// T16: SESSION_GROUP_NAME_IS_SESSION_TITLE (stored slot 2 %s session ID).
	t.Run("T16-stored-session", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				sessID := sideA + form.sep + sideB
				groupTitle := "clean-group-title"
				now := time.Now().UTC()
				seedExec(t, database, "delivery pull request", `
					insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, sessions)
					values ('acme/widgets', 1, 'PR 1', 'https://github.com/acme/widgets/pull/1', 'alice', $1, $1, $2)
				`, now, []string{sessID})
				seedExec(t, database, "session title", `
					insert into session_titles (session_id, title, titled_at) values ($1, $2, $3)
				`, sessID, groupTitle, now)
				resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/delivery/session-groups",
					map[string]any{"name": groupTitle, "sessions": []string{"other-clean-session"}}, "alice")
				assertFreshSlotBehavior(t, "T16", form, resp, http.StatusConflict, apicode.SessionGroupNameIsSessionTitle.V1Name(), sideA, sideB, sessID, false)
			})
		}
	})

	// T18: SESSION_IN_GROUP (stored slot 2 %q group name, clean request).
	t.Run("T18-stored-group-name", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				storedGroup := sideA + form.sep + sideB
				groupID := uuid.NewString()
				seedExec(t, database, "session group", `
					insert into delivery_session_groups (id, name, created_by, updated_by)
					values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, '{"kind":"user","id":"alice"}'::jsonb)
				`, groupID, storedGroup)
				seedExec(t, database, "session group member", `
					insert into delivery_session_group_members (session_id, group_id) values ('clean-member', $1::uuid)
				`, groupID)
				resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/delivery/session-groups",
					map[string]any{"name": "new-clean-group", "sessions": []string{"clean-member"}}, "alice")
				assertFreshSlotBehavior(t, "T18", form, resp, http.StatusConflict, apicode.SessionInGroup.V1Name(), sideA, sideB, storedGroup, true)
			})
		}
	})

	// T20: ARTIFACT_KIND_MISMATCH on rename (stored slot 2 %s name).
	t.Run("T20-rename-stored-name", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T20P", "T20 issue", "# Spec\n")
				storedName := sideA + form.sep + sideB + ".png"
				id := uuid.NewString()
				seedExec(t, database, "image artifact", `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, $2, 'T20P', 't20-pic-png', $3, 'image', '{"kind":"user","id":"alice"}'::jsonb)
				`, id, issue.Key, storedName)
				resp := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/artifacts/"+id,
					map[string]any{"name": "renamed.md"}, "alice")
				assertFreshSlotBehavior(t, "T20", form, resp, http.StatusBadRequest, apicode.ArtifactKindMismatch.V1Name(), sideA, sideB, storedName, false)
			})
		}
	})

	// T21: DOCUMENT_RETIRED (stored slot 1 %s name, clean request hitting slug).
	t.Run("T21-retired-stored-name", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T21P", "T21 issue", "# Spec\n")
				storedName := sideA + form.sep + sideB + ".md"
				id := uuid.NewString()
				seedExec(t, database, "retired artifact", `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, $2, 'T21P', 't21-ret-md', $3, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
				`, id, issue.Key, storedName)
				seedExec(t, database, "retired artifact version", `
					insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, '# Retired')
				`, id)
				seedExec(t, database, "artifact retirement", `
					insert into artifact_retirements (artifact_id) values ($1::uuid)
				`, id)
				resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
					map[string]any{"name": "t21-ret-md", "content": "# Again\n"}, "alice")
				assertFreshSlotBehavior(t, "T21", form, resp, http.StatusConflict, apicode.DocumentRetired.V1Name(), sideA, sideB, storedName, false)
			})
		}
	})

	// T24: REVIEW_VERSION_MOVED (stored slot 2 %s name).
	t.Run("T24-review-version-moved", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T24P", "T24 issue", "# Spec\n")
				storedName := sideA + form.sep + sideB + ".md"
				id := uuid.NewString()
				seedExec(t, database, "doc artifact", `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, $2, 'T24P', 't24-doc-md', $3, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
				`, id, issue.Key, storedName)
				seedExec(t, database, "doc v1", `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, '# v1')`, id)
				seedExec(t, database, "doc v2", `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 2, '# v2')`, id)
				resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/versions/1/reviews",
					map[string]any{"state": "approved"}, "alice")
				assertFreshSlotBehavior(t, "T24", form, resp, http.StatusConflict, apicode.ReviewVersionMoved.V1Name(), sideA, sideB, storedName, false)
			})
		}
	})

	// T25: NO_VERSION (stored slot 1 %s name of Verification document with no settled version).
	t.Run("T25-no-version", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T25P", "T25 issue", "# Spec\n\nBody.\n")
				storedName := sideA + form.sep + sideB + ".md"
				seedExec(t, database, "blank verification doc", `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, $2, 'T25P', 'verification-md', $3, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
				`, uuid.NewString(), issue.Key, storedName)
				resp := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
					map[string]any{"actor": sessionActor(), "include_verification": true})
				assertFreshSlotBehavior(t, "T25", form, resp, http.StatusConflict, apicode.NoVersion.V1Name(), sideA, sideB, storedName, false)
			})
		}
	})

	// T26: NOT_PLAN_DOCUMENT (stored slots 1 & 4 %s name of an image at plan-md).
	t.Run("T26-not-plan-document", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T26P", "T26 issue", "# Spec\n")
				storedName := sideA + form.sep + sideB + ".png"
				id := uuid.NewString()
				seedExec(t, database, "plan image", `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, $2, 'T26P', 'plan-md', $3, 'image', '{"kind":"user","id":"alice"}'::jsonb)
				`, id, issue.Key, storedName)
				seedExec(t, database, "plan image v1", `
					insert into artifact_versions (artifact_id, number, content, mime, size, sha256)
					values ($1::uuid, 1, '\x89504e47'::bytea, 'image/png', 4, repeat('0', 64))
				`, id)
				resp := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/plan-reviews",
					map[string]any{"actor": sessionActor(), "version": 1})
				assertFreshSlotBehavior(t, "T26", form, resp, http.StatusConflict, apicode.NotPlanDocument.V1Name(), sideA, sideB, storedName, false)
			})
		}
	})

	// T27: TARGET_NOT_FOUND (v1) / BLOCK_NOT_FOUND (v2) (stored slot 2 %s name).
	t.Run("T27-decision-not-found", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T27P", "T27 issue", "# Spec\n")
				storedName := sideA + form.sep + sideB + ".md"
				id := uuid.NewString()
				seedExec(t, database, "doc artifact", `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, $2, 'T27P', 't27-doc-md', $3, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
				`, id, issue.Key, storedName)
				seedExec(t, database, "doc v1", `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, '# Notes')`, id)
				resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/blocks/"+uuid.NewString()+"/keep",
					map[string]any{"text_sha256": strings.Repeat("0", 64)}, "alice")
				assertFreshSlotBehavior(t, "T27", form, resp, http.StatusNotFound, apicode.BlockNotFound.V1Name(), sideA, sideB, storedName, false)
			})
		}
	})

	// T28: VERSION_NOT_FOUND on GET /api/v2/artifacts/{id}/versions/{number} (stored slot 1 %s name).
	t.Run("T28-get-version-not-found", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T28P", "T28 issue", "# Spec\n")
				storedName := sideA + form.sep + sideB + ".md"
				id := uuid.NewString()
				seedExec(t, database, "doc artifact", `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, $2, 'T28P', 't28-doc-md', $3, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
				`, id, issue.Key, storedName)
				seedExec(t, database, "doc v1", `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, '# Notes')`, id)
				resp := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+id+"/versions/99", nil, "alice")
				assertFreshSlotBehavior(t, "T28", form, resp, http.StatusNotFound, apicode.VersionNotFound.Name(), sideA, sideB, storedName, false)
			})
		}
	})

	// T29: ISSUE_CLAIMED (stored holder ID, v1 POST and v2 PUT).
	t.Run("T29-issue-claimed", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				holderID := sideA + form.sep + sideB
				listener := cleanTitleClaimListener(t, []string{holderID, "clean-claimant"}, nil)
				handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
				key := claimIssueKey(t, handler, "todo")
				actorJSON, err := json.Marshal(model.Actor{Kind: "session", ID: holderID})
				if err != nil {
					t.Fatal(err)
				}
				seedExec(t, database, "legacy claim", `update issues set claimed_by = $2::jsonb, claimed_at = now() where key = $1`, key, string(actorJSON))
				resp := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim",
					map[string]any{"actor": claimActorBody("clean-claimant", "worker")})
				assertFreshSlotBehavior(t, "T29", form, resp, http.StatusConflict, apicode.IssueClaimed.V1Name(), sideA, sideB, holderID, false)
				// Structured claim.actor.id stays exact (excepted member).
				got := decodeBody[issueClaimedError](t, resp)
				if got.Claim == nil || got.Claim.Actor.ID != holderID {
					t.Errorf("T29/%s: structured claim.actor.id did not preserve exact stored value", form.name)
				}
			})
		}
	})

	// T30: CLAIM_CONTENDED (stored final holder ID via deterministic 2-attempt contention barrier).
	t.Run("T30-claim-contended", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				finalHolder := sideA + form.sep + sideB
				lookups := make(chan int, 8)
				held := make([]<-chan struct{}, 2)
				releases := make([]func(), 2)
				for i := range 2 {
					held[i], releases[i] = heldUntilReleased(t)
				}
				listener := cleanTitleClaimListener(t, []string{"session-one", "session-two", finalHolder, "session-nine"}, func(lookup int) {
					lookups <- lookup
					if lookup <= 2 {
						<-held[lookup-1]
					}
				})
				handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
				key := claimIssueKey(t, handler, "todo")
				setClaimSQL := func(id string) {
					actorJSON, err := json.Marshal(model.Actor{Kind: "session", ID: id})
					if err != nil {
						t.Fatal(err)
					}
					seedExec(t, database, "claim holder", `update issues set claimed_by = $2::jsonb, claimed_at = now() where key = $1`, key, string(actorJSON))
				}
				setClaimSQL("session-one")
				contested := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					contested <- bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+key+"/claim",
						map[string]any{"actor": claimActorBody("session-nine", "worker")})
				}()
				awaitLookup(t, lookups, 1)
				setClaimSQL("session-two")
				releases[0]()
				awaitLookup(t, lookups, 2)
				setClaimSQL(finalHolder)
				releases[1]()

				resp := testwait.Receive(t, "contested claim answer", contested)
				assertFreshSlotBehavior(t, "T30", form, resp, http.StatusConflict, apicode.ClaimContended.Name(), sideA, sideB, finalHolder, false)
				got := decodeBody[issueClaimedError](t, resp)
				if got.Claim == nil || got.Claim.Actor.ID != finalHolder {
					t.Errorf("T30/%s: structured claim.actor.id did not preserve exact stored value", form.name)
				}
			})
		}
	})

	// T31: INVALID_SESSION_ID on POST /api/v{1,2}/agents/{session_id}/artifacts.
	t.Run("T31-invalid-session-id", func(t *testing.T) {
		t.Parallel()
		for _, form := range []struct {
			name    string
			escaped string
			decoded string
			loneCR  bool
		}{
			{name: "lone-cr", escaped: sideA + "%0D" + sideB, decoded: sideA + "\r" + sideB, loneCR: true},
			{name: "backslash-lone-cr", escaped: sideA + "%5C%0D" + sideB, decoded: sideA + "\\\r" + sideB, loneCR: true},
			{name: "crlf", escaped: sideA + "%0D%0A" + sideB, decoded: sideA + "\r\n" + sideB},
		} {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, _ := newTestHandlerWithStore(t)
				resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+form.escaped+"/artifacts",
					map[string]any{"name": "capture.md", "content": "# T31\n"}, "alice")
				assertFreshSlotBehavior(t, "T31", slotForm{name: form.name, loneCR: form.loneCR}, resp,
					http.StatusBadRequest, apicode.InvalidSessionID.V1Name(), sideA, sideB, form.decoded, true)
			})
		}
	})

	// T33: ARTIFACT_NOT_FOUND (request path slug %q and stored label %s, on GET and POST edits).
	t.Run("T33-path-slug-and-label", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run("path-"+form.name, func(t *testing.T) {
				t.Parallel()
				handler, _ := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T33P", "T33 issue", "# Spec\n")
				slug := sideA + form.sep + sideB
				resp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/artifacts/"+url.PathEscape(slug), nil, "alice")
				assertFreshSlotBehavior(t, "T33-path", form, resp, http.StatusNotFound, apicode.ArtifactNotFound.V1Name(), sideA, sideB, slug, true)
			})
			t.Run("label-"+form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T33L", "T33 label", "# Spec\n")
				storedName := sideA + form.sep + sideB + ".md"
				id := uuid.NewString()
				seedExec(t, database, "listed doc", `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, $2, 'T33L', 't33-listed-md', $3, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
				`, id, issue.Key, storedName)
				seedExec(t, database, "listed doc v1", `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, '# Listed')`, id)
				resp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/artifacts/missing-clean-slug", nil, "alice")
				assertFreshSlotBehavior(t, "T33-label", form, resp, http.StatusNotFound, apicode.ArtifactNotFound.V1Name(), sideA, sideB, storedName, false)
			})
		}
	})

	// T34: ARTIFACT_REFERENCE_AMBIGUOUS (path %q and stored label %s).
	t.Run("T34-ambiguous-name", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T34P", "T34 issue", "# Spec\n")
				sharedName := sideA + form.sep + sideB + ".md"
				for _, slug := range []string{"twin-a-md", "twin-b-md"} {
					id := uuid.NewString()
					seedExec(t, database, "twin doc", `
						insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
						values ($1::uuid, $2, 'T34P', $3, $4, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
					`, id, issue.Key, slug, sharedName)
					seedExec(t, database, "twin doc v1", `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, '# Twin')`, id)
				}
				resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts/"+url.PathEscape(sharedName)+"/edits",
					map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Twin", "with": "Edited"}}}, "alice")
				assertFreshSlotBehavior(t, "T34", form, resp, http.StatusBadRequest, apicode.ArtifactReferenceAmbiguous.V1Name(), sideA, sideB, sharedName, true)
			})
		}
	})

	// T39: ARTIFACT_NOT_FOUND on POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert.
	t.Run("T39-premortem-convert", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, _ := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T39P", "T39 issue", "# Spec\n")
				slug := sideA + form.sep + sideB
				resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts/"+url.PathEscape(slug)+"/premortem-convert",
					map[string]any{"prevented_by": []any{}}, "alice")
				assertFreshSlotBehavior(t, "T39", form, resp, http.StatusNotFound, apicode.ArtifactNotFound.V1Name(), sideA, sideB, slug, true)
			})
		}
	})

	// T40 & T41: PATCH /api/v2/me/marks (INVALID_JSON and INVALID_QUERY, slot 2 %s session ID).
	t.Run("T40-marks-invalid-json", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, _ := newTestHandlerWithStore(t)
				sess := sideA + form.sep + sideB
				resp := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks",
					map[string]any{"items": []map[string]any{{"kind": "agent", "id": sess, "pinned": "yes"}}}, "alice")
				assertFreshSlotBehavior(t, "T40", form, resp, http.StatusBadRequest, apicode.InvalidJSON.Name(), sideA, sideB, sess, false)
			})
		}
	})
	t.Run("T41-marks-duplicate", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, _ := newTestHandlerWithStore(t)
				sess := sideA + form.sep + sideB
				resp := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks",
					map[string]any{"items": []map[string]any{
						{"kind": "agent", "id": sess, "pinned": true},
						{"kind": "agent", "id": sess, "pinned": true},
					}}, "alice")
				assertFreshSlotBehavior(t, "T41", form, resp, http.StatusBadRequest, apicode.InvalidQuery.Name(), sideA, sideB, sess, false)
			})
		}
	})

	// T42: THREAD_FORBIDDEN on GET /api/v{1,2}/messages/{id}?session=...
	t.Run("T42-thread-forbidden", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				msgID := uuid.NewString()
				seedExec(t, database, "direct message", `
					insert into messages (id, issue_key, author, body, target)
					values ($1::uuid, null, '{"kind":"user","id":"alice"}'::jsonb, 'Private direct note.', 'session:other-owner')
				`, msgID)
				sess := sideA + form.sep + sideB
				req := httptest.NewRequest(http.MethodGet, "/api/v1/messages/"+msgID+"?session="+url.QueryEscape(sess), nil)
				req.Header.Set("Authorization", "Bearer agent-token")
				resp := httptest.NewRecorder()
				handler.ServeHTTP(resp, req)
				assertFreshSlotBehavior(t, "T42", form, resp, http.StatusForbidden, apicode.ThreadForbidden.V1Name(), sideA, sideB, sess, false)
			})
		}
	})

	// T43: INVALID_QUERY on GET /api/v1/agents/known and GET /api/v2/known-sessions.
	t.Run("T43-known-sessions", func(t *testing.T) {
		t.Parallel()
		for _, form := range []struct {
			name   string
			val    string
			loneCR bool
		}{
			{name: "lone-cr", val: sideA + "\r" + sideB, loneCR: true},
			{name: "backslash-lone-cr", val: sideA + "\\\r" + sideB, loneCR: true},
			{name: "crlf", val: sideA + "\r\n" + sideB},
		} {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, _ := newTestHandlerWithStore(t)
				resp := dispatchRequest(t, handler, http.MethodGet, "/api/v2/known-sessions?id="+url.QueryEscape(form.val), nil, "alice")
				assertFreshSlotBehavior(t, "T43", slotForm{name: form.name, loneCR: form.loneCR}, resp,
					http.StatusBadRequest, apicode.InvalidQuery.Name(), sideA, sideB, form.val, true)
			})
		}
	})

	// T44: INVALID_STATE on PATCH /api/v2/me/marks/agent/{id} and PUT /api/v1/me/agents/{session_id}/state.
	t.Run("T44-invalid-state", func(t *testing.T) {
		t.Parallel()
		for _, form := range []struct {
			name   string
			val    string
			loneCR bool
		}{
			{name: "lone-cr", val: sideA + "\r" + sideB, loneCR: true},
			{name: "backslash-lone-cr", val: sideA + "\\\r" + sideB, loneCR: true},
			{name: "crlf", val: sideA + "\r\n" + sideB},
			{name: "backslash-r", val: sideA + `\r` + sideB},
		} {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, _ := newTestHandlerWithStore(t)
				resp := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/agent/"+url.PathEscape(form.val),
					map[string]any{"pinned": true}, "alice")
				assertFreshSlotBehavior(t, "T44", slotForm{name: form.name, loneCR: form.loneCR}, resp,
					http.StatusBadRequest, apicode.InvalidState.Name(), sideA, sideB, form.val, true)
			})
		}
	})

	// T45: STEP_INPUT on PUT /api/v2/issues/{key}/steps/{id}.
	t.Run("T45-step-input", func(t *testing.T) {
		t.Parallel()
		for _, form := range []struct {
			name   string
			val    string
			loneCR bool
		}{
			{name: "lone-cr", val: sideA + "\r" + sideB, loneCR: true},
			{name: "backslash-lone-cr", val: sideA + "\\\r" + sideB, loneCR: true},
			{name: "crlf", val: sideA + "\r\n" + sideB},
		} {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, _ := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T45P", "T45 issue", "# Spec\n")
				resp := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue.Key+"/steps/"+uuid.NewString(), map[string]any{
					"actor":      map[string]any{"kind": "session", "id": "legion-daemon:T45P"},
					"agent":      "legion-implementer",
					"generation": 1,
					"kind":       "step",
					"role":       "implementer",
					"session":    form.val,
					"started_at": time.Now().UTC().Format(time.RFC3339),
					"step":       1,
					"task":       "default",
					"type":       "implementation",
				})
				assertFreshSlotBehavior(t, "T45", slotForm{name: form.name, loneCR: form.loneCR}, resp,
					http.StatusBadRequest, apicode.StepInput.Name(), sideA, sideB, form.val, true)
			})
		}
	})

	// T46: INVALID_ROLE_HOLDER on role-holder-set (role) and role-holder-session-set (claim).
	t.Run("T46-role-holder", func(t *testing.T) {
		t.Parallel()
		for _, form := range []struct {
			name   string
			sep    string
			loneCR bool
		}{
			{name: "lone-cr", sep: "\r", loneCR: true},
			{name: "crlf", sep: "\r\n"},
			{name: "backslash-r", sep: `\r`},
		} {
			t.Run("role-"+form.name, func(t *testing.T) {
				t.Parallel()
				handler, _ := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T46R", "T46 role", "# Spec\n")
				role := sideA + form.sep + sideB
				resp := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue.Key+"/role-holder-set", map[string]any{
					"actor":   map[string]any{"kind": "session", "id": "legion-daemon:T46R"},
					"holders": []map[string]any{{"role": role, "session": "clean-holder-session"}},
				})
				assertFreshSlotBehavior(t, "T46-role", slotForm{name: form.name, loneCR: form.loneCR}, resp,
					http.StatusBadRequest, apicode.InvalidRoleHolder.Name(), sideA, sideB, role, false)
			})
			t.Run("claim-"+form.name, func(t *testing.T) {
				t.Parallel()
				handler, _ := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T46C", "T46 claim", "# Spec\n")
				claim := sideA + form.sep + sideB
				resp := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue.Key+"/role-holder-session-set", map[string]any{
					"actor":   map[string]any{"kind": "session", "id": "legion-daemon:T46C"},
					"holders": []map[string]any{{"claim": claim, "role": "implementer", "session": "clean-holder-session"}},
				})
				assertFreshSlotBehavior(t, "T46-claim", slotForm{name: form.name, loneCR: form.loneCR}, resp,
					http.StatusBadRequest, apicode.InvalidRoleHolder.Name(), sideA, sideB, claim, false)
			})
		}
	})

	// T47: SESSION_SCOPE on POST /api/v{1,2}/agents/{session_id}/artifacts with broker token proving another session.
	t.Run("T47-session-scope", func(t *testing.T) {
		t.Parallel()
		for _, form := range fourSlotForms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				rig := newBrokerTokenRigOn(t, testServerOptions{})
				caller := newBrokerCaller(t)
				const token = "t47-broker-token"
				rig.broker.Says(token, liveNamedToken(caller.jkt))
				addressed := sideA + form.sep + sideB
				req := caller.presenting(t, http.MethodPost, "/api/v1/agents/"+url.PathEscape(addressed)+"/artifacts", token,
					map[string]any{"name": "capture.md", "content": "# T47\n"})
				resp := rig.serve(req)
				assertFreshSlotBehavior(t, "T47", form, resp, http.StatusForbidden, apicode.SessionScope.V1Name(), sideA, sideB, addressed, false)
			})
		}
	})

	// T48: ENVOY_UNAVAILABLE 503 with unconfigured listener (envoyURL == "") and W-seeded legacy holder.
	t.Run("T48-unconfigured-503", func(t *testing.T) {
		t.Parallel()
		for _, prefix := range []struct {
			name, method, path string
		}{
			{"v1-post", http.MethodPost, "/api/v1/issues/%s/claim"},
			{"v2-put", http.MethodPut, "/api/v2/issues/%s/claim"},
		} {
			for _, form := range fourSlotForms {
				t.Run(prefix.name+"-"+form.name, func(t *testing.T) {
					t.Parallel()
					handler, database, _ := newTestServer(t, testServerOptions{envoyURL: ""})
					key := claimIssueKey(t, handler, "todo")
					holderID := sideA + form.sep + sideB
					actorJSON, err := json.Marshal(model.Actor{Kind: "session", ID: holderID})
					if err != nil {
						t.Fatal(err)
					}
					seedExec(t, database, "legacy W claim", `update issues set claimed_by = $2::jsonb, claimed_at = now() where key = $1`, key, string(actorJSON))
					resp := bearerRequest(t, handler, prefix.method, fmt.Sprintf(prefix.path, key),
						map[string]any{"actor": claimActorBody("clean-claimant", "worker")})
					assertFreshSlotBehavior(t, "T48/"+prefix.name, form, resp,
						http.StatusServiceUnavailable, apicode.EnvoyUnavailable.V1Name(), sideA, sideB, holderID, false)
				})
			}
		}
	})

	// T49: NOT_REMOVABLE on all 4 removal routes (v1/v2 x issue/artifact).
	t.Run("T49-not-removable-all-four-routes", func(t *testing.T) {
		t.Parallel()
		for _, route := range []struct {
			name   string
			target func(issueKey, artifactID string) string
		}{
			{"v1-issue", func(key, _ string) string { return "/api/v1/issues/" + key + "/subscribers/wide" }},
			{"v2-issue", func(key, _ string) string { return "/api/v2/issues/" + key + "/subscribers/wide" }},
			{"v1-artifact", func(_, artID string) string { return "/api/v1/artifacts/" + artID + "/subscribers/wide" }},
			{"v2-artifact", func(_, artID string) string { return "/api/v2/artifacts/" + artID + "/subscribers/wide" }},
		} {
			for _, form := range fourSlotForms {
				t.Run(route.name+"-"+form.name, func(t *testing.T) {
					t.Parallel()
					database := storetest.Open(t)
					bootstrap := newSubscribersHandler(t, database, "")
					issue := createInteractionIssue(t, bootstrap, "T49P", "T49 issue", "# Spec\n")
					projDoc := uploadDocument(t, bootstrap, "/api/v1/projects/T49P", "runbook.md", "# Runbook\n")
					topic := "notifications.dispatch.>." + sideA + form.sep + sideB
					envoyURL, listener := newFakeListener(t, map[string][]string{"wide": {topic}}, nil)
					handler := newSubscribersHandler(t, database, envoyURL)

					resp := dispatchRequest(t, handler, http.MethodDelete, route.target(issue.Key, projDoc.Artifact.ID), nil, "alice")
					assertFreshSlotBehavior(t, "T49/"+route.name, form, resp,
						http.StatusConflict, apicode.NotRemovable.V1Name(), sideA, sideB, topic, false)
					if calls := listener.unsubscribeCalls(); len(calls) != 0 {
						t.Errorf("T49/%s/%s: listener received %d unsubscribe calls, want 0", route.name, form.name, len(calls))
					}
				})
			}
		}
	})

	// T50 to T73: each refusal of a step, plan or attestation write that prints a value the request
	// names, as the store or the route refuses it. writeRow sends sideA+sep+sideB in the row's slot
	// on an issue of project LEG, whose daemon is legion-daemon:LEG, once for each form.
	writeRow := func(t *testing.T, label string, forms []slotForm, status int, code string,
		send func(t *testing.T, handler http.Handler, issue, value string) *httptest.ResponseRecorder) {
		t.Helper()
		for _, form := range forms {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, _ := newTestHandlerWithStore(t)
				issue := createTestIssue(t, handler, "LEG", label+" issue")
				value := sideA + form.sep + sideB
				assertFreshSlotBehavior(t, label, form, send(t, handler, issue, value), status, code, sideA, sideB, value, true)
			})
		}
	}
	daemon := daemonSessionOf("LEG")
	stepBody := func(slot map[string]any) map[string]any {
		return withFields(map[string]any{
			"actor": daemon, "agent": "legion-implementer", "generation": 1, "kind": "step", "role": "implementer",
			"started_at": time.Now().UTC().Format(time.RFC3339), "step": 1, "task": "default", "type": "implementation",
		}, slot)
	}
	stepSlot := func(slot string) func(t *testing.T, handler http.Handler, issue, value string) *httptest.ResponseRecorder {
		return func(t *testing.T, handler http.Handler, issue, value string) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+uuid.NewString(), stepBody(map[string]any{slot: value}))
		}
	}
	stepInput := apicode.StepInput.Name()
	// An agent's text takes a backslash-r and a hyphen, so its forms put a space beside each.
	agentTextForms := []slotForm{
		{name: "lone-cr", sep: "\r", loneCR: true},
		{name: "crlf", sep: "\r\n"},
		{name: "backslash-r", sep: `\r `},
		{name: "ordinary", sep: " "},
	}

	// T50: STEP_INPUT on PUT /api/v2/issues/{key}/steps/{id} (path id).
	t.Run("T50-step-id", func(t *testing.T) {
		t.Parallel()
		writeRow(t, "T50", fourSlotForms, http.StatusBadRequest, stepInput, func(t *testing.T, handler http.Handler, issue, value string) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+url.PathEscape(value), stepBody(nil))
		})
	})
	// T51 to T55 and T59: STEP_INPUT on PUT /api/v2/issues/{key}/steps/{id} (body task, role,
	// type, answers[].model, report and repo, which the repository's own rule prints again).
	t.Run("T51-step-task", func(t *testing.T) {
		t.Parallel()
		writeRow(t, "T51", fourSlotForms, http.StatusBadRequest, stepInput, stepSlot("task"))
	})
	t.Run("T52-step-role", func(t *testing.T) {
		t.Parallel()
		writeRow(t, "T52", fourSlotForms, http.StatusBadRequest, stepInput, stepSlot("role"))
	})
	t.Run("T53-step-type", func(t *testing.T) {
		t.Parallel()
		writeRow(t, "T53", fourSlotForms, http.StatusBadRequest, stepInput, stepSlot("type"))
	})
	t.Run("T54-step-answers-model", func(t *testing.T) {
		t.Parallel()
		writeRow(t, "T54", agentTextForms, http.StatusBadRequest, stepInput, func(t *testing.T, handler http.Handler, issue, value string) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+uuid.NewString(),
				stepBody(map[string]any{"answers": []map[string]any{{"model": value, "calls": 1}}}))
		})
	})
	t.Run("T55-step-report", func(t *testing.T) {
		t.Parallel()
		writeRow(t, "T55", fourSlotForms, http.StatusBadRequest, stepInput, stepSlot("report"))
	})
	// T56: STEP_INPUT on PUT /api/v2/issues/{key}/steps/{id}/commit-set (start_commit, end_commit).
	t.Run("T56-step-commits", func(t *testing.T) {
		t.Parallel()
		for _, field := range []string{"start_commit", "end_commit"} {
			t.Run(field, func(t *testing.T) {
				t.Parallel()
				writeRow(t, "T56-"+field, fourSlotForms, http.StatusBadRequest, stepInput, func(t *testing.T, handler http.Handler, issue, value string) *httptest.ResponseRecorder {
					return bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+uuid.NewString()+"/commit-set",
						withFields(stepIdentity(daemon), map[string]any{field: value}))
				})
			})
		}
	})
	// T57 and T58: STEP_INPUT on PUT /api/v2/issues/{key}/steps/{id}/experiment.
	for _, row := range []struct{ label, slot, other, held string }{
		{"T57-step-experiment", "experiment", "variant", "control"},
		{"T58-step-variant", "variant", "experiment", "trial"},
	} {
		t.Run(row.label, func(t *testing.T) {
			t.Parallel()
			writeRow(t, row.label[:3], fourSlotForms, http.StatusBadRequest, stepInput, func(t *testing.T, handler http.Handler, issue, value string) *httptest.ResponseRecorder {
				return bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+uuid.NewString()+"/experiment",
					withFields(stepIdentity(daemon), map[string]any{row.slot: value, row.other: row.held}))
			})
		})
	}
	t.Run("T59-step-repo", func(t *testing.T) {
		t.Parallel()
		writeRow(t, "T59", fourSlotForms, http.StatusBadRequest, stepInput, func(t *testing.T, handler http.Handler, issue, value string) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+uuid.NewString(),
				stepBody(map[string]any{"repo": value, "pull_request": 7}))
		})
	})
	// T60: STEP_WRITER on PUT /api/v2/issues/{key}/steps/{id}, the assignee's acceptance (role).
	t.Run("T60-acceptance-role", func(t *testing.T) {
		t.Parallel()
		writeRow(t, "T60", fourSlotForms, http.StatusForbidden, apicode.StepWriter.Name(), func(t *testing.T, handler http.Handler, issue, value string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+uuid.NewString(),
				withFields(acceptanceBody(), map[string]any{"role": value}), "alice")
		})
	})
	// T61 to T66: STEP_INPUT on PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}
	// (path generation, place, task and attester; body step, source_head, read_head and report).
	// attestationSlot writes the value at the path path gives, and as the body's member field where
	// field is not "".
	attestationSlot := func(path func(value string) string, field string) func(t *testing.T, handler http.Handler, issue, value string) *httptest.ResponseRecorder {
		return func(t *testing.T, handler http.Handler, issue, value string) *httptest.ResponseRecorder {
			body := attestationBody(daemon, uuid.NewString(), "pass")
			if field != "" {
				body[field] = value
			}
			return putAttestationAt(t, handler, "/api/v2", issue, path(value), body)
		}
	}
	attestationKey := func(string) string { return "1/a/c/1" }
	for _, row := range []struct {
		label string
		path  func(value string) string
		slot  string
	}{
		{"T61-attestation-generation", func(value string) string { return url.PathEscape(value) + "/a/c/1" }, ""},
		{"T62-attestation-place", func(value string) string { return "1/a/c/" + url.PathEscape(value) }, ""},
		{"T63-attestation-task", func(value string) string { return "1/" + url.PathEscape(value) + "/c/1" }, ""},
		{"T63-attestation-attester", func(value string) string { return "1/a/" + url.PathEscape(value) + "/1" }, ""},
		{"T64-attestation-step", attestationKey, "step"},
		{"T65-attestation-source-head", attestationKey, "source_head"},
		{"T65-attestation-read-head", attestationKey, "read_head"},
		{"T66-attestation-report", attestationKey, "report"},
	} {
		t.Run(row.label, func(t *testing.T) {
			t.Parallel()
			writeRow(t, row.label[:3], fourSlotForms, http.StatusBadRequest, stepInput, attestationSlot(row.path, row.slot))
		})
	}
	// T67 to T73: PLAN_INPUT on PUT /api/v2/issues/{key}/plans/{id} (path id; body artifact_id,
	// task id, a step's role and key, needs and attesters).
	planBody := func(task map[string]any, more map[string]any) map[string]any {
		return withFields(map[string]any{
			"actor": daemon, "generation": 1, "source": "default",
			"tasks": []map[string]any{withFields(map[string]any{"id": "default", "steps": []string{"implementer"}}, task)},
		}, more)
	}
	planSlot := func(id func(value string) string, body func(value string) map[string]any) func(t *testing.T, handler http.Handler, issue, value string) *httptest.ResponseRecorder {
		return func(t *testing.T, handler http.Handler, issue, value string) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+id(value), body(value))
		}
	}
	planID := func(string) string { return uuid.NewString() }
	for _, row := range []struct {
		label string
		id    func(value string) string
		body  func(value string) map[string]any
	}{
		{"T67-plan-id", url.PathEscape, func(string) map[string]any { return planBody(nil, nil) }},
		{"T68-plan-artifact-id", planID, func(value string) map[string]any {
			return planBody(nil, map[string]any{"source": "owner", "artifact_id": value, "version": 1})
		}},
		{"T69-plan-task", planID, func(value string) map[string]any { return planBody(map[string]any{"id": value}, nil) }},
		{"T70-plan-step-role", planID, func(value string) map[string]any {
			return planBody(map[string]any{"steps": []string{value}}, nil)
		}},
		{"T71-plan-step-key", planID, func(value string) map[string]any {
			return planBody(map[string]any{"steps": []string{"tester:" + value}}, nil)
		}},
		{"T72-plan-needs", planID, func(value string) map[string]any {
			return planBody(map[string]any{"needs": []string{value}}, nil)
		}},
		{"T73-plan-attesters", planID, func(value string) map[string]any {
			return planBody(map[string]any{"attesters": []map[string]any{{"task": value, "place": 1}}}, nil)
		}},
	} {
		t.Run(row.label, func(t *testing.T) {
			t.Parallel()
			writeRow(t, row.label[:3], fourSlotForms, http.StatusBadRequest, apicode.PlanInput.Name(), planSlot(row.id, row.body))
		})
	}
}

type capturedRefusalMeta struct {
	Fixture      string `json:"fixture"`
	Template     string `json:"template"`
	Variant      string `json:"variant"`
	Route        string `json:"route"`
	Status       int    `json:"status"`
	ExpectedCode string `json:"expected_code"`
	Pair         string `json:"pair"`
	Body         struct {
		File   string `json:"file"`
		SHA256 string `json:"sha256"`
	} `json:"body"`
	Headers struct {
		File   string `json:"file"`
		SHA256 string `json:"sha256"`
	} `json:"headers"`
	Request struct {
		Method      string `json:"method"`
		Path        string `json:"path"`
		ContentType string `json:"content_type"`
		Credential  string `json:"credential"`
		File        string `json:"file"`
		SHA256      string `json:"sha256"`
	} `json:"request"`
	Shape struct {
		Code              string `json:"code"`
		ErrorHoldsCR      bool   `json:"error_holds_cr"`
		ErrorHoldsCRLF    bool   `json:"error_holds_crlf"`
		ErrorHoldsBSlashR bool   `json:"error_holds_backslash_r"`
		Status            int    `json:"status"`
	} `json:"shape"`
}

type nativeFixtureManifest struct {
	Fixtures []nativeFixtureEntry `json:"fixtures"`
}

type nativeFixtureEntry struct {
	CaseID      string `json:"case_id"`
	BuildRole   string `json:"build_role"`
	Method      string `json:"method"`
	URLTemplate string `json:"url_template"`
	Status      int    `json:"status"`
	Outcome     string `json:"outcome"`
	File        string `json:"file"`
	RawSHA256   string `json:"raw_sha256"`
}

// preClaimFixtureRule lists every captured stored-refusal fixture whose request itself holds a lone
// CR in an inventory-refused field: on the head a normal repeat meets the field's pre-claim refusal
// (no key echo, no claim, row unchanged) and reaches corrected replayStoredAnswer through
// answerDrainedRepeat and answerRefusedRun.
var preClaimFixtureRule = map[string]struct {
	field string
	code  string
}{
	"stored-refusal-T1-r1-actor-id-lone-cr":              {"actor.id", apicode.ActorKind.V1Name()},
	"stored-refusal-T2-r1-url-trailing-lone-cr":          {"external_links", apicode.InvalidURL.V1Name()},
	"stored-refusal-T4-r1-session-lone-cr":               {"session_ids", apicode.BroadcastInput.V1Name()},
	"stored-refusal-T5-r1-name-lone-cr":                  {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T5-r1-name-backslash-lone-cr":        {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T6-r2-name-lone-cr":                  {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T6-r2-name-backslash-lone-cr":        {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T7-r1-name-lone-cr":                  {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T7-r1-name-backslash-lone-cr":        {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T8-r1-s3-name-lone-cr":               {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T8-r1-s3-name-backslash-lone-cr":     {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T9-r1-s3-name-lone-cr":               {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T9-r1-s3-name-backslash-lone-cr":     {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T10-r1-name-lone-cr":                 {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T10-r1-name-backslash-lone-cr":       {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T11-r1-name-lone-cr":                 {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T11-r1-name-backslash-lone-cr":       {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T12-r1-s3-name-lone-cr":              {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T12-r1-s3-name-backslash-lone-cr":    {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T13-r1-name-lone-cr":                 {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T13-r1-name-backslash-lone-cr":       {"name", apicode.InvalidArtifact.V1Name()},
	"stored-refusal-T16-r1-group-name-lone-cr":           {"name", apicode.SessionGroupInput.V1Name()},
	"stored-refusal-T16-r1-group-name-backslash-lone-cr": {"name", apicode.SessionGroupInput.V1Name()},
	"stored-refusal-T18-s1-member-lone-cr":               {"sessions", apicode.SessionGroupInput.V1Name()},
	"stored-refusal-T19-s1-group-name-lone-cr":           {"name", apicode.SessionGroupInput.V1Name()},
	"stored-refusal-T19-s1-group-name-backslash-lone-cr": {"name", apicode.SessionGroupInput.V1Name()},
	"stored-refusal-T21-s1-name-lone-cr":                 {"name", apicode.InvalidArtifact.V1Name()},
}

// routePatternFromMeta strips the optional transport suffix (such as " (multipart)") and method
// prefix from a captured fixture's route field, leaving the mounted Go mux pattern.
func routePatternFromMeta(route string) string {
	route = strings.TrimSpace(route)
	if cut := strings.Index(route, " ("); cut >= 0 {
		route = route[:cut]
	}
	if _, pattern, ok := strings.Cut(route, " "); ok {
		route = strings.TrimSpace(pattern)
	}
	// Captured metadata writes the concrete arm ("agent") where the mounted v2 pattern uses {kind}.
	if route == "/api/v2/me/marks/agent/{id}" {
		return "/api/v2/me/marks/{kind}/{id}"
	}
	return route
}

// seedOpenIssueForReplay ensures an open issue row exists for key so refuseUploadToAClosedIssue
// (which answers 404 NOT_FOUND for a missing v1 issue ahead of keyedWrites) passes to the key layer.
func seedOpenIssueForReplay(t *testing.T, database *store.Store, key string) {
	t.Helper()
	project, numText, ok := strings.Cut(key, "-")
	if !ok {
		t.Fatalf("unexpected issue key %q", key)
	}
	num, err := strconv.Atoi(numText)
	if err != nil {
		t.Fatalf("parse issue number in %q: %v", key, err)
	}
	seedExec(t, database, "replay project "+project, `
		insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict do nothing
	`, project)
	seedExec(t, database, "replay issue "+key, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, $2, $3, 'Replay target', 'todo', '{"kind":"user","id":"alice"}'::jsonb, 'U')
		on conflict do nothing
	`, key, project, num)
}

// populatePathValues binds each wildcard of pattern from escapedPath (decoded per segment),
// matching net/http's mux path-value extraction for requestDigestOf.
func populatePathValues(t *testing.T, req *http.Request, pattern, escapedPath string) {
	t.Helper()
	patSegs := strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	rawSegs := strings.Split(strings.TrimPrefix(escapedPath, "/"), "/")
	if len(patSegs) != len(rawSegs) {
		t.Fatalf("path %q does not match pattern %q segment count", escapedPath, pattern)
	}
	for i, p := range patSegs {
		if len(p) >= 3 && p[0] == '{' && p[len(p)-1] == '}' {
			name := strings.TrimSuffix(p[1:len(p)-1], "...")
			decoded, err := url.PathUnescape(rawSegs[i])
			if err != nil {
				t.Fatalf("unescape segment %q of %q: %v", rawSegs[i], escapedPath, err)
			}
			req.SetPathValue(name, decoded)
		}
	}
}

func storedFixtureRequest(t *testing.T, method, escapedPath, contentType, credential, key string, body []byte, bodyReader io.Reader) *http.Request {
	t.Helper()
	if bodyReader == nil {
		bodyReader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, escapedPath, bodyReader)
	if contentType == "" {
		contentType = "application/json"
	}
	req.Header.Set("Content-Type", contentType)
	if key != "" {
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	if credential == "agent" {
		req.Header.Set("Authorization", "Bearer agent-token")
	} else {
		req.Header.Set("X-Dispatch-User", "alice")
	}
	return req
}

func storedFixtureLogin(credential string) string {
	if credential == "agent" {
		return requestKeyAgentToken
	}
	return "alice"
}

// cleanTitleClaimListener is a stub Envoy listener that serves each listed session with a clean
// static title so only the session ID slot holds the lone-CR test token.
func cleanTitleClaimListener(t *testing.T, ids []string, gate func(lookup int)) *httptest.Server {
	t.Helper()
	var lookups atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			sessionID := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			if gate != nil {
				gate(int(lookups.Add(1)))
			}
			for _, id := range ids {
				if id == sessionID {
					_ = json.NewEncoder(w).Encode(map[string]any{"session_id": id, "title": "clean worker"})
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no live session"})
			return
		}
		http.NotFound(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

func assertReplayedRefusalMatches(t *testing.T, label string, meta capturedRefusalMeta, storedBody []byte, respStatus int, respHeaders http.Header, respBody []byte, key string) {
	t.Helper()
	if respStatus != meta.Status {
		t.Fatalf("%s: status=%d, want %d", label, respStatus, meta.Status)
	}
	if echoed := respHeaders.Get(contracts.IdempotencyKeyHeader); echoed != key {
		t.Errorf("%s: Idempotency-Key=%q, want %q", label, echoed, key)
	}
	if got := respHeaders.Get(contracts.IdempotencyReplayedHeader); got != "?1" {
		t.Errorf("%s: Idempotency-Replayed=%q, want ?1", label, got)
	}
	if cl := respHeaders.Get("Content-Length"); cl != "" && cl != strconv.Itoa(len(respBody)) {
		t.Errorf("%s: Content-Length=%q, want %d", label, cl, len(respBody))
	}

	var storedMap, gotMap map[string]any
	if err := json.Unmarshal(storedBody, &storedMap); err != nil {
		t.Fatalf("%s: decode stored body: %v", label, err)
	}
	if err := json.Unmarshal(respBody, &gotMap); err != nil {
		t.Fatalf("%s: decode replayed body: %v", label, err)
	}
	if gotCode, _ := gotMap["code"].(string); gotCode != meta.Shape.Code {
		t.Errorf("%s: code=%q, want %q", label, gotCode, meta.Shape.Code)
	}
	gotErr, _ := gotMap["error"].(string)
	storedErr, _ := storedMap["error"].(string)

	// SPEC_FORM free-text entity (&#13; in excerpt) holds no lone-CR identifier, so it replays
	// byte for byte unchanged; every CRLF, backslash-r and ordinary control likewise replays byte
	// for byte unchanged.
	expectsChange := meta.Fixture != "stored-refusal-SPEC_FORM-free-text-entity-lone-cr" &&
		strings.Contains(meta.Variant, "lone-cr")
	if !expectsChange {
		if !bytes.Equal(respBody, storedBody) {
			t.Errorf("%s: control replay changed stored bytes (got sha256=%s, want sha256=%s)",
				label, digestSHA256(respBody), digestSHA256(storedBody))
		}
		return
	}

	if meta.Template == "T35" {
		wantQuoted := strconv.Quote(heldLoneCRQuestionPlaceholder)
		if !strings.Contains(gotErr, wantQuoted) {
			t.Errorf("%s: T35 replay error missing whole-question placeholder (sha256=%s)", label, digestSHA256([]byte(gotErr)))
		}
		if strings.Contains(gotErr, "Approve ") {
			t.Errorf("%s: T35 replay leaked original question prefix", label)
		}
	} else if !strings.Contains(gotErr, heldLoneCRPlaceholder) {
		t.Errorf("%s: replay error missing placeholder (sha256=%s)", label, digestSHA256([]byte(gotErr)))
	}
	if stringHoldsLoneCR(gotErr) {
		t.Errorf("%s: replay error still holds raw lone CR (sha256=%s)", label, digestSHA256([]byte(gotErr)))
	}
	if strings.Contains(gotErr, `\r`) && !strings.Contains(gotErr, `\r\n`) && !strings.Contains(gotErr, `\\r`) {
		t.Errorf("%s: replay error still holds escaped lone CR (sha256=%s)", label, digestSHA256([]byte(gotErr)))
	}
	if gotErr == storedErr {
		t.Errorf("%s: replay error was not corrected (unchanged sha256=%s)", label, digestSHA256([]byte(gotErr)))
	}

	// Non-error structured members: claim stays exact; SPEC_FORM findings replace name slots while
	// preserving artifact_id, version, rule, excerpt, keys and types.
	if storedClaim, ok := storedMap["claim"]; ok {
		if !reflect.DeepEqual(gotMap["claim"], storedClaim) {
			t.Errorf("%s: structured claim member changed on replay", label)
		}
	}
	if meta.Template == "SPEC_FORM" || meta.Template == "T37" || meta.Template == "T38" {
		if gotRefusal, _ := gotMap["refusal"].(string); stringHoldsLoneCR(gotRefusal) {
			t.Errorf("%s: SPEC_FORM refusal text still holds raw lone CR", label)
		}
		if gotFindings, ok := gotMap["findings"].([]any); ok {
			storedFindings, _ := storedMap["findings"].([]any)
			if len(gotFindings) != len(storedFindings) {
				t.Fatalf("%s: findings len=%d, want %d", label, len(gotFindings), len(storedFindings))
			}
			for i := range gotFindings {
				gf, _ := gotFindings[i].(map[string]any)
				sf, _ := storedFindings[i].(map[string]any)
				if gf["artifact_id"] != sf["artifact_id"] || gf["rule"] != sf["rule"] || gf["version"] != sf["version"] {
					t.Errorf("%s: finding[%d] metadata changed", label, i)
				}
				if doc, _ := gf["document"].(string); stringHoldsLoneCR(doc) {
					t.Errorf("%s: finding[%d].document still holds lone CR", label, i)
				}
				if where, _ := gf["where"].(string); stringHoldsLoneCR(where) {
					t.Errorf("%s: finding[%d].where still holds lone CR", label, i)
				}
			}
		}
	}
}

func TestAStoredRefusalThatPrintsALoneCRIdentifierIsReplayedWithoutIt(t *testing.T) {
	t.Parallel()
	fixtureDir := filepath.Join("testdata", "identifier-refusals")
	metaFiles, err := filepath.Glob(filepath.Join(fixtureDir, "stored-refusal-*.meta.json"))
	if err != nil {
		t.Fatalf("glob stored refusal fixtures: %v", err)
	}
	if len(metaFiles) == 0 {
		t.Fatalf("no stored-refusal-*.meta.json fixtures found in %s", fixtureDir)
	}

	// Single shared server/DB for the captured fixture replay matrix; each fixture uses a unique
	// idempotency key and never writes domain state.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	liveHTTP := httptest.NewServer(handler)
	testcleanup.Add(t, liveHTTP.Close)

	seenDrainedTemplate := map[string]bool{}
	for _, metaPath := range metaFiles {
		rawMeta, err := os.ReadFile(metaPath)
		if err != nil {
			t.Fatalf("read %s: %v", metaPath, err)
		}
		var meta capturedRefusalMeta
		if err := json.Unmarshal(rawMeta, &meta); err != nil {
			t.Fatalf("decode %s: %v", metaPath, err)
		}
		storedBody, err := os.ReadFile(filepath.Join(fixtureDir, meta.Body.File))
		if err != nil {
			t.Fatalf("read body %s: %v", meta.Body.File, err)
		}
		if got := digestSHA256(storedBody); got != meta.Body.SHA256 {
			t.Fatalf("%s body sha256=%s, meta says %s", meta.Fixture, got, meta.Body.SHA256)
		}
		if meta.Pair != "" {
			if _, err := os.Stat(filepath.Join(fixtureDir, meta.Pair+".meta.json")); err != nil {
				t.Fatalf("%s missing replayed pair %s: %v", meta.Fixture, meta.Pair, err)
			}
		}
		reqBytes, err := os.ReadFile(filepath.Join(fixtureDir, meta.Request.File))
		if err != nil {
			t.Fatalf("read request %s: %v", meta.Request.File, err)
		}
		pattern := routePatternFromMeta(meta.Route)
		login := storedFixtureLogin(meta.Request.Credential)
		decodedPath, err := url.PathUnescape(meta.Request.Path)
		if err != nil {
			t.Fatalf("unescape path %q: %v", meta.Request.Path, err)
		}
		digestReq := storedFixtureRequest(t, meta.Request.Method, meta.Request.Path, meta.Request.ContentType, meta.Request.Credential, "", reqBytes, nil)
		populatePathValues(t, digestReq, pattern, meta.Request.Path)
		digest := requestDigestOf(t, digestReq, pattern)

		storedHeaders := http.Header{"Content-Type": {"application/json"}}
		headersJSON, err := json.Marshal(storedHeaders)
		if err != nil {
			t.Fatal(err)
		}

		t.Run(meta.Fixture, func(t *testing.T) {
			if pattern == "/api/v1/issues/{key}/artifacts" {
				seedOpenIssueForReplay(t, database, digestReq.PathValue("key"))
			}
			key := "replay-" + meta.Fixture + "-" + uuid.NewString()[:8]
			seedExec(t, database, "stored refusal key", `
				insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, headers, response)
				values ($1, $2, $3, $4, $5, null, $6, $7::jsonb, $8)
			`, login, key, digest, meta.Request.Method, decodedPath, meta.Status, string(headersJSON), storedBody)
			beforeRow := requestKeyRowDigest(t, database, login, key)

			// 1. Normal repeat over real HTTP (so net/http sets Content-Length).
			ct := meta.Request.ContentType
			if ct == "" {
				ct = "application/json"
			}
			httpReq, err := http.NewRequestWithContext(t.Context(), meta.Request.Method, liveHTTP.URL+meta.Request.Path, bytes.NewReader(reqBytes))
			if err != nil {
				t.Fatalf("build http request: %v", err)
			}
			httpReq.Header.Set("Content-Type", ct)
			httpReq.Header.Set(contracts.IdempotencyKeyHeader, key)
			if meta.Request.Credential == "agent" {
				httpReq.Header.Set("Authorization", "Bearer agent-token")
			} else {
				httpReq.Header.Set("X-Dispatch-User", "alice")
			}
			httpResp, err := liveHTTP.Client().Do(httpReq)
			if err != nil {
				t.Fatalf("send normal repeat: %v", err)
			}
			respBody, err := io.ReadAll(httpResp.Body)
			_ = httpResp.Body.Close()
			if err != nil {
				t.Fatalf("read normal repeat body: %v", err)
			}

			if rule, preClaim := preClaimFixtureRule[meta.Fixture]; preClaim {
				if httpResp.StatusCode != http.StatusBadRequest {
					t.Errorf("%s normal repeat: status=%d, want 400 pre-claim refusal (%s)", meta.Fixture, httpResp.StatusCode, rule.code)
				}
				var parsed struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}
				if err := json.Unmarshal(respBody, &parsed); err != nil {
					t.Fatalf("%s decode refusal: %v", meta.Fixture, err)
				}
				if parsed.Code != rule.code {
					t.Errorf("%s normal repeat: code=%q, want %q", meta.Fixture, parsed.Code, rule.code)
				}
				if echoed := httpResp.Header.Get(contracts.IdempotencyKeyHeader); echoed != "" {
					t.Errorf("%s normal repeat: pre-claim refusal echoed Idempotency-Key %q", meta.Fixture, echoed)
				}
				if got := httpResp.Header.Get(contracts.IdempotencyReplayedHeader); got != "" {
					t.Errorf("%s normal repeat: pre-claim refusal set Idempotency-Replayed %q", meta.Fixture, got)
				}
				assertNoLoneCRInResponse(t, meta.Fixture+"/pre-claim", httpResp.Header, respBody, "", "")
			} else {
				assertReplayedRefusalMatches(t, meta.Fixture+"/normal-repeat", meta, storedBody, httpResp.StatusCode, httpResp.Header, respBody, key)
			}
			if afterRow := requestKeyRowDigest(t, database, login, key); afterRow != beforeRow {
				t.Errorf("%s normal repeat: request_keys row changed", meta.Fixture)
			}

			// 2. answerRefusedRun path (withinGoingRun refused the run; answers from key alone).
			refusedReq := storedFixtureRequest(t, meta.Request.Method, meta.Request.Path, meta.Request.ContentType, meta.Request.Credential, key, reqBytes, nil)
			refusedReq = refusedReq.WithContext(context.WithValue(refusedReq.Context(), goingRunRefusedKey{}, goingRunRefused{login: login, key: key}))
			refusedRec := httptest.NewRecorder()
			handler.ServeHTTP(refusedRec, refusedReq)
			assertReplayedRefusalMatches(t, meta.Fixture+"/answerRefusedRun", meta, storedBody, refusedRec.Code, refusedRec.Header(), refusedRec.Body.Bytes(), key)
			if afterRow := requestKeyRowDigest(t, database, login, key); afterRow != beforeRow {
				t.Errorf("%s answerRefusedRun: request_keys row changed", meta.Fixture)
			}

			// 3. answerDrainedRepeat path (once per template ID on a lone-CR variant): key starts
			// in flight, repeat passes requestKeyInFlight, and the hook settles the stored answer
			// before answerDrainedRepeat reads the row back.
			if strings.Contains(meta.Variant, "lone-cr") && !seenDrainedTemplate[meta.Template] {
				seenDrainedTemplate[meta.Template] = true
				drainKey := "drain-" + meta.Template + "-" + uuid.NewString()[:8]
				seedExec(t, database, "in-flight key", `
					insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status)
					values ($1, $2, $3, $4, $5, now(), null)
				`, login, drainKey, digest, meta.Request.Method, decodedPath)
				var beforeDrainRow string
				var hitInFlight bool
				served.repeatFoundInFlight = func() {
					hitInFlight = true
					seedExec(t, database, "settle stored refusal", `
						update request_keys set status = $3, headers = $4::jsonb, response = $5, leased_at = null
						where login = $1 and idempotency_key = $2
					`, login, drainKey, meta.Status, string(headersJSON), storedBody)
					beforeDrainRow = requestKeyRowDigest(t, database, login, drainKey)
				}
				drainReq := storedFixtureRequest(t, meta.Request.Method, meta.Request.Path, meta.Request.ContentType, meta.Request.Credential, drainKey, reqBytes, nil)
				drainRec := httptest.NewRecorder()
				handler.ServeHTTP(drainRec, drainReq)
				served.repeatFoundInFlight = nil
				if !hitInFlight {
					t.Fatalf("%s answerDrainedRepeat: repeat did not take requestKeyInFlight path", meta.Fixture)
				}
				assertReplayedRefusalMatches(t, meta.Fixture+"/answerDrainedRepeat", meta, storedBody, drainRec.Code, drainRec.Header(), drainRec.Body.Bytes(), drainKey)
				if afterDrainRow := requestKeyRowDigest(t, database, login, drainKey); afterDrainRow != beforeDrainRow {
					t.Errorf("%s answerDrainedRepeat: request_keys row changed", meta.Fixture)
				}
			}
		})
	}

	// Native-captured W and B stored fixtures: T30 (CLAIM_CONTENDED under both Prefer modes),
	// T29 live-title-cr (historical title stays exact), and T49 (NOT_REMOVABLE v2 issue & artifact
	// registered + legacy KV, under both Prefer modes).
	t.Run("native-captured-W-and-B", func(t *testing.T) {
		rawManifest, err := os.ReadFile(filepath.Join(fixtureDir, "native-api-fixtures.json"))
		if err != nil {
			t.Fatalf("read native-api-fixtures.json: %v", err)
		}
		var manifest nativeFixtureManifest
		if err := json.Unmarshal(rawManifest, &manifest); err != nil {
			t.Fatalf("decode native-api-fixtures.json: %v", err)
		}
		// recipientPreference is the package's exact Prefer header for write_recipients negotiation.
		storedCount := 0
		for _, entry := range manifest.Fixtures {
			if !strings.HasPrefix(entry.File, "stored-refusal-") {
				continue
			}
			storedCount++
			storedBody, err := os.ReadFile(filepath.Join(fixtureDir, entry.File))
			if err != nil {
				t.Fatalf("read native fixture %s: %v", entry.File, err)
			}
			if got := digestSHA256(storedBody); got != entry.RawSHA256 {
				t.Fatalf("%s sha256=%s, manifest says %s", entry.File, got, entry.RawSHA256)
			}
			var concretePath string
			var reqBody []byte
			switch entry.URLTemplate {
			case "/api/v2/issues/{key}/claim":
				concretePath = "/api/v2/issues/CAPW-2/claim"
				reqBody = []byte(`{}`)
			case "/api/v2/issues/{key}/subscribers/{session_id}":
				concretePath = "/api/v2/issues/CAPW-1/subscribers/wide"
				reqBody = nil
			case "/api/v2/artifacts/{id}/subscribers/{session_id}":
				concretePath = "/api/v2/artifacts/11111111-1111-4111-8111-111111111111/subscribers/wide"
				reqBody = nil
			default:
				t.Fatalf("unexpected native stored fixture URL template %q for %s", entry.URLTemplate, entry.File)
			}
			digestReq := storedFixtureRequest(t, entry.Method, concretePath, "application/json", "person", "", reqBody, nil)
			populatePathValues(t, digestReq, entry.URLTemplate, concretePath)
			digest := requestDigestOf(t, digestReq, entry.URLTemplate)
			headersJSON := `{"Content-Type":["application/json"]}`

			t.Run(entry.File, func(t *testing.T) {
				key := "native-" + strings.TrimSuffix(entry.File, ".body") + "-" + uuid.NewString()[:8]
				seedExec(t, database, "native stored refusal key", `
					insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, headers, response)
					values ('alice', $1, $2, $3, $4, null, $5, $6::jsonb, $7)
				`, key, digest, entry.Method, concretePath, entry.Status, headersJSON, storedBody)
				beforeRow := requestKeyRowDigest(t, database, "alice", key)

				for _, prefer := range []struct{ name, header string }{
					{"no-prefer", ""},
					{"prefer-recipients", recipientPreference},
				} {
					t.Run(prefer.name, func(t *testing.T) {
						httpReq, err := http.NewRequestWithContext(t.Context(), entry.Method, liveHTTP.URL+concretePath, bytes.NewReader(reqBody))
						if err != nil {
							t.Fatal(err)
						}
						httpReq.Header.Set("Content-Type", "application/json")
						httpReq.Header.Set("X-Dispatch-User", "alice")
						httpReq.Header.Set(contracts.IdempotencyKeyHeader, key)
						if prefer.header != "" {
							httpReq.Header.Set("Prefer", prefer.header)
						}
						httpResp, err := liveHTTP.Client().Do(httpReq)
						if err != nil {
							t.Fatalf("send replay: %v", err)
						}
						respBody, err := io.ReadAll(httpResp.Body)
						_ = httpResp.Body.Close()
						if err != nil {
							t.Fatal(err)
						}
						if httpResp.StatusCode != entry.Status {
							t.Fatalf("status=%d, want %d", httpResp.StatusCode, entry.Status)
						}
						if echoed := httpResp.Header.Get(contracts.IdempotencyKeyHeader); echoed != key {
							t.Errorf("Idempotency-Key=%q, want %q", echoed, key)
						}
						if got := httpResp.Header.Get(contracts.IdempotencyReplayedHeader); got != "?1" {
							t.Errorf("Idempotency-Replayed=%q, want ?1", got)
						}
						if cl := httpResp.Header.Get("Content-Length"); cl != "" && cl != strconv.Itoa(len(respBody)) {
							t.Errorf("Content-Length=%q, want %d", cl, len(respBody))
						}
						switch {
						case strings.HasPrefix(entry.File, "stored-refusal-T29-"):
							// Historical title CR stays exact: holder ID cap-clm-livetit has no lone CR.
							if !bytes.Equal(respBody, storedBody) {
								t.Errorf("T29 historical title replay changed stored bytes (got sha256=%s, want sha256=%s)",
									digestSHA256(respBody), digestSHA256(storedBody))
							}
						case strings.HasPrefix(entry.File, "stored-refusal-T30-"):
							var storedClaim, gotClaim issueClaimedError
							if err := json.Unmarshal(storedBody, &storedClaim); err != nil {
								t.Fatal(err)
							}
							if err := json.Unmarshal(respBody, &gotClaim); err != nil {
								t.Fatal(err)
							}
							if gotClaim.Code != apicode.ClaimContended.Name() {
								t.Errorf("code=%q, want CLAIM_CONTENDED", gotClaim.Code)
							}
							if !reflect.DeepEqual(gotClaim.Claim, storedClaim.Claim) {
								t.Errorf("T30 replay altered structured claim member")
							}
							wantErr := strings.ReplaceAll(storedClaim.Error, storedClaim.Claim.Actor.ID, heldLoneCRPlaceholder)
							if gotClaim.Error != wantErr {
								t.Errorf("T30 replay error mismatch (got sha256=%s, want sha256=%s)",
									digestSHA256([]byte(gotClaim.Error)), digestSHA256([]byte(wantErr)))
							}
							assertNoLoneCRInResponse(t, entry.File+"/"+prefer.name, httpResp.Header, respBody, "CLMHOLDAA", "CLMHOLDBB")
						case strings.HasPrefix(entry.File, "stored-refusal-T49-"):
							var storedErr, gotErr errorBody
							if err := json.Unmarshal(storedBody, &storedErr); err != nil {
								t.Fatal(err)
							}
							if err := json.Unmarshal(respBody, &gotErr); err != nil {
								t.Fatal(err)
							}
							if gotErr.Code != apicode.NotRemovable.Name() {
								t.Errorf("code=%q, want NOT_REMOVABLE", gotErr.Code)
							}
							wantErr := "session is subscribed only via a broader topic (" + heldLoneCRPlaceholder + "); removing it would affect every other issue and document"
							if gotErr.Error != wantErr {
								t.Errorf("T49 replay error mismatch (got sha256=%s, want sha256=%s)",
									digestSHA256([]byte(gotErr.Error)), digestSHA256([]byte(wantErr)))
							}
							assertNoLoneCRInResponse(t, entry.File+"/"+prefer.name, httpResp.Header, respBody, "NOTREMAA", "NOTREMBB")
						}
						if afterRow := requestKeyRowDigest(t, database, "alice", key); afterRow != beforeRow {
							t.Errorf("request_keys row changed on replay")
						}
					})
				}
			})
		}
		if storedCount == 0 {
			t.Fatal("native-api-fixtures.json held no stored-refusal-* entries")
		}
	})

	// Seeded stored-answer rows for templates with no W sequential capture (T3 race, T32 legacy
	// address, T35 two undecodable %q segments + head-stored control, and unlisted template control).
	t.Run("seeded-rows", func(t *testing.T) {
		seedAndReplay := func(t *testing.T, method, pattern, path string, reqBody, storedBody []byte, status int, refusedRun bool) (*httptest.ResponseRecorder, string, string) {
			t.Helper()
			key := "seeded-" + uuid.NewString()[:8]
			digestReq := storedFixtureRequest(t, method, path, "application/json", "person", "", reqBody, nil)
			populatePathValues(t, digestReq, pattern, path)
			digest := requestDigestOf(t, digestReq, pattern)
			seedExec(t, database, "seeded stored refusal", `
				insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, headers, response)
				values ('alice', $1, $2, $3, $4, null, $5, '{"Content-Type":["application/json"]}'::jsonb, $6)
			`, key, digest, method, path, status, storedBody)
			beforeRow := requestKeyRowDigest(t, database, "alice", key)
			req := storedFixtureRequest(t, method, path, "application/json", "person", key, reqBody, nil)
			if refusedRun {
				req = req.WithContext(context.WithValue(req.Context(), goingRunRefusedKey{}, goingRunRefused{login: "alice", key: key}))
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			afterRow := requestKeyRowDigest(t, database, "alice", key)
			if afterRow != beforeRow {
				t.Errorf("seeded request_keys row changed")
			}
			return rec, key, beforeRow
		}

		// T3: EXTERNAL_LINK_TAKEN concurrent insert form (via answerRefusedRun for lone CR).
		t.Run("T3-lone-cr-via-refused-run", func(t *testing.T) {
			stored, _ := json.Marshal(errorBody{
				Code:  apicode.ExternalLinkTaken.V1Name(),
				Error: "https://example.test/T3AA\rT3BB is already linked from another issue",
			})
			rec, key, _ := seedAndReplay(t, http.MethodPatch, "/api/v1/issues/{key}", "/api/v1/issues/SEED-1",
				[]byte(`{"external_links":[{"url":"https://example.test/T3AA\rT3BB"}]}`), stored, http.StatusConflict, true)
			if rec.Code != http.StatusConflict || !replayed(rec) || rec.Header().Get(contracts.IdempotencyKeyHeader) != key {
				t.Fatalf("T3 replay: status=%d replayed=%t", rec.Code, replayed(rec))
			}
			_, msg := refusalOf(t, rec)
			if want := heldLoneCRPlaceholder + " is already linked from another issue"; msg != want {
				t.Errorf("T3 replay error mismatch (got sha256=%s, want sha256=%s)", digestSHA256([]byte(msg)), digestSHA256([]byte(want)))
			}
			assertNoLoneCRInResponse(t, "T3", rec.Header(), rec.Body.Bytes(), "T3AA", "T3BB")
		})

		// T32: ANSWERED_ASK_KEPT (both retype and remove forms).
		for _, row := range []struct {
			name, msg, want string
			loneCR          bool
		}{
			{
				name:   "T32-retype-lone-cr",
				msg:    `ask dispatch://T32AA` + "\r" + `T32BB/ask/1, asking "Ship?", is answered; an agent cannot retype its ask block b1 to paragraph`,
				want:   `ask ` + heldLoneCRPlaceholder + `, asking "Ship?", is answered; an agent cannot retype its ask block b1 to paragraph`,
				loneCR: true,
			},
			{
				name:   "T32-remove-lone-cr",
				msg:    `ask dispatch://T32AA` + "\r" + `T32BB/ask/1, asking "Ship?", is answered; an agent cannot remove its ask block b1 from this document`,
				want:   `ask ` + heldLoneCRPlaceholder + `, asking "Ship?", is answered; an agent cannot remove its ask block b1 from this document`,
				loneCR: true,
			},
			{
				name: "T32-remove-crlf-control",
				msg:  `ask dispatch://T32AA` + "\r\n" + `T32BB/ask/1, asking "Ship?", is answered; an agent cannot remove its ask block b1 from this document`,
				want: `ask dispatch://T32AA` + "\r\n" + `T32BB/ask/1, asking "Ship?", is answered; an agent cannot remove its ask block b1 from this document`,
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				seedOpenIssueForReplay(t, database, "SEED-1")
				stored, _ := json.Marshal(errorBody{Code: apicode.AnsweredAskKept.V1Name(), Error: row.msg})
				rec, _, _ := seedAndReplay(t, http.MethodPost, "/api/v1/issues/{key}/artifacts", "/api/v1/issues/SEED-1/artifacts",
					[]byte(`{"name":"spec.md","content":"# Spec\n"}`), stored, http.StatusConflict, false)
				if rec.Code != http.StatusConflict || !replayed(rec) {
					t.Fatalf("%s: status=%d replayed=%t", row.name, rec.Code, replayed(rec))
				}
				_, msg := refusalOf(t, rec)
				if msg != row.want {
					t.Errorf("%s: mismatch (got sha256=%s, want sha256=%s)", row.name, digestSHA256([]byte(msg)), digestSHA256([]byte(row.want)))
				}
				if row.loneCR {
					assertNoLoneCRInResponse(t, row.name, rec.Header(), rec.Body.Bytes(), "T32AA", "T32BB")
				}
			})
		}

		// T35: two undecodable %q segments (with and without unescaped lone \r) + head-stored control.
		const t35Prefix = "the approval request already waits on the human, asking "
		const t35Suffix = ", and a different summary or another document would rewrite the card they are reading, so nothing was changed; raise what changed with the human first, in the request's thread or as an ask block in the document, and once they have agreed to every point in it and a reply or a new version leaves the request waiting on you, hand it back with the new summary"
		t.Run("T35-undecodable-with-lone-r-escape", func(t *testing.T) {
			stored, _ := json.Marshal(errorBody{
				Code:  apicode.ApprovalWaitsOnHuman.V1Name(),
				Error: t35Prefix + `"Approve T35AA\rT35BB \xZZ"` + t35Suffix,
			})
			rec, _, _ := seedAndReplay(t, http.MethodPost, "/api/v1/artifacts/{id}/approval-requests",
				"/api/v1/artifacts/22222222-2222-4222-8222-222222222222/approval-requests",
				[]byte(`{"summary":"Other"}`), stored, http.StatusConflict, false)
			_, msg := refusalOf(t, rec)
			want := t35Prefix + strconv.Quote(heldLoneCRQuestionPlaceholder) + t35Suffix
			if msg != want {
				t.Errorf("T35 undecodable lone-r: mismatch (got sha256=%s, want sha256=%s)", digestSHA256([]byte(msg)), digestSHA256([]byte(want)))
			}
			assertNoLoneCRInResponse(t, "T35-undecodable-lone-r", rec.Header(), rec.Body.Bytes(), "T35AA", "T35BB")
		})
		t.Run("T35-undecodable-without-lone-r-escape", func(t *testing.T) {
			stored, _ := json.Marshal(errorBody{
				Code:  apicode.ApprovalWaitsOnHuman.V1Name(),
				Error: t35Prefix + `"Approve T35AA\\rT35BB \xZZ"` + t35Suffix,
			})
			rec, _, _ := seedAndReplay(t, http.MethodPost, "/api/v1/artifacts/{id}/approval-requests",
				"/api/v1/artifacts/22222222-2222-4222-8222-222222222223/approval-requests",
				[]byte(`{"summary":"Other"}`), stored, http.StatusConflict, false)
			if !bytes.Equal(rec.Body.Bytes(), stored) {
				t.Errorf("T35 undecodable without lone-r was altered (got sha256=%s, want sha256=%s)",
					digestSHA256(rec.Body.Bytes()), digestSHA256(stored))
			}
		})
		t.Run("T35-head-stored-replays-byte-for-byte", func(t *testing.T) {
			stored, _ := json.Marshal(errorBody{
				Code:  apicode.ApprovalWaitsOnHuman.V1Name(),
				Error: t35Prefix + strconv.Quote(heldLoneCRQuestionPlaceholder) + t35Suffix,
			})
			rec, _, _ := seedAndReplay(t, http.MethodPost, "/api/v1/artifacts/{id}/approval-requests",
				"/api/v1/artifacts/22222222-2222-4222-8222-222222222224/approval-requests",
				[]byte(`{"summary":"Other"}`), stored, http.StatusConflict, false)
			if !bytes.Equal(rec.Body.Bytes(), stored) {
				t.Errorf("T35 head-stored replay was altered (got sha256=%s, want sha256=%s)",
					digestSHA256(rec.Body.Bytes()), digestSHA256(stored))
			}
		})

		// Unlisted template control: stored 4xx whose code/message matches no listed row replays unchanged.
		t.Run("unlisted-template-unchanged", func(t *testing.T) {
			stored, _ := json.Marshal(errorBody{
				Code:  apicode.InvalidBody.V1Name(),
				Error: "unlisted refusal holding raw \r byte",
			})
			rec, _, _ := seedAndReplay(t, http.MethodPost, "/api/v1/issues", "/api/v1/issues",
				[]byte(`{"project":"UNL","title":"Clean"}`), stored, http.StatusBadRequest, false)
			if !bytes.Equal(rec.Body.Bytes(), stored) {
				t.Errorf("unlisted template refusal was altered (got sha256=%s, want sha256=%s)",
					digestSHA256(rec.Body.Bytes()), digestSHA256(stored))
			}
		})
	})

	// The refusals of the step, plan and attestation writes (T50 to T73), each stored under a key
	// as B wrote it, with the value printed by %q. The head's repeat, under either Prefer, shows a
	// value that holds a lone CR as the words and keeps every other byte, its status, its code and
	// its headers; a stored value with no lone CR replays byte for byte. The stored row stays.
	t.Run("write-templates", func(t *testing.T) {
		const (
			loneCR  = "TWRTAA\rTWRTBB"
			control = "TWRTAA\r\nTWRTBB"
			steps   = "/api/v2/issues/SEED-1/steps/"
			attests = "/api/v2/issues/SEED-1/attestations/"
			plans   = "/api/v2/issues/SEED-1/plans/"
			roleRul = "a lowercase letter, then lowercase letters, digits and hyphens, at most 32"
		)
		stepPattern := "/api/v2/issues/{key}/steps/{id}"
		attestPattern := "/api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"
		planPattern := "/api/v2/issues/{key}/plans/{id}"
		run := uuid.NewString()
		esc := url.PathEscape
		at := func(v string) string { return v }
		fixed := func(path string) func(string) string { return func(string) string { return path } }
		// one is a template that prints the value once, with %q.
		one := func(format string) func(v string, shown func(string) string) string {
			return func(v string, shown func(string) string) string { return fmt.Sprintf(format, shown(v)) }
		}
		for _, row := range []struct {
			label, pattern string
			path           func(v string) string
			status         int
			code           string
			// text is the error the row's refusal writes for v, each printed value of it as shown
			// gives it.
			text func(v string, shown func(string) string) string
		}{
			{"T50-step-id", stepPattern, func(v string) string { return steps + esc(v) }, 400, contracts.StepInputCode,
				one("step input: id %q is not a uuid: a step record's id is the uuid the daemon derives for the run")},
			{"T51-step-task", stepPattern, fixed(steps + run), 400, contracts.StepInputCode,
				one("step input: task %q is not a task id: " + contracts.StepTaskRule)},
			{"T52-step-role", stepPattern, fixed(steps + run), 400, contracts.StepInputCode,
				one("step input: role %q is not a role: " + roleRul)},
			{"T53-step-type", stepPattern, fixed(steps + run), 400, contracts.StepInputCode,
				one("step input: type %q is not a type of work: " + roleRul + ", or empty")},
			{"T54-step-answers-model", stepPattern, fixed(steps + run), 400, contracts.StepInputCode,
				one("step input: answers entry 1 names %q, which is not an agent's text: " + contracts.StepAgentTextRule)},
			{"T55-step-report", stepPattern, fixed(steps + run), 400, contracts.StepInputCode,
				one("step input: report %q is not a uuid: it is the id of the handoff the ending role's completion named")},
			{"T56-step-commits", stepPattern + "/commit-set", fixed(steps + run + "/commit-set"), 400, contracts.StepInputCode,
				one("step input: start_commit %q is not a commit: 40 lowercase hexadecimal digits")},
			{"T57-step-experiment", stepPattern + "/experiment", fixed(steps + run + "/experiment"), 400, contracts.StepInputCode,
				one("step input: experiment %q must match ^[a-z0-9-]{1,32}$")},
			{"T58-step-variant", stepPattern + "/experiment", fixed(steps + run + "/experiment"), 400, contracts.StepInputCode,
				one("step input: variant %q must match ^[a-z0-9-]{1,32}$")},
			{"T59-step-repo", stepPattern, fixed(steps + run), 400, contracts.StepInputCode, func(v string, shown func(string) string) string {
				_, _, err := refs.SplitGitHubRepo(shown(v))
				return fmt.Sprintf("step input: repo %q is no repository of the pull request: %v", shown(v), err)
			}},
			{"T60-acceptance-role", stepPattern, fixed(steps + run), 403, contracts.StepWriterCode,
				one("the step is a record another writer made: role %q is not acceptance: this writer records an acceptance alone, and a run of any other role is the daemon's record; otherwise " +
					issueDaemonText("a step record", "SEED-1"))},
			{"T61-attestation-generation", attestPattern, func(v string) string { return attests + esc(v) + "/a/c/1" }, 400, contracts.StepInputCode,
				one("generation %q is not a whole number: it is the plan's generation, from 1")},
			{"T62-attestation-place", attestPattern, func(v string) string { return attests + "1/a/c/" + esc(v) }, 400, contracts.StepInputCode,
				one("place %q is not a whole number: it is the place of the attesting step in its task, from 1")},
			{"T63-attestation-task", attestPattern, func(v string) string { return attests + "1/" + esc(v) + "/c/1" }, 400, contracts.StepInputCode,
				one("attestation input: task %q is not a task id: " + contracts.StepTaskRule)},
			{"T63-attestation-attester", attestPattern, func(v string) string { return attests + "1/a/" + esc(v) + "/1" }, 400, contracts.StepInputCode,
				one("attestation input: attester %q is not a task id: " + contracts.StepTaskRule)},
			{"T64-attestation-step", attestPattern, fixed(attests + "1/a/c/1"), 400, contracts.StepInputCode,
				one("attestation input: step %q is not a uuid: it is the id of the attesting run's step record")},
			{"T65-attestation-heads", attestPattern, fixed(attests + "1/a/c/1"), 400, contracts.StepInputCode,
				one("attestation input: read_head %q is not a commit: 40 lowercase hexadecimal digits")},
			{"T66-attestation-report", attestPattern, fixed(attests + "1/a/c/1"), 400, contracts.StepInputCode,
				one("attestation input: report %q is not a uuid: it is the id of the handoff the attesting completion named")},
			{"T67-plan-id", planPattern, func(v string) string { return plans + esc(v) }, 400, contracts.PlanInputCode,
				one("plan input: id %q is not a uuid: a plan's id is the uuid the daemon derives for the issue's run")},
			{"T68-plan-artifact-id", planPattern, fixed(plans + run), 400, contracts.PlanInputCode,
				one("plan input: artifact_id %q is not a uuid: it is the id of the document the owner gave")},
			{"T69-plan-task", planPattern, fixed(plans + run), 400, contracts.PlanInputCode,
				one("plan input: task %q is not a task id: " + contracts.StepTaskRule)},
			{"T70-plan-step-role", planPattern, fixed(plans + run), 400, contracts.PlanInputCode, func(v string, shown func(string) string) string {
				return fmt.Sprintf("plan input: steps of task default hold %q, whose role %q is not a role: %s, as a step record's role", shown(v), shown(v), roleRul)
			}},
			{"T71-plan-step-key", planPattern, fixed(plans + run), 400, contracts.PlanInputCode, func(v string, shown func(string) string) string {
				return fmt.Sprintf("plan input: steps of task default hold %q, whose key %q is not a key: a lowercase letter, then lowercase letters, digits and hyphens", shown("tester:"+v), shown(v))
			}},
			{"T72-plan-needs", planPattern, fixed(plans + run), 400, contracts.PlanInputCode,
				one("plan input: needs of task default hold %q, which names no task of this plan: each need is the id of a task the plan holds")},
			{"T73-plan-attesters", planPattern, fixed(plans + run), 400, contracts.PlanInputCode,
				one("plan input: attesters of task default hold task %q, which names no task of this plan: each attester is a step of a task the plan holds")},
		} {
			for _, form := range []struct {
				name, value string
				loneCR      bool
			}{{"lone-cr", loneCR, true}, {"crlf", control, false}} {
				t.Run(row.label+"/"+form.name, func(t *testing.T) {
					path := row.path(form.value)
					reqBody := []byte(`{"slot":` + strconv.Quote(form.value) + `}`)
					digestReq := storedFixtureRequest(t, http.MethodPut, path, "application/json", "person", "", reqBody, nil)
					populatePathValues(t, digestReq, row.pattern, path)
					digest := requestDigestOf(t, digestReq, row.pattern)
					var stored bytes.Buffer
					if err := json.NewEncoder(&stored).Encode(errorBody{Code: row.code, Error: row.text(form.value, at)}); err != nil {
						t.Fatal(err)
					}
					decodedPath, err := url.PathUnescape(path)
					if err != nil {
						t.Fatal(err)
					}
					key := "write-template-" + uuid.NewString()[:8]
					seedExec(t, database, "stored write refusal", `
						insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, headers, response)
						values ('alice', $1, $2, $3, $4, null, $5, '{"Content-Type":["application/json"]}'::jsonb, $6)
					`, key, digest, http.MethodPut, decodedPath, row.status, stored.Bytes())
					beforeRow := requestKeyRowDigest(t, database, "alice", key)
					want := row.text(form.value, func(printed string) string {
						if stringHoldsLoneCR(printed) {
							return heldLoneCRPlaceholder
						}
						return printed
					})
					for _, prefer := range []string{"", recipientPreference} {
						httpReq, err := http.NewRequestWithContext(t.Context(), http.MethodPut, liveHTTP.URL+path, bytes.NewReader(reqBody))
						if err != nil {
							t.Fatal(err)
						}
						httpReq.Header.Set("Content-Type", "application/json")
						httpReq.Header.Set("X-Dispatch-User", "alice")
						httpReq.Header.Set(contracts.IdempotencyKeyHeader, key)
						if prefer != "" {
							httpReq.Header.Set("Prefer", prefer)
						}
						httpResp, err := liveHTTP.Client().Do(httpReq)
						if err != nil {
							t.Fatalf("send replay: %v", err)
						}
						respBody, err := io.ReadAll(httpResp.Body)
						_ = httpResp.Body.Close()
						if err != nil {
							t.Fatal(err)
						}
						label := fmt.Sprintf("%s/%s prefer=%q", row.label, form.name, prefer)
						if httpResp.StatusCode != row.status || httpResp.Header.Get(contracts.IdempotencyKeyHeader) != key ||
							httpResp.Header.Get(contracts.IdempotencyReplayedHeader) != "?1" || httpResp.Header.Get("Content-Type") != "application/json" {
							t.Errorf("%s: status=%d key=%q replayed=%q content-type=%q, want %d, the key, ?1 and application/json", label, httpResp.StatusCode,
								httpResp.Header.Get(contracts.IdempotencyKeyHeader), httpResp.Header.Get(contracts.IdempotencyReplayedHeader), httpResp.Header.Get("Content-Type"), row.status)
						}
						if cl := httpResp.Header.Get("Content-Length"); cl != "" && cl != strconv.Itoa(len(respBody)) {
							t.Errorf("%s: Content-Length=%q, want %d", label, cl, len(respBody))
						}
						if !form.loneCR {
							if !bytes.Equal(respBody, stored.Bytes()) {
								t.Errorf("%s: a stored value with no lone CR was altered (got sha256=%s, want sha256=%s)", label, digestSHA256(respBody), digestSHA256(stored.Bytes()))
							}
							continue
						}
						var got errorBody
						if err := json.Unmarshal(respBody, &got); err != nil {
							t.Fatalf("%s: decode the replay: %v", label, err)
						}
						if got.Code != row.code || got.Error != want {
							t.Errorf("%s: code=%q error sha256=%s, want %q and sha256=%s", label, got.Code, digestSHA256([]byte(got.Error)), row.code, digestSHA256([]byte(want)))
						}
						assertNoLoneCRInResponse(t, label, httpResp.Header, respBody, "TWRTAA", "TWRTBB")
					}
					if afterRow := requestKeyRowDigest(t, database, "alice", key); afterRow != beforeRow {
						t.Errorf("%s/%s: the replays changed the stored request_keys row", row.label, form.name)
					}
				})
			}
		}
	})
}
