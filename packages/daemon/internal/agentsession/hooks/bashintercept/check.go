package bashintercept

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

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
	message, tool, _ = check(context.Background(), command, tools, compileRules(rules, regexp2.DefaultMatchTimeout))
	return message != "", message, tool
}

func compileRules(rules []Rule, timeout time.Duration) []compiledRule {
	compiled := make([]compiledRule, 0, len(rules))
	for _, rule := range rules {
		if re := compileRule(rule); re != nil {
			re.MatchTimeout = timeout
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
		case 'm', 's', 'y': // Applied to the pattern below, rather than with regexp2 options.
		case 'd', 'g': // Indices and global match state do not affect a boolean test at index zero.
		default:
			return nil
		}
	}
	rule.Pattern = jsPattern(rule.Pattern, seen&(1<<('s'-'a')) != 0, seen&(1<<('m'-'a')) != 0)
	re, err := regexp2.Compile(rule.Pattern, opts)
	if err != nil {
		return nil
	}
	if seen&(1<<('y'-'a')) != 0 {
		// Check the unwrapped pattern first, so the wrapper cannot repair unmatched groups.
		re, err = regexp2.Compile(`\A(?:`+rule.Pattern+`)`, opts)
		if err != nil {
			return nil
		}
	}
	return re
}

func jsPattern(pattern string, dotAll, multiline bool) string {
	const nonLineEnd = `[^\n\r\u2028\u2029]`
	const anyChar = `[\s\S]`
	var b strings.Builder
	last := 0
	inClass := false
	for i := 0; i < len(pattern); i++ {
		start := i
		var replacement string
		switch ch := pattern[i]; {
		case ch == '\\' && i+1 < len(pattern):
			i++
			switch escaped := pattern[i]; escaped {
			case 'A', 'G', 'z', 'Z', 'p', 'P', 'a', 'e':
				// These are identity escapes in non-Unicode JavaScript, not regexp2 operators.
				replacement = pattern[i : i+1]
			case 'b':
				if !inClass {
					replacement = `(?:(?<=\w)(?!\w)|(?<!\w)(?=\w))`
				}
			case 'B':
				if !inClass {
					replacement = `(?:(?<=\w)(?=\w)|(?<!\w)(?!\w))`
				} else {
					replacement = "B"
				}
			}
		case inClass:
			inClass = ch != ']'
		case ch == '[':
			inClass = true
		case ch == '.':
			replacement = nonLineEnd
			if dotAll {
				replacement = anyChar
			}
		case ch == '^':
			if multiline {
				replacement = `(?<!` + nonLineEnd + `)`
			}
		case ch == '$':
			replacement = `(?!` + anyChar + `)`
			if multiline {
				replacement = `(?!` + nonLineEnd + `)`
			}
		}
		if replacement != "" {
			b.WriteString(pattern[last:start])
			b.WriteString(replacement)
			last = i + 1
		}
	}
	if last == 0 {
		return pattern
	}
	b.WriteString(pattern[last:])
	return b.String()
}

func check(ctx context.Context, command string, tools []string, rules []compiledRule) (message, tool string, err error) {
	if len(tools) == 0 || len(rules) == 0 {
		return "", "", nil
	}
	rule, err := firstMatch(ctx, command, tools, rules)
	if rule == nil && err == nil {
		// Like the Bash approval check with no cwd argument, consider a plain cd prefix
		// without requiring the driver to see the executor's workspace.
		if rest, ok := leadingCdRest(command); ok {
			rule, err = firstMatch(ctx, rest, tools, rules)
		}
	}
	if rule == nil {
		return "", "", err
	}
	return "Blocked: " + rule.message + "\n\nOriginal command: " + command, rule.tool, nil
}

func firstMatch(ctx context.Context, command string, tools []string, rules []compiledRule) (*compiledRule, error) {
	candidates := interceptionCandidates(command)
	for i := range rules {
		rule := &rules[i]
		if !slices.Contains(tools, rule.tool) {
			continue
		}
		for _, candidate := range candidates {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			matched, err := rule.regex.MatchString(candidate)
			if err != nil {
				return nil, fmt.Errorf("bash-interceptor rule for %q timed out", rule.tool)
			}
			if matched {
				return rule, nil
			}
		}
	}
	return nil, nil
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
