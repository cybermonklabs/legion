package apicode

// RoundTripTextHoldsNUL is a markdown round trip's text or file that holds U+0000 (POST
// /api/v2/markdown-round-trips and /markdown-file-round-trips), answered NUL_CHARACTER in the
// words its upload refuses its content or its file with.
var RoundTripTextHoldsNUL = Condition{"round trip text holds a nul character"}
