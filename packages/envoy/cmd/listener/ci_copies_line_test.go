package main

import (
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/webhook"
)

// The start-up line of the CI copies names the one App whose webhook's statuses are copied, as
// status_app_id, beside the copies setting, and says no status is copied where that App is unset;
// with the copies off it names no App, since nothing is copied.
func TestTheCICopiesLineNamesTheStatusApp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		github     webhook.GitHubWebhook
		says       string
		attributes []slog.Attr
	}{
		{"copies off", webhook.GitHubWebhook{MergeWindowAppID: "5341305"}, webhook.CICopiesEnvVar + " unset: no CI delivery is published whole", nil},
		{"copies on, the merge window's App set", webhook.GitHubWebhook{CICopies: true, MergeWindowAppID: "5341305"},
			"; a status only when the merge window's App, status_app_id, delivered it", []slog.Attr{slog.String("status_app_id", "5341305")}},
		{"copies on, no merge window's App", webhook.GitHubWebhook{CICopies: true},
			"; no status, since " + webhook.MergeWindowAppEnvVar + " is unset", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			line, attributes := ciCopiesLine(&row.github)
			if !strings.Contains(line, row.says) {
				t.Errorf("the line is %q, want it to say %q", line, row.says)
			}
			if !slices.EqualFunc(attributes, row.attributes, slog.Attr.Equal) {
				t.Errorf("the line's attributes are %v, want %v", attributes, row.attributes)
			}
		})
	}
}
