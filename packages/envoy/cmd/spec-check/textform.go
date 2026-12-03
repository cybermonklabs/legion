package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// formContext is what tree knows of the system when it judges the form of the texts: the emails of
// the people who signed in (--people), the project keys (--projects) and the address of the
// Dispatch server (--server-url). No field that specform.Check reads is left nil: with no --people
// the list is empty, with no --projects no key is a project, and with no --server-url the context
// names no origin, so no full address is a link. It names no system name, since the names of the
// components are texts of the files themselves, and no page, since the files are no one document
// of the server.
func formContext(people, projects []string, serverURL string) specform.Context {
	if people == nil {
		people = []string{}
	}
	keys := make(map[string]bool, len(projects))
	for _, key := range projects {
		keys[key] = true
	}
	c := specform.Context{
		IsProjectKey: func(key string) bool { return keys[key] },
		PersonNames:  people,
	}
	if serverURL != "" {
		c.Origins = text.ServerOrigins(serverURL, nil, nil)
	}
	return c
}

// formInput is the texts of t as specform.Check judges them: the text of each statement
// (statement), the claim, the procedure and the failing example of each check (claim, procedure
// and failing_example), and the name and the purpose of each component and interface (name and
// purpose), each with the id of its node as its Node; and each term as one proposed definition.
// Where is "<file>:<line>" of the node's document. A Body is the text as the file holds it, links
// kept, its lines joined with "\n"; Check reads it as one line, its lines joined by one space. An
// empty text is left out, since the schema already refuses it, and the form would name it again.
// List is empty: on an import the files are the whole list of terms.
func formInput(t specgraph.Tree) specform.Input {
	in := specform.Input{
		Texts:    make([]specform.Text, 0, len(t.Statements)+3*len(t.Checks)+2*len(t.Components)),
		Proposed: make([]specform.Term, 0, len(t.Terms)),
	}
	add := func(node string, kind specform.Kind, body string, pos specgraph.Position) {
		if body != "" {
			in.Texts = append(in.Texts, specform.Text{Node: node, Kind: kind, Body: body, Where: where(pos)})
		}
	}
	for _, s := range t.Statements {
		add(s.ID, specform.KindStatement, s.Text, s.Pos)
	}
	for _, c := range t.Checks {
		add(c.ID, specform.KindClaim, c.Claim, c.Pos)
		add(c.ID, specform.KindProcedure, c.ProcedureText, c.Pos)
		add(c.ID, specform.KindFailingExample, c.FailingExample, c.Pos)
	}
	for _, c := range t.Components {
		add(c.ID, specform.KindName, c.Name, c.Pos)
		add(c.ID, specform.KindPurpose, c.Purpose, c.Pos)
	}
	for _, term := range t.Terms {
		if term.Definition != "" {
			in.Proposed = append(in.Proposed, specform.Term{Name: term.Name, Definition: term.Definition, Where: where(term.Pos)})
		}
	}
	return in
}

// where is the Where of a text of the node at pos: the file and the line of its document.
func where(pos specgraph.Position) string {
	return pos.File + ":" + strconv.Itoa(pos.Line)
}

// formProblems is each finding of specform.Check over the texts of t, with c, as a problem of the
// tree: at the file and the line of the node whose text it judged, named by that node's id, as
// each problem of the tree names its node (Check names a term by its name), with the finding's rule
// and a detail that begins with the rule, as Validate writes one. Check answers an error only for
// a context that ended, and tree gives it none that ends.
func formProblems(c specform.Context, t specgraph.Tree) []specgraph.Problem {
	findings, err := specform.Check(context.Background(), c, formInput(t))
	if err != nil {
		panic(fmt.Sprintf("specform.Check with a context that does not end: %v", err))
	}
	if len(findings) == 0 {
		return nil
	}
	nodes := map[string]specgraph.Node{}
	for _, n := range specgraph.Nodes(t) {
		nodes[where(n.NodePos())] = n
	}
	problems := make([]specgraph.Problem, 0, len(findings))
	for _, f := range findings {
		n, ok := nodes[f.Where]
		if !ok {
			panic(fmt.Sprintf("specform.Check gave a finding at %q, where no node of the tree is", f.Where))
		}
		problems = append(problems, specgraph.Problem{Pos: n.NodePos(), Node: n.NodeID(), Rule: string(f.Rule), Detail: string(f.Rule) + ": " + cutValues(f.Detail)})
	}
	return problems
}

// cutValues is detail, the detail of a finding, with each value of the input that it quotes cut as
// a line of tree cuts a value of the input (specgraph.Cut), so no line grows with the files. Check
// quotes each such value as %q writes it, a Go string literal: the words that a rule names, a
// link, a match of ASD-STE100. A literal that holds at most the bound stays as Check wrote it.
func cutValues(detail string) string {
	var cut strings.Builder
	rest, from := detail, 0
	for {
		at := strings.IndexByte(rest[from:], '"')
		if at < 0 {
			break
		}
		at += from
		literal, err := strconv.QuotedPrefix(rest[at:])
		if err != nil {
			from = at + 1
			continue
		}
		value, err := strconv.Unquote(literal)
		if short := specgraph.Cut(value); err != nil || short == value {
			from = at + len(literal)
		} else {
			cut.WriteString(rest[:at])
			cut.WriteString(strconv.Quote(short))
			rest, from = rest[at+len(literal):], 0
		}
	}
	if cut.Len() == 0 {
		return detail
	}
	cut.WriteString(rest)
	return cut.String()
}
