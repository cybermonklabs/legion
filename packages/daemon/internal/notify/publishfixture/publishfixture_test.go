package publishfixture_test

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/notify/publishfixture"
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
