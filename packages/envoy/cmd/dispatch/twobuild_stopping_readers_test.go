//go:build twobuild

package main

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
)

func TestTwoBuildStoppingReadPredicates(t *testing.T) {
	t.Parallel()
	for _, form := range serverLogForms {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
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
					shutdown := form.info(t, "dispatch: shutting down")
					for _, row := range []struct {
						name, output string
						match        bool
					}{
						{"complete", shutdown, true},
						{"wrongmessage", form.info(t, "dispatch: shutting down soon"), false},
						{"message-suffix", form.info(t, "not dispatch: shutting down"), false},
						{"message-in-other-field", form.info(t, "dispatch: stopping", slog.String("detail", "dispatch: shutting down")), false},
						{"incomplete", strings.TrimSuffix(shutdown, "\n"), false},
					} {
						check("shutdown/"+row.name, logLine("dispatch: shutting down"), row.output, row.match && (form.current || build.earlier))
					}
				})
			}
		})
	}
}
