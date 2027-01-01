// routes_shapes.go declares the query parameters of this package's routes.
// How a route states its shape is in core's routes_shapes.go.
package asks

type relatedChecksQuery struct {
	Project    string `query:"project"`
	SourceKind string `query:"source_kind"`
	From       string `query:"from"`
	To         string `query:"to"`
}

type issueAsksQuery struct {
	State            string `query:"state"`
	Thread           string `query:"thread" enum:"1"`
	Order            string `query:"order" enum:"activity"`
	Limit            int    `query:"limit"`
	Before           string `query:"before"`
	Author           string `query:"author"`
	Document         string `query:"document" description:"Limit to asks anchored to this document ID and to the sources of its copied asks on the same issue. Cannot be combined with a request for a page."`
	IncludeIssueOpen string `query:"include_issue_open" enum:"1" description:"With document and state=all, also return all open asks on the issue for the Needs you list."`
	// AS_OF_NOT_SERVED: a page of threads is answered at the present only (refuseThreadPageAtCut).
	AsOf string `query:"as_of"`
}

type openAsksQuery struct {
	AuthorSession string `query:"author_session"`
	Project       string `query:"project"`
	Since         string `query:"since"`
	AsOf          string `query:"as_of"`
}
