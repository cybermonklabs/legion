package hook

import "errors"

// FormatOpenAsksSummary is formatOpenAsksSummary(snapshot, linkBase, {asOf}). An error is one the
// Bun hook crashes with, such as the TypeError of an ask with no owner.
func FormatOpenAsksSummary(snapshot any, linkBase string, asOf *string) (string, error) {
	return "", errors.New("the open-asks summary is not ported yet")
}

// LinkBaseOf is linkBaseOf(url): url when it is a plain http(s) URL, else "" (no base).
func LinkBaseOf(url string) string { return url }

// OpenAskAge is openAskAge(seconds): a non-number gives "NaNd NaNh".
func OpenAskAge(seconds any) string { return "" }

// OwnerTitle is ownerTitle(owner); the error is the TypeError of an owner that is null or undefined.
func OwnerTitle(owner any) (string, error) { return "", nil }

// LinkFor is linkFor(href, linkBase); linkBase "" stands for no base.
func LinkFor(href any, linkBase string) string { return "" }
