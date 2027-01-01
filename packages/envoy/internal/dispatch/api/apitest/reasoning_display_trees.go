//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

type WrittenText struct{ Field, Markdown string }

func PostTrees(t *testing.T, handler http.Handler, target string, body map[string]any, trees bool, want int) *httptest.ResponseRecorder {
	t.Helper()
	request := NewDispatchRequest(t, http.MethodPost, target, body, "alice")
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != want {
		t.Fatalf("POST %s %v (trees=%v): status=%d body=%s, want %d", target, body, trees, response.Code, response.Body.String(), want)
	}
	return response
}

func RequireTextTrees(t *testing.T, what string, answer *httptest.ResponseRecorder, at string, texts []WrittenText, empty []string) {
	t.Helper()
	for _, text := range texts {
		raw, held := ValueAt(t, answer, at+text.Field)
		var markdown string
		if !held || json.Unmarshal(raw, &markdown) != nil || markdown != text.Markdown {
			t.Fatalf("%s carries %s at %s, want the text written there, %q: %s", what, raw, at+text.Field, text.Markdown, answer.Body.String())
		}
		got, _ := ValueAt(t, answer, at+text.Field+"_tree")
		RequireTreeOf(t, what+": "+at+text.Field+"_tree", got, markdown, pmdoc.DisplayLatest)
	}
	for _, field := range empty {
		if raw, _ := ValueAt(t, answer, at+field); string(raw) != "null" {
			t.Fatalf("%s carries %s at %s, want null: %s", what, raw, at+field, answer.Body.String())
		}
		if tree, held := ValueAt(t, answer, at+field+"_tree"); held {
			t.Errorf("%s carries %s beside a field that holds no text: %s", what, at+field+"_tree", tree)
		}
	}
}

func RequireNoTrees(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	var value any
	if err := json.Unmarshal(answer.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode %s %s: %v", what, answer.Body.String(), err)
	}
	if keys := treeKeys(value, ""); len(keys) > 0 {
		slices.Sort(keys)
		t.Errorf("%s without the header carries %v: %s", what, keys, answer.Body.String())
	}
}

func treeKeys(value any, path string) []string {
	var found []string
	switch held := value.(type) {
	case map[string]any:
		for key, child := range held {
			at := key
			if path != "" {
				at = path + "." + key
			}
			if key == "trees" || strings.HasSuffix(key, "_tree") || strings.HasSuffix(key, "_trees") {
				found = append(found, at)
			}
			found = append(found, treeKeys(child, at)...)
		}
	case []any:
		for index, child := range held {
			found = append(found, treeKeys(child, path+"."+strconv.Itoa(index))...)
		}
	}
	return found
}
