package model

import (
	_ "embed"

	"github.com/sjawhar/envoy/internal/fold"
)

// CanonicalLogin is the stored form of a person's email: trimmed, with its ASCII letters lowered
// and nothing else folded (fold.Login, the one spelling of that rule, which the broker's
// record.CanonicalLogin reads too), the form the identity implementations name a person by and
// the people table holds.
//
// It is a file of its own because the author rule turns a reader into the credential a read binds
// through it (graphstore.ActingCredential), and the issue's backlink count kept in the background
// keys each stored part by that credential: the count's definition hashes this file's whole text
// (canonicalLoginSource), so an edit of it, a comment's included, makes a new definition and a
// refill rather than leave counts stored under a rule the build no longer runs.
func CanonicalLogin(login string) string {
	return fold.Login(login)
}

// canonicalLoginSource is this file's own text, as the build compiled it.
//
//go:embed canonical_login.go
var canonicalLoginSource string

// CanonicalLoginSource is the text of the file CanonicalLogin is declared in, as the build
// compiled it: one of the files of the credential rule the backlink count's definition hashes
// (refs, backlink_definition.go).
func CanonicalLoginSource() string {
	return canonicalLoginSource
}
