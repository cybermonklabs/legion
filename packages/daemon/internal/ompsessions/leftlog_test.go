package ompsessions

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// clientName is the application_name each opening sets after BEGIN,
// so that the server's log names each later statement of the client.
const clientName = "legion-session-client"

// logRecord is what the log rule reads of one line of PostgreSQL 16's and 18's jsonlog: the backend's pid;
// the application_name in effect when the line was written, a key the server leaves out where the
// name is empty; the severity, the SQLSTATE and the message; the database the backend is connected
// to (dbname), which a reader of a log that several databases share matches beside the pid; the
// text of the statement the line was written in, which an ERROR line carries under
// log_min_error_statement = error; and the backend's state as ps shows it, such as "idle in
// transaction (aborted)" (write_jsonlog in src/backend/utils/error/jsonlog.c at PostgreSQL's tags
// REL_16_16 and REL_18_6, and
// https://www.postgresql.org/docs/16/runtime-config-logging.html#RUNTIME-CONFIG-LOGGING-JSONLOG
// and https://www.postgresql.org/docs/18/runtime-config-logging.html#RUNTIME-CONFIG-LOGGING-JSONLOG).
type logRecord struct {
	PID             *uint32 `json:"pid"`
	ApplicationName *string `json:"application_name"`
	Severity        string  `json:"error_severity"`
	Message         string  `json:"message"`
	Database        string  `json:"dbname"`
	Statement       *string `json:"statement"`
	BackendType     string  `json:"backend_type"`
	State           string  `json:"ps"`
}

// statementMessage is the message of the line log_min_duration_statement = 0 has the server write
// when a statement ends: "duration: <ms> ms  statement: <text>" for a query of the simple protocol,
// and "duration: <ms> ms  parse|bind|execute <name>: <text>" for each step of the extended protocol,
// where <name> is the prepared statement's name, <unnamed> for the unnamed one, with /<portal>
// after it for a named portal (exec_simple_query, exec_parse_message, exec_bind_message and
// exec_execute_message in src/backend/tcop/postgres.c at REL_16_16). Its groups are the step, empty
// for a simple query, the name and the text.
var statementMessage = regexp.MustCompile(`(?s)\Aduration: [0-9]+\.[0-9]+ ms  (?:statement|(parse|bind|execute) (\S+?)): (.*)\z`)

// pidField is the pid of a line that is not one JSON object, such as a line cut short: jsonlog
// writes it near the start of each line, as "pid":<n>.
var pidField = regexp.MustCompile(`"pid":([0-9]+)[,}]`)

// logStatement is the step one line records and the text of its statement: "statement" for a query
// of the simple protocol and "parse", "bind" or "execute" for a step of the extended protocol, each
// from a line of statementMessage's shape, and "ERROR" for an ERROR line that carries the text of
// the statement the server refused. ok is false for a line of any other shape, such as a duration
// with no text, which the server writes where log_statement already logged the text, or another
// message the server writes while a statement runs (serverNote).
func logStatement(record logRecord) (step, text string, ok bool) {
	if match := statementMessage.FindStringSubmatch(record.Message); match != nil {
		return cmp.Or(match[1], "statement"), match[3], true
	}
	if record.Severity == "ERROR" && record.Statement != nil {
		return "ERROR", *record.Statement, true
	}
	return "", "", false
}

// statementRecord is the start of a LOG message that records a statement in a shape
// statementMessage does not read: a duration with no text, which log_min_duration_statement writes
// where log_statement already logged the text, and log_statement's own records, "statement: <text>"
// and "<step> <name>: <text>" (exec_simple_query, exec_parse_message, exec_bind_message and
// exec_execute_message in src/backend/tcop/postgres.c at REL_16_16).
var statementRecord = regexp.MustCompile(`\A(?:duration: |statement: |(?:parse|bind|execute) \S+: )`)

// serverNote reports whether record is a line the server writes while a statement runs that
// records no statement: a LOG line whose message is no statement record (statementRecord). Three
// exempt entries of LeftSettings write such lines inside the client's transactions on the backend a
// case leaves them on: debug_print_parse and debug_print_rewritten the trees "parse tree:" and
// "rewritten parse tree:" of each statement the client sends (elog_node_display in
// src/backend/nodes/print.c at REL_16_16), and trace_sort a line about each sort, "begin tuple sort:
// …" and "performsort of worker …" among them (src/backend/utils/sort/tuplesort.c). Oh My Pi's own
// left-setting Job met the trees on PostgreSQL 16.16 and held them to its name.
func serverNote(record logRecord) bool {
	return record.Severity == "LOG" && !statementRecord.MatchString(record.Message)
}

// endsTransaction reports whether text is COMMIT or ROLLBACK, in any case: pgx sends commit and
// rollback, and psql sends COMMIT and ROLLBACK as a reader types them.
func endsTransaction(text string) bool {
	text = strings.TrimSpace(text)
	return strings.EqualFold(text, "commit") || strings.EqualFold(text, "rollback")
}

// shownName is the application_name a line shows, as a failure names it.
func shownName(record logRecord) string {
	if record.ApplicationName == nil {
		return "no application_name"
	}
	return fmt.Sprintf("application_name %q", *record.ApplicationName)
}

// excerpt is a line the rule cannot read, as a failure names it: its first 160 bytes, quoted.
func excerpt(line []byte) string {
	if len(line) > 160 {
		return fmt.Sprintf("%q…", line[:160])
	}
	return fmt.Sprintf("%q", line)
}

// clientStatementsInLog is the log rule of TestTheClientHoldsUnderEveryLeftSetting, which holds
// that the server's log shows legion-session-client on every statement of every transaction of the
// client, so that a reader of the log can tell the client's statements from any other client's on
// the same server. It reads jsonlog, the live JSON log of a PostgreSQL 16 or 18 server started
// with log_min_duration_statement = 0 and log_min_error_statement = error, for the lines of the
// backends whose pids are in pids, the ones the client's connections ran on. It answers the number
// of statements of the client it found; each of them that showed an application_name other than
// clientName, or none (other); and each line it could not read or hold (problems). An entry of other
// or of problems names its line by its number in jsonlog, and any entry fails the caller's test.
// It also returns the exact number of recognized whole openings per selected backend; callers
// require their sum to equal the openings sent, independently of the statement total.
//
// Every line must be one JSON object: one that is not, and whose pid the rule cannot read or is in
// pids, is a problem. The lines of every other pid (the postmaster, the checkpointer, the test's own
// backends) are left out. For each pid in pids, in file order, a transaction window starts at a
// statement, execute or ERROR line
// whose text is one of the four whole openings (the ERROR line is a refused opening's), and ends at the
// next COMMIT or ROLLBACK line, at the next opening, or at the end of the pid's lines. Inside a
// window:
//   - the COMMIT or ROLLBACK line that ends it is left out: it shows the session's own name again,
//     since the SET LOCAL of application_name ended with the transaction;
//   - a line whose text begins with testMark, a statement of the test's own, is left out;
//   - a statement or execute line, or an ERROR line, is one statement, which must show clientName,
//     the opening's line and a refused statement's included: a statement logs its duration only when
//     it ends without an error, so a refused one is counted once, by its ERROR line. A refused
//     opening's ERROR line alone may show another name, since its statement, the opening whole,
//     names the client: the server can refuse the opening before its SET LOCAL of application_name
//     runs, as a left statement_timeout of 50 ms does when it cancels the opening's BEGIN on a slow
//     server (SQLSTATE 57014, "canceling statement due to user request");
//   - a parse or bind line must show clientName, and is not counted, since its statement's execute
//     line or ERROR line counts it. A prepared statement has any name (pgx's stmtcache_<hash>,
//     PgBouncer's PGBOUNCER_<n>, psql's <unnamed>), and one prepared in an earlier transaction logs
//     bind and execute with no parse;
//   - a line the server writes while a statement runs that records no statement (serverNote), such
//     as a parse tree that debug_print_parse writes or a line of trace_sort, must show clientName,
//     and is not counted. That holds after an ERROR line of the window too: the error aborts only
//     the work after the opening's SAVEPOINT, so each SET LOCAL of the opening, application_name's
//     among them, holds until the ROLLBACK the client sends next, and the server writes what it
//     writes for that ROLLBACK, such as its parse tree, under clientName;
//   - a line of any other shape (logStatement) is a problem, a duration with no text among them, and
//     so is a FATAL line, such as the one a left idle_in_transaction_session_timeout writes when it
//     ends the backend before the client's ROLLBACK comes.
//
// A line outside every window is left out: PgBouncer's own statements on a server connection, such
// as the SET of a parameter it tracks before a client's first query, come between windows.
func clientStatementsInLog(jsonlog []byte, pids map[uint32]bool) (statements int, recognized map[uint32]int, other, problems []string) {
	inWindow := map[uint32]bool{}
	recognized = map[uint32]int{}
	number := 0
	for line := range bytes.Lines(jsonlog) {
		number++
		line = bytes.TrimSuffix(line, []byte("\n"))
		var record logRecord
		err := json.Unmarshal(line, &record)
		if err == nil && record.PID == nil {
			err = errors.New("it names no pid")
		}
		if err != nil {
			if match := pidField.FindSubmatch(line); match == nil {
				problems = append(problems, fmt.Sprintf("line %d is not one JSON object with a pid, so the rule cannot tell whose it is (%v): %s",
					number, err, excerpt(line)))
			} else if pid, perr := strconv.ParseUint(string(match[1]), 10, 32); perr != nil || pids[uint32(pid)] {
				problems = append(problems, fmt.Sprintf("line %d (pid %s) is not one JSON object (%v): %s", number, match[1], err, excerpt(line)))
			}
			continue
		}
		pid := *record.PID
		if !pids[pid] {
			continue
		}
		step, text, ok := logStatement(record)
		counted := ok && step != "parse" && step != "bind"
		opening := counted && isOpening(text)
		switch {
		case counted && isOpening(text):
			recognized[pid]++
			inWindow[pid] = true
		case counted && endsTransaction(text):
			inWindow[pid] = false
			continue
		}
		if !inWindow[pid] {
			continue
		}
		named := record.ApplicationName != nil && *record.ApplicationName == clientName
		where := fmt.Sprintf("line %d (pid %d)", number, pid)
		switch {
		case !ok && serverNote(record):
			if !named {
				problems = append(problems, fmt.Sprintf("%s: the server's %s line %s shows %s, want %q", where, record.Severity,
					shown(record.Message), shownName(record), clientName))
			}
		case !ok:
			problems = append(problems, fmt.Sprintf("%s is in a transaction of the client and has no shape the rule reads: error_severity %q, message %s",
				where, record.Severity, shown(record.Message)))
		case strings.HasPrefix(text, testMark):
		case !counted:
			if !named {
				problems = append(problems, fmt.Sprintf("%s: the %s line of %s shows %s, want %q", where, step, shown(text), shownName(record), clientName))
			}
		default:
			statements++
			if !named && !(opening && step == "ERROR") {
				other = append(other, fmt.Sprintf("%s: the %s line of %s shows %s", where, step, shown(text), shownName(record)))
			}
		}
	}
	return statements, recognized, other, problems
}

// logFixture is PostgreSQL 16.16's jsonlog from four psql sessions using the current 16 openings.
// The image's startup probe was removed; all four sessions' records are kept.
var logFixture = filepath.Join("testdata", "pg16-statement-log.jsonl")

// fixtureSessions are the four psql sessions of logFixture, in its order, each with the
// opening it sends first and what the log rule must count in it: its statements, and how many of
// them show an application_name other than clientName.
//
// Session 1 sends OpenWrite, the bound SELECT, the refused SELECT 1/0 and COMMIT: 3 statements, the
// opening's statement line, the SELECT's execute line (its parse and bind lines are not counted)
// and the refusal's ERROR line, which logged no duration line and shows legion-session-client, as
// the opening set it, so 0 under another name; COMMIT shows psql and is left out. Session 2 sends
// OpenRead, the bound SELECT twice and ROLLBACK: 3, the opening's line and two execute lines, 0
// under another name. Session 3 sends OpenRead, SET LOCAL application_name = 'another-client',
// SELECT 1 and ROLLBACK: 3, of which the last 2 show another-client. Session 4 sends OpenRead, a
// statement marked /* left-setting-test */ and COMMIT: 1, the opening's line, since the marked
// statement is the test's own and left out.
var fixtureSessions = []struct {
	opening           string
	statements, other int
}{
	{OpenWrite, 3, 0},
	{OpenRead, 3, 0},
	{OpenRead, 3, 2},
	{OpenRead, 1, 0},
}

// The log rule of TestTheClientHoldsUnderEveryLeftSetting (clientStatementsInLog) finds each
// statement of the client in a real PostgreSQL 16 jsonlog, logFixture, with the name it showed. The
// client's pids are the fixture's client backends, the four psql sessions of its header, each of
// which opens with an opening of open.go whole. Over the fixture as captured, for each session alone
// and for the four together, the rule counts exactly fixtureSessions' statements: the openings, the
// executes and the refused statement under legion-session-client, the COMMIT, ROLLBACK and marked
// lines left out, and the two statements of session 3 under another-client as other. psql sends
// only unnamed bound statements, so a copy of session 1's bind and execute lines renamed to
// stmtcache_0123, with no parse before them, as pgx's cache sends a statement it prepared in an
// earlier transaction, adds one statement under the client's name. A parse tree line the server
// writes in a window under legion-session-client, as debug_print_parse writes one there, is held to
// the name and counts no statement, before the refused statement of session 1 and after it, where
// the server writes it for the ROLLBACK while the opening's SET LOCAL still holds. A refused
// opening's ERROR line with no application_name before session 2's opening, as a left
// statement_timeout that cancels the opening's BEGIN writes one, adds one statement and none under
// another name. The controls are lines the rule must name as problems: a line of a client's pid
// that is not JSON, a line in a window of no shape the rule reads, a bind line under another name,
// a parse tree line under another name before the refused statement and after it, and the FATAL
// line a backend writes when a left idle_in_transaction_session_timeout ends it after that refused
// statement, before the ROLLBACK comes; and statements the rule must count under another name:
// session 2's completed opening and session 1's refused statement, each under psql. A line that is
// not JSON of a pid the client did not use is left out.
func TestTheLogRuleCountsEveryStatementOfTheClientUnderItsName(t *testing.T) {
	captured, err := os.ReadFile(logFixture)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(captured), "\n"), "\n")
	records := make([]logRecord, len(lines))
	type session struct {
		pid   uint32
		lines []int
	}
	var sessions []*session
	byPID := map[uint32]*session{}
	postmaster := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "#") {
			continue
		}
		if err := json.Unmarshal([]byte(line), &records[i]); err != nil || records[i].PID == nil {
			t.Fatalf("line %d of %s is not one JSON object with a pid (%v)", i+1, logFixture, err)
		}
		switch records[i].BackendType {
		case "postmaster":
			if postmaster < 0 {
				postmaster = i
			}
		case "client backend":
			pid := *records[i].PID
			if byPID[pid] == nil {
				byPID[pid] = &session{pid: pid}
				sessions = append(sessions, byPID[pid])
			}
			byPID[pid].lines = append(byPID[pid].lines, i)
		}
	}
	if len(sessions) != len(fixtureSessions) || postmaster < 0 {
		t.Fatalf("%s holds %d client backends and a postmaster line at index %d, want the %d psql sessions of its header and a postmaster",
			logFixture, len(sessions), postmaster, len(fixtureSessions))
	}
	all := map[uint32]bool{}
	var statements, other int
	for n, s := range sessions {
		want := fixtureSessions[n]
		if step, text, ok := logStatement(records[s.lines[0]]); !ok || step != "statement" || text != want.opening {
			t.Fatalf("session %d (pid %d) of %s does not open with open.go's %s whole: the fixture was captured from another open.go, "+
				"so capture it again with this one as its header says", n+1, s.pid, logFixture, shown(want.opening))
		}
		all[s.pid] = true
		statements += want.statements
		other += want.other
	}

	// find is the index of the first line of session n whose step is step and whose text is text,
	// any text where text is empty.
	find := func(n int, step, text string) int {
		for _, i := range sessions[n].lines {
			if got, gotText, ok := logStatement(records[i]); ok && got == step && (text == "" || gotText == text) {
				return i
			}
		}
		t.Fatalf("session %d of %s has no %s line of %q", n+1, logFixture, step, text)
		return -1
	}
	// with is the fixture with inserted written after the line at index after.
	with := func(after int, inserted ...string) []byte {
		return []byte(strings.Join(slices.Insert(slices.Clone(lines), after+1, inserted...), "\n") + "\n")
	}
	// changed is the fixture with the line at index at changed to line.
	changed := func(at int, line string) []byte {
		edited := slices.Clone(lines)
		edited[at] = line
		return []byte(strings.Join(edited, "\n") + "\n")
	}
	// replaced is line with its first old replaced by by; line must hold old.
	replaced := func(line, old, by string) string {
		if !strings.Contains(line, old) {
			t.Fatalf("%s holds no line of %q to change: %s", logFixture, old, excerpt([]byte(line)))
		}
		return strings.Replace(line, old, by, 1)
	}

	setOther, selectOne := find(2, "statement", "SET LOCAL application_name = 'another-client'"), find(2, "statement", "SELECT 1")
	bind, execute, parse := find(0, "bind", ""), find(0, "execute", ""), find(0, "parse", "")
	// tree is session 1's parse line as a parse tree line that debug_print_parse writes, under the
	// application_name name.
	tree := func(name string) string {
		line := replaced(lines[parse], `"message":"`+records[parse].Message+`"`, `"message":"parse tree:","detail":"   {QUERY \n   :commandType 1 \n   }"`)
		return replaced(line, `"application_name":"legion-session-client"`, `"application_name":"`+name+`"`)
	}
	// idleEnd is the FATAL line backend pid writes when its idle_in_transaction_session_timeout ends
	// it in an aborted transaction, as PostgreSQL 16.16 wrote it under the left-settings test.
	idleEnd := func(pid uint32) string {
		return fmt.Sprintf(`{"timestamp":"2026-12-13 05:19:58.102 UTC","user":"legion_client","dbname":"leftset","pid":%d,`+
			`"remote_host":"[local]","ps":"idle in transaction (aborted)","error_severity":"FATAL","state_code":"25P03",`+
			`"message":"terminating connection due to idle-in-transaction timeout","backend_type":"client backend","query_id":0}`, pid)
	}
	// cancelledOpening is the ERROR line backend pid writes when a left statement_timeout of 50 ms
	// cancels the BEGIN of opening on a slow server, before the opening's SET LOCAL of
	// application_name runs, so the line shows the session's own name, which the left-settings test's
	// client leaves unset. PostgreSQL 16.16 at 0.1 CPU wrote it so, ps "BEGIN" and SQLSTATE 57014,
	// once in 2,700 OpenRead openings under a session statement_timeout of 50 ms.
	cancelledOpening := func(pid uint32, opening string) string {
		statement, err := json.Marshal(opening)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf(`{"timestamp":"2026-12-14 00:56:59.311 UTC","user":"legion_client","dbname":"leftset","pid":%d,`+
			`"remote_host":"[local]","ps":"BEGIN","error_severity":"ERROR","state_code":"57014",`+
			`"message":"canceling statement due to user request","statement":%s,"backend_type":"client backend","query_id":0}`, pid, statement)
	}
	opening2, refused := sessions[1].lines[0], find(0, "ERROR", "")
	// underPsql is the line at index at under the application_name psql in place of the client's.
	underPsql := func(at int) string {
		return replaced(lines[at], `"application_name":"legion-session-client"`, `"application_name":"psql"`)
	}
	_, bound, _ := logStatement(records[find(1, "execute", "")])
	type row struct {
		name       string
		jsonlog    []byte
		pids       map[uint32]bool
		statements int
		other      int
		otherLines []int
		problem    string
	}
	var rows []row
	for n, s := range sessions {
		r := row{name: fmt.Sprintf("as captured, session %d alone", n+1), jsonlog: captured, pids: map[uint32]bool{s.pid: true},
			statements: fixtureSessions[n].statements, other: fixtureSessions[n].other}
		if n == 2 {
			r.otherLines = []int{setOther + 1, selectOne + 1}
		}
		rows = append(rows, r)
	}
	rows = append(rows,
		row{name: "as captured, the four sessions", jsonlog: captured, pids: all,
			statements: statements, other: other, otherLines: []int{setOther + 1, selectOne + 1}},
		row{name: "a statement pgx prepared in an earlier transaction, bound and run as stmtcache_0123 with no parse",
			jsonlog: with(execute,
				replaced(lines[bind], "bind <unnamed>:", "bind stmtcache_0123:"),
				replaced(lines[execute], "execute <unnamed>:", "execute stmtcache_0123:")),
			pids: all, statements: statements + 1, other: other},
		row{name: "control: a line of a client's pid that is not JSON",
			jsonlog: with(selectOne, lines[selectOne][:len(lines[selectOne])/2]),
			pids:    all, statements: statements, other: other,
			problem: fmt.Sprintf("line %d (pid %d) is not one JSON object", selectOne+2, sessions[2].pid)},
		row{name: "a line of the postmaster that is not JSON is left out",
			jsonlog: with(postmaster, lines[postmaster][:len(lines[postmaster])/2]),
			pids:    all, statements: statements, other: other},
		row{name: "control: a line in a window of no shape the rule reads, a duration with no statement",
			jsonlog: with(find(1, "execute", ""), replaced(lines[find(1, "execute", "")], "  execute <unnamed>: "+bound, "")),
			pids:    all, statements: statements, other: other,
			problem: fmt.Sprintf("line %d (pid %d) is in a transaction of the client and has no shape the rule reads", find(1, "execute", "")+2, sessions[1].pid)},
		row{name: "control: a bind line in a window under another name",
			jsonlog: with(find(1, "bind", ""), replaced(lines[find(1, "bind", "")], `"application_name":"legion-session-client"`, `"application_name":"psql"`)),
			pids:    all, statements: statements, other: other,
			problem: fmt.Sprintf(`line %d (pid %d): the bind line of %q shows application_name "psql"`, find(1, "bind", "")+2, sessions[1].pid, bound)},
		row{name: "a parse tree line in a window under the client's name, as debug_print_parse writes one, counts no statement",
			jsonlog: with(parse, tree(clientName)), pids: all, statements: statements, other: other},
		row{name: "control: a parse tree line in a window under another name",
			jsonlog: with(parse, tree("psql")), pids: all, statements: statements, other: other,
			problem: fmt.Sprintf(`line %d (pid %d): the server's LOG line "parse tree:" shows application_name "psql"`, parse+2, sessions[0].pid)},
		row{name: "a parse tree line after the refused statement under the client's name, the ROLLBACK's, counts no statement",
			jsonlog: with(find(0, "ERROR", ""), tree(clientName)), pids: all, statements: statements, other: other},
		row{name: "control: a parse tree line after the refused statement under the session's name",
			jsonlog: with(find(0, "ERROR", ""), tree("psql")), pids: all, statements: statements, other: other,
			problem: fmt.Sprintf(`line %d (pid %d): the server's LOG line "parse tree:" shows application_name "psql"`, find(0, "ERROR", "")+2, sessions[0].pid)},
		row{name: "control: the server's end of the backend by its idle_in_transaction_session_timeout after the refused statement",
			jsonlog: with(find(0, "ERROR", ""), idleEnd(sessions[0].pid)), pids: all, statements: statements, other: other,
			problem: fmt.Sprintf(`line %d (pid %d) is in a transaction of the client and has no shape the rule reads: error_severity "FATAL"`,
				find(0, "ERROR", "")+2, sessions[0].pid)},
		row{name: "a refused opening's ERROR line with no application_name, as a statement_timeout that cancels its BEGIN writes it, " +
			"counts the opening",
			jsonlog: with(opening2-1, cancelledOpening(sessions[1].pid, OpenRead)), pids: all, statements: statements + 1, other: other,
			otherLines: []int{setOther + 2, selectOne + 2}},
		row{name: "control: a completed opening's statement line under another name",
			jsonlog: changed(opening2, underPsql(opening2)), pids: all, statements: statements, other: other + 1,
			otherLines: []int{opening2 + 1, setOther + 1, selectOne + 1}},
		row{name: "control: a refused statement of the work under another name",
			jsonlog: changed(refused, underPsql(refused)), pids: all, statements: statements, other: other + 1,
			otherLines: []int{refused + 1, setOther + 1, selectOne + 1}},
	)
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			statements, _, other, problems := clientStatementsInLog(r.jsonlog, r.pids)
			t.Logf("statements=%d other-name=%d problems=%d", statements, len(other), len(problems))
			for _, entry := range other {
				t.Logf("other name: %s", entry)
			}
			for _, entry := range problems {
				t.Logf("problem: %s", entry)
			}
			if statements != r.statements {
				t.Errorf("the rule counted %d statements of the client, want %d", statements, r.statements)
			}
			if len(other) != r.other {
				t.Errorf("the rule found %d statements under another name, want %d", len(other), r.other)
			}
			for i, number := range r.otherLines {
				if i < len(other) && !strings.HasPrefix(other[i], fmt.Sprintf("line %d ", number)) {
					t.Errorf("statement %d under another name is %s, want line %d", i+1, other[i], number)
				}
			}
			switch {
			case r.problem == "" && len(problems) > 0:
				t.Errorf("the rule named %d problems, want none", len(problems))
			case r.problem != "" && (len(problems) != 1 || !strings.HasPrefix(problems[0], r.problem)):
				t.Errorf("the rule named %d problems, want one that starts %q", len(problems), r.problem)
			}
		})
	}
}

// holdOpenings is the completeness check of the live matrix.
// Statement totals cannot substitute for it: losing one opening loses that whole window.
func holdOpenings(recognized map[uint32]int, sent int) string {
	count := 0
	for _, n := range recognized {
		count += n
	}
	if count != sent {
		return fmt.Sprintf("the server's log recognized %d openings, want %d sent by the client; per backend %v", count, sent, recognized)
	}
	return ""
}
