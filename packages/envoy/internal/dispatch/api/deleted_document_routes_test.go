package api

type deletedDocumentAnswer int

const (
	answer410 deletedDocumentAnswer = iota + 1
	answerLive
	answerListed
)

var deletedDocumentAnswers = map[string]deletedDocumentAnswer{}

// AddDeletedDocumentAnswers adds entries to deletedDocumentAnswers, each from the module file of its route (addToMap).
func AddDeletedDocumentAnswers(entries map[string]deletedDocumentAnswer) struct{} {
	return addToMap("deletedDocumentAnswers", deletedDocumentAnswers, entries, servedAsKeyed)
}
