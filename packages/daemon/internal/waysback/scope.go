package waysback

import (
	"slices"
	"strings"
)

// change is what one statement of a way back that localChanges reads does: it deletes rows of the
// table, or updates them. It also holds the names in the statement that the database finds by the
// search path, for the runner to ask whether one of them finds code it cannot read (widens): the
// functions it calls, the operators it uses and the types it names (names), and the relations it
// reads other than table (relations).
type change struct {
	table     string
	delete    bool
	calls     []string
	operators []string
	types     []string
	reads     []string
}

// localChanges says whether a way back, run once for a project with the project's key in place of
// <PROJECT>, changes that project's rows alone as far as its text says, and returns what each of its
// statements changes. A mention of <PROJECT> proves nothing: a DO block can name the project in a
// notice and drop a column every project shares, and an UPDATE can name it in "project <>
// '<PROJECT>'" and change every other project's rows. So each statement must have a shape that
// oneProjectsRows reads in full; a way back with any other statement, or none, changes what every
// project of the database shares. The text is not the whole answer: a foreign key, a trigger, a
// rule or other code that PostgreSQL runs on the change of a table, or a name in the text that
// finds code outside pg_catalog, can carry the change to the rows of other projects, which only the
// database says (widens).
func localChanges(block string) ([]change, bool) {
	parsed, err := split(block)
	if err != nil {
		return nil, false
	}
	var changes []change
	for _, s := range parsed {
		w := s.words()
		if len(w) == 0 || isBegin(w) || isCommit(w) {
			continue
		}
		c, ok := oneProjectsRows(block[s.start:s.end])
		if !ok {
			return nil, false
		}
		changes = append(changes, c)
	}
	return changes, len(changes) > 0
}

// lexeme is a token of a statement that oneProjectsRows reads: a keyword or an identifier in lower
// case, a number, an operator, a punctuation mark, or a string constant, whose text is its value.
type lexeme struct {
	text   string
	quoted bool
}

func word(text string) lexeme { return lexeme{text: text} }

func quoted(text string) lexeme { return lexeme{text: text, quoted: true} }

// operatorBytes are the bytes of which PostgreSQL's lexer builds an operator.
const operatorBytes = "+-*/<>=~!@#%^&|`?"

// lex reads statement into tokens, or says false for a text it does not read in full: a quoted
// identifier, a dollar quote or a parameter, a string with a prefix (E'x', U&'x', B'1', X'1'), a
// block comment, or any other byte it does not know.
func lex(statement string) ([]lexeme, bool) {
	var tokens []lexeme
	for i := 0; i < len(statement); {
		c := statement[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			i++
		case strings.HasPrefix(statement[i:], "--"):
			end := strings.IndexAny(statement[i:], "\n\r")
			if end < 0 {
				return tokens, true
			}
			i += end
		case c == '\'':
			var value strings.Builder
			j := i + 1
			for ; ; j++ {
				if j >= len(statement) {
					return nil, false
				}
				if statement[j] == '\'' {
					if j+1 < len(statement) && statement[j+1] == '\'' {
						value.WriteByte('\'')
						j++
						continue
					}
					break
				}
				value.WriteByte(statement[j])
			}
			tokens = append(tokens, quoted(value.String()))
			i = j + 1
		case identifierStart(c):
			j := i + 1
			for j < len(statement) && identifierByte(statement[j]) {
				j++
			}
			if j < len(statement) && (statement[j] == '\'' || statement[j] == '&') || strings.Contains(statement[i:j], "$") {
				return nil, false
			}
			tokens = append(tokens, word(strings.ToLower(statement[i:j])))
			i = j
		case c >= '0' && c <= '9':
			j := i + 1
			for j < len(statement) && statement[j] >= '0' && statement[j] <= '9' {
				j++
			}
			tokens = append(tokens, word(statement[i:j]))
			i = j
		case strings.IndexByte(operatorBytes, c) >= 0 && !strings.HasPrefix(statement[i:], "/*"):
			j := i + 1
			for j < len(statement) && strings.IndexByte(operatorBytes, statement[j]) >= 0 &&
				!strings.HasPrefix(statement[j:], "--") && !strings.HasPrefix(statement[j:], "/*") {
				j++
			}
			tokens = append(tokens, word(statement[i:j]))
			i = j
		case strings.IndexByte("(),;[].:", c) >= 0:
			tokens = append(tokens, word(string(c)))
			i++
		default:
			return nil, false
		}
	}
	return tokens, true
}

// keyTerms are the conditions that hold a row of the table that ref names to the project: its
// project column, the key of its issue or its own key before the first dash, = '<PROJECT>', or its
// issue among the keys of the project's issues. With ref "", the columns are not qualified.
func keyTerms(ref string) [][]lexeme {
	is := []lexeme{word("="), quoted("<PROJECT>")}
	return [][]lexeme{
		slices.Concat(column(ref, "project"), is),
		slices.Concat(splitPart(column(ref, "issue")), is),
		slices.Concat(splitPart(column(ref, "key")), is),
		slices.Concat(column(ref, "issue"), []lexeme{word("in"), word("("), word("select"), word("key"), word("from"), word("issues"), word("where"), word("project")}, is, []lexeme{word(")")}),
	}
}

// column is the column name of the table ref names, qualified where ref is not "".
func column(ref, name string) []lexeme {
	if ref == "" {
		return []lexeme{word(name)}
	}
	return []lexeme{word(ref), word("."), word(name)}
}

// splitPart is the key before the first dash of the text value.
func splitPart(value []lexeme) []lexeme {
	return slices.Concat([]lexeme{word("split_part"), word("(")}, value, []lexeme{word(","), quoted("-"), word(","), word("1"), word(")")})
}

// calls are the words that a statement oneProjectsRows reads may put before a parenthesis: the
// functions that write nothing, and the keywords of a list, a subquery or a condition. A call that
// names a schema finds the function of that schema alone, which the runner asks about (callCheck).
var calls = []string{"split_part", "jsonb_set", "coalesce", "now", "in", "any", "all", "exists", "not", "and", "or", "where"}

// oneProjectsRows says whether statement changes the rows of one project alone: a DELETE FROM of
// one table, or an UPDATE ... SET of one table whose FROM, where it has one, lists plain tables; with
// no USING or RETURNING, and a WHERE that is a list of conditions joined by AND. One of them holds
// the changed table's rows to the project (keyTerms; its columns qualified by the table's name or
// alias where the statement has a FROM, whose tables could hold the same columns), or two of them
// join it to a table issues of the FROM and hold that to the project: <table>.issue = <issues>.key
// and <issues>.project = '<PROJECT>'. An UPDATE does not set a project or an issue key, or a column
// to its DEFAULT, the statement calls no function but those that write nothing (calls), and it
// holds no FROM list or TABLE command that relations cannot read in full. It returns the table the
// statement changes, by its name, not its alias, the names in it that the database finds by the
// search path (names), and the relations it reads but that table (relations). Every other
// statement may change what every project shares.
func oneProjectsRows(statement string) (change, bool) {
	tokens, ok := lex(statement)
	if !ok {
		return change{}, false
	}
	if n := len(tokens); n > 0 && tokens[n-1] == word(";") {
		tokens = tokens[:n-1]
	}
	for i, t := range tokens {
		if i+1 < len(tokens) && tokens[i+1] == word("(") && !t.quoted && identifierStart(t.text[0]) && !slices.Contains(calls, t.text) {
			return change{}, false
		}
	}
	var (
		table     string   // the name by which the statement reads the table it changes
		issues    []string // the names by which it reads each table issues of its FROM
		from      bool
		condition []lexeme
		changed   change
	)
	switch {
	case len(tokens) > 4 && tokens[0] == word("delete") && tokens[1] == word("from"):
		ref, n := fromItem(tokens[2:])
		if n == 0 || 2+n >= len(tokens) || tokens[2+n] != word("where") {
			return change{}, false
		}
		table, condition = ref, tokens[3+n:]
		changed = change{table: tokens[2].text, delete: true}
	case len(tokens) > 4 && tokens[0] == word("update"):
		ref, n := fromItem(tokens[1:])
		if n == 0 || tokens[1+n] != word("set") {
			return change{}, false
		}
		table = ref
		changed = change{table: tokens[1].text}
		where := topLevel(tokens, 2+n, "where")
		if len(where) != 1 {
			return change{}, false
		}
		sets := tokens[2+n : where[0]]
		switch at := topLevel(sets, 0, "from"); len(at) {
		case 0:
		case 1:
			from = true
			for _, item := range splitAt(sets[at[0]+1:], ",") {
				ref, n := fromItem(item)
				if n == 0 || n != len(item) {
					return change{}, false
				}
				if item[0] == word("issues") {
					issues = append(issues, ref)
				}
			}
			sets = sets[:at[0]]
		default:
			return change{}, false
		}
		for _, set := range splitAt(sets, ",") {
			if len(set) < 3 || !named(set[0]) || set[1] != word("=") || slices.Contains([]string{"project", "issue", "key"}, set[0].text) {
				return change{}, false
			}
			// SET col = DEFAULT runs the column's default, which can call a function that writes.
			if slices.Contains(set[2:], word("default")) {
				return change{}, false
			}
		}
		condition = tokens[where[0]+1:]
	default:
		return change{}, false
	}
	// A CASE, a BETWEEN or an OR can hold an AND that joins no two conditions of the WHERE.
	for _, refused := range []string{"or", "between", "case", "returning", "from", "using", "where"} {
		if len(topLevel(condition, 0, refused)) > 0 {
			return change{}, false
		}
	}
	terms := splitAt(condition, "and")
	holds := func(term []lexeme) bool {
		return slices.ContainsFunc(terms, func(t []lexeme) bool { return slices.Equal(t, term) })
	}
	refs := []string{table}
	if !from {
		refs = append(refs, "")
	}
	local := slices.ContainsFunc(refs, func(ref string) bool { return slices.ContainsFunc(keyTerms(ref), holds) })
	for _, i := range issues {
		joined := holds(slices.Concat(column(table, "issue"), []lexeme{word("=")}, column(i, "key"))) ||
			holds(slices.Concat(column(i, "key"), []lexeme{word("=")}, column(table, "issue")))
		local = local || joined && holds(slices.Concat(column(i, "project"), []lexeme{word("="), quoted("<PROJECT>")}))
	}
	if !local {
		return change{}, false
	}
	reads, whole := relations(tokens)
	if !whole {
		return change{}, false
	}
	changed.calls, changed.operators, changed.types = names(tokens)
	changed.reads = slices.DeleteFunc(reads, func(read string) bool { return read == changed.table })
	return changed, true
}

// fromItem reads a table at the start of tokens, as name, name alias or name AS alias, and returns
// the name by which the statement reads it and the count of its tokens, or 0 where tokens start
// with no plain name.
func fromItem(tokens []lexeme) (string, int) {
	if len(tokens) == 0 || !named(tokens[0]) {
		return "", 0
	}
	if n := aliasLength(tokens[1:]); n > 0 {
		return tokens[n].text, 1 + n
	}
	return tokens[0].text, 1
}

// aliasLength returns the count of the tokens of an alias at the start of tokens, as alias or AS
// alias, or 0 where tokens start with none.
func aliasLength(tokens []lexeme) int {
	switch {
	case len(tokens) > 1 && tokens[0] == word("as") && named(tokens[1]):
		return 2
	case len(tokens) > 0 && named(tokens[0]):
		return 1
	}
	return 0
}

// named says whether t is a plain name: no keyword of the shapes oneProjectsRows reads, no
// string, no operator.
func named(t lexeme) bool {
	return !t.quoted && identifierStart(t.text[0]) && !slices.Contains([]string{"only", "from", "where", "set", "as", "using"}, t.text)
}

// label says whether t can follow a dot in a name: PostgreSQL takes any keyword there, as in
// review_other.where(1).
func label(t lexeme) bool {
	return !t.quoted && identifierStart(t.text[0])
}

// implicitOperators are the operators that PostgreSQL finds by name where a text names none: IN,
// ANY and ALL compare with = or <>, a simple CASE with =, LIKE and ILIKE with ~~, ~~*, !~~ and
// !~~*, SIMILAR TO and NOT SIMILAR TO with ~ and !~ (over pg_catalog.similar_to_escape, which
// PostgreSQL names with its schema), and a BETWEEN or a comparison of rows with <, >, <= and >=.
var implicitOperators = []string{"=", "<>", "<", ">", "<=", ">=", "~~", "~~*", "!~~", "!~~*", "~", "!~"}

// names returns what tokens, the text of a statement or of a PL/pgSQL body, name that PostgreSQL
// finds by the search path, or in the schema the text gives them: each name before a parenthesis
// (calls), keywords among them; its operators, with implicitOperators; and the type of each cast
// (::type) and of each typed string (type 'text'). A call or a type keeps the schema the text gives
// it. Each list is sorted, without repeats.
func names(tokens []lexeme) (calls, operators, types []string) {
	operators = slices.Clone(implicitOperators)
	for i, t := range tokens {
		switch {
		case t.quoted:
		case strings.IndexByte(operatorBytes, t.text[0]) >= 0:
			operators = append(operators, t.text)
		case identifierStart(t.text[0]) && (i == 0 || tokens[i-1] != word(".")):
			name, last := t.text, i
			for last+2 < len(tokens) && tokens[last+1] == word(".") && label(tokens[last+2]) {
				last += 2
				name += "." + tokens[last].text
			}
			cast := i >= 2 && tokens[i-1] == word(":") && tokens[i-2] == word(":")
			switch {
			case last+1 < len(tokens) && tokens[last+1] == word("("):
				calls = append(calls, name)
			case cast || last+1 < len(tokens) && tokens[last+1].quoted:
				types = append(types, name)
			}
		}
	}
	sorted := func(s []string) []string { return slices.Compact(slices.Sorted(slices.Values(s))) }
	return sorted(calls), sorted(operators), sorted(types)
}

// relations returns the relations that tokens, the text of a statement or of a PL/pgSQL body,
// read, each by the name the text gives it, with its schema: each that an item of a FROM list
// (listItem) or a TABLE command (TABLE [ONLY] name) names, sorted, without repeats. It says false
// where it cannot read a FROM list or a TABLE command in full, as a relation that it misses could
// run code the runner cannot read (readCheck). The FROM of IS [NOT] DISTINCT FROM lists nothing.
func relations(tokens []lexeme) ([]string, bool) {
	var reads []string
	for i, t := range tokens {
		if i > 0 && tokens[i-1] == word(".") {
			continue
		}
		switch {
		case t == word("table"):
			j := i + 1
			if j < len(tokens) && tokens[j] == word("only") {
				j++
			}
			name, n := qualified(tokens[j:])
			if n == 0 {
				return nil, false
			}
			reads = append(reads, name)
		case t == word("from") && (i == 0 || tokens[i-1] != word("distinct")):
			list := tokens[i+1:]
			for _, item := range splitAt(list[:nextTop(list, 0, listEnds)], ",") {
				more, ok := listItem(item)
				if !ok {
					return nil, false
				}
				reads = append(reads, more...)
			}
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(reads))), true
}

// listEnds are the words and the semicolon that end a FROM list: the clauses that can follow it.
var listEnds = []lexeme{word("where"), word("group"), word("having"), word("window"), word("order"), word("limit"), word("offset"),
	word("fetch"), word("for"), word("union"), word("intersect"), word("except"), word("returning"), word("into"), word(";")}

// joinStarts are the words that start a JOIN of a FROM list.
var joinStarts = []lexeme{word("natural"), word("cross"), word("inner"), word("left"), word("right"), word("full"), word("join")}

// nextTop returns the place, from start on, of the first token of tokens outside every parenthesis
// and bracket opened from start on that is one of ends, where no dot comes before it (a word after a
// dot is a name, as in review_other.where), or that closes a parenthesis or a bracket opened before
// start; len(tokens) where none is.
func nextTop(tokens []lexeme, start int, ends []lexeme) int {
	depth := 0
	for j := start; j < len(tokens); j++ {
		switch t := tokens[j]; {
		case t == word("(") || t == word("["):
			depth++
		case t == word(")") || t == word("]"):
			if depth == 0 {
				return j
			}
			depth--
		case depth == 0 && slices.Contains(ends, t) && (j == 0 || tokens[j-1] != word(".")):
			return j
		}
	}
	return len(tokens)
}

// listItem returns the relations that item, an item of a FROM list, reads: those of a table
// reference (tableRef), then those of each JOIN of another, whose ON condition runs to the next
// JOIN, and whose subqueries relations reads on their own. It says false where item is not so.
func listItem(item []lexeme) ([]string, bool) {
	reads, j, ok := tableRef(item)
	for ok && j < len(item) {
		if item[j] == word("natural") {
			j++
		}
		if j < len(item) && slices.Contains(joinStarts[1:6], item[j]) {
			j++
		}
		if j < len(item) && item[j] == word("outer") {
			j++
		}
		if j >= len(item) || item[j] != word("join") {
			return nil, false
		}
		var more []string
		var n int
		more, n, ok = tableRef(item[j+1:])
		reads, j = append(reads, more...), j+1+n
		if ok && j < len(item) && item[j] == word("on") {
			j = nextTop(item, j+1, joinStarts)
		}
	}
	return reads, ok
}

// tableRef reads a table reference at the start of tokens: [ONLY] name [*], a relation that it
// reads; [LATERAL] name(...) [WITH ORDINALITY], a function, which names reads as a call; a
// subquery in parentheses, whose FROM lists and TABLE commands relations reads on their own; or an
// item of a FROM list in parentheses (listItem); each with an alias, or AS and an alias, which the
// names of its columns in parentheses can follow. It returns the relations that it reads and the
// count of its tokens, or false where tokens start with none of these.
func tableRef(tokens []lexeme) ([]string, int, bool) {
	var reads []string
	j := 0
	if j < len(tokens) && tokens[j] == word("lateral") {
		j++
	}
	if j < len(tokens) && tokens[j] == word("(") {
		end := nextTop(tokens, j+1, nil)
		if end == len(tokens) || end == j+1 {
			return nil, 0, false
		}
		if inner := tokens[j+1 : end]; !slices.Contains([]lexeme{word("select"), word("values"), word("with"), word("table")}, inner[0]) {
			var ok bool
			if reads, ok = listItem(inner); !ok {
				return nil, 0, false
			}
		}
		j = end + 1
	} else {
		only := j < len(tokens) && tokens[j] == word("only")
		if only {
			j++
		}
		name, n := qualified(tokens[j:])
		if n == 0 {
			return nil, 0, false
		}
		switch j += n; {
		case !only && j < len(tokens) && tokens[j] == word("("):
			if j = nextTop(tokens, j+1, nil); j == len(tokens) {
				return nil, 0, false
			}
			if j++; j+1 < len(tokens) && tokens[j] == word("with") && tokens[j+1] == word("ordinality") {
				j += 2
			}
		default:
			if j < len(tokens) && tokens[j] == word("*") {
				j++
			}
			reads = append(reads, name)
		}
	}
	switch {
	case j+1 < len(tokens) && tokens[j] == word("as") && plainName(tokens[j+1]):
		j += 2
	case j < len(tokens) && plainName(tokens[j]):
		j++
	default:
		return reads, j, true
	}
	if j < len(tokens) && tokens[j] == word("(") {
		if j = nextTop(tokens, j+1, nil); j == len(tokens) {
			return nil, 0, false
		}
		j++
	}
	return reads, j, true
}

// qualified reads the name of a relation or a function at the start of tokens, with the schema
// the text gives it: a plain name (plainName), then each dot and label. It returns the name and the
// count of its tokens, or 0 where tokens start with no plain name.
func qualified(tokens []lexeme) (string, int) {
	if len(tokens) == 0 || !plainName(tokens[0]) {
		return "", 0
	}
	name, n := tokens[0].text, 1
	for n+1 < len(tokens) && tokens[n] == word(".") && label(tokens[n+1]) {
		name, n = name+"."+tokens[n+1].text, n+2
	}
	return name, n
}

// plainName says whether t can start the name of a relation or be an alias in a FROM list: a plain
// name (named) that is no word of a JOIN.
func plainName(t lexeme) bool {
	return named(t) && !slices.Contains(joinStarts, t) && t != word("outer") && t != word("on")
}

// topLevel returns the places, from start on, of each word text outside every parenthesis and
// bracket of tokens.
func topLevel(tokens []lexeme, start int, text string) []int {
	var at []int
	depth := 0
	for i, t := range tokens {
		switch {
		case t == word("(") || t == word("["):
			depth++
		case t == word(")") || t == word("]"):
			depth--
		case i >= start && depth == 0 && t == word(text):
			at = append(at, i)
		}
	}
	return at
}

// splitAt splits tokens at each word text outside every parenthesis and bracket.
func splitAt(tokens []lexeme, text string) [][]lexeme {
	var parts [][]lexeme
	last := 0
	for _, i := range topLevel(tokens, 0, text) {
		parts = append(parts, tokens[last:i])
		last = i + 1
	}
	return append(parts, tokens[last:])
}
