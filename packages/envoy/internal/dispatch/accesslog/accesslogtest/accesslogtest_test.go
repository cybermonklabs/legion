package accesslogtest

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A value a caller wrote can hold what reads as more fields: a space, an =, a quote, a backslash, a
// line break. slog's text handler quotes such a value, and an empty one, and Fields reads each back
// whole, as one field in its place in the line with the text it was given; a word inside it that
// reads as key=value is no field of its own, and an empty value is a field that is there. Control:
// split at its spaces, the same line holds that word as a field of its own, so a reading that splits
// it there takes the word for a field.
func TestFieldsReadsAQuotedValueWholeAsOneField(t *testing.T) {
	t.Parallel()
	browser := "alice's browser web_tab=forged on a shared machine"
	tab := "tab \"quoted\" back\\slash\nnext=line"
	record := slog.NewRecord(time.Time{}, slog.LevelInfo, Message, 0)
	record.AddAttrs(
		slog.String("web_build", "/assets/index-a.js"),
		slog.String("web_browser", browser),
		slog.String("web_tab", tab),
		slog.String("web_read", ""),
		slog.Int("status", 200),
	)
	var written bytes.Buffer
	if err := slog.NewTextHandler(&written, nil).Handle(context.Background(), record); err != nil {
		t.Fatalf("slog's text handler did not write the line: %v", err)
	}
	line := strings.TrimSuffix(written.String(), "\n")
	if !slices.Contains(strings.Fields(line), "web_tab=forged") {
		t.Fatalf("control: the line %q holds no word web_tab=forged between its spaces, so this row proves nothing", line)
	}

	fields := Fields(t, line)
	want := []Field{
		{"level", "INFO"}, {"msg", Message}, {"web_build", "/assets/index-a.js"},
		{"web_browser", browser}, {"web_tab", tab}, {"web_read", ""}, {"status", "200"},
	}
	if !slices.Equal(fields, want) {
		t.Errorf("Fields(%q) = %q, want %q", line, fields, want)
	}
	for _, read := range []struct {
		key, value string
		held       bool
	}{
		{key: "web_tab", value: tab, held: true},
		{key: "web_read", value: "", held: true},
		{key: "caller", value: "", held: false},
	} {
		if value, held := Value(fields, read.key); value != read.value || held != read.held {
			t.Errorf("Value(Fields(%q), %q) = %q, %t; want %q, %t", line, read.key, value, held, read.value, read.held)
		}
	}
}

// fatalRecorder is a testing.TB whose Fatalf records why and ends the goroutine that calls it
// (runtime.Goexit), as a test's own does, without failing the test it wraps.
type fatalRecorder struct {
	testing.TB
	messages []string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
	runtime.Goexit()
}

// A line Fields cannot read as key=value pairs fails the test that reads it, naming the line,
// rather than yielding the fields it could read: an empty line, a word with no =, an empty key, a
// quoted key, a quoted value that does not end, a value the next field runs on from, and two
// spaces between fields.
func TestFieldsFailsALineItCannotRead(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		``,
		`level=INFO status`,
		`level=INFO =200`,
		`level=INFO "web tab"=x`,
		`level=INFO msg="dispatch: request`,
		`level=INFO msg="dispatch: request"status=200`,
		`level=INFO  status=200`,
	} {
		recorder := &fatalRecorder{TB: t}
		// What Fields answered, and whether it returned at all: its Fatalf ends the goroutine, whose
		// close then hands Receive the zero answer.
		type answer struct {
			fields   []Field
			returned bool
		}
		done := make(chan answer)
		go func() {
			defer close(done)
			done <- answer{Fields(recorder, line), true}
		}()
		if got := testwait.Receive(t, fmt.Sprintf("Fields(%q) to return or fail", line), done); got.returned {
			t.Errorf("Fields(%q) = %q, want it to fail the test", line, got.fields)
		}
		if len(recorder.messages) != 1 || !strings.Contains(recorder.messages[0], fmt.Sprintf("%q", line)) {
			t.Errorf("Fields(%q) failed with %q, want one failure naming the line", line, recorder.messages)
		}
	}
}
