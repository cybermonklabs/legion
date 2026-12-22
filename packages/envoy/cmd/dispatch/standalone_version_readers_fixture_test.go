//go:build basebuild

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	standaloneFileText = "This paragraph is the bytes of a stored JSON file: no version of the document ever held it as Markdown."
	standaloneDataText = "This paragraph is the bytes of data.json, uploaded as a file: no version of a document ever held it."
	standaloneSecond   = "Version two: the document's own Markdown, which the version route answers as JSON."
	standaloneActor    = `{"kind":"session","id":"standalone-version-readers"}`
	standaloneTime     = "2006-01-02T15:04:05.000000Z"
)

type standaloneReaderSpec struct {
	project string
	name    string
	issue   string
	id      string
	mime    string
	stored  []byte
	second  string
}

type standaloneReaderFixture struct {
	proof     *standaloneReaderProof
	process   *dispatchProcess
	tokenFile string
	specs     []standaloneReaderSpec
	dataID    string
	data      []byte
	from      string
	at        string
	windowEnd string
	later     string
	to        string
}

type standaloneDocumentVersion struct {
	Markdown  *string   `json:"markdown"`
	Number    int       `json:"number"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
}

func (proof *standaloneReaderProof) fixture(t *testing.T, binary, commit string) *standaloneReaderFixture {
	t.Helper()
	ctx := testwait.Context(t)
	// Open's migrated, file-copy clone and its cleanup belong to this run. Its cleanup is
	// registered before any process cleanup, so the exact server child is waited on first.
	database := storetest.Open(t)
	var bearer [32]byte
	if _, err := rand.Read(bearer[:]); err != nil {
		t.Fatal(err)
	}
	proof.token = hex.EncodeToString(bearer[:])
	fixture := &standaloneReaderFixture{proof: proof, tokenFile: filepath.Join(proof.work, "token")}
	standaloneWriteFile(t, fixture.tokenFile, []byte(proof.token+"\n"))
	// Registered before Start's kill-and-wait cleanup: even a fixture failure keeps the whole
	// process output, after Wait, and before storetest closes and drops the database.
	t.Cleanup(func() {
		if fixture.process != nil {
			proof.keep(t, "dispatch.log", []byte(fixture.process.Output.String()))
			proof.keepJSON(t, "dispatch-process.json", map[string]any{
				"pid":  fixture.process.Cmd.Process.Pid,
				"exit": fixture.process.Cmd.ProcessState.ExitCode(),
			})
		}
	})
	// The version pass stays off: the fixture turns version 1 into a file version by an update of
	// its row, which a delta form row the pass had written first would make read as a delta.
	fixture.process = startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Binary: binary, Env: map[string]string{"DISPATCH_AGENT_TOKEN": proof.token, "DISPATCH_VERSION_PASS": "off"},
	})
	fixture.process.waitHealthy(t)
	health := fixture.call(t, "health", http.MethodGet, "/healthz", "", http.StatusOK)
	if got := standaloneJSON[struct {
		Commit string `json:"commit"`
	}](t, health.body).Commit; got != commit {
		t.Fatalf("Dispatch serves commit %q, want the checkout's actual %s", got, commit)
	}
	// Header identity is the process harness's real local identity. It records this run's alice,
	// but mints no cookie that evidence could accidentally retain.
	signedIn := fixture.process.send(t, http.MethodGet, "/auth/whoami", "", asUser(dispatchTestLogin))
	proof.keep(t, "answers/signin.http", rawAnswer(signedIn))
	if signedIn.status != http.StatusOK {
		t.Fatalf("record the fixture's person: %s", signedIn)
	}
	fixture.from = standaloneDatabaseTime(t, ctx, database).Add(-time.Minute).Format(standaloneTime)
	shaped := func(text string) []byte {
		return append([]byte(encodeJSON(t, struct {
			Markdown string `json:"markdown"`
			SHA256   string `json:"sha256"`
			Number   int    `json:"number"`
			Blocks   []any  `json:"blocks"`
		}{Markdown: text, SHA256: standaloneSHA([]byte(text)), Number: 1, Blocks: []any{}})), '\n')
	}
	fixture.data = shaped(standaloneDataText)
	fixture.specs = []standaloneReaderSpec{
		{project: "SFJ", name: "json-file", mime: "application/json", stored: shaped(standaloneFileText)},
		{project: "SFZ", name: "json-empty", mime: "application/json", stored: []byte("{\"markdown\":\"\",\"number\":1,\"blocks\":[]}\n")},
		{project: "SFB", name: "bytes", mime: "application/pdf", stored: []byte("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n1 0 obj\n<< /Type /Catalog >>\nendobj\n")},
		{project: "SFE", name: "empty-markdown"},
	}
	var newestFirst time.Time
	for index := range fixture.specs {
		spec := &fixture.specs[index]
		fixture.call(t, "create-project-"+spec.project, http.MethodPost, "/api/v1/projects", encodeJSON(t, map[string]any{
			"key": spec.project, "name": "Stored file versions " + spec.project,
			"default_assignee": dispatchTestLogin, "actor": standaloneJSON[any](t, []byte(standaloneActor)),
		}), http.StatusCreated)
		body := map[string]any{
			"project": spec.project, "title": "A spec whose version 1 holds a stored file, " + spec.project,
			"actor": standaloneJSON[any](t, []byte(standaloneActor)),
		}
		if spec.project == "SFE" {
			body["title"] = "A spec made empty"
		} else {
			body["spec"] = "# Spec of " + spec.project + "\n\nVersion one, written as Markdown; the run then gives this version a stored file's row.\n"
		}
		created := fixture.call(t, "create-issue-"+spec.project, http.MethodPost, "/api/v1/issues", encodeJSON(t, body), http.StatusCreated)
		issue := standaloneJSON[struct {
			Key string `json:"key"`
			ID  string `json:"primary_artifact_id"`
		}](t, created.body)
		if issue.Key == "" || issue.ID == "" {
			t.Fatalf("%s create named no issue and spec: %s", spec.project, created)
		}
		spec.issue, spec.id = issue.Key, issue.ID
		first := fixture.waitVersion(t, spec.id, 1)
		version := fixture.document(t, spec.project+"-initial-v1", first, 1)
		if version.CreatedAt.IsZero() {
			t.Fatalf("%s version 1 names no creation time", spec.project)
		}
		if version.CreatedAt.After(newestFirst) {
			newestFirst = version.CreatedAt
		}
		if spec.project == "SFE" {
			if *version.Markdown != "" {
				t.Fatalf("SFE version 1 is %q, want genuinely empty Markdown", *version.Markdown)
			}
			spec.second = standaloneSecond + "\n"
		} else {
			spec.second = strings.TrimSuffix(*version.Markdown, "\n") + "\n\n" + standaloneSecond + "\n"
		}
	}
	fixture.uploadData(t)
	// Version choice uses strict Before; obtain each boundary from the database's own clock,
	// after the preceding writes and strictly before any next write. No fixed sleep makes a cut.
	at := standaloneAfter(t, ctx, database, newestFirst)
	fixture.at = at.Format(standaloneTime)
	standaloneAfter(t, ctx, database, at)
	for _, spec := range fixture.specs {
		fixture.call(t, "edit-"+spec.project, http.MethodPost, "/api/v1/artifacts/"+spec.id+"/edits", encodeJSON(t, map[string]any{
			"ops":   []any{map[string]any{"op": "insert", "after": "end", "markdown": standaloneSecond}},
			"actor": standaloneJSON[any](t, []byte(standaloneActor)),
		}), http.StatusOK)
		version := fixture.document(t, spec.project+"-written-v2", fixture.waitVersion(t, spec.id, 2), 2)
		if !version.CreatedAt.After(at) || *version.Markdown != spec.second {
			t.Fatalf("%s v2 at %s is %q, want after %s and exactly %q", spec.project, version.CreatedAt, *version.Markdown, at, spec.second)
		}
	}

	// One historical-state setup of three row updates. Today's upload route cannot create a
	// byte-backed historical version of a role document.
	const setup = `update artifact_versions
   set markdown = null, content = $2, mime = $3, size = $4, sha256 = $5
 where artifact_id = $1::uuid and number = 1`
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var seeded []map[string]any
	for _, spec := range fixture.specs[:3] {
		result, err := tx.Exec(ctx, setup, spec.id, spec.stored, spec.mime, len(spec.stored), standaloneSHA(spec.stored))
		if err != nil || result.RowsAffected() != 1 {
			t.Fatalf("historical v1 setup of %s: %v, rows %d", spec.issue, err, result.RowsAffected())
		}
		seeded = append(seeded, map[string]any{
			"issue": spec.issue, "artifact": spec.id, "mime": spec.mime,
			"size": len(spec.stored), "sha256": standaloneSHA(spec.stored),
		})
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	proof.keepJSON(t, "historical-setup.json", map[string]any{"statement": setup, "rows": seeded})
	t.Log("fixture: the one direct write: three historical role-document v1 rows, in one run-owned transaction")

	var newest time.Time
	if err := database.Pool.QueryRow(ctx, `select greatest((select max(created_at) from events), (select max(created_at) from artifact_versions))`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	// count.py compares RFC 3339 strings. Put the upper boundary in a later whole second,
	// including when a stored timestamp's zero fraction is omitted by the JSON encoder.
	windowEnd := standaloneAfter(t, ctx, database, newest.Truncate(time.Second).Add(time.Second))
	fixture.windowEnd = windowEnd.Format(standaloneTime)
	fixture.later = standaloneAfter(t, ctx, database, windowEnd).Format(standaloneTime)
	fixture.to = fixture.windowEnd
	// The count walks the global feed, while replay walks each issue's feed. Wait for all four
	// v2 facts on both actual routes, not for an assumed horizon delay.
	fixture.waitVersionEvents(t, "/api/v1/events/log?limit=1000", "global-events", fixture.specs)
	for _, spec := range fixture.specs {
		fixture.waitVersionEvents(t, "/api/v1/issues/"+spec.issue+"/events?limit=200", spec.project+"-events", []standaloneReaderSpec{spec})
	}
	for _, spec := range fixture.specs {
		first := fixture.waitVersion(t, spec.id, 1)
		if spec.stored != nil {
			fixture.attachment(t, spec.project+"-v1", first, spec.mime, spec.stored)
		} else {
			version := fixture.document(t, spec.project+"-v1", first, 1)
			if *version.Markdown != "" {
				t.Fatalf("empty Markdown changed to %q", *version.Markdown)
			}
		}
		version := fixture.document(t, spec.project+"-v2", fixture.waitVersion(t, spec.id, 2), 2)
		if *version.Markdown != spec.second {
			t.Fatalf("%s v2 Markdown %q, want exact bytes %q", spec.project, *version.Markdown, spec.second)
		}
	}
	fixture.attachment(t, "data-json-v1", fixture.waitVersion(t, fixture.dataID, 1), "application/json", fixture.data)
	proof.keepJSON(t, "fixture.json", map[string]any{
		"specs": fixture.specsForEvidence(), "data_id": fixture.dataID,
		"from": fixture.from, "at": fixture.at, "window_end": fixture.windowEnd, "later": fixture.later, "to": fixture.to,
	})
	return fixture
}

func (fixture *standaloneReaderFixture) specsForEvidence() []map[string]any {
	var specs []map[string]any
	for _, spec := range fixture.specs {
		specs = append(specs, map[string]any{
			"project": spec.project, "case": spec.name, "issue": spec.issue, "artifact": spec.id, "v2_markdown": spec.second,
		})
	}
	return specs
}

func (fixture *standaloneReaderFixture) call(t *testing.T, label, method, path, body string, status int) httpAnswer {
	t.Helper()
	answer := fixture.process.send(t, method, path, body, http.Header{"Authorization": {"Bearer " + fixture.proof.token}})
	fixture.proof.keepJSON(t, "answers/"+label+".request.json", map[string]string{"method": method, "path": path, "body": body})
	fixture.proof.keep(t, "answers/"+label+".http", rawAnswer(answer))
	if answer.status != status {
		t.Fatalf("fixture %s %s: %s, want HTTP %d", method, path, answer, status)
	}
	return answer
}

func (fixture *standaloneReaderFixture) waitVersion(t *testing.T, id string, number int) httpAnswer {
	t.Helper()
	path := standaloneVersionPath(id, number)
	return testwait.Until(t, "the server to answer "+path, func() (httpAnswer, bool) {
		answer := fixture.process.send(t, http.MethodGet, path, "", http.Header{"Authorization": {"Bearer " + fixture.proof.token}})
		if answer.status != http.StatusOK && answer.status != http.StatusNotFound {
			t.Fatalf("wait for version: %s: %s", path, answer)
		}
		return answer, answer.status == http.StatusOK
	})
}

func (fixture *standaloneReaderFixture) document(t *testing.T, label string, answer httpAnswer, number int) standaloneDocumentVersion {
	t.Helper()
	fixture.proof.keep(t, "answers/"+label+".http", rawAnswer(answer))
	kind, _, err := mime.ParseMediaType(answer.header.Get("Content-Type"))
	version := standaloneJSON[standaloneDocumentVersion](t, answer.body)
	if err != nil || kind != "application/json" || answer.header.Get("Content-Disposition") != "" || version.Markdown == nil || version.Number != number {
		t.Fatalf("fixture %s is no JSON document v%d: %s, headers %v", label, number, answer, answer.header)
	}
	if version.SHA256 != standaloneSHA([]byte(*version.Markdown)) {
		t.Fatalf("fixture %s Markdown bytes do not match the route's sha256", label)
	}
	return version
}

func (fixture *standaloneReaderFixture) attachment(t *testing.T, label string, answer httpAnswer, wantType string, want []byte) {
	t.Helper()
	fixture.proof.keep(t, "answers/"+label+".http", rawAnswer(answer))
	kind, _, typeErr := mime.ParseMediaType(answer.header.Get("Content-Type"))
	disposition, _, dispositionErr := mime.ParseMediaType(answer.header.Get("Content-Disposition"))
	if answer.status != http.StatusOK || typeErr != nil || kind != wantType || dispositionErr != nil || disposition != "attachment" || !bytes.Equal(answer.body, want) {
		t.Fatalf("fixture %s: HTTP %d, headers %v, bytes sha256=%s; want attachment of %s and exact sha256=%s", label, answer.status, answer.header, standaloneSHA(answer.body), wantType, standaloneSHA(want))
	}
}

func (fixture *standaloneReaderFixture) uploadData(t *testing.T) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for name, value := range map[string]string{"name": "data.json", "actor": standaloneActor} {
		if err := writer.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	part, err := writer.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="data.json"`},
		"Content-Type":        {"application/json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(fixture.data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/issues/" + fixture.specs[3].issue + "/artifacts"
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, fixture.process.url(path), &body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Authorization", "Bearer "+fixture.proof.token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	answer := httpAnswer{status: response.StatusCode, header: response.Header, body: data}
	fixture.proof.keep(t, "answers/upload-data.http", rawAnswer(answer))
	fixture.proof.keep(t, "files/data.json", fixture.data)
	uploaded := standaloneJSON[struct {
		Artifact struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"artifact"`
	}](t, data)
	if answer.status != http.StatusCreated || uploaded.Artifact.Kind != "file" || uploaded.Artifact.ID == "" {
		t.Fatalf("data.json upload through %s: %s, want a real file", path, answer)
	}
	fixture.dataID = uploaded.Artifact.ID
}

func (fixture *standaloneReaderFixture) waitVersionEvents(t *testing.T, path, label string, specs []standaloneReaderSpec) {
	t.Helper()
	answer := testwait.Until(t, "v2 facts on "+path, func() (httpAnswer, bool) {
		answer := fixture.process.send(t, http.MethodGet, path, "", http.Header{"Authorization": {"Bearer " + fixture.proof.token}})
		if answer.status != http.StatusOK {
			t.Fatalf("read version event barrier: %s: %s", path, answer)
		}
		events := standaloneJSON[[]struct {
			Type    string `json:"type"`
			Payload struct {
				Artifact string `json:"artifact_id"`
				Version  struct {
					Number int `json:"number"`
				} `json:"version"`
			} `json:"payload"`
		}](t, answer.body)
		for _, spec := range specs {
			found := false
			for _, event := range events {
				found = found || event.Type == "artifact.version" && event.Payload.Artifact == spec.id && event.Payload.Version.Number == 2
			}
			if !found {
				return answer, false
			}
		}
		return answer, true
	})
	fixture.proof.keep(t, "answers/"+label+".http", rawAnswer(answer))
}

func standaloneDatabaseTime(t *testing.T, ctx context.Context, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	return now.UTC().Truncate(time.Microsecond)
}

func standaloneAfter(t *testing.T, ctx context.Context, database *store.Store, before time.Time) time.Time {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("database clock strictly after %s", before.Format(time.RFC3339Nano)), func() (time.Time, bool) {
		now := standaloneDatabaseTime(t, ctx, database)
		return now, now.After(before)
	})
}
