package githubrate

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/logtest"
)

func TestWriteIsOneJSONRecord(t *testing.T) {
	reset := time.Unix(1_900_000_000, 0).UTC()
	_, server := newLimitServer(t, answering("core", reset))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	client := &http.Client{Transport: counter.Transport(nil)}
	call(t, client, server.URL+"/repos/acme/widgets/pulls", "Bearer ghs_first", "outbox")
	sendWith(t, client, http.MethodPost, server.URL+"/repos/acme/widgets/issues/1/comments", "ghs_first", "outbox", `{"body":"Merged."}`, nil)
	core, err := CoreBucket(call(t, client, server.URL+"/repos/acme/widgets/actions/workflows?per_page=1", "Bearer ghs_first", "rate_reading"))
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodGet, server.URL+"/rate_limit", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	graphQL, err := GraphQLBucket(body)
	if err != nil {
		t.Fatal(err)
	}
	ownCore, ownGraphQL := counter.OwnCounts("101")
	core.Own, core.OwnWrites = ownCore.Own, ownCore.OwnWrites
	graphQL.Own, graphQL.OwnWrites = ownGraphQL.Own, ownGraphQL.OwnWrites

	var out logtest.Buffer
	log := slog.New(slog.NewJSONHandler(&out, nil))
	Write(log, Reading{
		Program: "daemon", Process: "legion-acme-daemon-0", Project: "ACME",
		AppID: "4242", AppSlug: "example-app",
		Owner: "acme", InstallationID: "101", Installations: 3,
		Permissions: map[string]string{"contents": "read", "checks": "write", "metadata": "read"},
		BeforeReset: true,
		Core:        core, GraphQL: graphQL,
	})
	Write(log, Reading{
		Program: "dispatch", Process: "dispatch-0",
		AppID: "4242", AppSlug: "example-app",
		Owner: "widgets-inc", InstallationID: "202", Installations: 3,
		Error: "mint a token for installation 202: GitHub answered 403",
	})
	Write(log, Reading{
		Program: "dispatch", Process: "dispatch-0",
		AppID: "4242", AppSlug: "example-app",
		Error: "list the App's installations: GitHub answered 503",
	})

	lines := logtest.JSONLines(t, out.String())
	if len(lines) != 3 {
		t.Fatalf("Write wrote %d lines, want one for each reading:\n%s", len(lines), out.String())
	}
	read, failed, unlisted := lines[0], lines[1], lines[2]
	want := map[string]any{
		"msg": "github_rate_reading", "level": "INFO",
		"program": "daemon", "process": "legion-acme-daemon-0", "project": "ACME",
		"app_id": "4242", "app_slug": "example-app",
		"owner": "acme", "installation_id": "101", "installations": float64(3),
		"permissions":  map[string]any{"contents": "read", "checks": "write", "metadata": "read"},
		"before_reset": true,
		"core_used":    float64(4213), "core_limit": float64(15000), "core_reset": "2030-03-17T17:46:40Z",
		"core_own":        map[string]any{"outbox": float64(2), "rate_reading": float64(1)},
		"core_own_writes": map[string]any{"outbox": float64(1)},
		"graphql_used":    float64(812), "graphql_limit": float64(5000), "graphql_reset": "2030-03-17T17:56:40Z",
		"graphql_own": map[string]any{}, "graphql_own_writes": map[string]any{},
	}
	delete(read, "time")
	assertRecord(t, read, want)

	// A failed reading of a listed installation names its permissions too, as an empty object
	// where the list named none.
	delete(failed, "time")
	assertRecord(t, failed, map[string]any{
		"msg": "github_rate_reading", "level": "INFO",
		"program": "dispatch", "process": "dispatch-0", "project": "",
		"app_id": "4242", "app_slug": "example-app",
		"owner": "widgets-inc", "installation_id": "202", "installations": float64(3),
		"permissions":  map[string]any{},
		"before_reset": false,
		"error":        "mint a token for installation 202: GitHub answered 403",
	})

	// A line that names no installation, a failed list's, has no permissions to name.
	delete(unlisted, "time")
	assertRecord(t, unlisted, map[string]any{
		"msg": "github_rate_reading", "level": "INFO",
		"program": "dispatch", "process": "dispatch-0", "project": "",
		"app_id": "4242", "app_slug": "example-app",
		"owner": "", "installation_id": "", "installations": float64(0),
		"before_reset": false,
		"error":        "list the App's installations: GitHub answered 503",
	})
}

func assertRecord(t *testing.T, got, want map[string]any) {
	t.Helper()
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("record\n got %s\nwant %s", gotJSON, wantJSON)
	}
}

// A line's error is held to ErrorLimit bytes, as a recorded GitHub read's cause is: a refusal
// carries GitHub's whole body, up to a megabyte, which a log store cuts or drops. It is cut at a
// whole character, so its head is a prefix of the error and no broken character is written, and
// ends with the length it was cut from; a shorter error is written whole. The two long errors put
// their two-byte characters at odd and at even offsets, so one of them would be cut inside a
// character wherever the limit falls.
func TestWriteHoldsTheErrorToItsLimit(t *testing.T) {
	for _, prefix := range []string{"GET /repos/acme/widgets: status 502: ", "GET /repos/acme/widgets: status 502:  "} {
		long := prefix + strings.Repeat("é", 1<<19)
		var out logtest.Buffer
		Write(slog.New(slog.NewJSONHandler(&out, nil)), Reading{Program: "dispatch", InstallationID: "101", Error: long})
		lines := logtest.JSONLines(t, out.String())
		if len(lines) != 1 {
			t.Fatalf("Write wrote %d lines, want 1", len(lines))
		}
		cut, _ := lines[0]["error"].(string)
		marker := " … (cut from " + strconv.Itoa(len(long)) + " bytes)"
		head, marked := strings.CutSuffix(cut, marker)
		if len(cut) > ErrorLimit || !marked || !strings.HasPrefix(long, head) || len(head) < ErrorLimit-len(marker)-1 {
			t.Errorf("the %d-byte error is written as %d bytes ending %q, want at most %d: a prefix of it cut at a whole character, then %q",
				len(long), len(cut), cut[max(0, len(cut)-40):], ErrorLimit, marker)
		}
		if !utf8.ValidString(cut) {
			t.Error("the cut error is not valid UTF-8")
		}
	}
	var out logtest.Buffer
	Write(slog.New(slog.NewJSONHandler(&out, nil)), Reading{Program: "dispatch", InstallationID: "101", Error: "short"})
	if lines := logtest.JSONLines(t, out.String()); len(lines) != 1 || lines[0]["error"] != "short" {
		t.Errorf("the short error is written as %v, want it whole", lines)
	}
}
