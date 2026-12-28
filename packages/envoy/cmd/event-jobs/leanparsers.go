package main

import (
	"bytes"
	_ "embed"
	"slices"
	"strings"
	"sync"
)

type leanParserName int

const (
	leanParserWord leanParserName = iota + 1
	leanParserGrammar
	leanParserAnywhere
)

//go:embed leanparsers.txt
var leanParserList string

var leanParserNames = sync.OnceValue(func() map[string]leanParserName {
	marks := map[string]leanParserName{"": leanParserWord, "grammar": leanParserGrammar, "anywhere": leanParserAnywhere}
	names := map[string]leanParserName{}
	for line := range strings.Lines(leanParserList) {
		if !strings.HasPrefix(line, "#") {
			name, mark, _ := strings.Cut(strings.TrimSpace(line), " ")
			names[name] = marks[mark]
		}
	}
	return names
})

var (
	leanParserFields     = map[string]bool{"mk": true, "fn": true, "info": true, "rec": true, "recOn": true, "casesOn": true}
	leanOtherGrammars    = map[string]bool{"Html": true, "Doc": true, "Toml": true}
	leanParserRegistries = [][]byte{
		[]byte("addParser"), []byte("addToken"), []byte("registerParser"), []byte("registerAlias"), []byte("ParserAttribute"),
		[]byte("parserExtension"), []byte("ParserExtension"), []byte("parserAliases"),
	}
)

type leanParserRecord struct {
	with        bool
	groups      int
	fieldColumn int
}

type leanParserScope struct {
	knowsLean   bool
	opened      []string
	opening     string
	quoted      int
	records     []leanParserRecord
	inAttribute bool
}

func (s *leanParserScope) refers(token, last leanToken, rest []byte, inGrammar bool) bool {
	name := bytes.TrimLeft(token.text, "`")
	inRecord := len(s.records) > 0 && s.records[len(s.records)-1].with
	if width, _ := leanNameWidth(name); token.kind != leanName && (token.kind != leanOther || width == 0 || width != len(name)) {
		s.opening = ""
		s.bracket(token, last)
		if string(token.text) == "private" {
			return last.kind == leanName && (string(last.text) == "open" || string(last.text) == "export")
		}
		return inRecord && token.kind == leanDefine && '0' <= last.text[0] && last.text[0] <= '9'
	}
	if string(last.text) == "end" && last.kind == leanName && !token.beginsLine {
		return false
	}
	if token.kind == leanName {
		switch word := string(name); word {
		case "open", "namespace", "export":
			s.opening = word
			return false
		case "in":
			s.opening = ""
			return false
		case "with":
			if len(s.records) > 0 {
				s.records[len(s.records)-1].with = true
			}
			return false
		case "type_of":
			return len(s.opened) > 0
		}
	}
	name = leanPlainName(name)
	if leanNamesAParser(name) || s.assignsParserField(token, last, name, rest) {
		return true
	}
	ticked, isKind := token.text[0] == '`', s.quoted > 0 && string(last.text) == ":"
	path, rooted, found := s.underParser(string(name), ticked)
	switch {
	case s.quoted > 0 && s.opening != "" && (found || path == "Lean"):
		return true
	case found:
		return s.resolves(path, rooted, ticked || isKind || token.inAttribute || s.inAttribute, inGrammar)
	case ticked || isKind || token.kind != leanName:
		return false
	}
	for _, namespace := range s.opened {
		if leanMakesParser(namespace+path, inGrammar) {
			return true
		}
	}
	if s.opening != "" && slices.Contains(s.opened, "") {
		s.open(path)
	}
	return false
}

func (s *leanParserScope) assignsParserField(token, last leanToken, name, rest []byte) bool {
	if token.kind != leanName || len(s.records) == 0 {
		return false
	}
	record := &s.records[len(s.records)-1]
	if !record.with || record.groups != 0 {
		return false
	}
	switch string(last.text) {
	case "with":
		record.fieldColumn = token.column
	case ",":
	default:
		if !token.beginsLine || token.column != record.fieldColumn {
			return false
		}
	}
	if !bytes.Equal(leanLastPart(name), []byte("fn")) {
		return false
	}
	lexer := leanLexer{rest: rest}
	next, _, _ := lexer.word()
	return next == ":=" || string(name) == "fn" && (next == "," || next == "}" || next == ":")
}

func (s *leanParserScope) bracket(token, last leanToken) {
	word := string(token.text)
	if len(s.records) > 0 {
		record := &s.records[len(s.records)-1]
		switch word {
		case "(", "[", "@[", "⟨", "⦃", "⟦":
			record.groups++
		case ")", "]", "⟩", "⦄", "⟧":
			record.groups = max(record.groups-1, 0)
		}
	}
	switch word {
	case "{":
		s.records = append(s.records, leanParserRecord{fieldColumn: -1})
	case "}":
		s.records = s.records[:max(0, len(s.records)-1)]
	case "(":
		if s.quoted > 0 || len(last.text) > 0 && len(bytes.TrimLeft(last.text, "`")) == 0 {
			s.quoted++
		}
	case ")":
		s.quoted = max(0, s.quoted-1)
	case "[":
		s.inAttribute = s.inAttribute || string(last.text) == "attribute"
	case "]":
		s.inAttribute = false
	}
}

func (s *leanParserScope) underParser(name string, ticked bool) (path string, rooted, found bool) {
	name = strings.TrimPrefix(name, "_root_.")
	first, rest, _ := strings.Cut(name, ".")
	if first == "Lean" {
		s.knowsLean = s.knowsLean || !ticked
		second, inner, _ := strings.Cut(rest, ".")
		if second == "Parser" {
			return inner, true, true
		}
	}
	if first == "Parser" && s.knowsLean {
		return rest, false, true
	}
	return name, false, false
}

func (s *leanParserScope) open(namespace string) {
	if namespace != "" {
		namespace += "."
	}
	if !slices.Contains(s.opened, namespace) {
		s.opened = append(s.opened, namespace)
	}
}

func (s *leanParserScope) resolves(path string, rooted, asKind, inGrammar bool) bool {
	first, rest, _ := strings.Cut(path, ".")
	inSub := rest != "" && 'A' <= first[0] && first[0] <= 'Z'
	switch {
	case path == "" && !asKind && (rooted || s.opening != "" && !slices.Contains(s.opened, "")):
		s.open("")
		return false
	case path == "" || leanParserFields[first] || !(asKind && inSub) && leanMakesParser(path, inGrammar):
		return true
	case asKind || inGrammar:
		return false
	case s.opening != "":
		s.open(path)
		if s.opening == "namespace" {
			s.open("")
		}
		return false
	case !inSub && rooted:
		s.open("")
	}
	return inSub
}

func leanMakesParser(path string, inGrammar bool) bool {
	for at := path; ; {
		if listed := leanParserNames()[at]; listed != 0 {
			return listed != leanParserGrammar || !inGrammar
		}
		end := strings.LastIndexByte(at, '.')
		if end < 0 {
			return false
		}
		at = at[:end]
	}
}

func leanNamesAParser(name []byte) bool {
	for _, registry := range leanParserRegistries {
		if bytes.Contains(name, registry) {
			return true
		}
	}
	if bytes.HasSuffix(name, []byte("_parser")) && bytes.IndexByte(name, '.') < 0 {
		return true
	}
	var part, last []byte
	for rest := name; len(rest) > 0; last = part {
		part, rest, _ = bytes.Cut(rest, []byte("."))
		if leanParserNames()[string(part)] == leanParserAnywhere || leanOtherGrammars[string(part)] ||
			string(part) == "Parser" && string(last) == "Parser" {
			return true
		}
	}
	return false
}
