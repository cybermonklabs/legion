package githubnametest

import "strings"

var Logins = map[string]bool{
	"ada": true, "Ada": true, "x-": true, "mona-cat_octo": true, "7": true, strings.Repeat("a", 39): true,
	"": false, strings.Repeat("a", 40): false, "-ada": false, "_ada": false, "ada ada": false,
	"ada/proofs": false, "ada.": false, "\u212Aelvin": false,
}

var RepositoryNames = map[string]bool{
	"proofs": true, "Proofs": true, "a.b-c_d": true, "...": true, ".github": true, strings.Repeat("r", 100): true,
	"": false, ".": false, "..": false, strings.Repeat("r", 101): false, "ada/proofs": false,
	"two words": false, "caf\u00e9": false,
}
