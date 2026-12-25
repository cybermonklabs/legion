package main

import (
	"fmt"
	"go/build"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

func depguardMessage(importPath, rule string) string {
	return fmt.Sprintf("import '%s' is not allowed from list '%s'", importPath, rule)
}

var depguardFiles = map[string]string{"$all": "**/*.go", "$test": "**/*_test.go"}

const gostd = "$gostd"

type compiledRule struct {
	name            string
	listMode        string
	files, negFiles []*regexp.Regexp
	allow, deny     []string
}

func compileRule(r rule) (compiledRule, error) {
	c := compiledRule{name: r.Name, listMode: r.ListMode}
	for _, entry := range r.Files {
		negated := strings.HasPrefix(entry, "!")
		entry = strings.TrimPrefix(entry, "!")
		if expanded, ok := depguardFiles[entry]; ok {
			entry = expanded
		}
		re, err := globRegexp(entry)
		if err != nil {
			return compiledRule{}, fmt.Errorf("rule %s: %w", r.Name, err)
		}
		if negated {
			c.negFiles = append(c.negFiles, re)
		} else {
			c.files = append(c.files, re)
		}
	}
	var err error
	if c.allow, err = expandList(r.Allow); err != nil {
		return compiledRule{}, err
	}
	if c.deny, err = expandList(r.Deny); err != nil {
		return compiledRule{}, err
	}
	return c, nil
}

func expandList(list []string) ([]string, error) {
	var expanded []string
	for _, entry := range list {
		if entry != gostd {
			expanded = append(expanded, entry)
			continue
		}
		tops, err := stdTops()
		if err != nil {
			return nil, err
		}
		expanded = append(expanded, tops...)
	}
	slices.Sort(expanded)
	return expanded, nil
}

var stdTops = sync.OnceValues(func() ([]string, error) {
	src := filepath.Join(build.Default.GOROOT, "src")
	entries, err := os.ReadDir(src)
	if err != nil {
		return nil, fmt.Errorf("read the standard library for %s: %w", gostd, err)
	}
	var tops []string
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != "testdata" {
			tops = append(tops, entry.Name())
		}
	}
	return tops, nil
})

func (c compiledRule) matchesFile(name string) bool {
	inAllowed := len(c.files) == 0 || slices.ContainsFunc(c.files, func(re *regexp.Regexp) bool { return re.MatchString(name) })
	inDenied := slices.ContainsFunc(c.negFiles, func(re *regexp.Regexp) bool { return re.MatchString(name) })
	return inAllowed && !inDenied
}

func (c compiledRule) allows(imp string) bool {
	inAllowed, allowIdx := inPrefixList(imp, c.allow)
	inDenied, denyIdx := inPrefixList(imp, c.deny)
	longerAllow := inAllowed && inDenied && len(c.allow[allowIdx]) > len(c.deny[denyIdx])
	switch c.listMode {
	case "lax":
		return !inDenied || longerAllow
	case "strict":
		return inAllowed && (!inDenied || longerAllow)
	default:
		return (len(c.allow) == 0 || inAllowed) && !inDenied
	}
}

func (c compiledRule) refuses(name, imp string) bool {
	return c.matchesFile("/"+name) && !c.allows(imp)
}

func inPrefixList(str string, list []string) (bool, int) {
	idx := sort.Search(len(list), func(i int) bool { return strings.TrimRight(list[i], "$") > str }) - 1
	if idx < 0 {
		return false, idx
	}
	entry := list[idx]
	if exact, ok := strings.CutSuffix(entry, "$"); ok {
		return str == exact, idx
	}
	if !strings.ContainsAny(entry, "./") && strings.ContainsRune(str, '.') {
		return false, idx
	}
	return strings.HasPrefix(str, entry), idx
}

var globRegexps sync.Map

func globRegexp(glob string) (*regexp.Regexp, error) {
	if re, ok := globRegexps.Load(glob); ok {
		return re.(*regexp.Regexp), nil
	}
	var b strings.Builder
	b.WriteString("^")
	runes := []rune(glob)
	for i := 0; i < len(runes); i++ {
		switch r := runes[i]; {
		case r == '\\':
			if i++; i == len(runes) {
				return nil, fmt.Errorf("the glob %q ends in \\", glob)
			}
			b.WriteString(regexp.QuoteMeta(string(runes[i])))
		case r == '*' && i+1 < len(runes) && runes[i+1] == '*':
			b.WriteString(".*")
			i++
		case r == '*':
			b.WriteString("[^/]*")
		case r == '?':
			b.WriteString("[^/]")
		case r == '{' || r == '}':
			return nil, fmt.Errorf("the glob %q holds an alternation, which gobwas glob v0.2.3 does not always match: **/a/{**/,}*.go matches no file", glob)
		case r == '[':
			end := slices.Index(runes[i+1:], ']')
			if end < 0 {
				return nil, fmt.Errorf("the glob %q opens a class it does not close", glob)
			}
			class := runes[i+1 : i+1+end]
			b.WriteString("[")
			if len(class) > 0 && class[0] == '!' {
				b.WriteString("^")
				class = class[1:]
			}
			for _, c := range class {
				if c == '-' {
					b.WriteRune(c)
				} else {
					b.WriteString(regexp.QuoteMeta(string(c)))
				}
			}
			b.WriteString("]")
			i += end + 1
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err == nil {
		globRegexps.Store(glob, re)
	}
	return re, err
}

func escapeGlob(name string) string {
	var b strings.Builder
	for _, r := range name {
		if strings.ContainsRune(`{}[]*?\`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
