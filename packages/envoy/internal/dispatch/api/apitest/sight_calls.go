//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
)

type SightCall struct {
	Target string
	Sent   []string
	Short  bool
	File   bool
}

func SightSameHeaders(a http.Header, callA SightCall, b http.Header, callB SightCall) bool {
	normalized := func(header http.Header, call SightCall) http.Header {
		kept := http.Header{}
		for name, values := range header {
			switch name {
			case "Date", "X-Request-Id", "Server-Timing", "Content-Length":
				continue
			}
			for _, value := range values {
				kept.Add(name, SightNormalized(value, call))
			}
		}
		return kept
	}
	return reflect.DeepEqual(normalized(a, callA), normalized(b, callB))
}

func SightNormalized(body string, call SightCall) string {
	for i, sent := range call.Sent {
		if sent != "" && sent != "x" {
			body = strings.ReplaceAll(body, sent, fmt.Sprintf("<value %d>", i))
		}
	}
	return body
}

func HeldMarkers(markers []string, call SightCall, body string) []string {
	longestFirst := slices.Clone(call.Sent)
	slices.SortFunc(longestFirst, func(a, b string) int { return len(b) - len(a) })
	for _, sent := range longestFirst {
		if sent != SightHidden && slices.ContainsFunc(markers, func(marker string) bool { return strings.Contains(sent, marker) }) {
			body = withoutEcho(body, sent)
		}
	}
	var held []string
	for _, marker := range markers {
		if strings.Contains(body, marker) {
			held = append(held, marker)
		}
	}
	return held
}

// withoutEcho takes sent out of body where it stands by itself: in HIDDEN-12 the sent HIDDEN-1 is no echo.
func withoutEcho(body, sent string) string {
	continues := func(char byte) bool {
		return char >= '0' && char <= '9' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
	}
	var kept strings.Builder
	for {
		at := strings.Index(body, sent)
		if at < 0 {
			kept.WriteString(body)
			return kept.String()
		}
		end := at + len(sent)
		if at > 0 && continues(body[at-1]) || end < len(body) && continues(body[end]) {
			kept.WriteString(body[:end])
		} else {
			kept.WriteString(body[:at])
		}
		body = body[end:]
	}
}

func LeakedFields(body string, markers []string, call SightCall) []string {
	holds := func(text string) bool { return len(HeldMarkers(markers, call, text)) > 0 }
	if !holds(body) {
		return nil
	}
	var decoded any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		return []string{"(body)"}
	}
	found := map[string]bool{}
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for key, inner := range value {
				if holds(key) {
					found[path+"{}"] = true
				}
				walk(strings.TrimPrefix(path+"."+key, "."), inner)
			}
		case []any:
			for _, inner := range value {
				walk(path+"[]", inner)
			}
		case string:
			if holds(value) {
				found[path] = true
			}
		}
	}
	walk("", decoded)
	fields := make([]string, 0, len(found))
	for field := range found {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	return fields
}
