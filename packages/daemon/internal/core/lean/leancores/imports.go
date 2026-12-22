package main

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// headerImports is the modules a Lean file's header imports, in its order: the `import <module>`
// commands before its first other command, past comments and white space. A file of Lean's module
// system (a header that starts `module`, whose imports may be `public`, `meta` or `private`) is
// refused, since its imports have kinds that the Bazel targets do not tell apart.
func headerImports(src string) ([]string, error) {
	var modules []string
	rest := src
	for first := true; ; first = false {
		rest = skipSpaceAndComments(rest)
		word, after := nextWord(rest)
		next, _ := nextWord(skipSpaceAndComments(after))
		switch {
		case word == "prelude":
			rest = after
			continue
		case first && word == "module", (word == "public" || word == "meta" || word == "private") && next == "import":
			return nil, fmt.Errorf("its header holds %q, a file of Lean's module system, which the Bazel targets do not read", word)
		case word == "import":
			module, tail := nextModule(skipSpaceAndComments(after))
			if module == "" {
				return nil, fmt.Errorf("an import names no module")
			}
			modules = append(modules, module)
			rest = tail
			continue
		}
		return modules, nil
	}
}

// skipSpaceAndComments drops leading white space, `--` line comments and `/- -/` block comments,
// which nest.
func skipSpaceAndComments(s string) string {
	for {
		s = strings.TrimLeftFunc(s, unicode.IsSpace)
		switch {
		case strings.HasPrefix(s, "--"):
			if i := strings.IndexByte(s, '\n'); i >= 0 {
				s = s[i+1:]
			} else {
				s = ""
			}
		case strings.HasPrefix(s, "/-"):
			depth, i := 0, 0
			for i < len(s) {
				switch {
				case strings.HasPrefix(s[i:], "/-"):
					depth++
					i += 2
				case strings.HasPrefix(s[i:], "-/"):
					depth--
					i += 2
				default:
					i++
				}
				if depth == 0 {
					break
				}
			}
			s = s[i:]
		default:
			return s
		}
	}
}

// nextWord is the run of letters at the start of s, and what follows it.
func nextWord(s string) (string, string) {
	end := 0
	for end < len(s) {
		r, size := utf8.DecodeRuneInString(s[end:])
		if !unicode.IsLetter(r) {
			break
		}
		end += size
	}
	return s[:end], s[end:]
}

// nextModule is the dotted name at the start of s (each part an identifier or a «guillemet»
// name), and what follows it.
func nextModule(s string) (string, string) {
	end := 0
	for {
		start := end
		if strings.HasPrefix(s[end:], "«") {
			close := strings.Index(s[end:], "»")
			if close < 0 {
				return "", s
			}
			end += close + len("»")
		} else {
			for end < len(s) {
				r, size := utf8.DecodeRuneInString(s[end:])
				if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '\'' || r == '!' || r == '?') {
					break
				}
				end += size
			}
		}
		if end == start {
			return "", s
		}
		if end < len(s) && s[end] == '.' {
			end++
			continue
		}
		return s[:end], s[end:]
	}
}
