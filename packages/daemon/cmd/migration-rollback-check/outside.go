//go:build cgo

package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

// The program's environment, its working directory, the files it reads and the command-line flags
// it is given are outside inputs: a value one gives is outside the check, listed where a command
// os/exec runs takes it and refused where SQL a call sends to PostgreSQL takes it. So is a value
// that code the check cannot follow sets, and one a method of an outside input gives.

// environmentFunctions are the functions of os whose results the program's environment gives.
var environmentFunctions = map[string]bool{
	"Environ": true, "Getwd": true, "Hostname": true, "UserHomeDir": true, "UserCacheDir": true, "UserConfigDir": true,
	"TempDir": true, "MkdirTemp": true,
}

// outsideFunctions are the functions of packages outside the source that the check follows when
// code uses them as values, as it follows a call of them by name.
var outsideFunctions = map[string]bool{"os.Getenv": true, "os.LookupEnv": true}

// splitFunctions are the functions of strings whose result lists the parts of their first argument.
var splitFunctions = map[string]bool{"Split": true, "SplitN": true, "SplitAfter": true, "SplitAfterN": true, "Fields": true}

// environmentResult gives a result of a function of a package outside the source that reads the
// program's environment or files, or that computes a string or a path from its arguments: false
// for any other.
func (flow *goFlow) environmentResult(importPath, name string, call *ast.CallExpr, index int, env flowEnv) (originSet, bool) {
	arg := func(i int) originSet {
		if i < len(call.Args) {
			return flow.eval(call.Args[i], env)
		}
		return unknownAt("an argument the call does not give", call.Pos())
	}
	outside := func(text string) originSet { return one(origin{kind: outsideOrigin, text: text, pos: call.Pos()}) }
	switch {
	case importPath == "strings" && splitFunctions[name] && index == 0 && len(call.Args) > 0:
		return splitOutside(arg(0), "the result of strings."+name, call.Pos()), true
	case importPath == "strings":
		return flow.stringResult(name, call, index, env)
	case index != 0:
		return nil, false
	case importPath == "os" && environmentFunctions[name]:
		return outside("the result of os." + name), true
	case importPath == "os" && name == "ReadFile" && len(call.Args) == 1:
		return outside("the contents of a file os.ReadFile reads at " + flow.program.position(call.Pos())), true
	case importPath == "os" && name == "ReadDir" && len(call.Args) == 1:
		return outside("the entries of a directory os.ReadDir reads at " + flow.program.position(call.Pos())), true
	case importPath == "path/filepath" && name == "EvalSymlinks" && len(call.Args) == 1:
		// A path with no link in it is its own result; a link resolves to a file the file
		// system names.
		return union(arg(0), outside("the result of path/filepath.EvalSymlinks")), true
	case importPath == "path/filepath" && name == "Abs" && len(call.Args) == 1:
		// A relative path is joined to the working directory.
		return flow.joinValues([]originSet{outside("the result of path/filepath.Abs"), arg(0)}, call.Pos()), true
	case importPath == "path/filepath" && name == "SplitList" && len(call.Args) == 1:
		return splitOutside(arg(0), "the result of path/filepath.SplitList", call.Pos()), true
	case (importPath == "path" || importPath == "path/filepath") && (name == "Base" || name == "Dir" || name == "Clean") && len(call.Args) == 1:
		return flow.pathResult(name, call, env), true
	case importPath == "slices" || importPath == "maps":
		return flow.listResult(importPath+"."+name, call, env)
	}
	return nil, false
}

// splitOutside gives the parts a split of values gives: each part of an outside input is that
// input's; a split of any other value the check does not read.
func splitOutside(values originSet, why string, pos token.Pos) originSet {
	parts := originSet{}
	for o := range values.all() {
		if o.kind == outsideOrigin {
			parts.put(o)
			continue
		}
		parts.add(unknownAt(why, pos))
	}
	if len(parts) == 0 {
		return unknownAt(why, pos)
	}
	return parts
}

// listResult gives the result of a function of slices or maps that gives the list or map it is
// given, or its elements: a copy is the list it copies, which over-approximates, since a write to
// the copy then counts as one to the list; a sort or delete gives its list in an order the check
// cannot tell; slices.Concat gives one list of every list's elements, in such an order; and
// maps.Keys, maps.Values and slices.Values give their members. False for any other function.
func (flow *goFlow) listResult(name string, call *ast.CallExpr, env flowEnv) (originSet, bool) {
	if len(call.Args) == 0 || call.Ellipsis.IsValid() {
		return nil, false
	}
	arg := flow.eval(call.Args[0], env)
	switch name {
	case "slices.Clone", "maps.Clone":
		return arg, true
	case "slices.Collect", "slices.Sorted", "slices.SortedFunc", "slices.SortedStableFunc",
		"slices.Delete", "slices.DeleteFunc", "slices.Compact", "slices.CompactFunc":
		return loosen(arg), true
	case "slices.Concat":
		// One list holds every list's elements: a join of it reads them as one loose string.
		return one(origin{kind: seqOrigin, text: "concat", node: call, pos: call.Pos(), loose: true}), true
	case "maps.Keys":
		return one(origin{kind: seqOrigin, text: "keys", node: call, pos: call.Pos()}), true
	case "maps.Values", "slices.Values":
		return one(origin{kind: seqOrigin, text: "values", node: call, pos: call.Pos()}), true
	}
	return nil, false
}

// loosen gives values with each list loose: its elements in an order the check cannot tell. The
// members of an iterator become those of a list slices.Collect makes of them.
func loosen(values originSet) originSet {
	found := originSet{}
	for o := range values.all() {
		if o.kind == listOrigin || o.kind == seqOrigin {
			o.loose = true
		}
		found.put(o)
	}
	return found
}

// outsideFunction gives the value of a function of a package outside the source that code uses as
// a value, when the check follows calls of it: a function origin with no node, whose text is its
// package's path and its name.
func outsideFunction(importPath, name string, pos token.Pos) (originSet, bool) {
	if !outsideFunctions[importPath+"."+name] {
		return nil, false
	}
	return one(origin{kind: functionOrigin, text: importPath + "." + name, pos: pos}), true
}

// regexpConstructors are the texts the check gives the result of each function of regexp that
// makes a *regexp.Regexp.
var regexpConstructors = map[string]bool{
	"the result of regexp.MustCompile": true, "the result of regexp.Compile": true,
	"the result of regexp.MustCompilePOSIX": true, "the result of regexp.CompilePOSIX": true,
}

// regexpMatches are the methods of *regexp.Regexp that give parts of the string they are given.
var regexpMatches = map[string]bool{
	"FindString": true, "FindStringSubmatch": true, "FindAllString": true, "FindAllStringSubmatch": true,
}

// methodResult gives the result of a method of a value whose type the check cannot resolve: the
// parts of an outside input a *regexp.Regexp finds in it, and what a method with no argument gives
// of an outside input, which is outside input too. False for any other.
func (flow *goFlow) methodResult(f *ast.SelectorExpr, call *ast.CallExpr, env flowEnv) (originSet, bool) {
	receivers := flow.eval(f.X, env)
	if len(receivers) == 0 {
		return nil, false
	}
	if regexpMatches[f.Sel.Name] && len(call.Args) >= 1 {
		for o := range receivers.all() {
			if o.kind != unknownOrigin || !regexpConstructors[o.text] {
				return nil, false
			}
		}
		return splitOutside(flow.eval(call.Args[0], env), "the result of "+f.Sel.Name+" of a regular expression", call.Pos()), true
	}
	if len(call.Args) != 0 {
		return nil, false
	}
	for o := range receivers.all() {
		if o.kind != outsideOrigin {
			return nil, false
		}
	}
	return receivers, true
}

// flagSetters are the methods of the flag and pflag packages' FlagSet that bind a flag to the
// variable their first argument points to: the index of the argument that gives its default value.
var flagSetters = map[string]int{
	"StringVar": 2, "StringVarP": 3, "StringSliceVar": 2, "StringSliceVarP": 3, "StringArrayVar": 2, "StringArrayVarP": 3,
}

// flagArity is the number of arguments of each method of flagSetters.
var flagArity = map[string]int{
	"StringVar": 4, "StringVarP": 5, "StringSliceVar": 4, "StringSliceVarP": 5, "StringArrayVar": 4, "StringArrayVarP": 5,
}

// bindFlag records a call that binds a command-line flag to a variable or field: the variable then
// holds the flag's default value or what the command line gives, an outside input. The address the
// call takes goes nowhere else.
func (flow *goFlow) bindFlag(info *types.Info, call *ast.CallExpr, method string) {
	value, ok := flagSetters[method]
	if !ok || len(call.Args) != flagArity[method] || call.Ellipsis.IsValid() {
		return
	}
	address, ok := ast.Unparen(call.Args[0]).(*ast.UnaryExpr)
	if !ok || address.Op != token.AND {
		return
	}
	switch target := ast.Unparen(address.X).(type) {
	case *ast.Ident, *ast.SelectorExpr:
		flow.flagTargets[address] = true
		flow.store(info, target, flowAssignment{how: assignValue, expr: call.Args[value], pos: call.Args[value].Pos(), bound: true})
		flow.store(info, target, flowAssignment{how: assignOutside, why: "a command-line flag", pos: call.Pos(), bound: true})
	}
}

// splitFunctionText splits the text of a function origin with no node into its package's path and
// its name.
func splitFunctionText(text string) (string, string) {
	i := strings.LastIndexByte(text, '.')
	return text[:i], text[i+1:]
}
