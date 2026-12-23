package awssdk_test

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	smithylogging "github.com/aws/smithy-go/logging"

	"github.com/sjawhar/envoy/internal/cipher/awssdk"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestLoadConfigLogsThroughTheBrokersLogger: the AWS configuration the broker loads writes the
// SDK's lines as records of the default slog logger, a warning at WARN and a debug line at DEBUG,
// each with the SDK's text in its text attribute.
func TestLoadConfigLogsThroughTheBrokersLogger(t *testing.T) {
	for _, variable := range os.Environ() {
		if name, _, _ := strings.Cut(variable, "="); strings.HasPrefix(name, "AWS_") {
			t.Setenv(name, "")
		}
	}
	none := filepath.Join(t.TempDir(), "none")
	t.Setenv("AWS_CONFIG_FILE", none)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", none)
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	cfg, err := awssdk.LoadConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var recorder logtest.Recorder
	logtest.SetDefault(t, &recorder)
	cfg.Logger.Logf(smithylogging.Warn, "falling back to %s", "IMDSv1")
	cfg.Logger.Logf(smithylogging.Debug, "a debug line")
	type line struct {
		level     slog.Level
		msg, text string
	}
	var got []line
	for _, record := range recorder.Records() {
		l := line{level: record.Level, msg: record.Message}
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "text" {
				l.text = attr.Value.String()
			}
			return true
		})
		got = append(got, l)
	}
	want := []line{{slog.LevelWarn, awssdk.Message, "falling back to IMDSv1"}, {slog.LevelDebug, awssdk.Message, "a debug line"}}
	if !slices.Equal(got, want) {
		t.Fatalf("the SDK's records are %+v; want %+v", got, want)
	}
}
