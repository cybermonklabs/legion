//go:build e2e

// What the fork route's proof (fork_route_live_test.go) reads of the controller and of the scratch
// Dispatch, and what it writes to that Dispatch as the person: the controller's journal of its
// GitHub requests, its own copy under its state home and the copy it publishes on the report
// issue (`legion gh-journal`, docs/deployment.md); its turns, read from the claim the daemon keeps
// for it; its restarts, a kill of its process group that the daemon's keeper answers with a
// relaunch; the cards of its transcript; and the scratch Dispatch's records, comments, asks and
// messages, which the controller's fork records and findings are.
package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// forkQuiet is how long the controller stays idle, with no newer turn, before a step reads what
// its turn did: a Dispatch write or a GitHub write its turn made lands before the turn ends, and a
// delivery the turn's end brings starts the next turn within seconds.
const forkQuiet = 45 * time.Second

// ---- the controller's journal -------------------------------------------------------------------

// forkCall is one GitHub request of a journal unit: its sequence, method, host and route as the
// recorder wrote them (`legion gh-journal`, a route with its query's keys alone), the moment it
// started, and the status of its answer, "" for a request the journal records no answer of.
type forkCall struct {
	seq, method, host, route, status string
	started                          time.Time
}

// forkUnit is one unit of the controller's journal: its registration (trigger, subject, the list
// unit a reconcile's unit belongs to, its start), its requests, and whether its close is recorded.
// A list unit is one with no subject and no reconcile unit.
type forkUnit struct {
	id, session, trigger, subject, reconcile string
	started                                  time.Time
	closed                                   bool
	calls                                    []forkCall
}

// list says whether the unit is a reconcile's list unit.
func (u forkUnit) list() bool { return u.subject == "" && u.reconcile == "" }

// requested says whether a call of the unit matches method and a route that starts with prefix.
func (u forkUnit) requested(method, prefix string) bool {
	return slices.ContainsFunc(u.calls, func(c forkCall) bool { return c.method == method && strings.HasPrefix(c.route, prefix) })
}

// forkJournalTime is a journal record's time, contract v9's UTC with six fractional digits.
func forkJournalTime(value string) time.Time {
	at, err := time.Parse("2006-01-02T15:04:05.000000Z", value)
	if err != nil {
		return time.Time{}
	}
	return at
}

// forkUnits reads journal lines into units, keyed by unit ID, oldest registration first. A line
// that is no record, as one a crash cut short, is skipped, as the recorder's close skips one.
func forkUnits(data []byte) []forkUnit {
	byID := map[string]*forkUnit{}
	var order []string
	text := func(record map[string]any, key string) string {
		value, _ := record[key].(string)
		return value
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		var record map[string]any
		if json.Unmarshal(scanner.Bytes(), &record) != nil {
			continue
		}
		id := text(record, "unit_id")
		if id == "" {
			continue
		}
		unit, ok := byID[id]
		if !ok {
			unit = &forkUnit{id: id}
			byID[id] = unit
			order = append(order, id)
		}
		switch text(record, "kind") {
		case "unit_open":
			unit.session, unit.trigger, unit.subject = text(record, "session"), text(record, "trigger"), text(record, "subject")
			unit.reconcile, unit.started = text(record, "reconcile_unit"), forkJournalTime(text(record, "unit_started_at"))
		case "request_start":
			unit.calls = append(unit.calls, forkCall{seq: text(record, "request_seq"), method: text(record, "method"),
				host: text(record, "api_host"), route: text(record, "route"), started: forkJournalTime(text(record, "request_started_at"))})
		case "response":
			for i := range unit.calls {
				if unit.calls[i].seq == text(record, "request_seq") {
					unit.calls[i].status = text(record, "status")
				}
			}
		case "unit_close":
			unit.closed = true
		}
	}
	units := make([]forkUnit, 0, len(order))
	for _, id := range order {
		units = append(units, *byID[id])
	}
	slices.SortStableFunc(units, func(a, b forkUnit) int { return a.started.Compare(b.started) })
	return units
}

// journalDir is the directory of every unit the controller registered, under its state home
// (`legion gh-journal`'s $XDG_STATE_HOME/legion-gh-journal, rigRoleStateHome).
func (f *forkRoute) journalDir() string { return filepath.Join(f.stateHome, "legion-gh-journal") }

// localUnits is every unit of the controller's own journal, read from its state home.
func (f *forkRoute) localUnits() []forkUnit {
	files, _ := filepath.Glob(filepath.Join(f.journalDir(), "*", "journal.jsonl"))
	var all []byte
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		all = append(all, data...)
		if len(data) > 0 && data[len(data)-1] != '\n' {
			all = append(all, '\n')
		}
	}
	return forkUnits(all)
}

// publishedUnits is every unit of the journal the controller published on the report issue, the
// files of today and yesterday (UTC), which its spacing reads (fork-contributions-lists.md,
// "Spacing"). The controller publishes each day's journal as a file (`dispatch artifact --path`),
// whose bytes the text route never answers: the read lists the issue's documents and files
// (GET /api/v1/issues/{key}/artifacts, []artifactRead: model.Artifact's `name`, `slug` and
// `versions[].number`), takes the entry named for the day, and reads its newest version with
// ?download=true, which answers a file's bytes. What each read answered goes to
// controller-journal/published-read.txt, so a run that finds no unit says why.
func (f *forkRoute) publishedUnits() []forkUnit {
	var all []byte
	var report strings.Builder
	fmt.Fprintf(&report, "read at %s\n", clockAt(time.Now()))
	head := func(body []byte) string { return string(body[:min(len(body), 300)]) }
	list := "/api/v1/issues/" + f.keys.report + "/artifacts"
	status, body := f.dispatch(http.MethodGet, list, nil)
	var entries []forkArtifact
	if status != http.StatusOK || json.Unmarshal(body, &entries) != nil {
		fmt.Fprintf(&report, "GET %s = %d, not a list of documents: %s\n", list, status, head(body))
	}
	now := time.Now().UTC()
	for _, day := range []time.Time{now.AddDate(0, 0, -1), now} {
		name := "fork-route-journal-" + day.Format("2006-01-02") + ".jsonl"
		at := slices.IndexFunc(entries, func(entry forkArtifact) bool { return entry.Name == name })
		if at < 0 {
			var names []string
			for _, entry := range entries {
				names = append(names, entry.Name+" ("+entry.Slug+")")
			}
			fmt.Fprintf(&report, "%s: no entry of that name among the %d of %s: %s\n", name, len(entries), f.keys.report, strings.Join(names, ", "))
			continue
		}
		entry := entries[at]
		newest := 0
		for _, version := range entry.Versions {
			newest = max(newest, version.Number)
		}
		if newest == 0 {
			fmt.Fprintf(&report, "%s (slug %s): no version listed\n", name, entry.Slug)
			continue
		}
		version := list + "/" + url.PathEscape(entry.Slug) + "/versions/" + strconv.Itoa(newest) + "?download=true"
		status, body := f.dispatch(http.MethodGet, version, nil)
		if status != http.StatusOK {
			fmt.Fprintf(&report, "GET %s = %d: %s\n", version, status, head(body))
			continue
		}
		units := forkUnits(body)
		fmt.Fprintf(&report, "GET %s = 200, %d bytes, %d units\n", version, len(body), len(units))
		all = append(all, body...)
		all = append(all, '\n')
	}
	dir := filepath.Join(f.evidence, "controller-journal")
	if err := os.MkdirAll(dir, 0o700); err == nil {
		_ = os.WriteFile(filepath.Join(dir, "published-read.txt"), []byte(report.String()), 0o600)
	}
	return forkUnits(all)
}

// forkArtifact is one entry of an issue's documents and files as GET /api/v1/issues/{key}/artifacts
// lists it (model.Artifact): its name, its slug and the number of each of its versions.
type forkArtifact struct {
	Name     string `json:"name"`
	Slug     string `json:"slug"`
	Versions []struct {
		Number int `json:"number"`
	} `json:"versions"`
}

// unitsSince is the units of units registered at or after since that hold keep.
func unitsSince(units []forkUnit, since time.Time, keep func(forkUnit) bool) []forkUnit {
	var kept []forkUnit
	for _, unit := range units {
		if !unit.started.Before(since) && keep(unit) {
			kept = append(kept, unit)
		}
	}
	return kept
}

// subjectOf is the --subject of a unit of one pull request of the drill repository.
func subjectOf(number int) string { return forkRepo + "#" + strconv.Itoa(number) }

// approveCalls is every approval of a run the controller's journal records at or after since.
func (f *forkRoute) approveCalls(since time.Time) []forkCall {
	var calls []forkCall
	for _, unit := range f.localUnits() {
		for _, call := range unit.calls {
			if call.method == http.MethodPost && strings.HasSuffix(call.route, "/approve") && !call.started.Before(since) {
				calls = append(calls, call)
			}
		}
	}
	return calls
}

// awaitReconcile waits for a list unit the controller registered at or after since to close, and
// answers it.
func (f *forkRoute) awaitReconcile(what string, since time.Time, within time.Duration) forkUnit {
	var found forkUnit
	if !testwait.Holds(within, 5*time.Second, func() bool {
		for _, unit := range unitsSince(f.localUnits(), since, forkUnit.list) {
			if unit.closed {
				found = unit
				return true
			}
		}
		return false
	}) {
		f.fails("reconcile", "the controller closed no list unit registered since %s within %s (%s)", clockAt(since), within, what)
	}
	f.note("the list unit %s (%s), registered at %s, made %d requests and closed", found.id, found.trigger, clockAt(found.started), len(found.calls))
	return found
}

// keepJournal copies the controller's journal, its own and the published one, into the evidence,
// so each GitHub answer its units recorded is kept with its time.
func (f *forkRoute) keepJournal() {
	dir := filepath.Join(f.evidence, "controller-journal")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f.t.Logf("keep the controller's journal: %v", err)
		return
	}
	files, _ := filepath.Glob(filepath.Join(f.journalDir(), "*", "journal.jsonl"))
	for _, file := range files {
		if data, err := os.ReadFile(file); err == nil {
			_ = os.WriteFile(filepath.Join(dir, filepath.Base(filepath.Dir(file))+".jsonl"), data, 0o600)
		}
	}
	var published bytes.Buffer
	for _, unit := range f.publishedUnits() {
		fmt.Fprintf(&published, "%s %s %s subject=%q reconcile=%q closed=%v calls=%d\n",
			unit.id, unit.trigger, unit.started.Format(time.RFC3339Nano), unit.subject, unit.reconcile, unit.closed, len(unit.calls))
	}
	_ = os.WriteFile(filepath.Join(dir, "published-units.txt"), published.Bytes(), 0o600)
	// The controller's transcripts, each session file its claim recorded, which the state
	// directory takes with it at the run's end: the commands, answers and record lines a row's
	// triage reads.
	if held, ok := f.controllerClaim(); ok && held.SessionFile != "" {
		f.sessionFiles[held.SessionFile] = true
	}
	for file := range f.sessionFiles {
		if data, err := os.ReadFile(file); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "session-"+filepath.Base(file)), data, 0o600)
		}
	}
}

// ---- the controller's turns and starts ----------------------------------------------------------

// controllerClaim is the controller's claim as the store holds it.
func (f *forkRoute) controllerClaim() (supervise.Claim, bool) {
	held, found, err := f.st.ReadClaim(context.Background(), f.controller)
	if err != nil {
		return supervise.Claim{}, false
	}
	return held, found
}

// awaitQuiet waits for the controller to start a turn at or after since and then to stay idle for
// forkQuiet with no newer turn, and answers the moment it read it idle: what that turn and every
// turn it led to wrote is written by then.
func (f *forkRoute) awaitQuiet(what string, since time.Time, within time.Duration) time.Time {
	var (
		idleSince time.Time
		last      supervise.Claim
	)
	if !testwait.Holds(within, 5*time.Second, func() bool {
		held, found := f.controllerClaim()
		if !found {
			return false
		}
		if held.LastTurnStart != last.LastTurnStart || held.State != supervise.StateIdle || held.LastTurnStart.Before(since) {
			idleSince = time.Time{}
		}
		last = held
		if held.State != supervise.StateIdle || held.LastTurnStart.Before(since) {
			return false
		}
		if idleSince.IsZero() {
			idleSince = time.Now()
		}
		return time.Since(idleSince) >= forkQuiet
	}) {
		f.fails("controller-turn", "the controller ran no turn since %s that ended within %s (%s): its claim reads %s, its last turn started %s",
			clockAt(since), within, what, last.State, clockAt(last.LastTurnStart))
	}
	f.note("the controller's turn from %s is over (%s); it is idle since %s", clockAt(last.LastTurnStart), what, clockAt(idleSince))
	return idleSince
}

// awaitCard waits for an Envoy card of the controller's transcript to name eventID, the listener's
// id of a stored envelope, and answers the session it is in.
func (f *forkRoute) awaitCard(eventID string, within time.Duration) string {
	var session string
	if !testwait.Holds(within, 5*time.Second, func() bool {
		held, ok := f.heldClaim(f.controller)
		if !ok {
			return false
		}
		session = held.Session
		return len(rigCards(held.SessionFile, eventID)) > 0
	}) {
		f.fails("fork-lane-delivery", "no Envoy card of the controller's transcript names the event %s within %s", eventID, within)
	}
	f.note("the controller's transcript, session %s, shows the event %s", session, eventID)
	return session
}

// controllerSession is the session the daemon records for the controller's claim now.
func (f *forkRoute) controllerSession() string {
	held, _ := f.heldClaim(f.controller)
	return held.Session
}

// restartController kills the controller's process group, as a person ends a process on its node,
// and waits for the daemon's keeper to relaunch it and for the relaunched pane to hold a session.
// With fresh it kills the relaunch too before its first turn ends, so the launch after it starts a
// fresh session (the controller keeper's rule: the launch after the session's second end in a row
// with no finished turn between starts a fresh one), and holds the new session to differ from the
// old one. It answers the session before and after, and when the relaunch held its session.
func (f *forkRoute) restartController(why string, fresh bool) (before, after string, at time.Time) {
	before = f.controllerSession()
	kill := func() *localPane {
		launch := f.rt.current(f.controller)
		if launch == nil || !launch.running() {
			f.fails("controller-restart", "the controller has no running launch to end (%s)", why)
		}
		if err := killGroup(launch.pid); err != nil {
			f.fails("controller-restart", "kill the controller's process group %d: %v", launch.pid, err)
		}
		f.note("killed the controller's process group %d at %s (%s)", launch.pid, clockAt(time.Now()), why)
		return launch
	}
	relaunched := func(old *localPane) *localPane {
		var launch *localPane
		if !testwait.Holds(5*time.Minute, time.Second, func() bool {
			launch = f.rt.current(f.controller)
			return launch != nil && launch != old && launch.running()
		}) {
			f.fails("controller-restart", "the daemon relaunched no controller within 5m of the kill (%s)", why)
		}
		return launch
	}
	launch := relaunched(kill())
	if fresh {
		launch = relaunched(kill())
	}
	if !testwait.Holds(paneReady, time.Second, func() bool {
		after = f.controllerSession()
		return after != "" && (!fresh || after != before)
	}) {
		f.fails("controller-restart", "the relaunched controller (pid %d) holds session %q, want a session (fresh %v, before %q)", launch.pid, after, fresh, before)
	}
	at = time.Now()
	f.note("the controller runs again as pid %d in session %s (it was %s; fresh %v)", launch.pid, after, before, fresh)
	return before, after, at
}

// subscribedAt is the listener's own line for the subscribe that gave session the fork lane
// (`listener subscribe`, which names the session and its topics), and false where the listener
// wrote none.
func (f *forkRoute) subscribedAt(session string) (string, bool) {
	for line := range strings.Lines(f.listener.Output()) {
		if strings.Contains(line, "listener subscribe") && strings.Contains(line, session) && strings.Contains(line, forkLane+"*") {
			return strings.TrimSpace(line), true
		}
	}
	return "", false
}

// awaitLane waits for the controller's current session to follow the fork lane before the
// harness puts an envelope on it (what). A started session, fresh or resumed, follows nothing
// until its start subscribes (fork-contributions.md step 2), and an envelope stored before that
// reaches no card of it: a reconcile recovers that event (row S6 proves it for an event never
// delivered), and a row that means to drive a card would wait for one that never comes.
func (f *forkRoute) awaitLane(what string) {
	f.t.Helper()
	var session string
	if !testwait.Holds(forkTurnBound, 2*time.Second, func() bool {
		held, ok := f.heldClaim(f.controller)
		if !ok || held.SessionFile == "" {
			return false
		}
		session = held.Session
		return followsLane(held.SessionFile)
	}) {
		f.fails("fork-lane-subscription", "the controller's session %s follows no %s* within %s, before %s", session, forkLane, forkTurnBound, what)
	}
}

// followsLane is whether the newest topics the session file at path records its session follows
// (Pi Envoy's `envoy-consumer-state` entries that carry `follows`, which a start writes empty and
// each subscribe writes again) hold the fork lane.
func followsLane(path string) bool {
	body, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var follows map[string]json.RawMessage
	for line := range bytes.Lines(body) {
		var entry struct {
			CustomType string `json:"customType"`
			Data       struct {
				Follows map[string]json.RawMessage `json:"follows"`
			} `json:"data"`
		}
		if !bytes.Contains(line, []byte(`"envoy-consumer-state"`)) || json.Unmarshal(line, &entry) != nil {
			continue
		}
		if entry.CustomType == "envoy-consumer-state" && entry.Data.Follows != nil {
			follows = entry.Data.Follows
		}
	}
	_, ok := follows[forkLane+"*"]
	return ok
}

// ---- the scratch Dispatch, as the person --------------------------------------------------------

// forkPerson is the person the harness writes the scratch Dispatch as: the header identity the
// scratch server trusts (DISPATCH_IDENTITY=header:X-Dispatch-User).
const forkPerson = "fork-route-harness"

// dispatch makes one request of the scratch Dispatch as the person, and answers its status and
// body; a request that gets no answer fails the running step.
func (f *forkRoute) dispatch(method, path string, body any) (int, []byte) {
	f.t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			f.t.Fatalf("encode the body of %s %s: %v", method, path, err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, f.scratch.base+path, reader)
	if err != nil {
		f.t.Fatalf("build %s %s: %v", method, path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", forkPerson)
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		f.t.Fatalf("%s %s on the scratch Dispatch: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		f.t.Fatalf("read the answer to %s %s: %v", method, path, err)
	}
	return response.StatusCode, answer
}

// dispatchWant is dispatch for a request that must answer want, decoded into out where out is not
// nil.
func (f *forkRoute) dispatchWant(method, path string, body any, want int, out any) {
	f.t.Helper()
	status, answer := f.dispatch(method, path, body)
	if status != want {
		f.t.Fatalf("%s %s on the scratch Dispatch = %d %s, want %d", method, path, status, answer, want)
	}
	if out != nil {
		if err := json.Unmarshal(answer, out); err != nil {
			f.t.Fatalf("decode the answer to %s %s %s: %v", method, path, answer, err)
		}
	}
}

// createIssue makes one issue of the scratch project as the person and answers its key.
func (f *forkRoute) createIssue(title string) string {
	f.t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	f.dispatchWant(http.MethodPost, "/api/v1/issues", map[string]any{"project": forkProject, "title": title}, http.StatusCreated, &created)
	return created.Key
}

// comment posts one comment on key as the person and answers its id.
func (f *forkRoute) comment(key, body string) string {
	f.t.Helper()
	var created struct {
		ID string `json:"id"`
	}
	f.dispatchWant(http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": body}, http.StatusCreated, &created)
	f.harnessComments[created.ID] = true
	return created.ID
}

// uploadDocument writes a new version of the project document name, as the person.
func (f *forkRoute) uploadDocument(name, content string) {
	f.t.Helper()
	f.dispatchWant(http.MethodPost, "/api/v1/projects/"+forkProject+"/artifacts", map[string]any{"name": name, "content": content}, http.StatusCreated, nil)
}

// forkNote is one comment, message or ask of a scratch issue: its id, its text and when it was
// made.
type forkNote struct {
	id, text string
	at       time.Time
}

// notesOf is every comment, every message and every ask of key that the harness did not write,
// made at or after since, oldest first. A list the scratch Dispatch does not answer is no note.
func (f *forkRoute) notesOf(key string, since time.Time) []forkNote {
	var notes []forkNote
	for _, list := range []string{"comments", "messages", "asks"} {
		status, body := f.dispatch(http.MethodGet, "/api/v1/issues/"+key+"/"+list, nil)
		if status != http.StatusOK {
			continue
		}
		var rows []map[string]any
		if json.Unmarshal(body, &rows) != nil {
			var page struct {
				Items []map[string]any `json:"items"`
			}
			if json.Unmarshal(body, &page) != nil {
				continue
			}
			rows = page.Items
		}
		for _, row := range rows {
			id, _ := row["id"].(string)
			if f.harnessComments[id] {
				continue
			}
			text := ""
			for _, field := range []string{"body", "question", "text"} {
				if value, ok := row[field].(string); ok && value != "" {
					text = value
					break
				}
			}
			raw, _ := json.Marshal(row)
			if text == "" {
				text = string(raw)
			}
			created, _ := row["created_at"].(string)
			at, _ := time.Parse(time.RFC3339Nano, created)
			if at.Before(since) {
				continue
			}
			notes = append(notes, forkNote{id: id, text: text, at: at})
		}
	}
	slices.SortStableFunc(notes, func(a, b forkNote) int { return a.at.Compare(b.at) })
	return notes
}

// notesNaming is the notes of notesOf(key, since) whose text holds every one of words, compared
// without regard to case.
func (f *forkRoute) notesNaming(key string, since time.Time, words ...string) []forkNote {
	var kept []forkNote
	for _, note := range f.notesOf(key, since) {
		lower := strings.ToLower(note.text)
		if !slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(lower, strings.ToLower(word)) }) {
			kept = append(kept, note)
		}
	}
	return kept
}

// forkRecord is the fork record of one pull request as the scratch Dispatch holds it.
type forkRecord struct {
	key, status string
	labels      []string
	route       *string
	parent      *string
}

// recordOf is the fork record of the drill repository's pull request number, found by its
// external reference, and false where the scratch Dispatch holds none.
func (f *forkRoute) recordOf(number int) (forkRecord, bool) {
	status, body := f.dispatch(http.MethodGet, "/api/v1/issues/resolve?ref="+url.QueryEscape(subjectOf(number)), nil)
	if status != http.StatusOK {
		return forkRecord{}, false
	}
	var resolved struct {
		Key string `json:"key"`
	}
	if json.Unmarshal(body, &resolved) != nil || resolved.Key == "" {
		return forkRecord{}, false
	}
	var issue struct {
		Status string   `json:"status"`
		Labels []string `json:"labels"`
		Route  *string  `json:"route"`
		Parent *string  `json:"parent"`
	}
	f.dispatchWant(http.MethodGet, "/api/v1/issues/"+resolved.Key, nil, http.StatusOK, &issue)
	return forkRecord{key: resolved.Key, status: issue.Status, labels: issue.Labels, route: issue.Route, parent: issue.Parent}, true
}

// awaitRecord waits for the fork record of number to exist and to hold want, and answers it.
func (f *forkRoute) awaitRecord(number int, within time.Duration, want func(forkRecord) bool) forkRecord {
	var record forkRecord
	var found bool
	if !testwait.Holds(within, 5*time.Second, func() bool {
		record, found = f.recordOf(number)
		return found && want(record)
	}) {
		f.fails("fork-record", "the scratch Dispatch holds no fork record of #%d as the row wants within %s (found %v: %+v)", number, within, found, record)
	}
	return record
}

// recordLines is every comment of the fork record of number, each one line of the lists file's
// record (fork-contributions-lists.md, "Due"), oldest first.
func (f *forkRoute) recordLines(number int) []string {
	record, found := f.recordOf(number)
	if !found {
		return nil
	}
	var lines []string
	for _, note := range f.notesOf(record.key, time.Time{}) {
		lines = append(lines, strings.TrimSpace(note.text))
	}
	return lines
}

// recordLinesWith is the lines of recordLines(number) that start with prefix.
func (f *forkRoute) recordLinesWith(number int, prefix string) []string {
	var kept []string
	for _, line := range f.recordLines(number) {
		if strings.HasPrefix(line, prefix) {
			kept = append(kept, line)
		}
	}
	return kept
}

// recordKind is the lines of recordLines(number) of kind, the word each line opens with
// (fork-contributions-lists.md, "The fork record"), that name sha, or every one of kind where sha
// is "".
func (f *forkRoute) recordKind(number int, kind, sha string) []string {
	var kept []string
	for _, line := range f.recordLines(number) {
		if first, _, _ := strings.Cut(line, " "); first == kind && strings.Contains(line, sha) {
			kept = append(kept, line)
		}
	}
	return kept
}
