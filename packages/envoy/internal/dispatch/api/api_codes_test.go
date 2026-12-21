package api

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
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

// v1PairFile is the name of the file of testdata/v1-codes/ or testdata/v1-code-exceptions/ that
// holds pair: its code in lower case, a hyphen and its status, a status the call names written
// "call" (issue_not_found-404.txt), so two changes that each add a pair write two files, and two
// that add one pair write one.
func v1PairFile(pair string) string {
	return strings.ToLower(strings.NewReplacer(" ", "-", "*", "call").Replace(pair)) + ".txt"
}

// readV1Codes reads the /api/v1 record under dir. listed is the pairs v1-codes.txt lists, where a
// `#` line is a comment and a pair's line may name the merge that added it after " #", and the
// pair of each file of v1-codes/, each with the file that lists it. exceptions is
// v1CodeExceptions and the pair of each file of v1-code-exceptions/, each with why. Such a file is
// named as v1PairFile names it and holds its pair, CODE STATUS, on its first line; an exception's
// file says why on the lines after it, and a pair's file holds nothing more. A directory that does
// not exist holds no file.
func readV1Codes(t *testing.T, dir string) (listed, exceptions map[string]string) {
	t.Helper()
	file, err := os.Open(filepath.Join(dir, "v1-codes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	listed = map[string]string{}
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
		listed[fields[0]+" "+fields[1]] = "v1-codes.txt"
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	exceptions = maps.Clone(v1CodeExceptions)
	for _, sub := range []string{"v1-codes", "v1-code-exceptions"} {
		entries, err := os.ReadDir(filepath.Join(dir, sub))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := sub + "/" + entry.Name()
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			pair, why, _ := strings.Cut(string(data), "\n")
			why = strings.Join(strings.Fields(why), " ")
			if fields := strings.Fields(pair); len(fields) != 2 || fields[0]+" "+fields[1] != pair {
				t.Fatalf("%s's first line %q is not CODE STATUS", name, pair)
			}
			if want := v1PairFile(pair); entry.Name() != want {
				t.Fatalf("%s holds %q, whose file is %s/%s", name, pair, sub, want)
			}
			switch {
			case sub == "v1-codes" && why != "":
				t.Fatalf("%s holds more than its pair %q", name, pair)
			case sub == "v1-codes":
				listed[pair] = name
			case why == "":
				t.Fatalf("%s does not say why /api/v1 answers %q", name, pair)
			default:
				exceptions[pair] = name + ": " + why
			}
		}
	}
	return listed, exceptions
}

// v1CodeMismatches names the pairs a /api/v1 constant of codes renders that listed does not hold
// and exceptions does not name, the listed pairs no constant renders, the exceptions that are no
// constant's pair, and the exceptions listed holds after all.
func v1CodeMismatches(codes []apicode.Code, listed, exceptions map[string]string) []string {
	var mismatches []string
	rendered := map[string]bool{}
	for _, code := range codes {
		if !code.InV1() {
			continue
		}
		pair := v1Pair(code)
		rendered[pair] = true
		if _, excepted := exceptions[pair]; !excepted && listed[pair] == "" {
			mismatches = append(mismatches, fmt.Sprintf("%s (%s) renders %q under /api/v1, which c8a44f97 never answered: list it in testdata/v1-codes/%[4]s, or say why in testdata/v1-code-exceptions/%[4]s",
				code, code.Name(), pair, v1PairFile(pair)))
		}
	}
	for pair, file := range listed {
		if !rendered[pair] {
			mismatches = append(mismatches, fmt.Sprintf("%s lists %q, which no constant renders under /api/v1", file, pair))
		}
	}
	for pair, why := range exceptions {
		if !rendered[pair] {
			mismatches = append(mismatches, fmt.Sprintf("the exception %q (%s) is no constant's v1 pair", pair, why))
		}
		if file := listed[pair]; file != "" {
			mismatches = append(mismatches, fmt.Sprintf("the exception %q (%s) is a pair %s lists", pair, why, file))
		}
	}
	slices.Sort(mismatches)
	return mismatches
}

// Every constant that renders under /api/v1 renders a pair c8a44f97 wrote, or a later merge on
// main added, or a file of testdata/v1-codes/ lists, or one of the named exceptions, and every pair
// the record lists is still some constant's. A v2-only code renders nothing under /api/v1.
func TestV1CodesAreTheCodesOfC8a44f97(t *testing.T) {
	t.Parallel()
	listed, exceptions := readV1Codes(t, "testdata")
	for _, mismatch := range v1CodeMismatches(apicode.All(), listed, exceptions) {
		t.Error(mismatch)
	}
	for _, code := range []apicode.Code{apicode.NoRoute, apicode.PositionInvalid, apicode.AskNotFound} {
		if code.InV1() {
			t.Errorf("%s renders under /api/v1, which never answered it", code)
		}
	}

	t.Run("a pair the list lost and a pair no constant renders fail it", func(t *testing.T) {
		short := map[string]string{"NOT_A_CODE 499": "v1-codes.txt"}
		for pair, file := range listed {
			if pair != v1Pair(apicode.IssueNotFound) {
				short[pair] = file
			}
		}
		mismatches := v1CodeMismatches(apicode.All(), short, exceptions)
		lost := fmt.Sprintf("renders %q under /api/v1", v1Pair(apicode.IssueNotFound))
		if len(mismatches) != 2 || !slices.ContainsFunc(mismatches, func(m string) bool { return strings.Contains(m, lost) }) ||
			!slices.Contains(mismatches, `v1-codes.txt lists "NOT_A_CODE 499", which no constant renders under /api/v1`) {
			t.Fatalf("the list without ISSUE_NOT_FOUND 404 and with NOT_A_CODE 499: mismatches %q, want those two", mismatches)
		}
	})

	// scratchRecord is a copy of the record, v1-codes.txt and the files of v1-codes/ and
	// v1-code-exceptions/, in a scratch directory, without the line or the file that holds the pair
	// drop, and with files beside it, each content by its path under that directory.
	scratchRecord := func(t *testing.T, drop string, files map[string]string) string {
		t.Helper()
		record, err := os.ReadFile(filepath.Join("testdata", "v1-codes.txt"))
		if err != nil {
			t.Fatal(err)
		}
		var kept strings.Builder
		for line := range strings.SplitAfterSeq(string(record), "\n") {
			if drop == "" || strings.TrimSpace(line) != drop {
				kept.WriteString(line)
			}
		}
		copied := map[string]string{"v1-codes.txt": kept.String()}
		for _, sub := range []string{"v1-codes", "v1-code-exceptions"} {
			entries, err := os.ReadDir(filepath.Join("testdata", sub))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			for _, entry := range entries {
				data, err := os.ReadFile(filepath.Join("testdata", sub, entry.Name()))
				if err != nil {
					t.Fatal(err)
				}
				if pair, _, _ := strings.Cut(string(data), "\n"); drop == "" || pair != drop {
					copied[sub+"/"+entry.Name()] = string(data)
				}
			}
		}
		maps.Copy(copied, files)
		dir := t.TempDir()
		for name, content := range copied {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	issueNotFound := v1Pair(apicode.IssueNotFound)
	issueNotFoundFile := v1PairFile(issueNotFound)

	t.Run("a pair file no constant renders fails it", func(t *testing.T) {
		listed, exceptions := readV1Codes(t, scratchRecord(t, "", map[string]string{"v1-codes/not_a_code-499.txt": "NOT_A_CODE 499\n"}))
		mismatches := v1CodeMismatches(apicode.All(), listed, exceptions)
		if want := `v1-codes/not_a_code-499.txt lists "NOT_A_CODE 499", which no constant renders under /api/v1`; !slices.Equal(mismatches, []string{want}) {
			t.Fatalf("the record beside v1-codes/not_a_code-499.txt: mismatches %q, want %q", mismatches, want)
		}
	})

	t.Run("an exception file of a pair the record lists fails it", func(t *testing.T) {
		listed, exceptions := readV1Codes(t, scratchRecord(t, "", map[string]string{
			"v1-code-exceptions/" + issueNotFoundFile: issueNotFound + "\na scratch exception\n",
		}))
		mismatches := v1CodeMismatches(apicode.All(), listed, exceptions)
		if len(mismatches) != 1 || !strings.Contains(mismatches[0], fmt.Sprintf("%q", issueNotFound)) || !strings.Contains(mismatches[0], "v1-codes.txt lists") {
			t.Fatalf("the record beside an exception file of %s: mismatches %q, want one naming the pair and the record", issueNotFound, mismatches)
		}
	})

	t.Run("a rendered pair in neither directory nor the record fails it", func(t *testing.T) {
		for _, held := range []map[string]string{
			{"v1-codes/" + issueNotFoundFile: issueNotFound + "\n"},
			{"v1-code-exceptions/" + issueNotFoundFile: issueNotFound + "\na scratch exception\n"},
		} {
			listed, exceptions := readV1Codes(t, scratchRecord(t, issueNotFound, held))
			if mismatches := v1CodeMismatches(apicode.All(), listed, exceptions); len(mismatches) != 0 {
				t.Errorf("the record without %s, beside %v: mismatches %q, want none", issueNotFound, slices.Sorted(maps.Keys(held)), mismatches)
			}
		}
		listed, exceptions := readV1Codes(t, scratchRecord(t, issueNotFound, map[string]string{}))
		mismatches := v1CodeMismatches(apicode.All(), listed, exceptions)
		if lost := fmt.Sprintf("renders %q under /api/v1", issueNotFound); len(mismatches) != 1 || !strings.Contains(mismatches[0], lost) {
			t.Fatalf("the record without %s and no file of it: mismatches %q, want one naming it", issueNotFound, mismatches)
		}
	})
}

// writtenRefusal is what a writer answered: its status and the body's code, with the body's bytes.
type writtenRefusal struct {
	status int
	code   string
	body   string
}

// writeUnder answers a request with write, through withAPIVersion(version) as the mount serves a
// route, or with no version on the request at all for version 0.
func writeUnder(t *testing.T, version apiVersion, write http.HandlerFunc) writtenRefusal {
	t.Helper()
	handler := write
	if version != 0 {
		handler = withAPIVersion(version, write)
	}
	response := httptest.NewRecorder()
	handler(response, httptest.NewRequest(http.MethodPost, "/api/scratch", nil))
	var body errorBody
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	return writtenRefusal{status: response.Code, code: body.Code, body: response.Body.String()}
}

// One constant renders its v1 pair on a request the mount marked v1, or left unmarked, and its v2
// pair on a request marked v2, split constants among them; a code the version does not answer is
// the server's mistake and answers 500 INTERNAL rather than a code the version never declared.
func TestWriteErrorAnswersTheRequestsVersion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		what    string
		write   http.HandlerFunc
		v1, v2  writtenRefusal
		v1Exact string
	}{
		{
			what:    "a body past its bound, CAP_EXCEEDED under /api/v1",
			write:   func(w http.ResponseWriter, r *http.Request) { writeError(w, r, apicode.CapExceededTooLarge, "too big") },
			v1:      writtenRefusal{status: http.StatusRequestEntityTooLarge, code: "CAP_EXCEEDED"},
			v2:      writtenRefusal{status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE"},
			v1Exact: `{"code":"CAP_EXCEEDED","error":"too big"}` + "\n",
		},
		{
			what: "a parent loop, returned as an error",
			write: func(w http.ResponseWriter, r *http.Request) {
				(&server{}).writeHandlerError(w, r, errorf(apicode.ParentCycle, "loop"))
			},
			v1: writtenRefusal{status: http.StatusConflict, code: "PARENT_INPUT"},
			v2: writtenRefusal{status: http.StatusConflict, code: "ISSUE_CYCLE"},
		},
		{
			what:  "a code both versions answer alike",
			write: func(w http.ResponseWriter, r *http.Request) { writeError(w, r, apicode.IssueNotFound, "no issue") },
			v1:    writtenRefusal{status: http.StatusNotFound, code: "ISSUE_NOT_FOUND"},
			v2:    writtenRefusal{status: http.StatusNotFound, code: "ISSUE_NOT_FOUND"},
		},
		{
			what:  "a v2-only code",
			write: func(w http.ResponseWriter, r *http.Request) { writeError(w, r, apicode.NoRoute, "no such route") },
			v1:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
			v2:    writtenRefusal{status: http.StatusNotFound, code: "NO_ROUTE"},
		},
		{
			what:  "a v1-only code",
			write: func(w http.ResponseWriter, r *http.Request) { writeError(w, r, apicode.APIV1Ended, "ended") },
			v1:    writtenRefusal{status: http.StatusGone, code: "API_V1_ENDED"},
			v2:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
		},
		{
			what:  "the zero Code",
			write: func(w http.ResponseWriter, r *http.Request) { writeError(w, r, apicode.Code{}, "none") },
			v1:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
			v2:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
		},
		{
			what: "the code whose status is the call's",
			write: func(w http.ResponseWriter, r *http.Request) {
				writeErrorAt(w, r, apicode.AnswerNotKept, http.StatusTeapot, "not kept")
			},
			v1: writtenRefusal{status: http.StatusTeapot, code: "ANSWER_NOT_KEPT"},
			v2: writtenRefusal{status: http.StatusTeapot, code: "ANSWER_NOT_KEPT"},
		},
		{
			what:  "that code given no status",
			write: func(w http.ResponseWriter, r *http.Request) { writeError(w, r, apicode.AnswerNotKept, "not kept") },
			v1:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
			v2:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
		},
		{
			what: "another code given a status",
			write: func(w http.ResponseWriter, r *http.Request) {
				writeErrorAt(w, r, apicode.IssueNotFound, http.StatusTeapot, "no issue")
			},
			v1: writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
			v2: writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
		},
	} {
		t.Run(test.what, func(t *testing.T) {
			for _, version := range []apiVersion{0, apiV1, apiV2} {
				want := test.v1
				if version == apiV2 {
					want = test.v2
				}
				got := writeUnder(t, version, test.write)
				if got.status != want.status || got.code != want.code {
					t.Errorf("version %d: answered %d %s (%s), want %d %s", version, got.status, got.code, got.body, want.status, want.code)
				}
				if test.v1Exact != "" && version != apiV2 && got.body != test.v1Exact {
					t.Errorf("version %d: body %q, want the bytes /api/v1 always wrote, %q", version, got.body, test.v1Exact)
				}
			}
		})
	}
}
