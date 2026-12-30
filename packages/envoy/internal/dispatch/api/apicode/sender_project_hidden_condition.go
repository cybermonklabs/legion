package apicode

// SenderProjectHidden is a direct message or a broadcast of a session that has a project which
// its credential does not see. Only the write's transaction reads that project, after every
// refusal for something else that the request names.
var SenderProjectHidden = Condition{"sending session's project hidden from its credential"}
