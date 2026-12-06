package privacy_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(testpg.Main("legion_privacy_output_test", m.Run))
}

func TestOutputIdentifiersKeepOnlyTheClosedIdentifierTable(t *testing.T) {
	t.Parallel()
	// This list is independent of IdentifierKeys: an accidental expansion must be reviewed as
	// an output-policy change, rather than silently changing both producer and expectation.
	keys := strings.Fields("project issue role claim session pod sandbox phase state closing_since repository branch head code count duration generation incarnation delivery round sequence pid length")
	if len(privacy.IdentifierKeys) != len(keys) {
		t.Fatalf("identifier table contains %d keys, want %d", len(privacy.IdentifierKeys), len(keys))
	}
	for _, key := range keys {
		if !privacy.IdentifierKeys[key] {
			t.Errorf("identifier key %q is absent", key)
		}
	}
	for _, content := range []string{"error", "err", "reason", "text", "body", "line", "path", "url", "unknown", "nested"} {
		t.Run(content, func(t *testing.T) {
			t.Parallel()
			fields := map[string]any{"time": "2026-12-01T00:00:00Z", "level": "ERROR", "msg": "constant daemon message"}
			for _, key := range keys {
				fields[key] = "identifier-" + key
			}
			fields[content] = map[string]any{"text": "content-sentinel\x00", "project": "not-an-identifier-at-the-top-level"}
			line, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			line = append(line, '\n')
			got, held := privacy.Identifiers(line)
			if !held {
				t.Fatalf("%s was not classified as content", content)
			}
			delete(fields, content)
			want, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			want = append(want, '\n')
			if !bytes.Equal(got, want) {
				t.Fatalf("identifiers = %s, want %s", got, want)
			}
		})
	}
}

func TestOutputIdentifiersPreserveIdentifierOnlyBytes(t *testing.T) {
	t.Parallel()
	line := []byte("{ \"time\" : \"2026-12-01T00:00:00Z\", \"level\":\"INFO\", \"msg\":\"constant message\", \"project\":\"OUTP\", \"count\":2 }\r\n")
	got, content := privacy.Identifiers(line)
	if content || !bytes.Equal(got, line) {
		t.Fatalf("identifier-only line = %q, content %t; want its original bytes %q", got, content, line)
	}
}

func TestOutputIdentifiersReplaceEveryNonSlogLineWithItsByteLength(t *testing.T) {
	t.Parallel()
	for _, line := range [][]byte{
		[]byte("panic: raw-sentinel\n"), []byte("raw\x00sentinel\r\n"), {0xff, 0, '\n'},
		[]byte(`{"msg":"not slog","project":"OUTP","text":"sentinel"}`),
		[]byte("[\"not slog\"]\n"), []byte("null\n"), []byte("\n"),
	} {
		got, content := privacy.Identifiers(line)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(got, &fields); err != nil {
			t.Fatal(err)
		}
		var length int
		if err := json.Unmarshal(fields["length"], &length); err != nil {
			t.Fatal(err)
		}
		if !content || length != len(line) || len(fields) != 3 || fields["level"] == nil || fields["msg"] == nil {
			t.Fatalf("non-slog line %q = %s, content %t; want length %d alone", line, got, content, len(line))
		}
		if bytes.Contains(got, []byte("sentinel")) {
			t.Fatalf("raw text passed as metadata: %s", got)
		}
	}
}

func TestExternalLogAdaptersNeverPutContentInTheMessage(t *testing.T) {
	t.Parallel()
	var output testlog.Buffer
	handler := slog.NewJSONHandler(&output, nil)
	log := slog.New(privacy.ContentHandler{Handler: handler}.WithAttrs([]slog.Attr{slog.String("project", "OUTP")}))
	log.Error("klog-message-sentinel", "error", errors.New("klog-error-sentinel"))
	writer := privacy.LogWriter{Log: slog.New(handler)}
	text := []byte("standard-log-sentinel\x00\n")
	if n, err := writer.Write(text); err != nil || n != len(text) {
		t.Fatalf("standard log Write = %d, %v", n, err)
	}
	for line := range strings.Lines(output.String()) {
		identifiers, content := privacy.Identifiers([]byte(line))
		if !content || bytes.Contains(identifiers, []byte("sentinel")) {
			t.Fatalf("external log adapter produced a metadata-only content line: %s -> %s", line, identifiers)
		}
	}
	if strings.Count(output.String(), "sentinel") != 3 {
		t.Fatalf("the adapters did not receive each content source: %s", output.String())
	}
}

func TestOutputGateReplaysLargeAndBinaryLinesWithoutChangingOneByte(t *testing.T) {
	t.Parallel()
	dsn := testpg.Clone(t, "legion_output_exact_bytes")
	held, err := store.OpenHeldOutput(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	var output testlog.Buffer
	gate := privacy.NewOutputGate(privacy.OutputOptions{Store: held, Output: &output, Project: "OUTP"})
	done := make(chan error, 1)
	go func() { done <- gate.Copy(reader) }()
	// More than one ReadSlice fragment, invalid UTF-8, embedded NUL, CRLF, a blank line,
	// and EOF without a final newline all have to survive durable storage and public replay.
	want := bytes.Repeat([]byte("long-line-sentinel\x00"), privacy.OutputChunkMax/4)
	want = append(want, []byte("\r\n\nshort\x00line\nlast\xff\x00without-newline")...)
	written := make(chan error, 1)
	go func() {
		_, err := writer.Write(want)
		if err == nil {
			err = writer.Close()
		}
		written <- err
	}()
	if err := testwait.Receive(t, "all binary bytes reach the real pipe", written); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the pipe's EOF persists its final unterminated line", done); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 {
		t.Fatalf("unread state wrote %d bytes", output.Len())
	}
	_, size, err := held.Stats(testwait.Context(t))
	if err != nil || size != int64(len(want)) {
		t.Fatalf("held bytes = %d, %v; want %d", size, err, len(want))
	}
	// A new parent, with no in-memory copy of those fragments, reads the same real queue.
	held.Close()
	reopened, err := store.OpenHeldOutput(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	secondReader, secondWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer secondReader.Close()
	if err := secondWriter.Close(); err != nil {
		t.Fatal(err)
	}
	next := privacy.NewOutputGate(privacy.OutputOptions{Store: reopened, Output: &output, Project: "OUTP"})
	next.Observe(privacy.Read{At: time.Now(), Privacy: dispatch.Privacy{Project: "OUTP", State: dispatch.PrivacyPublic}})
	if err := next.Copy(secondReader); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal([]byte(output.String()), want) {
		t.Fatalf("public restart changed bytes: got %d, want %d", output.Len(), len(want))
	}
	count, size, err := reopened.Stats(testwait.Context(t))
	if err != nil || count != 0 || size != 0 {
		t.Fatalf("replayed queue = %d lines, %d bytes, %v", count, size, err)
	}
}
