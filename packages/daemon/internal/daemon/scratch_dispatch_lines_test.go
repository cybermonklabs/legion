package daemon

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchlog"
)

// A scratch Dispatch can be built from another checkout (LEGION_E2E_DISPATCH_ROOT), whose build
// can write its log as slog's text, so its listening line and its access line are read in either
// form: lines a local start of an earlier build wrote (text), and of the head's build (json).
func TestTheScratchDispatchLinesAreReadInBothForms(t *testing.T) {
	t.Parallel()
	for _, form := range []struct{ name, port string }{{"text", "17431"}, {"json", "17491"}} {
		raw, err := os.ReadFile(filepath.Join("testdata", "scratch-dispatch-lines", form.name+".stderr"))
		if err != nil {
			t.Fatal(err)
		}
		output := string(raw)
		listening := map[string]string{"addr": "127.0.0.1:" + form.port}
		whoami := map[string]string{"method": http.MethodGet, "path": "/api/v1/whoami"}
		if dispatchLogLine(output, "dispatch: listening", listening) == "" {
			t.Errorf("the %s lines hold no listening line at 127.0.0.1:%s:\n%s", form.name, form.port, output)
		}
		if got := dispatchLogValue(dispatchLogLine(output, "dispatch: request", whoami), "user_agent"); got != "curl/8.14.1" {
			t.Errorf("the %s access line of GET /api/v1/whoami has the user_agent %q, want curl/8.14.1:\n%s", form.name, got, output)
		}
		nearMisses := []struct {
			what, message, output string
			fields                map[string]string
		}{
			{"another message", "dispatch: listening", strings.ReplaceAll(output, "dispatch: listening", "dispatch: listening soon"), listening},
			{"another address", "dispatch: listening", strings.ReplaceAll(output, "127.0.0.1:"+form.port, "127.0.0.2:"+form.port), listening},
			{"another message", "dispatch: request", strings.ReplaceAll(output, "dispatch: request", "dispatch: requested"), whoami},
			{"another path", "dispatch: request", strings.ReplaceAll(output, "/api/v1/whoami", "/api/v1/whoami/x"), whoami},
			{"a cut last line", "dispatch: request", dispatchLogLine(output, "dispatch: request", whoami), whoami},
			{"a missing field with an empty expected value", "dispatch: request", output, map[string]string{"absent": ""}},
		}
		for _, near := range nearMisses {
			if line := dispatchLogLine(near.output, near.message, near.fields); line != "" {
				t.Errorf("the %s lines with %s read as a %q line: %s", form.name, near.what, near.message, line)
			}
		}
	}
}

func dispatchLogLine(output, message string, fields map[string]string) string {
	for _, line := range dispatchlog.ServerLinesEitherForm(output) {
		if line.Message != message {
			continue
		}
		matches := true
		for key, want := range fields {
			value, found := line.Field(key)
			if !found || value != want {
				matches = false
				break
			}
		}
		if matches {
			return line.Raw
		}
	}
	return ""
}

func dispatchLogValue(raw, key string) string {
	for _, line := range dispatchlog.ServerLinesEitherForm(raw + "\n") {
		value, _ := line.Field(key)
		return value
	}
	return ""
}
