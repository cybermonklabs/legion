package bashintercept

import (
	"slices"
	"strings"

	"github.com/dlclark/regexp2"
)

type compiledRule struct {
	regex         *regexp2.Regexp
	tool, message string
}

// Check returns the first refusal whose suggested tool is available. A nil rules slice uses Default.
func Check(command string, tools []string, rules []Rule) (block bool, message, tool string) {
	if rules == nil {
		rules = Default
	}
	return check(command, tools, compileRules(rules))
}

func compileRules(rules []Rule) []compiledRule {
	compiled := make([]compiledRule, 0, len(rules))
	for _, rule := range rules {
		if re := compileRule(rule); re != nil {
			compiled = append(compiled, compiledRule{re, rule.Tool, rule.Message})
		}
	}
	return compiled
}

func compileRule(rule Rule) *regexp2.Regexp {
	opts := regexp2.RegexOptions(regexp2.ECMAScript)
	var seen uint32
	for _, flag := range rule.Flags {
		if flag < 'a' || flag > 'z' {
			return nil
		}
		bit := uint32(1) << (flag - 'a')
		if seen&bit != 0 {
			return nil
		}
		seen |= bit
		switch flag {
		case 'i':
			opts |= regexp2.IgnoreCase
		case 'm':
			opts |= regexp2.Multiline
		case 's':
			opts |= regexp2.Singleline
		case 'u', 'v':
			opts |= regexp2.Unicode
		case 'y':
			// Oh My Pi resets lastIndex to zero before every sticky match.
			rule.Pattern = `\A(?:` + rule.Pattern + `)`
		case 'd', 'g': // Indices and global match state do not affect a boolean test at index zero.
		default:
			return nil
		}
	}
	const unicodeFlags = 1<<('u'-'a') | 1<<('v'-'a')
	if seen&unicodeFlags == unicodeFlags {
		return nil
	}
	re, err := regexp2.Compile(rule.Pattern, opts)
	if err != nil {
		return nil
	}
	return re
}

func check(command string, tools []string, rules []compiledRule) (block bool, message, tool string) {
	if len(tools) == 0 || len(rules) == 0 {
		return false, "", ""
	}
	candidates := interceptionCandidates(command)
	for _, rule := range rules {
		if !slices.Contains(tools, rule.tool) {
			continue
		}
		for _, candidate := range candidates {
			if matched, _ := rule.regex.MatchString(candidate); matched {
				return true, "Blocked: " + rule.message + "\n\nOriginal command: " + command, rule.tool
			}
		}
	}
	return false, "", ""
}

func interceptionCandidates(command string) []string {
	whole := strings.TrimFunc(command, jsSpace)
	candidates := []string{whole}
	for _, segment := range Segments(command) {
		if segment.PipedStdin {
			continue
		}
		if segment.Text != whole {
			candidates = append(candidates, segment.Text)
		}
		if stripped := withoutLeadingEnvironmentAssignments(segment.Text); stripped != "" {
			candidates = append(candidates, stripped)
		}
	}
	return candidates
}

func withoutLeadingEnvironmentAssignments(command string) string {
	index := 0
	for index < len(command) {
		start := index
		for start < len(command) && (command[start] == ' ' || command[start] == '\t') {
			start++
		}
		if start == len(command) || !shellNameStart(command[start]) {
			break
		}
		end := start + 1
		for end < len(command) && (shellNameStart(command[end]) || '0' <= command[end] && command[end] <= '9') {
			end++
		}
		if end == len(command) || command[end] != '=' {
			break
		}
		index = skipShellWord(command, end+1)
		if index < 0 {
			return ""
		}
	}
	if index == 0 {
		return ""
	}
	return strings.TrimLeftFunc(command[index:], jsSpace)
}

func shellNameStart(ch byte) bool {
	return ch == '_' || 'a' <= ch && ch <= 'z' || 'A' <= ch && ch <= 'Z'
}

func skipShellWord(command string, start int) int {
	var quote byte
	for i := start; i < len(command); i++ {
		ch := command[i]
		switch {
		case quote == '\'':
			if ch == quote {
				quote = 0
			}
		case ch == '\\':
			if i+1 == len(command) {
				return -1
			}
			i++
		case ch == quote && quote != 0:
			quote = 0
		case quote == 0:
			switch ch {
			case '\'', '"':
				quote = ch
			case ' ', '\t':
				return i
			}
		}
	}
	if quote != 0 {
		return -1
	}
	return len(command)
}
