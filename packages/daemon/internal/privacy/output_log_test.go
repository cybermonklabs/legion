package privacy

import (
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testlog"
)

func TestAnErrorUnderAnIdentifierKeyIsStillContent(t *testing.T) {
	t.Parallel()
	const sentinel = "error-under-project-key-sentinel"
	var log testlog.Buffer
	handler := slog.NewJSONHandler(&log, &slog.HandlerOptions{ReplaceAttr: ErrorAttribute})
	slog.New(handler).Info("operation ended", "project", errors.New(sentinel), "issue", "ACME-1")
	identifiers, content := Identifiers([]byte(log.String()))
	if !content || strings.Contains(string(identifiers), sentinel) || !strings.Contains(string(identifiers), "ACME-1") {
		t.Fatalf("typed error became an identifier: content=%v, output=%s", content, identifiers)
	}
}

func TestDuplicateSlogMetadataAndStructuredIdentifierValuesAreContent(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		`{"time":"2026-12-01T00:00:00Z","level":"INFO","msg":"constant","msg":"metadata-content-sentinel"}`,
		`{"time":"2026-12-01T00:00:00Z","level":"INFO","msg":"constant","pod":{"content":"metadata-content-sentinel"}}`,
	} {
		identifiers, content := Identifiers([]byte(line + "\n"))
		if !content || strings.Contains(string(identifiers), "metadata-content-sentinel") {
			t.Fatalf("non-identifier JSON passed through: %s", identifiers)
		}
	}
}
