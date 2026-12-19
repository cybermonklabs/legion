package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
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
		}
		for _, near := range nearMisses {
			if line := dispatchLogLine(near.output, near.message, near.fields); line != "" {
				t.Errorf("the %s lines with %s read as a %q line: %s", form.name, near.what, near.message, line)
			}
		}
	}
}

// dispatchLogLine is the first line of output whose message is message and whose fields hold each
// value of fields (dispatchLogValues), or "" when output holds none.
func dispatchLogLine(output, message string, fields map[string]string) string {
	for line := range strings.Lines(output) {
		value := dispatchLogValues(line)
		if value("message") != message {
			continue
		}
		held := true
		for key, want := range fields {
			held = held && value(key) == want
		}
		if held {
			return strings.TrimRight(line, "\n")
		}
	}
	return ""
}

// dispatchLogValue is the value of key in one line of Dispatch's log (dispatchLogValues).
func dispatchLogValue(line, key string) string {
	return dispatchLogValues(line)(key)
}

// dispatchLogValues reads the values of one line of Dispatch's log, in either form a scratch build
// writes: one JSON object (logging.NewCloudHandler), whose field key holds a value, a number as its
// digits; or slog's text form of an earlier build, whose message is msg, a value the bare word
// after ` key=` or the quoted string there unquoted. A key the line lacks reads "".
func dispatchLogValues(line string) func(key string) string {
	decoder := json.NewDecoder(strings.NewReader(line))
	decoder.UseNumber()
	var fields map[string]any
	if decoder.Decode(&fields) == nil {
		return func(key string) string {
			if value, ok := fields[key]; ok {
				return fmt.Sprint(value)
			}
			return ""
		}
	}
	return func(key string) string {
		if key == "message" {
			key = "msg"
		}
		at := strings.Index(line, " "+key+"=")
		if at < 0 {
			return ""
		}
		rest := strings.TrimRight(line[at+len(key)+2:], "\n")
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return ""
			}
			value, err := strconv.Unquote(quoted)
			if err != nil {
				return ""
			}
			return value
		}
		if end := strings.IndexByte(rest, ' '); end >= 0 {
			return rest[:end]
		}
		return rest
	}
}
