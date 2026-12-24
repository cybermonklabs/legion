package logmask

import (
	"log"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var slogsOwnHandler = slog.Default().Handler()

var logLockHeld bool

func keepTheDefaults(t *testing.T) {
	if logLockHeld {
		t.Fatal("an earlier row left the log package's lock held for good, so this row cannot run")
	}
	previous, output, flags := slog.Default(), log.Writer(), log.Flags()
	t.Cleanup(func() {
		if !logLockHeld {
			slog.SetDefault(previous)
			log.SetOutput(output)
			log.SetFlags(flags)
		}
	})
}

func TestSetDefaultLeavesTheLogPackageAloneForSlogsOwnHandler(t *testing.T) {
	for _, c := range []struct {
		name    string
		handler slog.Handler
	}{
		{"slog's own handler", slogsOwnHandler},
		{"a copy of it from WithAttrs", slogsOwnHandler.WithAttrs(nil)},
		{"a copy of it from WithGroup", slogsOwnHandler.WithGroup("g")},
	} {
		t.Run(c.name, func(t *testing.T) {
			keepTheDefaults(t)
			var out logtest.Buffer
			log.SetOutput(&out)
			log.SetFlags(0)
			SetDefault(c.handler)
			done := make(chan struct{})
			go func() {
				defer close(done)
				log.Print("a line of the log package")
				slog.Info("a line of slog")
			}()
			// A log package pointed at slog's own handler waits on its own lock for good, so the
			// lines never return and the wait fails naming them. Until they return the lock counts
			// as held for good, so a later row, which would wait on it too, says so and stops.
			logLockHeld = true
			testwait.Receive(t, "log.Print and a line of slog to return: a log package that writes into slog's own handler, which writes back through the log package, waits on its own lock", done)
			logLockHeld = false
			written := out.String()
			if strings.Count(written, "a line of the log package") != 1 || strings.Count(written, "INFO a line of slog") != 1 {
				t.Fatalf("the log package wrote %q; want each line once", written)
			}
		})
	}
}

// TestSetDefaultPointsTheLogPackageAtTheHandler: given any other handler, SetDefault makes it the
// default logger's and points the log package at it with no flags through StandardLog. slog's own
// writer for the log package, which slog.SetDefault alone installs, writes each write as one INFO
// line of the same handler too, so the rows read what only StandardLog does: the bytes a line
// quotes from a peer hidden, a first line cut to answer.FieldBytes, and the rest of a write its
// stack, each with no date of the log package's own before its text.
func TestSetDefaultPointsTheLogPackageAtTheHandler(t *testing.T) {
	keepTheDefaults(t)
	var out logtest.Buffer
	log.SetFlags(log.LstdFlags)
	SetDefault(slog.NewJSONHandler(&out, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	log.Printf("starting with %q", realValue)
	log.Print(strings.Repeat("y", 300) + "\nsecond line")
	slog.Info("a line of slog")
	want := `{"level":"INFO","msg":"starting with \"[service bytes not shown]\""}` + "\n" +
		`{"level":"INFO","msg":"` + strings.Repeat("y", answer.FieldBytes) + `","stack":"second line"}` + "\n" +
		`{"level":"INFO","msg":"a line of slog"}` + "\n"
	if out.String() != want {
		t.Fatalf("the handler wrote %q; want %q", out.String(), want)
	}
}
