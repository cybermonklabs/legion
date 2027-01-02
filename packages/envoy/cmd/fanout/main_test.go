package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/fanout/service"
)

func noSlices(values service.Values, logger *slog.Logger) *service.Service {
	return service.New(values, logger, clock.Real(), nil)
}

func TestHelpAndTheReadmeNameEverySetting(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"--help"}, nil, &stdout, &stderr, noSlices); code != 0 || stderr.Len() != 0 {
		t.Fatalf("--help ended with %d and printed %s", code, &stderr)
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(readme), "| Setting |")
	table, _, _ = strings.Cut(table, "\n\n")
	var told []string
	for line := range strings.Lines(table) {
		if rest, ok := strings.CutPrefix(line, "| `"); ok {
			told = append(told, rest[:strings.Index(rest, "`")])
		}
	}
	var settings []string
	for _, setting := range service.Settings() {
		settings = append(settings, setting.Name)
		if !strings.Contains(stdout.String(), setting.Name) {
			t.Errorf("--help does not name %s", setting.Name)
		}
	}
	if !slices.Equal(told, settings) {
		t.Errorf("the README's table names %q, want %q", told, settings)
	}
}

func TestAWrongStartNamesWhatIsWrong(t *testing.T) {
	t.Parallel()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	whole := []string{"NATS_URLS=nats://127.0.0.1:4222", "ENVOY_FANOUT_NATS_TOKEN_FILE=" + token}
	with := func(more ...string) []string { return append(slices.Clone(whole), more...) }
	over, end := context.WithCancel(t.Context())
	end()
	for name, row := range map[string]struct {
		args, environ []string
		says          string
	}{
		"no setting":                    {nil, nil, "NATS_URLS is required"},
		"an argument":                   {[]string{"serve"}, whole, "unexpected argument"},
		"an unknown flag":               {[]string{"--port=1"}, whole, "flag provided but not defined"},
		"no token file":                 {nil, whole[:1], "ENVOY_FANOUT_NATS_TOKEN_FILE"},
		"a token file that is away":     {nil, []string{whole[0], "ENVOY_FANOUT_NATS_TOKEN_FILE=" + token + "-away"}, "ENVOY_FANOUT_NATS_TOKEN_FILE"},
		"a URL of the log that is none": {nil, []string{"NATS_URLS=nats://127.0.0.1:port", whole[1]}, "NATS_URLS entry 1"},
		"a credential in a URL":         {nil, []string{"NATS_URLS=nats://127.0.0.1:4222,nats://a:b@127.0.0.1:4223", whole[1]}, "NATS_URLS entry 2"},
		"a URL of the mailboxes":        {nil, with("NATIVE_NATS_URLS=nats://127.0.0.1:port"), "NATIVE_NATS_URLS entry 1"},
		"a port that is none":           {nil, with("ENVOY_FANOUT_HEALTH_PORT=65536"), "ENVOY_FANOUT_HEALTH_PORT"},
		"a day without a time":          {nil, with("ENVOY_FANOUT_INSTRUCTIONS_FROM=2027-01-01"), "ENVOY_FANOUT_INSTRUCTIONS_FROM"},
		"no quiet copy":                 {nil, with("ENVOY_FANOUT_QUIET_COPIES=0"), "ENVOY_FANOUT_QUIET_COPIES"},
		"a count with a unit":           {nil, with("ENVOY_FANOUT_QUIET_COPIES=10k"), "ENVOY_FANOUT_QUIET_COPIES"},
		"a source check that is on":     {nil, with("ENVOY_FANOUT_SOURCE_CHECK=on"), "ENVOY_FANOUT_SOURCE_CHECK"},
		"a source check in capitals":    {nil, with("ENVOY_FANOUT_SOURCE_CHECK=TRUE"), "ENVOY_FANOUT_SOURCE_CHECK"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(over, row.args, row.environ, &stdout, &stderr, noSlices); code != 2 {
			t.Errorf("%s: the program ended with %d, want 2", name, code)
		}
		if !strings.Contains(stderr.String(), row.says) {
			t.Errorf("%s: the program said %q, want %q in it", name, &stderr, row.says)
		}
		if strings.Contains(stderr.String(), "a:b@") {
			t.Errorf("%s: the program printed a credential", name)
		}
	}
}

func TestTheSettingsReachTheProgram(t *testing.T) {
	t.Parallel()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	least := []string{"NATS_URLS=nats://127.0.0.1:4222", "NATIVE_NATS_URLS=", "ENVOY_FANOUT_NATS_TOKEN_FILE=" + token}
	values, err := service.ReadSettings(least)
	if err != nil {
		t.Fatal(err)
	}
	if len(values.NativeURLs) != 0 || values.HealthPort != 8080 || values.QuietCopies != 1 || !values.InstructionsFrom.IsZero() || values.SourceCheck {
		t.Errorf("without the other settings: %+v", values)
	}
	for _, off := range []string{"", "false"} {
		if values, err := service.ReadSettings(append(slices.Clone(least), "ENVOY_FANOUT_SOURCE_CHECK="+off)); err != nil || values.SourceCheck {
			t.Errorf("with the source check %q: %v %v, want it off", off, values.SourceCheck, err)
		}
	}
	values, err = service.ReadSettings(append(least, "NATIVE_NATS_URLS=nats://127.0.0.1:4223, nats://127.0.0.1:4224",
		"ENVOY_FANOUT_HEALTH_PORT=9000", "ENVOY_FANOUT_QUIET_COPIES=10000", "ENVOY_FANOUT_INSTRUCTIONS_FROM=2027-01-01T09:00:00Z", "ENVOY_FANOUT_SOURCE_CHECK=true"))
	if err != nil {
		t.Fatal(err)
	}
	if len(values.NativeURLs) != 2 || values.HealthPort != 9000 || values.QuietCopies != 10000 || values.InstructionsFrom.Hour() != 9 || !values.SourceCheck {
		t.Errorf("with every setting: %+v", values)
	}
}
