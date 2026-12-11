package api

import (
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// optionLineFeedsOf is options with each label and description with line feeds alone
// (pmdoc.LineFeeds), as lineFeedsOf is a text: nil for nil, options itself where none holds a
// carriage return, and otherwise a new slice, so the options the caller decoded are left as they
// were.
func optionLineFeedsOf(options *[]model.AskOption) *[]model.AskOption {
	if options == nil || !slices.ContainsFunc(*options, func(option model.AskOption) bool {
		return strings.Contains(option.Label, "\r") || strings.Contains(option.Description, "\r")
	}) {
		return options
	}
	lined := make([]model.AskOption, len(*options))
	for index, option := range *options {
		option.Label, option.Description = pmdoc.LineFeeds(option.Label), pmdoc.LineFeeds(option.Description)
		lined[index] = option
	}
	return &lined
}

// displayLineFeedsIn writes each of texts in place as a write stores a text a reader is shown as
// the tree the server reads it into: with line feeds alone but in the body of a display formula,
// whose bytes are the formula's (pmdoc.DisplayGrammar.LineFeeds), so the display read of what is
// stored gives each formula the source it was sent with. A read of a text's line endings that
// panicked is the error, pmdoc.ErrPanic, which goes back to the caller as its own error, never as
// a refusal of its input; that text and the ones after it are left as they were.
func displayLineFeedsIn(texts ...*string) error {
	grammar := pmdoc.DisplayGrammarNow()
	for _, text := range texts {
		lined, err := grammar.LineFeeds(*text)
		if err != nil {
			return err
		}
		*text = lined
	}
	return nil
}

// trimmedDisplayLineFeeds is text as a write that trims it stores a text a reader is shown as a
// display tree: trimmed, then read as displayLineFeedsIn reads it. The trim comes first so the
// formulas are those of the text stored: a trim after the read could turn an indented line the
// read took for code into a fence, or into a display formula's opening, and store its carriage
// returns the wrong way. A read that panicked is the error, as displayLineFeedsIn's is.
func trimmedDisplayLineFeeds(text string) (string, error) {
	trimmed := strings.TrimSpace(text)
	if err := displayLineFeedsIn(&trimmed); err != nil {
		return "", err
	}
	return trimmed, nil
}

// displayOptionLineFeeds writes each option's label and description in place as an ask stores
// them, since each is read for display as the ask's question is (texttrees.VisitAskTexts): the
// label, which validateAskOptions stores trimmed, trimmed and then read
// (trimmedDisplayLineFeeds), and the description, which no write trims, read as it is
// (displayLineFeedsIn). A read that panicked is the error, as displayLineFeedsIn's is.
func displayOptionLineFeeds(options []model.AskOption) error {
	for index := range options {
		label, err := trimmedDisplayLineFeeds(options[index].Label)
		if err != nil {
			return err
		}
		options[index].Label = label
		if err := displayLineFeedsIn(&options[index].Description); err != nil {
			return err
		}
	}
	return nil
}

// warnOfALoneCR warns that a later release will refuse an identifier's lone carriage return
// (pmdoc.HoldsALoneCR), without changing this write's existing handling. Call it with values as
// sent, before a trim could remove a CR. Identifiers are not rewritten as free text is.
//
// The warning names only the method, mounted route pattern and field, using the same method and
// pattern as accesslog. Values, paths and headers can hold the identifier, so none is logged.
// All routes share their server's bounded caller log and clock: at most one line per address and
// User-Agent every ten minutes. A caller the log cannot remember gets no line
// (auth.CallerLog.Due). An unmounted request has no warning route.
func warnOfALoneCR(r *http.Request, field string, values ...string) {
	if !slices.ContainsFunc(values, pmdoc.HoldsALoneCR) {
		return
	}
	served, mounted := r.Context().Value(mountKey{}).(*mount)
	if !mounted || served.loneCRs.callers == nil {
		return
	}
	if _, _, due, remembered := served.loneCRs.callers.Due(r, served.loneCRs.clock.Now()); due && remembered {
		route := served.name
		if r.Method != served.route.Method {
			// A GET mount also serves HEAD. Reuse the mounted name otherwise.
			route = r.Method + " " + served.route.Pattern
		}
		slog.Warn("dispatch: a write's identifier holds a lone carriage return (a CR that no line feed follows); a later release refuses it, so remove the lone CR",
			"route", route, "field", field)
	}
}

// loneCRWarner shares one server's caller log and clock with its mounted routes and their helpers.
type loneCRWarner struct {
	callers *auth.CallerLog
	clock   clock.Clock
}
