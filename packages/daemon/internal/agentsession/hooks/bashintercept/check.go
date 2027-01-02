package bashintercept

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
)

type compiledRule struct {
	foldASCII     bool
	regex         *regexp2.Regexp
	tool, message string
}

// Check returns the first refusal whose suggested tool is available. A nil rules slice uses Default.
func Check(command string, tools []string, rules []Rule) (block bool, message, tool string) {
	if rules == nil {
		rules = Default
	}
	compiled, _ := compileRules(rules, regexp2.DefaultMatchTimeout, false)
	message, tool, _ = check(context.Background(), command, tools, compiled)
	return message != "", message, tool
}

func compileRules(rules []Rule, timeout time.Duration, strict bool) ([]compiledRule, error) {
	compiled := make([]compiledRule, 0, len(rules))
	for i, rule := range rules {
		re, err := compileRule(rule)
		if err != nil && strict {
			return nil, fmt.Errorf("rule %d for %q: %w", i+1, rule.Tool, err)
		}
		if re != nil {
			re.MatchTimeout = timeout
			compiled = append(compiled, compiledRule{regex: re, foldASCII: strings.ContainsRune(rule.Flags, 'i'), tool: rule.Tool, message: rule.Message})
		}
	}
	return compiled, nil
}

func compileRule(rule Rule) (*regexp2.Regexp, error) {
	pattern, err := translateRegex(rule)
	if err != nil {
		return nil, err
	}
	opts := regexp2.RegexOptions(regexp2.ECMAScript)
	var seen uint32
	for _, flag := range rule.Flags {
		if flag < 'a' || flag > 'z' {
			return nil, fmt.Errorf("unknown regex flag %q", flag)
		}
		bit := uint32(1) << (flag - 'a')
		if seen&bit != 0 {
			return nil, fmt.Errorf("repeated regex flag %q", flag)
		}
		seen |= bit
		switch flag {
		case 'i':
			opts |= regexp2.IgnoreCase
		case 'm', 's', 'y': // Applied to the pattern below, rather than with regexp2 options.
		case 'd', 'g': // Indices and global match state do not affect a boolean test at index zero.
		default:
			return nil, fmt.Errorf("unknown regex flag %q", flag)
		}
	}
	re, err := regexp2.Compile(pattern, opts)
	if err != nil {
		return nil, fmt.Errorf("invalid regex: %w", err)
	}
	if seen&(1<<('y'-'a')) != 0 {
		// Check the unwrapped pattern first, so the wrapper cannot repair unmatched groups.
		re, err = regexp2.Compile(`\A(?:`+pattern+`)`, opts)
		if err != nil {
			return nil, fmt.Errorf("invalid sticky regex: %w", err)
		}
	}
	return re, nil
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
			matched, err := rule.match(candidate)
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

func (r compiledRule) match(candidate string) (bool, error) {
	if strings.IndexFunc(candidate, func(ch rune) bool {
		return ch > 0xffff || r.foldASCII && ch >= utf8.RuneSelf && unicode.ToLower(ch) < utf8.RuneSelf
	}) < 0 {
		return r.regex.MatchString(candidate)
	}
	// JavaScript without u or v matches UTF-16 units, including individual surrogates.
	units := make([]rune, 0, len(candidate))
	for _, ch := range candidate {
		if ch > 0xffff {
			hi, lo := utf16.EncodeRune(ch)
			units = append(units, hi, lo)
			continue
		}
		// ASCII-only insensitive patterns cannot distinguish this non-ASCII letter from another
		// non-ASCII non-word character. Prevent regexp2 from folding it to an ASCII letter.
		if r.foldASCII && ch >= utf8.RuneSelf && unicode.ToLower(ch) < utf8.RuneSelf {
			ch = utf8.RuneError
		}
		units = append(units, ch)
	}
	return r.regex.MatchRunes(units)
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
