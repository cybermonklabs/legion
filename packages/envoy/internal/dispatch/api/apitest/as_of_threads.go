//go:build testhooks

package apitest

import (
	"fmt"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func DecodeAsOfAnswer(t *testing.T, target string, response *httptest.ResponseRecorder) any {
	t.Helper()
	doc, err := DecodeAsOfBody(response.Body.Bytes())
	if err != nil {
		t.Fatalf("GET %s: decode the answer: %v: %s", target, err, AbbreviateAnswer(response.Body.Bytes()))
	}
	return doc
}

func PostsByID(doc any) map[string][]postAt {
	posts := map[string][]postAt{}
	EachPost(doc, "", func(path string, object map[string]any) {
		if id, _ := object["id"].(string); id != "" {
			posts[id] = append(posts[id], postAt{Path: path, Object: object})
		}
	}, func(string, map[string]any, string) {})
	return posts
}

type postAt struct {
	Path   string
	Object map[string]any
}

func NamedAbsent(absent []string, member string) bool {
	return slices.ContainsFunc(absent, func(pointer string) bool { return PointerMatches(pointer, member) })
}

func StringsHolding(doc any, words ...string) []string {
	var held []string
	var walk func(value any, path string)
	walk = func(value any, path string) {
		switch node := value.(type) {
		case map[string]any:
			for key, member := range node {
				walk(member, PointerJoin(path, key))
			}
		case []any:
			for index, element := range node {
				walk(element, PointerJoin(path, fmt.Sprint(index)))
			}
		case string:
			if slices.ContainsFunc(words, func(word string) bool { return strings.Contains(node, word) }) {
				held = append(held, OrRoot(path))
			}
		}
	}
	walk(doc, "")
	return held
}

func AskObjects(doc any) map[string][]postAt {
	found := map[string][]postAt{}
	var walk func(value any, path string)
	walk = func(value any, path string) {
		switch node := value.(type) {
		case map[string]any:
			if id, _ := node["id"].(string); id != "" {
				if _, ask := node["question"]; ask {
					found[id] = append(found[id], postAt{Path: path, Object: node})
				}
			}
			for key, member := range node {
				walk(member, PointerJoin(path, key))
			}
		case []any:
			for index, element := range node {
				walk(element, PointerJoin(path, strconv.Itoa(index)))
			}
		}
	}
	walk(doc, "")
	return found
}

type RowsRead struct {
	Answer    string
	Rows      float64
	Scans     []string
	Temporary float64
}

func RequireNoMoreWork(t *testing.T, targets []string, spare float64, read func(target string) RowsRead, lengthen func()) {
	t.Helper()
	lengthen()
	before := map[string]RowsRead{}
	for _, target := range targets {
		before[target] = read(target)
	}
	lengthen()
	for _, target := range targets {
		after := read(target)
		if after.Rows > before[target].Rows+spare {
			t.Errorf("GET %s as of the cut read %.0f rows, and %.0f once the database had thousands more that it is not built from:\n%s\nbefore:\n%s",
				target, before[target].Rows, after.Rows, strings.Join(after.Scans, "\n"), strings.Join(before[target].Scans, "\n"))
		}
		if after.Answer != before[target].Answer {
			t.Errorf("GET %s as of the cut answered other bytes once the database had rows that it is not built from", target)
		}
	}
}
