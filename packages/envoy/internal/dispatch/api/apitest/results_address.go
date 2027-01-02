package apitest

import (
	"encoding/json"
	"net/url"
	"testing"
)

// A test that reads an issue's checks or records a result takes the address, the query and the
// name of the list from here, so that a move of the two routes changes this file and no test.
const ResultRoute = "POST /api/v1/issues/{key}/results"

// ResultsAsk is what a read of an issue's checks asks for beside the whole answer of the present.
type ResultsAsk struct {
	At string
}

func ResultsPath(issue string) string { return ResultsAsk{}.Path(issue) }

func (ask ResultsAsk) Path(issue string) string {
	path := "/api/v1/issues/" + issue + "/results"
	if ask.At != "" {
		path += "?" + url.Values{"at": {ask.At}}.Encode()
	}
	return path
}

// DecodeChecks is the list of checks of an answer, for a test that reads members in its own type.
func DecodeChecks[T any](t testing.TB, body []byte) []T {
	t.Helper()
	var read struct {
		Checks []T `json:"checks"`
	}
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatalf("decode the checks of %s: %v", body, err)
	}
	return read.Checks
}

func ResultPath(issue string) string { return "/api/v1/issues/" + issue + "/results" }

// ResultFor is the body that records a result on issue. The address of ResultPath names the issue,
// so the body stays as it is. An address that takes the issue in the body needs the two together.
func ResultFor(_ string, body map[string]any) map[string]any { return body }
