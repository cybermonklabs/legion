package claimwalk

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// tableRelation reads texts for the uses of one table through PostgreSQL's
// scanner and parser, by the two rules of the package documentation:
// readsTable for a text a send can carry, namesRelation for the unread-use
// audit. It keeps each answer by its text, and reads libpg_query's answers
// through readings, which every relation of one walk shares.
type tableRelation struct {
	table    string
	reads    map[string]tableRead
	inner    map[string]bool
	named    map[string]bool
	readings *libpgReadings
}

// tableRead is readsTable's answer for one text.
type tableRead struct {
	reads bool
	err   error
}

func newTableRelation(table string, readings *libpgReadings) *tableRelation {
	return &tableRelation{table: table, reads: map[string]tableRead{}, inner: map[string]bool{}, named: map[string]bool{}, readings: readings}
}

// libpgReadings keeps libpg_query's answer for each text the relations of one
// walk read: the scanner's tokens, and what the walk reads of the parser's
// tree (parsedReading). The walk of many tables (walkTablesSSA) judges each
// text once for each table, and libpg_query answers a text the same way each
// time, so the walk scans and parses each text once.
type libpgReadings struct {
	scanned map[string]scannedReading
	parsed  map[string]*parsedReading
}

// scannedReading is the scanner's answer for one text.
type scannedReading struct {
	tokens []*pg_query.ScanToken
	err    error
}

// parsedReading is what the walk reads of the parser's answer for one text:
// its refusal, the name of each RangeVar of the tree as the parser folds it,
// whatever its schema, whether a DO statement stands anywhere in it, and the
// string constant of a text that is one SELECT of one target that is that
// constant (literalNames).
type parsedReading struct {
	err         error
	relations   map[string]bool
	do          bool
	constant    string
	hasConstant bool
}

func newLibpgReadings() *libpgReadings {
	return &libpgReadings{scanned: map[string]scannedReading{}, parsed: map[string]*parsedReading{}}
}

// scan is the scanner's answer for reading. Each call gets its own slice of
// the tokens: afterRelationWord deletes the comments from the one it gets.
func (l *libpgReadings) scan(reading string) ([]*pg_query.ScanToken, error) {
	answer, ok := l.scanned[reading]
	if !ok {
		answer.tokens, answer.err = scan(reading)
		l.scanned[reading] = answer
	}
	return slices.Clone(answer.tokens), answer.err
}

// parse is what the walk reads of the parser's answer for reading. It visits
// each node of the tree once (holdsMessage), whichever tables ask.
func (l *libpgReadings) parse(reading string) *parsedReading {
	if answer, ok := l.parsed[reading]; ok {
		return answer
	}
	answer := &parsedReading{relations: map[string]bool{}}
	l.parsed[reading] = answer
	tree, err := parse(reading)
	if err != nil {
		answer.err = err
		return answer
	}
	holdsMessage(tree.ProtoReflect(), func(message protoreflect.Message) bool {
		switch node := message.Interface().(type) {
		case *pg_query.RangeVar:
			answer.relations[node.GetRelname()] = true
		case *pg_query.DoStmt:
			answer.do = true
		}
		return false
	})
	if statements := tree.GetStmts(); len(statements) == 1 {
		targets := statements[0].GetStmt().GetSelectStmt().GetTargetList()
		if len(targets) == 1 {
			if value := targets[0].GetResTarget().GetVal().GetAConst().GetSval(); value != nil {
				answer.constant, answer.hasConstant = value.GetSval(), true
			}
		}
	}
	return answer
}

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

// placeholderReading is what the reading of a text (readingOf) holds for each
// span the walk marked (markSpan): a numeric literal set apart by spaces.
const placeholderReading = " 0 "

// The marks the walk writes around each span it inserts into a text for a
// value it could not read (markSpan), characters of Unicode's private use
// area: spanOpen opens a span whose value cannot start with '-' (an unsigned
// integer or a boolean), signedSpanOpen one whose value can (a signed
// integer), and spanClose closes either. The source cannot write them
// (sourceConstantSSA), so every mark in a text is the walk's own.
const (
	spanOpen       = "\ue000"
	spanClose      = "\ue001"
	signedSpanOpen = "\ue002"
	spanOpens      = spanOpen + signedSpanOpen
	reservedMarks  = spanOpens + spanClose
)

// markSpan is the span the walk writes into a text for label, the part it
// could not read: label between signedSpanOpen, where the value can start
// with '-', or spanOpen, where it cannot, and spanClose.
func markSpan(label string, signed bool) string {
	if signed {
		return signedSpanOpen + label + spanClose
	}
	return spanOpen + label + spanClose
}

// holdsSpan says whether text holds a span the walk marked (markSpan).
func holdsSpan(text string) bool {
	return strings.ContainsAny(text, spanOpens)
}

// renderMarks writes each mark as the brace that the walk shows for it.
var renderMarks = strings.NewReplacer(spanOpen, "{", signedSpanOpen, "{", spanClose, "}")

// rendered is text as the walk shows it (Statement.Text, a refusal): each
// span the walk marked as its label in braces ({limit}, {strconv.Itoa()}),
// which Unread matches.
func rendered(text string) string {
	if !strings.ContainsAny(text, reservedMarks) {
		return text
	}
	return renderMarks.Replace(text)
}

// readingOf is the one text that the parser and the scanner read for text:
// the text the server reads, with each span the walk marked, and only those,
// replaced by placeholderReading. Braces of SQL's own are read as written. A
// NUL byte is a space: libpg_query reads a C string, which ends at it, and
// PostgreSQL reads a statement's text no further than it.
func readingOf(text string) string {
	text = strings.ReplaceAll(text, "\x00", " ")
	if !holdsSpan(text) {
		return text
	}
	var reading strings.Builder
	for {
		open := strings.IndexAny(text, spanOpens)
		if open < 0 {
			break
		}
		end := strings.Index(text[open:], spanClose)
		if end < 0 {
			break
		}
		reading.WriteString(text[:open])
		reading.WriteString(placeholderReading)
		text = text[open+end+len(spanClose):]
	}
	reading.WriteString(text)
	return reading.String()
}

// errNoWholeSQL refuses a text whose reading (readingOf) PostgreSQL's parser
// does not read as whole SQL: the walk judges a text a send can carry by its
// parse tree alone.
var errNoWholeSQL = errors.New("a text that PostgreSQL's parser does not read as whole SQL")

// errSignedSpanAfterMinus refuses a text in which a span whose value can
// start with '-' (signedSpanOpen) comes right after '-': the server reads
// "--" there, a line comment, where the reading holds a number.
var errSignedSpanAfterMinus = errors.New("a text in which a value the walk could not read, which can start with '-', comes right after '-', where the two make a comment")

// errDOStatement refuses SQL whose DO body can construct and execute text
// that no string constant names.
var errDOStatement = errors.New("a DO statement whose body can build and execute SQL the walk cannot read from constants")

// readsTable judges text, which a send or a driver field can carry, by the
// parse tree of its reading (readingOf), which pg_query_go's Parse must read
// as whole SQL with no error, or text refuses (errNoWholeSQL): the walk reads
// no outer text by its tokens, so a spelling that the server reads and the
// bundled parser refuses, a literal continued across a comment or an escaped
// name where a relation stands among them, cannot hide the table. A span
// whose value can start with '-' right after '-' refuses
// (errSignedSpanAfterMinus). A DO statement anywhere in the tree refuses
// (errDOStatement), since its body can build and execute SQL that no
// constant names. Otherwise text reads the table where the tree holds its
// relation (parsedReading), or where a string constant of the reading,
// decoded, reads it as an inner string (readsString).
func (r *tableRelation) readsTable(text string) (bool, error) {
	if answer, ok := r.reads[text]; ok {
		return answer.reads, answer.err
	}
	answer := r.judgeTable(text)
	r.reads[text] = answer
	return answer.reads, answer.err
}

// judgeTable is readsTable's answer for text.
func (r *tableRelation) judgeTable(text string) tableRead {
	if strings.Contains(text, "-"+signedSpanOpen) {
		return tableRead{err: fmt.Errorf("%w: %q", errSignedSpanAfterMinus, rendered(text))}
	}
	reading := readingOf(text)
	tree := r.readings.parse(reading)
	err := tree.err
	var tokens []*pg_query.ScanToken
	// A string constant can read the table only where the reading may name
	// it or holds a quote, which a nested literal needs.
	if err == nil && (mayName(reading, r.table) || strings.Contains(reading, "'")) {
		tokens, err = r.readings.scan(reading)
	}
	switch {
	case err != nil:
		return tableRead{err: fmt.Errorf("%w (%v): %q", errNoWholeSQL, err, rendered(text))}
	case tree.do:
		return tableRead{err: errDOStatement}
	}
	return tableRead{reads: tree.relations[r.table] || r.stringNames(reading, tokens, r.readsString)}
}

// readsString judges a decoded string by its name tokens and its own string
// constants, even if it parses as SQL. The string is a constant of a text's
// reading (readingOf), so it is read as it stands. A relation's name is such
// a token too. Inner strings need not be SQL: a scanner refusal counts only
// where the text may name the table, and never refuses the send. A string
// that the parser does not read as whole SQL also names the table where it
// holds a single quote: its tokens can split a literal that the server reads
// whole, a piece continued across a comment for one, which PostgreSQL 18
// joins and the bundled parser refuses.
func (r *tableRelation) readsString(text string) bool {
	if reads, ok := r.inner[text]; ok {
		return reads
	}
	reads := false
	quoted := strings.Contains(text, "'")
	if mayName(text, r.table) || quoted {
		tokens, err := r.readings.scan(text)
		if err != nil {
			reads = mayName(text, r.table)
		} else {
			reads = r.stringNames(text, tokens, r.readsString) ||
				slices.ContainsFunc(tokens, func(token *pg_query.ScanToken) bool {
					return namesTable(text, token, r.table)
				})
		}
		if !reads && quoted {
			reads = r.readings.parse(text).err != nil
		}
	}
	r.inner[text] = reads
	return reads
}

// stringNames reads each string constant of tokens, of reading, with names,
// decoded (literalNames). A Unicode-escaped string and UESCAPE, whose escapes
// the walk does not decode, count as naming.
func (r *tableRelation) stringNames(reading string, tokens []*pg_query.ScanToken, names func(string) bool) bool {
	for _, token := range tokens {
		switch token.GetToken() {
		case pg_query.Token_USCONST, pg_query.Token_UESCAPE:
			return true
		case pg_query.Token_SCONST:
			start, end := int(token.GetStart()), int(token.GetEnd())
			if 0 <= start && start < end && end <= len(reading) && r.literalNames(reading[start:end], names) {
				return true
			}
		}
	}
	return false
}

// literalNames decodes one string literal before reading it with names.
// Where parsing fails, its text between delimiters is a superset. Escaped
// strings count conservatively without decoding an escape character.
func (r *tableRelation) literalNames(source string, names func(string) bool) bool {
	if lowerASCII(source[0]) == 'e' {
		if strings.Contains(source, `\`) {
			return true
		}
		source = source[1:]
	}
	if literal := r.readings.parse("select " + source); literal.hasConstant {
		return names(literal.constant)
	}
	if source[0] == '$' {
		if end := strings.IndexByte(source[1:], '$'); end >= 0 {
			delimiter := end + 2
			if len(source) >= 2*delimiter {
				return names(source[delimiter : len(source)-delimiter])
			}
		}
	}
	if opening := strings.IndexByte(source, '\''); opening >= 0 && opening < len(source)-1 {
		return names(source[opening+1 : len(source)-1])
	}
	return names(source)
}

// namesRelation judges unread constants by relation words or parsed
// relations in their reading (readingOf), and reads each string constant
// recursively by that same rule.
func (r *tableRelation) namesRelation(text string) bool {
	if !mayName(text, r.table) && !strings.Contains(text, "'") {
		return false
	}
	if named, ok := r.named[text]; ok {
		return named
	}
	reading := readingOf(text)
	named := r.afterRelationWord(reading) || r.parsedRelation(reading)
	r.named[text] = named
	return named
}

// namesRelationInConstant is namesRelation for a string constant of the
// source, which the audit reads as written: one that holds a mark
// (reservedMarks), which only the walk writes, counts as naming the table,
// since its reading would replace a span the source wrote.
func (r *tableRelation) namesRelationInConstant(text string) bool {
	return strings.ContainsAny(text, reservedMarks) || r.namesRelation(text)
}

// afterRelationWord says whether the scanner gives, in reading, a token that
// names the table right after a relation word (relationWords), comments
// aside, a schema, or a catalog and a schema, before the name aside, and a
// parenthesis after ONLY aside. It also reads string constants recursively
// by namesRelation. Where the scanner refuses reading, an E string with a
// backslash still counts conservatively: splitting at the refusal could
// separate its prefix from a continued piece's escape. Otherwise it reads
// the text before the refused token and the text after that token's first
// byte, each alone: a constant can be a fragment that opens or closes a
// string literal, a quoted name or a comment that another fragment ends.
func (r *tableRelation) afterRelationWord(reading string) bool {
	if !mayName(reading, r.table) && !strings.Contains(reading, "'") {
		return false
	}
	scanned, err := r.readings.scan(reading)
	if err != nil {
		if holdsFolded(reading, "e'") && strings.Contains(reading, `\`) {
			return true
		}
		at := errorOffset(reading, err)
		return r.afterRelationWord(reading[:at]) || r.afterRelationWord(reading[at+1:])
	}
	tokens := slices.DeleteFunc(scanned, func(token *pg_query.ScanToken) bool {
		return token.GetToken() == pg_query.Token_SQL_COMMENT || token.GetToken() == pg_query.Token_C_COMMENT
	})
	if r.continuedStringNames(reading, tokens, r.namesRelation) {
		return true
	}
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

// continuedStringNames is stringNames for the unread-use audit, over tokens
// with no comment among them: adjacent single-quoted tokens, which only
// whitespace or comments parted in reading, are joined first, a superset of
// PostgreSQL's newline continuations, even where the bundled parser rejects
// them. An initial E prefix applies to every piece, so a later piece's
// backslash still counts as an escape.
func (r *tableRelation) continuedStringNames(reading string, tokens []*pg_query.ScanToken, names func(string) bool) bool {
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		switch token.GetToken() {
		case pg_query.Token_USCONST, pg_query.Token_UESCAPE:
			return true
		case pg_query.Token_SCONST:
		default:
			continue
		}
		start, end := int(token.GetStart()), int(token.GetEnd())
		if start < 0 || start >= end || end > len(reading) {
			continue
		}
		source := reading[start:end]
		if source[0] == '\'' || lowerASCII(source[0]) == 'e' {
			var joined strings.Builder
			for next := i + 1; next < len(tokens); next++ {
				start, end := int(tokens[next].GetStart()), int(tokens[next].GetEnd())
				if tokens[next].GetToken() != pg_query.Token_SCONST || start < 0 || start >= end || end > len(reading) || reading[start] != '\'' {
					break
				}
				if joined.Len() == 0 {
					joined.WriteString(source[:len(source)-1])
				}
				joined.WriteString(reading[start+1 : end-1])
				i = next
			}
			if joined.Len() != 0 {
				joined.WriteByte('\'')
				source = joined.String()
			}
		}
		if r.literalNames(source, names) {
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
	tree := r.readings.parse(reading)
	return tree.err == nil && tree.relations[r.table]
}

// holdsMessage visits every message node until matches returns true. It
// follows each message field and each element of a message list, including
// the oneof arm through which pg_query represents each Node's member.
func holdsMessage(message protoreflect.Message, matches func(protoreflect.Message) bool) bool {
	if matches(message) {
		return true
	}
	found := false
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Kind() != protoreflect.MessageKind, field.IsMap():
		case field.IsList():
			list := value.List()
			for i := 0; i < list.Len() && !found; i++ {
				found = holdsMessage(list.Get(i).Message(), matches)
			}
		default:
			found = holdsMessage(value.Message(), matches)
		}
		return !found
	})
	return found
}

// errorOffset is the byte of reading, a text the scanner refused with err,
// at which err places the refusal (refusalCursor): libpg_query counts the
// characters before it, plus one, by the lengths their UTF-8 lead bytes
// give. It is reading's first byte where err gives no place, and its last
// where err places the refusal at its end.
func errorOffset(reading string, err error) int {
	offset := 0
	if cursor, ok := refusalCursor(err); ok {
		for characters := 1; characters < cursor && offset < len(reading); characters++ {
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

// mayName says whether text can spell the table directly or through escapes:
// its name in either ASCII case, U& followed by a quoted identifier or a
// string, an E string where the text holds a backslash, or UESCAPE. Escaped
// strings count conservatively since the scanner does not decode them.
func mayName(text, table string) bool {
	return holdsFolded(text, table) || holdsFolded(text, `u&"`) ||
		holdsFolded(text, `u&'`) || holdsFolded(text, "uescape") ||
		strings.Contains(text, `\`) && holdsFolded(text, `e'`)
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
