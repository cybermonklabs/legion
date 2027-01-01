//go:build testhooks

package apitest

import (
	"slices"
	"strings"
	"testing"
)

func TestHeldMarkersLosesNoWordToAValueThatTheCallSent(t *testing.T) {
	t.Parallel()
	markers := []string{SightHidden, "planted11child", "planted53asking", "planted62issue", "planted11childnote", "4cab940b-914a-40b0-958f-6b6132bcbfd2"}
	for _, row := range []struct {
		name, body string
		sent, want []string
	}{
		{"a number that a word holds", `{"title":"planted11child"}`, []string{"1"}, []string{"planted11child"}},
		{"two numbers", `{"title":"planted62issue"}`, []string{"2", "6"}, []string{"planted62issue"}},
		{"a kind that a word holds", `{"title":"planted53asking"}`, []string{"ask"}, []string{"planted53asking"}},
		{"another kind", `{"title":"planted62issue"}`, []string{"issue"}, []string{"planted62issue"}},
		{"a number that an id holds", `{"id":"4cab940b-914a-40b0-958f-6b6132bcbfd2"}`, []string{"4"}, []string{"4cab940b-914a-40b0-958f-6b6132bcbfd2"}},
		{"the key that the call named, alone", `{"error":"no issue HIDDEN-1, or no right to dispatch://HIDDEN-1/spec"}`, []string{"HIDDEN-1"}, nil},
		{"the id that the call named, alone", `{"error":"no document 4cab940b-914a-40b0-958f-6b6132bcbfd2"}`, []string{"4cab940b-914a-40b0-958f-6b6132bcbfd2"}, nil},
		{"another key that begins like the one named", `{"error":"no issue HIDDEN-1","next":"HIDDEN-12"}`, []string{"HIDDEN-1"}, []string{SightHidden}},
		{"another key after the one named", `{"error":"HIDDEN-1, HIDDEN-2"}`, []string{"HIDDEN-1"}, []string{SightHidden}},
		{"a key that begins the one named", `{"error":"HIDDEN-1, HIDDEN-12"}`, []string{"HIDDEN-12"}, []string{SightHidden}},
		{"a longer value that holds the project", `{"href":"/agents/session-of-HIDDEN-0001"}`, []string{"session-of-HIDDEN-0001"}, nil},
		{"an address that the call sent, in a link's query", `{"href":"/issues/SEEN-1/spec?q=dispatch%3A%2F%2FHIDDEN-1+way"}`, []string{"dispatch://HIDDEN-1"}, nil},
		{"another address in a link's query", `{"href":"/issues/SEEN-1/spec?q=dispatch%3A%2F%2FHIDDEN-12+way"}`, []string{"dispatch://HIDDEN-1"}, []string{SightHidden}},
		{"the longer of two words", `{"title":"planted11childnote"}`, nil, []string{"planted11childnote"}},
		{"the project itself, which no echo excuses", `{"project":"HIDDEN"}`, []string{SightHidden}, []string{SightHidden}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if held := HeldMarkers(markers, SightCall{Sent: row.sent}, row.body); !slices.Equal(held, row.want) {
				t.Errorf("with %q sent, %s holds %q, want %q", row.sent, row.body, held, row.want)
			}
		})
	}
}

func TestHeldMarkersKeepLiteralIDsThroughoutALargeAnswer(t *testing.T) {
	t.Parallel()
	const (
		first = "00000000-0000-0000-0000-000000000001"
		last  = "00000000-0000-0000-0000-000000000002"
		echo  = "00000000-0000-0000-0000-000000000003"
	)
	markers := []string{
		first, last, echo, "planted-detail",
		"00000000-0000-0000-0000-000000000004", "00000000-0000-0000-0000-000000000005",
		"00000000-0000-0000-0000-000000000006", "00000000-0000-0000-0000-000000000007",
		"00000000-0000-0000-0000-000000000008",
	}
	body := first + strings.Repeat(" a visible row-a-b ", 4096) + echo + " planted-detail prefix" + last
	want := []string{first, last, "planted-detail"}
	if held := HeldMarkers(markers, SightCall{Sent: []string{echo}}, body); !slices.Equal(held, want) {
		t.Errorf("large answer holds %q, want %q", held, want)
	}
}

// TestSightLeaksFindsAMarkerThatTheAnswerEscapes holds the search to what an answer says once it is
// decoded: a word, an address and a member's name, each with an escape inside, beside an answer
// whose escapes stand in no marker.
func TestSightLeaksFindsAMarkerThatTheAnswerEscapes(t *testing.T) {
	t.Parallel()
	markers := []string{SightHidden, "planted11child", "tour/arch-hidden"}
	for _, row := range []struct {
		name, body string
		want       []SightLeak
	}{
		{"a letter of a word", `{"title":"A \u0070lanted11child"}`, []SightLeak{{"title", "planted11child", "A planted11child"}}},
		{"a slash of an address", `{"repo":"tour\/arch-hidden"}`, []SightLeak{{"repo", "tour/arch-hidden", "tour/arch-hidden"}}},
		{"a letter of a member's name", `{"by":{"\u0048IDDEN":1}}`, []SightLeak{{"by{}", SightHidden, SightHidden}}},
		{"an escape beside no marker", `{"title":"\u003cb\u003e a\/b"}`, nil},
		{"an escape beside a word", `{"title":"\u003cplanted11child\u003e"}`, []SightLeak{{"title", "planted11child", "<planted11child>"}}},
	} {
		if leaks := SightLeaks(row.body, markers, SightCall{}); !slices.Equal(leaks, row.want) {
			t.Errorf("%s: %s shows %+v, want %+v", row.name, row.body, leaks, row.want)
		}
	}
}
