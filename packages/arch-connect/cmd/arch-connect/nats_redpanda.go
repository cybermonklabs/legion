package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const natsRedpandaThing = "thing:outside|redpanda-connect"

const natsRedpandaReader = "Redpanda Connect reads the messages: the from end's subscriber, " + natsRedpandaThing + ", runs this config, and its code is outside the repository"

type natsRedpandaInput struct {
	file, path, label string
	key, body         *yaml.Node
	expr              string
}

type natsRedpandaField struct {
	name, value string
	node        *yaml.Node
	set         bool
	open        string
}

type natsRedpandaDefinition struct {
	at   end
	vias []via
}

func natsRedpandaRows(worlds []*world) []row {
	var rows []row
	for _, root := range natsRepositoryRoots(worlds) {
		for _, in := range natsRedpandaInputs(root) {
			rows = append(rows, in.row(worlds))
		}
	}
	return rows
}

func natsRepositoryRoots(worlds []*world) []string {
	var roots []string
	for _, w := range worlds {
		for tf, f := range w.files {
			if root, ok := strings.CutSuffix(filepath.Clean(tf.Name()), string(filepath.Separator)+filepath.FromSlash(f.name)); ok {
				roots = append(roots, root)
			}
		}
	}
	slices.Sort(roots)
	return slices.Compact(roots)
}

func natsRedpandaInputs(root string) []natsRedpandaInput {
	var out []natsRedpandaInput
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() || (filepath.Ext(path) != ".yaml" && filepath.Ext(path) != ".yml") {
			return nil
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out = append(out, natsRedpandaFileInputs(filepath.ToSlash(rel), text)...)
		return nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "arch-connect: Redpanda Connect configs below %s were not all read: %v\n", root, err)
	}
	return out
}

func natsRedpandaFileInputs(file string, text []byte) []natsRedpandaInput {
	lines := strings.Split(string(text), "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	var out []natsRedpandaInput
	dec := yaml.NewDecoder(bytes.NewReader(text))
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			return out
		}
		if _, input := natsYAMLPair(&doc, "input", 0); input != nil {
			out = natsRedpandaCollect(out, file, lines, input, "input", 0)
		}
	}
}

func natsRedpandaCollect(out []natsRedpandaInput, file string, lines []string, input *yaml.Node, path string, depth int) []natsRedpandaInput {
	input = natsYAML(input)
	if input == nil || input.Kind != yaml.MappingNode || depth > 8 {
		return out
	}
	var label string
	if _, l := natsYAMLPair(input, "label", 0); natsYAML(l) != nil && natsYAML(l).Kind == yaml.ScalarNode {
		label = natsYAML(l).Value
	}
	if key, body := natsYAMLPair(input, "nats_jetstream", 0); key != nil && natsYAML(body) != nil && natsYAML(body).Kind == yaml.MappingNode {
		out = append(out, natsRedpandaInput{file: file, path: path + ".nats_jetstream", label: label, key: key, body: natsYAML(body), expr: natsYAMLExpr(lines, key, body)})
	}
	if _, broker := natsYAMLPair(input, "broker", 0); broker != nil {
		if _, inputs := natsYAMLPair(broker, "inputs", 0); natsYAML(inputs) != nil && natsYAML(inputs).Kind == yaml.SequenceNode {
			for i, item := range natsYAML(inputs).Content {
				out = natsRedpandaCollect(out, file, lines, item, fmt.Sprintf("%s.broker.inputs[%d]", path, i), depth+1)
			}
		}
	}
	return out
}

func (in natsRedpandaInput) row(worlds []*world) row {
	at := end{File: in.file, Line: in.key.Line, Col: in.key.Column, Symbol: in.path, Expr: in.expr, Subscriber: natsRedpandaThing}
	stream, durable := natsRedpandaFieldOf(in.body, "stream"), natsRedpandaFieldOf(in.body, "durable")
	subject, bind := natsRedpandaFieldOf(in.body, "subject"), natsRedpandaFieldOf(in.body, "bind")
	bound := false
	if bind.set && bind.open == "" {
		if err := bind.node.Decode(&bound); err != nil {
			bind.open = fmt.Sprintf("the input's bind %q at line %d is not a boolean", bind.value, bind.node.Line)
		}
	}
	how := fmt.Sprintf("the nats_jetstream input %s", in.path)
	if in.label != "" {
		how += fmt.Sprintf(" (label %q)", in.label)
	}
	how += fmt.Sprintf(" of the Redpanda Connect config %s:%d:%d", in.file, at.Line, at.Col)
	var said []string
	for _, f := range []natsRedpandaField{stream, durable, subject, bind} {
		if f.set {
			said = append(said, fmt.Sprintf("%s %q at line %d", f.name, f.value, f.node.Line))
		}
	}
	if len(said) > 0 {
		how += " sets " + strings.Join(said, ", ")
	}
	var store string
	if stream.set && stream.open == "" {
		store = stream.value
	}
	var names []natsRendered
	var open string
	switch {
	case subject.open != "":
		open = subject.open
	case subject.set:
		names = []natsRendered{{name: subject.value, how: "the input's subject"}}
	case bind.open != "":
		open = bind.open
	case !bound && stream.set:
		open = fmt.Sprintf("the input names no subject and binds no consumer, so Redpanda Connect reads every subject of stream %q through a consumer of its own; this rule does not list a stream's subjects", stream.value)
	case !bound:
		open = "the input names neither a subject nor a stream"
	case stream.open != "":
		open = stream.open
	case durable.open != "":
		open = durable.open
	case !stream.set || !durable.set:
		open = "the input binds a consumer and names no subject, but it names no stream or no durable, so no consumer definition gives its filters"
	default:
		var defHow string
		names, defHow, open = natsRedpandaFilters(worlds, stream.value, durable.value)
		how += ", and no subject, so Redpanda Connect reads what the bound consumer's filters select" + defHow
	}
	r := row{Kind: "nats", From: []end{at}, Join: join{"config", "Redpanda Connect nats_jetstream input subscription; its reader is " + natsRedpandaThing + ", the program that runs the config"}}
	if open != "" {
		r.Name, r.Call = "(runtime subject)", "nats_jetstream"
		r.Via = []via{{Medium: "jetstream", Store: store, Role: "subscribe", How: how, Open: open}}
		r.To = openEnd{open}
		return r
	}
	var list []string
	for _, n := range names {
		list = append(list, n.name)
		r.Via = append(r.Via, via{Medium: "jetstream", Store: store, Name: n.name, Pattern: natsPattern(n.name), Role: "subscribe", Group: n.group, How: how + "; " + n.how})
	}
	r.Name = strings.Join(list, ", ")
	r.To = openEnd{natsRedpandaReader}
	return r
}

func natsRedpandaFilters(worlds []*world, stream, durable string) ([]natsRendered, string, string) {
	defs := natsRedpandaDefinitions(worlds, stream, durable)
	if len(defs) == 0 {
		return nil, "", fmt.Sprintf("no consumer definition (create or update) of the analyzed code names the consumer %q on stream %q on every path, so the filters of the consumer the input binds are not known", durable, stream)
	}
	var first []string
	byName := map[string]natsRendered{}
	var places, gives, open []string
	differ := false
	for i, def := range defs {
		place := fmt.Sprintf("%s:%d", def.at.File, def.at.Line)
		var got []string
		for _, v := range def.vias {
			if v.Name == "" {
				if v.Open != "" {
					open = append(open, fmt.Sprintf("the consumer definition at %s leaves a filter open: %s", place, v.Open))
				}
				continue
			}
			got = append(got, v.Name)
			if _, ok := byName[v.Name]; !ok {
				byName[v.Name] = natsRendered{name: v.Name, group: v.Group, how: fmt.Sprintf("a filter of the consumer definition at %s: %s", place, v.How)}
			}
		}
		got = natsUniqueSorted(got)
		if i == 0 {
			first = got
		} else if !slices.Equal(got, first) {
			differ = true
		}
		places = append(places, place)
		gives = append(gives, fmt.Sprintf("%s gives %s", place, strings.Join(got, ", ")))
	}
	switch {
	case differ:
		return nil, "", fmt.Sprintf("the consumer definitions of %q on stream %q give different filters: %s", durable, stream, strings.Join(gives, "; "))
	case len(open) > 0:
		return nil, "", strings.Join(natsUnique(open), "; ")
	case len(first) == 0:
		return nil, "", fmt.Sprintf("the consumer definitions of %q on stream %q (%s) name no filter", durable, stream, strings.Join(places, ", "))
	}
	names := make([]natsRendered, len(first))
	for i, name := range first {
		names[i] = byName[name]
	}
	how := fmt.Sprintf("; the consumer definitions of the analyzed code that name the consumer %q on stream %q on every path (%s) give the filters %s", durable, stream, strings.Join(places, ", "), strings.Join(first, ", "))
	return names, how, ""
}

func natsRedpandaDefinitions(worlds []*world, stream, durable string) []natsRedpandaDefinition {
	var out []natsRedpandaDefinition
	for _, w := range worlds {
		for _, call := range w.calls {
			c := call.Common()
			f, args := callTarget(c)
			kind, role := natsResourceKind(f)
			if kind != natsConsumerDefinition {
				continue
			}
			at, ok := w.callSite(call)
			if !ok {
				continue
			}
			t := w.natsTracer()
			vias := natsMergeVias(t.natsByCaller(call.Parent(), call, func(fr *frame) []via { return t.consumerVias(c, f, args, role, fr, durable) }, 0))
			var kept []via
			for _, v := range vias {
				if v.Medium == "jetstream" && v.Store == stream && (v.Role == "create" || v.Role == "update") {
					kept = append(kept, v)
				}
			}
			if len(kept) > 0 {
				out = append(out, natsRedpandaDefinition{at: at, vias: kept})
			}
		}
	}
	return out
}

func natsRedpandaFieldOf(body *yaml.Node, name string) natsRedpandaField {
	f := natsRedpandaField{name: name}
	_, v := natsYAMLPair(body, name, 0)
	v = natsYAML(v)
	if v == nil || v.ShortTag() == "!!null" {
		return f
	}
	f.node = v
	switch {
	case v.Kind != yaml.ScalarNode:
		f.set, f.open = true, fmt.Sprintf("the input's %s at line %d is not a single value", name, v.Line)
	case strings.Contains(v.Value, "${"):
		f.value, f.set = v.Value, true
		f.open = fmt.Sprintf("the input's %s %q at line %d is read from the environment at run time", name, v.Value, v.Line)
	default:
		f.value, f.set = v.Value, v.Value != ""
	}
	return f
}

func natsYAML(n *yaml.Node) *yaml.Node {
	for range 64 {
		switch {
		case n == nil:
			return nil
		case n.Kind == yaml.AliasNode:
			n = n.Alias
		case n.Kind == yaml.DocumentNode && len(n.Content) == 1:
			n = n.Content[0]
		default:
			return n
		}
	}
	return nil
}

func natsYAMLPair(n *yaml.Node, key string, depth int) (*yaml.Node, *yaml.Node) {
	n = natsYAML(n)
	if n == nil || n.Kind != yaml.MappingNode || depth > 8 {
		return nil, nil
	}
	var merged []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		switch {
		case k.Kind != yaml.ScalarNode:
		case k.ShortTag() == "!!merge":
			if v := natsYAML(n.Content[i+1]); v != nil && v.Kind == yaml.SequenceNode {
				merged = append(merged, v.Content...)
			} else {
				merged = append(merged, v)
			}
		case k.Value == key:
			return k, n.Content[i+1]
		}
	}
	for _, m := range merged {
		if k, v := natsYAMLPair(m, key, depth+1); k != nil {
			return k, v
		}
	}
	return nil, nil
}

func natsYAMLExpr(lines []string, key, value *yaml.Node) string {
	last := natsYAMLLastLine(value, key.Line)
	if key.Line < 1 || last > len(lines) {
		return ""
	}
	block := slices.Clone(lines[key.Line-1 : last])
	if c := key.Column - 1; c >= 0 && c <= len(block[0]) {
		block[0] = block[0][c:]
	}
	return strings.TrimRight(strings.Join(block, "\n"), " \t\n")
}

func natsYAMLLastLine(n *yaml.Node, last int) int {
	if n == nil {
		return last
	}
	end := n.Line
	if n.Kind == yaml.ScalarNode && n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		end += strings.Count(strings.TrimRight(n.Value, "\n"), "\n") + 1
	}
	last = max(last, end)
	for _, c := range n.Content {
		last = natsYAMLLastLine(c, last)
	}
	return last
}
