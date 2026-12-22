package leakguard

import (
	"encoding/base64"
	"slices"
	"strings"
)

const (
	gqlName   = 'n'
	gqlString = 's'
	gqlNumber = '0'
	gqlSpread = '.'
	gqlBad    = '?'
)

// gqlCursor keeps a position in the document without copying or tokenizing a whole query.
// String decoding is the same as in the rule scan. Uncertain syntax cannot clear a mutation.
type gqlCursor struct {
	rest, text string
	kind       byte
}

func (c *gqlCursor) next() {
	c.text = ""
	for len(c.rest) != 0 {
		s := c.rest
		b := s[0]
		switch {
		case b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == ',':
			c.rest = s[1:]
			continue
		case strings.HasPrefix(s, "\ufeff"):
			c.rest = s[len("\ufeff"):]
			continue
		case b == '#':
			at := strings.IndexAny(s, "\r\n")
			if at < 0 {
				c.rest = ""
			} else {
				c.rest = s[at:]
			}
			continue
		case strings.HasPrefix(s, `"""`):
			value, end, ok := graphQLBlockString(s[3:])
			// GitHub can close a block string early at a fourth quote after an escaped triple.
			if !ok || strings.Contains(s[3:3+end], `\""""`) {
				break
			}
			c.kind, c.text, c.rest = gqlString, value, s[3+end:]
			return
		case b == '"':
			if value, end, ok := graphQLString(s[1:]); ok {
				c.kind, c.text, c.rest = gqlString, value, s[1+end:]
				return
			}
		case privateGraphQLNameStart(b):
			i := 1
			for i < len(s) && (privateGraphQLNameStart(s[i]) || gqlDigit(s[i])) {
				i++
			}
			c.kind, c.text, c.rest = gqlName, s[:i], s[i:]
			return
		case b == '-' || gqlDigit(b):
			i := 1
			for i < len(s) && (gqlDigit(s[i]) || strings.ContainsRune(".eE+-", rune(s[i]))) {
				i++
			}
			c.kind, c.rest = gqlNumber, s[i:]
			return
		case strings.HasPrefix(s, "..."):
			c.kind, c.rest = gqlSpread, s[3:]
			return
		case strings.ContainsRune("!$():=@[]{|}&", rune(b)):
			c.kind, c.rest = b, s[1:]
			return
		}
		c.kind, c.rest = gqlBad, ""
		return
	}
	c.kind = 0
}

func gqlDigit(b byte) bool { return b >= '0' && b <= '9' }

func privateGraphQLNameStart(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func privateGraphQLName(s string) bool {
	if s == "" || !privateGraphQLNameStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !privateGraphQLNameStart(s[i]) && !gqlDigit(s[i]) {
			return false
		}
	}
	return true
}

func (c *gqlCursor) take(kind byte) bool {
	if c.kind != kind {
		return false
	}
	c.next()
	return true
}

func (c *gqlCursor) name() string {
	if c.kind != gqlName {
		return ""
	}
	name := c.text
	c.next()
	return name
}

func (c *gqlCursor) group(depth int) bool {
	if depth > privateGraphQLDepth {
		return false
	}
	var close byte
	switch c.kind {
	case '(':
		close = ')'
	case '[':
		close = ']'
	case '{':
		close = '}'
	default:
		return false
	}
	c.next()
	for !c.take(close) {
		switch c.kind {
		case '(', '[', '{':
			if !c.group(depth + 1) {
				return false
			}
		case 0, gqlBad, ')', ']', '}':
			return false
		default:
			c.next()
		}
	}
	return true
}

func (c *gqlCursor) directives() bool {
	for c.take('@') {
		if c.name() == "" || c.kind == '(' && !c.group(0) {
			return false
		}
	}
	return true
}

type ghPrivateOperation struct {
	kind            string
	defs, selection gqlCursor
	fragments       map[string]gqlCursor
}

// selectedPrivateOperation identifies the operation GitHub will execute. A read may carry a
// mutation elsewhere in the document, but only an unambiguous operation name can select a read
// from a multi-operation document.
func selectedPrivateOperation(source, operation string) (ghPrivateOperation, bool) {
	var selected ghPrivateOperation
	c := gqlCursor{rest: source}
	c.next()
	for c.kind != 0 {
		kind, name := "query", ""
		var defs gqlCursor
		if c.kind != '{' {
			kind = c.name()
			switch kind {
			case "query", "mutation", "subscription":
				name = c.name()
				if c.kind == '(' {
					defs = c
					if !c.group(0) {
						return ghPrivateOperation{}, false
					}
				}
			case "fragment":
				name = c.name()
				if name == "" || c.name() != "on" || c.name() == "" {
					return ghPrivateOperation{}, false
				}
			default:
				return ghPrivateOperation{}, false
			}
			if !c.directives() {
				return ghPrivateOperation{}, false
			}
		}
		if c.kind != '{' {
			return ghPrivateOperation{}, false
		}
		set := c
		if !c.group(0) {
			return ghPrivateOperation{}, false
		}
		if kind == "fragment" {
			if selected.fragments == nil {
				selected.fragments = make(map[string]gqlCursor)
			}
			if _, exists := selected.fragments[name]; exists {
				return ghPrivateOperation{}, false
			}
			selected.fragments[name] = set
			continue
		}
		if operation == "" || name == operation {
			if selected.kind != "" {
				return ghPrivateOperation{}, false
			}
			selected.kind, selected.defs, selected.selection = kind, defs, set
		}
	}
	return selected, selected.kind != ""
}

// privateGraphQLTargets lists mutations for which this guard knows the input's repository-bearing
// field. A node ID in an unrelated argument is never evidence for the mutation's destination.
var privateGraphQLTargets = map[string]string{
	"addComment":                      "subjectId",
	"addDiscussionComment":            "discussionId",
	"addPullRequestReview":            "pullRequestId",
	"addPullRequestReviewThread":      "pullRequestId",
	"addPullRequestReviewThreadReply": "pullRequestReviewThreadId",
	"createDiscussion":                "repositoryId",
	"createIssue":                     "repositoryId",
	"createPullRequest":               "repositoryId",
	"resolveReviewThread":             "threadId",
	"unresolveReviewThread":           "threadId",
	"updateDiscussion":                "discussionId",
	"updateDiscussionComment":         "commentId",
	"updateIssue":                     "id",
	"updateIssueComment":              "id",
	"updatePullRequest":               "pullRequestId",
	"updatePullRequestReview":         "pullRequestReviewId",
	"updatePullRequestReviewComment":  "pullRequestReviewCommentId",
}

type ghPrivateDestinations struct {
	ids   []string
	repos []string
}

func (op ghPrivateOperation) destinations(variables map[string]any) (ghPrivateDestinations, bool) {
	var targets ghPrivateDestinations
	repos := make(map[string]struct{})
	ids := make(map[string]struct{})
	ok := op.visitFields(variables, func(field string, args map[string]any) bool {
		if field == "__typename" {
			return true
		}
		input, _ := args["input"].(map[string]any)
		if field == ghCreateCommitOnBranch {
			branch, _ := input["branch"].(map[string]any)
			id, _ := branch["id"].(string)
			repo, _ := branch["repositoryNameWithOwner"].(string)
			name, _ := branch["branchName"].(string)
			byID := privateGraphQLLooksLikeID(id) && branch["repositoryNameWithOwner"] == nil && branch["branchName"] == nil
			byName := branch["id"] == nil && name != "" && repo != ""
			if !byID && !byName {
				return false
			}
		} else {
			target, known := privateGraphQLTargets[field]
			id, _ := input[target].(string)
			if !known || !privateGraphQLLooksLikeID(id) {
				return false
			}
		}
		return collectPrivateGraphQLDestinations(ids, repos, args)
	})
	if !ok || len(ids)+len(repos) == 0 {
		return ghPrivateDestinations{}, false
	}
	targets.ids = make([]string, 0, len(ids))
	for id := range ids {
		targets.ids = append(targets.ids, id)
	}
	targets.repos = make([]string, 0, len(repos))
	for repo := range repos {
		targets.repos = append(targets.repos, repo)
	}
	slices.Sort(targets.ids)
	slices.Sort(targets.repos)
	return targets, true
}

func (op ghPrivateOperation) visitFields(variables map[string]any, visit func(string, map[string]any) bool) bool {
	c := op.defs
	if c.take('(') {
		for !c.take(')') {
			if !c.take('$') {
				return false
			}
			name := c.name()
			if name == "" || !c.take(':') {
				return false
			}
			if c.kind == '[' {
				if !c.group(0) {
					return false
				}
			} else if c.name() == "" {
				return false
			}
			c.take('!')
			if c.take('=') {
				value, ok := c.value(nil, 0)
				if !ok {
					return false
				}
				if _, supplied := variables[name]; !supplied {
					if variables == nil {
						variables = make(map[string]any)
					}
					variables[name] = value
				}
			}
			if !c.directives() {
				return false
			}
		}
	}
	walk := ghPrivateGraphQLWalk{variables: variables, fragments: op.fragments, visit: visit}
	return walk.selection(op.selection, 0)
}

type ghPrivateGraphQLWalk struct {
	variables map[string]any
	fragments map[string]gqlCursor
	seen      map[string]bool // false when a fragment is still being walked
	visit     func(string, map[string]any) bool
}

func (p *ghPrivateGraphQLWalk) selection(c gqlCursor, depth int) bool {
	if depth > privateGraphQLDepth || !c.take('{') {
		return false
	}
	for !c.take('}') {
		if c.take(gqlSpread) {
			name := c.name()
			if name == "on" && c.name() == "" || !c.directives() {
				return false
			}
			if name == "on" || name == "" {
				if !p.selection(c, depth+1) || !c.group(0) {
					return false
				}
			} else if done, visiting := p.seen[name]; visiting {
				if !done {
					return false
				}
			} else {
				if p.seen == nil {
					p.seen = make(map[string]bool)
				}
				p.seen[name] = false
				if !p.selection(p.fragments[name], depth+1) {
					return false
				}
				p.seen[name] = true
			}
			continue
		}
		field := c.name()
		if field == "" {
			return false
		}
		if c.take(':') {
			field = c.name()
		}
		var args map[string]any
		if c.kind == '(' {
			var ok bool
			args, ok = c.object('(', ')', p.variables, 0)
			if !ok {
				return false
			}
		}
		if field == "" || !c.directives() || (c.kind == '{' && !c.group(0)) || !p.visit(field, args) {
			return false
		}
	}
	return true
}

func (c *gqlCursor) object(open, close byte, vars map[string]any, depth int) (map[string]any, bool) {
	if !c.take(open) || depth > privateGraphQLDepth {
		return nil, false
	}
	fields := make(map[string]any)
	for !c.take(close) {
		name := c.name()
		if name == "" || !c.take(':') {
			return nil, false
		}
		if _, duplicate := fields[name]; duplicate {
			return nil, false
		}
		v, ok := c.value(vars, depth+1)
		if !ok {
			return nil, false
		}
		fields[name] = v
	}
	return fields, true
}

type ghMissingGraphQLVariable struct{}

func (c *gqlCursor) value(vars map[string]any, depth int) (any, bool) {
	if depth > privateGraphQLDepth {
		return nil, false
	}
	switch c.kind {
	case gqlString:
		text := c.text
		c.next()
		return text, true
	case '$':
		c.next()
		name := c.name()
		if value, known := vars[name]; known {
			return value, true
		}
		return ghMissingGraphQLVariable{}, name != ""
	case '{':
		return c.object('{', '}', vars, depth)
	case '[':
		c.next()
		var values []any
		for !c.take(']') {
			v, ok := c.value(vars, depth+1)
			if !ok {
				return nil, false
			}
			values = append(values, v)
		}
		return values, true
	case gqlName, gqlNumber:
		c.next()
		return nil, true
	default:
		return nil, false
	}
}

func collectPrivateGraphQLDestinations(ids, repos map[string]struct{}, value any) bool {
	switch value := value.(type) {
	case ghMissingGraphQLVariable:
		return false
	case ghPrivateUnexpandedText:
		return !couldExpandToPrivateGraphQLID(string(value))
	case string:
		if privateGraphQLLooksLikeID(value) {
			ids[value] = struct{}{}
		}
	case map[string]any:
		if raw := value["repositoryNameWithOwner"]; raw != nil {
			name, _ := raw.(string)
			if !privateGraphQLRepoOutsideLegion(name) {
				return false
			}
			repos[name] = struct{}{}
		}
		if owner, name := value["owner"], value["name"]; owner != nil && name != nil {
			owner, _ := owner.(string)
			name, _ := name.(string)
			repo := owner + "/" + name
			if !privateGraphQLRepoOutsideLegion(repo) {
				return false
			}
			repos[repo] = struct{}{}
		}
		for key, child := range value {
			// Encoded file text must not escape as a node lookup variable.
			if key == "contents" {
				if text, ok := child.(string); ok && privateGraphQLLooksLikeID(text) {
					return false
				}
			}
			if !collectPrivateGraphQLDestinations(ids, repos, child) {
				return false
			}
		}
	case []any:
		for _, child := range value {
			if !collectPrivateGraphQLDestinations(ids, repos, child) {
				return false
			}
		}
	}
	return true
}

// The placeholders can change part of a value, but cannot remove literal
// characters. An expanded ID still has to use a GraphQL node ID alphabet.
func couldExpandToPrivateGraphQLID(text string) bool {
	for {
		match := ghAPIPlaceholder.FindStringIndex(text)
		literal := text
		if match != nil {
			literal = text[:match[0]]
		}
		for i := range len(literal) {
			b := literal[i]
			if !privateGraphQLNameStart(b) && !gqlDigit(b) && !strings.ContainsRune("+-/=", rune(b)) {
				return false
			}
		}
		if match == nil {
			return true
		}
		text = text[match[1]:]
	}
}

// GitHub's modern IDs have an uppercase type prefix and an opaque base64url suffix. Its legacy
// IDs are standard base64 for a decimal prefix, a colon, and a type name followed by an ID.
func privateGraphQLLooksLikeID(value string) bool {
	if len(value) < 4 || len(value) > 256 || strings.ContainsAny(value, "\r\n") {
		return false
	}
	if prefix, suffix, ok := strings.Cut(value, "_"); ok && len(prefix) != 0 && len(prefix) <= 12 && len(suffix) != 0 {
		for i := range len(prefix) {
			if !(prefix[i] >= 'A' && prefix[i] <= 'Z') && !gqlDigit(prefix[i]) {
				return false
			}
		}
		for i := range len(suffix) {
			if !privateGraphQLNameStart(suffix[i]) && !gqlDigit(suffix[i]) && suffix[i] != '-' {
				return false
			}
		}
		return true
	}
	var decoded [192]byte
	n, err := base64.StdEncoding.Decode(decoded[:], []byte(value))
	if err != nil || n < 4 {
		return false
	}
	i := 0
	for i < n && gqlDigit(decoded[i]) {
		i++
	}
	if i == 0 || i+1 >= n || decoded[i] != ':' || !privateGraphQLNameStart(decoded[i+1]) {
		return false
	}
	for _, b := range decoded[i+2 : n] {
		if !privateGraphQLNameStart(b) && !gqlDigit(b) && b != ':' && b != '-' {
			return false
		}
	}
	return true
}
