//go:build testhooks

package api

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// v1CodeExceptions are the pairs a constant renders under /api/v1 that testdata/v1-codes.txt does
// not hold, with why.
var v1CodeExceptions = map[string]string{
	"AGENT_HISTORY_NO_ANSWER 409": bothVersionRowCode,
	"AGENT_NO_ANSWER 409":         bothVersionRowCode,
	"API_V1_ENDED 410":            "R3.4's end code, new",
	"ORIGIN_REFUSED 403":          "R3.2's code for the cookie-origin guard, new",
	"HOST_MISMATCH 421":           "a routes code of c8a44f97, which answers every path in dev sign-in mode, unchanged",
	"INTERRUPT_INPUT 400":         bothVersionRowCode,
	"QUERY_KEY_UNKNOWN 400":       bothVersionRowCode,
	"STATE_INVALID 400":           bothVersionRowCode,
	"STEP_NOT_FOUND 404":          bothVersionRowCode,
	"NOTHING_TO_AGE 404":          "the GitHub timestamp test hook found no durable record",
	"WEB_BUILD_REQUIRED 400":      "the live socket's new pre-upgrade refusal of a signed-in page without a build",

	// The marked status write's refusal of a body without status, expected_sequence or a UUID
	// write_id (POST /api/v2/issues/{key}/status-writes).
	"STATUS_WRITE_INPUT 400": bothVersionRowCode,
	// The marked status write's refusal of a write_id an event already carries (POST
	// /api/v2/issues/{key}/status-writes).
	"WRITE_ID_TAKEN 409": bothVersionRowCode,

	// Issue creation enforcement adds the same refusal to both existing create routes.
	"ISSUE_CREATE_SCOPE_REQUIRED 403": "new default-off issue-creation permission refusal",
}

// bothVersionRowCode is why /api/v1 answers a code no route of c8a44f97 answered: the decoder's,
// and the commits row's STEP_NOT_FOUND (PUT /issues/{key}/steps/{id}/commit-set).
const bothVersionRowCode = "only a both-version routeRow's /api/v1 mount answers it, which none of c8a44f97's routes is " +
	"(R2 of dispatch://INFRA-4071/spec: a new row is served in both versions by one declaration)"

// v1Pair is the line of testdata/v1-codes.txt that names what code renders under /api/v1.
func v1Pair(code apicode.Code) string {
	if code.StatusFromCall() {
		return code.V1Name() + " *"
	}
	return code.V1Name() + " " + strconv.Itoa(code.V1Status())
}

// readV1Codes is the pairs testdata/v1-codes.txt lists: a `#` line is a comment, and a pair's
// line may name the merge that added it after " #".
func readV1Codes(t *testing.T) map[string]bool {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", "v1-codes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	listed := map[string]bool{}
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pair, _, _ := strings.Cut(line, " #")
		fields := strings.Fields(pair)
		if len(fields) != 2 {
			t.Fatalf("v1-codes.txt line %q is not CODE STATUS", line)
		}
		listed[fields[0]+" "+fields[1]] = true
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return listed
}

// v1CodeMismatches names the pairs a /api/v1 constant of codes renders that listed does not hold
// (but the named exceptions), the listed pairs no constant renders, and the exceptions that are
// no constant's pair or that the list holds after all.
func v1CodeMismatches(codes []apicode.Code, listed map[string]bool) []string {
	var mismatches []string
	rendered := map[string]bool{}
	for _, code := range codes {
		if !code.InV1() {
			continue
		}
		pair := v1Pair(code)
		rendered[pair] = true
		if _, excepted := v1CodeExceptions[pair]; !excepted && !listed[pair] {
			mismatches = append(mismatches, fmt.Sprintf("%s (%s) renders %q under /api/v1, which c8a44f97 never answered", code, code.Name(), pair))
		}
	}
	for pair := range listed {
		if !rendered[pair] {
			mismatches = append(mismatches, fmt.Sprintf("v1-codes.txt lists %q, which no constant renders under /api/v1", pair))
		}
	}
	for pair, why := range v1CodeExceptions {
		if !rendered[pair] || listed[pair] {
			mismatches = append(mismatches, fmt.Sprintf("the exception %q (%s) is no constant's v1 pair, or the list holds it", pair, why))
		}
	}
	slices.Sort(mismatches)
	return mismatches
}

// everyCode is every code the testhooks build declares: the API's (apicode.All) and the test
// hooks' own (apicode.HookCodes), which v1-codes.txt lists together, as c8a44f97 answered them.
func everyCode() []apicode.Code {
	return append(apicode.All(), apicode.HookCodes()...)
}

// Every constant that renders under /api/v1 renders a pair c8a44f97 wrote, or a later merge on
// main added, or one of the named exceptions, and every pair v1-codes.txt lists is still some
// constant's. A v2-only code renders nothing under /api/v1.
func TestV1CodesAreTheCodesOfC8a44f97(t *testing.T) {
	t.Parallel()
	listed := readV1Codes(t)
	for _, mismatch := range v1CodeMismatches(apicode.All(), listed) {
		t.Error(mismatch)
	}
	for _, code := range []apicode.Code{apicode.NoRoute, apicode.PositionInvalid, apicode.AskNotFound} {
		if code.InV1() {
			t.Errorf("%s renders under /api/v1, which never answered it", code)
		}
	}

	t.Run("a pair the list lost and a pair no constant renders fail it", func(t *testing.T) {
		short := map[string]bool{"NOT_A_CODE 499": true}
		for pair := range listed {
			if pair != v1Pair(apicode.IssueNotFound) {
				short[pair] = true
			}
		}
		mismatches := v1CodeMismatches(apicode.All(), short)
		lost := fmt.Sprintf("renders %q under /api/v1", v1Pair(apicode.IssueNotFound))
		if len(mismatches) != 2 || !slices.ContainsFunc(mismatches, func(m string) bool { return strings.Contains(m, lost) }) ||
			!slices.Contains(mismatches, `v1-codes.txt lists "NOT_A_CODE 499", which no constant renders under /api/v1`) {
			t.Fatalf("the list without ISSUE_NOT_FOUND 404 and with NOT_A_CODE 499: mismatches %q, want those two", mismatches)
		}
	})
}
