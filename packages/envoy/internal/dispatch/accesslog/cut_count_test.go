package accesslog

//ci:reads packages/envoy/internal/dispatch/api/testdata/cut-request-lines.txt TestCutCountParserHandlesAllCapturedRequestLineShapes

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// cutRequestLinesFixture is the request line the server wrote for each shape of line a count of
// the reads at a cut reads, which api's TestCaptureCutRequestLineFixtures captures from the
// server's own handler chain and holds the file to, from this package.
var cutRequestLinesFixture = filepath.Join("..", "api", "testdata", "cut-request-lines.txt")

// cutFixtureTime is the time that capture writes on each line (api's cutFixtureTime).
var cutFixtureTime = time.Date(2026, 12, 1, 9, 0, 0, 250*int(time.Millisecond), time.UTC)

// TestCutCountParserHandlesAllCapturedRequestLineShapes reads each line of cutRequestLinesFixture,
// in the order the capture wrote the shapes, and holds ParseCutRequestLine's reading of it to the
// shape: its time, method, route, status and cut. The decoy line carries ` cut=as_of` inside its
// quoted user agent and no cut field, and reads as served at no cut. The lines then go to a
// CutCount: the 404 is its one refused row, so it picks nothing; the 499 and the 500 are
// qualifying rows; the HEAD line is a row of its own beside its route's GET rows; and the two
// lines at no cut are counted apart.
func TestCutCountParserHandlesAllCapturedRequestLineShapes(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(cutRequestLinesFixture)
	if err != nil {
		t.Fatalf("read %s: %v", cutRequestLinesFixture, err)
	}
	const issue, asks = "/api/v1/issues/{key}", "/api/v1/issues/{key}/asks"
	shapes := []struct {
		name  string
		want  CutRequestLine
		decoy bool
	}{
		{name: "200 at as_of", want: CutRequestLine{Method: http.MethodGet, Route: issue, Status: http.StatusOK, Cut: "as_of"}},
		{name: "200 at the token's cut", want: CutRequestLine{Method: http.MethodGet, Route: issue, Status: http.StatusOK, Cut: "token"}},
		{name: "200 at as_of on a second route", want: CutRequestLine{Method: http.MethodGet, Route: asks, Status: http.StatusOK, Cut: "as_of"}},
		{name: "200 at no cut", want: CutRequestLine{Method: http.MethodGet, Route: issue, Status: http.StatusOK}},
		{name: "404 at as_of", want: CutRequestLine{Method: http.MethodGet, Route: issue, Status: http.StatusNotFound, Cut: "as_of"}},
		{name: "499 at as_of", want: CutRequestLine{Method: http.MethodGet, Route: issue, Status: StatusClientClosed, Cut: "as_of"}},
		{name: "500 at the token's cut", want: CutRequestLine{Method: http.MethodGet, Route: issue, Status: http.StatusInternalServerError, Cut: "token"}},
		{name: "200 at no cut with a decoy user agent", want: CutRequestLine{Method: http.MethodGet, Route: issue, Status: http.StatusOK}, decoy: true},
		{name: "HEAD at as_of", want: CutRequestLine{Method: http.MethodHead, Route: issue, Status: http.StatusOK, Cut: "as_of"}},
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != len(shapes) {
		t.Fatalf("%s holds %d lines, want one for each of the %d shapes:\n%s", cutRequestLinesFixture, len(lines), len(shapes), data)
	}

	var count CutCount
	for index, shape := range shapes {
		line := lines[index]
		if shape.decoy && !strings.Contains(line, ` cut=as_of`) {
			t.Fatalf("line %d (%s) does not carry ` cut=as_of` in its user agent, so it proves nothing: %s", index+1, shape.name, line)
		}
		want := shape.want
		want.Time = cutFixtureTime
		parsed, ok := ParseCutRequestLine(line)
		if !ok || !parsed.Time.Equal(want.Time) || parsed.Method != want.Method || parsed.Route != want.Route ||
			parsed.Status != want.Status || parsed.Cut != want.Cut {
			t.Errorf("line %d (%s): ParseCutRequestLine = %+v, %t; want %+v, true: %s", index+1, shape.name, parsed, ok, want, line)
			continue
		}
		count.Add(parsed)
	}
	if t.Failed() {
		return
	}

	wantQualifying := []CutRow{
		{Method: http.MethodGet, Route: issue, Cut: "as_of", Status: http.StatusOK, Lines: 1},
		{Method: http.MethodGet, Route: issue, Cut: "as_of", Status: StatusClientClosed, Lines: 1},
		{Method: http.MethodGet, Route: issue, Cut: "token", Status: http.StatusOK, Lines: 1},
		{Method: http.MethodGet, Route: issue, Cut: "token", Status: http.StatusInternalServerError, Lines: 1},
		{Method: http.MethodHead, Route: issue, Cut: "as_of", Status: http.StatusOK, Lines: 1},
		{Method: http.MethodGet, Route: asks, Cut: "as_of", Status: http.StatusOK, Lines: 1},
	}
	if got := count.Qualifying(); !slices.Equal(got, wantQualifying) {
		t.Errorf("the qualifying rows are %+v, want %+v", got, wantQualifying)
	}
	wantRefused := []CutRow{{Method: http.MethodGet, Route: issue, Cut: "as_of", Status: http.StatusNotFound, Lines: 1}}
	if got := count.Refused(); !slices.Equal(got, wantRefused) {
		t.Errorf("the refused rows are %+v, want %+v: the 404 alone is a refusal", got, wantRefused)
	}
	if got := count.Uncut(); got != 2 {
		t.Errorf("counted %d lines at no cut, want 2: the plain read and the decoy", got)
	}
}
