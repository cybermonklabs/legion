package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// lineFeedsOf is text with line feeds alone (pmdoc.LineFeeds), as a write stores an optional text:
// nil for nil, text itself where it holds no carriage return, and otherwise a new string, so the
// text the caller decoded is left as it was.
func lineFeedsOf(text *string) *string {
	if text == nil {
		return nil
	}
	if lined := pmdoc.LineFeeds(*text); lined != *text {
		return &lined
	}
	return text
}

// loneCRRefusal is the message of a refusal of field, an identifier that holds a lone carriage
// return, one no line feed follows (pmdoc.HoldsALoneCR). A write stores free text with line feeds
// alone (pmdoc.LineFeeds), but an identifier names one thing, which readers compare byte for byte,
// so the write refuses the identifier rather than store it changed. Each write checks the value as
// sent, before a trim could remove a carriage return at either end. A CR LF, a line feed and every
// other byte keep the rules each field already had.
func loneCRRefusal(field string) string {
	return field + " must not hold a lone carriage return (a CR that no line feed follows)"
}
