package main

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"i8446controls/tools/internal/gitobj"
)

// candidate is one rule4 row: a comment or string of component's production code that names what
// owner's code defines, a sign that the two exchange at run time with no definition both import.
type candidate struct {
	component, owner, file string
	line                   int
	kind, text, evidence   string
}

// site is one line of a file.
type site struct {
	file string
	line int
}

func (s site) String() string { return s.file + ":" + strconv.Itoa(s.line) }

// route is one pattern a component serves, as written and split by routeSegments.
type route struct {
	owner, pattern string
	segs           []string
	at             site
}

// headIndex is what the production code of each component defines at head and another's may name.
type headIndex struct {
	packages map[string]map[string][]string // package name -> owner -> sorted dirs
	dirNames map[string]map[string]bool     // dir -> package names of its files, owned or not
	env      map[string]map[string]site     // variable -> owner -> first site that reads it
	consts   map[string]map[string]constant // string value -> owner -> first constant of that value
	routes   []route
}

// constant is one Go string constant: its name and where it is declared.
type constant struct {
	name string
	at   site
}

// match is one name a text holds, at its offset, of something owner defines.
type match struct {
	at                    int
	owner, text, evidence string
}

type tokenLit struct {
	tok  token.Token
	lit  string
	line int
}

// constSpec reads the specs of a Go file's const declarations from its tokens, comments left out.
type constSpec struct {
	in, group bool
	depth     int
	toks      []tokenLit
}

var (
	routeCalls = map[string]bool{"Handle": true, "HandleFunc": true, "Get": true, "Post": true, "Put": true, "Patch": true,
		"Delete": true, "Head": true, "Options": true, "Method": true, "Route": true, "Group": true, "Mount": true}
	methodPattern = regexp.MustCompile(`^(?:GET|HEAD|POST|PUT|PATCH|DELETE|CONNECT|OPTIONS|TRACE)\s+(/\S*)$`)
	envName       = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	envToken      = regexp.MustCompile(`[A-Z][A-Z0-9_]{2,}\*?`)
	dotted        = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)+`)
	scriptEnv     = regexp.MustCompile(`\b(?:process\.env|Bun\.env|import\.meta\.env)(?:\.([A-Za-z_$][\w$]*)|\[\s*["'` + "`" + `](\w+)["'` + "`" + `]\s*\])`)
	scriptEnvSet  = regexp.MustCompile(`\{([^{}]*)\}\s*=\s*(?:process\.env|Bun\.env|import\.meta\.env)\b`)
	leadingName   = regexp.MustCompile(`^\s*([A-Za-z_$][\w$]*)`)
	verbEnd       = regexp.MustCompile(`%[0-9\[\]+#. -]*[A-Za-z]$`)
	portEnd       = regexp.MustCompile(`:[0-9]+$`)
	majorVersion  = regexp.MustCompile(`^v[0-9]+$`)
	nameSuffix    = regexp.MustCompile(`\.(?:v[0-9]+|go)$`)
	shebang       = regexp.MustCompile(`^#!.*\b(?:sh|bash|python3?)\b`)
	quoted        = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"|'[^'\n]*'`)
	envWhole      = regexp.MustCompile(`^[A-Z][A-Z0-9_]{2,}$`)
	compoundName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]*[A-Za-z0-9]$`)
)

func newHeadIndex() *headIndex {
	return &headIndex{packages: map[string]map[string][]string{}, dirNames: map[string]map[string]bool{}, env: map[string]map[string]site{}, consts: map[string]map[string]constant{}}
}

// indexHead reads every production Go, TypeScript and JavaScript file at head into a headIndex.
func indexHead(r *gitobj.Repo, head string, hfiles []string, notes map[string]note) (*headIndex, error) {
	idx := newHeadIndex()
	for _, file := range hfiles {
		goFile := production(file) && strings.HasSuffix(file, ".go")
		if !goFile && !scriptProduction(file) {
			continue
		}
		body, err := r.File(head, file)
		if err != nil {
			return nil, err
		}
		o := owner(file, notes)
		if !goFile {
			idx.addScript(file, o, body)
		} else if err := idx.addGo(file, o, body); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
	}
	return idx, nil
}

// scriptProduction reports whether file is TypeScript or JavaScript that is no test's.
func scriptProduction(file string) bool {
	switch path.Ext(file) {
	case ".ts", ".tsx", ".js", ".mjs", ".cjs":
	default:
		return false
	}
	base := path.Base(file)
	if !production(file) || strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") {
		return false
	}
	for _, part := range strings.Split(path.Dir(file), "/") {
		if part == "test" || part == "__tests__" {
			return false
		}
	}
	return true
}

// addGo records a Go file's package name, the environment variables it reads, the routes it
// serves and its string constants.
func (idx *headIndex) addGo(file, owner string, body []byte) error {
	var last [4]tokenLit // the tokens before the current one, comments left out, newest last
	var calls []bool     // per open bracket, whether it holds the arguments of a route call
	var spec constSpec
	return scanGo(file, body, func(p token.Position, tok token.Token, lit string) error {
		if tok == token.COMMENT {
			return nil
		}
		if err := spec.next(tokenLit{tok, lit, p.Line}, func(name, value string, line int) {
			idx.addConst(value, owner, constant{name, site{file, line}})
		}); err != nil {
			return err
		}
		switch tok {
		case token.IDENT:
			if last[3].tok == token.PACKAGE {
				idx.addPackage(path.Dir(file), lit, owner)
			}
		case token.LPAREN, token.LBRACE, token.LBRACK:
			calls = append(calls, tok == token.LPAREN && last[3].tok == token.IDENT && routeCalls[last[3].lit])
		case token.RPAREN, token.RBRACE, token.RBRACK:
			if len(calls) > 0 {
				calls = calls[:len(calls)-1]
			}
		case token.STRING:
			value, err := strconv.Unquote(lit)
			if err != nil {
				return err
			}
			argument := len(calls) > 0 && calls[len(calls)-1] && (last[3].tok == token.LPAREN || last[3].tok == token.COMMA)
			idx.addRoute(owner, value, site{file, p.Line}, argument)
			if envRead(last) && envName.MatchString(value) {
				idx.addEnv(value, owner, site{file, p.Line})
			}
		}
		copy(last[:], last[1:])
		last[3] = tokenLit{tok, lit, p.Line}
		return nil
	})
}

// next takes one token and calls found with the name, value and line of each spec it ends that
// gives one name a nonempty string: Name [Type] = "value" or Name [Type] = Type("value").
func (s *constSpec) next(t tokenLit, found func(name, value string, line int)) error {
	switch {
	case t.tok == token.CONST:
		*s = constSpec{in: true, toks: s.toks[:0]}
		return nil
	case !s.in:
		return nil
	case t.tok == token.LPAREN && !s.group && len(s.toks) == 0:
		s.group = true
		return nil
	case t.tok == token.LPAREN:
		s.depth++
	case t.tok == token.RPAREN && s.depth > 0:
		s.depth--
	case t.tok == token.SEMICOLON && s.depth == 0, t.tok == token.RPAREN && s.group:
		err := s.end(found)
		s.toks = s.toks[:0]
		if t.tok == token.RPAREN || !s.group {
			s.in = false
		}
		return err
	}
	s.toks = append(s.toks, t)
	return nil
}

// end calls found for the spec s holds when it gives one name a nonempty string.
func (s *constSpec) end(found func(name, value string, line int)) error {
	t := s.toks
	eq := slices.IndexFunc(t, func(x tokenLit) bool { return x.tok == token.ASSIGN })
	if eq < 1 || t[0].tok != token.IDENT || eq > 1 && t[1].tok == token.COMMA {
		return nil
	}
	v := t[eq+1:]
	if n := len(v); n >= 4 && v[n-1].tok == token.RPAREN && v[n-3].tok == token.LPAREN && conversionType(v[:n-3]) {
		v = v[n-2 : n-1]
	}
	if len(v) != 1 || v[0].tok != token.STRING {
		return nil
	}
	value, err := strconv.Unquote(v[0].lit)
	if err != nil || value == "" {
		return err
	}
	found(t[0].lit, value, v[0].line)
	return nil
}

// conversionType reports whether t names a type: Name or pkg.Name.
func conversionType(t []tokenLit) bool {
	return len(t) == 1 && t[0].tok == token.IDENT || len(t) == 3 && t[0].tok == token.IDENT && t[1].tok == token.PERIOD && t[2].tok == token.IDENT
}

// envRead reports whether the tokens before a string literal open a call that reads the
// environment: a getenv or lookupenv in any case and with any qualifier, or env.get or env.lookup.
func envRead(last [4]tokenLit) bool {
	if last[3].tok != token.LPAREN || last[2].tok != token.IDENT {
		return false
	}
	name := strings.ToLower(last[2].lit)
	if name == "getenv" || name == "lookupenv" {
		return true
	}
	return last[1].tok == token.PERIOD && last[0].tok == token.IDENT && strings.ToLower(last[0].lit) == "env" && (name == "get" || name == "lookup")
}

// addPackage records that dir holds a file of package name, owned by owner.
func (idx *headIndex) addPackage(dir, name, owner string) {
	if idx.dirNames[dir] == nil {
		idx.dirNames[dir] = map[string]bool{}
	}
	idx.dirNames[dir][name] = true
	if owner == "" {
		return
	}
	if idx.packages[name] == nil {
		idx.packages[name] = map[string][]string{}
	}
	dirs := idx.packages[name][owner]
	if i, found := slices.BinarySearch(dirs, dir); !found {
		idx.packages[name][owner] = slices.Insert(dirs, i, dir)
	}
}

// addEnv records that owner's code reads variable name at at, keeping the first site per owner.
func (idx *headIndex) addEnv(name, owner string, at site) {
	if owner == "" {
		return
	}
	if idx.env[name] == nil {
		idx.env[name] = map[string]site{}
	}
	if _, ok := idx.env[name][owner]; !ok {
		idx.env[name][owner] = at
	}
}

// addConst records that owner's code declares c with value, keeping the first constant per owner.
func (idx *headIndex) addConst(value, owner string, c constant) {
	if owner == "" {
		return
	}
	if idx.consts[value] == nil {
		idx.consts[value] = map[string]constant{}
	}
	if _, ok := idx.consts[value][owner]; !ok {
		idx.consts[value][owner] = c
	}
}

// addRoute records value as a route owner serves when it is a Go 1.22 "METHOD /path" pattern,
// which route tables hold as well as calls, or an argument of a route call that starts with "/".
func (idx *headIndex) addRoute(owner, value string, at site, argument bool) {
	pattern := ""
	if m := methodPattern.FindStringSubmatch(value); m != nil {
		pattern = m[1]
	} else if argument && strings.HasPrefix(value, "/") {
		pattern = value
	}
	if owner != "" && pattern != "" {
		idx.routes = append(idx.routes, route{owner, value, routeSegments(pattern), at})
	}
}

// addScript records the environment variables a TypeScript or JavaScript file reads.
func (idx *headIndex) addScript(file, owner string, body []byte) {
	for _, m := range scriptEnv.FindAllSubmatchIndex(body, -1) {
		name := m[2:4]
		if name[0] < 0 {
			name = m[4:6]
		}
		idx.addScriptEnv(string(body[name[0]:name[1]]), owner, file, body, m[0])
	}
	for _, m := range scriptEnvSet.FindAllSubmatchIndex(body, -1) {
		for _, entry := range strings.Split(string(body[m[2]:m[3]]), ",") {
			if n := leadingName.FindStringSubmatch(entry); n != nil {
				idx.addScriptEnv(n[1], owner, file, body, m[0])
			}
		}
	}
}

// addScriptEnv records a variable a script reads at offset at of body.
func (idx *headIndex) addScriptEnv(name, owner, file string, body []byte, at int) {
	if envName.MatchString(name) {
		idx.addEnv(name, owner, site{file, 1 + bytes.Count(body[:at], []byte("\n"))})
	}
}

// routeSegments splits a route or a path after its leading "/", writing a {name}, {name...} or :name
// parameter, a printf verb or a template action as the wildcard "*", which chi writes so itself.
func routeSegments(p string) []string {
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, s := range segs {
		switch {
		case s == "{$}":
			segs[i] = ""
		case strings.HasPrefix(s, ":") || strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") || strings.Contains(s, "%"):
			segs[i] = "*"
		}
	}
	return segs
}

// routeMatch reports whether path segments t name route r: segment for segment, or, for a path
// ending in "/", as a prefix of r.
func routeMatch(t, r []string) bool {
	if n := len(t); n > 1 && t[n-1] == "" {
		return prefixMatch(t[:n-1], r)
	}
	return len(t) == len(r) && prefixMatch(t, r)
}

// prefixMatch reports whether segments p match the first len(p) segments of s, a "*" on either side
// matching any one nonempty segment.
func prefixMatch(p, s []string) bool {
	if len(p) > len(s) {
		return false
	}
	for i := range p {
		if p[i] != s[i] && !(p[i] == "*" && s[i] != "") && !(s[i] == "*" && p[i] != "") {
			return false
		}
	}
	return true
}

// rule4Candidates lists the rule4 candidates in the production Go files and scripts of the affected
// components.
func rule4Candidates(r *gitobj.Repo, head string, hfiles []string, notes map[string]note, affected map[string]map[string]bool, modules []module, known map[string]bool) ([]candidate, error) {
	idx, err := indexHead(r, head, hfiles, notes)
	if err != nil {
		return nil, err
	}
	var rows []candidate
	for _, file := range hfiles {
		component := owner(file, notes)
		goFile := strings.HasSuffix(file, ".go")
		if affected[component] == nil || !production(file) || !goFile && !scriptCandidate(file) {
			continue
		}
		body, err := r.File(head, file)
		if err != nil {
			return nil, err
		}
		if !goFile && !script(file, body) {
			continue
		}
		found, err := idx.fileCandidates(file, component, body, modules, known, notes)
		if err != nil {
			return nil, err
		}
		rows = append(rows, found...)
	}
	return sortCandidates(rows), nil
}

// scriptCandidate reports whether file may be a shell, jq or Python script that is no test's, by its
// name alone: a test's name holds ".test." or "_test" or starts with "test-" or "test_", or a
// directory of its path is test or tests.
func scriptCandidate(file string) bool {
	base := path.Base(file)
	switch path.Ext(base) {
	case ".sh", ".bash", ".jq", ".py", "":
	default:
		return false
	}
	if strings.Contains(base, ".test.") || strings.Contains(base, "_test") || strings.HasPrefix(base, "test-") || strings.HasPrefix(base, "test_") {
		return false
	}
	for _, part := range strings.Split(path.Dir(file), "/") {
		if part == "test" || part == "tests" {
			return false
		}
	}
	return true
}

// script reports whether file, a scriptCandidate, is a script: by its extension or, with none, by a
// shell or Python #! line.
func script(file string, body []byte) bool {
	if path.Ext(path.Base(file)) != "" {
		return true
	}
	first, _, _ := bytes.Cut(body, []byte("\n"))
	return shebang.Match(first)
}

// scriptTexts is a script's whole text, which the four kinds of a Go file's texts read, and each of
// its quoted strings, which only the constant kind reads.
func scriptTexts(body []byte) []goText {
	text := string(body)
	texts := []goText{{"script", 1, text, true}}
	for _, at := range quoted.FindAllStringIndex(text, -1) {
		texts = append(texts, goText{"string", 1 + strings.Count(text[:at[0]], "\n"), text[at[0]+1 : at[1]-1], true})
	}
	return texts
}

// fileCandidates lists the rule4 candidates in the comments and strings of one Go file of component,
// or in the text of one of its scripts.
func (idx *headIndex) fileCandidates(file, component string, body []byte, modules []module, known map[string]bool, notes map[string]note) ([]candidate, error) {
	goFile := strings.HasSuffix(file, ".go")
	var texts []goText
	imported := map[string]bool{}
	if goFile {
		_, f, goT, err := goTexts(file, body)
		if err != nil {
			return nil, err
		}
		if imported, err = idx.importNames(f, modules); err != nil {
			return nil, err
		}
		texts = goT
	} else {
		texts = scriptTexts(body)
	}
	var rows []candidate
	add := func(t goText, kind string, matches []match) {
		for _, m := range matches {
			rows = append(rows, candidate{component, m.owner, file, t.lineAt(m.at), kind, m.text, m.evidence})
		}
	}
	for _, t := range texts {
		add(t, "constant", idx.constantMatches(t, component))
		if !goFile && t.kind == "string" {
			continue
		}
		var paths []match
		for _, m := range pathMatches(file, t.text, modules, known) {
			if o := owner(m.target, notes); o != "" && o != component {
				paths = append(paths, match{m.at, o, m.text, m.target})
			}
		}
		add(t, "path", paths)
		add(t, "identifier", idx.identifierMatches(t.text, component, imported))
		add(t, "env", idx.envMatches(t.text, component))
		add(t, "route", idx.routeMatches(t.text, component))
	}
	return rows, nil
}

// constantMatches finds in t each name that a component other than component declares as a Go
// string constant: a string's whole value when it is a name (nameValue), and each upper-case token,
// which names an environment variable read through a constant as the env kind names one read by its
// literal.
func (idx *headIndex) constantMatches(t goText, component string) []match {
	var found []match
	add := func(at int, value string) {
		for o, c := range idx.consts[value] {
			if o != component {
				found = append(found, match{at, o, value, c.at.String() + " " + c.name})
			}
		}
	}
	if t.kind == "string" && nameValue(t.text) {
		add(0, t.text)
	}
	for _, at := range envToken.FindAllStringIndex(t.text, -1) {
		whole := t.kind == "string" && at[0] == 0 && at[1] == len(t.text)
		if whole || at[0] > 0 && wordChar(t.text[at[0]-1]) || t.text[at[1]-1] == '*' {
			continue
		}
		add(at[0], t.text[at[0]:at[1]])
	}
	return found
}

// nameValue reports whether a string is a name one component can define and another rely on: an
// upper-case token, or one with no space that holds a letter and one of _ . : / -, such as a header,
// subject, code or URL. A plain word such as "error" or "read", which many components' constants
// hold, names nothing of one component's.
func nameValue(s string) bool {
	return envWhole.MatchString(s) || compoundName.MatchString(s) && strings.ContainsAny(s, "_.:/-") && strings.IndexFunc(s, unicode.IsLetter) >= 0
}

// importNames is the set of local names f's imports take: an import's own name, else the name of
// the package it imports.
func (idx *headIndex) importNames(f *ast.File, modules []module) (map[string]bool, error) {
	names := map[string]bool{}
	for _, im := range f.Imports {
		p, err := strconv.Unquote(im.Path.Value)
		if err != nil {
			return nil, err
		}
		if im.Name != nil {
			names[im.Name.Name] = true
		} else if dir := importTarget(p, modules); idx.dirNames[dir] != nil {
			for name := range idx.dirNames[dir] {
				names[name] = true
			}
		} else {
			names[externalName(p)] = true
		}
	}
	return names, nil
}

// externalName is the package name an import path outside the tree most likely declares: its last
// element after a major version, without a ".vN" or ".go" suffix or a "go-" prefix.
func externalName(p string) string {
	base := path.Base(p)
	if majorVersion.MatchString(base) && path.Dir(p) != "." {
		base = path.Base(path.Dir(p))
	}
	return strings.TrimPrefix(nameSuffix.ReplaceAllString(base, ""), "go-")
}

// identifierMatches finds each pkg.Name in text whose pkg names a package that a component other
// than component owns and no import of the file takes as its name.
func (idx *headIndex) identifierMatches(text, component string, imported map[string]bool) []match {
	var found []match
	for _, at := range dotted.FindAllStringIndex(text, -1) {
		offset, chain := at[0], text[at[0]:at[1]]
		for {
			pkg, rest, ok := strings.Cut(chain, ".")
			if !ok {
				break
			}
			name, _, _ := strings.Cut(rest, ".")
			if !imported[pkg] && name[0] >= 'A' && name[0] <= 'Z' {
				found = append(found, idx.packageMatches(offset, pkg, chain[:len(pkg)+1+len(name)], component)...)
			}
			offset += len(pkg) + 1
			chain = rest
		}
	}
	return found
}

// packageMatches is one match per owner other than component of a package named pkg, with that
// owner's dirs as evidence, which also names the dirs of that name component owns.
func (idx *headIndex) packageMatches(at int, pkg, text, component string) []match {
	var found []match
	owners := idx.packages[pkg]
	for o, dirs := range owners {
		if o == component {
			continue
		}
		evidence := strings.Join(dirs, ",")
		if own := owners[component]; own != nil {
			evidence += " (" + component + " owns " + strings.Join(own, ",") + " too)"
		}
		found = append(found, match{at, o, text, evidence})
	}
	return found
}

// envMatches finds each upper-case token of text that names a variable a component other than
// component reads; a token ending in "*" names each variable it, without the "*", is a prefix of.
func (idx *headIndex) envMatches(text, component string) []match {
	var found []match
	for _, at := range envToken.FindAllStringIndex(text, -1) {
		if at[0] > 0 && wordChar(text[at[0]-1]) {
			continue
		}
		token := text[at[0]:at[1]]
		prefix, wild := strings.CutSuffix(token, "*")
		if !wild {
			found = idx.appendEnv(found, at[0], token, token, component)
			continue
		}
		for name := range idx.env {
			if strings.HasPrefix(name, prefix) {
				found = idx.appendEnv(found, at[0], token, name, component)
			}
		}
	}
	return found
}

// appendEnv appends to found one match of token at offset at per owner other than component whose
// code reads variable name, naming the variable in the evidence when token is a prefix of it.
func (idx *headIndex) appendEnv(found []match, at int, token, name, component string) []match {
	for o, read := range idx.env[name] {
		if o == component {
			continue
		}
		evidence := read.String()
		if token != name {
			evidence += " " + name
		}
		found = append(found, match{at, o, token, evidence})
	}
	return found
}

// routeMatches finds each URL path in text that names a route a component other than component
// serves, one match per owner, with the first route of that owner it names as evidence.
func (idx *headIndex) routeMatches(text, component string) []match {
	var found []match
	for _, p := range urlPaths(text) {
		segs := routeSegments(p.text)
		if !slices.ContainsFunc(segs, func(s string) bool { return s != "" && s != "*" }) {
			continue // a path of wildcards alone, such as "/%s", names no route in particular
		}
		var seen map[string]bool
		for _, rt := range idx.routes {
			if rt.owner == component || seen[rt.owner] || !routeMatch(segs, rt.segs) {
				continue
			}
			if seen == nil {
				seen = map[string]bool{}
			}
			seen[rt.owner] = true
			found = append(found, match{p.at, rt.owner, p.text, rt.at.String() + " " + rt.pattern})
		}
	}
	return found
}

// urlPaths finds each token of text that starts with "/" where a URL path can start and runs over
// the characters a route holds, as matches with no owner.
func urlPaths(text string) []match {
	var found []match
	for i := 0; i < len(text); i++ {
		if text[i] != '/' || !pathStart(text, i) {
			continue
		}
		end := i + 1
		for end < len(text) && routeChar(text[end]) {
			end++
		}
		found = append(found, match{at: i, text: strings.TrimRight(text[i:end], ".,:")})
		i = end - 1
	}
	return found
}

// pathStart reports whether the "/" at text[i] can start a URL path: after a character no host
// holds, other than "/", or after a URL's authority, a host's port, a printf verb or a template
// action, all of which stand for the start of a URL.
func pathStart(text string, i int) bool {
	if i > 0 && text[i-1] == '/' {
		return false
	}
	k := i
	for k > 0 && authorityChar(text[k-1]) {
		k--
	}
	run := text[k:i]
	return run == "" || strings.HasSuffix(text[:k], "://") || verbEnd.MatchString(run) || portEnd.MatchString(run)
}

func wordChar(c byte) bool {
	return c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

func routeChar(c byte) bool {
	return wordChar(c) || strings.IndexByte("/-.{}:%", c) >= 0
}

func authorityChar(c byte) bool {
	return wordChar(c) || strings.IndexByte(".-:@%[]", c) >= 0
}

// rule4Status is how component's note covers an exchange with owner.
func rule4Status(notes map[string]note, component, owner string) string {
	switch {
	case has(notes[component].depends, owner):
		return "listed"
	case ancestor(notes, component, owner):
		return "parent"
	case ancestor(notes, owner, component):
		return "descendant"
	}
	return "missing"
}

// sortCandidates orders rows by their printed columns and drops repeats.
func sortCandidates(rows []candidate) []candidate {
	slices.SortFunc(rows, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(a.component, b.component), cmp.Compare(a.owner, b.owner), cmp.Compare(a.file, b.file),
			cmp.Compare(a.line, b.line), cmp.Compare(a.kind, b.kind), cmp.Compare(a.text, b.text), cmp.Compare(a.evidence, b.evidence))
	})
	return slices.Compact(rows)
}

// printRule4 writes the rule4 rows and a summary line that counts them by kind and status.
func printRule4(rows []candidate, notes map[string]note) {
	counts := map[string]int{}
	for _, c := range rows {
		status := rule4Status(notes, c.component, c.owner)
		counts[c.kind+" "+status]++
		fmt.Printf("rule4\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n", c.component, c.owner, c.file, c.line, c.kind, c.text, status, c.evidence)
	}
	kinds := make([]string, 0, 5)
	for _, kind := range []string{"identifier", "path", "env", "route", "constant"} {
		each := make([]string, 0, 4)
		for _, status := range []string{"listed", "parent", "descendant", "missing"} {
			each = append(each, fmt.Sprintf("%s=%d", status, counts[kind+" "+status]))
		}
		kinds = append(kinds, kind+" "+strings.Join(each, " "))
	}
	fmt.Printf("# rule4 %d candidates; %s\n", len(rows), strings.Join(kinds, "; "))
}
