package api

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type agentUploadRepeatBody struct {
	io.Reader
	beforeRead func()
	atEOF      func()
	reads      int
	read       int64
	ended      bool
}

func (b *agentUploadRepeatBody) Read(p []byte) (int, error) {
	b.reads++
	if b.reads == 1 && b.beforeRead != nil {
		b.beforeRead()
	}
	n, err := b.Reader.Read(p)
	b.read += int64(n)
	if err == io.EOF && !b.ended {
		b.ended = true
		if b.atEOF != nil {
			b.atEOF()
		}
	}
	return n, err
}

type agentUploadRepeatFiles struct {
	*filestest.Memory
	puts atomic.Int64
}

func (s *agentUploadRepeatFiles) Put(ctx context.Context, sha, mime string, body []byte) error {
	s.puts.Add(1)
	return s.Memory.Put(ctx, sha, mime, body)
}

//nolint:paralleltest // it sets the process-wide TMPDIR with t.Setenv.
func TestAgentUploadRepeatKeepsItsInFlightDecision(t *testing.T) {
	spool := t.TempDir()
	blockedSpool := filepath.Join(spool, "not-a-directory")
	const sentinel = "a repeat must not create a temporary file"
	if err := os.WriteFile(blockedSpool, []byte(sentinel), 0o600); err != nil {
		t.Fatal(err)
	}
	memory := &agentUploadRepeatFiles{Memory: filestest.NewMemory()}
	rig := newBrokerTokenRigOn(t, testServerOptions{files: memory})
	caller := newBrokerCaller(t)
	t.Setenv("TMPDIR", spool)
	const sessionA, sessionB = agentSession, "01a1058e-f14f-7684-87eb-3dc885955552"
	const token = "agent-upload-repeat-session-a"
	answer := liveNamedToken(caller.jkt)
	answer.Session = sessionA
	rig.broker.Says(token, answer)
	const pattern = "/api/v1/agents/{session_id}/artifacts"
	target := "/api/v1/agents/" + sessionA + "/artifacts"
	content := pngBytes(strings.Repeat("x", 2<<20))
	type repeatCase struct {
		name         string
		bodySession  string
		query        string
		secondActor  string
		fileActor    bool
		headerBytes  int
		seed         bool
		expect       bool
		different    bool
		refusedRun   bool
		recoveryOnly bool
		transition   string
		status       int
		code         string
	}
	actorJSON := func(session string) string {
		return `{"kind":"session","id":"` + session + `"}`
	}
	actorQuery := func(session string) string {
		return "actor=" + url.QueryEscape(actorJSON(session))
	}
	multipartBody := func(t *testing.T, name string, test repeatCase, file []byte) ([]byte, string) {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if err := writer.WriteField("name", name); err != nil {
			t.Fatal(err)
		}
		header := textproto.MIMEHeader{
			"Content-Disposition": {`form-data; name="file"; filename="` + name + `"`},
			"Content-Type":        {"application/octet-stream"},
		}
		if test.headerBytes > 0 {
			header.Set("X-Upload-Metadata", strings.Repeat("h", test.headerBytes))
		}
		part, err := writer.CreatePart(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(file); err != nil {
			t.Fatal(err)
		}
		if test.fileActor {
			part, err := writer.CreateFormFile("actor", "actor.json")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(part, actorJSON(sessionB)); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.WriteField("actor", actorJSON(test.bodySession)); err != nil {
			t.Fatal(err)
		}
		if test.secondActor != "" {
			if err := writer.WriteField("actor", actorJSON(test.secondActor)); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return body.Bytes(), writer.FormDataContentType()
	}
	request := func(t *testing.T, path, contentType, key string, body io.Reader, size int, browser bool, run string) *http.Request {
		t.Helper()
		var r *http.Request
		if browser {
			r = withPerson(brokerRequest(t, http.MethodPost, path, nil, "", ""), brokerTestPerson)
		} else {
			r = caller.presenting(t, http.MethodPost, path, token, nil)
		}
		r.Body = io.NopCloser(body)
		r.ContentLength = int64(size)
		r.Header.Set("Content-Type", contentType)
		if key != "" {
			r.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		if run != "" {
			r.Header.Set(contracts.GoingRunHeader, run)
		}
		return r
	}
	keyRow := func(t *testing.T, key string) string {
		t.Helper()
		var row string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select to_jsonb(k)::text from request_keys k
			where login = $1 and idempotency_key = $2
		`, brokerTestPerson, key).Scan(&row); err != nil {
			t.Fatalf("read key %s: %v", key, err)
		}
		return row
	}
	versionCount := func(t *testing.T) int64 {
		t.Helper()
		return countRows(t, rig.database, `
			select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id
			where a.session_id = $1
		`, sessionA)
	}
	for _, test := range []repeatCase{
		{name: "expect-continue", bodySession: sessionA, expect: true, status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight},
		{name: "released-during-body-read", bodySession: sessionA, transition: "release", status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight},
		{name: "still-in-flight", bodySession: sessionA, status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight},
		{name: "saved-success-during-body-read", bodySession: sessionA, seed: true, transition: "settle", status: http.StatusCreated},
		{name: "recovered-success-during-body-read", bodySession: sessionA, seed: true, transition: "recover", status: http.StatusCreated},
		{name: "other-body-session-cannot-replay-browser-success", bodySession: sessionB, seed: true, transition: "settle", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "different-body-while-first-runs", bodySession: sessionA, seed: true, different: true, status: http.StatusUnprocessableEntity, code: contracts.IdempotencyKeyReused},
		{name: "different-body-after-first-settles", bodySession: sessionA, seed: true, different: true, transition: "settle", status: http.StatusUnprocessableEntity, code: contracts.IdempotencyKeyReused},
		{name: "query-b-overrides-body-a", bodySession: sessionA, query: actorQuery(sessionB), seed: true, transition: "settle", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "query-a-overrides-body-b", bodySession: sessionB, query: actorQuery(sessionA), seed: true, transition: "settle", status: http.StatusCreated},
		{name: "header-above-nextpart-limit", bodySession: sessionA, headerBytes: (10 << 20) + (256 << 10), seed: true, transition: "settle", status: http.StatusCreated},
		{name: "bad-query-with-admitted-actor", bodySession: sessionA, query: "x=;", seed: true, transition: "settle", status: http.StatusCreated},
		{name: "bad-query-with-wrong-actor", bodySession: sessionB, query: "x=;", seed: true, transition: "settle", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "empty-query-actor-masks-body-b", bodySession: sessionB, query: "actor=", seed: true, transition: "settle", status: http.StatusCreated},
		{name: "first-query-actor-wins", bodySession: sessionB, query: actorQuery(sessionA) + "&" + actorQuery(sessionB), seed: true, transition: "settle", status: http.StatusCreated},
		{name: "first-form-actor-admits", bodySession: sessionA, secondActor: sessionB, seed: true, transition: "settle", status: http.StatusCreated},
		{name: "first-form-actor-refuses", bodySession: sessionB, secondActor: sessionA, seed: true, transition: "settle", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "filename-bearing-actor-is-not-a-value", bodySession: sessionA, fileActor: true, seed: true, transition: "settle", status: http.StatusCreated},
		{name: "refused-run-kept-a", bodySession: sessionA, seed: true, refusedRun: true, status: http.StatusCreated},
		{name: "refused-run-kept-b", bodySession: sessionB, seed: true, refusedRun: true, status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "refused-run-recovery-a", bodySession: sessionA, seed: true, refusedRun: true, recoveryOnly: true, status: http.StatusCreated},
		{name: "refused-run-recovery-b", bodySession: sessionB, seed: true, refusedRun: true, recoveryOnly: true, status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
	} {
		t.Run(test.name, func(t *testing.T) {
			key := "agent-repeat-" + test.name
			path := target
			if test.query != "" {
				path += "?" + test.query
			}
			var run string
			if test.refusedRun {
				recorded, err := rig.served.recordGoingRequest(t.Context(), model.Actor{Kind: "user", ID: brokerTestPerson}, "", "Upload a file for this run.")
				if err != nil {
					t.Fatalf("record the browser's going run: %v", err)
				}
				run = recorded.ID
				runWindowAhead(t, rig.database, run)
			}
			body, contentType := multipartBody(t, test.name+".png", test, content)
			digestRequest := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
			digestRequest.Header.Set("Content-Type", contentType)
			digestRequest.SetPathValue("session_id", sessionA)
			if run != "" {
				digestRequest.Header.Set(contracts.GoingRunHeader, run)
			}
			digest := requestDigestOf(t, digestRequest, pattern)
			var seed *httptest.ResponseRecorder
			var landed artifactUploadResponse
			var savedHeaders, savedResponse []byte
			if test.seed {
				seedPath := target
				if query := digestRequest.URL.Query().Encode(); query != "" {
					seedPath += "?" + query
				}
				seed = rig.serve(request(t, seedPath, contentType, key, bytes.NewReader(body), len(body), true, run))
				if seed.Code != http.StatusCreated || replayed(seed) || seed.Header().Get(contracts.IdempotencyKeyHeader) != key {
					t.Fatalf("the same owner's browser seed: status=%d headers=%v body=%s, want a new keyed 201", seed.Code, seed.Header(), seed.Body.String())
				}
				landed = decodeBody[artifactUploadResponse](t, seed)
				if landed.Artifact.ID == "" || deref(landed.Artifact.SessionID) != sessionA || landed.Artifact.CreatedBy.Kind != "user" ||
					landed.Artifact.CreatedBy.ID != brokerTestPerson || landed.Version.Number != 1 {
					t.Fatalf("the browser seed = %+v, want its user's version 1 in session A", landed)
				}
				var savedDigest string
				var status int
				var committed, recoverable bool
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select request_digest, status, headers, response, committed_at is not null, recovery is not null
					from request_keys where login = $1 and idempotency_key = $2
				`, brokerTestPerson, key).Scan(&savedDigest, &status, &savedHeaders, &savedResponse, &committed, &recoverable); err != nil {
					t.Fatalf("read the browser's saved answer: %v", err)
				}
				if savedDigest != digest || status != http.StatusCreated || !bytes.Equal(savedResponse, seed.Body.Bytes()) || !committed || !recoverable {
					t.Fatalf("the browser key: digest=%q status=%d committed=%v recoverable=%v body=%s, want the original digest %q and recoverable saved 201 %s",
						savedDigest, status, committed, recoverable, savedResponse, digest, seed.Body.String())
				}
				if test.refusedRun {
					if test.recoveryOnly {
						loseAnswer(t, rig.database, key)
					}
					if tag, err := rig.database.Pool.Exec(t.Context(), `
						update going_requests set ends_at = now() - interval '1 second' where id = $1::uuid
					`, run); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("end the browser's going run: rows=%d err=%v", tag.RowsAffected(), err)
					}
					control := rig.serve(request(t, path, contentType, "", bytes.NewReader(body), len(body), false, run))
					if code, _ := refusalOf(t, control); control.Code != http.StatusNotFound || code != apicode.GoingRequestNotFound.V1Name() {
						t.Fatalf("the ended run without a held key: status=%d body=%s, want 404 %s", control.Code, control.Body.String(), apicode.GoingRequestNotFound.V1Name())
					}
				} else if tag, err := rig.database.Pool.Exec(t.Context(), `
					update request_keys set status = null, headers = null, response = null, leased_at = now()
					where login = $1 and idempotency_key = $2
				`, brokerTestPerson, key); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("hold the browser's key in flight: rows=%d err=%v", tag.RowsAffected(), err)
				}
			} else {
				holdKeyInFlight(t, rig.database, brokerTestPerson, key, target, digest)
			}
			if test.different {
				body, contentType = multipartBody(t, test.name+".png", test, append(bytes.Clone(content), '!'))
			}
			beforeArtifacts := countRows(t, rig.database, `select count(*) from artifacts where session_id = $1`, sessionA)
			beforeVersions, beforeKeys := versionCount(t), countRequestKeys(t, rig.database)
			beforeFiles, beforePuts := memory.Len(), memory.puts.Load()
			terminalRow := keyRow(t, key)
			observed, transitioned := 0, false
			wantObserved := 1
			if test.refusedRun {
				wantObserved = 0
			}
			rig.served.repeatFoundInFlight = func() { observed++ }
			sent := &agentUploadRepeatBody{Reader: bytes.NewReader(body)}
			sent.beforeRead = func() {
				if observed != wantObserved {
					t.Errorf("the body was read after %d in-flight observations, want %d", observed, wantObserved)
				}
			}
			sent.atEOF = func() {
				if observed != wantObserved {
					t.Errorf("the EOF hook ran after %d in-flight observations, want %d before changing the key", observed, wantObserved)
					return
				}
				switch test.transition {
				case "release":
					if tag, err := rig.database.Pool.Exec(t.Context(), `
						delete from request_keys where login = $1 and idempotency_key = $2
					`, brokerTestPerson, key); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("release the first request's key during the body read: rows=%d err=%v", tag.RowsAffected(), err)
					}
					terminalRow = ""
				case "settle":
					if tag, err := rig.database.Pool.Exec(t.Context(), `
						update request_keys set status = 201, headers = $3::jsonb, response = $4, leased_at = null
						where login = $1 and idempotency_key = $2
					`, brokerTestPerson, key, string(savedHeaders), savedResponse); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("settle the first request during the body read: rows=%d err=%v", tag.RowsAffected(), err)
					}
					terminalRow = keyRow(t, key)
				case "recover":
					loseAnswer(t, rig.database, key)
					terminalRow = keyRow(t, key)
				}
				transitioned = true
			}
			repeatRequest := request(t, path, contentType, key, sent, len(body), false, run)
			if test.expect {
				repeatRequest.Header.Set("Expect", "100-continue")
			}
			t.Setenv("TMPDIR", blockedSpool)
			repeat := rig.serve(repeatRequest)
			t.Setenv("TMPDIR", spool)
			if observed != wantObserved {
				t.Errorf("the repeat observed its key in flight %d times, want %d", observed, wantObserved)
			}
			if test.expect {
				if sent.reads != 0 || sent.read != 0 || sent.ended || transitioned {
					t.Errorf("Expect: 100-continue read calls=%d bytes=%d EOF=%v hook=%v, want no body read", sent.reads, sent.read, sent.ended, transitioned)
				}
			} else if sent.read != int64(len(body)) || !sent.ended || !transitioned {
				t.Errorf("the repeat read %d/%d bytes, EOF=%v hook=%v, want the whole body and its EOF hook", sent.read, len(body), sent.ended, transitioned)
			}
			if repeat.Code != test.status {
				t.Errorf("the repeat: status=%d headers=%v body=%s, want %d %s", repeat.Code, repeat.Header(), repeat.Body.String(), test.status, test.code)
			}
			if test.code != "" {
				code, message := refusalOf(t, repeat)
				if code != test.code || message == "" {
					t.Errorf("the repeat refusal: code=%q message=%q, want %s with an explanation", code, message, test.code)
				}
				if repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
					t.Errorf("the refusal carries replay=%q, want no replay", repeat.Header().Get(contracts.IdempotencyReplayedHeader))
				}
				if test.status == http.StatusForbidden && (!strings.Contains(message, "/api/v1/whoami") || strings.Contains(message, key)) {
					t.Errorf("the actor refusal %q, want the whoami remedy without the key", message)
				}
			}
			wantKey := key
			if test.status == http.StatusForbidden {
				wantKey = ""
			}
			if echoed := repeat.Header().Get(contracts.IdempotencyKeyHeader); echoed != wantKey {
				t.Errorf("the repeat echoes key %q, want %q", echoed, wantKey)
			}
			wantWait := ""
			if test.status == http.StatusConflict {
				wantWait = "1"
			}
			if wait := repeat.Header().Get("Retry-After"); wait != wantWait {
				t.Errorf("the repeat carries Retry-After %q, want %q", wait, wantWait)
			}
			if test.status == http.StatusCreated {
				requireReplayedUpload(t, landed, sentUpload{ResponseRecorder: repeat, readWhole: sent.read == int64(len(body))})
				if test.transition != "recover" && !test.recoveryOnly && !bytes.Equal(repeat.Body.Bytes(), savedResponse) {
					t.Errorf("the saved replay body=%s, want the browser's exact saved body %s", repeat.Body.String(), savedResponse)
				}
			}
			artifacts, versions := countRows(t, rig.database, `select count(*) from artifacts where session_id = $1`, sessionA), versionCount(t)
			if artifacts != beforeArtifacts || versions != beforeVersions || memory.Len() != beforeFiles || memory.puts.Load() != beforePuts {
				t.Errorf("the repeat wrote: artifacts=%d/%d versions=%d/%d files=%d/%d puts=%d/%d, want no new artifact, version or file write",
					artifacts, beforeArtifacts, versions, beforeVersions, memory.Len(), beforeFiles, memory.puts.Load(), beforePuts)
			}
			wantKeys := beforeKeys
			if test.transition == "release" && transitioned {
				wantKeys--
			}
			if keys := countRequestKeys(t, rig.database); keys != wantKeys {
				t.Errorf("the repeat left %d request keys, want %d without a new claim", keys, wantKeys)
			}
			if terminalRow == "" {
				if keys := countRows(t, rig.database, `select count(*) from request_keys where login = $1 and idempotency_key = $2`, brokerTestPerson, key); keys != 0 {
					t.Errorf("the released key has %d rows, want none until the next retry", keys)
				}
			} else if after := keyRow(t, key); after != terminalRow {
				t.Errorf("the repeat changed its terminal key row:\nbefore %s\nafter %s", terminalRow, after)
			}
			if held, err := os.ReadFile(blockedSpool); err != nil || string(held) != sentinel {
				t.Errorf("the no-temp sentinel: contents=%q err=%v, want its unchanged regular file", held, err)
			}
			if entries, err := os.ReadDir(spool); err != nil || len(entries) != 1 || entries[0].Name() != "not-a-directory" {
				t.Errorf("the repeat's temporary directory: entries=%v err=%v, want only the no-temp sentinel", entries, err)
			}
			if test.transition == "release" {
				rig.served.repeatFoundInFlight = nil
				retry := rig.serve(request(t, path, contentType, key, bytes.NewReader(body), len(body), false, run))
				if retry.Code != http.StatusCreated || retry.Header().Get(contracts.IdempotencyReplayedHeader) != "" || retry.Header().Get(contracts.IdempotencyKeyHeader) != key {
					t.Fatalf("the next retry after the release: status=%d headers=%v body=%s, want a new keyed 201", retry.Code, retry.Header(), retry.Body.String())
				}
				made := decodeBody[artifactUploadResponse](t, retry)
				if made.Artifact.ID == "" || deref(made.Artifact.SessionID) != sessionA || made.Artifact.CreatedBy.Kind != "session" ||
					made.Artifact.CreatedBy.ID != sessionA || made.Version.Number != 1 {
					t.Fatalf("the next retry wrote %+v, want session A's version 1", made)
				}
				requireSessionProven(t, "the next upload's author", made.Artifact.CreatedBy, true)
				read := rig.asPerson(t, http.MethodGet, "/api/v1/artifacts/"+made.Artifact.ID+"/versions/1", nil)
				if read.Code != http.StatusOK || !bytes.Equal(read.Body.Bytes(), content) {
					t.Errorf("read the next retry's file: status=%d bytes=%d, want all %d uploaded bytes", read.Code, read.Body.Len(), len(content))
				}
				artifacts, versions := countRows(t, rig.database, `select count(*) from artifacts where session_id = $1`, sessionA), versionCount(t)
				if artifacts != beforeArtifacts+1 || versions != beforeVersions+1 || memory.puts.Load() != beforePuts+1 || countRequestKeys(t, rig.database) != beforeKeys {
					t.Errorf("the next retry: artifacts=%d versions=%d puts=%d keys=%d, want exactly one new upload and its key",
						artifacts, versions, memory.puts.Load(), countRequestKeys(t, rig.database))
				}
			}
		})
	}
}
