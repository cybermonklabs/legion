package store

import (
	"fmt"
	"slices"
	"strings"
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
