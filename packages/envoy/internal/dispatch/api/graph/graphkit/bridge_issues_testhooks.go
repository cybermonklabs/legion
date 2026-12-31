//go:build testhooks

package graphkit

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CandidateSnippetForTest = candidateSnippet

const DuplicateCandidateLimitForTest = DuplicateCandidateLimit

const DuplicateGateTimeoutForTest = duplicateGateTimeout

const DuplicateMinTermsForTest = duplicateMinTerms

const DuplicateTitleWordsSQLForTest = duplicateTitleWordsSQL

var NameTreeKindsForTest = nameTreeKinds

type RiskTextsForTest = RiskTexts

func TitleWordMarkedForTest(v *titleWord) bool { return v.marked }

func TitleWordTextForTest(v *titleWord) string { return v.text }

var TitleWordsForTest = titleWords

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type LensKindReadForTest = LensKindRead
