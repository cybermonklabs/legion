package answertreetest

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Classes are the three classes an object that holds a display tree in the answer of a read of the
// text-read inventory can be in, and Check holds each such object to exactly one of them:
//
//  1. It names its text's document (QuestionDocument, AskQuestionDocument), and the read's
//     inventory has a case at its path for each member it names it in (Cased).
//  2. It is a part of a text whose holder in the same answer names the document (Parts): the
//     page reads the part against the holder's document, so the part names none of its own.
//  3. It is a text of no comment, ask or message, or one the page draws with no text source, so
//     that it reads no question map (Own).
type Classes struct {
	// Cased reports whether a read of route has a case at path that judges the document its text
	// names in member.
	Cased func(route, path, member string) bool
	// Parts are the objects of class 2.
	Parts []Part
	// Own are the texts of class 3, each a display-tree member of one schema, written
	// "<schema>.<member>", with its reason.
	Own map[string]string
}

// Part is one object of class 2: the schema and path of the part, and the path of each object of
// the same answer the page can read its document from. A part whose holder depends on what the
// answer holds (a graph node's own text, or its parent's where the node is a block) names each.
type Part struct {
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
	// NoCase: an object names its text's document in a member (Detail) that no case of the read
	// judges at its path.
	NoCase
	// NoHolder: the answer holds nothing at the path of a part's holder (Detail).
	NoHolder
	// HolderNamesNoDocument: an object at the path of a part's holder (Detail) does not have
	// QuestionDocument.
	HolderNamesNoDocument
	// HolderNotCased: no case of the read judges the document a part's holder (Detail) names.
	HolderNotCased
	// StalePart: a Part matches no object of any read.
	StalePart
	// StaleOwn: an Own entry (Detail) matches no tree member of any read's object.
	StaleOwn
)

// Finding is one thing Check found wrong: the read (Route) and the object, or for a stale entry
// the entry alone.
type Finding struct {
	Problem Problem
	Route   string
	Object  Object
	Detail  string
}

func (f Finding) String() string {
	object := fmt.Sprintf("%s's object at %s (%s, %s)", f.Route, pathName(f.Object.Path), schemaName(f.Object.Schema),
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
	}
	return fmt.Sprintf("%s: problem %d", object, f.Problem)
}

// Check holds every object that holds a display tree in answers, each read's objects by its route,
// to exactly one class, and each entry of Parts and Own to an object it matches.
func (c Classes) Check(answers map[string][]Object) []Finding {
	var findings []Finding
	usedParts := make([]bool, len(c.Parts))
	usedOwn := map[string]bool{}
	for _, route := range slices.Sorted(maps.Keys(answers)) {
		objects := answers[route]
		for _, object := range objects {
			if !object.HoldsTree() {
				continue
			}
			named := object.QuestionDocument || object.AskQuestionDocument
			part := slices.IndexFunc(c.Parts, func(part Part) bool {
				return part.Schema == object.Schema && part.Path == object.Path
			})
			var own, unowned []string
			for _, tree := range object.Trees {
				if _, ok := c.Own[object.Schema+"."+tree]; ok {
					own = append(own, object.Schema+"."+tree)
				} else {
					unowned = append(unowned, object.Schema+"."+tree)
				}
			}
			if part >= 0 {
				usedParts[part] = true
			}
			for _, entry := range own {
				usedOwn[entry] = true
			}
			var classes []string
			if named {
				classes = append(classes, "it names its document")
			}
			if part >= 0 {
				classes = append(classes, "the part list holds it")
			}
			if len(own) > 0 {
				classes = append(classes, "the list of texts of no record names "+strings.Join(own, ", "))
			}
			switch {
			case len(classes) > 1:
				findings = append(findings, Finding{Problem: InTwoClasses, Route: route, Object: object,
					Detail: strings.Join(classes, "; ")})
			case named:
				for _, member := range []string{QuestionDocument, AskQuestionDocument} {
					has := object.QuestionDocument
					if member == AskQuestionDocument {
						has = object.AskQuestionDocument
					}
					if has && !c.Cased(route, object.Path, member) {
						findings = append(findings, Finding{Problem: NoCase, Route: route, Object: object, Detail: member})
					}
				}
			case part >= 0:
				findings = append(findings, c.checkHolders(route, object, c.Parts[part].Holders, objects)...)
			case len(unowned) > 0:
				findings = append(findings, Finding{Problem: InNoClass, Route: route, Object: object,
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
	return findings
}

// checkHolders holds each holder of part, an object of route's answer, to class 1: the answer holds
// an object at its path, each such object names its document, and a case of the read judges it.
func (c Classes) checkHolders(route string, part Object, holders []string, objects []Object) []Finding {
	var findings []Finding
	for _, holder := range holders {
		at := slices.DeleteFunc(slices.Clone(objects), func(object Object) bool { return object.Path != holder })
		if len(at) == 0 {
			findings = append(findings, Finding{Problem: NoHolder, Route: route, Object: part, Detail: holder})
			continue
		}
		if slices.ContainsFunc(at, func(object Object) bool { return !object.QuestionDocument }) {
			findings = append(findings, Finding{Problem: HolderNamesNoDocument, Route: route, Object: part, Detail: holder})
		}
		if !c.Cased(route, holder, QuestionDocument) {
			findings = append(findings, Finding{Problem: HolderNotCased, Route: route, Object: part, Detail: holder})
		}
	}
	return findings
}

// pathName is a path as a failure names it: the empty path is the answer itself.
func pathName(path string) string {
	if path == "" {
		return "the answer's root"
	}
	return path
}

// schemaName is a schema as a failure names it.
func schemaName(schema string) string {
	if schema == "" {
		return "a schema written in place"
	}
	return schema
}
