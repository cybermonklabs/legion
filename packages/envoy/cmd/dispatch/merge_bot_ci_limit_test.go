package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

// DISPATCH_MERGE_BOT_CI_TIMEOUT_MINUTES as the boot reads it: unset or blank keeps the default
// limit of the Bazel build step, and any other value must be a whole number of minutes of 1 or
// more. The bot takes a stop of its own ci only where GitHub's annotation names this number, so a
// deployment whose workflow gives that step another limit states it here.
func TestMergeBotCILimitMinutesSetting(t *testing.T) {
	t.Parallel()
	if mergebotgithub.OwnCIDefaultLimitMinutes != 20 {
		t.Fatalf("the default limit is %d minutes; the setting's default is 20", mergebotgithub.OwnCIDefaultLimitMinutes)
	}
	for _, row := range []struct {
		name, value string
		want        int
		refusal     string
	}{
		{name: "unset"},
		{name: "blank", value: "   "},
		{name: "the default stated", value: "20", want: 20},
		{name: "a longer limit", value: "60", want: 60},
		{name: "spaces around the number", value: " 60 ", want: 60},
		{name: "one minute", value: "1", want: 1},
		{name: "zero", value: "0", refusal: `DISPATCH_MERGE_BOT_CI_TIMEOUT_MINUTES: "0" is not a whole number of minutes of 1 or more`},
		{name: "a negative number", value: "-5", refusal: `DISPATCH_MERGE_BOT_CI_TIMEOUT_MINUTES: "-5" is not a whole number of minutes of 1 or more`},
		{name: "a signed number", value: "+60", refusal: `DISPATCH_MERGE_BOT_CI_TIMEOUT_MINUTES: "+60" is not a whole number of minutes of 1 or more`},
		{name: "a fraction", value: "20.5", refusal: `DISPATCH_MERGE_BOT_CI_TIMEOUT_MINUTES: "20.5" is not a whole number of minutes of 1 or more`},
		{name: "a word", value: "sixty", refusal: `DISPATCH_MERGE_BOT_CI_TIMEOUT_MINUTES: "sixty" is not a whole number of minutes of 1 or more`},
		{name: "a duration", value: "60m", refusal: `DISPATCH_MERGE_BOT_CI_TIMEOUT_MINUTES: "60m" is not a whole number of minutes of 1 or more`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":           "acme/widgets",
				"DISPATCH_MERGE_WINDOW_WORKER_URL":      "http://merge-window.example:8780",
				"DISPATCH_MERGE_BOT_CI_TIMEOUT_MINUTES": row.value,
			}))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("resolveBootConfig(%q) = %v; want the refusal %q", row.value, err, row.refusal)
				}
				return
			}
			if err != nil || boot.MergeBotCILimitMinutes != row.want {
				t.Fatalf("MergeBotCILimitMinutes of %q = %d, %v; want %d", row.value, boot.MergeBotCILimitMinutes, err, row.want)
			}
		})
	}
}
