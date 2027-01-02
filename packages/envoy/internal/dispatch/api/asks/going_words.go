package asks

var goingAskWords = map[string]string{
	"after": "after", "asked_of": "people asked", "kind": "kind of ask", "multiple": "several answers allowed",
	"responds_to": "responds to", "under": "under", "delete_count": "count of deletes", "words_revision": "revision of the words",
}

var goingAskUnfilled = map[string]string{
	"comparison": "it names a comparison of the question that its writer made with dry_run=true, and the bar opens the ask that its person words without one",
	"force":      "it opens the ask past the refusal of a comparison, and the bar makes no comparison",
	"unread":     "it says that the writer heard no result of a comparison, and the bar makes no comparison",
}
