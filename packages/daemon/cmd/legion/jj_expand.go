package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
)

var jjBuiltins = []string{
	"abandon", "absorb", "arrange", "bisect", "bookmark", "commit", "config", "converge", "debug", "describe",
	"diff", "diffedit", "duplicate", "edit", "evolog", "evolution-log", "file", "fix", "gerrit", "git",
	"help", "interdiff", "log", "metaedit", "new", "next", "obslog", "op", "operation", "parallelize",
	"prev", "rebase", "redo", "resolve", "restore", "revert", "root", "run", "show", "sign",
	"simplify-parents", "sparse", "split", "squash", "status", "tag", "undo", "unsign", "util", "version",
	"workspace",
}

var jjWordValues = []string{"-R", "--repository", "--at-operation", "--at-op", "--color", "--config", "--config-file"}

var jjWordFlags = []string{"--ignore-working-copy", "--no-integrate-operation", "--ignore-immutable", "--debug", "--quiet", "--no-pager"}

func jjCommandWord(args []string) int {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if _, offset, ok := jjOption(arg, jjWordValues); ok {
			if offset < 0 {
				i++
			}
			continue
		}
		switch {
		case slices.Contains(jjWordFlags, arg), arg == "--", jjHelpWord(arg):
		case len(arg) > 1 && arg[0] == '-':
			return -1
		default:
			return i
		}
	}
	return -1
}

func jjHelpWord(arg string) bool {
	return arg == "--help" || arg == "--version" || strings.HasPrefix(arg, "-h") || strings.HasPrefix(arg, "-V")
}

func jjCompleting() bool {
	value := os.Getenv("COMPLETE")
	return value != "" && value != "0"
}

var jjAliasRead = []string{"--ignore-working-copy", "--color=never", "config", "list", "--include-defaults", "-T",
	`if(name.starts_with("aliases.") || name == "ui.default-command", json(name) ++ " " ++ json(value) ++ "\n")`}

var jjOverridesBuiltin = regexp.MustCompile(`Cannot define an alias that overrides the built-in command '([^']*)'`)

type jjAliases struct {
	values   map[string]json.RawMessage
	builtins map[string]bool
	quoted   bool
}

type jjUnexpandable struct{ what, why string }

func (u jjUnexpandable) Error() string { return "could not expand " + u.what + ": " + u.why }

func readJJAliases(next string, env []string, stderr io.Writer) (jjAliases, error) {
	stdout, printed, code, err := runChild(next, env, jjAliasRead)
	if err != nil {
		return jjAliases{}, jjUnexpandable{"the command", "jj config list could not start: " + err.Error()}
	}
	fmt.Fprint(stderr, jjOnceOnly(printed))
	return parseJJAliases(stdout, printed, code)
}

func parseJJAliases(stdout, stderr string, code int) (jjAliases, error) {
	if code != 0 {
		return jjAliases{}, jjUnexpandable{"the command", "jj config list failed: " + jjErrorLine(stderr, "jj config list", code)}
	}
	a := jjAliases{values: map[string]json.RawMessage{}, builtins: map[string]bool{}}
	for _, warned := range jjOverridesBuiltin.FindAllStringSubmatch(stderr, -1) {
		a.builtins[warned[1]] = true
	}
	decoder := json.NewDecoder(strings.NewReader(stdout))
	for {
		var name string
		var value json.RawMessage
		err := decoder.Decode(&name)
		if errors.Is(err, io.EOF) {
			return a, nil
		}
		if err == nil {
			err = decoder.Decode(&value)
		}
		if err != nil {
			return jjAliases{}, jjUnexpandable{"the command", "jj config list printed what is no name and value in JSON: " + err.Error()}
		}
		a.values[name] = value
		if rest, ok := strings.CutPrefix(name, "aliases."); ok && (strings.HasPrefix(rest, `"`) || strings.HasPrefix(rest, "'")) {
			a.quoted = true
		}
	}
}

func jjBareName(word string) bool {
	return word != "" && strings.Trim(word, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-") == ""
}

func (a jjAliases) builtin(word string) bool {
	return slices.Contains(jjBuiltins, word) || a.builtins[word]
}

func (a jjAliases) defaultCommand() ([]string, error) {
	value, set := a.values["ui.default-command"]
	if !set {
		return []string{"log"}, nil
	}
	var word string
	if json.Unmarshal(value, &word) == nil {
		return []string{word}, nil
	}
	var words []string
	if json.Unmarshal(value, &words) != nil {
		return nil, jjUnexpandable{"ui.default-command", fmt.Sprintf("it is %s, which is neither a string nor a list of strings", value)}
	}
	return words, nil
}

func (a jjAliases) alias(word string) ([]string, bool, error) {
	if !jjBareName(word) {
		if a.quoted {
			return nil, false, jjUnexpandable{fmt.Sprintf("the command word %q", word), "it is no bare name, and the configuration names an alias by a quoted name, which legion jj does not read"}
		}
		return nil, false, nil
	}
	name := "aliases." + word
	value, plain := a.values[name]
	if !plain {
		var defined bool
		if value, defined = a.values[name+".definition"]; !defined {
			return nil, false, nil
		}
		if string(a.values[name+".enabled"]) == "false" {
			return nil, false, jjUnexpandable{name, "its enabled is false, which jj 0.45.1-sami ignores and jj 0.46.0 obeys"}
		}
		name += ".definition"
	}
	var words []string
	if json.Unmarshal(value, &words) != nil {
		return nil, false, jjUnexpandable{name, fmt.Sprintf("it is %s, which is no list of strings", value)}
	}
	return words, true, nil
}

type jjExpansion struct {
	name       string
	start, end int
}

func (a jjAliases) resolveAliases(line []string) ([]string, error) {
	var chain []jjExpansion
	for {
		at := jjCommandWord(line)
		if at < 0 || a.builtin(line[at]) {
			return line, nil
		}
		word := line[at]
		words, ok, err := a.alias(word)
		if err != nil {
			return nil, err
		}
		if !ok {
			return line, nil
		}
		for len(chain) > 0 {
			top := chain[len(chain)-1]
			if top.start <= at && at < top.end {
				if slices.ContainsFunc(chain, func(e jjExpansion) bool { return e.name == word }) {
					return nil, jjUnexpandable{"aliases." + word, "jj would expand it again inside its own expansion, a cycle jj refuses"}
				}
				break
			}
			chain = chain[:len(chain)-1]
			if below := len(chain) - 1; below >= 0 {
				chain[below].end += top.end - top.start - 1
			}
		}
		chain = append(chain, jjExpansion{name: word, start: at, end: at + len(words)})
		line = slices.Concat(line[:at], words, line[at+1:])
	}
}

func expandJJ(args []string, next string, env []string, stderr io.Writer) (line []string, read bool, err error) {
	at := jjCommandWord(args)
	switch {
	case at < 0 && slices.ContainsFunc(args, jjHelpWord):
		return nil, false, nil
	case at >= 0 && slices.Contains(jjBuiltins, args[at]):
		return args, false, nil
	}
	aliases, err := readJJAliases(next, env, stderr)
	if err != nil {
		return nil, true, err
	}
	if line, err = aliases.resolveAliases(args); err != nil {
		return nil, true, err
	}
	if jjCommandWord(line) < 0 {
		if slices.ContainsFunc(line, jjHelpWord) {
			return nil, true, nil
		}
		words, err := aliases.defaultCommand()
		if err != nil {
			return nil, true, err
		}
		if line, err = aliases.resolveAliases(slices.Concat(words, line)); err != nil {
			return nil, true, err
		}
	}
	if at := jjCommandWord(line); at < 0 || !aliases.builtin(line[at]) {
		return nil, true, nil
	}
	return line, true, nil
}
