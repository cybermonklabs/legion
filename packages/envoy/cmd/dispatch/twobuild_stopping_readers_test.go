//go:build twobuild

package main

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
)

func TestTwoBuildStoppingReadPredicates(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name    string
		handler func(io.Writer) slog.Handler
		current bool
	}{
		{"text", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }, false},
		{"slogJSON", func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) }, false},
		{"Cloud", logging.NewCloudHandler, true},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			render := func(t *testing.T, message string, attrs ...slog.Attr) string {
				t.Helper()
				var written strings.Builder
				record := slog.NewRecord(time.Date(2026, 12, 18, 17, 51, 17, 21_000_000, time.UTC), slog.LevelInfo, message, 0)
				record.AddAttrs(attrs...)
				if err := form.handler(&written).Handle(context.Background(), record); err != nil {
					t.Fatal(err)
				}
				return written.String()
			}
			for _, build := range []struct {
				name    string
				earlier bool
			}{
				{"current", false},
				{"olderbuild", true},
			} {
				t.Run(build.name, func(t *testing.T) {
					t.Parallel()
					process := func(t *testing.T, output string) *dispatchProcess {
						t.Helper()
						p := &dispatchProcess{Process: &cmdtest.Process{Output: &cmdtest.LockedBuffer{}}, earlierBuild: build.earlier}
						if _, err := io.WriteString(p.Output, output); err != nil {
							t.Fatal(err)
						}
						return p
					}
					check := func(name string, want lineWant, output string, match bool) {
						t.Run(name, func(t *testing.T) {
							t.Parallel()
							if got := process(t, output).loggedLine(want); got != match {
								t.Errorf("logged(%s) = %t, want %t, for %q", want, got, match, output)
							}
						})
					}
					shutdown := render(t, "dispatch: shutting down")
					for _, row := range []struct {
						name, output string
						match        bool
					}{
						{"complete", shutdown, true},
						{"wrongmessage", render(t, "dispatch: shutting down soon"), false},
						{"message-suffix", render(t, "not dispatch: shutting down"), false},
						{"message-in-other-field", render(t, "dispatch: stopping", slog.String("detail", "dispatch: shutting down")), false},
						{"incomplete", strings.TrimSuffix(shutdown, "\n"), false},
					} {
						check("shutdown/"+row.name, logLine("dispatch: shutting down"), row.output, row.match && (form.current || build.earlier))
					}
				})
			}
		})
	}
}
