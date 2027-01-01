package apicode

// MarkRevisionMissing is a mark that takes effect only over the state its caller read, sent without that state's version.
var MarkRevisionMissing = Condition{"mark revision missing"}
