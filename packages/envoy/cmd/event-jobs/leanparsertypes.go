package main

import (
	"maps"
	"strings"
)

type leanParserTypes struct {
	bindings   map[string]leanParserBinding
	uses       []leanParserTypeUse
	incomplete bool
}

type leanParserBinding struct {
	before int
	real   bool
}

type leanParserTypeUse struct {
	name, namespace, declarationNamespace string
	ambiguous                             bool
}

func (p *leanParserTypes) bind(name string, real bool) {
	if p.bindings == nil {
		p.bindings = map[string]leanParserBinding{}
	}
	binding := leanParserBinding{before: len(p.uses), real: real}
	if earlier, exists := p.bindings[name]; exists {
		binding = leanParserBinding{before: earlier.before}
	}
	p.bindings[name] = binding
}

func (p leanParserTypes) exportedBindings() map[string]bool {
	if len(p.bindings) == 0 {
		return nil
	}
	bindings := make(map[string]bool, len(p.bindings))
	for name, binding := range p.bindings {
		bindings[name] = binding.real && !p.incomplete
	}
	return bindings
}

func mergeLeanParserBindings(current, incoming map[string]bool) map[string]bool {
	if len(current) == 0 {
		return incoming
	}
	if len(incoming) == 0 {
		return current
	}
	merged := maps.Clone(current)
	for name, real := range incoming {
		previous, exists := current[name]
		merged[name] = real && (!exists || previous)
	}
	return merged
}

func (p leanParserTypes) mayBeRaw(imports map[string]bool, repository bool) bool {
	for i, use := range p.uses {
		if p.incomplete || use.ambiguous || !p.resolves(use, i, imports, repository) {
			return true
		}
	}
	return false
}

func (p leanParserTypes) resolves(use leanParserTypeUse, at int, imports map[string]bool, repository bool) bool {
	name, rooted := strings.CutPrefix(use.name, "_root_.")
	bare := name == "Parser" && !rooted
	if !bare && !repository {
		return false
	}
	namespace := use.declarationNamespace
	if rooted {
		namespace = ""
	}
	for {
		full := leanQualifiedName(namespace, name)
		imported, seen := imports[full]
		local, declared := p.bindings[full]
		declared = declared && local.before <= at
		if seen || declared {
			return (!bare || namespace == use.namespace) && (!seen || imported) && (!declared || local.real)
		}
		if namespace == "" || bare && namespace == use.namespace {
			return false
		}
		namespace = leanParentNamespace(namespace)
	}
}

func leanParentNamespace(name string) string {
	if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
		return name[:dot]
	}
	return ""
}

func (d *leanDeclarations) observeParserType(token leanToken, rest []byte, g *leanGrammar) {
	if g.parserType != "" {
		name := g.parserType
		namespace := d.namespace
		if d.active != nil && d.active.Name != nil {
			namespace = leanParentNamespace(*d.active.Name)
		}
		first, _, _ := strings.Cut(name, ".")
		ambiguous := g.parsers.quoted > 0 || d.parserExported || d.parserMentions[first] || d.parserMentions[name] ||
			strings.Contains(name, "«") || strings.Contains(namespace, "«") ||
			name == "Parser" && d.parserOpened && d.namespace == ""
		d.parserTypes.uses = append(d.parserTypes.uses, leanParserTypeUse{
			name: name, namespace: d.namespace, declarationNamespace: namespace, ambiguous: ambiguous,
		})
		return
	}
	if token.kind == leanModifier && d.brackets == 0 && !token.inAttribute {
		d.parserHidden = d.parserHidden || string(token.text) == "private" || string(token.text) == "protected"
	}
	if token.kind != leanName || d.pending != "" || token.inAttribute || g.parsers.quoted > 0 {
		return
	}
	switch word := string(leanPlainName(token.text)); word {
	case "open":
		d.parserOpened = true
	case "export":
		if d.brackets == 0 {
			d.parserExported = true
			d.readParserExports(rest)
		}
	case "alias":
		if d.brackets == 0 && token.beginsLine {
			d.parserExported = true
		}
	default:
		if d.parserMentions == nil {
			d.parserMentions = map[string]bool{}
		}
		d.parserMentions[word] = true
	}
}

func (d *leanDeclarations) readParserExports(rest []byte) {
	lexer := leanLexer{rest: rest}
	lexer.word()
	if open, _, _ := lexer.word(); open != "(" {
		return
	}
	for {
		word, _, _ := lexer.word()
		if word == "" || word == ")" {
			return
		}
		if string(leanLastPart([]byte(word))) == "Parser" {
			d.parserTypes.bind(leanQualifiedName(d.namespace, string(leanPlainName([]byte(word)))), false)
		}
	}
}
