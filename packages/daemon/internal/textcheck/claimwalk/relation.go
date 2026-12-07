package claimwalk

import (
	"errors"
	"slices"
	"strings"
	"sync"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"github.com/pganalyze/pg_query_go/v6/parser"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// tableRelation reads texts for the uses of one table through PostgreSQL's
// scanner and parser, by the two rules of the package documentation:
// readsTable for a text a send can carry, namesRelation for the unread-use
// audit. It keeps each answer by its text.
type tableRelation struct {
	table string
	reads map[string]tableRead
	named map[string]bool
}

// tableRead is readsTable's answer for one text.
type tableRead struct {
	reads bool
	err   error
}

func newTableRelation(table string) *tableRelation {
	return &tableRelation{table: table, reads: map[string]tableRead{}, named: map[string]bool{}}
}

// libpgQuery makes the walk's calls of libpg_query one at a time:
// pg_query_scan and pg_query_parse each point the process's standard error
// at a pipe of their own until they return, so two calls at once can leave
// it at a pipe one of them has closed.
var libpgQuery sync.Mutex

// relationWords are the tokens after which namesRelation counts a token that
// names the table: FROM, JOIN, UPDATE, INTO, USING, TABLE, ONLY, TRUNCATE,
// COPY, LOCK, ANALYZE in both spellings, VACUUM and a comma.
var relationWords = []pg_query.Token{
	pg_query.Token_FROM, pg_query.Token_JOIN, pg_query.Token_UPDATE, pg_query.Token_INTO,
	pg_query.Token_USING, pg_query.Token_TABLE, pg_query.Token_ONLY, pg_query.Token_TRUNCATE,
	pg_query.Token_COPY, pg_query.Token_LOCK_P, pg_query.Token_ANALYZE, pg_query.Token_ANALYSE,
	pg_query.Token_VACUUM, pg_query.Token_ASCII_44,
}

// nameLimit is the most bytes of a name PostgreSQL keeps (NAMEDATALEN - 1):
// it truncates a longer one.
const nameLimit = 63

// placeholderReading is what the scanner reads for a placeholder: a numeric
// literal set apart by spaces.
const placeholderReading = " 0 "

// readsTable says whether text, a text a send can carry, can read the table.
// Where the parser reads text as whole SQL (wholeSQL), its parse tree
// decides: text reads the table where the tree holds a relation of it
// (holdsRelation). Any other text reads the table where, in a reading of it
// (readings), the scanner gives a token that names the table (namesTable),
// and it is an error where the scanner refuses a reading. A text that cannot
// hold such a token (mayName) is neither parsed nor scanned: a relation of
// the table is such a token too.
func (r *tableRelation) readsTable(text string) (bool, error) {
	if !mayName(text, r.table) {
		return false, nil
	}
	if answer, ok := r.reads[text]; ok {
		return answer.reads, answer.err
	}
	var answer tableRead
	if tree, whole := wholeSQL(text); whole {
		answer.reads = holdsRelation(tree.ProtoReflect(), r.table)
	} else {
		for _, reading := range readings(text) {
			tokens, err := scan(reading)
			if err != nil {
				answer = tableRead{err: err}
				break
			}
			answer.reads = answer.reads || slices.ContainsFunc(tokens, func(token *pg_query.ScanToken) bool {
				return namesTable(reading, token, r.table)
			})
		}
	}
	r.reads[text] = answer
	return answer.reads, answer.err
}

// wholeSQL gives the parse tree of text where the parser reads text, as
// written, as whole SQL with no error: where text holds no part the walk
// could not read (Unread), whose SQL the walk does not know, and no NUL
// byte, at which libpg_query, reading a C string, would stop.
func wholeSQL(text string) (*pg_query.ParseResult, bool) {
	if strings.IndexByte(text, 0) >= 0 || Unread.MatchString(text) {
		return nil, false
	}
	tree, err := parse(text)
	return tree, err == nil
}

// namesRelation says whether text, a constant of the input or a text the
// unread-use audit reads from constants, names the table as a relation:
// whether, in a reading of it (readings), the scanner gives a token that
// names the table right after a relation word (afterRelationWord), or the
// parser reads the reading as whole SQL whose tree holds a relation of the
// table (parsedRelation).
func (r *tableRelation) namesRelation(text string) bool {
	if !mayName(text, r.table) {
		return false
	}
	if named, ok := r.named[text]; ok {
		return named
	}
	named := false
	for _, reading := range readings(text) {
		if r.afterRelationWord(reading) || r.parsedRelation(reading) {
			named = true
			break
		}
	}
	r.named[text] = named
	return named
}

// afterRelationWord says whether the scanner gives, in reading, a token that
// names the table right after a relation word (relationWords), comments
// aside, a schema, or a catalog and a schema, before the name aside, and a
// parenthesis after ONLY aside. Where the scanner refuses reading, it reads
// the text before the refused token and the text after that token's first
// byte, each alone: a constant can be a fragment that opens or closes a
// string literal, a quoted name or a comment that another fragment ends.
func (r *tableRelation) afterRelationWord(reading string) bool {
	if !mayName(reading, r.table) {
		return false
	}
	scanned, err := scan(reading)
	if err != nil {
		at := errorOffset(reading, err)
		return r.afterRelationWord(reading[:at]) || r.afterRelationWord(reading[at+1:])
	}
	tokens := slices.DeleteFunc(scanned, func(token *pg_query.ScanToken) bool {
		return token.GetToken() == pg_query.Token_SQL_COMMENT || token.GetToken() == pg_query.Token_C_COMMENT
	})
	for i, token := range tokens {
		if !namesTable(reading, token, r.table) {
			continue
		}
		before := i - 1
		for before >= 1 && tokens[before].GetToken() == pg_query.Token_ASCII_46 && isName(tokens[before-1]) {
			before -= 2
		}
		if before >= 1 && tokens[before].GetToken() == pg_query.Token_ASCII_40 && tokens[before-1].GetToken() == pg_query.Token_ONLY {
			before--
		}
		if before >= 0 && slices.Contains(relationWords, tokens[before].GetToken()) {
			return true
		}
	}
	return false
}

// parsedRelation says whether the parser reads reading as whole SQL, with no
// error, whose tree holds a RangeVar whose name is the table's: a relation of
// a FROM list, of a GRANT or of a CREATE INDEX among them, whatever word
// comes before it.
func (r *tableRelation) parsedRelation(reading string) bool {
	tree, err := parse(reading)
	return err == nil && holdsRelation(tree.ProtoReflect(), r.table)
}

// holdsRelation says whether message, a node of a parse tree, or a message
// under it, is a RangeVar whose relname, the name as the parser folds it, is
// table, whatever its schema. It walks each set field of message kind and
// each element of a list of messages, and so every node of the tree: pg_query
// writes each member of a Node as a Node whose one set oneof arm holds the
// member.
func holdsRelation(message protoreflect.Message, table string) bool {
	if relation, ok := message.Interface().(*pg_query.RangeVar); ok && relation.GetRelname() == table {
		return true
	}
	found := false
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Kind() != protoreflect.MessageKind, field.IsMap():
		case field.IsList():
			list := value.List()
			for i := 0; i < list.Len() && !found; i++ {
				found = holdsRelation(list.Get(i).Message(), table)
			}
		default:
			found = holdsRelation(value.Message(), table)
		}
		return !found
	})
	return found
}

// scan gives the tokens PostgreSQL's scanner reads in reading.
func scan(reading string) ([]*pg_query.ScanToken, error) {
	libpgQuery.Lock()
	defer libpgQuery.Unlock()
	result, err := pg_query.Scan(reading)
	if err != nil {
		return nil, err
	}
	return result.GetTokens(), nil
}

// parse gives the parse tree PostgreSQL's parser reads in reading.
func parse(reading string) (*pg_query.ParseResult, error) {
	libpgQuery.Lock()
	defer libpgQuery.Unlock()
	return pg_query.Parse(reading)
}

// errorOffset is the byte of reading, a text the scanner refused with err,
// at which err places the refusal: libpg_query counts the characters before
// it, plus one, by the lengths their UTF-8 lead bytes give. It is reading's
// first byte where err gives no place, and its last where err places the
// refusal at its end.
func errorOffset(reading string, err error) int {
	offset := 0
	var refusal *parser.Error
	if errors.As(err, &refusal) {
		for characters := 1; characters < refusal.Cursorpos && offset < len(reading); characters++ {
			offset += utf8LeadLength(reading[offset])
		}
	}
	return min(offset, len(reading)-1)
}

// utf8LeadLength is the length of the character whose first byte is lead,
// as PostgreSQL's pg_utf_mblen reads it: 1 for a byte that leads no
// multi-byte character.
func utf8LeadLength(lead byte) int {
	switch {
	case lead&0xe0 == 0xc0:
		return 2
	case lead&0xf0 == 0xe0:
		return 3
	case lead&0xf8 == 0xf0:
		return 4
	}
	return 1
}

// readings gives the texts the scanner reads for text: text with each
// placeholder (Unread) replaced by placeholderReading, and, where that
// differs, text as written, since braces of SQL's own, in a string literal
// for one, match Unread too. A NUL byte is a space in each: libpg_query reads
// a C string, which ends at it, and PostgreSQL reads a statement's text no
// further than it.
func readings(text string) []string {
	text = strings.ReplaceAll(text, "\x00", " ")
	if strings.IndexByte(text, '{') < 0 {
		return []string{text}
	}
	replaced := Unread.ReplaceAllLiteralString(text, placeholderReading)
	if replaced == text {
		return []string{text}
	}
	return []string{replaced, text}
}

// mayName says whether text can hold a token that names table (namesTable):
// whether its bytes hold table's name, each ASCII letter in either case, or
// the opening of a Unicode-escaped quoted name, u&" in either case.
func mayName(text, table string) bool {
	return holdsFolded(text, table) || holdsFolded(text, `u&"`)
}

// holdsFolded says whether text holds name, each ASCII letter of either in
// either case.
func holdsFolded(text, name string) bool {
	for start := 0; start+len(name) <= len(text); start++ {
		matched := true
		for i := range len(name) {
			if lowerASCII(text[start+i]) != lowerASCII(name[i]) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// namesTable says whether token, of reading, can name table: an identifier
// or a key word whose name is table's, or is a name longer than PostgreSQL
// keeps that begins with table's (nameLimit), or a Unicode-escaped quoted
// name (U&"..."), whose escapes the walk does not decode. A quoted name is
// its text without its quotes, each doubled quote one, in its own case; any
// other is its text with each ASCII capital letter small, as PostgreSQL
// folds a name in UTF-8.
func namesTable(reading string, token *pg_query.ScanToken, table string) bool {
	if token.GetToken() == pg_query.Token_UIDENT {
		return true
	}
	start, end := int(token.GetStart()), int(token.GetEnd())
	if !isName(token) || start < 0 || start > end || end > len(reading) {
		return false
	}
	spelled := reading[start:end]
	if token.GetToken() == pg_query.Token_IDENT && len(spelled) >= 2 && spelled[0] == '"' {
		name := strings.ReplaceAll(spelled[1:len(spelled)-1], `""`, `"`)
		return name == table || len(name) > nameLimit && strings.HasPrefix(name, table)
	}
	return len(spelled) == len(table) && foldsTo(spelled, table) ||
		len(spelled) > nameLimit && len(spelled) >= len(table) && foldsTo(spelled[:len(table)], table)
}

// isName says whether token is an identifier, quoted or not, or a key word.
func isName(token *pg_query.ScanToken) bool {
	return token.GetToken() == pg_query.Token_IDENT || token.GetToken() == pg_query.Token_UIDENT ||
		token.GetKeywordKind() != pg_query.KeywordKind_NO_KEYWORD
}

// foldsTo says whether spelled, an unquoted name, is name once each of its
// ASCII capital letters is small.
func foldsTo(spelled, name string) bool {
	if len(spelled) != len(name) {
		return false
	}
	for i := range len(spelled) {
		if lowerASCII(spelled[i]) != name[i] {
			return false
		}
	}
	return true
}

func lowerASCII(b byte) byte {
	if 'A' <= b && b <= 'Z' {
		return b + 'a' - 'A'
	}
	return b
}
