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
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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

// CheckLinesBesideToday fails the test for each line that is not today's check in the form
// results=standing, and at a past time for each that is not today's check with its newest result
// and what that one replaces. It answers the lines by block.
func CheckLinesBesideToday(t *testing.T, read CheckLinesRead) map[string]checkkit.CheckLine {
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
	todaysForm := form
	if !read.Heads {
		todaysForm += "&comparisons=none"
	}
	today := read.todaysChecks(t, todaysForm)
	got := lineObjects(t, body)
	if len(got) != len(today) {
		t.Errorf("%d lines of %s, want %d", len(got), form, len(today))
	}
	byBlock := make(map[string]checkkit.CheckLine, len(lines))
	for _, line := range lines {
		byBlock[line.BlockID] = line
	}
	for index, want := range today {
		block := want["block_id"].(string)
		if read.AsOf != nil {
			keepNewestResult(want)
		}
		at := slices.IndexFunc(got, func(line lineObject) bool { return line["block_id"] == block })
		if at != index {
			t.Errorf("check %s is line %d of %s, want line %d", block, at, form, index)
			continue
		}
		if !reflect.DeepEqual(got[at], want) {
			t.Errorf("the line of check %s of %s (heads %t) is not today's:\n got %s\nwant %s", block, form, read.Heads, lineText(got[at]), lineText(want))
		}
	}
	return byBlock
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

func keepNewestResult(check lineObject) {
	results, _ := check["results"].([]any)
	kept := ""
	check["results"] = slices.DeleteFunc(results, func(result any) bool {
		object := result.(lineObject)
		if kept != "" && object["id"] != kept {
			return true
		}
		kept = "none"
		if later, ok := object["supersession"].(lineObject); ok {
			kept = later["supersedes"].(string)
		}
		return false
	})
}
