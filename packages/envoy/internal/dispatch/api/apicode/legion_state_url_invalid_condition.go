package apicode

// LegionStateURLInvalid is a Legion daemon's state_url that is blank, no absolute http(s) URL
// with a host and no path, or one that carries a user, password, query or fragment.
var LegionStateURLInvalid = Condition{"legion state url invalid"}
