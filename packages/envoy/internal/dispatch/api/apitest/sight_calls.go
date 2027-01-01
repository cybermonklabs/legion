//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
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
	Body   map[string]any
}

type SightLeak struct{ Field, Marker, Text string }

// SightText is body and, where its JSON escapes a character, what its strings and names say once they
// are decoded: an escape inside a marker hides it from a search of the body alone.
func SightText(body string) string {
	var decoded any
	if !strings.Contains(body, `\u`) && !strings.Contains(body, `\/`) || json.Unmarshal([]byte(body), &decoded) != nil {
		return body
	}
	text := []string{body}
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for name, inner := range value {
				text = append(text, name)
				walk(inner)
			}
		case []any:
			for _, inner := range value {
				walk(inner)
			}
		case string:
			text = append(text, value)
		}
	}
	walk(decoded)
	return strings.Join(text, "\n")
}

func SightLeaks(body string, markers []string, call SightCall) []SightLeak {
	markers = HeldMarkers(markers, call, SightText(body))
	if len(markers) == 0 {
		return nil
	}
	var leaks []SightLeak
	clean := map[string]bool{}
	add := func(field, text string) {
		if clean[text] {
			return
		}
		held := HeldMarkers(markers, call, text)
		clean[text] = len(held) == 0
		for _, marker := range held {
			if !slices.ContainsFunc(leaks, func(leak SightLeak) bool { return leak.Field == field && leak.Marker == marker }) {
				leaks = append(leaks, SightLeak{Field: field, Marker: marker, Text: text})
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

const sightLargeBody = 16 * 1024

func HeldMarkers(markers []string, call SightCall, body string) []string {
	originalSize := len(body)
	ids := sightUUIDHits(body, markers)
	var noPlantedWords, noHiddenKeys bool
	if originalSize >= sightLargeBody {
		noPlantedWords = !strings.Contains(body, "planted")
		noHiddenKeys = !strings.Contains(body, SightHidden)
	}
	var present []string
	for _, marker := range markers {
		if noPlantedWords && strings.HasPrefix(marker, "planted") || noHiddenKeys && strings.HasPrefix(marker, SightHidden) {
			continue
		}
		found, checked := ids[marker]
		if found || !checked && marker != "" && strings.Contains(body, marker) {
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
			body = WithoutEcho(WithoutEcho(body, sent), url.QueryEscape(sent))
		}
	}
	slices.SortStableFunc(present, longest)
	var held []string
	for _, marker := range present {
		// The replacements only delete bytes. Until one does, the first search still holds.
		if len(body) != originalSize && !strings.Contains(body, marker) {
			continue
		}
		held = append(held, marker)
		if strings.HasPrefix(marker, "planted") {
			body = strings.ReplaceAll(body, marker, "")
		}
	}
	return held
}

// sightUUIDHits finds all UUID-shaped markers in one scan of a large body.
// Each candidate has a dash at byte offset eight. Other marker shapes keep their literal searches.
func sightUUIDHits(body string, markers []string) map[string]bool {
	if len(body) < sightLargeBody || len(markers) < 8 {
		return nil
	}
	ids := make(map[string]bool)
	for _, marker := range markers {
		if len(marker) == 36 && marker[8] == '-' && marker[13] == '-' && marker[18] == '-' && marker[23] == '-' {
			ids[marker] = false
		}
	}
	if len(ids) < 8 {
		return nil
	}
	lastDash := len(body) - 28
	for at := 8; at <= lastDash; at++ {
		dash := strings.IndexByte(body[at:], '-')
		if dash < 0 || at+dash > lastDash {
			break
		}
		at += dash
		if id := body[at-8 : at+28]; body[at+5] == '-' && body[at+10] == '-' && body[at+15] == '-' {
			if _, tracked := ids[id]; tracked {
				ids[id] = true
			}
		}
	}
	return ids
}

// WithoutEcho takes sent out of body where it stands by itself: in HIDDEN-12 the sent HIDDEN-1 is no echo.
func WithoutEcho(body, sent string) string {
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
