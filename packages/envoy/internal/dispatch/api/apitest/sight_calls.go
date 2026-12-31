//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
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
	markers = HeldMarkers(markers, call, body)
	if len(markers) == 0 {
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
	var present []string
	for _, marker := range markers {
		if marker != "" && strings.Contains(body, marker) {
			present = append(present, marker)
		}
	}
	if len(present) == 0 {
		return nil
	}
	longest := func(a, b string) int { return len(b) - len(a) }
	longestFirst := slices.Clone(call.Sent)
	slices.SortFunc(longestFirst, longest)
	for _, sent := range longestFirst {
		if sent != SightHidden && slices.ContainsFunc(present, func(marker string) bool { return strings.Contains(sent, marker) }) {
			body = withoutEcho(body, sent)
		}
	}
	slices.SortStableFunc(present, longest)
	var held []string
	for _, marker := range present {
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
	var fields []string
	for _, leak := range SightLeaks(body, markers, call) {
		if !slices.Contains(fields, leak.Field) {
			fields = append(fields, leak.Field)
		}
	}
	return fields
}
