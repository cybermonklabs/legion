package api

// graphDeps holds the graph module's part of Deps.
type graphDeps struct {
	// QuestionMapETagKeys are the 32-byte AES-256 keys derived from DISPATCH_SIGNING_KEY under
	// QuestionMapETagKeyInfo that seal and open GET /api/v1/references/questions ETags
	// (question_map_etag.go): the first seals, and any opens during key rotation. Nil disables
	// question-map ETags.
	QuestionMapETagKeys [][]byte
}

// GraphDepsInput holds the graph module's part of DepsInput.
type GraphDepsInput struct {
	// QuestionMapETagKeys are the derived AES-256 keys for question-map ETags; see Deps.QuestionMapETagKeys.
	QuestionMapETagKeys [][]byte
}

func newGraphDeps(input GraphDepsInput) graphDeps {
	return graphDeps{QuestionMapETagKeys: input.QuestionMapETagKeys}
}
