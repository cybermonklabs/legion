package answertreetest

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Classes are the three classes an object that holds a display tree in an answer of a read of the
// text-read inventory can be in, and Check holds each such object to exactly one of them:
//
//  1. It names its text's document (QuestionDocument, AskQuestionDocument), and the read's
//     inventory has a case in that answer at its path for each member it names it in (Cases).
//  2. It is a part of a text whose holder in the same answer names the document (Parts): the
//     page reads the part against the holder's document, so the part names none of its own.
//  3. It is a text of no comment, ask or message, or one the page draws with no text source, so
//     that it reads no question map (Own).
type Classes struct {
	// Cases is the set of places the inventory's cases judge the document a text names.
	Cases map[Case]bool
	// Parts are the objects of class 2.
	Parts []Part
	// Own are the texts of class 3, each a display-tree member of one schema, written
	// "<schema>.<member>", with its reason.
	Own map[string]string
}

// Case is one place a case of the inventory judges the document a text names: the answer of the
// read, named as Check's answers name it (the read's route and the status the case's form
// answers at, as `GET /api/v1/comments/{id} 409`), the path of the object in it, and the member
// the object names the document in.
type Case struct {
	Answer string
	Path   string
	Member string
}

// Part is one object of class 2: the schema and path of the part, and the path of each object of
// the same answer the page can read its document from. A part whose holder depends on what the
// answer holds (a graph node's own text, or its parent's where the node is a block) names each.
type Part struct {
	// Answer limits the match to one route and status when two answers reuse a part
	// at the same path but supply its document from different holders.
	Answer  string
	Schema  string
	Path    string
	Holders []string
}

// Problem is what a Finding found wrong.
type Problem int

const (
	// InNoClass: an object that holds a display tree is in no class, or an Own entry names some of
	// its trees and not the rest.
	InNoClass Problem = iota + 1
	// InTwoClasses: an object is in more than one class.
	InTwoClasses
	// NoCase: an object names its text's document in a member (Detail) that no case judges at
	// its path in its answer.
	NoCase
	// NoHolder: the answer holds nothing at the path of a part's holder (Detail).
	NoHolder
	// HolderNamesNoDocument: an object at the path of a part's holder (Detail) does not have
	// QuestionDocument.
	HolderNamesNoDocument
	// HolderNotCased: no case judges the document a part's holder (Detail) names in its answer.
	HolderNotCased
	// StalePart: a Part matches no object of any answer.
	StalePart
	// StaleOwn: an Own entry (Detail) matches no tree member of any answer's object.
	StaleOwn
	// StaleCase: a case names no object of its answer that has its member (Detail): the answer
	// holds none at its path, or no answer at its status is walked.
	StaleCase
)

// Finding is one thing Check found wrong: the answer (the read's route and the status, as Check's
// answers name it) and the object, or for a stale entry the entry alone.
type Finding struct {
	Problem Problem
	Answer  string
	Object  Object
	Detail  string
}

func (f Finding) String() string {
	object := fmt.Sprintf("%s's object at %s (%s, %s)", f.Answer, pathName(f.Object.Path), schemaName(f.Object.Schema),
		strings.Join(f.Object.Trees, ", "))
	switch f.Problem {
	case InNoClass:
		return object + " is in no class: it names no document, no part list entry holds it, and the list of texts " +
			"of no record names " + f.Detail
	case InTwoClasses:
		return object + " is in more than one class: " + f.Detail
	case NoCase:
		return object + " names its text's document in " + f.Detail + ", and no case of the inventory judges it there"
	case NoHolder:
		return object + " is a part whose holder at " + pathName(f.Detail) + " the answer does not hold"
	case HolderNamesNoDocument:
		return object + " is a part whose holder at " + pathName(f.Detail) + " does not name its document (" +
			QuestionDocument + ")"
	case HolderNotCased:
		return object + " is a part whose holder at " + pathName(f.Detail) + " no case of the inventory judges"
	case StalePart:
		return fmt.Sprintf("the part list's entry %s at %s holds no object of any read", schemaName(f.Object.Schema),
			pathName(f.Object.Path))
	case StaleOwn:
		return "the list of texts of no record names " + f.Detail + ", which no object of any read holds"
	case StaleCase:
		return fmt.Sprintf("the inventory's case of %s at %s judges %s, and that answer holds no object there that has it: "+
			"the case is stale, or no answer at its status is walked", f.Answer, pathName(f.Object.Path), f.Detail)
	}
	return fmt.Sprintf("%s: problem %d", object, f.Problem)
}

// Check holds every object that holds a display tree in answers, each answer's objects by its name
// (the read's route and the status, as `GET /api/v1/comments/{id} 409`), to exactly one class; each
// entry of Parts and Own to an object it matches; and each of Cases to an object of its answer, at
// its path, that has its member.
func (c Classes) Check(answers map[string][]Object) []Finding {
	var findings []Finding
	usedParts := make([]bool, len(c.Parts))
	usedOwn := map[string]bool{}
	for _, answer := range slices.Sorted(maps.Keys(answers)) {
		objects := answers[answer]
		for _, object := range objects {
			if !object.HoldsTree() {
				continue
			}
			named := object.QuestionDocument || object.AskQuestionDocument
			part := slices.IndexFunc(c.Parts, func(part Part) bool {
				return part.Schema == object.Schema && part.Path == object.Path &&
					(part.Answer == "" || part.Answer == answer)
			})
			var own, unowned []string
			for _, tree := range object.Trees {
				entry := object.Schema + "." + tree
				if _, ok := c.Own[entry]; ok {
					own = append(own, entry)
					usedOwn[entry] = true
				} else {
					unowned = append(unowned, entry)
				}
			}
			var classes []string
			if named {
				classes = append(classes, "it names its document")
			}
			if part >= 0 {
				usedParts[part] = true
				classes = append(classes, "the part list holds it")
			}
			if len(own) > 0 {
				classes = append(classes, "the list of texts of no record names "+strings.Join(own, ", "))
			}
			switch {
			case len(classes) > 1:
				findings = append(findings, Finding{Problem: InTwoClasses, Answer: answer, Object: object,
					Detail: strings.Join(classes, "; ")})
			case named:
				for _, member := range []string{QuestionDocument, AskQuestionDocument} {
					if object.names(member) && !c.Cases[Case{Answer: answer, Path: object.Path, Member: member}] {
						findings = append(findings, Finding{Problem: NoCase, Answer: answer, Object: object, Detail: member})
					}
				}
			case part >= 0:
				findings = append(findings, checkHolders(c.Cases, answer, object, c.Parts[part].Holders, objects)...)
			case len(unowned) > 0:
				findings = append(findings, Finding{Problem: InNoClass, Answer: answer, Object: object,
					Detail: "none of " + strings.Join(unowned, ", ")})
			}
		}
	}
	for index, part := range c.Parts {
		if !usedParts[index] {
			findings = append(findings, Finding{Problem: StalePart, Object: Object{Path: part.Path, Schema: part.Schema}})
		}
	}
	for _, entry := range slices.Sorted(maps.Keys(c.Own)) {
		if !usedOwn[entry] {
			findings = append(findings, Finding{Problem: StaleOwn, Detail: entry})
		}
	}
	cases := slices.SortedFunc(maps.Keys(c.Cases), func(a, b Case) int {
		return cmp.Or(cmp.Compare(a.Answer, b.Answer), cmp.Compare(a.Path, b.Path), cmp.Compare(a.Member, b.Member))
	})
	for _, at := range cases {
		if !slices.ContainsFunc(answers[at.Answer], func(object Object) bool {
			return object.Path == at.Path && object.names(at.Member)
		}) {
			findings = append(findings, Finding{Problem: StaleCase, Answer: at.Answer, Object: Object{Path: at.Path},
				Detail: at.Member})
		}
	}
	return findings
}

// checkHolders holds each holder of part, an object of answer, to class 1: the answer holds an
// object at its path, each such object names its document, and a case judges it there (cased).
func checkHolders(cased map[Case]bool, answer string, part Object, holders []string, objects []Object) []Finding {
	var findings []Finding
	for _, holder := range holders {
		if !slices.ContainsFunc(objects, func(object Object) bool { return object.Path == holder }) {
			findings = append(findings, Finding{Problem: NoHolder, Answer: answer, Object: part, Detail: holder})
			continue
		}
		if slices.ContainsFunc(objects, func(object Object) bool { return object.Path == holder && !object.QuestionDocument }) {
			findings = append(findings, Finding{Problem: HolderNamesNoDocument, Answer: answer, Object: part, Detail: holder})
		}
		if !cased[Case{Answer: answer, Path: holder, Member: QuestionDocument}] {
			findings = append(findings, Finding{Problem: HolderNotCased, Answer: answer, Object: part, Detail: holder})
		}
	}
	return findings
}

// pathName is a path as a failure names it: the empty path is the answer itself.
func pathName(path string) string {
	return cmp.Or(path, "the answer's root")
}

// schemaName is a schema as a failure names it.
func schemaName(schema string) string {
	return cmp.Or(schema, "a schema written in place")
}
