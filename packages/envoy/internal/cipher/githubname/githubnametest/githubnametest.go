// Package githubnametest holds githubname's tables of GitHub's own words, each word with
// githubname's verdict on it, written once: githubname's own tests hold its rules to them, and
// every holder of a rule githubname writes reads the same rows, so it gives githubname's verdict
// on each. It imports nothing but the standard library.
package githubnametest

import "strings"

// Logins is each word with whether it can be a GitHub login (githubname.ValidLogin): up to 39
// ASCII letters, digits, hyphens and underscores, starting with a letter or digit, read as
// written, so a capital is a login's and a rune that lowercases onto an ASCII letter (U+212A
// KELVIN SIGN onto k) is not.
var Logins = map[string]bool{
	"ada": true, "Ada": true, "x-": true, "mona-cat_octo": true, "7": true, strings.Repeat("a", 39): true,
	"": false, strings.Repeat("a", 40): false, "-ada": false, "_ada": false, "ada ada": false,
	"ada/proofs": false, "ada.": false, "\u212Aelvin": false,
}

// RepositoryNames is each word with whether it can be a GitHub repository's own name, without
// its owner (githubname.ValidRepositoryName): 1 to 100 ASCII letters, digits, '.', '-' and '_',
// and neither . nor .., which name no repository in a path.
var RepositoryNames = map[string]bool{
	"proofs": true, "Proofs": true, "a.b-c_d": true, "...": true, ".github": true, strings.Repeat("r", 100): true,
	"": false, ".": false, "..": false, strings.Repeat("r", 101): false, "ada/proofs": false,
	"two words": false, "caf\u00e9": false,
}
