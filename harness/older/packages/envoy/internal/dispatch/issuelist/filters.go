package issuelist

import (
	"strings"
	"unicode/utf8"
)

const MaxBoardQueryRunes = 200

// BoardFilters narrow a status or lane before the list cuts its page.
type BoardFilters struct {
	Q        string `query:"q"`
	OpenAsks bool   `query:"open_asks"`
	Unread   bool   `query:"unread"`
	Claim    string `query:"claim" enum:"takeable,unclaimed"`
	Roots    bool   `query:"roots"`
}

func (f BoardFilters) Text() (string, bool) {
	q := strings.TrimSpace(f.Q)
	return q, utf8.RuneCountInString(q) <= MaxBoardQueryRunes
}
