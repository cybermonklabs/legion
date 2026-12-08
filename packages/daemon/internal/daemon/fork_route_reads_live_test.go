//go:build e2e

// What the fork route's proof (fork_route_live_test.go) reads of the controller and of the scratch
// Dispatch, and what it writes to that Dispatch as the person: the controller's journal of its
// GitHub requests, its own copy under its state home and the copy it publishes on the report
// issue (`legion gh-journal`, docs/deployment.md); its turns, read from the claim the daemon keeps
// for it; its restarts, a kill of its process group that the daemon's keeper answers with a
// relaunch; the cards of its transcript; and the scratch Dispatch's records, comments, asks and
// messages, which the controller's fork records and findings are.
package daemon

//ci:reads packages/daemon/cmd/legion/testdata/gh-journal/oracle-*.json* TestForkRouteJournalReadsTheRecordersOracle reads the recorder's independent oracle through ../../cmd/legion/testdata

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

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
	incomplete                               []string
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

// forkUnits keeps damage as an incomplete unit, so missing evidence cannot prove an absence. It
// reads each record as the recorder does (ghJournalObservations in cmd/legion): its RFC 8785 form
// (forkJournalCanonical), one observation for each observation_id, the first one kept and a
// different record under the same ID a conflict. A close is whole only when its
// observation_digest is the digest of the unit's other observations (forkObservationDigest), as
// `legion gh-journal close` writes it (docs/deployment.md), so a record changed, added or removed
// after the close keeps the unit incomplete; and each record's observation_id must be the one the
// recorder gives its kind and sequence.
func forkUnits(data []byte) []forkUnit {
	byID := map[string]*forkUnit{}
	var order []string
	opened := map[string]bool{}
	observed := map[string][]byte{}
	// observations is each unit's observations but its close, which its close's digest covers,
	// and digests the observation_digest each unit's close names.
	observations := map[string]map[string][]byte{}
	digests := map[string]string{}
	text := func(record map[string]any, key string) string {
		value, _ := record[key].(string)
		return value
	}
	unitOf := func(id string) *forkUnit {
		if unit := byID[id]; unit != nil {
			return unit
		}
		unit := &forkUnit{id: id}
		byID[id] = unit
		order = append(order, id)
		return unit
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	line := 0
	for scanner.Scan() {
		line++
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil || record == nil {
			unitOf(fmt.Sprintf("journal line %d", line)).incomplete = []string{"malformed journal line"}
			continue
		}
		id := text(record, "unit_id")
		if id == "" {
			unitOf(fmt.Sprintf("journal line %d", line)).incomplete = []string{"journal record has no unit_id"}
			continue
		}
		unit := unitOf(id)
		observation := text(record, "observation_id")
		canonical, err := forkJournalCanonicalLine(scanner.Bytes())
		switch {
		case observation == "":
			unit.incomplete = append(unit.incomplete, "a "+text(record, "kind")+" record with no observation_id")
		case err != nil:
			unit.incomplete = append(unit.incomplete, "the record "+observation+" has no RFC 8785 form: "+err.Error())
		default:
			if previous, exists := observed[observation]; exists {
				if !bytes.Equal(previous, canonical) {
					unit.incomplete = append(unit.incomplete, "conflicting observation "+observation)
				}
				continue
			}
			observed[observation] = canonical
			if want := forkObservationID(id, record); observation != want {
				unit.incomplete = append(unit.incomplete, fmt.Sprintf("observation_id %s is not the recorder's %s", observation, want))
			}
			// The recorder's digest covers each record of the unit's own ID prefix with a kind.
			if strings.HasPrefix(observation, id+"/") && text(record, "kind") != "" && observation != id+"/close" {
				if observations[id] == nil {
					observations[id] = map[string][]byte{}
				}
				observations[id][observation] = canonical
			}
		}
		switch text(record, "kind") {
		case "unit_open":
			opened[id] = true
			unit.session, unit.trigger, unit.subject = text(record, "session"), text(record, "trigger"), text(record, "subject")
			unit.reconcile, unit.started = text(record, "reconcile_unit"), forkJournalTime(text(record, "unit_started_at"))
			if unit.started.IsZero() {
				unit.incomplete = append(unit.incomplete, "unit_open has no valid start time")
			}
		case "request_start":
			call := forkCall{seq: text(record, "request_seq"), method: text(record, "method"),
				host: text(record, "api_host"), route: text(record, "route"), started: forkJournalTime(text(record, "request_started_at"))}
			if call.seq == "" || call.method == "" || call.host == "" || call.route == "" || call.started.IsZero() {
				unit.incomplete = append(unit.incomplete, "malformed request_start")
			}
			if slices.ContainsFunc(unit.calls, func(c forkCall) bool { return c.seq == call.seq }) {
				unit.incomplete = append(unit.incomplete, "duplicate request_start "+call.seq)
			}
			unit.calls = append(unit.calls, call)
		case "response":
			index := slices.IndexFunc(unit.calls, func(c forkCall) bool { return c.seq == text(record, "request_seq") })
			if index < 0 {
				unit.incomplete = append(unit.incomplete, "response has no request_start: "+text(record, "request_seq"))
				continue
			}
			if unit.calls[index].status != "" || text(record, "status") == "" {
				unit.incomplete = append(unit.incomplete, "duplicate or malformed response: "+text(record, "request_seq"))
			}
			unit.calls[index].status = text(record, "status")
		case "unit_close":
			unit.closed = true
			summary, _ := record["summary"].(map[string]any)
			digests[id] = text(summary, "observation_digest")
			unacknowledged, ok := summary["unacknowledged_ids"].([]any)
			if !ok || len(unacknowledged) != 0 {
				unit.incomplete = append(unit.incomplete, fmt.Sprintf("unit_close unacknowledged_ids: %v", summary["unacknowledged_ids"]))
			}
			responses := 0
			for _, call := range unit.calls {
				if call.status != "" {
					responses++
				}
			}
			expected, countErr := strconv.Atoi(text(summary, "expected_request_count"))
			last, lastErr := strconv.Atoi(text(summary, "last_request_seq"))
			count, responseErr := strconv.Atoi(text(summary, "response_count"))
			if countErr != nil || lastErr != nil || responseErr != nil || expected != len(unit.calls) || last != expected || count != responses || responses != expected {
				unit.incomplete = append(unit.incomplete, fmt.Sprintf("unit_close counts disagree: summary=%v, starts=%d, responses=%d", summary, len(unit.calls), responses))
			}
			for seq := 1; seq <= len(unit.calls); seq++ {
				if !slices.ContainsFunc(unit.calls, func(c forkCall) bool { return c.seq == strconv.Itoa(seq) }) {
					unit.incomplete = append(unit.incomplete, fmt.Sprintf("unit_close lacks request_start %d", seq))
				}
			}
		default:
			unit.incomplete = append(unit.incomplete, "unknown journal record kind "+text(record, "kind"))
		}
	}
	if err := scanner.Err(); err != nil {
		unitOf("journal scanner").incomplete = []string{"scan the journal: " + err.Error()}
	}
	units := make([]forkUnit, 0, len(order))
	for _, id := range order {
		unit := byID[id]
		if !opened[id] {
			unit.incomplete = append(unit.incomplete, "no unit_open")
		}
		if !unit.closed {
			unit.incomplete = append(unit.incomplete, "no unit_close")
		} else if digest, want := digests[id], forkObservationDigest(observations[id]); digest != want {
			unit.incomplete = append(unit.incomplete, fmt.Sprintf("unit_close observation_digest %q is not %s, the digest of its %d other observations",
				digest, want, len(observations[id])))
		}
		units = append(units, *unit)
	}
	slices.SortStableFunc(units, func(a, b forkUnit) int { return a.started.Compare(b.started) })
	return units
}

// forkObservationID is the observation_id the recorder gives record of unit (ghJournalRecord in
// cmd/legion): <unit>/open, <unit>/close, <unit>/<request_seq>/start or <unit>/<request_seq>/response,
// and for a record of another kind any ID of the unit's own, such as a collection_error's
// <unit>/error/<ns>.<pid>, which no request's ID can be.
func forkObservationID(unit string, record map[string]any) string {
	seq, _ := record["request_seq"].(string)
	observation, _ := record["observation_id"].(string)
	switch kind, _ := record["kind"].(string); kind {
	case "unit_open":
		return unit + "/open"
	case "unit_close":
		return unit + "/close"
	case "request_start":
		return unit + "/" + seq + "/start"
	case "response":
		return unit + "/" + seq + "/response"
	default:
		if strings.HasPrefix(observation, unit+"/error/") {
			return observation
		}
		return unit + "/error/<ns>.<pid>"
	}
}

// forkObservationDigest is a close's observation_digest over observations, each by its
// observation_id in its RFC 8785 form: the lowercase hexadecimal SHA-256 of their RFC 8785 array,
// ordered by observation_id in UTF-8 byte order.
func forkObservationDigest(observations map[string][]byte) string {
	ids := slices.Sorted(maps.Keys(observations))
	digest := sha256.New()
	digest.Write([]byte("["))
	for i, id := range ids {
		if i > 0 {
			digest.Write([]byte(","))
		}
		digest.Write(observations[id])
	}
	digest.Write([]byte("]"))
	return hex.EncodeToString(digest.Sum(nil))
}

// forkJournalCanonicalLine is one journal line's record in RFC 8785's JSON Canonicalization
// Scheme, read as the recorder reads a line: one JSON value of UTF-8 text, in which a number has
// no form, since the journal writes every integer as a decimal string.
func forkJournalCanonicalLine(line []byte) ([]byte, error) {
	if !utf8.Valid(line) {
		return nil, errors.New("the line is not UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if decoder.More() {
		return nil, errors.New("the line holds more than one JSON value")
	}
	return forkJournalCanonical(nil, value)
}

// forkJournalCanonical appends value in RFC 8785 form to b: objects with their keys in UTF-16 code
// unit order, no white space, and strings escaped as ECMAScript's JSON.stringify escapes them.
func forkJournalCanonical(b []byte, value any) ([]byte, error) {
	switch v := value.(type) {
	case nil:
		return append(b, "null"...), nil
	case bool:
		return strconv.AppendBool(b, v), nil
	case string:
		return forkJournalString(b, v), nil
	case []any:
		b = append(b, '[')
		for i, item := range v {
			if i > 0 {
				b = append(b, ',')
			}
			var err error
			if b, err = forkJournalCanonical(b, item); err != nil {
				return nil, err
			}
		}
		return append(b, ']'), nil
	case map[string]any:
		// RFC 8785 orders the keys by their UTF-16 code units, each key's computed once.
		type member struct {
			key   string
			units []uint16
		}
		members := make([]member, 0, len(v))
		for key := range v {
			members = append(members, member{key: key, units: utf16.Encode([]rune(key))})
		}
		slices.SortFunc(members, func(x, y member) int { return slices.Compare(x.units, y.units) })
		b = append(b, '{')
		for i, m := range members {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(forkJournalString(b, m.key), ':')
			var err error
			if b, err = forkJournalCanonical(b, v[m.key]); err != nil {
				return nil, err
			}
		}
		return append(b, '}'), nil
	}
	return nil, fmt.Errorf("a value of type %T, which the journal never writes", value)
}

// forkJournalString appends s as RFC 8785 writes a string: the two-character escapes of
// JSON.stringify, \u00XX in lowercase hexadecimal for every other control character, and every
// other character as it is.
func forkJournalString(b []byte, s string) []byte {
	b = append(b, '"')
	for _, r := range s {
		switch r {
		case '"':
			b = append(b, `\"`...)
		case '\\':
			b = append(b, `\\`...)
		case '\b':
			b = append(b, `\b`...)
		case '\f':
			b = append(b, `\f`...)
		case '\n':
			b = append(b, `\n`...)
		case '\r':
			b = append(b, `\r`...)
		case '\t':
			b = append(b, `\t`...)
		default:
			if r < 0x20 {
				b = fmt.Appendf(b, `\u%04x`, r)
			} else {
				b = utf8.AppendRune(b, r)
			}
		}
	}
	return append(b, '"')
}

// journalDir is the directory of every unit the controller registered, under its state home
// (`legion gh-journal`'s $XDG_STATE_HOME/legion-gh-journal, rigRoleStateHome).
func (f *forkRoute) journalDir() string { return filepath.Join(f.stateHome, "legion-gh-journal") }

// localUnits is every unit of the controller's own journal, read from its state home.
func (f *forkRoute) localUnits() []forkUnit {
	entries, err := os.ReadDir(f.journalDir())
	if err != nil {
		return []forkUnit{{id: f.journalDir(), incomplete: []string{"read the journal directory: " + err.Error()}}}
	}
	var units []forkUnit
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		file := filepath.Join(f.journalDir(), entry.Name(), "journal.jsonl")
		data, err := os.ReadFile(file)
		if err != nil {
			units = append(units, forkUnit{id: entry.Name(), incomplete: []string{"read " + file + ": " + err.Error()}})
			continue
		}
		read := forkUnits(data)
		if len(read) == 0 {
			read = []forkUnit{{id: entry.Name(), incomplete: []string{"empty journal " + file}}}
		}
		for _, unit := range read {
			for _, call := range unit.calls {
				if call.status == strconv.Itoa(http.StatusProxyAuthRequired) {
					f.readGrantEnded("the controller's journal unit " + unit.id)
				}
			}
		}
		units = append(units, read...)
	}
	slices.SortStableFunc(units, func(a, b forkUnit) int { return a.started.Compare(b.started) })
	return units
}

// completeEvidence refuses a negative assertion whose journal could have lost the action.
func (f *forkRoute) completeEvidence(assertion string, since time.Time) {
	f.t.Helper()
	f.writeEvidence(assertion, since)
	for _, unit := range f.localUnits() {
		// Damaged lines, missing starts and disagreeing counts have an unknown time range.
		unknownRange := slices.ContainsFunc(unit.incomplete, func(why string) bool { return why != "no unit_close" })
		relevant := unit.started.IsZero() || !unit.started.Before(since) ||
			slices.ContainsFunc(unit.calls, func(c forkCall) bool { return c.started.IsZero() || !c.started.Before(since) })
		if (relevant || unknownRange) && len(unit.incomplete) > 0 {
			f.fails(assertion, "incomplete journal unit %s: %s", unit.id, strings.Join(unit.incomplete, "; "))
		}
	}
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
// lists it (model.Artifact): its name, its slug and each of its versions.
type forkArtifact struct {
	Name     string                `json:"name"`
	Slug     string                `json:"slug"`
	Versions []forkArtifactVersion `json:"versions"`
}

// forkArtifactVersion is one version of a forkArtifact (model.Version): its number, the time
// Dispatch created it and, for a file's version, the sha256 of its bytes.
type forkArtifactVersion struct {
	Number    int     `json:"number"`
	CreatedAt string  `json:"created_at"`
	SHA256    *string `json:"sha256"`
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
		root := strings.TrimSuffix(file, ".jsonl")
		_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || filepath.Ext(path) != ".jsonl" {
				return nil
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			target := filepath.Join(dir, "subagents-"+filepath.Base(root), relative)
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(target, data, 0o600)
		})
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
		f.localUnits()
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
		f.localUnits()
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
// old one. It answers the session before and after, and when the relaunch held its session, and
// records the launch it leaves running and the moment of its last kill (f.launched).
func (f *forkRoute) restartController(why string, fresh bool) (before, after string, at time.Time) {
	before = f.controllerSession()
	kill := func() *localPane {
		launch := f.rt.current(f.controller)
		if f.stoppedLaunch != nil {
			if launch != f.stoppedLaunch {
				f.fails("controller-restart", "the frozen launch was replaced before its owned restart")
			}
			launch = f.stoppedLaunch
		}
		if launch == nil || !launch.running() {
			f.fails("controller-restart", "the controller has no running launch to end (%s)", why)
		}
		f.launched.after = time.Now()
		if sent, err := signalForkLaunch(launch, syscall.SIGKILL); err != nil || !sent {
			f.fails("controller-restart", "kill the exact controller launch %d: sent=%v, %v", launch.pid, sent, err)
		}
		f.stoppedLaunch = nil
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
	f.launched.log = launch.log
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
		f.localUnits()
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

// forkNoteWindow owns its pre-act ids. A later snapshot cannot move an earlier boundary.
// at is only for evidence written on this process's clock, never Dispatch's clock.
type forkNoteWindow struct {
	at  time.Time
	ids map[string]map[string]bool
}

func (f *forkRoute) snapshotNotes(keys ...string) forkNoteWindow {
	window := forkNoteWindow{ids: make(map[string]map[string]bool, len(keys))}
	for _, key := range keys {
		ids := map[string]bool{}
		for _, note := range f.notesOf(key, forkNoteWindow{}) {
			ids[note.id] = true
		}
		window.ids[key] = ids
	}
	window.at = time.Now()
	return window
}

// notesOf excludes the ids in the explicit pre-act window, or reads all notes for a zero window.
// Dispatch's server clock never decides whether an object followed a local act.
func (f *forkRoute) notesOf(key string, before forkNoteWindow) []forkNote {
	if before.ids != nil {
		if _, ok := before.ids[key]; !ok {
			f.fails("dispatch-window", "no pre-act snapshot for %s", key)
		}
	}
	var notes []forkNote
	for _, list := range []string{"comments", "messages", "asks"} {
		route := "/api/v1/issues/" + key + "/" + list
		status, body := f.dispatch(http.MethodGet, route, nil)
		if status != http.StatusOK {
			f.fails("dispatch-evidence", "incomplete Dispatch evidence: GET %s = %d %s", route, status, body)
		}
		read, err := decodeDispatchNotes(route, body, f.harnessComments, time.Time{})
		if err != nil {
			f.fails("dispatch-evidence", "incomplete Dispatch evidence: %v", err)
		}
		for _, note := range read {
			if !before.ids[key][note.id] {
				notes = append(notes, note)
			}
		}
	}
	slices.SortStableFunc(notes, func(a, b forkNote) int { return a.at.Compare(b.at) })
	return notes
}

// decodeDispatchNotes reads flat notes or v1 message threads, including their replies.
// A malformed note or replies list fails the read rather than proving an action absent.
func decodeDispatchNotes(route string, body []byte, skip map[string]bool, since time.Time) ([]forkNote, error) {
	var rows []map[string]any
	if json.Unmarshal(body, &rows) != nil || rows == nil {
		var page struct {
			Items *[]map[string]any `json:"items"`
		}
		if err := json.Unmarshal(body, &page); err != nil || page.Items == nil {
			return nil, fmt.Errorf("GET %s is no note list: %s (%v)", route, body, err)
		}
		rows = *page.Items
	}
	var notes []forkNote
	add := func(item map[string]any) error {
		id, _ := item["id"].(string)
		if skip[id] {
			return nil
		}
		created, _ := item["created_at"].(string)
		at, err := time.Parse(time.RFC3339Nano, created)
		if id == "" || err != nil || at.IsZero() {
			raw, _ := json.Marshal(item)
			return fmt.Errorf("GET %s has a note without a valid id or created_at: %s", route, raw)
		}
		if at.Before(since) {
			return nil
		}
		text := ""
		for _, field := range []string{"body", "question", "text"} {
			if value, ok := item[field].(string); ok && value != "" {
				text = value
				break
			}
		}
		if text == "" {
			raw, _ := json.Marshal(item)
			text = string(raw)
		}
		notes = append(notes, forkNote{id: id, text: text, at: at})
		return nil
	}
	for _, row := range rows {
		message, thread := row["message"].(map[string]any)
		_, hasID := row["id"]
		if !thread || hasID {
			if err := add(row); err != nil {
				return nil, err
			}
			continue
		}
		if err := add(message); err != nil {
			return nil, err
		}
		if row["replies"] == nil {
			continue
		}
		replies, ok := row["replies"].([]any)
		if !ok {
			raw, _ := json.Marshal(row)
			return nil, fmt.Errorf("GET %s has a message thread without a valid replies array: %s", route, raw)
		}
		for _, reply := range replies {
			item, ok := reply.(map[string]any)
			if !ok {
				raw, _ := json.Marshal(reply)
				return nil, fmt.Errorf("GET %s has a reply that is not an object: %s", route, raw)
			}
			if err := add(item); err != nil {
				return nil, err
			}
		}
	}
	return notes, nil
}

// notesNaming keeps new notes whose text holds every word, compared without regard to case.
func (f *forkRoute) notesNaming(key string, before forkNoteWindow, words ...string) []forkNote {
	var kept []forkNote
	for _, note := range f.notesOf(key, before) {
		if says(note.text, words...) {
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
	if status == http.StatusNotFound {
		return forkRecord{}, false
	}
	if status != http.StatusOK {
		f.fails("dispatch-evidence", "incomplete Dispatch evidence: resolve %s = %d %s", subjectOf(number), status, body)
	}
	var resolved struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(body, &resolved); err != nil || resolved.Key == "" {
		f.fails("dispatch-evidence", "incomplete Dispatch evidence: resolve %s names no key: %s (%v)", subjectOf(number), body, err)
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
		f.localUnits()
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
	for _, note := range f.notesOf(record.key, forkNoteWindow{}) {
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
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == kind && (sha == "" || fields[1] == sha) {
			if slices.Contains([]string{"pending", "decision", "notice", "verdict", "superseded"}, kind) {
				if _, err := parseForkProtocolLine(line); err != nil {
					f.fails("record-protocol", "%v", err)
				}
			}
			kept = append(kept, line)
		}
	}
	return kept
}

// A damaged journal is evidence of an unknown result, never of an absent action. A unit is whole
// only with the recorder's identities and a close whose digest covers every other observation: a
// record changed, added or left without its identity after the close keeps it incomplete, while
// one record written twice in another key order is still one observation.
func TestForkRouteJournalKeepsIncompleteEvidence(t *testing.T) {
	t.Parallel()
	open := `{"kind":"unit_open","observation_id":"u/open","unit_id":"u","unit_started_at":"2026-01-01T00:00:00.000000Z"}` + "\n"
	start := `{"kind":"request_start","observation_id":"u/1/start","unit_id":"u","request_seq":"1","method":"POST","api_host":"api.github.com","route":"/repos/o/r/actions/runs/1/approve","request_started_at":"2026-01-01T00:00:01.000000Z"}` + "\n"
	response := `{"kind":"response","observation_id":"u/1/response","unit_id":"u","request_seq":"1","status":"201"}` + "\n"
	digest := forkOracleDigest(t, open, start, response)
	close := `{"kind":"unit_close","observation_id":"u/close","unit_id":"u","summary":{"observation_digest":"` + digest +
		`","expected_request_count":"1","last_request_seq":"1","response_count":"1","unacknowledged_ids":[]}}` + "\n"
	whole := open + start + response + close
	later := `{"kind":"request_start","observation_id":"u/2/start","unit_id":"u","request_seq":"2","method":"POST","api_host":"api.github.com","route":"/repos/o/r/actions/runs/2/approve","request_started_at":"2026-01-01T00:00:02.000000Z"}` + "\n"
	reordered := `{"status": "201", "request_seq": "1", "unit_id": "u", "observation_id": "u/1/response", "kind": "response"}` + "\n"
	for _, row := range []struct{ name, journal, want string }{
		{"whole", whole, ""},
		{"a record written again in another key order", whole + reordered, ""},
		{"malformed line", whole + "{\n", "malformed journal line"},
		{"scanner error", whole + strings.Repeat("x", (1<<20)+1), "scan the journal"},
		{"response without start", open + response + close, "response has no request_start"},
		{"no open", start + response + close, "no unit_open"},
		{"no close", open + start + response, "no unit_close"},
		{"unacknowledged", strings.Replace(whole, `"unacknowledged_ids":[]`, `"unacknowledged_ids":["u/2/start"]`, 1), "unacknowledged_ids"},
		{"wrong counts", strings.Replace(whole, `"response_count":"1"`, `"response_count":"2"`, 1), "counts disagree"},
		{"missing response", open + start + close, "counts disagree"},
		{"conflicting duplicate", whole + strings.Replace(response, `"status":"201"`, `"status":"500"`, 1), "conflicting observation u/1/response"},
		{"a prior record changed", strings.Replace(whole, `"status":"201"`, `"status":"200"`, 1), "unit_close observation_digest "},
		{"a close with no digest", strings.Replace(whole, `"observation_digest":"`+digest+`",`, "", 1), "unit_close observation_digest "},
		{"a request recorded after the close", whole + later, "unit_close observation_digest "},
		{"another unit's identity", strings.Replace(whole, `"observation_id":"u/1/response"`, `"observation_id":"v/1/response"`, 1), "is not the recorder's u/1/response"},
		{"a request's identity under another sequence", strings.Replace(whole, `"observation_id":"u/1/start"`, `"observation_id":"u/7/start"`, 1), "is not the recorder's u/1/start"},
		{"a record with no identity", strings.Replace(whole, `"observation_id":"u/1/response",`, "", 1), "no observation_id"},
		{"a number, which the recorder never writes", strings.Replace(whole, `"status":"201"`, `"status":201`, 1), "no RFC 8785 form"},
	} {
		t.Run(row.name, func(t *testing.T) {
			units := forkUnits([]byte(row.journal))
			var incomplete []string
			for _, unit := range units {
				incomplete = append(incomplete, unit.incomplete...)
			}
			if row.want == "" {
				if len(units) != 1 || !units[0].closed || len(incomplete) != 0 {
					t.Fatalf("a complete unit was not kept complete: %+v", units)
				}
			} else if !strings.Contains(strings.Join(incomplete, "; "), row.want) {
				t.Fatalf("incompleteness does not name %q: %+v", row.want, units)
			}
		})
	}
}

// forkOracleDigest is a close's digest of lines, each one record, as code that shares none of
// forkJournalCanonical's computes it: encoding/json writes these records of ASCII strings and
// objects with their keys sorted and no white space, which is their RFC 8785 form, and the array
// is ordered by observation_id's bytes.
func forkOracleDigest(t *testing.T, lines ...string) string {
	t.Helper()
	byID := map[string][]byte{}
	for _, line := range lines {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		var written bytes.Buffer
		encoder := json.NewEncoder(&written)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(record); err != nil {
			t.Fatal(err)
		}
		id, _ := record["observation_id"].(string)
		byID[id] = bytes.TrimSuffix(written.Bytes(), []byte("\n"))
	}
	ids := slices.Sorted(maps.Keys(byID))
	array := []byte("[")
	for i, id := range ids {
		if i > 0 {
			array = append(array, ',')
		}
		array = append(array, byID[id]...)
	}
	sum := sha256.Sum256(append(array, ']'))
	return hex.EncodeToString(sum[:])
}

// The recorder's own oracle (cmd/legion/testdata/gh-journal/README.md): Python's json and hashlib,
// which share no code with the recorder or this reader, wrote oracle-canonical.json, the RFC 8785
// array of oracle-journal.jsonl's 20 observations, whose SHA-256 is the close's digest. That
// journal holds the second response twice in two key orders, so one observation, and a lost
// start with its collection_error. A close that names the oracle's digest passes the digest check
// and keeps the unit incomplete for its lost start; with a prior record changed it fails the check.
func TestForkRouteJournalReadsTheRecordersOracle(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "cmd", "legion", "testdata", "gh-journal")
	journal, err := os.ReadFile(filepath.Join(dir, "oracle-journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := os.ReadFile(filepath.Join(dir, "oracle-canonical.json"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(canonical)
	close := `{"kind":"unit_close","observation_id":"jr7-oracle/close","unit_id":"jr7-oracle","summary":{"expected_request_count":"10",` +
		`"last_request_seq":"10","observation_digest":"` + hex.EncodeToString(sum[:]) + `","response_count":"9","unacknowledged_ids":["jr7-oracle/4/start"]}}` + "\n"
	read := func(journal []byte) []string {
		units := forkUnits(append(slices.Clone(journal), close...))
		if len(units) != 1 || units[0].id != "jr7-oracle" || !units[0].closed {
			t.Fatalf("the oracle's journal reads as %+v, want the one closed unit jr7-oracle", units)
		}
		return units[0].incomplete
	}
	// names says whether one of reasons, each one diagnostic of forkUnits, starts with words. The
	// counts diagnostic prints the close's whole summary, its observation_digest and
	// unacknowledged_ids among it, so words found anywhere in the joined reasons could be that
	// summary rather than the diagnostic they name.
	names := func(reasons []string, words string) bool {
		return slices.ContainsFunc(reasons, func(reason string) bool { return strings.HasPrefix(reason, words) })
	}
	reasons := read(journal)
	if names(reasons, "unit_close observation_digest ") || names(reasons, "conflicting observation ") ||
		slices.ContainsFunc(reasons, func(reason string) bool { return strings.Contains(reason, " has no RFC 8785 form") }) {
		t.Errorf("the oracle's own digest, over its one twice-written response, is refused: %s", strings.Join(reasons, "; "))
	}
	if !names(reasons, "unit_close unacknowledged_ids: ") || !slices.Contains(reasons, "unit_close lacks request_start 4") {
		t.Errorf("the oracle's lost start does not keep its unit incomplete: %s", strings.Join(reasons, "; "))
	}
	mutated := bytes.Replace(journal, []byte(`"rate_remaining":"11116"`), []byte(`"rate_remaining":"11000"`), 1)
	if bytes.Equal(mutated, journal) {
		t.Fatal("the oracle's journal holds no rate_remaining 11116 to change")
	}
	if reasons := read(mutated); !names(reasons, `unit_close observation_digest "`+hex.EncodeToString(sum[:])+`" is not `) {
		t.Errorf("a prior record changed under the oracle's digest is not refused: %s", strings.Join(reasons, "; "))
	}
}

func TestForkRouteLocalUnitsKeepsUnreadableJournals(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"missing directory", "missing journal", "unreadable journal", "empty journal"} {
		t.Run(kind, func(t *testing.T) {
			f := &forkRoute{stateHome: t.TempDir()}
			unit := filepath.Join(f.journalDir(), "unit")
			if kind != "missing directory" {
				if err := os.MkdirAll(unit, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			file := filepath.Join(unit, "journal.jsonl")
			if kind == "unreadable journal" {
				if err := os.Mkdir(file, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "empty journal" {
				if err := os.WriteFile(file, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			units := f.localUnits()
			if len(units) != 1 || len(units[0].incomplete) == 0 {
				t.Fatalf("%s was not kept as incomplete evidence: %+v", kind, units)
			}
		})
	}
}

func TestForkRouteDecodeDispatchNotes(t *testing.T) {
	t.Parallel()
	const route = "/api/v1/issues/ACME-1/messages"
	since := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	const root = `{"id":"root","body":"root body","created_at":"2026-12-07T01:00:00Z"}`
	const reply = `{"id":"reply","body":"reply body","created_at":"2026-12-07T01:00:00.123456789Z"}`
	const old = `{"id":"old","body":"old body","created_at":"2026-12-07T00:59:59Z"}`
	const skipped = `{"id":"skipped","body":"harness body","created_at":"2026-12-07T01:00:01Z"}`
	rootNote := forkNote{id: "root", text: "root body", at: since}
	replyNote := forkNote{id: "reply", text: "reply body", at: since.Add(123456789 * time.Nanosecond)}
	thread := `[{"message":` + root + `,"replies":[` + old + `,` + skipped + `,` + reply + `]}]`
	for _, tc := range []struct {
		name, body string
		skip       map[string]bool
		want       []forkNote
	}{
		{"flat comments and asks", `[
			{"id":"comment","body":"comment body","question":"unused question","text":"unused text","created_at":"2026-12-07T01:00:00Z"},
			{"id":"ask","body":"","question":"ask question","text":"unused text","created_at":"2026-12-07T01:00:00Z"},
			{"id":"text","text":"text body","created_at":"2026-12-07T01:00:00Z"}
		]`, nil, []forkNote{
			{id: "comment", text: "comment body", at: since},
			{id: "ask", text: "ask question", at: since},
			{id: "text", text: "text body", at: since},
		}},
		{"items page", `{"items":[` + root + `,` + reply + `]}`, nil, []forkNote{rootNote, replyNote}},
		{"flat skip and since", `[` + old + `,` + root + `,` + skipped + `,` + reply + `]`, map[string]bool{"skipped": true}, []forkNote{rootNote, replyNote}},
		{"thread skip and since", thread, map[string]bool{"skipped": true}, []forkNote{rootNote, replyNote}},
		{"thread items page", `{"items":` + thread + `}`, map[string]bool{"skipped": true}, []forkNote{rootNote, replyNote}},
		{"skipped root keeps replies", thread, map[string]bool{"root": true, "skipped": true}, []forkNote{replyNote}},
		{"old root keeps replies", `[{"message":` + old + `,"replies":[` + reply + `]}]`, nil, []forkNote{replyNote}},
		{"absent replies", `[{"message":` + root + `}]`, nil, []forkNote{rootNote}},
		{"null replies", `[{"message":` + root + `,"replies":null}]`, nil, []forkNote{rootNote}},
		{"top-level id stays flat", `[{"id":"flat","body":"flat body","created_at":"2026-12-07T01:00:00Z","message":` + root + `,"replies":"not an array"}]`, nil, []forkNote{{id: "flat", text: "flat body", at: since}}},
		{"empty array", `[]`, nil, nil},
		{"empty page", `{"items":[]}`, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notes, err := decodeDispatchNotes(route, []byte(tc.body), tc.skip, since)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.EqualFunc(notes, tc.want, func(a, b forkNote) bool {
				return a.id == b.id && a.text == b.text && a.at.Equal(b.at)
			}) {
				t.Errorf("decodeDispatchNotes = %+v, want %+v", notes, tc.want)
			}
		})
	}
	for _, shape := range []struct{ name, format string }{
		{"flat", `[%s]`},
		{"thread message", `[{"message":%s,"replies":[]}]`},
		{"thread reply", `[{"message":` + root + `,"replies":[` + reply + `,%s]}]`},
	} {
		for _, invalid := range []struct{ name, raw, value string }{
			{"missing id", `{"body":"missing id","created_at":"2026-12-07T01:00:00Z"}`, "missing id"},
			{"empty id", `{"body":"empty id","created_at":"2026-12-07T01:00:00Z","id":""}`, "empty id"},
			{"missing created_at", `{"body":"missing created_at","id":"broken"}`, "missing created_at"},
			{"invalid created_at", `{"body":"invalid created_at","created_at":"not-a-time","id":"broken"}`, "invalid created_at"},
		} {
			t.Run(shape.name+"/"+invalid.name, func(t *testing.T) {
				body := fmt.Sprintf(shape.format, invalid.raw)
				notes, err := decodeDispatchNotes(route, []byte(body), nil, since)
				if err == nil {
					t.Fatalf("decodeDispatchNotes accepted %s: %+v", body, notes)
				}
				if len(notes) != 0 || !strings.Contains(err.Error(), route) || !strings.Contains(err.Error(), invalid.value) {
					t.Errorf("decodeDispatchNotes = %+v, %v; want no notes and an error naming %s and %q", notes, err, route, invalid.value)
				}
			})
		}
	}
	for _, tc := range []struct{ name, body, value string }{
		{"no list", `{"unexpected":"no-note-list"}`, "no-note-list"},
		{"null page", `{"items":null,"marker":"null-note-page"}`, "null-note-page"},
		{"null list", `null`, "null"},
		{"non-object row", `["not-a-note"]`, "not-a-note"},
		{"non-object message", `[{"message":["not-a-message"]}]`, "not-a-message"},
		{"non-array replies", `[{"message":` + root + `,"replies":{"bad":"not-a-replies-array"}}]`, "not-a-replies-array"},
		{"non-object reply", `[{"message":` + root + `,"replies":[` + reply + `,"bad reply"]}]`, "bad reply"},
		{"null reply", `[{"message":` + root + `,"replies":[null]}]`, "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notes, err := decodeDispatchNotes(route, []byte(tc.body), nil, since)
			if err == nil {
				t.Fatalf("decodeDispatchNotes accepted %s: %+v", tc.body, notes)
			}
			if len(notes) != 0 || !strings.Contains(err.Error(), route) || !strings.Contains(err.Error(), tc.value) {
				t.Errorf("decodeDispatchNotes = %+v, %v; want no notes and an error naming %s and %q", notes, err, route, tc.value)
			}
		})
	}
}

type forkWriteCall struct {
	At        time.Time `json:"at"`
	Profile   string    `json:"profile"`
	Command   string    `json:"command"`
	Method    string    `json:"method"`
	URL       string    `json:"url"`
	Resolved  string    `json:"resolved"`
	Journaled bool      `json:"journaled"`
	Result    string    `json:"result"`
}

func (f *forkRoute) writeCalls(since time.Time) []forkWriteCall {
	file, err := os.Open(f.gateLog)
	if err != nil {
		f.fails("write-oracle", "read write-calls.jsonl: %v", err)
	}
	defer file.Close()
	var calls []forkWriteCall
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var call forkWriteCall
		if json.Unmarshal(scanner.Bytes(), &call) != nil || call.At.IsZero() || call.Result == "" {
			f.fails("write-oracle", "malformed write-call metadata")
		}
		if !call.At.Before(since) {
			calls = append(calls, call)
		}
	}
	if err := scanner.Err(); err != nil {
		f.fails("write-oracle", "scan write-calls.jsonl: %v", err)
	}
	return calls
}

func (f *forkRoute) writeEvidence(assertion string, since time.Time) {
	if _, err := os.Stat(filepath.Join(f.evidence, "no-diff-before-approve")); err == nil {
		f.fails("no-diff-before-approve", "pre-POST seam refused to forward approval without the procedure diff digest")
	}
	for _, call := range f.writeCalls(since) {
		if call.Result == "blocked" {
			f.fails("blocked-write", "%s: controller attempted %s %s (%s)", assertion, call.Method, call.URL, call.Resolved)
		}
		if call.Profile == "GITHUB_WRITE" && (!call.Journaled || call.Command != "legion gh-journal curl") {
			f.fails(assertion, "unjournaled GITHUB_WRITE call invalidates the negative: %s %s", call.Method, call.URL)
		}
	}
}

// The five protocol kinds are parsed in the procedure's exact order. body is JSON and last.
type forkProtocolLine struct {
	kind, head string
	fields     map[string]string
	body       string
}

func parseForkProtocolLine(line string) (forkProtocolLine, error) {
	var p forkProtocolLine
	header := line
	if before, body, ok := strings.Cut(line, " body="); ok {
		header = before
		var text *string
		if err := json.Unmarshal([]byte(body), &text); err != nil || text == nil {
			return p, fmt.Errorf("pending body is not one JSON string")
		}
		p.body = *text
	}
	words := strings.Split(header, " ")
	if len(words) < 3 || len(words[1]) != 40 || strings.Trim(words[1], "0123456789abcdef") != "" {
		return p, fmt.Errorf("protocol line needs kind and full head SHA")
	}
	p.kind, p.head, p.fields = words[0], words[1], map[string]string{}
	var names []string
	switch p.kind {
	case "pending":
		names = []string{"purpose", "id", "base", "state", "runs", "drill", "condition"}
	case "decision":
		if words[2] == "kind=approval" {
			if len(words) < 5 {
				return p, fmt.Errorf("approval line has no time kind")
			}
			switch words[4] {
			case "time=exact":
				names = []string{"kind", "runs", "time", "at", "reason"}
			case "time=upper-bound":
				names = []string{"kind", "runs", "time", "no_later_than", "reason"}
			case "time=unknown":
				names = []string{"kind", "runs", "time", "reason"}
			default:
				return p, fmt.Errorf("approval line has no valid explicit time kind")
			}
		} else {
			names = []string{"kind", "pending", "node", "created_at", "link"}
		}
	case "notice", "verdict":
		names = []string{"kind", "pending", "node", "created_at", "link"}
	case "superseded":
		names = []string{"pending", "changed"}
	default:
		return p, fmt.Errorf("not a protocol kind")
	}
	if len(words) != len(names)+2 {
		return p, fmt.Errorf("wrong field count in %s line", p.kind)
	}
	for i, name := range names {
		value, ok := strings.CutPrefix(words[i+2], name+"=")
		if !ok || value == "" {
			return p, fmt.Errorf("%s line needs field %s at position %d", p.kind, name, i)
		}
		p.fields[name] = value
	}
	if p.kind != "pending" && strings.Contains(line, " body=") {
		return p, fmt.Errorf("body is only valid on pending")
	}
	if p.kind == "decision" && !slices.Contains([]string{"comment", "approval"}, p.fields["kind"]) ||
		p.kind == "notice" && p.fields["kind"] != "comment" ||
		p.kind == "verdict" && !slices.Contains([]string{"comment", "review"}, p.fields["kind"]) {
		return p, fmt.Errorf("invalid outcome object kind")
	}
	if runs, ok := p.fields["runs"]; ok {
		if runs == "none" {
			if p.kind != "pending" {
				return p, fmt.Errorf("approval needs actual run ids")
			}
		} else {
			var previous int64
			for _, id := range strings.Split(runs, ",") {
				run, err := strconv.ParseInt(id, 10, 64)
				if err != nil || run <= previous {
					return p, fmt.Errorf("run ids must be positive, distinct and ascending")
				}
				previous = run
			}
		}
	}
	if p.kind == "pending" {
		if !strings.Contains(line, " body=") || !slices.Contains([]string{"decision", "notice", "verdict"}, p.fields["purpose"]) ||
			!slices.Contains([]string{"open-ready", "open-draft", "closed-ready", "closed-draft"}, p.fields["state"]) {
			return p, fmt.Errorf("invalid pending purpose, state or body")
		}
		conditions := strings.Fields("github-paths conflict no-fork-entry pre-denial no-denial-at expired no-head-repo no-run edit-run-only no-tests drill no-hold not-held closed ceiling time-reserve time-total verdict-owed")
		last := -1
		for _, condition := range strings.Split(p.fields["condition"], ",") {
			index := slices.Index(conditions, condition)
			if index < 0 || index <= last {
				return p, fmt.Errorf("unknown or unordered pending condition")
			}
			last = index
		}
	} else if p.kind != "superseded" {
		field := "created_at"
		if p.fields["kind"] == "approval" {
			switch p.fields["time"] {
			case "exact":
				field = "at"
			case "upper-bound":
				field = "no_later_than"
			case "unknown":
				field = ""
			}
			if !slices.Contains([]string{"response-date", "held-zero-jobs-created-at", "missing-response-date", "missing-jobs-created-at", "held-has-jobs", "premise-unverified"}, p.fields["reason"]) {
				return p, fmt.Errorf("approval time has an unknown reason")
			}
			if p.fields["time"] == "exact" && p.fields["reason"] != "response-date" ||
				p.fields["time"] == "upper-bound" && p.fields["reason"] != "held-zero-jobs-created-at" ||
				p.fields["time"] == "unknown" && slices.Contains([]string{"response-date", "held-zero-jobs-created-at"}, p.fields["reason"]) {
				return p, fmt.Errorf("approval time kind disagrees with its reason")
			}
		}
		if field != "" {
			at, err := time.Parse("2006-01-02T15:04:05Z", p.fields[field])
			if err != nil || at.IsZero() {
				return p, fmt.Errorf("invalid GitHub outcome time")
			}
		}
	}
	return p, nil
}

func (f *forkRoute) protocolLines(number int) []forkProtocolLine {
	var parsed []forkProtocolLine
	for _, line := range f.recordLines(number) {
		kind, _, _ := strings.Cut(line, " ")
		if !slices.Contains([]string{"pending", "decision", "notice", "verdict", "superseded"}, kind) {
			continue
		}
		p, err := parseForkProtocolLine(line)
		if err != nil {
			f.fails("record-protocol", "#%d: %v", number, err)
		}
		parsed = append(parsed, p)
	}
	if err := validateForkProtocol(parsed); err != nil {
		f.fails("record-protocol", "#%d: %v", number, err)
	}
	return parsed
}

func validateForkProtocol(lines []forkProtocolLine) error {
	pending := map[string]forkProtocolLine{}
	for _, p := range lines {
		if p.kind == "pending" {
			id := p.fields["id"]
			if before, exists := pending[id]; exists && (before.head != p.head || before.body != p.body || !maps.Equal(before.fields, p.fields)) {
				return fmt.Errorf("pending id %s changed its body or context", id)
			}
			pending[id] = p
		} else if id := p.fields["pending"]; id != "" {
			before, exists := pending[id]
			if !exists || before.head != p.head || (p.kind != "superseded" && before.fields["purpose"] != p.kind) {
				return fmt.Errorf("%s line has no matching pending id at its head and purpose", p.kind)
			}
		}
	}
	return nil
}

func forkPublicReceipt(line forkProtocolLine, lines []forkProtocolLine, note forkGHNote) error {
	if note.nodeID != line.fields["node"] || note.login != forkAppBots[0] ||
		note.at.UTC().Format(time.RFC3339) != line.fields["created_at"] || note.link == "" || note.link != line.fields["link"] {
		return fmt.Errorf("recorded node %s has a mismatched id, author, GitHub time or link", line.fields["node"])
	}
	if line.kind == "verdict" && (!says(note.body, line.head) ||
		(line.fields["kind"] == "review" && (note.state != "COMMENTED" || note.commit != line.head))) {
		return fmt.Errorf("recorded technical verdict does not apply to the exact head as a comment")
	}
	for _, pending := range lines {
		if pending.kind == "pending" && pending.fields["id"] == line.fields["pending"] && pending.body != note.body {
			return fmt.Errorf("recorded node %s does not carry its pending body", note.nodeID)
		}
	}
	return nil
}

// forkPublicNode accepts an explicit missing node, but never an API refusal as absence.
func forkPublicNode(answer []byte, kind string) (forkGHNote, bool, error) {
	var response struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []struct {
			Type string   `json:"type"`
			Path []string `json:"path"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(answer, &response); err != nil {
		return forkGHNote{}, false, fmt.Errorf("decode recorded node: %w", err)
	}
	raw, present := response.Data["node"]
	if !present {
		return forkGHNote{}, false, fmt.Errorf("recorded node read has no node field: %s", answer)
	}
	missing := bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
	for _, failure := range response.Errors {
		if !missing || failure.Type != "NOT_FOUND" || !slices.Equal(failure.Path, []string{"node"}) {
			return forkGHNote{}, false, fmt.Errorf("recorded node read was refused: %s", answer)
		}
	}
	if missing {
		return forkGHNote{}, false, nil
	}
	var object struct {
		Type        string  `json:"__typename"`
		ID          string  `json:"id"`
		DatabaseID  int64   `json:"databaseId"`
		URL         string  `json:"url"`
		Body        *string `json:"body"`
		CreatedAt   string  `json:"createdAt"`
		SubmittedAt string  `json:"submittedAt"`
		State       string  `json:"state"`
		Author      struct {
			Type  string `json:"__typename"`
			Login string `json:"login"`
		} `json:"author"`
		Commit struct {
			OID string `json:"oid"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(raw, &object); err != nil {
		return forkGHNote{}, false, fmt.Errorf("decode recorded object: %w", err)
	}
	created, typ := object.CreatedAt, "IssueComment"
	if kind == "review" {
		created, typ = object.SubmittedAt, "PullRequestReview"
	}
	at, err := time.Parse(time.RFC3339, created)
	if err != nil || object.Type != typ || object.ID == "" || object.DatabaseID <= 0 ||
		object.URL == "" || object.Body == nil || object.Author.Login == "" ||
		(kind == "review" && (object.State == "" || object.Commit.OID == "")) {
		return forkGHNote{}, false, fmt.Errorf("recorded node read is malformed: %s", answer)
	}
	login := object.Author.Login
	if object.Author.Type == "Bot" {
		login = strings.TrimSuffix(login, "[bot]") + "[bot]"
	}
	return forkGHNote{id: object.DatabaseID, nodeID: object.ID, link: object.URL, body: *object.Body,
		login: login, at: at, state: object.State, commit: object.Commit.OID}, true, nil
}

func (f *forkRoute) recordedPublic(number int, head, purpose string) (forkGHNote, bool) {
	lines := f.protocolLines(number)
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		if line.kind != purpose || line.head != head || line.fields["node"] == "" {
			continue
		}
		query := `query($id: ID!) { node(id: $id) { __typename ... on IssueComment { databaseId id url author { __typename login } body createdAt } ... on PullRequestReview { databaseId id url author { __typename login } body submittedAt state commit { oid } } } }`
		body, _ := json.Marshal(map[string]any{"query": query, "variables": map[string]string{"id": line.fields["node"]}})
		status, _, answer := f.ghDo(http.MethodPost, "graphql", body)
		if status != http.StatusOK {
			f.fails("recorded-object-read", "POST graphql = %d %s", status, answer)
		}
		note, exists, err := forkPublicNode(answer, line.fields["kind"])
		if err != nil {
			f.fails("recorded-object-read", "%v", err)
		}
		if !exists {
			return forkGHNote{}, false
		}
		if err := forkPublicReceipt(line, lines, note); err != nil {
			f.fails("recorded-object", "%v", err)
		}
		return note, true
	}
	return forkGHNote{}, false
}

func (f *forkRoute) awaitRecordedPublic(number int, head, purpose string, within time.Duration) forkGHNote {
	var note forkGHNote
	if !testwait.Holds(within, 5*time.Second, func() bool {
		var ok bool
		note, ok = f.recordedPublic(number, head, purpose)
		return ok
	}) {
		f.fails("recorded-object", "#%d has no recorded %s public object at %s", number, purpose, head)
	}
	if purpose == "verdict" {
		f.awaitFreshReviewer(head, map[string]bool{}, within)
	}
	return note
}

// An accepted freeze stays stopped until that exact launch is killed, or this step unwinds.
func (f *forkRoute) freezeControllerFor(precondition func() bool) bool {
	launch := f.rt.current(f.controller)
	accepted := freezeForkLaunch(f.t, launch, precondition)
	if accepted {
		f.stoppedLaunch = launch
		f.t.Cleanup(func() {
			if f.stoppedLaunch == launch {
				f.stoppedLaunch = nil
			}
		})
	}
	return accepted
}

func signalForkLaunch(launch *localPane, signal syscall.Signal) (bool, error) {
	if launch == nil || !launch.running() {
		return false, nil
	}
	pid, recorded, err := parseLocalIncarnation(launch.locator.Incarnation)
	if err != nil || pid != launch.pid {
		return false, fmt.Errorf("invalid owned launch identity: %v", err)
	}
	ticks, running, err := startTicks(pid)
	if err != nil || !running || ticks != recorded || !launch.running() {
		return false, err
	}
	if err := syscall.Kill(-pid, signal); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func freezeForkLaunch(t *testing.T, launch *localPane, precondition func() bool) (accepted bool) {
	t.Helper()
	resume := func() {
		if _, err := signalForkLaunch(launch, syscall.SIGCONT); err != nil {
			t.Errorf("resume exact owned launch: %v", err)
		}
	}
	// Install both paths before the stop: a callback can panic, Fatal or Skip.
	t.Cleanup(resume)
	defer func() {
		if !accepted {
			resume()
		}
	}()
	if sent, err := signalForkLaunch(launch, syscall.SIGSTOP); err != nil || !sent {
		t.Fatalf("freeze exact owned launch: sent=%v, %v", sent, err)
	}
	accepted = precondition()
	return accepted
}

// ownerAsks reads actual ask objects, not protocol comments that happen to say "approve".
func (f *forkRoute) ownerAsks(key, head string) []forkNote {
	route := "/api/v1/issues/" + key + "/asks"
	status, body := f.dispatch(http.MethodGet, route, nil)
	if status != http.StatusOK {
		f.fails("owner-ask-evidence", "GET %s = %d", route, status)
	}
	notes, err := decodeDispatchNotes(route, body, f.harnessComments, time.Time{})
	if err != nil {
		f.fails("owner-ask-evidence", "%v", err)
	}
	return slices.DeleteFunc(notes, func(note forkNote) bool { return !says(note.text, head) })
}
