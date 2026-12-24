package w3

import (
	"regexp"
	"strconv"
	"strings"
)

var citeRE = regexp.MustCompile("`([A-Za-z0-9_./-]+\\.(?:go|md|yaml|bazel|sh))?:([0-9]+)(?:-([0-9]+))?`")
var pinShaRE = regexp.MustCompile("\\b(?:at|base|head) `([0-9a-f]{7,40})`")
var artifactRE = regexp.MustCompile(`dispatch://[A-Z]+-[0-9]+/artifact/[a-z0-9-]+(?:@v[0-9]+)?`)
var memberRE = regexp.MustCompile("`([A-Za-z0-9_./-]+(?:\\.[A-Za-z0-9]+|/))`")
var headClaimRE = regexp.MustCompile("`([0-9a-f]{7,40})`,? [Tt]his head\\b|[Tt]his head,? \\(?`([0-9a-f]{7,40})`")

// RawCitation is a file:line reference as the ledger's prose writes it. Name is the file as
// written, or the one a bare `:N` continues; Offset is where it stands in the line.
type RawCitation struct {
	Token, Name string
	Start, End  int
	Pin, Commit string
	AtHead      bool
	Offset      int
}

// clauseStart is where the top-level clause holding position start begins: after the last " — " or
// "; " outside parentheses and code spans.
func clauseStart(line string, start int) int {
	from, depth, code := 0, 0, false
	for i := range start {
		switch line[i] {
		case '`':
			code = !code
		case '(':
			if !code {
				depth++
			}
		case ')':
			if !code && depth > 0 {
				depth--
			}
		}
		if code || depth > 0 {
			continue
		}
		if strings.HasPrefix(line[i:], "; ") {
			from = i + 2
		} else if strings.HasPrefix(line[i:], " — ") {
			from = i + len(" — ")
		}
	}
	return from
}

func clauseBounds(line string, start, end int) (int, int) {
	from := 0
	for _, sep := range []string{"; ", " — ", "(", ": ", ", ", ". "} {
		if i := strings.LastIndex(line[:start], sep); i >= 0 && i+len(sep) > from {
			from = i + len(sep)
		}
	}
	to := len(line)
	for _, sep := range []string{")", "; ", " — ", ", "} {
		if i := strings.Index(line[end:], sep); i >= 0 && end+i < to {
			to = end + i
		}
	}
	return from, to
}

// ParseCitations reads each file:line reference of one ledger line with the commit its clause
// pins it to. A bare `:N` continues the file before it; its pin carries over within a clause, and
// across a "; " it takes the pin of that file's first reference in the line.
func ParseCitations(line string) []RawCitation {
	var out []RawCitation
	first := map[string]int{}
	lastEnd := 0
	for _, m := range citeRE.FindAllStringSubmatchIndex(line, -1) {
		start, end := m[0], m[1]
		name := ""
		if m[2] >= 0 {
			name = line[m[2]:m[3]]
		}
		continuation := name == ""
		if continuation {
			if len(out) == 0 {
				continue
			}
			name = out[len(out)-1].Name
		}
		c := RawCitation{Token: line[start:end], Name: name, Offset: start}
		c.Start, _ = strconv.Atoi(line[m[4]:m[5]])
		c.End = c.Start
		if m[6] >= 0 {
			c.End, _ = strconv.Atoi(line[m[6]:m[7]])
		}
		from, to := clauseBounds(line, start, end)
		narrow := line[from:to]
		prefix := strings.TrimSpace(line[from:start])
		switch {
		case strings.HasSuffix(prefix, "head"):
			c.Pin = "head"
		case strings.HasSuffix(prefix, "base"):
			c.Pin = "base"
		}
		if c.Pin == "" {
			if sha := pinShaRE.FindStringSubmatch(narrow); sha != nil {
				c.Pin, c.Commit = "named", sha[1]
				c.AtHead = strings.Contains(narrow, "this head")
			} else if strings.Contains(narrow, "this head") {
				c.Pin = "head"
			} else if strings.Contains(narrow, "at `main`") || strings.Contains(narrow, "on `main`") {
				c.Pin = "main"
			}
		}
		if c.Pin == "" && continuation {
			source := out[len(out)-1]
			if strings.Contains(line[lastEnd:start], "; ") {
				source = out[first[name]]
			}
			c.Pin, c.Commit, c.AtHead = source.Pin, source.Commit, source.AtHead
		} else if c.Pin == "" {
			wide := line[clauseStart(line, start):start]
			markers := []struct{ text, pin string }{{"on `main`", "main"}, {"at `main`", "main"}, {"this head", "head"}, {"in this pull request", ""}}
			last := -1
			for _, m := range markers {
				if i := strings.LastIndex(wide, m.text); i > last {
					last, c.Pin = i, m.pin
				}
			}
		}
		if _, ok := first[name]; !ok {
			first[name] = len(out)
		}
		out = append(out, c)
		lastEnd = end
	}
	return out
}

// ArtifactMembers reads each Dispatch artifact a line links with the files the line names in it,
// as "<link> (`a` and `b/`)" or "(<link>, `a`)".
func ArtifactMembers(line string) []Citation {
	var out []Citation
	for _, m := range artifactRE.FindAllStringIndex(line, -1) {
		rest := line[m[1]:]
		if i := strings.IndexAny(rest, ");"); i >= 0 {
			rest = rest[:i]
		}
		for _, member := range memberRE.FindAllStringSubmatch(rest, -1) {
			out = append(out, Citation{Artifact: line[m[0]:m[1]], File: member[1]})
		}
	}
	return out
}

// HeadClaims returns, per line of body, each commit the text calls "this head".
func HeadClaims(body string) map[int][]string {
	out := map[int][]string{}
	for i, line := range strings.Split(body, "\n") {
		for _, m := range headClaimRE.FindAllStringSubmatch(line, -1) {
			sha := m[1]
			if sha == "" {
				sha = m[2]
			}
			out[i+1] = append(out[i+1], sha)
		}
	}
	return out
}
