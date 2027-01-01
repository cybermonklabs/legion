//go:build testhooks

package testserver

import (
	"bytes"
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// CheckLinesRead is one read of an issue's check lines by the person Login.
type CheckLinesRead struct {
	Handler      http.Handler
	Served       *api.ServerForTest
	Issue, Login string
	At           string
	Heads, Trees bool
	AsOf         *time.Time
}

type lineObject = map[string]any

// CheckLinesBesideToday fails the test for each line that is not today's check with the newest
// result, the results that its standing names and what those replace. It answers the lines by
// block, and the results of today's check that its line leaves out.
func CheckLinesBesideToday(t *testing.T, read CheckLinesRead) (map[string]checkkit.CheckLine, map[string][]string) {
	t.Helper()
	form := "/api/v2/issues/" + read.Issue + "/checks?limit=200&results=standing"
	if read.AsOf != nil {
		form = "/api/v1/issues/" + read.Issue + "/results?results=standing&as_of=" + url.QueryEscape(read.AsOf.Format(time.RFC3339Nano))
	}
	if read.At != "" {
		form += "&at=" + read.At
	}
	lines, body := read.lines(t, form, true)
	if _, stored := read.lines(t, form, false); !bytes.Equal(body, stored) {
		t.Errorf("the lines of %s differ for a reader that stores nothing:\n got %s\nwant %s", form, body, stored)
	}
	evidence := read.todaysChecks(t, form)
	today := evidence
	if !read.Heads {
		today = read.todaysChecks(t, form+"&comparisons=none")
	}
	got := lineObjects(t, body)
	byBlock, left := make(map[string]checkkit.CheckLine, len(lines)), map[string][]string{}
	for _, line := range lines {
		byBlock[line.BlockID] = line
	}
	for index, want := range today {
		block := want["block_id"].(string)
		left[block] = keepNamedResults(want, evidence[index])
		at := slices.IndexFunc(got, func(line lineObject) bool { return line["block_id"] == block })
		if at != index {
			t.Errorf("check %s is line %d of %s, want line %d", block, at, form, index)
			continue
		}
		if !reflect.DeepEqual(got[at], want) {
			t.Errorf("the line of check %s of %s (heads %t) is not today's:\n got %s\nwant %s", block, form, read.Heads, lineText(got[at]), lineText(want))
		}
	}
	return byBlock, left
}

func (read CheckLinesRead) lines(t *testing.T, form string, readOnly bool) ([]checkkit.CheckLine, []byte) {
	t.Helper()
	reader, _, err := api.ServerOptionalActorForTest(read.Served, read.request(t, form))
	if err != nil {
		t.Fatalf("name the reader of %s: %v", form, err)
	}
	viewer, err := read.Served.ViewerOf(t.Context(), reader)
	if err != nil {
		t.Fatalf("read what the reader of %s sees: %v", form, err)
	}
	ctx := t.Context()
	ask := checkkit.CheckLinesAsk{Issue: read.Issue, Reader: viewer, ReadOnly: readOnly, At: read.At, Heads: read.Heads,
		Trees: read.Trees, Place: "/checks"}
	var absent []string
	if read.AsOf != nil {
		cut := asof.CutAt(*read.AsOf)
		ask.AsOf = &cut
		ctx = asof.WithLeaver(ctx, func(members []string) { absent = append(absent, members...) })
	}
	lines, err := checkkit.Of(read.Served.Server).ReadCheckLines(ctx, ask)
	if err != nil {
		t.Fatalf("read the check lines of %s: %v", form, err)
	}
	body, err := json.Marshal(map[string]any{"checks": lines})
	if err == nil && len(absent) != 0 {
		body, err = asof.OmitAbsent(body, absent)
	}
	if err != nil {
		t.Fatalf("write the check lines of %s: %v", form, err)
	}
	return lines, body
}

func (read CheckLinesRead) request(t *testing.T, path string) *http.Request {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, read.Login)
	if read.Trees {
		request.Header.Set(texttrees.Header, "1")
	}
	return request
}

func lineText(line lineObject) string {
	text, _ := json.Marshal(line)
	return string(text)
}

func (read CheckLinesRead) todaysChecks(t *testing.T, path string) []lineObject {
	t.Helper()
	response := httptest.NewRecorder()
	read.Handler.ServeHTTP(response, read.request(t, path))
	apitest.RequireTaken(t, "GET "+path, response, http.StatusOK)
	return lineObjects(t, response.Body.Bytes())
}

func lineObjects(t *testing.T, body []byte) []lineObject {
	t.Helper()
	var answer struct{ Checks, Items []lineObject }
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode %.300s: %v", body, err)
	}
	return append(answer.Checks, answer.Items...)
}

// keepNamedResults leaves in check what a line keeps and answers the ids of the others.
func keepNamedResults(check, evidence lineObject) []string {
	results, _ := check["results"].([]any)
	if len(results) == 0 {
		return nil
	}
	id := func(result any) string { return result.(lineObject)["id"].(string) }
	kept := map[string]bool{id(results[0]): true}
	name := func(holder any) {
		if object, ok := holder.(lineObject); ok {
			ids, _ := object["results"].([]any)
			for _, named := range ids {
				kept[named.(string)] = true
			}
			if ci, ok := object["ci"].(lineObject); ok {
				if derived, ok := ci["result"].(string); ok {
					kept[derived] = true
				}
			}
		}
	}
	stands, _ := evidence["pass_stands"].(lineObject)
	name(stands)
	subjects, _ := stands["subjects"].([]any)
	for _, subject := range subjects {
		name(subject)
	}
	if ci, ok := evidence["ci"].(lineObject); ok {
		name(lineObject{"ci": ci})
		if ci["result"] == nil && ci["commit"] == nil {
			if at := slices.IndexFunc(results, func(result any) bool { return strings.HasPrefix(id(result), core.CiResultIDPrefix) }); at >= 0 {
				kept[id(results[at])] = true
			}
		}
	}
	for _, result := range results {
		if later, ok := result.(lineObject)["supersession"].(lineObject); ok && kept[id(result)] {
			kept[later["supersedes"].(string)] = true
		}
	}
	var left []string
	check["results"] = slices.DeleteFunc(results, func(result any) bool {
		if !kept[id(result)] {
			left = append(left, id(result))
		}
		return !kept[id(result)]
	})
	return left
}
