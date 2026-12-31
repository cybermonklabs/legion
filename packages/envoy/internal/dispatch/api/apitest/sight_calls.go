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
	Held   string
}

type SightLeak struct{ Field, Marker string }

func SightLeaks(body string, markers []string, call SightCall) []SightLeak {
	if len(HeldMarkers(markers, call, body)) == 0 {
		return nil
	}
	var leaks []SightLeak
	add := func(field, text string) {
		for _, marker := range HeldMarkers(markers, call, text) {
			if leak := (SightLeak{Field: field, Marker: marker}); !slices.Contains(leaks, leak) {
				leaks = append(leaks, leak)
			}
		}
	}
	var decoded any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		add("(body)", body)
		return leaks
	}
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for key, inner := range value {
				add(path+"{}", key)
				walk(strings.TrimPrefix(path+"."+key, "."), inner)
			}
		case []any:
			for _, inner := range value {
				walk(path+"[]", inner)
			}
		case string:
			add(path, value)
		}
	}
	walk("", decoded)
	slices.SortFunc(leaks, func(a, b SightLeak) int {
		return strings.Compare(a.Field+" "+a.Marker, b.Field+" "+b.Marker)
	})
	return leaks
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
		if sent != SightHidden && sent != SightSeen && sent != "x" {
			body = strings.ReplaceAll(body, sent, "")
		}
	}
	longestMarker := slices.Clone(markers)
	slices.SortStableFunc(longestMarker, func(a, b string) int { return len(b) - len(a) })
	var held []string
	for _, marker := range longestMarker {
		if !strings.Contains(body, marker) {
			continue
		}
		held = append(held, marker)
		if strings.HasPrefix(marker, "planted") {
			body = strings.ReplaceAll(body, marker, "")
		}
	}
	return held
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
