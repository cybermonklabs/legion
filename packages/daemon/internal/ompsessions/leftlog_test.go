package ompsessions

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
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
	Code            string  `json:"state_code"`
	Message         string  `json:"message"`
	Database        string  `json:"dbname"`
	Statement       *string `json:"statement"`
	State           string  `json:"ps"`
}

// idleInTransactionEnd is the SQLSTATE of the FATAL line a backend writes when its
// idle_in_transaction_session_timeout ends it (ERRCODE_IDLE_IN_TRANSACTION_SESSION_TIMEOUT).
const idleInTransactionEnd = "25P03"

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
//     it ends without an error, so a refused one is counted once, by its ERROR line;
//   - a parse or bind line must show clientName, and is not counted, since its statement's execute
//     line or ERROR line counts it. A prepared statement has any name (pgx's stmtcache_<hash>,
//     PgBouncer's PGBOUNCER_<n>, psql's <unnamed>), and one prepared in an earlier transaction logs
//     bind and execute with no parse;
//   - a line the server writes while a statement runs that records no statement (serverNote), such
//     as a parse tree that debug_print_parse writes or a line of trace_sort, must show clientName,
//     and is not counted, but for one after an ERROR line of the window: the error aborted the
//     transaction, and the abort set each SET LOCAL of it back, application_name's among them
//     (AbortTransaction's AtEOXact_GUC in src/backend/access/transam/xact.c at REL_16_16), so the
//     server writes what it writes for the ROLLBACK the client sends next, such as that statement's
//     parse tree, under the session's own name, and the rule leaves it out as it leaves out the
//     ROLLBACK line; a statement or an ERROR line there still counts, and must show clientName;
//   - a FATAL line of idleInTransactionEnd after an ERROR line of the window ends the window: the
//     abort set the opening's idle_in_transaction_session_timeout back too, so a left one ended the
//     backend before the client's ROLLBACK came (endedAborted), and the line records no statement;
//   - a line of any other shape (logStatement) is a problem, a duration with no text among them.
//
// A line outside every window is left out: PgBouncer's own statements on a server connection, such
// as the SET of a parameter it tracks before a client's first query, come between windows.
func clientStatementsInLog(jsonlog []byte, pids map[uint32]bool) (statements int, recognized map[uint32]int, other, problems []string) {
	inWindow, aborted := map[uint32]bool{}, map[uint32]bool{}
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
		switch {
		case counted && isOpening(text):
			recognized[pid]++
			inWindow[pid], aborted[pid] = true, false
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
		case !ok && aborted[pid] && record.Severity == "FATAL" && record.Code == idleInTransactionEnd:
			inWindow[pid] = false
		case !ok && serverNote(record):
			if !named && !aborted[pid] {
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
			if !named {
				other = append(other, fmt.Sprintf("%s: the %s line of %s shows %s", where, step, shown(text), shownName(record)))
			}
		}
		// An ERROR line, the test's own included, aborts the transaction, so what the server writes
		// after it for the ROLLBACK shows the session's own name.
		aborted[pid] = aborted[pid] || step == "ERROR"
	}
	return statements, recognized, other, problems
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
