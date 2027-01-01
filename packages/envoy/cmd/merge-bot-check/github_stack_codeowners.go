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

var codeOwnersLocations = []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}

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

func (c *apiClient) readCodeOwners(ctx context.Context, repo string, paths []string, branch string) (*codeOwnersRead, error) {
	sha, err := c.mainSHA(ctx, repo, branch)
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
	text, err := base64.StdEncoding.DecodeString(answer.Content)
	if err != nil {
		return file
	}
	file.Text = new(string(text))
	return file
}

func checkCodeOwners(out *result, rules *[]branchRule, read *codeOwnersRead, target githubStackTarget) {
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
				out.unread("%s line %d gives %s a code owner (pattern %q), and %s's rules require a code owner's review (ruleset %d): a code owner is a user or a team, so App %d's approval is not one", location, line.number, path, line.pattern, target.MainRef, ruleset, target.AppID)
			}
		}
		return
	}
}

type codeOwnersLine struct {
	number  int
	pattern string
	match   *regexp.Regexp
	owned   bool
}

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
		if segment == "**" && !last {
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
