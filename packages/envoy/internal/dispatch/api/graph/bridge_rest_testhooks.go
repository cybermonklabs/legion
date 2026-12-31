//go:build testhooks

package graph

var GraphExcerptBlockTextsForTest = graphExcerptBlockTexts

type GraphExcerptTextsForTest = graphExcerptTexts

func GraphExcerptTextsTimedOutForTest(v *graphExcerptTexts) bool { return v.timedOut }
