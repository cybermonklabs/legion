package api

import "time"

// The document view (plan section 1, item 6) is one document's text token and editor count on a
// page's live socket: a document_start frame once, then a document frame at each change of either.
// This file holds only what the rows of live_document_test.go and the fixture writer name; the
// view is not served yet (server.liveKinds holds no "document" kind), so a subscribe to it is
// refused INVALID_FRAME as at main.

// documentViewReread is how often a watch reads its document again while it has a subscription,
// whatever notice it heard or lost (plan section 1, item 7).
const documentViewReread = 5 * time.Second

// documentViewState is what one read of a watched document gave: the text read's token, unsettled
// and version (documentText), and the editor count, nil while it is not known
// (docs.API.EditorCount).
type documentViewState struct {
	token     string
	unsettled bool
	version   *int
	editors   *int
}

// start is sub's document_start frame at state.
func (state documentViewState) start(sub string) LiveDocumentStart {
	return LiveDocumentStart{}
}

// change is sub's document frame at state.
func (state documentViewState) change(sub string) LiveDocumentFrame {
	return LiveDocumentFrame{}
}

// documentViewRefusal is the error frame refusing a document view for err, the answer of the
// access the view shares with the text read; the socket sets its sub.
func documentViewRefusal(err error) LiveError {
	return LiveError{}
}
