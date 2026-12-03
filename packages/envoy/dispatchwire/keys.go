// Package dispatchwire holds the rules of the values Dispatch hands its readers that every Go
// reader of them takes from here rather than writing again: the issue key and the project key. It
// imports the standard library alone (deps_test.go), so any package of the module can read it.
//
// A key is read in more than one way, and each way is a meaning of its own: a whole value that is
// a key (IsIssueKey, IsProjectKey), the key that starts a text (IssueKeyPrefix, SplitIssueKey), a
// key as a word of plain text (IssueKeyWordPattern), and a key as a person writes it in the search
// bar (WrittenIssueKey, CompactIssueKeys). Three of them are built from the fragments below -
// ProjectKeyPattern, IssueKeyPattern and IssueKeyWordPattern - while the scanners, which read a
// value byte by byte, and the search bar's two patterns restate those fragments in a reading of
// their own. What holds the restatements to the rule is testdata/cases/keys.json, one row for each
// input and one column for each meaning, each reader's test reading its own column: every reading
// of one input is answered in one place, so no reading admits a key another refuses. A number of 0
// or with a leading zero is no key in any of them but the search bar's, which reads the zeros away.
package dispatchwire

import (
	"regexp"
	"strconv"
	"strings"
)

// The fragments of the rule, unanchored, in the syntax that Go's regular expressions and Postgres's
// read alike, so a reader in either builds its pattern from them.
const (
	// ProjectKeyFragment is a project key: an uppercase ASCII letter, then 1 to 9 uppercase ASCII
	// letters or digits (CORE, INFRA, ACME2).
	ProjectKeyFragment = `[A-Z][A-Z0-9]{1,9}`
	// IssueNumberFragment is the number of an issue: a decimal from 1 up, with no sign and no
	// leading zero, as Dispatch mints it (a project's next_number starts at 1).
	IssueNumberFragment = `[1-9][0-9]*`
	// IssueKeyFragment is an issue key: its project's key, a hyphen and its number (INFRA-431).
	IssueKeyFragment = ProjectKeyFragment + `-` + IssueNumberFragment
)

// The anchored patterns, which a whole value matches or does not.
const (
	// ProjectKeyPattern is a whole project key (IsProjectKey).
	ProjectKeyPattern = `^` + ProjectKeyFragment + `$`
	// IssueKeyPattern is a whole issue key (IsIssueKey).
	IssueKeyPattern = `^` + IssueKeyFragment + `$`
)

// IssueKeyWordPattern is an issue key as a word of plain text, in Go's syntax: no ASCII letter,
// digit or `_` stands beside it (\b), so `legion/INFRA-1` and `INFRA-1.5` hold INFRA-1, and
// `IN_FRA-1`, `_INFRA-1_` and `INFRA-1x` hold no key. Postgres writes the same bounds `\m` and `\M`
// (its `\b` is a backspace), and `(?<![A-Za-z0-9_])` and `(?![A-Za-z0-9_])` read them too.
const IssueKeyWordPattern = `\b` + IssueKeyFragment + `\b`

// The rules in words, for a refusal to name.
const (
	// ProjectKeyRule says ProjectKeyPattern in words.
	ProjectKeyRule = "an uppercase letter, then 1 to 9 uppercase letters or digits, such as CORE"
	// IssueKeyRule says IssueKeyPattern in words.
	IssueKeyRule = "a project key, a hyphen and a number from 1 up with no leading zero, such as CORE-1"
)

// projectKeyMin and projectKeyMax bound the length of a project key: its first letter and the
// {1,9} of ProjectKeyFragment after it.
const (
	projectKeyMin = 2
	projectKeyMax = 10
)

// writtenDigitsMax is the most digits the search bar reads as an issue's number, the {1,9} of
// writtenIssueKey.
const writtenDigitsMax = 9

var (
	// writtenIssueKey is an issue key as a person writes it in the search bar: the project's key in
	// any case, a hyphen or white space between, or more than one, and one to nine digits (INFRA-1042,
	// infra-1042, INFRA 1042).
	writtenIssueKey = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9]{1,9})[-\s]+([0-9]{1,9})$`)
	// compactIssueKey is an issue key written with nothing between its project and its number
	// (INFRA1042): 3 to 19 ASCII letters and digits, the first a letter.
	compactIssueKey = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{2,18}$`)
)

// IsProjectKey reports whether s is a whole project key (ProjectKeyPattern).
func IsProjectKey(s string) bool {
	n := projectRun(s)
	return n == len(s) && n >= projectKeyMin && n <= projectKeyMax
}

// IsIssueKey reports whether s is a whole issue key (IssueKeyPattern).
func IsIssueKey(s string) bool {
	n := IssueKeyPrefix(s)
	return n > 0 && n == len(s)
}

// IssueKeyPrefix is the length of the issue key that s starts with, its number read to the last
// digit that follows, and 0 where s starts with none: the match of IssueKeyFragment anchored at the
// start of s. What follows the key is the caller's to judge, so `INFRA-1x` starts with INFRA-1 and
// `INFRA-007` with no key. It reads s byte by byte and allocates nothing, for a scanner that asks it
// at each place a key could start.
func IssueKeyPrefix(s string) int {
	n := projectRun(s)
	if n < projectKeyMin || n > projectKeyMax || n+1 >= len(s) || s[n] != '-' || s[n+1] < '1' || s[n+1] > '9' {
		return 0
	}
	end := n + 2
	for end < len(s) && isDigit(s[end]) {
		end++
	}
	return end
}

// SplitIssueKey is the project and the number of the issue key key, and ok false where key is no
// issue key (IsIssueKey) or its number is past what an int holds.
func SplitIssueKey(key string) (project string, number int, ok bool) {
	if !IsIssueKey(key) {
		return "", 0, false
	}
	n := projectRun(key)
	number, err := strconv.Atoi(key[n+1:])
	if err != nil {
		return "", 0, false
	}
	return key[:n], number, true
}

// WrittenIssueKey is the issue key q names as a person writes one in the search bar (The Spec's
// statement search-issue-key-written-forms), white space around it aside: the project's key in any
// case, then hyphens or white space, then one to nine digits, read as the key upper-cased with its
// leading zeros read away, so `infra 007` names INFRA-7. A number of 0 names no issue, and ok is
// then false, as it is for a q of any other form. The key passes IsIssueKey.
func WrittenIssueKey(q string) (key string, ok bool) {
	match := writtenIssueKey.FindStringSubmatch(strings.TrimSpace(q))
	if match == nil {
		return "", false
	}
	return writtenKey(match[1], match[2])
}

// CompactIssueKeys is each issue key q can name written with nothing between its project and its
// number (INFRA1042), white space around it aside: q split before each of its last one to nine
// digits, where a project of 2 to 10 characters stands before them, from the shortest number to the
// longest (INFRA104-2, INFRA10-42, INFRA1-42, INFRA-1042), each read as WrittenIssueKey reads a
// key. A number of 0 names no issue, so `CORE0` names none. Each key passes IsIssueKey.
func CompactIssueKeys(q string) []string {
	text := strings.TrimSpace(q)
	if !compactIssueKey.MatchString(text) {
		return nil
	}
	var keys []string
	for split := len(text) - 1; split >= projectKeyMin && len(text)-split <= writtenDigitsMax; split-- {
		if !isDigit(text[split]) {
			break
		}
		if split > projectKeyMax {
			continue
		}
		if key, ok := writtenKey(text[:split], text[split:]); ok {
			keys = append(keys, key)
		}
	}
	return keys
}

// writtenKey is the issue key of project and digits as the search bar reads them: the project
// upper-cased, a hyphen and the number without its leading zeros, and ok false for a number of 0.
// project is 2 to 10 ASCII letters and digits, the first a letter, and digits one to nine digits,
// as both of the bar's forms take them.
func writtenKey(project, digits string) (string, bool) {
	number, err := strconv.Atoi(digits)
	if err != nil || number == 0 {
		return "", false
	}
	return strings.ToUpper(project) + "-" + strconv.Itoa(number), true
}

// projectRun is the length of the run of an uppercase ASCII letter and then uppercase ASCII letters
// and digits that s starts with, read no further than one byte past the longest project key, and 0
// where s starts with no uppercase letter.
func projectRun(s string) int {
	if s == "" || !isUpper(s[0]) {
		return 0
	}
	n := 1
	for n < len(s) && n <= projectKeyMax && (isUpper(s[n]) || isDigit(s[n])) {
		n++
	}
	return n
}

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
