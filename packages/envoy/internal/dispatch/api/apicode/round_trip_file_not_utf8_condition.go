package apicode

// RoundTripFileNotUTF8 is a markdown file round trip's file that holds a byte that is not UTF-8
// (POST /api/v2/markdown-round-trips and /markdown-file-round-trips), answered INVALID_UTF8 in the
// words its upload refuses its file with.
var RoundTripFileNotUTF8 = Condition{"round trip file not utf-8"}
