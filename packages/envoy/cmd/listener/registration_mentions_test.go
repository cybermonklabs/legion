package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// repairMentionPackages are the packages whose production files the mention search reads, as
// paths in the module.
var repairMentionPackages = []string{"cmd/listener", "internal/session", "internal/store", "internal/bus"}

// repairMentionPhrase is the mention search's phrase on one line; repairMentionWrap is the same
// phrase with its line broken between the two words inside a // comment.
var (
	repairMentionPhrase = regexp.MustCompile(`(?i)next (heartbeat|registration)`)
	repairMentionWrap   = regexp.MustCompile(`(?im)next[ \t]*\n[ \t]*//[ \t]*(heartbeat|registration)`)
)

// repairMentionKey is what a mention is keyed by, as repairMention keys it: the file as a path in
// the module, the declaration that encloses it, the sentence that holds it, and whether the phrase
// wraps across a line break.
type repairMentionKey struct {
	file, function, sentence string
	wrapped                  bool
}

func (k repairMentionKey) String() string {
	wrapped := ""
	if k.wrapped {
		wrapped = ", wrapped across a line break"
	}
	return fmt.Sprintf("%s, %s%s: %q", k.file, k.function, wrapped, k.sentence)
}

// TestEveryRepairLeftToTheNextRegistrationHasACause holds repairMentions to the production code
// it lists. A registration that takes the unchanged path makes none of the repairs a full
// registration makes, so every place where the code leaves a repair to a session's next
// registration or heartbeat is either a cause of a full registration (registrationCauses), which
// sends that registration to the full path, or says why it leaves no repair.
//
// It runs both mention searches over the non-test Go files of cmd/listener, internal/session,
// internal/store and internal/bus, read from the checkout (testcheckout), as the files are under
// Bazel too: the phrase on one line, and the phrase wrapped across a // line break. It keys each
// mention as repairMention does, by its file, the declaration that encloses it (a function,
// Type.Method, a type, Type.Field, or a const or var) and its sentence: the comment's lines with
// the comment markers taken off, joined and with their runs of white space made one space, cut at
// the period and space before the phrase and after it; or, for a mention in a string, the string.
// registration_mentions.go itself is not read, since each of its rows holds the sentence it keys.
//
// It fails for a mention repairMentions holds no row of, for a row whose mention is gone, for a row
// that names neither a cause nor a reason, or both, and for a cause registrationCauses does not
// hold. It also fails for a line where the search finds a mention that no comment or string of the
// parsed file holds, so a mention the keying misses cannot pass unseen.
func TestEveryRepairLeftToTheNextRegistrationHasACause(t *testing.T) {
	t.Parallel()
	root := testcheckout.In(t, filepath.Join("..", ".."))
	found := map[repairMentionKey][]string{}
	read := 0
	for _, pkg := range repairMentionPackages {
		names, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pkg), "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			file := pkg + "/" + filepath.Base(name)
			if strings.HasSuffix(name, "_test.go") || file == "cmd/listener/registration_mentions.go" {
				continue
			}
			read++
			for _, mention := range repairMentionsIn(t, name, file) {
				found[mention.key] = append(found[mention.key], file+":"+strconv.Itoa(mention.line))
			}
		}
	}
	if read == 0 {
		t.Fatalf("the search read no file under %s", root)
	}

	causes := map[registrationCause]bool{}
	for _, entry := range registrationCauses {
		causes[entry.cause] = true
	}
	rows := map[repairMentionKey]int{}
	for _, row := range repairMentions {
		key := repairMentionKey{row.file, row.function, row.sentence, row.wrapped}
		rows[key]++
		switch {
		case row.cause == 0 && row.noRepair == "":
			t.Errorf("repairMentions row %s maps the mention to no cause and to no reason it leaves no repair", key)
		case row.cause != 0 && row.noRepair != "":
			t.Errorf("repairMentions row %s maps the mention both to a cause and to a reason it leaves no repair (%q)", key, row.noRepair)
		case row.cause != 0 && !causes[row.cause]:
			t.Errorf("repairMentions row %s maps the mention to cause %d, which registrationCauses does not hold", key, row.cause)
		}
	}
	for _, key := range sortedRepairMentionKeys(found) {
		if extra := len(found[key]) - rows[key]; extra > 0 {
			t.Errorf("a repair left to the next registration at %s has no row in repairMentions (%d of %d mentions keyed so): %s",
				strings.Join(found[key], ", "), extra, len(found[key]), key)
		}
	}
	for _, key := range sortedRepairMentionKeys(rows) {
		if gone := rows[key] - len(found[key]); gone > 0 {
			t.Errorf("repairMentions holds %d row(s) whose mention the code no longer has: %s", gone, key)
		}
	}
}

// foundRepairMention is one mention the search found: its key and the line the phrase starts on.
type foundRepairMention struct {
	key  repairMentionKey
	line int
}

// repairMentionsIn is every mention in the Go file at path, which is file in the module. It fails
// the test for a line on which either search finds more mentions than the comments and strings
// the keying reads hold.
func repairMentionsIn(t *testing.T, path, file string) []foundRepairMention {
	t.Helper()
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, path, source, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	var mentions []foundRepairMention
	for _, group := range parsed.Comments {
		mentions = append(mentions, commentRepairMentions(fset, parsed, file, group)...)
	}
	ast.Inspect(parsed, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		value, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Fatalf("unquote the string at %s:%d: %v", file, fset.Position(literal.Pos()).Line, err)
		}
		for range repairMentionPhrase.FindAllStringIndex(value, -1) {
			mentions = append(mentions, foundRepairMention{
				key:  repairMentionKey{file: file, function: enclosingDeclaration(parsed, literal.Pos()), sentence: value},
				line: fset.Position(literal.Pos()).Line,
			})
		}
		return true
	})

	// Both searches as the lines read them, against what the keying found on each line.
	searched := map[[2]int]int{}
	for index, line := range strings.Split(string(source), "\n") {
		if n := len(repairMentionPhrase.FindAllStringIndex(line, -1)); n > 0 {
			searched[[2]int{index + 1, 0}] += n
		}
	}
	for _, match := range repairMentionWrap.FindAllIndex(source, -1) {
		searched[[2]int{1 + strings.Count(string(source[:match[0]]), "\n"), 1}]++
	}
	keyed := map[[2]int]int{}
	for _, mention := range mentions {
		wrapped := 0
		if mention.key.wrapped {
			wrapped = 1
		}
		keyed[[2]int{mention.line, wrapped}]++
	}
	for at, n := range searched {
		if keyed[at] < n {
			how := "on one line"
			if at[1] == 1 {
				how = "wrapped across a // line break"
			}
			t.Errorf("%s:%d holds %d mention(s) %s, and the comments and strings the keying reads hold %d there", file, at[0], n, how, keyed[at])
		}
	}
	return mentions
}

// commentRepairMentions is every mention in group: the phrase in the group's lines joined by one
// space, each line with its comment marker and its surrounding white space taken off, so a phrase
// broken across two // lines is found as one, and marked wrapped.
func commentRepairMentions(fset *token.FileSet, parsed *ast.File, file string, group *ast.CommentGroup) []foundRepairMention {
	var lines []string
	var lineNumbers []int
	for _, comment := range group.List {
		first := fset.Position(comment.Slash).Line
		text := comment.Text
		if rest, ok := strings.CutPrefix(text, "//"); ok {
			lines = append(lines, strings.TrimSpace(rest))
			lineNumbers = append(lineNumbers, first)
			continue
		}
		text = strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/")
		for index, line := range strings.Split(text, "\n") {
			lines = append(lines, strings.TrimSpace(line))
			lineNumbers = append(lineNumbers, first+index)
		}
	}
	// starts[i] is where line i begins in joined.
	starts := make([]int, len(lines))
	var joined strings.Builder
	for index, line := range lines {
		if index > 0 {
			joined.WriteByte(' ')
		}
		starts[index] = joined.Len()
		joined.WriteString(line)
	}
	text := joined.String()
	lineAt := func(offset int) int {
		index, _ := slices.BinarySearch(starts, offset+1)
		return index - 1
	}
	var mentions []foundRepairMention
	for _, match := range repairMentionPhrase.FindAllStringIndex(text, -1) {
		first, last := lineAt(match[0]), lineAt(match[1]-1)
		mentions = append(mentions, foundRepairMention{
			key: repairMentionKey{
				file:     file,
				function: enclosingDeclaration(parsed, group.Pos()),
				sentence: sentenceAround(text, match[0], match[1]),
				wrapped:  first != last,
			},
			line: lineNumbers[first],
		})
	}
	return mentions
}

// sentenceAround is the sentence of text that holds text[from:to]: from just after the last period
// and space before it to the first period followed by a space, or the end, after it, with its runs
// of white space made one space.
func sentenceAround(text string, from, to int) string {
	start := strings.LastIndex(text[:from], ". ")
	if start < 0 {
		start = 0
	} else {
		start += 2
	}
	end := len(text)
	if stop := strings.Index(text[to:], ". "); stop >= 0 {
		end = to + stop + 1
	}
	return strings.Join(strings.Fields(text[start:end]), " ")
}

// enclosingDeclaration names the top-level declaration of parsed that holds pos, its doc comment
// included: a function, Type.Method for a method, the name of a type, const or var, and Type.Field
// for a field of a struct type (Type.Method for a method of an interface type). The doc comment of
// a declaration of one type, const or var names that one. A position outside every declaration,
// and one in a group of several that none of them holds, is named by nothing.
func enclosingDeclaration(parsed *ast.File, pos token.Pos) string {
	at := sourcePosition{pos}
	for _, declared := range parsed.Decls {
		switch decl := declared.(type) {
		case *ast.FuncDecl:
			if !at.in(decl) && !at.inComment(decl.Doc) {
				continue
			}
			if decl.Recv == nil || len(decl.Recv.List) == 0 {
				return decl.Name.Name
			}
			return receiverTypeName(decl.Recv.List[0].Type) + "." + decl.Name.Name
		case *ast.GenDecl:
			if !at.in(decl) && !at.inComment(decl.Doc) {
				continue
			}
			for _, spec := range decl.Specs {
				if name := specDeclaration(spec, at); name != "" {
					return name
				}
			}
			if len(decl.Specs) == 1 {
				return specName(decl.Specs[0])
			}
			return ""
		}
	}
	return ""
}

// sourcePosition is a position of a parsed file, and which nodes and comments hold it.
type sourcePosition struct{ pos token.Pos }

func (p sourcePosition) in(node ast.Node) bool { return node.Pos() <= p.pos && p.pos < node.End() }

func (p sourcePosition) inComment(group *ast.CommentGroup) bool { return group != nil && p.in(group) }

// specDeclaration names spec when it holds at, its doc and line comments included, and is empty
// otherwise.
func specDeclaration(spec ast.Spec, at sourcePosition) string {
	switch s := spec.(type) {
	case *ast.ValueSpec:
		if at.in(s) || at.inComment(s.Doc) || at.inComment(s.Comment) {
			return s.Names[0].Name
		}
	case *ast.TypeSpec:
		if !at.in(s) && !at.inComment(s.Doc) && !at.inComment(s.Comment) {
			return ""
		}
		var fields *ast.FieldList
		switch typ := s.Type.(type) {
		case *ast.StructType:
			fields = typ.Fields
		case *ast.InterfaceType:
			fields = typ.Methods
		}
		if fields != nil {
			for _, field := range fields.List {
				if at.in(field) || at.inComment(field.Doc) || at.inComment(field.Comment) {
					if len(field.Names) > 0 {
						return s.Name.Name + "." + field.Names[0].Name
					}
					return s.Name.Name + "." + receiverTypeName(field.Type)
				}
			}
		}
		return s.Name.Name
	}
	return ""
}

// specName is the name spec declares: a type's, or the first of a const or var spec's names.
func specName(spec ast.Spec) string {
	switch s := spec.(type) {
	case *ast.ValueSpec:
		return s.Names[0].Name
	case *ast.TypeSpec:
		return s.Name.Name
	}
	return ""
}

// receiverTypeName is the name of the type expr names, with a pointer and type arguments taken
// off.
func receiverTypeName(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.SelectorExpr:
			return e.Sel.Name
		case *ast.Ident:
			return e.Name
		default:
			return fmt.Sprintf("%T", expr)
		}
	}
}

// sortedRepairMentionKeys is the keys of keyed in a stable order, for messages that read the same
// at each run.
func sortedRepairMentionKeys[V any](keyed map[repairMentionKey]V) []repairMentionKey {
	keys := make([]repairMentionKey, 0, len(keyed))
	for key := range keyed {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b repairMentionKey) int { return strings.Compare(a.String(), b.String()) })
	return keys
}
