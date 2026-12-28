// Package cedarpolicytest reads the policies that the guide to changing one shows, so that a test of
// a decision decides by the page's own text and holds no copy of it.
package cedarpolicytest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// guide is the page as a test of a package directly under internal/cipher finds it: go test runs a
// package's tests in the package's own directory.
var guide = filepath.Join("..", "..", "..", "..", "..", "docs", "site", "src", "content", "docs", "broker", "guides", "change-a-policy.md")

var example = regexp.MustCompile("(?s)```text title=\"([a-z-]+)\\.cedar\"\n(.*?)\n```")

func read(t testing.TB) string {
	t.Helper()
	page, err := os.ReadFile(guide)
	if err != nil {
		t.Fatal(err)
	}
	return string(page)
}

// Policies is each example policy of the guide by the name in its title. A title the pattern does
// not read fails t, since an example it passed over would be one no test covers.
func Policies(t testing.TB) map[string]string {
	t.Helper()
	page := read(t)
	policies := map[string]string{}
	for _, found := range example.FindAllStringSubmatch(page, -1) {
		policies[found[1]] = found[2]
	}
	if titled := strings.Count(page, `.cedar"`); len(policies) == 0 || len(policies) != titled {
		t.Fatalf("%s titles %d policies and %d were read, each by its own name", guide, titled, len(policies))
	}
	return policies
}

// Policy is the example policy the guide titles name.cedar.
func Policy(t testing.TB, name string) string {
	t.Helper()
	text, shown := Policies(t)[name]
	if !shown {
		t.Fatalf("%s shows no policy titled %s.cedar", guide, name)
	}
	return text
}

// Condition is the condition the guide shows inside a sentence: what the one group of pattern reads,
// in the one place pattern matches.
func Condition(t testing.TB, pattern string) string {
	t.Helper()
	found := regexp.MustCompile(pattern).FindAllStringSubmatch(read(t), -1)
	if len(found) != 1 {
		t.Fatalf("%s shows %d of %s; want one", guide, len(found), pattern)
	}
	return found[0][1]
}

// Without is text with part taken out, which text must hold once: the form of an example that the
// guide warns of.
func Without(t testing.TB, text, part string) string {
	t.Helper()
	if strings.Count(text, part) != 1 {
		t.Fatalf("the policy does not hold %q once:\n%s", part, text)
	}
	return strings.Replace(text, part, "", 1)
}
