//go:build e2e

package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// This file is part of the driver of scripts/e2e/legion-state-snapshot.sh
// (legion_state_snapshot_live_test.go): the Dispatch a stage runs (snapshotDispatch), the lines of
// its log, and what a check reads of it, its answers over HTTP and the rows of its database.

// ---- Dispatch -----------------------------------------------------------------------------------

// snapshotDispatch is one Dispatch database and the server over it: the server of one build at a
// time, every start of either build writing into one log (seen), which the checks read back.
type snapshotDispatch struct {
	*scratchDispatch
	run   *snapshotRun
	label string
	build string
	seen  *syncBuffer
	pool  *pgxpool.Pool
}

// startDispatch makes a Dispatch database of the run's own and starts the server of build over it,
// its events on the run's bus; the server's output goes to dispatch-<label>.log too. The database
// starts empty, so the first start migrates it, as a deployment's first release does. Everything
// the server keeps across its restarts is the top-level test's, the socket of its port among them
// (ownPort), since the stage that starts it first is not the last that restarts it.
func (r *snapshotRun) startDispatch(label, build string) *snapshotDispatch {
	r.t.Helper()
	database := testdb.PlainDatabase(r.top, "dispatch_snapshot")
	seen := &syncBuffer{}
	file := evidenceFile(r.top, filepath.Join(r.evidence, "dispatch-"+label+".log"))
	d := &snapshotDispatch{
		scratchDispatch: newScratchDispatch(r.t, r.headRoot, r.programs[snapshotDispatchHeadEnv], database, filepath.Join(r.top.TempDir(), "home")),
		run:             r, label: label, seen: seen,
	}
	if err := os.MkdirAll(d.home, 0o700); err != nil {
		r.t.Fatalf("make Dispatch's home: %v", err)
	}
	d.natsURL = r.natsURL
	d.scratchDispatch.log = io.MultiWriter(file, seen)
	d.socket, d.port = ownPort(r.top)
	d.base = fmt.Sprintf("http://127.0.0.1:%d", d.port)
	r.top.Cleanup(func() {
		d.scratchDispatch.t = r.top
		d.scratchDispatch.stop()
	})
	pool, err := pgxpool.New(context.Background(), database)
	if err != nil {
		r.t.Fatalf("open Dispatch's database: %v", err)
	}
	r.top.Cleanup(pool.Close)
	d.pool = pool
	d.as(build)
	d.begin()
	r.disp = d
	return d
}

// as makes build's server the one the next start runs: its binary, in its own tree's
// packages/envoy.
func (d *snapshotDispatch) as(build string) {
	root, binary := d.run.headRoot, d.run.programs[snapshotDispatchHeadEnv]
	if build == snapshotBuildBase {
		root, binary = d.run.baseRoot, d.run.programs[snapshotDispatchBaseEnv]
	}
	d.build, d.binary = build, binary
	d.dir = filepath.Join(root, "packages", "envoy")
	d.webDist = filepath.Join(root, "packages", "dispatch", "web", "dist")
}

// begin starts the server, marking its start in the log.
func (d *snapshotDispatch) begin() {
	d.t.Helper()
	fmt.Fprintf(d.scratchDispatch.log, "=== legion-state-snapshot: Dispatch of the %s build starts at %s ===\n", d.build, time.Now().UTC().Format(time.RFC3339Nano))
	d.scratchDispatch.start()
	fmt.Printf("   Dispatch of the %s build serves %s (log dispatch-%s.log)\n", d.build, d.base, d.label)
}

// halt stops the server and marks its stop in the log.
func (d *snapshotDispatch) halt() {
	d.t.Helper()
	d.scratchDispatch.stop()
	fmt.Fprintf(d.scratchDispatch.log, "=== legion-state-snapshot: Dispatch of the %s build stopped at %s ===\n", d.build, time.Now().UTC().Format(time.RFC3339Nano))
	fmt.Printf("   Dispatch of the %s build stopped\n", d.build)
}

// restartAs stops the server and starts build's over the same database and port.
func (d *snapshotDispatch) restartAs(build string) {
	d.t.Helper()
	d.halt()
	d.as(build)
	d.begin()
}

// mark is how far the log runs now, for reading only what comes after it.
func (d *snapshotDispatch) mark() int { return len(d.seen.String()) }

// snapshotLogRecord is one line of Dispatch's log, whole and as its attributes.
type snapshotLogRecord struct {
	line  string
	attrs map[string]string
}

// records is each line of the log after mark whose message is msg and whose project is project,
// each "" for any, in order.
func (d *snapshotDispatch) records(mark int, msg, project string) []snapshotLogRecord {
	text := d.seen.String()
	if mark > len(text) {
		mark = len(text)
	}
	var found []snapshotLogRecord
	for line := range strings.Lines(text[mark:]) {
		attrs := snapshotLogAttrs(line)
		if (msg != "" && attrs["msg"] != msg) || (project != "" && attrs["project"] != project) {
			continue
		}
		found = append(found, snapshotLogRecord{line: strings.TrimRight(line, "\n"), attrs: attrs})
	}
	return found
}

// snapshotLogAttrs reads one line of Dispatch's log: slog's text form, key=value with a quoted value
// where it needs quoting, or a JSON object, which some of its loops write.
func snapshotLogAttrs(line string) map[string]string {
	line = strings.TrimSpace(line)
	attrs := map[string]string{}
	if strings.HasPrefix(line, "{") {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) != nil {
			return attrs
		}
		for key, value := range fields {
			if text, ok := value.(string); ok {
				attrs[key] = text
				continue
			}
			encoded, _ := json.Marshal(value)
			attrs[key] = string(encoded)
		}
		return attrs
	}
	for line != "" {
		equals := strings.IndexByte(line, '=')
		space := strings.IndexByte(line, ' ')
		if equals <= 0 || (space >= 0 && space < equals) {
			if space < 0 {
				break
			}
			line = strings.TrimLeft(line[space:], " ")
			continue
		}
		key, rest := line[:equals], line[equals+1:]
		var value string
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				break
			}
			value, _ = strconv.Unquote(quoted)
			rest = rest[len(quoted):]
		} else if end := strings.IndexByte(rest, ' '); end >= 0 {
			value, rest = rest[:end], rest[end:]
		} else {
			value, rest = rest, ""
		}
		attrs[key] = value
		line = strings.TrimLeft(rest, " ")
	}
	return attrs
}

// awaitRecord waits for a line of msg about project after mark that holds (nil for any), records
// every such line it read, and answers the first that holds.
func (r *snapshotRun) awaitRecord(tr *snapshotTranscript, mark int, msg, project, what string, holds func(map[string]string) bool) snapshotLogRecord {
	r.t.Helper()
	var found snapshotLogRecord
	r.within(snapshotWait, what, func() (string, bool) {
		lines := r.disp.records(mark, msg, project)
		for _, line := range lines {
			if holds == nil || holds(line.attrs) {
				found = line
				return line.line, true
			}
		}
		return fmt.Sprintf("%d lines %q of %s, none of them it", len(lines), msg, project), false
	})
	tr.block(fmt.Sprintf("Dispatch's log: %s", what), found.line)
	return found
}

// logExcerpt records every line of msg about project after mark.
func (r *snapshotRun) logExcerpt(tr *snapshotTranscript, mark int, msg, project string) []snapshotLogRecord {
	r.t.Helper()
	lines := r.disp.records(mark, msg, project)
	text := make([]string, len(lines))
	for i, line := range lines {
		text[i] = line.line
	}
	if len(text) == 0 {
		text = []string{"(none)"}
	}
	tr.block(fmt.Sprintf("Dispatch's log: every line %q of %s", msg, cmp.Or(project, "any project")), strings.Join(text, "\n"))
	return lines
}

// get reads path of Dispatch as the person, recording the answer under label.
func (r *snapshotRun) get(tr *snapshotTranscript, label, path string) (int, []byte) {
	r.t.Helper()
	status, body := dispatchAnswerWith(r.t, r.disp.base, http.MethodGet, path, nil, signedInAsThePerson)
	tr.answer(label, http.MethodGet, path, status, body)
	return status, body
}

// send makes one write of Dispatch's as the person, recording the answer under label.
func (r *snapshotRun) send(tr *snapshotTranscript, label, method, path string, body any) (int, []byte) {
	r.t.Helper()
	status, answer := dispatchAnswerWith(r.t, r.disp.base, method, path, body, signedInAsThePerson)
	tr.answer(label, method, path, status, answer)
	return status, answer
}

// daemonSetting reads GET /api/v1/projects/<project>/legion/daemon, which must answer 200, and
// answers its body trimmed.
func (r *snapshotRun) daemonSetting(tr *snapshotTranscript, label, project string) string {
	r.t.Helper()
	status, body := r.get(tr, label, "/api/v1/projects/"+project+"/legion/daemon")
	if status != http.StatusOK {
		r.t.Fatalf("%s: GET /api/v1/projects/%s/legion/daemon answered %d: %s", label, project, status, body)
	}
	return strings.TrimSpace(string(body))
}

// settingRow is project's legion_settings row as Dispatch's database holds it, every column of it
// whatever the build's schema, "" where it holds none.
func (r *snapshotRun) settingRow(tr *snapshotTranscript, project string) string {
	r.t.Helper()
	var row string
	err := r.disp.pool.QueryRow(r.t.Context(), `select to_jsonb(s)::text from legion_settings s where project = $1`, project).Scan(&row)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read %s's legion_settings row: %v", project, err)
	}
	tr.block(fmt.Sprintf("legion_settings row of %s", project), cmp.Or(row, "(no row)"))
	return row
}

// cursorRun is the daemon run Dispatch's cursor of project follows (legion_event_cursors.run), ""
// for none.
func (r *snapshotRun) cursorRun(project string) string {
	r.t.Helper()
	var run *string
	err := r.disp.pool.QueryRow(r.t.Context(), `select run from legion_event_cursors where project = $1`, project).Scan(&run)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read %s's legion_event_cursors row: %v", project, err)
	}
	if run == nil {
		return ""
	}
	return *run
}

// cursorRow records project's legion_event_cursors row, every column of it.
func (r *snapshotRun) cursorRow(tr *snapshotTranscript, label, project string) {
	r.t.Helper()
	var row string
	err := r.disp.pool.QueryRow(r.t.Context(), `select to_jsonb(c)::text from legion_event_cursors c where project = $1`, project).Scan(&row)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read %s's legion_event_cursors row: %v", project, err)
	}
	tr.block(label, cmp.Or(row, "(no row)"))
}

// snapshotBoard is the part of GET /api/v1/projects/{key}/legion/board a check reads: each card's
// key, phase and slot, by column.
type snapshotBoard struct {
	Columns []struct {
		ID    string `json:"id"`
		Cards []struct {
			Key   string `json:"key"`
			Phase string `json:"phase"`
			Slot  *int   `json:"slot"`
		} `json:"cards"`
	} `json:"columns"`
}

// snapshotCard is key's card on the board body: its phase and slot, and whether the board holds it.
func snapshotCard(body []byte, key string) (string, *int, bool) {
	var board snapshotBoard
	if json.Unmarshal(body, &board) != nil {
		return "", nil, false
	}
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			if card.Key == key {
				return card.Phase, card.Slot, true
			}
		}
	}
	return "", nil, false
}

// snapshotErrorCode is the code of one of Dispatch's refusals, {code, error}.
func snapshotErrorCode(body []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &refusal)
	return refusal.Code
}

// awaitBoardCard waits for project's board to answer 200 with key's card at want, with a slot where
// slotted, records that answer and answers it.
func (r *snapshotRun) awaitBoardCard(tr *snapshotTranscript, project, key, want string, slotted bool) []byte {
	r.t.Helper()
	path := "/api/v1/projects/" + project + "/legion/board"
	var body []byte
	var status int
	r.within(snapshotWait, fmt.Sprintf("%s's board to show %s at %s", project, key, want), func() (string, bool) {
		status, body = dispatchAnswerWith(r.t, r.disp.base, http.MethodGet, path, nil, signedInAsThePerson)
		got, slot, found := snapshotCard(body, key)
		return fmt.Sprintf("%d, %s at %q, slot %v", status, key, got, snapshotSlot(slot)),
			status == http.StatusOK && found && got == want && (!slotted || slot != nil)
	})
	got, slot, _ := snapshotCard(body, key)
	tr.answer(fmt.Sprintf("%s's board shows %s at %s, slot %s", project, key, got, snapshotSlot(slot)), http.MethodGet, path, status, body)
	return body
}

func snapshotSlot(slot *int) string {
	if slot == nil {
		return "none"
	}
	return strconv.Itoa(*slot)
}

// snapshotObservation is one row of legion_observations.
type snapshotObservation struct {
	ID    int64
	Issue string
	Field string
	Value string
	At    time.Time
}

// observations is project's legion_observations rows, in the order Dispatch observed them.
func (r *snapshotRun) observations(project string) []snapshotObservation {
	r.t.Helper()
	rows, err := r.disp.pool.Query(r.t.Context(), `select id, issue_key, field, value::text, observed_at
		from legion_observations where project = $1 order by observed_at, id`, project)
	if err != nil {
		r.t.Fatalf("read %s's legion_observations: %v", project, err)
	}
	defer rows.Close()
	var found []snapshotObservation
	for rows.Next() {
		var row snapshotObservation
		if err := rows.Scan(&row.ID, &row.Issue, &row.Field, &row.Value, &row.At); err != nil {
			r.t.Fatalf("read %s's legion_observations: %v", project, err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read %s's legion_observations: %v", project, err)
	}
	return found
}

// recordRows records project's rows, every column of each, in order, and answers them.
func (r *snapshotRun) recordRows(tr *snapshotTranscript, label, project string) []snapshotObservation {
	r.t.Helper()
	rows := r.observations(project)
	lines := []string{"id | issue_key | field | value | observed_at"}
	for _, row := range rows {
		lines = append(lines, fmt.Sprintf("%d | %s | %s | %s | %s", row.ID, row.Issue, row.Field, row.Value, row.At.UTC().Format(time.RFC3339Nano)))
	}
	if len(rows) == 0 {
		lines = append(lines, "(no rows)")
	}
	tr.block(fmt.Sprintf("%s: legion_observations of %s, ordered by observed_at, id", label, project), strings.Join(lines, "\n"))
	return rows
}

// snapshotPhases is each phase the rows record of issue, in order, from its first row at admitted
// on: an issue's history of moves.
func snapshotPhases(rows []snapshotObservation, issue string) []string {
	var phases []string
	for _, row := range rows {
		if row.Issue != issue || row.Field != "phase" {
			continue
		}
		var value string
		if json.Unmarshal([]byte(row.Value), &value) != nil {
			value = row.Value
		}
		if phases == nil && value != snapshotPhaseAdmitted {
			continue
		}
		phases = append(phases, value)
	}
	return phases
}

// snapshotLatest is the newest value the rows record of issue's field, "" for none.
func snapshotLatest(rows []snapshotObservation, issue, field string) string {
	value := ""
	for _, row := range rows {
		if row.Issue == issue && row.Field == field {
			value = row.Value
		}
	}
	return value
}

// awaitPhases waits for project's rows to record exactly want as issue's moves, and records them.
func (r *snapshotRun) awaitPhases(tr *snapshotTranscript, label, project, issue string, want []string) []snapshotObservation {
	r.t.Helper()
	r.within(snapshotWait, fmt.Sprintf("%s's rows to record %s's moves %v", project, issue, want), func() (string, bool) {
		got := snapshotPhases(r.observations(project), issue)
		return fmt.Sprintf("%v", got), slices.Equal(got, want)
	})
	rows := r.recordRows(tr, label, project)
	tr.say("%s: the rows record %s's moves %v, every move the daemon made, in order", label, issue, snapshotPhases(rows, issue))
	return rows
}
