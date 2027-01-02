package apicode

// RetiredDocumentWritten is a write of new text to a retired document other than an issue's retired
// decisions document, such as one a pre-mortem conversion turned into a lens, or a decision on it,
// answered DOCUMENT_RETIRED.
var RetiredDocumentWritten = Condition{"retired document written"}
