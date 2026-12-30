package waysback

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// statement is one top-level statement of a block of SQL.
type statement struct {
	// start is the offset of its first character that is neither a space nor a comment; end is the
	// offset just past its terminating semicolon, or the end of the text.
	start, end int
	// code is its text with each comment and quoted string blanked, in lower case, for keyword reads.
	code string
	// bodies are the texts of its dollar-quoted strings, such as the body of a DO block.
	bodies []string
}

func (s statement) words() []string { return strings.Fields(s.code) }

// split reads text into its top-level statements, past the quotes, dollar quotes and comments of
// PostgreSQL's lexer.
func split(text string) ([]statement, error) {
	var statements []statement
	var code strings.Builder
	var bodies []string
	start := -1
	finish := func(end int) {
		if start >= 0 && strings.TrimSpace(code.String()) != "" {
			statements = append(statements, statement{start: start, end: end, code: strings.ToLower(code.String()), bodies: bodies})
		}
		code.Reset()
		bodies = nil
		start = -1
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
			end := strings.IndexByte(text[i:], '\n')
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
			i = j + 1
			code.WriteString(" '' ")
		case c == '$' && (i == 0 || !identifierByte(text[i-1])):
			tag, ok := dollarTag(text[i:])
			if !ok {
				begin(i)
				code.WriteByte(c)
				i++
				continue
			}
			begin(i)
			closing := strings.Index(text[i+len(tag):], tag)
			if closing < 0 {
				return nil, fmt.Errorf("the dollar quote %s that opens at offset %d does not end", tag, i)
			}
			bodies = append(bodies, text[i+len(tag):i+len(tag)+closing])
			i += len(tag) + closing + len(tag)
			code.WriteString(" $$ ")
		case c == ';':
			finish(i + 1)
			i++
		default:
			if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
				begin(i)
			}
			code.WriteByte(c)
			i++
		}
	}
	finish(len(text))
	return statements, nil
}

func identifierByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// dollarTag reads the $tag$ at the start of text, $$ included.
func dollarTag(text string) (string, bool) {
	for j := 1; j < len(text); j++ {
		c := text[j]
		switch {
		case c == '$':
			return text[:j+1], true
		case c >= '0' && c <= '9' && j == 1:
			return "", false
		case !identifierByte(c):
			return "", false
		}
	}
	return "", false
}

func isBegin(w []string) bool {
	return len(w) > 0 && w[0] == "begin" || len(w) > 1 && w[0] == "start" && w[1] == "transaction"
}

func isCommit(w []string) bool { return len(w) > 0 && (w[0] == "commit" || w[0] == "end") }

// transactionControl names the statement's transaction control, if it is one.
func transactionControl(w []string) string {
	if len(w) == 0 {
		return ""
	}
	switch w[0] {
	case "begin", "commit", "end", "rollback", "abort", "savepoint", "release":
		return strings.ToUpper(w[0])
	case "start", "prepare":
		if len(w) > 1 && w[1] == "transaction" {
			return strings.ToUpper(w[0] + " " + w[1])
		}
	}
	return ""
}

var concurrently = regexp.MustCompile(`\bconcurrently\b`)

// outsideATransaction names what of the statement PostgreSQL runs only outside a transaction block.
func outsideATransaction(w []string, code string) string {
	two := func(a, b string) bool { return len(w) > 1 && w[0] == a && w[1] == b }
	switch {
	case concurrently.MatchString(code):
		return "CONCURRENTLY"
	case len(w) > 0 && w[0] == "vacuum":
		return "VACUUM"
	case two("create", "database"), two("drop", "database"):
		return strings.ToUpper(w[0] + " DATABASE")
	case two("create", "tablespace"), two("drop", "tablespace"):
		return strings.ToUpper(w[0] + " TABLESPACE")
	case two("alter", "system"):
		return "ALTER SYSTEM"
	}
	return ""
}

// prepare returns the statements of text without a leading begin and a trailing commit, or a
// refusal that says why they cannot run inside the runner's one transaction. comments says whether
// a comment line may stand in text: in a migration's way back an inner comment marks a part that
// runs only in some rollbacks, while a procedure's comments only explain it.
func prepare(text string, comments bool) (statements []string, refusal string) {
	for line := range strings.SplitSeq(text, "\n") {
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
	from, to := 0, len(text)
	if len(parsed) > 0 && isBegin(parsed[0].words()) {
		from = parsed[0].end
		parsed = parsed[1:]
	}
	if n := len(parsed); n > 0 && isCommit(parsed[n-1].words()) {
		to = parsed[n-1].start
		parsed = parsed[:n-1]
	}
	if len(parsed) == 0 {
		return nil, "it holds no statement"
	}
	for _, s := range parsed {
		w := s.words()
		if control := transactionControl(w); control != "" {
			return nil, fmt.Sprintf("it holds %s beside its leading BEGIN and trailing COMMIT, so it is no single transaction the runner can run inside its own", control)
		}
		if outside := outsideATransaction(w, s.code); outside != "" {
			return nil, fmt.Sprintf("it holds %s, which PostgreSQL runs only outside a transaction block", outside)
		}
		if len(w) > 0 && w[0] == "do" {
			for _, body := range s.bodies {
				inner, err := split(body)
				if err != nil {
					return nil, fmt.Sprintf("its DO block does not parse: %v", err)
				}
				for _, in := range inner {
					if iw := in.words(); len(iw) > 0 && (iw[0] == "commit" || iw[0] == "rollback") {
						return nil, fmt.Sprintf("its DO block holds %s, which would end the runner's transaction", strings.ToUpper(iw[0]))
					}
				}
			}
		}
	}
	return []string{strings.TrimSpace(text[from:to])}, ""
}

// checkBlock returns the SQL of a way back to run inside the runner's transaction, its leading
// begin and trailing commit taken off, or a refusal that says why it cannot run there.
func checkBlock(block string) (statements []string, refusal string) {
	if strings.Contains(block, "<PROJECT>") {
		return nil, "its way back holds <PROJECT>: it runs once for each project with that project's key, and a migration's way back runs once for the schema every project of the database shares, so run it by hand as the guide says"
	}
	return prepare(block, false)
}

// checkProcedure returns the SQL of a procedure of packages/daemon/internal/store for one project,
// its begin and commit taken off.
func checkProcedure(text, project string) (statements []string, refusal string) {
	statements, refusal = prepare(text, true)
	if refusal != "" {
		return nil, refusal
	}
	for i := range statements {
		statements[i] = strings.ReplaceAll(statements[i], "<PROJECT>", project)
	}
	return statements, ""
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
