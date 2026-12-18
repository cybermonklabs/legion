package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// codeOwnersLocations are the places GitHub looks for CODEOWNERS on a branch, in the order it looks:
// it applies the first file it finds and ignores the rest.
var codeOwnersLocations = []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}

// codeOwnerReview answers the ruleset of the first pull_request rule on main that requires a code
// owner's review, and whether there is one.
func codeOwnerReview(rules *[]branchRule) (int64, bool) {
	if rules == nil {
		return 0, false
	}
	for _, rule := range *rules {
		if rule.Type == "pull_request" && rule.Parameters.RequireCodeOwnerReview {
			return rule.RulesetID, true
		}
	}
	return 0, false
}

// readCodeOwners reads CODEOWNERS at main's head from each place GitHub looks, in its order, up to
// the first answer that is not 404, and keeps paths, the files the run writes, beside it.
func (c *apiClient) readCodeOwners(ctx context.Context, repo string, paths []string) (*codeOwnersRead, error) {
	sha, err := c.mainSHA(ctx, repo)
	if err != nil {
		return nil, err
	}
	read := &codeOwnersRead{Main: sha, Paths: paths}
	for _, location := range codeOwnersLocations {
		file := c.readCodeOwnersFile(ctx, repo, location, sha)
		read.Files = append(read.Files, file)
		if file.HTTPStatus != http.StatusNotFound {
			break
		}
	}
	return read, nil
}

// readCodeOwnersFile reads the file at location on ref with GitHub's contents API. It keeps the text
// only of a file GitHub gives whole, in base64: GitHub gives a file above 1 MB without its content,
// and keeps no CODEOWNERS above 3 MB, so such a file is unreadable here.
func (c *apiClient) readCodeOwnersFile(ctx context.Context, repo, location, ref string) codeOwnersFile {
	file := codeOwnersFile{Path: location}
	b, _, err := c.request(ctx, http.MethodGet, "/repos/"+repo+"/contents/"+location+"?ref="+url.QueryEscape(ref), nil)
	var status *statusError
	switch {
	case errors.As(err, &status):
		file.HTTPStatus = status.status
		return file
	case err != nil:
		return file
	}
	file.HTTPStatus = http.StatusOK
	var answer struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if json.Unmarshal(b, &answer) != nil || answer.Type != "file" || answer.Encoding != "base64" {
		return file
	}
	// GitHub breaks the content into lines, and the decoder skips line breaks.
	text, err := base64.StdEncoding.DecodeString(answer.Content)
	if err != nil {
		return file
	}
	file.Text = new(string(text))
	return file
}

// checkCodeOwners needs every file the run writes to have no code owner when main's rules require a
// code owner's review. A code owner is a user or a team, never an App, so App 5341240's approval is
// not a code owner's, and GitHub would refuse to merge each pull request that changes an owned file.
// It judges the first CODEOWNERS GitHub finds in codeOwnersLocations; a place the run could not read,
// or a read that stops before the file GitHub applies, is UNKNOWN.
func checkCodeOwners(out *result, rules *[]branchRule, read *codeOwnersRead) {
	ruleset, required := codeOwnerReview(rules)
	switch {
	case !required:
		return
	case read == nil:
		out.unread("main's rules require a code owner's review (ruleset %d), and the record holds no read of CODEOWNERS", ruleset)
		return
	case len(read.Paths) == 0:
		out.unread("the read of CODEOWNERS names none of the run's files")
		return
	}
	for i, location := range codeOwnersLocations {
		if i >= len(read.Files) || read.Files[i].Path != location {
			out.unread("the read of CODEOWNERS stops before %s, so the file GitHub applies is unknown", location)
			return
		}
		file := read.Files[i]
		if file.HTTPStatus == http.StatusNotFound {
			continue
		}
		if file.HTTPStatus != http.StatusOK || file.Text == nil {
			out.unread("%s on main is unreadable (HTTP %d), so the file GitHub applies is unknown", location, file.HTTPStatus)
			return
		}
		lines := codeOwnersLines(*file.Text)
		named := map[int]bool{}
		for _, path := range read.Paths {
			if line := ownerLine(lines, path); line != nil && !named[line.number] {
				named[line.number] = true
				out.unread("%s line %d gives %s a code owner (pattern %q), and main's rules require a code owner's review (ruleset %d): a code owner is a user or a team, so App %d's approval is not one", location, line.number, path, line.pattern, ruleset, queueWriterAppID)
			}
		}
		return
	}
}

// codeOwnersLine is one rule of a CODEOWNERS file: its line number, its pattern, the paths the
// pattern matches, and whether the line names an owner.
type codeOwnersLine struct {
	number  int
	pattern string
	match   *regexp.Regexp
	owned   bool
}

// codeOwnersLines reads text as GitHub reads CODEOWNERS: each line a pattern, then its owners up to
// a "#" that starts an inline comment. Blank lines and lines that start with "#" hold no rule. Any
// word after the pattern counts as an owner, whether or not GitHub would know it, so that an owner
// GitHub would accept is never missed.
func codeOwnersLines(text string) []codeOwnersLine {
	var lines []codeOwnersLine
	for i, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		owned := len(fields) > 1 && !strings.HasPrefix(fields[1], "#")
		lines = append(lines, codeOwnersLine{number: i + 1, pattern: fields[0], match: codeOwnersPattern(fields[0]), owned: owned})
	}
	return lines
}

// ownerLine answers the line that owns path: the last line whose pattern matches it, if that line
// names an owner. A last match with no owner leaves path unowned, as GitHub documents.
func ownerLine(lines []codeOwnersLine, path string) *codeOwnersLine {
	for i := len(lines) - 1; i >= 0; i-- {
		if !lines[i].match.MatchString(path) {
			continue
		}
		if lines[i].owned {
			return &lines[i]
		}
		return nil
	}
	return nil
}

// codeOwnersPattern answers the paths a CODEOWNERS pattern matches, by gitignore's rules as GitHub
// keeps them ("About code owners"): negation, character ranges and escapes do not work, so "!", "["
// and "\" are plain characters. A pattern with a slash before its end is anchored at the root, and
// one without matches at any depth. "*" and "?" match within one path segment; a leading "**/", an
// inner "/**/" and a trailing "/**" span directories. A pattern that names a directory matches every
// file under it, and a trailing slash matches only a directory. A pattern that ends in "/*" matches
// only the files directly in its directory: GitHub's docs/* matches docs/getting-started.md but not
// docs/build-app/troubleshooting.md. "/" alone names the root, and so every path.
func codeOwnersPattern(pattern string) *regexp.Regexp {
	body := strings.TrimSuffix(pattern, "/")
	directory := body != pattern
	anchored := strings.Contains(body, "/")
	body = strings.TrimPrefix(body, "/")
	if body == "" {
		return regexp.MustCompile(`^`)
	}
	var re strings.Builder
	re.WriteString(`^`)
	if !anchored {
		re.WriteString(`(?:.*/)?`)
	}
	segments := strings.Split(body, "/")
	for i, segment := range segments {
		last := i == len(segments)-1
		switch {
		case segment == "**" && last:
			re.WriteString(`.*`)
			return regexp.MustCompile(re.String())
		case segment == "**":
			re.WriteString(`(?:[^/]+/)*`)
			continue
		}
		for _, r := range segment {
			switch r {
			case '*':
				re.WriteString(`[^/]*`)
			case '?':
				re.WriteString(`[^/]`)
			default:
				re.WriteString(regexp.QuoteMeta(string(r)))
			}
		}
		if !last {
			re.WriteString(`/`)
		}
	}
	switch {
	case directory:
		re.WriteString(`/`)
	case strings.HasSuffix(pattern, "/*"):
		re.WriteString(`$`)
	default:
		re.WriteString(`(?:/|$)`)
	}
	return regexp.MustCompile(re.String())
}
