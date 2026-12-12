package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

type measuredClaimPage struct {
	block      int64
	allVisible bool
}

func sameMeasuredClaimPages(a, b []measuredClaimPage) bool {
	return len(a) > 0 && slices.Equal(a, b)
}

func describeMeasuredClaimPages(pages []measuredClaimPage) string {
	var out strings.Builder
	for start := 0; start < len(pages); {
		end := start
		for end+1 < len(pages) && pages[end+1].block == pages[end].block+1 &&
			pages[end+1].allVisible == pages[start].allVisible {
			end++
		}
		if start > 0 {
			out.WriteByte(',')
		}
		fmt.Fprintf(&out, "%d", pages[start].block)
		if end != start {
			fmt.Fprintf(&out, "-%d", pages[end].block)
		}
		if pages[start].allVisible {
			out.WriteString(":visible")
		} else {
			out.WriteString(":hidden")
		}
		start = end + 1
	}
	return out.String()
}

func TestMeasuredClaimPagesMustHaveTheSameVisibility(t *testing.T) {
	t.Parallel()
	base := []measuredClaimPage{{0, true}, {1, false}, {3, true}}
	for _, tc := range []struct {
		name string
		head []measuredClaimPage
		want bool
	}{
		{"identical", []measuredClaimPage{{0, true}, {1, false}, {3, true}}, true},
		{"same counts but different pages", []measuredClaimPage{{0, false}, {1, true}, {3, true}}, false},
		{"different occupied page", []measuredClaimPage{{0, true}, {1, false}, {4, true}}, false},
		{"missing page", []measuredClaimPage{{0, true}, {1, false}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sameMeasuredClaimPages(base, tc.head); got != tc.want {
				t.Fatalf("same visibility = %t, want %t", got, tc.want)
			}
		})
	}
	if sameMeasuredClaimPages(nil, nil) {
		t.Fatal("two empty fixtures must not count as the same measured page state")
	}
}

func TestMeasuredClaimPageDescriptionKeepsEveryState(t *testing.T) {
	t.Parallel()
	pages := []measuredClaimPage{{0, true}, {1, true}, {2, false}, {4, false}, {5, false}, {8, true}}
	const want = "0-1:visible,2:hidden,4-5:hidden,8:visible"
	if got := describeMeasuredClaimPages(pages); got != want {
		t.Fatalf("page states = %q, want %q", got, want)
	}
}
