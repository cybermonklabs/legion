package apicode

// UnknownView is a view that Dispatch served once and serves no longer, which a page of an older
// build still asks for. It is not InvalidFrame: that code makes the page open another socket and
// ask again, since another build of the server may read the frame.
var UnknownView = frame("UNKNOWN_VIEW")
