//go:build testhooks

package testserver

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// CheckLinesRead is one read of where an issue's checks stand by the person Login.
type CheckLinesRead struct {
	Handler      http.Handler
	Served       *api.ServerForTest
	Issue, Login string
	At           string
	Trees        bool
	AsOf         *time.Time
}

// CheckForms is both forms of one read of an issue's checks, in the order of the document.
type CheckForms struct {
	Lines []displaymodel.CheckLine      `json:"checks"`
	Heads []displaymodel.CheckWithHeads `json:"check_heads"`
}

type checkObject = map[string]any

// CheckFormsBesideToday fails the test for each check whose two forms do not hold what today's reads
// of the checks hold of it. It answers the forms by block.
func CheckFormsBesideToday(t *testing.T, read CheckLinesRead) (map[string]displaymodel.CheckLine, map[string]displaymodel.CheckWithHeads) {
	t.Helper()
	forms, body := read.forms(t)
	if read.AsOf == nil {
		read.requireSameReadOnly(t, forms)
	}
	whole, standing := read.todaysChecks(t, ""), read.todaysChecks(t, "&results=standing")
	lines, heads := checkObjects(body["checks"]), checkObjects(body["check_heads"])
	if len(lines) != len(whole) || len(heads) != len(whole) {
		t.Fatalf("%d lines and %d checks with heads of %s, want %d of each", len(lines), len(heads), read.Issue, len(whole))
	}
	for index, today := range whole {
		if want := todaysHeads(today); !reflect.DeepEqual(heads[index], want) {
			t.Errorf("check %v of %s (at %q) with its heads is\n\t%s\nwant\n\t%s", today["block_id"], read.Issue, read.At, objectText(heads[index]), objectText(want))
		}
		if want := read.todaysLine(today, standing[index], lines[index]); !reflect.DeepEqual(lines[index], want) {
			t.Errorf("the line of check %v of %s (at %q) is\n\t%s\nwant\n\t%s", today["block_id"], read.Issue, read.At, objectText(lines[index]), objectText(want))
		}
	}
	if read.AsOf == nil {
		if got, want := PageStates(forms.Lines), PageStates(todaysStates(t, whole)); !maps.Equal(got, want) {
			t.Errorf("the lines of %s (at %q) show the states\n\t%v\nand today's checks\n\t%v", read.Issue, read.At, got, want)
		}
	}
	byLine, byHeads := map[string]displaymodel.CheckLine{}, map[string]displaymodel.CheckWithHeads{}
	for index, line := range forms.Lines {
		byLine[line.BlockID], byHeads[line.BlockID] = line, forms.Heads[index]
	}
	return byLine, byHeads
}

func (read CheckLinesRead) forms(t *testing.T) (CheckForms, checkObject) {
	t.Helper()
	path := "/api/v2/issues/" + read.Issue + "?exclude=artifacts&include=checks,check_heads"
	if read.AsOf != nil {
		path += "&as_of=" + url.QueryEscape(read.AsOf.Format(time.RFC3339Nano))
	}
	if read.At != "" {
		path += "&at=" + read.At
	}
	response := httptest.NewRecorder()
	read.Handler.ServeHTTP(response, read.request(t, path))
	apitest.RequireTaken(t, "GET "+path, response, http.StatusOK)
	return apitest.DecodeBody[CheckForms](t, response), apitest.DecodeBody[checkObject](t, response)
}

// requireSameReadOnly fails the test where a reader that stores nothing is answered another thing.
func (read CheckLinesRead) requireSameReadOnly(t *testing.T, want CheckForms) {
	t.Helper()
	reader, _, err := api.ServerOptionalActorForTest(read.Served, read.request(t, "/api/v2/issues/"+read.Issue))
	if err != nil {
		t.Fatalf("name %s: %v", read.Login, err)
	}
	viewer, err := read.Served.ViewerOf(t.Context(), reader)
	if err != nil {
		t.Fatalf("read the projects of %s: %v", read.Login, err)
	}
	ctx := core.WithHeldViewer(t.Context(), viewer)
	checks, err := checkkit.Of(read.Served.Server).ReadChecks(ctx, checkkit.ChecksAsk{Issue: read.Issue, At: read.At, ReadOnly: true, Trees: read.Trees})
	if err != nil {
		t.Fatalf("read the checks of %s and store nothing: %v", read.Issue, err)
	}
	got, _ := json.Marshal(CheckForms{Lines: checks.Lines(ctx, "/checks"), Heads: checks.Heads(ctx, "/check_heads")})
	if answered, _ := json.Marshal(want); string(got) != string(answered) {
		t.Errorf("the checks of %s differ for a reader that stores nothing:\n got %s\nwant %s", read.Issue, got, answered)
	}
}

func (read CheckLinesRead) request(t *testing.T, path string) *http.Request {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, read.Login)
	if read.Trees {
		request.Header.Set(texttrees.Header, "1")
	}
	return request
}

func (read CheckLinesRead) todaysChecks(t *testing.T, form string) []checkObject {
	t.Helper()
	path := "/api/v2/issues/" + read.Issue + "/checks?limit=200" + form
	if read.AsOf != nil {
		path = "/api/v1/issues/" + read.Issue + "/results?as_of=" + url.QueryEscape(read.AsOf.Format(time.RFC3339Nano)) + form
	}
	if read.At != "" {
		path += "&at=" + read.At
	}
	response := httptest.NewRecorder()
	read.Handler.ServeHTTP(response, read.request(t, path))
	apitest.RequireTaken(t, "GET "+path, response, http.StatusOK)
	body := apitest.DecodeBody[checkObject](t, response)
	if items, paged := body["items"]; paged {
		return checkObjects(items)
	}
	return checkObjects(body["checks"])
}

// todaysHeads is today's whole check with the results of its CI runs apart and the others counted.
func todaysHeads(today checkObject) checkObject {
	want := maps.Clone(today)
	ofRuns, recorded := []any{}, 0
	for _, result := range checkObjects(today["results"]) {
		if ofCIRun(result) {
			ofRuns = append(ofRuns, result)
		} else {
			recorded++
		}
	}
	delete(want, "results")
	want["ci_results"], want["result_count"] = ofRuns, float64(recorded)
	return want
}

// todaysLine is what the line of a check has to hold, by today's check whole and today's check with
// the results that stand. Today's form also keeps what a result replaces, so such a one may be
// missing in line.
func (read CheckLinesRead) todaysLine(whole, standing, line checkObject) checkObject {
	want := checkObject{"deciding_results": []any{}, "result_count": todaysHeads(whole)["result_count"]}
	for _, member := range []string{"block_id", "ref", "text", "text_tree", "when", "branches", "subject", "serves", "version", "repo", "ci_unread", "pass_stands"} {
		if value, held := whole[member]; held {
			want[member] = value
		}
	}
	if stands, held := want["pass_stands"].(checkObject); held {
		stands = maps.Clone(stands)
		delete(stands, "subjects")
		want["pass_stands"] = stands
	}
	kept := checkObjects(standing["results"])
	replaced, deciding := map[any]bool{}, map[any]bool{}
	for _, result := range kept {
		if later, held := result["supersession"].(checkObject); held {
			replaced[later["supersedes"]] = true
		}
	}
	for _, result := range checkObjects(line["deciding_results"]) {
		deciding[result["id"]] = true
	}
	for index, result := range kept {
		if read.AsOf != nil && index != 0 || index != 0 && replaced[result["id"]] && !deciding[result["id"]] {
			continue
		}
		want["deciding_results"] = append(want["deciding_results"].([]any), todaysDeciding(result))
	}
	return want
}

// todaysStates is today's whole checks as lines that hold every result.
func todaysStates(t *testing.T, whole []checkObject) []displaymodel.CheckLine {
	t.Helper()
	rows := make([]checkObject, len(whole))
	for index, today := range whole {
		results := []any{}
		for _, result := range checkObjects(today["results"]) {
			results = append(results, todaysDeciding(result))
		}
		rows[index] = maps.Clone(today)
		rows[index]["deciding_results"] = results
	}
	text, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	var lines []displaymodel.CheckLine
	if err := json.Unmarshal(text, &lines); err != nil {
		t.Fatal(err)
	}
	return lines
}

// PageStates is the state that the issue page shows for each check, by the rules of its
// statement-rules.ts. The page counts the checks that passed and the statements that are met from these.
func PageStates(checks []displaymodel.CheckLine) map[string]string {
	var named *displaymodel.DecidingResult
	for _, check := range checks {
		for _, result := range pageStanding(check) {
			if result.CommitSHA != "" && !wordsMoved(result) && (named == nil || result.CreatedAt.After(named.CreatedAt)) {
				named = &result
			}
		}
	}
	states := make(map[string]string, len(checks))
	for _, check := range checks {
		state, commit := pageState(check)
		if named != nil && (state == "passed" || state == "failed") && commit != named.CommitSHA {
			state = "older"
		}
		states[check.BlockID] = state
	}
	return states
}

func pageState(check displaymodel.CheckLine) (state, commit string) {
	stands := check.PassStands
	unknown := stands.Answer == model.PassStandsUnknown
	if unknown && stands.Reason != model.PassStandsReasonPassAndFail && (check.CIUnread || stands.Reason == model.PassStandsReasonReadFailed) {
		return "unreadable", ""
	}
	if (check.Subject == "production" || check.Subject == "graph") && check.When != docs.CheckWhenBeforeMerge && stands.Reason != model.PassStandsReasonNoResult {
		if unknown {
			return "unmarked", ""
		}
		for _, result := range check.DecidingResults {
			if len(stands.Results) != 0 && result.ID == stands.Results[0] {
				commit = result.CommitSHA
			}
		}
		if stands.Answer == model.PassStandsYes {
			return "passed", commit
		}
		return "failed", commit
	}
	standing := pageStanding(check)
	for _, result := range standing {
		if !wordsMoved(result) && result.CommitAnswer == model.CommitAtBasis {
			if result.Verdict == "pass" {
				return "passed", result.CommitSHA
			}
			return "failed", result.CommitSHA
		}
	}
	switch {
	case !slices.ContainsFunc(check.DecidingResults, func(result displaymodel.DecidingResult) bool { return result.NotCounted == "" }):
		return "no-result", ""
	case stands.Answer == model.PassStandsYes:
		return "passed", ""
	case unknown:
		return "unmarked", ""
	case len(standing) == 0:
		return "retracted", ""
	case wordsMoved(standing[0]) || standing[0].CommitAnswer == model.CommitOtherCommit:
		return "older", ""
	}
	return "failed", standing[0].CommitSHA
}

// pageStanding is the results of check that count and are not retracted, newest first.
func pageStanding(check displaymodel.CheckLine) []displaymodel.DecidingResult {
	standing := slices.DeleteFunc(slices.Clone(check.DecidingResults), func(result displaymodel.DecidingResult) bool {
		return result.NotCounted != "" || result.RetractedAt != nil
	})
	slices.SortStableFunc(standing, func(one, other displaymodel.DecidingResult) int { return other.CreatedAt.Compare(one.CreatedAt) })
	return standing
}

func wordsMoved(result displaymodel.DecidingResult) bool {
	return result.CheckWordsMoved != nil && *result.CheckWordsMoved
}

func todaysDeciding(result checkObject) checkObject {
	want := checkObject{}
	for _, member := range []string{"id", "verdict", "commit_sha", "created_at", "check_words_moved", "not_counted"} {
		if value, held := result[member]; held {
			want[member] = value
		}
	}
	if stands, held := result["commit_stands"].(checkObject); held {
		want["commit_answer"] = stands["answer"]
	}
	if retracted, held := result["retracted"].(checkObject); held {
		want["retracted_at"] = retracted["created_at"]
	}
	return want
}

func ofCIRun(result checkObject) bool {
	return strings.HasPrefix(result["id"].(string), core.CiResultIDPrefix)
}

func checkObjects(list any) []checkObject {
	rows, _ := list.([]any)
	objects := make([]checkObject, len(rows))
	for index, row := range rows {
		objects[index] = row.(checkObject)
	}
	return objects
}

func objectText(object checkObject) string {
	text, _ := json.Marshal(object)
	return string(text)
}

// DecidingIDs are the ids of the deciding results of line, in their order.
func DecidingIDs(line displaymodel.CheckLine) []string {
	return slices.Collect(func(yield func(string) bool) {
		for _, result := range line.DecidingResults {
			if !yield(result.ID) {
				return
			}
		}
	})
}
