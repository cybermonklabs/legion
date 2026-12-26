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
	}{
		{"text", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }},
		{"slogJSON", func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) }},
		{"Cloud", logging.NewCloudHandler},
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
							if got := process(t, output).logged(want); got != match {
								t.Errorf("logged(%s) = %t, want %t, for %q", want, got, match, output)
							}
						})
					}
					for _, fixture := range []struct {
						fill, message string
					}{
						{"issue_resolved", "dispatch: the issue_resolved fill began"},
						{"priority_members", "dispatch: the priority_members fill began"},
						{"priority_members fields", "dispatch: the priority_members fields fill began"},
						{"priority_members order", "dispatch: the priority_members order fill began"},
					} {
						fill, message := fixture.fill, fixture.message
						want := cursorFillFixtureBatchLine(fill)
						complete := render(t, message, slog.Int("batch", 16))
						for _, row := range []struct {
							name, output string
							match        bool
						}{
							{"complete", complete, true},
							{"wrongmessage", render(t, message+" again", slog.Int("batch", 16)), false},
							{"wrongbatch", render(t, message, slog.Int("batch", 160)), false},
							{"missingbatch", render(t, message), false},
							{"batch-in-other-field", render(t, message, slog.Int("other_batch", 16), slog.String("detail", "batch=16")), false},
							{"batch-in-message", render(t, message+" batch=16"), false},
							{"batch-in-other-record", render(t, message) + render(t, "dispatch: another fill began", slog.Int("batch", 16)), false},
							{"message-in-other-field", render(t, "dispatch: another fill began", slog.String("detail", message), slog.Int("batch", 16)), false},
							{"incomplete", strings.TrimSuffix(complete, "\n"), false},
						} {
							check(fill+"/"+row.name, want, row.output, row.match)
						}
						t.Run(fill+"/any-reader", func(t *testing.T) {
							t.Parallel()
							requireCursorFillFixtureBatch(t, fill, process(t, render(t, message, slog.Int("batch", 160))), process(t, complete))
						})
						t.Run(fill+"/first-reader", func(t *testing.T) {
							t.Parallel()
							requireCursorFillFixtureBatch(t, fill, process(t, complete), process(t, render(t, message, slog.Int("batch", 160))))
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
						check("shutdown/"+row.name, logLine("dispatch: shutting down"), row.output, row.match)
					}
				})
			}
		})
	}
}
