package apicode

import (
	"embed"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire"
)

// declarationFiles are the files that declare codes, which ProblemTypes reads each code's doc
// comment from: the binary carries them, so it reads no checkout.
//
//go:embed codes.go *_code.go
var declarationFiles embed.FS

// ProblemType is the entry of one name /api/v2 answers on the docs site's page of problem types,
// the entry the type of a refusal under that name names (dispatchwire.ProblemType). Every field is
// a string, as the page's generator reads them: Status is "*" for the code whose status is the
// call's (StatusFromCall).
type ProblemType struct {
	Code    string `json:"code"`
	Status  string `json:"status"`
	Title   string `json:"title"`
	Type    string `json:"type"`
	Meaning string `json:"meaning"`
}

// ProblemTypes is the entry of each name /api/v2 answers, sorted by name, given the (condition,
// code) pairs the /api/v2 rows declare. An entry's meaning is the meaning of each code of its name
// in turn (docMeaning), each sentence once, then one sentence that names the conditions the pairs
// declare for those codes. The code /api/v1 answers under the same name comes first: the others
// are cases of it, as DocSchemaInternal is of INTERNAL, whose entry every /api/v2 500 names.
func ProblemTypes(refusals []Refusal) ([]ProblemType, error) {
	meanings, err := codeMeanings()
	if err != nil {
		return nil, err
	}
	conditions := map[string][]string{}
	for _, refusal := range refusals {
		name := refusal.Code.Name()
		if !slices.Contains(conditions[name], refusal.Condition.name) {
			conditions[name] = append(conditions[name], refusal.Condition.name)
		}
	}
	codes := map[string][]Code{}
	var names []string
	for _, code := range All() {
		if !code.InV2() {
			continue
		}
		if _, named := codes[code.Name()]; !named {
			names = append(names, code.Name())
		}
		if code.V1Name() == code.Name() {
			codes[code.Name()] = slices.Insert(codes[code.Name()], 0, code)
		} else {
			codes[code.Name()] = append(codes[code.Name()], code)
		}
	}
	slices.Sort(names)
	items := make([]ProblemType, len(names))
	for index, name := range names {
		first := codes[name][0]
		status := strconv.Itoa(first.Status())
		if first.StatusFromCall() {
			status = "*"
		}
		parts := make([]string, 0, len(codes[name])+1)
		for _, code := range codes[name] {
			parts = append(parts, meanings[code])
		}
		if declared := conditions[name]; len(declared) > 0 {
			slices.Sort(declared)
			parts = append(parts, "Routes answer it for: "+strings.Join(declared, "; ")+".")
		}
		items[index] = ProblemType{
			Code: name, Status: status, Title: first.Title(), Type: dispatchwire.ProblemType(name),
			Meaning: joinSentences(parts),
		}
	}
	return items, nil
}

// codeMeanings is the meaning the doc comment of each declared code gives it (docMeaning), read
// at the declaration declare recorded.
func codeMeanings() (map[Code]string, error) {
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	meanings := make(map[Code]string, len(all))
	for index, code := range all {
		at := sites[index]
		file, parsed := files[at.file]
		if !parsed {
			src, err := declarationFiles.ReadFile(at.file)
			if err != nil {
				return nil, fmt.Errorf("%s is declared in %s, which apicode does not embed: %w", code, at.file, err)
			}
			if file, err = parser.ParseFile(fset, at.file, src, parser.ParseComments); err != nil {
				return nil, err
			}
			files[at.file] = file
		}
		ident, doc, found := declarationAt(fset, file, at.line)
		if !found {
			return nil, fmt.Errorf("%s is declared at %s:%d, where no package-level var of one name is", code, at.file, at.line)
		}
		meanings[code] = docMeaning(doc, ident)
	}
	return meanings, nil
}

// declarationAt is the name and the doc comment of the package-level var of one name that spans
// line of file: the spec's own comment in a var group, and the declaration's for a var declared
// alone, since a group's comment is the whole group's.
func declarationAt(fset *token.FileSet, file *ast.File, line int) (ident string, doc *ast.CommentGroup, found bool) {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			if line < fset.Position(value.Pos()).Line || fset.Position(value.End()).Line < line {
				continue
			}
			if len(value.Names) != 1 {
				return "", nil, false
			}
			doc = value.Doc
			if !gen.Lparen.IsValid() {
				doc = gen.Doc
			}
			return value.Names[0].Name, doc, true
		}
	}
	return "", nil, false
}

// docMeaning is the meaning doc gives the code declared as ident: from the first sentence that
// begins with ident to the end of its paragraph, its lines joined, or "" where no sentence begins
// with it. What comes before that sentence describes a run of codes, not this one, as a comment
// above the first code of a run does, and a later paragraph holds what a reader of the source
// needs and a client does not, such as why InternalError is not named Internal.
func docMeaning(doc *ast.CommentGroup, ident string) string {
	for paragraph := range strings.SplitSeq(doc.Text(), "\n\n") {
		text := strings.Join(strings.Fields(paragraph), " ")
		for _, start := range sentenceStarts(text) {
			rest, begins := strings.CutPrefix(text[start:], ident)
			if begins && (rest == "" || !isIdentifierByte(rest[0])) {
				return text[start:]
			}
		}
	}
	return ""
}

// sentenceStarts is the index of each sentence of text, whose words are each one space apart: a
// sentence ends at a full stop, a question mark or an exclamation mark before a space.
func sentenceStarts(text string) []int {
	if text == "" {
		return nil
	}
	starts := []int{0}
	for index := 0; index+1 < len(text); index++ {
		if strings.IndexByte(".?!", text[index]) >= 0 && text[index+1] == ' ' {
			starts = append(starts, index+2)
		}
	}
	return starts
}

// sentences is each sentence of text (sentenceStarts).
func sentences(text string) []string {
	text = strings.Join(strings.Fields(text), " ")
	starts := sentenceStarts(text)
	found := make([]string, len(starts))
	for index, start := range starts {
		end := len(text)
		if index+1 < len(starts) {
			end = starts[index+1] - 1
		}
		found[index] = text[start:end]
	}
	return found
}

// joinSentences is the sentences of meanings in turn, each once.
func joinSentences(meanings []string) string {
	var joined []string
	for _, meaning := range meanings {
		for _, sentence := range sentences(meaning) {
			if !slices.Contains(joined, sentence) {
				joined = append(joined, sentence)
			}
		}
	}
	return strings.Join(joined, " ")
}

func isIdentifierByte(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}
