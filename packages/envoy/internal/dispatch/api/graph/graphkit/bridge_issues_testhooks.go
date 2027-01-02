//go:build testhooks

package graphkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CandidateSnippetForTest = candidateSnippet

const DuplicateCandidateLimitForTest = DuplicateCandidateLimit

const DuplicateGateTimeoutForTest = duplicateGateTimeout

const DuplicateMinTermsForTest = duplicateMinTerms

const DuplicateTitleWordsSQLForTest = duplicateTitleWordsSQL

func FootnotesCalledInForTest[K comparable](ctx context.Context, codec doctext.Codec, parse footnoteParse, texts map[K]DrawnText) (map[K]core.BlockTreeSource, error) {
	return footnotesCalledIn(ctx, codec, parse, texts)
}

var ReadFootnoteParseForTest = readFootnoteParse

var NameTreeKindsForTest = nameTreeKinds

type RiskTextsForTest = RiskTexts

func TitleWordMarkedForTest(v *titleWord) bool { return v.marked }

func TitleWordTextForTest(v *titleWord) string { return v.text }

var TitleWordsForTest = titleWords

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type LensKindReadForTest = LensKindRead
