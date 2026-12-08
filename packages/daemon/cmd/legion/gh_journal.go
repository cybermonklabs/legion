package main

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
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// `legion gh-journal` keeps the controller's journal of one reconciliation unit: every GitHub
// request the unit makes, so a reading can count the controller's use and see a missing
// observation. `open` registers the unit; `legion gh` under LEGION_GH_JOURNAL_UNIT records each
// upstream attempt of its relay (ghRelay.ServeHTTP); `curl` runs one curl and records it; `close`
// records the counts and the observation digest: the lowercase hexadecimal SHA-256 of the RFC 8785
// array of every record before the close, deduplicated by observation_id and ordered by it in
// UTF-8 byte order (ghJournalDigest). docs/deployment.md names the files, the record kinds and
// their fields.
//
// A unit's directory is $XDG_STATE_HOME/legion-gh-journal/<unit>, or under $HOME/.local/state
// where XDG_STATE_HOME is unset, as the session budget's is (newGhBudget): journal.jsonl, the
// records; seq, the unit's last request sequence number; unacknowledged, the IDs of records
// whose write failed; and .lock, the flock every writer of the unit takes (ghWithDirLock), which
// makes the sequence atomic across processes. No record holds a token, a cookie, a request body
// or an answer body: a request record holds its method, host, path and query keys, and a
// response record its status and the six headers ghJournalAnswer reads.

const (
	ghJournalUnitVar = "LEGION_GH_JOURNAL_UNIT"
	ghJournalDirName = "legion-gh-journal"
	ghJournalFile    = "journal.jsonl"
	ghJournalSeqFile = "seq"
	ghJournalLost    = "unacknowledged"
	// ghJournalLockBound caps both recorder lock waits. The request's context may end either
	// wait sooner: an expired admission sends nothing (start), and a response that cannot take
	// the lock is listed as lost (answered).
	ghJournalLockBound = 10 * time.Second
	// ghJournalCloseBound bounds close's wait for the lock behind a recorder's.
	ghJournalCloseBound = 30 * time.Second
	// ghJournalReadBound is the most of a journal close reads: about 20,000 requests' records.
	ghJournalReadBound = 32 << 20
)

var (
	// ghJournalUnitID is a unit ID: a name, never a path, that starts with a letter or a digit.
	ghJournalUnitID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	// ghJournalSubjectForm is one pull request: <owner>/<repo>#<number>, in GitHub's own name rules.
	ghJournalSubjectForm = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9._-]{1,100}#[1-9][0-9]{0,9}$`)
	ghJournalTriggers    = []string{"startup", "tick", "event"}

	errGhJournalState   = errors.New("the unit's sequence file is not a private regular file holding a count")
	errGhJournalPrivate = errors.New("the unit's file is not a private regular file of this user's")
	errGhJournalTooLong = errors.New("the record is longer than one atomic write")
)

// ghJournalColumns are every record's keys, each in every record: a field a record does not use is
// null, every integer is its canonical decimal string, and every time is UTC with six fractional
// digits (ghJournalTime).
var ghJournalColumns = []string{
	"schema_version", "observation_id", "kind", "unit_id",
	"session", "trigger", "subject", "reconcile_unit", "producer_revision", "unit_started_at",
	"client", "request_seq", "method", "api_host", "route", "request_started_at",
	"response_at", "status", "github_request_id",
	"rate_limit", "rate_remaining", "rate_used", "rate_reset", "rate_resource",
	"summary",
}

// ghJournalRateColumns are the response columns read from GitHub's rate headers as integers.
var ghJournalRateColumns = [][2]string{
	{"rate_limit", "X-Ratelimit-Limit"}, {"rate_remaining", "X-Ratelimit-Remaining"},
	{"rate_used", "X-Ratelimit-Used"}, {"rate_reset", "X-Ratelimit-Reset"},
}

func ghJournalRecord(unit, id, kind string) map[string]any {
	record := make(map[string]any, len(ghJournalColumns))
	for _, column := range ghJournalColumns {
		record[column] = nil
	}
	record["schema_version"], record["observation_id"], record["kind"], record["unit_id"] = "1", id, kind, unit
	return record
}

// ghJournalTime is t in UTC to the microsecond, floored, with exactly six fractional digits.
func ghJournalTime(t time.Time) string {
	return t.UTC().Truncate(time.Microsecond).Format("2006-01-02T15:04:05.000000Z")
}

// ghJournalBase is the directory of every unit, "" where no absolute state directory is named.
func ghJournalBase(env map[string]string) string {
	base := env["XDG_STATE_HOME"]
	if base == "" && env["HOME"] != "" {
		base = filepath.Join(env["HOME"], ".local", "state")
	}
	if !filepath.IsAbs(base) {
		return ""
	}
	return filepath.Join(base, ghJournalDirName)
}

// ghJournal is one registered unit.
type ghJournal struct {
	unit, dir string
	uid       int
}

// ghJournalOf is the unit env's state directory registers under that ID, and nil where the ID is
// no unit ID or names no registered unit: a private directory holding a private journal.
func ghJournalOf(env map[string]string, unit string) *ghJournal {
	base := ghJournalBase(env)
	if !ghJournalUnitID.MatchString(unit) || base == "" {
		return nil
	}
	j := &ghJournal{unit: unit, dir: filepath.Join(base, unit), uid: os.Getuid()}
	file, _, err := ghOpenPrivate(j.dir, ghJournalFile, j.uid)
	if err != nil {
		return nil
	}
	_ = file.Close()
	return j
}

// ghJournalFor is the unit LEGION_GH_JOURNAL_UNIT names for `legion gh`'s relay, nil where it
// names none or no registered one: then the call records nothing, and runs as without it.
func ghJournalFor(env map[string]string) *ghJournal {
	if unit := env[ghJournalUnitVar]; unit != "" {
		return ghJournalOf(env, unit)
	}
	return nil
}

func (j *ghJournal) path(name string) string { return filepath.Join(j.dir, name) }

// withLock runs work under the unit's lock, which it waits for until ctx ends or bound passes.
func (j *ghJournal) withLock(ctx context.Context, bound time.Duration, work func() error) error {
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	return ghWithDirLock(ctx, j.dir, j.uid, work)
}

// lastSeq reads the unit's sequence file. The lock is held.
func (j *ghJournal) lastSeq() (int64, error) {
	file, _, err := ghOpenPrivate(j.dir, ghJournalSeqFile, j.uid)
	if err != nil {
		return 0, errGhJournalState
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 32))
	if err != nil {
		return 0, err
	}
	last, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || last < 0 {
		return 0, errGhJournalState
	}
	return last, nil
}

// nextSeq takes the unit's next sequence number, written whole before any record names it, so a
// record lost after it leaves a gap close reads. The lock is held.
func (j *ghJournal) nextSeq() (int64, error) {
	last, err := j.lastSeq()
	if err != nil {
		return 0, err
	}
	next := last + 1
	if err := ghReplaceFile(j.path(ghJournalSeqFile), ".seq-", []byte(strconv.FormatInt(next, 10)+"\n")); err != nil {
		return 0, err
	}
	return next, nil
}

// appendLine writes line in one write at the end of the unit's file name, a private regular file
// that is no link, made where create is set. A line an earlier writer left unfinished is ended
// first, in the same write, so no record runs into another.
func (j *ghJournal) appendLine(name string, line []byte, create bool) error {
	flags := os.O_RDWR | os.O_APPEND | syscall.O_NOFOLLOW
	if create {
		flags |= os.O_CREATE
	}
	path := j.path(name)
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := ghOpenedAs(file, path, 0, j.uid)
	if err != nil {
		return errGhJournalPrivate
	}
	if size := info.Size(); size > 0 {
		var last [1]byte
		if _, err := file.ReadAt(last[:], size-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	n, err := file.Write(line)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	return err
}

// ghJournalLine is record as one journal line: its RFC 8785 form and a newline, fewer than 4,096
// bytes in all (ghLineMax), so one write appends it whole.
func ghJournalLine(record map[string]any) ([]byte, error) {
	line, err := ghJournalCanonical(nil, record)
	if err != nil {
		return nil, err
	}
	line = append(line, '\n')
	if len(line) >= ghLineMax {
		return nil, errGhJournalTooLong
	}
	return line, nil
}

// write appends record, and where it cannot (lost) lists it as unacknowledged.
func (j *ghJournal) write(record map[string]any) {
	line, err := ghJournalLine(record)
	reason := "encode"
	if errors.Is(err, errGhJournalTooLong) {
		reason = "too_long"
	}
	if err == nil {
		reason = "write"
		err = j.appendLine(ghJournalFile, line, false)
	}
	if err != nil {
		j.lost(record, record["observation_id"].(string), reason)
	}
}

// lost handles a record that was not written: its ID goes to the unit's unacknowledged file,
// which close lists, and a collection_error naming it and the request takes its place in the
// journal. A request that got no sequence number has no record ID (failed is ""): its
// collection_error's own ID is listed, so the close stays incomplete. A collection_error that is
// not written is listed too.
func (j *ghJournal) lost(request map[string]any, failed, reason string) {
	if failed != "" {
		_ = j.appendLine(ghJournalLost, []byte(failed+"\n"), true)
	}
	id := fmt.Sprintf("%s/error/%d.%d", j.unit, time.Now().UnixNano(), os.Getpid())
	record := ghJournalRecord(j.unit, id, "collection_error")
	for _, column := range []string{"client", "request_seq", "method", "api_host"} {
		record[column] = request[column]
	}
	var failedID any
	if failed != "" {
		failedID = failed
	}
	record["summary"] = map[string]any{"failed_observation_id": failedID, "reason": reason}
	line, err := ghJournalLine(record)
	if err == nil {
		err = j.appendLine(ghJournalFile, line, false)
	}
	if err != nil || failed == "" {
		_ = j.appendLine(ghJournalLost, []byte(id+"\n"), true)
	}
}

// ghJournalRoute is a request's route: its path as sent, and its query's keys without a value,
// since a value may carry a credential.
func ghJournalRoute(target *url.URL) string {
	route := target.EscapedPath()
	if route == "" {
		route = "/"
	}
	var keys []string
	for part := range strings.SplitSeq(target.RawQuery, "&") {
		if key, _, _ := strings.Cut(part, "="); key != "" {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return route
	}
	return route + "?" + strings.Join(keys, "&")
}

// ghJournalRequest is one upstream attempt of a unit; seq 0 is one that got no sequence number.
type ghJournalRequest struct {
	journal                     *ghJournal
	ctx                         context.Context
	seq                         int64
	client, method, host, route string
	started                     time.Time
}

// start records an attempt before it is sent: it takes the unit's next sequence number and
// appends the start, under the unit's lock. It answers nil for a nil journal, so a call with no
// unit records nothing. It waits for the lock until ctx, the request's own, ends or
// ghJournalLockBound passes. Where ctx ends first, it records nothing, takes no sequence number
// and answers ctx's error: the caller sends no attempt. Any other failure is recorded as lost and
// never stops the request.
func (j *ghJournal) start(ctx context.Context, client, method string, target *url.URL) (*ghJournalRequest, error) {
	if j == nil {
		return nil, nil
	}
	r := &ghJournalRequest{journal: j, ctx: ctx, client: client, method: strings.ToUpper(method),
		host: strings.ToLower(target.Host), route: ghJournalRoute(target)}
	reason := "lock"
	_ = j.withLock(ctx, ghJournalLockBound, func() error {
		// ghWithDirLock takes a free lock once even after ctx ended.
		if err := ctx.Err(); err != nil {
			return err
		}
		started := time.Now()
		seq, err := j.nextSeq()
		if err != nil {
			reason = "sequence"
			return err
		}
		r.seq, r.started = seq, started
		j.write(r.record("request_start"))
		return nil
	})
	if r.seq == 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r.started = time.Now()
		j.lost(r.record("request_start"), "", reason)
	}
	return r, nil
}

func (r *ghJournalRequest) record(kind string) map[string]any {
	id := r.journal.unit + "/unsequenced"
	var seq any
	if r.seq > 0 {
		suffix := "start"
		if kind == "response" {
			suffix = "response"
		}
		id = fmt.Sprintf("%s/%d/%s", r.journal.unit, r.seq, suffix)
		seq = strconv.FormatInt(r.seq, 10)
	}
	record := ghJournalRecord(r.journal.unit, id, kind)
	record["client"], record["request_seq"], record["method"] = r.client, seq, r.method
	record["api_host"], record["route"], record["request_started_at"] = r.host, r.route, ghJournalTime(r.started)
	return record
}

// answered records the answer whose headers arrived at at: its status and the headers
// ghJournalAnswer reads. Its lock wait retains start's context without changing at; a free lock
// permits a response even after cancellation, and an expired contended wait lists it as lost.
// An attempt with no answer gets no response record, so close counts it unanswered.
func (r *ghJournalRequest) answered(at time.Time, status int, header http.Header) {
	if r == nil || r.seq == 0 {
		return
	}
	record := r.record("response")
	record["response_at"], record["status"] = ghJournalTime(at), strconv.Itoa(status)
	ghJournalAnswer(record, header)
	if err := r.journal.withLock(r.ctx, ghJournalLockBound, func() error {
		r.journal.write(record)
		return nil
	}); err != nil {
		r.journal.lost(record, record["observation_id"].(string), "lock")
	}
}

// ghJournalAnswer sets record's x-github-request-id and x-ratelimit-* columns from header. A
// header that is missing, or that is no integer where one is read, is null.
func ghJournalAnswer(record map[string]any, header http.Header) {
	record["github_request_id"] = ghJournalText(header.Get("X-Github-Request-Id"))
	record["rate_resource"] = ghJournalText(header.Get("X-Ratelimit-Resource"))
	for _, rate := range ghJournalRateColumns {
		record[rate[0]] = nil
		if value, err := strconv.ParseInt(strings.TrimSpace(header.Get(rate[1])), 10, 64); err == nil {
			record[rate[0]] = strconv.FormatInt(value, 10)
		}
	}
}

// ghJournalText is a header's text, null where it is empty or not text.
func ghJournalText(value string) any {
	value = strings.TrimSpace(value)
	if value == "" || !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
		return nil
	}
	return value
}

// ghJournalCanonical appends value in RFC 8785's JSON Canonicalization Scheme to b: objects
// with their keys in UTF-16 code unit order, no white space, and strings escaped as ECMAScript's
// JSON.stringify escapes them. A journal holds no number (every integer is a decimal string), so
// a number is refused rather than formatted, as is a string that is not UTF-8.
func ghJournalCanonical(b []byte, value any) ([]byte, error) {
	switch v := value.(type) {
	case nil:
		return append(b, "null"...), nil
	case bool:
		return strconv.AppendBool(b, v), nil
	case string:
		return ghJournalString(b, v)
	case []string:
		items := make([]any, len(v))
		for i, item := range v {
			items[i] = item
		}
		return ghJournalCanonical(b, items)
	case []any:
		b = append(b, '[')
		for i, item := range v {
			if i > 0 {
				b = append(b, ',')
			}
			var err error
			if b, err = ghJournalCanonical(b, item); err != nil {
				return nil, err
			}
		}
		return append(b, ']'), nil
	case map[string]any:
		type key struct {
			name  string
			units []uint16
		}
		keys := make([]key, 0, len(v))
		for name := range v {
			keys = append(keys, key{name, utf16.Encode([]rune(name))})
		}
		slices.SortFunc(keys, func(a, b key) int { return slices.Compare(a.units, b.units) })
		b = append(b, '{')
		for i, k := range keys {
			if i > 0 {
				b = append(b, ',')
			}
			var err error
			if b, err = ghJournalString(b, k.name); err != nil {
				return nil, err
			}
			b = append(b, ':')
			if b, err = ghJournalCanonical(b, v[k.name]); err != nil {
				return nil, err
			}
		}
		return append(b, '}'), nil
	}
	return nil, fmt.Errorf("a journal value of type %T has no canonical form here", value)
}

func ghJournalString(b []byte, s string) ([]byte, error) {
	if !utf8.ValidString(s) {
		return nil, errors.New("a journal string is not UTF-8")
	}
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
				b = append(b, fmt.Sprintf(`\u%04x`, r)...)
			} else {
				b = utf8.AppendRune(b, r)
			}
		}
	}
	return append(b, '"'), nil
}

// ghJournalObservations reads a journal's records, each as its RFC 8785 canonical bytes,
// deduplicated by observation_id, and refuses a journal that holds two different records under
// one ID, which makes the unit's records invalid. A line that is no record of the unit, such as
// one a crash cut short, is no acknowledged observation and is skipped.
func ghJournalObservations(unit string, data []byte) (map[string][]byte, error) {
	observations := map[string][]byte{}
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.UseNumber()
		var value map[string]any
		if decoder.Decode(&value) != nil || decoder.More() {
			continue
		}
		id, _ := value["observation_id"].(string)
		kind, _ := value["kind"].(string)
		if !strings.HasPrefix(id, unit+"/") || kind == "" {
			continue
		}
		canonical, err := ghJournalCanonical(nil, value)
		if err != nil {
			continue
		}
		if seen, ok := observations[id]; ok {
			if !bytes.Equal(seen, canonical) {
				return nil, fmt.Errorf("the journal holds two different records under %s", id)
			}
			continue
		}
		observations[id] = canonical
	}
	return observations, nil
}

// ghJournalDigest is the close's observation_digest: the lowercase hexadecimal SHA-256 of the
// RFC 8785 array of observations, ordered by observation_id in UTF-8 byte order.
func ghJournalDigest(observations map[string][]byte) string {
	ids := make([]string, 0, len(observations))
	for id := range observations {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	digest := sha256.New()
	delimiters := [...]byte{'[', ',', ']'}
	_, _ = digest.Write(delimiters[:1])
	for i, id := range ids {
		if i > 0 {
			_, _ = digest.Write(delimiters[1:2])
		}
		_, _ = digest.Write(observations[id])
	}
	_, _ = digest.Write(delimiters[2:])
	var sum [sha256.Size]byte
	return hex.EncodeToString(digest.Sum(sum[:0]))
}

// close appends the unit's close: the requests its sequence numbered, the responses the journal
// holds, the last sequence number, the digest of every observation before the close, and the
// unacknowledged IDs, those the unacknowledged file lists and each numbered request whose start
// the journal lacks. A unit is closed once.
func (j *ghJournal) close() error {
	return j.withLock(context.Background(), ghJournalCloseBound, func() error {
		file, _, err := ghOpenPrivate(j.dir, ghJournalFile, j.uid)
		if err != nil {
			return errors.New("the journal is not a private regular file")
		}
		data, err := io.ReadAll(io.LimitReader(file, ghJournalReadBound+1))
		_ = file.Close()
		if err != nil {
			return err
		}
		if len(data) > ghJournalReadBound {
			return fmt.Errorf("the journal is longer than %d bytes", ghJournalReadBound)
		}
		observations, err := ghJournalObservations(j.unit, data)
		if err != nil {
			return err
		}
		if _, closed := observations[j.unit+"/close"]; closed {
			return errors.New("the unit is already closed")
		}
		last, err := j.lastSeq()
		if err != nil {
			return err
		}
		lost := map[string]bool{}
		if file, _, err := ghOpenPrivate(j.dir, ghJournalLost, j.uid); err == nil {
			listed, err := io.ReadAll(io.LimitReader(file, ghJournalReadBound))
			_ = file.Close()
			if err != nil {
				return err
			}
			for id := range strings.Lines(string(listed)) {
				if id = strings.TrimSpace(id); id != "" {
					lost[id] = true
				}
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return errors.New("the unacknowledged file is not a private regular file")
		}
		responses := 0
		for seq := int64(1); seq <= last; seq++ {
			prefix := fmt.Sprintf("%s/%d/", j.unit, seq)
			if _, ok := observations[prefix+"start"]; !ok {
				lost[prefix+"start"] = true
			}
			if _, ok := observations[prefix+"response"]; ok {
				responses++
			}
		}
		unacknowledged := make([]string, 0, len(lost))
		for id := range lost {
			unacknowledged = append(unacknowledged, id)
		}
		slices.Sort(unacknowledged)
		record := ghJournalRecord(j.unit, j.unit+"/close", "unit_close")
		record["summary"] = map[string]any{
			"expected_request_count": strconv.FormatInt(last, 10),
			"response_count":         strconv.Itoa(responses),
			"last_request_seq":       strconv.FormatInt(last, 10),
			"observation_digest":     ghJournalDigest(observations),
			"unacknowledged_ids":     unacknowledged,
		}
		line, err := ghJournalLine(record)
		if err != nil {
			return err
		}
		return j.appendLine(ghJournalFile, line, false)
	})
}

// ghJournalRegistration is what open records of a unit: the controller session, the trigger, the
// producer revision and, for a unit of one pull request's work, its subject, and for such a unit
// a reconcile opens, the reconcile's list unit.
type ghJournalRegistration struct {
	unit, session, trigger, producer, subject, reconcile string
}

// ghJournalOpen registers a unit: its directory, a sequence of 0 and the journal holding its
// registration, written last, so a unit is registered once whole or not at all. An ID already
// taken is refused.
func ghJournalOpen(env map[string]string, unit ghJournalRegistration) error {
	base := ghJournalBase(env)
	if base == "" {
		return errors.New("no state directory: XDG_STATE_HOME and HOME are unset or not absolute")
	}
	uid := os.Getuid()
	if !ghStateDir(base, uid) {
		return fmt.Errorf("%s is not a private directory of this user's", base)
	}
	dir := filepath.Join(base, unit.unit)
	if err := os.Mkdir(dir, 0o700); err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("the unit %s is already registered", unit.unit)
		}
		return err
	}
	record := ghJournalRecord(unit.unit, unit.unit+"/open", "unit_open")
	record["session"], record["trigger"], record["producer_revision"] = unit.session, unit.trigger, unit.producer
	record["unit_started_at"] = ghJournalTime(time.Now())
	for column, value := range map[string]string{"subject": unit.subject, "reconcile_unit": unit.reconcile} {
		if value != "" {
			record[column] = value
		}
	}
	line, err := ghJournalLine(record)
	if err == nil {
		err = ghJournalCreate(filepath.Join(dir, ghJournalSeqFile), []byte("0\n"))
	}
	if err == nil {
		err = ghJournalCreate(filepath.Join(dir, ghJournalFile), line)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	return nil
}

func ghJournalCreate(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}

// ghJournalField bounds open's session and producer revision: text of at most 256 bytes.
func ghJournalField(value string) bool {
	return value != "" && len(value) <= 256 && utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl)
}

// newGhJournalCommand is `legion gh-journal`, which only the controller's procedure runs. Its own
// lines go to stderr, which newRoot passes through the URL rule; curl's go to this process's
// streams as they are, as gh's do (runGhJournalCurl).
func newGhJournalCommand(stdout, stderr io.Writer) *cobra.Command {
	return group(&cobra.Command{
		Use:    "gh-journal",
		Short:  "journal the GitHub requests of one controller reconciliation unit (the controller runs it, never a person)",
		Hidden: true,
	},
		newGhJournalOpenCommand(stdout, stderr),
		newGhJournalCurlCommand(stderr),
		newGhJournalCloseCommand(stderr),
		newGhJournalPathCommand(stdout, stderr),
	)
}

func newGhJournalOpenCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "open --unit <id> --session <controller-session> --trigger <startup|tick|event> --producer <revision> [--subject <owner>/<repo>#<n>] [--reconcile <list unit id>]",
		Short:  "register a unit before its first request, and print its ID",
		Hidden: true,
		Args:   noArguments,
	}
	flags := cmd.Flags()
	unit := flags.String("unit", "", "the unit's ID: letters, digits, '.', '_' and '-', starting with a letter or a digit, at most 128")
	session := flags.String("session", "", "the controller session the unit runs in")
	trigger := flags.String("trigger", "", "what started the unit: startup, tick or event")
	producer := flags.String("producer", "", "the revision of the controller's procedure that runs the unit")
	subject := flags.String("subject", "", "the one pull request the unit works, <owner>/<repo>#<n>: required with --trigger event, none for a reconcile's list unit")
	reconcile := flags.String("reconcile", "", "for a unit of one pull request a reconcile opens, the ID of the reconcile's list unit; needs --subject")
	cmd.RunE = runs(func(context.Context, []string) int {
		switch {
		case !ghJournalUnitID.MatchString(*unit):
			return refuse(cmd, "--unit %q is no unit ID: letters, digits, '.', '_' and '-', starting with a letter or a digit, at most 128", *unit)
		case !ghJournalField(*session):
			return refuse(cmd, "--session needs the controller's session, at most 256 bytes of text")
		case !slices.Contains(ghJournalTriggers, *trigger):
			return refuse(cmd, "--trigger %q is none of startup, tick and event", *trigger)
		case !ghJournalField(*producer):
			return refuse(cmd, "--producer needs the procedure's revision, at most 256 bytes of text")
		case *subject != "" && !ghJournalSubjectForm.MatchString(*subject):
			return refuse(cmd, "--subject %q is no pull request of the form <owner>/<repo>#<n>", *subject)
		case *trigger == "event" && *subject == "":
			return refuse(cmd, "--trigger event needs --subject, the pull request the event is of")
		case *reconcile != "" && *subject == "":
			return refuse(cmd, "--reconcile needs --subject: it names the list unit of a reconcile's unit of one pull request")
		case *reconcile != "" && (!ghJournalUnitID.MatchString(*reconcile) || *reconcile == *unit):
			return refuse(cmd, "--reconcile %q is no unit ID of another unit", *reconcile)
		}
		registration := ghJournalRegistration{unit: *unit, session: *session, trigger: *trigger, producer: *producer, subject: *subject, reconcile: *reconcile}
		if err := ghJournalOpen(environmentOf(os.Environ()), registration); err != nil {
			fmt.Fprintf(stderr, "legion gh-journal open: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, *unit)
		return 0
	})
	return cmd
}

// ghJournalUnitFlag is the --unit of close, path and curl: a registered unit, or the refusal.
func ghJournalUnitFlag(cmd *cobra.Command, stderr io.Writer, unit string) (*ghJournal, int) {
	if !ghJournalUnitID.MatchString(unit) {
		return nil, refuse(cmd, "--unit %q is no unit ID", unit)
	}
	j := ghJournalOf(environmentOf(os.Environ()), unit)
	if j == nil {
		fmt.Fprintf(stderr, "%s: the unit %s is not registered here (legion gh-journal open)\n", cmd.CommandPath(), unit)
		return nil, 1
	}
	return j, 0
}

func newGhJournalCloseCommand(stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "close --unit <id>",
		Short:  "record a unit's counts, last sequence number, observation digest and unacknowledged IDs",
		Hidden: true,
		Args:   noArguments,
	}
	unit := cmd.Flags().String("unit", "", "the unit to close")
	cmd.RunE = runs(func(context.Context, []string) int {
		j, code := ghJournalUnitFlag(cmd, stderr, *unit)
		if j == nil {
			return code
		}
		if err := j.close(); err != nil {
			fmt.Fprintf(stderr, "legion gh-journal close: %s: %v\n", *unit, err)
			return 1
		}
		return 0
	})
	return cmd
}

func newGhJournalPathCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "path --unit <id>",
		Short:  "print the path of a unit's journal, which the controller publishes",
		Hidden: true,
		Args:   noArguments,
	}
	unit := cmd.Flags().String("unit", "", "the unit whose journal to name")
	cmd.RunE = runs(func(context.Context, []string) int {
		j, code := ghJournalUnitFlag(cmd, stderr, *unit)
		if j == nil {
			return code
		}
		fmt.Fprintln(stdout, j.path(ghJournalFile))
		return 0
	})
	return cmd
}

func newGhJournalCurlCommand(stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "curl --unit <id> -- <curl argument>...",
		Short:  "run one curl request and record its start and its answer's headers in the unit's journal",
		Hidden: true,
	}
	unit := cmd.Flags().String("unit", "", "the unit the request belongs to")
	cmd.RunE = runs(func(ctx context.Context, args []string) int {
		argv, err := afterDash(cmd, args)
		if err != nil {
			return refuse(cmd, "%v", err)
		}
		if len(argv) == 0 {
			return refuse(cmd, "no curl arguments follow --")
		}
		j, code := ghJournalUnitFlag(cmd, stderr, *unit)
		if j == nil {
			return code
		}
		method, target, err := ghJournalCurlRequest(argv)
		if err != nil {
			return refuse(cmd, "%v", err)
		}
		return runGhJournalCurl(ctx, j, method, target, argv, stderr)
	})
	return cmd
}

// runGhJournalCurl runs curl with argv, its header file a FIFO of its own (-D, in a private
// directory under the role's /tmp), the CONNECT answers of a proxy left out of it
// (--suppress-connect-headers) and no .curlrc (-q). It records the request before curl starts,
// and the final answer the moment its header block reaches the FIFO (ghJournalCurlHeaders), while
// curl may still be reading the answer's body. It returns only once that reading has ended, so a
// close after it finds the record; no header is kept but the record's columns. curl gets this
// process's streams and environment as they are, so a token it is handed reaches it alone: the
// recorder reads none of its arguments' values but the URL, the method and an upload file's name,
// and none of its output. It answers curl's exit status, and forwards SIGTERM and SIGHUP to it as
// runGhChild forwards them to gh.
func runGhJournalCurl(ctx context.Context, j *ghJournal, method string, target *url.URL, argv []string, stderr io.Writer) int {
	curl, err := exec.LookPath("curl")
	if err != nil {
		fmt.Fprintf(stderr, "legion gh-journal curl: %v\n", err)
		return 127
	}
	dir, err := os.MkdirTemp("/tmp", "legion-gh-journal-")
	if err != nil {
		fmt.Fprintf(stderr, "legion gh-journal curl: %v\n", err)
		return 1
	}
	defer os.RemoveAll(dir)
	headers := filepath.Join(dir, "headers")
	forwarded := []os.Signal{syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		forwarded = append(forwarded, syscall.SIGHUP)
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, forwarded...)
	defer signal.Stop(signals)
	if cause := context.Cause(ctx); cause != nil {
		if status, ok := endedBySignal(cause); ok {
			return status
		}
		fmt.Fprintf(stderr, "legion gh-journal curl: %v\n", cause)
		return 1
	}
	stream, keeper, err := ghJournalHeaderStream(headers)
	if err != nil {
		fmt.Fprintf(stderr, "legion gh-journal curl: %v\n", err)
		return 1
	}
	defer stream.Close()
	child := exec.Command(curl, append([]string{"-q", "--suppress-connect-headers", "-D", headers}, argv...)...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	// With no deadline of its own, the start waits for the lock its bound alone, and never fails.
	request, _ := j.start(context.Background(), "curl", method, target)
	read := make(chan struct{})
	go func() {
		defer close(read)
		ghJournalCurlHeaders(stream, request)
	}()
	if err = child.Start(); err == nil {
		stop := forwardTo(child.Process, signals)
		err = child.Wait()
		stop()
	}
	// curl has ended: with keeper closed, the stream ends after the last byte curl wrote to it.
	_ = keeper.Close()
	<-read
	var exited *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exited):
		return procgroup.ExitStatus(exited.ProcessState)
	}
	fmt.Fprintf(stderr, "legion gh-journal curl: %v\n", err)
	return 1
}

// ghJournalHeaderStream makes path a FIFO, curl's header file, and opens it: stream, the end the
// recorder reads, and keeper, a writer that holds it open until curl has ended, so the stream
// ends then and only then, whether curl opened its header file once, more than once or not at
// all. Neither open waits for the other side, and neither descriptor reaches curl.
func ghJournalHeaderStream(path string) (stream, keeper *os.File, err error) {
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		return nil, nil, err
	}
	if stream, err = os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0); err != nil {
		return nil, nil, err
	}
	if keeper, err = os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err != nil {
		_ = stream.Close()
		return nil, nil, err
	}
	return stream, keeper, nil
}

// ghJournalCurlHeaders reads curl's header stream (-D), to which curl writes each header line as
// it arrives, and records request's answer the moment the final answer's header block ends: the
// empty line after a status line whose status is not 1xx, whose arrival is its response_at. A 1xx
// before the final answer writes a block of its own, and is no answer. It reads at most 1 MiB of
// headers, and drains the stream to its end, so curl never waits on a full pipe. A stream that
// ends with no final block, a request that got no answer, records nothing.
func ghJournalCurlHeaders(stream io.Reader, request *ghJournalRequest) {
	defer func() { _, _ = io.Copy(io.Discard, stream) }()
	lines := bufio.NewReader(io.LimitReader(stream, 1<<20))
	status, header := 0, http.Header(nil)
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "HTTP/"):
			status, header = 0, http.Header{}
			if fields := strings.Fields(line); len(fields) >= 2 && len(fields[1]) == 3 {
				status, _ = strconv.Atoi(fields[1])
			}
		case line == "":
			if status >= 200 {
				request.answered(time.Now(), status, header)
				return
			}
			status, header = 0, nil
		default:
			if name, value, ok := strings.Cut(line, ":"); ok && header != nil {
				header.Add(strings.TrimSpace(name), strings.TrimSpace(value))
			}
		}
	}
}

// ghJournalCurlValued are curl's long options that take a value (curl 8.14.1's `curl --help
// all`, each whose line names a <value>), and ghJournalCurlValuedShort its short ones.
var ghJournalCurlValued = map[string]bool{}

const ghJournalCurlValuedShort = "ACDEFHKPQTUXYbcdehmortuwxyz"

func init() {
	for name := range strings.FieldsSeq(`abstract-unix-socket alt-svc aws-sigv4 cacert capath cert
		cert-type ciphers config connect-timeout connect-to continue-at cookie cookie-jar
		create-file-mode crlfile curves data data-ascii data-binary data-raw data-urlencode
		delegation dns-interface dns-ipv4-addr dns-ipv6-addr dns-servers doh-url dump-header ech
		egd-file engine etag-compare etag-save expect100-timeout form form-string ftp-account
		ftp-alternative-to-user ftp-method ftp-port ftp-ssl-ccc-mode happy-eyeballs-timeout-ms
		haproxy-clientip header help hostpubmd5 hostpubsha256 hsts interface ip-tos ipfs-gateway
		json keepalive-cnt keepalive-time key key-type krb libcurl limit-rate local-port
		login-options mail-auth mail-from mail-rcpt max-filesize max-redirs max-time netrc-file
		noproxy oauth2-bearer output output-dir parallel-max pass pinnedpubkey preproxy proto
		proto-default proto-redir proxy proxy-cacert proxy-capath proxy-cert proxy-cert-type
		proxy-ciphers proxy-crlfile proxy-header proxy-key proxy-key-type proxy-pass
		proxy-pinnedpubkey proxy-service-name proxy-tls13-ciphers proxy-tlsauthtype
		proxy-tlspassword proxy-tlsuser proxy-user pubkey quote random-file range rate referer
		request request-target resolve retry retry-delay retry-max-time sasl-authzid service-name
		sigalgs socks4 socks4a socks5 socks5-gssapi-service socks5-hostname speed-limit speed-time
		ssl-sessions stderr telnet-option tftp-blksize time-cond tls-max tls13-ciphers
		tlsauthtype tlspassword tlsuser trace trace-ascii trace-config unix-socket upload-file
		upload-flags url url-query user user-agent variable vlan-priority write-out`) {
		ghJournalCurlValued[name] = true
	}
}

// ghJournalCurlRefused are the options that would make one curl more than one request, or no
// request, send its headers elsewhere than the recorder's file, read options the recorder does
// not see, or send a request whose method or route its URL does not name. --anyauth, --digest,
// --ntlm and --negotiate, and their --proxy- forms, send a request with no credential first, to
// learn what the server or the proxy asks for, and then the one that carries it.
// --no-suppress-connect-headers would mistake a proxy's CONNECT answer for the upstream answer.
var ghJournalCurlRefused = map[string]string{
	"location": "L", "location-trusted": "", "follow": "", "no-suppress-connect-headers": "",
	"retry": "", "retry-all-errors": "", "retry-connrefused": "",
	"retry-delay": "", "retry-max-time": "", "config": "K", "next": ":", "parallel": "Z",
	"parallel-immediate": "", "dump-header": "D", "request-target": "", "url-query": "", "get": "G",
	"help": "h", "manual": "M", "version": "V", "anyauth": "", "digest": "", "ntlm": "", "negotiate": "",
	"proxy-anyauth": "", "proxy-digest": "", "proxy-ntlm": "", "proxy-negotiate": "",
}

// ghJournalCurlKinds are curl's options that choose the kind of its request, each with that kind:
// -I a HEAD, --no-head a GET, -T a PUT, a data option a POST and a form option a multipart POST.
// curl makes no request where two options choose two kinds, -I and --no-head among them, in either
// order (measured on curl 8.14.1, which exits 2). A kind's method is its last word.
var ghJournalCurlKinds = map[string]string{
	"head": "HEAD", "I": "HEAD", "no-head": "GET", "upload-file": "PUT", "T": "PUT",
	"data": "POST", "data-ascii": "POST", "data-binary": "POST", "data-raw": "POST", "data-urlencode": "POST",
	"json": "POST", "d": "POST", "form": "multipart POST", "form-string": "multipart POST", "F": "multipart POST",
}

// ghJournalCurlRequest reads the method and the URL of the one request curl's argv makes, and
// refuses argv the recorder cannot read for certain: no URL or more than one, a URL that is no
// http or https URL, whose path holds a literal . or .. segment curl would normalize, or that
// curl would expand into several (globbing, unless the last of -g/--globoff and --no-globoff is -g),
// an upload file (-T) curl would expand into several, an upload to a URL whose path is empty or
// ends in /, which curl sends to that path with the
// file's name added, two kinds of request (ghJournalCurlKinds), an option of
// ghJournalCurlRefused, curl's variable expansion (--expand-*), or a long option written
// --<name>=<value>, which curl reads as the option with that value from 8.16 on, and so a method
// or a retry this reader does not see. A refusal names no value. The method is the last -X, else
// the kind's, else GET.
func ghJournalCurlRequest(argv []string) (string, *url.URL, error) {
	var urls []string
	method, kind, globoff, upload := "", "", false, false
	refusedShort := map[byte]bool{}
	for _, short := range ghJournalCurlRefused {
		if short != "" {
			refusedShort[short[0]] = true
		}
	}
	// choose reads an option, a long one's name or a short one's letter, before its value.
	choose := func(name string) error {
		switch name {
		case "globoff", "g":
			globoff = true
		case "no-globoff":
			globoff = false
		}
		chosen, ok := ghJournalCurlKinds[name]
		if ok && kind != "" && chosen != kind {
			return fmt.Errorf("curl makes no request of arguments that ask for both a %s and a %s, so gh-journal curl refuses them", kind, chosen)
		}
		if ok {
			kind = chosen
		}
		return nil
	}
	take := func(name, value string) error {
		switch name {
		case "request", "X":
			method = value
		case "url":
			urls = append(urls, value)
		case "upload-file", "T":
			upload = true
			if strings.ContainsAny(value, "{}[]") {
				return errors.New("curl would expand the upload file's braces or brackets into several uploads, each a request of its own, so gh-journal curl refuses them")
			}
		}
		return nil
	}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "--":
			urls = append(urls, argv[i+1:]...)
			i = len(argv)
		case strings.HasPrefix(arg, "--"):
			name := arg[2:]
			if option, _, valued := strings.Cut(name, "="); valued {
				return "", nil, fmt.Errorf("gh-journal curl reads each option's value from the argument after it, so it refuses curl's --%s written with =<value>: give the value as the next argument", option)
			}
			if _, refused := ghJournalCurlRefused[name]; refused || strings.HasPrefix(name, "expand-") {
				return "", nil, fmt.Errorf("gh-journal curl records one request whose method and route its URL names, so it refuses curl's %s", arg)
			}
			if err := choose(name); err != nil {
				return "", nil, err
			}
			if ghJournalCurlValued[name] {
				if i+1 == len(argv) {
					return "", nil, fmt.Errorf("curl's %s needs a value", arg)
				}
				i++
				if err := take(name, argv[i]); err != nil {
					return "", nil, err
				}
			}
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			for k := 1; k < len(arg); k++ {
				letter := arg[k]
				if refusedShort[letter] {
					return "", nil, fmt.Errorf("gh-journal curl records one request whose method and route its URL names, so it refuses curl's -%c", letter)
				}
				if err := choose(string(letter)); err != nil {
					return "", nil, err
				}
				if strings.IndexByte(ghJournalCurlValuedShort, letter) >= 0 {
					value := arg[k+1:]
					if value == "" {
						if i+1 == len(argv) {
							return "", nil, fmt.Errorf("curl's -%c needs a value", letter)
						}
						i++
						value = argv[i]
					}
					if err := take(string(letter), value); err != nil {
						return "", nil, err
					}
					break
				}
			}
		default:
			urls = append(urls, arg)
		}
	}
	if len(urls) != 1 {
		return "", nil, fmt.Errorf("gh-journal curl records one request, so its curl arguments name exactly one URL, not %d", len(urls))
	}
	target, err := url.Parse(urls[0])
	if err != nil || (target.Scheme != "https" && target.Scheme != "http") || target.Host == "" {
		return "", nil, errors.New("the request's URL is no http or https URL")
	}
	for segment := range strings.SplitSeq(target.EscapedPath(), "/") {
		if segment == "." || segment == ".." {
			return "", nil, errors.New("curl normalizes URL dot segments, so gh-journal curl needs a URL path with no . or .. segment")
		}
	}
	if !globoff && strings.ContainsAny(urls[0], "{}[]") {
		return "", nil, errors.New("curl would expand the URL's braces or brackets into several requests: give -g, or none")
	}
	if path := target.EscapedPath(); upload && (path == "" || strings.HasSuffix(path, "/")) {
		return "", nil, errors.New("curl adds the upload file's name to a URL whose path is empty or ends in /, so the request's route would not be its URL's: give the file's path in the URL")
	}
	if method == "" {
		method = http.MethodGet
		if kind != "" {
			method = kind[strings.LastIndexByte(kind, ' ')+1:]
		}
	}
	return strings.ToUpper(method), target, nil
}
