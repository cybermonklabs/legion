package config

import (
	"fmt"
	"regexp"
)

// roleWord is the grammar of a role's name: a word of lowercase letters, digits and hyphens, as a
// plan's step writes it.
var roleWord = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// maxRoleWord is the longest name a reader of a role's name takes as written: no name of a role
// is longer.
const maxRoleWord = 32

// roleGrammarWords is the role grammar as a refusal states it: what roleWordShape takes.
const roleGrammarWords = "a word of a-z, 0-9 and -, from a letter, at most 32 characters, with no run of 8 hex digits, no run of 10 letters and digits that holds a digit and no run of 16 letters and digits"

// roleWordShape reports whether a reader of a role's name may name word as written: a word of the
// role grammar (roleWord, at most maxRoleWord characters) that holds no token's run (tokenShaped).
// The grammar is the guard against a credential pasted where a name goes: a token holding an
// upper-case letter, a "_", a "/", a "+" or a "=", as a `ghp_…`, an `sk-ant-…` or a base64 token
// does, or longer than 32 characters, falls outside it, whatever runs it holds; tokenShaped then
// refuses the lower-case token that fits it, such as a 32-hex API key that starts with a letter.
// The readers of a project's `default_steps`, a hook's `roles` and an experiment's `roles` refuse
// any other word by its place in its list (roleEntryAt), never as written, and state
// roleGrammarWords; a word of this shape that is no role or a name given twice is named. The three
// role-keyed settings name a word only when it has a key's shape (keyShape).
func roleWordShape(word string) bool {
	return len(word) <= maxRoleWord && roleWord.MatchString(word) && !tokenShaped(word)
}

// roleEntryAt is the refusal of the entry at index (from 0) of the list key whose word no
// roleWordShape takes: its place, never its text, then what the entry must be (what: `a role's
// name is`), as the role grammar. It is the one refusal of such an entry in every list of roles'
// names: a project's `default_steps`, a hook's `roles` and an experiment's `roles`.
func roleEntryAt(key string, index int, what string) error {
	return fmt.Errorf("%s entry %d is outside the role grammar: %s %s", key, index+1, what, roleGrammarWords)
}
