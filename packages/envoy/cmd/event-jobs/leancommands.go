package main

import (
	"fmt"
	"net/url"
	"strings"
)

type leanCommandGrammar struct {
	module string
	atom   string
}

func (c leanCommandGrammar) auditMark() string {
	return "command:" + url.QueryEscape(c.module) + ":" + url.QueryEscape(c.atom)
}

func readLeanCommandMark(mark string) (leanCommandGrammar, bool) {
	fields := strings.Split(mark, ":")
	if len(fields) != 3 || fields[0] != "command" {
		return leanCommandGrammar{}, false
	}
	module, moduleErr := url.QueryUnescape(fields[1])
	atom, atomErr := url.QueryUnescape(fields[2])
	return leanCommandGrammar{module: module, atom: atom}, moduleErr == nil && atomErr == nil && module != ""
}

func (c leanCommandGrammar) reason() string {
	source := "its own text"
	if c.module != "" {
		source = "module " + c.module
	}
	if c.atom != "" {
		return fmt.Sprintf("%s declares command %q", source, c.atom)
	}
	return source + " declares a custom command with no readable leading atom"
}

func leanCommandReason(text []byte, commands []leanCommandGrammar) string {
	if len(commands) == 0 {
		return ""
	}
	atoms := map[string]leanCommandGrammar{}
	for _, command := range commands {
		if command.atom == "" {
			return command.reason()
		}
		if _, exists := atoms[command.atom]; !exists {
			atoms[command.atom] = command
		}
	}
	lexer := leanLexer{rest: text, opensLine: true}
	lexer.header()
	prefixed := false
	for {
		interpolating := len(lexer.openBraces) > 0
		token := lexer.next(prefixed)
		switch token.kind {
		case leanEnd:
			return ""
		case leanBlank:
			continue
		case leanString:
		default:
			if !interpolating {
				word := string(token.text)
				if word == "#" {
					word = leanHashName(lexer.rest)
				}
				if command, found := atoms[word]; found {
					return command.reason()
				}
				if word != "" && word[0] == '#' {
					for {
						dot := strings.LastIndexByte(word, '.')
						if dot < 0 {
							break
						}
						word = word[:dot]
						if command, found := atoms[word]; found {
							return command.reason()
						}
					}
				}
			}
		}
		prefixed = token.kind == leanPrefix
	}
}
