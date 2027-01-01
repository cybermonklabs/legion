//go:build testhooks

package apitest

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestHeaderDifferencesLetsOnlyTheValueOfANamedHeaderDiffer(t *testing.T) {
	t.Parallel()
	const first, second = "2026-12-31T17:00:00Z", "2026-12-31T17:00:01Z"
	headers := func(asOf, tag string) http.Header {
		held := http.Header{"Etag": {tag}, "Vary": {"Cookie", "Dispatch-Trees"}}
		if asOf != "" {
			held.Set(contracts.DispatchAsOfHeader, asOf)
		}
		return held
	}
	for _, row := range []struct {
		name          string
		answer, other http.Header
		want          []string
	}{
		{"the same headers", headers(first, `"a"`), headers(first, `"a"`), nil},
		{"two times", headers(first, `"a"`), headers(second, `"a"`), nil},
		{"no time in the answer", headers("", `"a"`), headers(second, `"a"`), []string{`answers the header Dispatch-As-Of [], and the other answer ["2026-12-31T17:00:01Z"]`}},
		{"no time in the other answer", headers(first, `"a"`), headers("", `"a"`), []string{`answers the header Dispatch-As-Of ["2026-12-31T17:00:00Z"], and the other answer []`}},
		{"two times and two tags", headers(first, `"a"`), headers(second, `"b"`), []string{`answers the header Etag ["\"a\""], and the other answer ["\"b\""]`}},
		{"a line more of a header", http.Header{"Vary": {"Cookie"}}, http.Header{"Vary": {"Cookie", "Dispatch-Trees"}}, []string{`answers the header Vary ["Cookie"], and the other answer ["Cookie" "Dispatch-Trees"]`}},
		{"a header in one line and in two", http.Header{"Vary": {"Cookie, Dispatch-Trees"}}, http.Header{"Vary": {"Cookie", "Dispatch-Trees"}}, nil},
		{"a member less in one line than in more", http.Header{"Vary": {"Cookie, Authorization"}}, http.Header{"Vary": {"Cookie", "Dispatch-Trees", "Authorization"}}, []string{`answers the header Vary ["Cookie, Authorization"], and the other answer ["Cookie" "Dispatch-Trees" "Authorization"]`}},
		{"an empty time and no time", http.Header{contracts.DispatchAsOfHeader: {""}}, http.Header{}, []string{`answers the header Dispatch-As-Of [""], and the other answer []`}},
	} {
		if got := HeaderDifferences(row.answer, row.other, contracts.DispatchAsOfHeader); !slices.Equal(got, row.want) {
			t.Errorf("%s: got %q, want %q", row.name, got, row.want)
		}
	}
	if got := HeaderDifferences(headers(first, `"a"`), headers(second, `"a"`)); len(got) != 1 {
		t.Errorf("two times with no header named: got %q, want one difference", got)
	}
}
