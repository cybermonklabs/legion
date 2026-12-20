// Package nulbody finds the string of a JSON body that Dispatch would refuse for the U+0000 it
// holds, for a caller outside this module that stores a body's strings in PostgreSQL. NulInJSON is
// the walk Dispatch's input layer reads every JSON request body with
// (internal/dispatch/text/nuljson), so the caller finds the string Dispatch would refuse, by the
// same reading. That walk is an internal package, unreachable from another module, so this package
// is a public door onto it. It is a package apart from dispatchbody so that a change to the walk
// does not reach the tests of every package that imports dispatchbody.
package nulbody

import "github.com/sjawhar/envoy/internal/dispatch/text/nuljson"

// NulInJSON is the first string of the JSON value data that holds U+0000 - a member name or a
// value, in the order data writes them, every copy of a repeated member among them - and its
// place in data: planReason, tasks[0].text, a member's name with each U+0000 written as the six
// characters \u0000, or "body" for a bare string. found is false when no string holds one, and
// when data stops being JSON before one. The caller refuses with its own wording, saying where in
// value the U+0000 stands in its own count, and never sends value back.
func NulInJSON(data []byte) (place, value string, found bool) {
	return nuljson.NulInJSON("", data)
}
