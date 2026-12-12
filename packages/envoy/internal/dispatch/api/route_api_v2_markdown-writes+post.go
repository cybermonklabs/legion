package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/markdown-writes", Auth: authAny, Versions: onlyV2,
		Description: "Write {doc}, a ProseMirror document tree, as Dispatch's Markdown, answering 200 {markdown}. " +
			"Writes nothing and reads no row. The tree is decoded and validated by the production JSON decoder " +
			"before the server's one serializer writes it: 400 INVALID_MARKDOWN for a tree outside the schema. " +
			"A server without this route answers 404 NO_ROUTE; a client must not write its own Markdown in place " +
			"of that answer.",
		Handler: s.postMarkdownWrite, Resource: "markdown-writes", Kind: kindComputation,
		Body:     requestBody{Kind: bodyJSON, Type: markdownWriteInput{}},
		Shape:    routeShape{Status: http.StatusOK, Response: markdownRoundTripResponse{}},
		Scope:    scopeNoWrite,
		Refusals: markdownWriteRefusals(undeclaredKeyRefusal),
	}
})
