package graph

type GraphDepsInput struct {
	// QuestionMapETagKeys are the derived AES-256 keys for question-map ETags; see Deps.QuestionMapETagKeys.
	QuestionMapETagKeys [][]byte
}
