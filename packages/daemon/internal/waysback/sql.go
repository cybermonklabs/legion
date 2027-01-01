package waysback

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// statement is one top-level statement of a block of SQL.
type statement struct {
	// start is the offset of its first character that is neither a space nor a comment; end is the
	// offset just past its terminating semicolon, or past its last such character.
	start, end int
	// code is its text with each comment and quoted string blanked, in lower case, for keyword reads.
	code string
	// bodies are the texts of its quoted and dollar-quoted strings, such as the body of a DO block.
	bodies []string
}

func (s statement) words() []string { return words(s.code) }

// words reads code as PostgreSQL's tokens: an identifier or keyword, a number, or one other byte.
func words(code string) []string {
	var w []string
	for i := 0; i < len(code); {
		c := code[i]
		j := i + 1
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			i = j
			continue
		case identifierStart(c):
			for j < len(code) && identifierByte(code[j]) {
				j++
			}
		case c >= '0' && c <= '9':
			for j < len(code) && code[j] >= '0' && code[j] <= '9' {
				j++
			}
		}
		w = append(w, code[i:j])
		i = j
	}
	return w
}

// split reads text into its top-level statements, past the quotes, dollar quotes and comments of
// PostgreSQL's lexer (src/backend/parser/scan.l).
func split(text string) ([]statement, error) {
	var statements []statement
	var code strings.Builder
	var bodies []string
	start, last := -1, -1
	finish := func(end int) {
		if start >= 0 {
			statements = append(statements, statement{start: start, end: end, code: strings.ToLower(code.String()), bodies: bodies})
		}
		code.Reset()
		bodies = nil
		start, last = -1, -1
	}
	begin := func(at int) {
		if start < 0 {
			start = at
		}
	}
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case c == '-' && strings.HasPrefix(text[i:], "--"):
			// A comment ends at a newline, which is a line feed or a carriage return.
			end := strings.IndexAny(text[i:], "\n\r")
			if end < 0 {
				i = len(text)
			} else {
				i += end
			}
			code.WriteByte(' ')
		case c == '/' && strings.HasPrefix(text[i:], "/*"):
			depth, j := 1, i+2
			for depth > 0 {
				switch {
				case j >= len(text):
					return nil, errors.New("a block comment does not end")
				case strings.HasPrefix(text[j:], "/*"):
					depth, j = depth+1, j+2
				case strings.HasPrefix(text[j:], "*/"):
					depth, j = depth-1, j+2
				default:
					j++
				}
			}
			i = j
			code.WriteByte(' ')
		case c == '\'' || c == '"':
			begin(i)
			escapes := c == '\'' && i > 0 && (text[i-1] == 'e' || text[i-1] == 'E') && (i == 1 || !identifierByte(text[i-2]))
			j := i + 1
			for {
				if j >= len(text) {
					return nil, fmt.Errorf("a string that opens at offset %d does not end", i)
				}
				if escapes && text[j] == '\\' {
					j += 2
					continue
				}
				if text[j] == c {
					if j+1 < len(text) && text[j+1] == c {
						j += 2
						continue
					}
					break
				}
				j++
			}
			if c == '\'' {
				bodies = append(bodies, strings.ReplaceAll(text[i+1:j], "''", "'"))
			}
			i = j + 1
			last = i
			code.WriteString(" '' ")
		case c == '$' && (i == 0 || !identifierByte(text[i-1])):
			begin(i)
			tag, ok := dollarTag(text[i:])
			if !ok {
				code.WriteByte(c)
				i++
				last = i
				continue
			}
			closing := strings.Index(text[i+len(tag):], tag)
			if closing < 0 {
				return nil, fmt.Errorf("the dollar quote %s that opens at offset %d does not end", tag, i)
			}
			bodies = append(bodies, text[i+len(tag):i+len(tag)+closing])
			i += len(tag) + closing + len(tag)
			last = i
			code.WriteString(" $$ ")
		case c == ';':
			if start >= 0 {
				finish(i + 1)
			}
			i++
		default:
			if c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '\f' && c != '\v' {
				begin(i)
				last = i + 1
			}
			code.WriteByte(c)
			i++
		}
	}
	if start >= 0 {
		finish(last)
	}
	return statements, nil
}

// identifierStart says whether c starts an identifier: a letter, an underscore or a byte of a
// character that is not ASCII.
func identifierStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// identifierByte says whether c continues an identifier, which may hold digits and dollars too.
func identifierByte(c byte) bool {
	return identifierStart(c) || c >= '0' && c <= '9' || c == '$'
}

// dollarTag reads the $tag$ at the start of text, $$ included: the tag starts like an identifier
// and continues with digits, but no dollar.
func dollarTag(text string) (string, bool) {
	for j := 1; j < len(text); j++ {
		c := text[j]
		switch {
		case c == '$':
			return text[:j+1], true
		case identifierStart(c), j > 1 && c >= '0' && c <= '9':
		default:
			return "", false
		}
	}
	return "", false
}

// isBegin says whether w is a bare BEGIN [TRANSACTION | WORK] or START TRANSACTION, which names no
// mode.
func isBegin(w []string) bool {
	switch {
	case len(w) == 1:
		return w[0] == "begin"
	case len(w) == 2:
		return w[0] == "begin" && (w[1] == "transaction" || w[1] == "work") || w[0] == "start" && w[1] == "transaction"
	}
	return false
}

// isCommit says whether w is a bare COMMIT or END [TRANSACTION | WORK], which chains no transaction.
func isCommit(w []string) bool {
	switch {
	case len(w) == 1:
		return w[0] == "commit" || w[0] == "end"
	case len(w) == 2:
		return (w[0] == "commit" || w[0] == "end") && (w[1] == "transaction" || w[1] == "work")
	}
	return false
}

// transactionControl names the statement's transaction control, if it is one.
func transactionControl(w []string) string {
	if len(w) == 0 {
		return ""
	}
	switch w[0] {
	case "begin", "commit", "end", "rollback", "abort", "savepoint", "release":
		return strings.ToUpper(w[0])
	case "start", "prepare", "set":
		if len(w) > 1 && w[1] == "transaction" {
			return strings.ToUpper(w[0] + " " + w[1])
		}
	}
	return ""
}

// optionList skips a parenthesized option list at the start of w, and says whether it names
// CONCURRENTLY.
func optionList(w []string) (rest []string, concurrent bool) {
	if len(w) == 0 || w[0] != "(" {
		return w, false
	}
	for i, word := range w {
		concurrent = concurrent || word == "concurrently"
		if word == ")" {
			return w[i+1:], concurrent
		}
	}
	return nil, concurrent
}

// outsideATransaction names what of the statement PostgreSQL runs only outside a transaction block,
// or what of it the runner's protocol does not carry. What a statement does to a sequence the
// runner takes back itself (holdSequences), so a sequence function stays allowed.
func outsideATransaction(w []string) string {
	at := func(i int, word string) bool { return len(w) > i && w[i] == word }
	switch {
	case len(w) == 0:
		return ""
	case w[0] == "vacuum":
		return "VACUUM"
	case w[0] == "copy":
		return "COPY, which the runner's protocol does not carry"
	case (w[0] == "create" || w[0] == "drop") && at(1, "database"):
		return strings.ToUpper(w[0]) + " DATABASE"
	case (w[0] == "create" || w[0] == "drop") && at(1, "tablespace"):
		return strings.ToUpper(w[0]) + " TABLESPACE"
	case w[0] == "alter" && at(1, "database") && slices.Contains(w, "tablespace"):
		return "ALTER DATABASE ... SET TABLESPACE"
	case w[0] == "alter" && at(1, "system"):
		return "ALTER SYSTEM"
	case (w[0] == "create" || w[0] == "alter" || w[0] == "drop") && at(1, "subscription"):
		return strings.ToUpper(w[0]) + " SUBSCRIPTION"
	case w[0] == "create" && (at(1, "index") && at(2, "concurrently") || at(1, "unique") && at(2, "index") && at(3, "concurrently")):
		return "CREATE INDEX CONCURRENTLY"
	case w[0] == "drop" && at(1, "index") && at(2, "concurrently"):
		return "DROP INDEX CONCURRENTLY"
	case w[0] == "alter" && slices.Contains(w, "detach") && slices.Contains(w, "partition") && slices.Contains(w, "concurrently"):
		return "DETACH PARTITION ... CONCURRENTLY"
	case w[0] == "discard" && at(1, "all"):
		return "DISCARD ALL"
	case w[0] == "reindex":
		rest, concurrent := optionList(w[1:])
		switch {
		case concurrent || len(rest) > 1 && rest[1] == "concurrently":
			return "REINDEX CONCURRENTLY"
		case len(rest) > 0 && (rest[0] == "schema" || rest[0] == "database" || rest[0] == "system"):
			return "REINDEX " + strings.ToUpper(rest[0])
		}
	case w[0] == "cluster":
		rest, _ := optionList(w[1:])
		if len(rest) > 0 && rest[0] == "verbose" {
			rest = rest[1:]
		}
		if len(rest) == 0 {
			return "CLUSTER of every table"
		}
	}
	return ""
}

// commitInside names a COMMIT or ROLLBACK that a DO block's body holds, which would end the runner's
// transaction.
func commitInside(s statement) (string, error) {
	for _, body := range s.bodies {
		inner, err := split(body)
		if err != nil {
			return "", err
		}
		for _, in := range inner {
			for _, word := range in.words() {
				if word == "commit" || word == "rollback" {
					return strings.ToUpper(word), nil
				}
			}
		}
	}
	return "", nil
}

// prepare returns the statements of text without a leading begin and a trailing commit, or a
// refusal that says why they cannot run inside the runner's one transaction. comments says whether
// a comment line may stand in text: in a migration's way back an inner comment marks a part that
// runs only in some rollbacks, while a procedure's comments only explain it.
func prepare(text string, comments bool) (statements []string, refusal string) {
	for line := range strings.FieldsFuncSeq(text, func(r rune) bool { return r == '\n' || r == '\r' }) {
		trimmed := strings.TrimSpace(line)
		switch {
		case !comments && strings.HasPrefix(trimmed, "--"):
			return nil, fmt.Sprintf("an inner comment marks an optional part of it (%q), and the runner cannot tell whether that part runs in this rollback", trimmed)
		case strings.HasPrefix(trimmed, `\`):
			return nil, fmt.Sprintf("it holds the psql command %q, which only psql runs", trimmed)
		}
	}
	parsed, err := split(text)
	if err != nil {
		return nil, fmt.Sprintf("it does not parse: %v", err)
	}
	if len(parsed) > 0 && isBegin(parsed[0].words()) {
		parsed = parsed[1:]
	}
	if n := len(parsed); n > 0 && isCommit(parsed[n-1].words()) {
		parsed = parsed[:n-1]
	}
	if len(parsed) == 0 {
		return nil, "it holds no statement"
	}
	for _, s := range parsed {
		w := s.words()
		if control := transactionControl(w); control != "" {
			return nil, fmt.Sprintf("it holds %s beside a bare leading BEGIN and trailing COMMIT, so it is no single transaction the runner can run inside its own", control)
		}
		if outside := outsideATransaction(w); outside != "" {
			return nil, fmt.Sprintf("it holds %s, which cannot run inside the runner's one transaction", outside)
		}
		if len(w) > 0 && w[0] == "do" {
			control, err := commitInside(s)
			if err != nil {
				return nil, fmt.Sprintf("its DO block does not parse: %v", err)
			}
			if control != "" {
				return nil, fmt.Sprintf("its DO block holds %s, which would end the runner's transaction", control)
			}
		}
		statements = append(statements, text[s.start:s.end])
	}
	return statements, ""
}

// checkBlock returns the SQL of a way back to run inside the runner's transaction, its leading
// begin and trailing commit taken off, or a refusal that says why it cannot run there.
func checkBlock(block string) (statements []string, refusal string) {
	if strings.Contains(block, "<PROJECT>") {
		return nil, "its way back holds <PROJECT>: it runs once for each project with that project's key, and a migration's way back runs once for the schema every project of the database shares, so run the rollback by hand, as 'legiond ways-back --help' says"
	}
	return prepare(block, false)
}

// projectLocal says whether each statement of a way back names <PROJECT> in a quoted text, so that
// the way back, run once for a project with its key in place, changes that project's rows alone. A
// statement that names no project, such as a drop or an alter of a table, the delete of a
// schema_version row or an update of every project's rows, changes what every project of the
// database shares; so does a text the runner cannot split. A comment names nothing.
func projectLocal(block string) bool {
	parsed, err := split(block)
	if err != nil {
		return false
	}
	named := 0
	for _, s := range parsed {
		w := s.words()
		if len(w) == 0 || isBegin(w) || isCommit(w) {
			continue
		}
		names := false
		for _, body := range s.bodies {
			names = names || strings.Contains(body, "<PROJECT>")
		}
		if !names {
			return false
		}
		named++
	}
	return named > 0
}

// checkProcedure returns the SQL of a procedure of packages/daemon/internal/store for one project,
// its begin and commit taken off.
func checkProcedure(text, project string) (statements []string, refusal string) {
	statements, refusal = prepare(text, true)
	if refusal != "" {
		return nil, refusal
	}
	return forProject(statements, project), ""
}

// forProject returns statements with project's key in place of each <PROJECT>.
func forProject(statements []string, project string) []string {
	out := make([]string, len(statements))
	for i, sql := range statements {
		out[i] = strings.ReplaceAll(sql, "<PROJECT>", project)
	}
	return out
}

var (
	restoring = regexp.MustCompile(`\brestor\w*`)
	restored  = regexp.MustCompile(`\b(backups?|dumps?|database|clone|point-in-time)\b`)
)

// asksForRestore returns the sentence of a migration's header that asks for the database to be
// restored, if one does: a sentence that names a restore together with a backup, a dump, the
// database or a clone, and does not say that no restore is needed.
func asksForRestore(sqlText string) (sentence string, asks bool) {
	var header []string
	for line := range strings.SplitSeq(sqlText, "\n") {
		comment, ok := strings.CutPrefix(line, "--")
		if !ok {
			break
		}
		header = append(header, comment)
	}
	text := strings.Join(strings.Fields(strings.Join(header, " ")), " ")
	for len(text) > 0 {
		end := len(text)
		for i := range len(text) {
			if strings.IndexByte(".!?", text[i]) >= 0 && (i+1 == len(text) || text[i+1] == ' ') {
				end = i + 1
				break
			}
		}
		sentence, text = strings.TrimSpace(text[:end]), strings.TrimSpace(text[end:])
		lower := strings.ToLower(sentence)
		if !strings.Contains(lower, "no restore") && restoring.MatchString(lower) && restored.MatchString(lower) {
			return sentence, true
		}
	}
	return "", false
}
