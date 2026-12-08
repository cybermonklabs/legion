package publishfixture_test

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/notify/publishfixture"
)

// writeFiles writes each file of files, by name, into dir.
func writeFiles(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// gzipped is data gzipped.
func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return zipped.Bytes()
}

// Read gives the bytes of the request body a fixture saved: an inline body compacted, and the
// bytes of the gzipped file beside the fixture that body_gzip names as they are, uncompacted.
func TestReadGivesTheRequestBodyTheFixtureSaved(t *testing.T) {
	t.Parallel()
	zippedBody := []byte("{\"topic\": \"notifications.role.r\", \"keep\": false}\n")
	dir := t.TempDir()
	writeFiles(t, dir, map[string][]byte{
		"inline.json":            []byte("{\n  \"answer\": \"inline\",\n  \"request\": {\n    \"body\": {\n      \"topic\": \"notifications.role.r\",\n      \"keep\": false\n    }\n  }\n}\n"),
		"zipped.json":            []byte(`{"answer": "zipped", "request": {"body_gzip": "zipped.request.json.gz"}}`),
		"zipped.request.json.gz": gzipped(t, zippedBody),
	})
	for id, want := range map[string]string{
		"inline": `{"topic":"notifications.role.r","keep":false}`,
		"zipped": string(zippedBody),
	} {
		fixture, body, err := publishfixture.Read(dir, id)
		if err != nil || fixture.Answer != id || string(body) != want {
			t.Errorf("Read(%s) answered the answer %q, the body %q and %v; want %q, %q and no error", id, fixture.Answer, body, err, id, want)
		}
	}
}

// Read refuses a fixture that holds a member Fixture has no field for, or a second JSON value;
// where the fixture decodes and the gzipped body it names is missing, it answers the fixture with
// an error that is fs.ErrNotExist.
func TestReadRefusesWhatTheFormatDoesNotHold(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFiles(t, dir, map[string][]byte{
		"extra.json":   []byte(`{"answer": "extra", "request": {"body": {}}, "published": {"holder": ""}}`),
		"twice.json":   []byte(`{"answer": "twice", "request": {"body": {}}} {}`),
		"missing.json": []byte(`{"answer": "missing", "request": {"body_gzip": "missing.request.json.gz"}}`),
	})
	if _, _, err := publishfixture.Read(dir, "extra"); err == nil || !strings.Contains(err.Error(), `unknown field "published"`) {
		t.Errorf("Read of a fixture holding published answered %v, want the unknown field named", err)
	}
	if _, _, err := publishfixture.Read(dir, "twice"); err == nil || !strings.Contains(err.Error(), "more than one JSON value") {
		t.Errorf("Read of a fixture holding two JSON values answered %v, want a refusal", err)
	}
	fixture, body, err := publishfixture.Read(dir, "missing")
	if !errors.Is(err, fs.ErrNotExist) || fixture.Answer != "missing" || body != nil {
		t.Errorf("Read of a fixture whose gzipped body is missing answered the answer %q, the body %q and %v; want the fixture, no body and fs.ErrNotExist", fixture.Answer, body, err)
	}
}

// Read gives back what Write wrote: the fixture as it was given, with the digest of its request
// body, and the body's own bytes, inline where it is no larger than 256 KiB and gzipped in
// <answer>.request.json.gz beside the fixture where it is larger. The response body's "<" and "&"
// are written as they are, not escaped.
func TestReadGivesBackWhatWriteWrote(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for id, body := range map[string][]byte{
		"inline": []byte(`{"topic":"notifications.role.r","message":"a \u003cb\u003e","keep":false}`),
		"zipped": []byte(`{"topic":"notifications.role.r","payload":"` + strings.Repeat("x", 256<<10) + `"}`),
	} {
		written := publishfixture.Fixture{
			Answer: id, Listener: "listener", Base: "base", Command: "capture.sh listener", Run: "run",
			Request: publishfixture.Request{Method: "POST", Path: "/v1/messages/publish",
				Headers: map[string]string{"Host": "127.0.0.1:1", "Content-Type": "application/json"}},
			Response: publishfixture.Response{Status: 421,
				Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"error":"<&>"}` + "\n"},
		}
		if err := publishfixture.Write(dir, written, body); err != nil {
			t.Fatalf("Write(%s): %v", id, err)
		}
		read, readBody, err := publishfixture.Read(dir, id)
		if err != nil {
			t.Fatalf("Read(%s): %v", id, err)
		}
		if !bytes.Equal(readBody, body) {
			t.Errorf("Read(%s) gave a body of %d bytes, not the %d bytes written", id, len(readBody), len(body))
		}
		digest := sha256.Sum256(body)
		wantZipped := ""
		if id == "zipped" {
			wantZipped = id + ".request.json.gz"
		}
		if read.Request.BodySHA256 != hex.EncodeToString(digest[:]) || read.Request.BodyGzip != wantZipped || (wantZipped != "") != (read.Request.Body == nil) {
			t.Errorf("Read(%s) gave body_sha256 %q, body_gzip %q and an inline body of %d bytes; want the body's digest, %q and the body inline only where body_gzip is empty",
				id, read.Request.BodySHA256, read.Request.BodyGzip, len(read.Request.Body), wantZipped)
		}
		read.Request.Body, read.Request.BodyGzip, read.Request.BodySHA256 = nil, "", ""
		if !reflect.DeepEqual(read, written) {
			t.Errorf("Read(%s) gave %+v, want %+v", id, read, written)
		}
		raw, err := os.ReadFile(filepath.Join(dir, id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(raw, []byte(`<&>`)) {
			t.Errorf("Write(%s) escaped the response body's \"<&>\":\n%s", id, raw)
		}
	}
}
