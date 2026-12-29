package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const (
	keeperOrderStates    = 20_000
	keeperOrderStatesEnv = "LEGION_TEST_KEEPER_ORDER_STATES"
	keeperOrderWorkers   = 4
	keeperOrderFiles     = 4
)

type keeperOrderRow struct {
	name                    string
	lines, rewrites, starts uint8
	cuts, halves, fresh     bool
	unsaved, untimed        bool
	older, records, pair    bool
	retimed, shortens       bool
	returns                 bool
	sources, sourceControl  bool
}

type keeperOrderFile struct {
	content string
	there   bool
	written time.Time
}

type keeperOrderSaved struct {
	content       string
	there         bool
	length, mtime int64
}

type keeperOrderKept struct {
	keptFile
	bound, sameFile bool
}

type keeperOrderState struct {
	files [keeperOrderFiles]keeperOrderFile
	saved [keeperOrderFiles]keeperOrderSaved
	owner string

	runs, claims, stale  bool
	kept                 [keeperOrderFiles]keeperOrderKept
	rewritten            uint64
	sourcesPending       bool
	declared, sourceCuts uint8
	lostSourceAnswer     bool

	half                     bool
	disk, shown              []keeperOrderFile
	answered, removed, whole []string
	passed                   []string
	lines, rewrites, starts  uint8
	now                      uint8
	older                    int64
}

var keeperOrderBegan = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

type keeperOrderStep struct {
	name string
	take func(r *keeperOrderRig, s *keeperOrderState) string
}

type keeperOrderRig struct {
	t       *testing.T
	row     keeperOrderRow
	dsnFile string
	db      *pgx.Conn
	conn    *ompsessions.Conn
	dir     string
	claim   string
	paths   [keeperOrderFiles]string
	k       *claudeKeeper
}

func newKeeperOrderRig(t *testing.T, row keeperOrderRow, dsn, dsnFile string, worker int) *keeperOrderRig {
	t.Helper()
	ctx := context.Background()
	r := &keeperOrderRig{t: t, row: row, dsnFile: dsnFile, dir: filepath.Join(t.TempDir(), "claude"), claim: "walk-" + strconv.Itoa(worker)}
	var err error
	if r.db, err = pgx.Connect(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.db.Close(ctx) })
	if r.conn, err = ompsessions.Connect(ctx, dsnFile); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeSessions(r.conn) })
	if err := ompsessions.CreateTables(ctx, r.conn); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(r.dir, "projects", "-legion-workspaces-legion-220", claudeSession+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	r.paths[0] = transcript
	for i, f := range r.newKeeper(true).files() {
		r.paths[i] = f.path
	}
	return r
}

func (r *keeperOrderRig) newKeeper(resumes bool) *claudeKeeper {
	resume := ""
	if resumes {
		resume = r.paths[0]
	}
	k, err := newClaudeKeeper([]string{"CLAUDE_CONFIG_DIR=" + r.dir, claudelaunch.SessionVariable + "=" + claudeSession,
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + r.dsnFile}, resume, "", io.Discard)
	if err != nil {
		r.t.Error(err)
	}
	return k
}

func (r *keeperOrderRig) ownerRow() string {
	return ompsessions.KeeperMetadataPrefix + r.claim + "/" + claudeSession
}

func (r *keeperOrderRig) main() int {
	if r.row.records {
		return 2
	}
	return 0
}

func (r *keeperOrderRig) must(err error) {
	if err != nil {
		panic(err)
	}
}

func (r *keeperOrderRig) put(s *keeperOrderState) {
	ctx := context.Background()
	paths := append(r.paths[:], r.ownerRow())
	batch := &pgx.Batch{}
	batch.Queue("DELETE FROM public.omp_session_files_parts WHERE path = ANY($1)", paths)
	batch.Queue("DELETE FROM public.omp_session_files WHERE path = ANY($1)", paths)
	const insert = "INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ($1, $2, $3, $4)"
	for i, row := range s.saved {
		if row.there {
			batch.Queue(insert, r.paths[i], row.content, row.mtime, row.length)
		}
	}
	if s.owner != "" {
		owner := strings.NewReplacer("DIR", r.dir, "CLAIM", r.claim).Replace(s.owner)
		batch.Queue(insert, r.ownerRow(), owner, 0, len(owner))
	}
	r.must(r.db.SendBatch(ctx, batch).Close())
	for i, f := range s.files {
		if err := os.Remove(r.paths[i]); err != nil && !errors.Is(err, os.ErrNotExist) {
			panic(err)
		}
		if f.there {
			r.must(os.WriteFile(r.paths[i], []byte(f.content), 0o600))
			r.must(os.Chtimes(r.paths[i], f.written, f.written))
		}
	}
	r.k = nil
	if !s.runs {
		return
	}
	r.k = r.newKeeper(s.kept[0].bound)
	if s.claims {
		r.own(s.starts)
	}
	r.k.conn, r.k.reopened, r.k.stale, r.k.rewrites = r.conn, r.conn.Reopened(), s.stale, s.rewritten
	r.k.sourcesPending = s.sourcesPending
	for i, f := range r.k.files() {
		path := f.path
		*f = s.kept[i].keptFile
		f.path = path
		if info, err := os.Lstat(r.paths[i]); err == nil && s.kept[i].sameFile {
			f.dev, f.ino = fileID(info)
		}
	}
}

func (r *keeperOrderRig) own(generation uint8) {
	r.k.own(r.claim, uint64(generation)+1, "opening-"+strconv.Itoa(int(generation)))
}

func (r *keeperOrderRig) get(s *keeperOrderState) {
	ctx := context.Background()
	for i, path := range r.paths {
		s.files[i] = keeperOrderFile{}
		if body, err := os.ReadFile(path); err == nil {
			info, err := os.Lstat(path)
			r.must(err)
			s.files[i] = keeperOrderFile{content: string(body), there: true, written: info.ModTime().UTC()}
			if r.k != nil {
				dev, ino := fileID(info)
				f := r.k.files()[i]
				s.kept[i].sameFile = f.dev == dev && f.ino == ino
			}
		}
	}
	s.saved, s.owner = [keeperOrderFiles]keeperOrderSaved{}, ""
	rows, err := r.db.Query(ctx, "SELECT f.path, f.content || COALESCE((SELECT string_agg(p.content, '' ORDER BY p.start_offset) "+
		"FROM public.omp_session_files_parts p WHERE p.path = f.path), ''), f.byte_len, f.mtime_ms "+
		"FROM public.omp_session_files f WHERE f.path = ANY($1)", append(r.paths[:], r.ownerRow()))
	r.must(err)
	defer rows.Close()
	for rows.Next() {
		var path string
		row := keeperOrderSaved{there: true}
		r.must(rows.Scan(&path, &row.content, &row.length, &row.mtime))
		if i := slices.Index(r.paths[:], path); i >= 0 {
			s.saved[i] = row
			continue
		}
		s.owner = strings.NewReplacer(r.dir, "DIR", r.claim, "CLAIM").Replace(row.content)
	}
	r.must(rows.Err())
	if s.runs = r.k != nil; !s.runs {
		return
	}
	r.conn = r.k.conn
	s.claims, s.stale, s.rewritten = r.k.fence != nil, r.k.stale, r.k.rewrites
	s.sourcesPending = r.k.sourcesPending
	for i, f := range r.k.files() {
		s.kept[i].keptFile, s.kept[i].bound = *f, f.path != ""
	}
}

func (s *keeperOrderState) key(main int) string {
	var text strings.Builder
	times := []int64{s.saved[main].mtime}
	for _, version := range s.disk {
		times = append(times, version.written.UnixMilli())
	}
	slices.Sort(times)
	times = slices.Compact(times)
	fmt.Fprintf(&text, "%d ", slices.Index(times, s.saved[main].mtime))
	for _, version := range s.disk {
		fmt.Fprintf(&text, "%q%d ", version.content, slices.Index(times, version.written.UnixMilli()))
	}
	for i := range s.files {
		f, row, kept := s.files[i], s.saved[i], s.kept[i]
		fmt.Fprintf(&text, "%t%q %t%q%d ", f.there, f.content, row.there, row.content, row.length)
		if s.runs {
			fmt.Fprintf(&text, "%t%t%t%t%t%t%t %d %d %v %d %t ", kept.bound, kept.sameFile, kept.marker, kept.extends, kept.recheck, kept.changed, kept.stopped,
				kept.saved, kept.source, kept.spans, len(kept.pending), kept.size == int64(len(f.content)) && kept.mtime.Equal(f.written))
			if i == 3 {
				fmt.Fprintf(&text, "%q%q ", kept.seen, kept.tail)
				for _, pending := range kept.pending {
					fmt.Fprintf(&text, "%d%d%x ", pending.state.saved, pending.from, pending.sum)
				}
			}
		}
	}
	for _, version := range s.shown {
		fmt.Fprintf(&text, "%q ", version.content)
	}
	fmt.Fprintf(&text, "%s %t%t%t%t %t%q%q %d %d %d %d", s.owner, s.runs, s.claims, s.stale, s.sourcesPending, s.half, s.answered, s.removed, s.lines, s.rewrites, s.starts, s.older)
	fmt.Fprintf(&text, " %q", s.passed)
	fmt.Fprintf(&text, " %d%d%t", s.declared, s.sourceCuts, s.lostSourceAnswer)
	return text.String()
}

func keeperOrderLines(content string) []string {
	return strings.FieldsFunc(content[:strings.LastIndexByte(content, '\n')+1], func(c rune) bool { return c == '\n' })
}

func keeperOrderLacks(content string, lines []string) bool {
	held := keeperOrderLines(content)
	return slices.ContainsFunc(lines, func(line string) bool { return !slices.Contains(held, line) })
}

func keeperOrderShown(records string) []string {
	lines := keeperOrderLines(records)
	for i, record := range lines {
		lines[i] = strings.Replace(record, "shown", "n", 1)
	}
	return lines
}

func (r *keeperOrderRig) wrong(s *keeperOrderState) string {
	main := r.main()
	held := keeperOrderLines(s.files[main].content)
	slices.Sort(held)
	if r.row.sources {
		if fault := keeperOrderSourceFault(s.saved[0].content, s.saved[3].content); fault != "" {
			return fault
		}
	}
	switch {
	case keeperOrderLacks(s.files[main].content, s.answered):
		return "a line that was answered as saved is not in the file"
	case keeperOrderLacks(s.saved[main].content, s.answered):
		return "a line that was answered as saved is not in the table"
	case keeperOrderLacks(s.files[main].content, s.whole):
		return "a line that stood whole on the disk is not in the file after the start"
	case len(slices.Compact(slices.Clone(held))) != len(held):
		return "a line stands twice in the file"
	case s.saved[main].length != int64(len(s.saved[main].content)):
		return "the table's length of the row is wrong"
	case r.row.pair && keeperOrderLacks(s.files[0].content+strings.Join(s.removed, "\n")+"\n", keeperOrderShown(s.files[2].content)):
		return "a record says that a line was shown, and the conversation lacks it"
	}
	return ""
}

func (r *keeperOrderRig) steps(s *keeperOrderState) []keeperOrderStep {
	var steps []keeperOrderStep
	step := func(name string, take func(r *keeperOrderRig, s *keeperOrderState) string) {
		steps = append(steps, keeperOrderStep{name, take})
	}
	file := s.files[r.main()]
	if s.runs {
		r.runSteps(s, step)
	}
	if len(keeperOrderLines(s.saved[0].content)) == 0 || s.starts == r.row.starts {
		return steps
	}
	step("the generation is killed, and the next one starts on the same volume", func(r *keeperOrderRig, s *keeperOrderState) string {
		return r.start(s, file, s.disk, s.files[2], s.shown)
	})
	offered := []keeperOrderFile{file}
	offer := func(back keeperOrderFile, versions int) {
		if slices.Contains(offered, back) {
			return
		}
		offered = append(offered, back)
		name := fmt.Sprintf("the node goes, its disk comes back with %q of second %d, and the next generation starts on it", back.content, back.written.Sub(keeperOrderBegan)/time.Second)
		step(name, func(r *keeperOrderRig, s *keeperOrderState) string {
			if r.row.retimed {
				back.written = r.tick(s)
			}
			return r.start(s, back, append(slices.Clone(s.disk[:versions]), back), s.files[2], s.shown)
		})
	}
	for i, version := range s.disk {
		if last := strings.LastIndexByte(strings.TrimRight(version.content, "\n"), '\n') + 1; r.row.cuts || r.row.halves {
			cut := version
			cut.content = version.content[:last+(len(version.content)-last)/2]
			offer(cut, i)
		}
		offer(version, i)
	}
	step("the next generation starts on a new volume", func(r *keeperOrderRig, s *keeperOrderState) string {
		for _, path := range r.paths {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				panic(err)
			}
		}
		return r.start(s, keeperOrderFile{}, nil, keeperOrderFile{}, nil)
	})
	if !r.row.pair {
		return steps
	}
	for i, version := range s.disk {
		for j, shown := range s.shown {
			if version == file && shown == s.files[2] || shown == s.files[2] && slices.Contains(offered, version) {
				continue
			}
			name := fmt.Sprintf("the node goes, its disk comes back with %q of second %d and the records %q, and the next generation starts on it",
				version.content, version.written.Sub(keeperOrderBegan)/time.Second, shown.content)
			step(name, func(r *keeperOrderRig, s *keeperOrderState) string {
				return r.start(s, version, slices.Clone(s.disk[:i+1]), shown, slices.Clone(s.shown[:j+1]))
			})
		}
	}
	return steps
}

func (r *keeperOrderRig) tick(s *keeperOrderState) time.Time {
	s.now++
	return keeperOrderBegan.Add(time.Duration(s.now) * time.Second)
}

func (r *keeperOrderRig) runSteps(s *keeperOrderState, step func(string, func(r *keeperOrderRig, s *keeperOrderState) string)) {
	file := s.files[r.main()].content
	line := fmt.Sprintf("{\"n\":%d}\n", s.lines+1)
	if r.row.sources {
		line = fmt.Sprintf("{\"n\":%d,\"source\":\"source-%d\"}\n", s.lines+1, s.lines+1)
		if s.declared <= s.lines && s.lines < r.row.lines {
			step("the plugin declares the next source before its words", func(r *keeperOrderRig, s *keeperOrderState) string {
				s.declared = s.lines + 1
				r.writeTo(3, keeperOrderSourceLine(s.declared), os.O_APPEND, r.tick(s))
				return ""
			})
		}
		if s.declared > 0 && s.sourceCuts == 0 {
			endings := []string{"", "{\"session\":"}
			if strings.Contains(s.saved[3].content, keeperOrderSourceLine(2)) {
				endings = append(endings, keeperOrderSourceLine(1))
			}
			for _, ending := range endings {
				step("the source list is cut to "+strconv.Quote(ending), func(r *keeperOrderRig, s *keeperOrderState) string {
					s.sourceCuts++
					r.writeTo(3, ending, os.O_TRUNC, r.tick(s))
					return ""
				})
			}
		}
		if !s.lostSourceAnswer && s.declared > 0 {
			step("a whole source-list save commits but its answer is lost", func(r *keeperOrderRig, s *keeperOrderState) string {
				s.lostSourceAnswer = true
				oldAppend, oldReplace := r.k.appendRow, r.k.replaceRow
				lost := func(write rowWrite) rowWrite {
					return func(ctx context.Context, conn *ompsessions.Conn, path string, saved int64, content []byte, at time.Time) error {
						err := write(ctx, conn, path, saved, content, at)
						if path == r.paths[3] && err == nil {
							return io.ErrUnexpectedEOF
						}
						return err
					}
				}
				r.k.appendRow, r.k.replaceRow = lost(oldAppend), lost(oldReplace)
				r.k.save(context.Background())
				r.k.appendRow, r.k.replaceRow = oldAppend, oldReplace
				return ""
			})
		}
	}
	appends := func(text string, half bool, lines uint8) func(r *keeperOrderRig, s *keeperOrderState) string {
		return func(r *keeperOrderRig, s *keeperOrderState) string {
			s.half, s.lines = half, s.lines+lines
			r.write(text, os.O_APPEND, r.tick(s))
			return ""
		}
	}
	switch {
	case s.half:
		step("Claude Code writes the rest of that line", appends(fmt.Sprintf(":%d}\n", s.lines), false, 0))
	case s.lines < r.row.lines && (!r.row.sources || s.declared > s.lines):
		step("Claude Code writes line "+strconv.Itoa(int(s.lines)+1), appends(line, false, 1))
		if r.row.halves {
			step("Claude Code writes half of line "+strconv.Itoa(int(s.lines)+1), appends("{\"n\"", true, 1))
		}
		if s.rewrites < r.row.rewrites && len(keeperOrderLines(file)) > 0 {
			step("Claude Code rewrites its file, which then holds only line "+strconv.Itoa(int(s.lines)+1), func(r *keeperOrderRig, s *keeperOrderState) string {
				s.lines++
				s.rewrites++
				s.answered, s.removed = nil, append(slices.Clone(s.removed), keeperOrderLines(file)...)
				r.write(line, os.O_TRUNC, r.tick(s))
				return ""
			})
		}
	}
	if kept, last := keeperOrderWithoutLast(file); r.row.shortens && !s.half && s.rewrites < r.row.rewrites && kept != "" {
		step("Claude Code rewrites its file without its last line", func(r *keeperOrderRig, s *keeperOrderState) string {
			s.rewrites++
			s.answered = slices.DeleteFunc(slices.Clone(s.answered), func(line string) bool { return line == last })
			s.removed = append(slices.Clone(s.removed), last)
			r.write(kept, os.O_TRUNC, r.tick(s))
			return ""
		})
	}
	if back, lines := keeperOrderLines(s.saved[r.main()].content), keeperOrderLines(file); r.row.returns && !s.half && s.rewrites < r.row.rewrites && len(back) > 0 && !slices.Equal(back, lines) {
		step("Claude Code rewrites its file back to the lines of its row", func(r *keeperOrderRig, s *keeperOrderState) string {
			gone := func(line string) bool { return !slices.Contains(back, line) }
			s.rewrites++
			s.answered = slices.DeleteFunc(slices.Clone(s.answered), gone)
			s.removed = slices.DeleteFunc(append(slices.Clone(s.removed), lines...), func(line string) bool { return !gone(line) })
			r.write(strings.Join(back, "\n")+"\n", os.O_TRUNC, r.tick(s))
			return ""
		})
	}
	if r.row.pair {
		recorded := keeperOrderShown(s.files[2].content)
		if i := slices.IndexFunc(s.answered, func(line string) bool { return !slices.Contains(recorded, line) }); i >= 0 {
			step("the plugin records that "+s.answered[i]+" was shown", func(r *keeperOrderRig, s *keeperOrderState) string {
				r.writeTo(2, strings.Replace(s.answered[i], "n", "shown", 1)+"\n", os.O_APPEND, r.tick(s))
				return ""
			})
		}
	}
	step("the periodic save runs", func(r *keeperOrderRig, _ *keeperOrderState) string {
		if r.row.sourceControl {
			r.k.sources.stopped = true
		}
		r.k.save(context.Background())
		return ""
	})
	if s.claims && len(keeperOrderLines(file)) > 0 {
		step("a save is asked for, and answered", func(r *keeperOrderRig, s *keeperOrderState) string { return r.ask(s, file) })
	}
}

func keeperOrderWithoutLast(content string) (kept, last string) {
	lines := keeperOrderLines(content)
	if len(lines) < 2 {
		return "", ""
	}
	last = lines[len(lines)-1]
	return strings.TrimSuffix(strings.TrimRight(content, "\n"), last), last
}

func (r *keeperOrderRig) write(text string, how int, at time.Time) {
	r.writeTo(r.main(), text, how, at)
}

func (r *keeperOrderRig) writeTo(file int, text string, how int, at time.Time) {
	out, err := os.OpenFile(r.paths[file], os.O_WRONLY|os.O_CREATE|how, 0o600)
	r.must(err)
	_, err = out.WriteString(text)
	r.must(errors.Join(err, out.Close(), os.Chtimes(r.paths[file], at, at)))
}

func (r *keeperOrderRig) ask(s *keeperOrderState, file string) string {
	ctx := context.Background()
	whole := file[:strings.LastIndexByte(file, '\n')+1]
	r.k.saveRequested(ctx)
	binding, journal := keeperBinding{SessionID: claudeSession, JournalID: "conversation"}, keeperJournal{JournalID: "conversation", Incarnation: r.k.incarnation()}
	request := keeperRequest{RequestID: "walk", SessionID: claudeSession, Operation: keeperSave}
	asked, at := s.answered, 0
	for line := range strings.SplitAfterSeq(whole, "\n") {
		if json.Valid([]byte(line)) {
			request.Rows = append(request.Rows, keeperRow{Binding: binding, Journal: journal, Location: keeperBytes{Kind: "bytes", FileID: r.paths[0],
				Start: int64(at), End: int64(at + len(line)), Digest: digestHex([]byte(line))}})
			if text := strings.TrimSuffix(line, "\n"); !slices.Contains(asked, text) {
				asked = append(slices.Clone(asked), text)
			}
		}
		at += len(line)
	}
	if r.row.records {
		request.Rows, request.RecordsThrough = nil, &keeperPrefix{Binding: binding, Journal: journal, End: int64(len(whole)), Digest: digestHex([]byte(whole))}
	}
	if len(asked) == 0 {
		return ""
	}
	if reply := r.k.answer(ctx, request); reply.Kind != keeperCommitted {
		return "a save that was asked for is refused, and nobody else writes"
	}
	s.answered = asked
	return ""
}

func (r *keeperOrderRig) start(s *keeperOrderState, file keeperOrderFile, disk []keeperOrderFile, shown keeperOrderFile, records []keeperOrderFile) string {
	if r.row.pair && shown.there && shown != s.files[2] {
		r.writeTo(2, shown.content, os.O_TRUNC, shown.written)
	}
	if file.there && file != s.files[r.main()] {
		r.write(file.content, os.O_TRUNC, file.written)
	}
	s.half, s.disk, s.shown = false, disk, records
	s.whole = slices.DeleteFunc(keeperOrderLines(file.content), func(line string) bool {
		return slices.Contains(s.removed, line) || slices.Contains(s.passed, line)
	})
	if r.row.older && s.starts == 0 {
		s.older = s.kept[0].saved
	}
	s.starts++
	r.k = r.newKeeper(true)
	r.own(s.starts)
	before := r.contents()
	err := r.k.open(context.Background(), r.conn)
	r.conn = r.k.conn
	if err != nil {
		return "the start fails: " + err.Error()
	}
	if r.row.sources {
		s.declared = keeperOrderDeclaredSources(r.contents()[3])
	}
	at := r.tick(s)
	for i, content := range r.contents() {
		if content != before[i] {
			r.must(os.Chtimes(r.paths[i], at, at))
		}
	}
	held := keeperOrderLines(r.contents()[r.main()])
	s.passed = nil
	for _, version := range s.disk {
		for _, line := range keeperOrderLines(version.content) {
			if !slices.Contains(held, line) && !slices.Contains(s.whole, line) && !slices.Contains(s.passed, line) {
				s.passed = append(s.passed, line)
			}
		}
	}
	return ""
}

func (r *keeperOrderRig) contents() (all [keeperOrderFiles]string) {
	for i, path := range r.paths {
		body, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			panic(err)
		}
		all[i] = string(body)
	}
	return all
}

func (r *keeperOrderRig) olderSaves(s *keeperOrderState) string {
	if s.older == 0 {
		return ""
	}
	var moved *ompsessions.MovedError
	if err := ompsessions.Append(context.Background(), r.conn, r.paths[0], s.older, []byte("{\"older\":1}\n"), time.Now()); !errors.As(err, &moved) {
		return "the older launcher saves over the session that the new one took"
	}
	return ""
}

func (r *keeperOrderRig) after(s keeperOrderState, step keeperOrderStep) (next keeperOrderState, fault string) {
	next = s
	r.put(&next)
	if fault = step.take(r, &next); fault != "" {
		return next, fault
	}
	r.get(&next)
	for i, row := range s.saved {
		if row.there && next.saved[i].mtime < row.mtime {
			return next, "the time of a saved row goes back"
		}
	}
	if fault = r.wrong(&next); fault == "" {
		fault = r.olderSaves(&next)
	}
	next.whole = nil
	if file := next.files[2]; r.row.pair && file.there && (len(next.shown) == 0 || next.shown[len(next.shown)-1].content != file.content) {
		next.shown = append(slices.Clone(next.shown), file)
	}
	if file := next.files[r.main()]; file.there && (len(next.disk) == 0 || next.disk[len(next.disk)-1] != file) {
		next.disk = append(slices.Clone(next.disk), file)
	}
	return next, fault
}

type keeperOrderNode struct {
	state  keeperOrderState
	parent int
	step   string
}

type keeperOrderFault struct {
	text, step string
	count      int
	node       int
}

type keeperOrderWalk struct {
	nodes  []keeperOrderNode
	faults []*keeperOrderFault
	tried  int
}

func (w *keeperOrderWalk) words(node int, last string) string {
	words := []string{last}
	for ; node > 0; node = w.nodes[node].parent {
		words = append(words, w.nodes[node].step)
	}
	slices.Reverse(words)
	return strings.Join(words, "\n    ")
}

func (row keeperOrderRow) begin(r *keeperOrderRig) keeperOrderState {
	var s keeperOrderState
	r.put(&s)
	first := "{\"n\":1}\n"
	if row.sources {
		first = "{\"n\":1,\"source\":\"source-1\"}\n"
		source := keeperOrderSourceLine(1)
		s.declared = 1
		s.files[3] = keeperOrderFile{content: source, there: true, written: keeperOrderBegan}
		s.saved[3] = keeperOrderSaved{content: source, there: true, length: int64(len(source)), mtime: keeperOrderBegan.UnixMilli()}
	}
	if !row.fresh || row.records {
		s.lines = 1
		s.files[0] = keeperOrderFile{content: first, there: true, written: keeperOrderBegan}
		s.saved[0] = keeperOrderSaved{content: first, there: true, length: int64(len(first)), mtime: keeperOrderBegan.UnixMilli()}
		if row.records {
			s.lines = 0
		}
		if row.untimed {
			s.saved[0] = keeperOrderSaved{content: "{\"older\":1}\n", there: true, length: 12}
		}
		if row.unsaved {
			main := r.main()
			if s.files[main].there {
				s.disk = []keeperOrderFile{s.files[main]}
			}
			s.lines++
			s.files[main] = keeperOrderFile{content: s.files[main].content + fmt.Sprintf("{\"n\":%d}\n", s.lines), there: true, written: r.tick(&s)}
		}
		r.put(&s)
	}
	if row.untimed || row.unsaved {
		s.disk = append(s.disk, s.files[r.main()])
		return s
	}
	r.k = r.newKeeper(s.files[0].there)
	if !row.older {
		r.own(0)
	}
	r.must(r.k.open(context.Background(), r.conn))
	if row.sources {
		s.declared = keeperOrderDeclaredSources(r.contents()[3])
	}
	for _, path := range r.paths {
		if err := os.Chtimes(path, keeperOrderBegan, keeperOrderBegan); err != nil && !errors.Is(err, os.ErrNotExist) {
			panic(err)
		}
	}
	if r.get(&s); s.files[r.main()].there {
		s.disk = []keeperOrderFile{s.files[r.main()]}
	}
	return s
}

func walkKeeperOrders(t *testing.T, row keeperOrderRow, most int) *keeperOrderWalk {
	t.Helper()
	dsn, dsnFile := testdb.DSNFile(t, "legion_keeper_orders")
	rigs := make([]*keeperOrderRig, keeperOrderWorkers)
	for i := range rigs {
		rigs[i] = newKeeperOrderRig(t, row, dsn, dsnFile, i)
	}
	w := &keeperOrderWalk{nodes: []keeperOrderNode{{state: row.begin(rigs[0]), parent: -1}}}
	seen := map[string]struct{}{w.nodes[0].state.key(rigs[0].main()): {}}
	type outcome struct {
		state       keeperOrderState
		step, fault string
	}
	for from := 0; from < len(w.nodes); {
		level := w.nodes[from:]
		outcomes := make([][]outcome, len(level))
		work := make(chan int)
		var workers sync.WaitGroup
		for _, r := range rigs {
			workers.Go(func() {
				for i := range work {
					for _, step := range r.steps(&level[i].state) {
						next, fault := r.after(level[i].state, step)
						outcomes[i] = append(outcomes[i], outcome{next, step.name, fault})
					}
				}
			})
		}
		for i := range level {
			work <- i
		}
		close(work)
		workers.Wait()
		for i, found := range outcomes {
			for _, o := range found {
				w.tried++
				if o.fault != "" {
					w.fails(from+i, o.step, o.fault)
					continue
				}
				key := o.state.key(rigs[0].main())
				if _, known := seen[key]; !known {
					seen[key] = struct{}{}
					w.nodes = append(w.nodes, keeperOrderNode{o.state, from + i, o.step})
				}
			}
		}
		from += len(level)
		if len(w.nodes) > most {
			w.fails(0, "", "the walk is cut, so it proves nothing")
			return w
		}
	}
	return w
}

func (w *keeperOrderWalk) fails(node int, step, text string) {
	if i := slices.IndexFunc(w.faults, func(f *keeperOrderFault) bool { return f.text == text }); i >= 0 {
		w.faults[i].count++
		return
	}
	w.faults = append(w.faults, &keeperOrderFault{text: text, step: step, count: 1, node: node})
}

var keeperOrderRows = []keeperOrderRow{
	{name: "a conversation with an unsaved line on the disk", lines: 2, starts: 2, cuts: true, unsaved: true},
	{name: "a conversation that Claude Code rewrites", lines: 3, rewrites: 1, starts: 1, cuts: true},
	{name: "a conversation that Claude Code shortens", lines: 2, rewrites: 1, starts: 1, cuts: true, shortens: true},
	{name: "a conversation that Claude Code rewrites and then writes back", lines: 2, rewrites: 2, starts: 2, returns: true},
	{name: "a row without a time that differs from the file", lines: 1, starts: 1, untimed: true},
	{name: "an older launcher beside the new one", lines: 2, starts: 1, older: true},
	{name: "a record of handled messages that was not saved", lines: 2, starts: 2, unsaved: true, records: true},
	{name: "a conversation and the record of its messages", lines: 2, starts: 1, pair: true},
	{name: "a whole source list through append cut lost answer and takeover", lines: 2, starts: 1, sources: true},
	{name: "a whole source list through a transcript rewrite", lines: 2, rewrites: 1, starts: 1, sources: true},
}

var wideKeeperOrderRows = []keeperOrderRow{
	{name: "a new session", lines: 3, starts: 2, halves: true, fresh: true},
	{name: "a longer conversation", lines: 4, starts: 3, cuts: true},
	{name: "a conversation with lines that are written by halves", lines: 3, starts: 2, halves: true},
	{name: "a conversation that is rewritten twice", lines: 5, rewrites: 2, starts: 2, cuts: true},
	{name: "a conversation that is shortened and rewritten", lines: 4, rewrites: 2, starts: 2, cuts: true, shortens: true},
	{name: "an older launcher beside the new one, and a rewrite", lines: 4, rewrites: 1, starts: 2, older: true},
	{name: "a longer record of handled messages", lines: 3, starts: 3, halves: true, records: true},
	{name: "a rewritten conversation and the record of its messages", lines: 4, rewrites: 1, starts: 2, pair: true},
}

func TestNoOrderOfEventsLosesASavedLine(t *testing.T) {
	t.Parallel()
	rows, most := keeperOrderRows, keeperOrderStates
	if states := os.Getenv(keeperOrderStatesEnv); states != "" {
		var err error
		if most, err = strconv.Atoi(states); err != nil {
			t.Fatalf("%s holds %q, want a number of states", keeperOrderStatesEnv, states)
		}
		rows = slices.Concat(keeperOrderRows, wideKeeperOrderRows)
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			began := time.Now()
			w := walkKeeperOrders(t, row, most)
			for _, fault := range w.faults {
				t.Errorf("%s (%d times); the shortest order:\n    %s", fault.text, fault.count, w.words(fault.node, fault.step))
			}
			t.Logf("%s: %d states and %d steps in %s", row.name, len(w.nodes), w.tried, time.Since(began).Round(time.Millisecond))
		})
	}
}

func TestTheKeeperWalkSeesALoss(t *testing.T) {
	t.Parallel()
	row := keeperOrderRow{name: "a disk that comes back with a new time", lines: 3, rewrites: 1, starts: 1, retimed: true}
	w := walkKeeperOrders(t, row, keeperOrderStates)
	const want = "a line that was answered as saved is not in the file"
	if !slices.ContainsFunc(w.faults, func(f *keeperOrderFault) bool { return f.text == want }) {
		t.Fatalf("the walk does not find that %s, in %d states", want, len(w.nodes))
	}
}

func keeperOrderSourceLine(n uint8) string {
	return fmt.Sprintf("{\"session\":\"session-%d\",\"complete\":true,\"sources\":[\"source-%d\"]}\n", n, n)
}

func keeperOrderDeclaredSources(content string) uint8 {
	if content != "" && !strings.HasSuffix(content, "\n") {
		return 0
	}
	var declared uint8
	for _, line := range keeperOrderLines(content) {
		var entry struct {
			Sources []string `json:"sources"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil {
			return 0
		}
		for _, source := range entry.Sources {
			number, err := strconv.ParseUint(strings.TrimPrefix(source, "source-"), 10, 8)
			if err == nil && strings.HasPrefix(source, "source-") {
				declared = max(declared, uint8(number))
			}
		}
	}
	return declared
}

func keeperOrderSourceFault(transcript, sources string) string {
	named := make(map[string]bool)
	for _, line := range keeperOrderLines(sources) {
		var source struct {
			Session  string   `json:"session"`
			Complete bool     `json:"complete"`
			Sources  []string `json:"sources"`
		}
		if json.Unmarshal([]byte(line), &source) != nil || !source.Complete {
			return ""
		}
		named[source.Session] = true
		for _, id := range source.Sources {
			named[id] = true
		}
	}
	if len(named) == 0 || !strings.HasSuffix(sources, "\n") {
		return ""
	}
	for _, line := range keeperOrderLines(transcript) {
		var row struct {
			Source string `json:"source"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.Source != "" && !named[row.Source] {
			return "a saved whole source list omits a session whose words the saved transcript holds"
		}
	}
	return ""
}

func TestTheKeeperWalkSeesMissingSourceEvidence(t *testing.T) {
	t.Parallel()
	row := keeperOrderRow{name: "source saves disabled", lines: 2, sources: true, sourceControl: true}
	w := walkKeeperOrders(t, row, keeperOrderStates)
	const want = "a saved whole source list omits a session whose words the saved transcript holds"
	if !slices.ContainsFunc(w.faults, func(f *keeperOrderFault) bool { return f.text == want }) {
		t.Fatalf("the walk does not detect missing source evidence in %d states", len(w.nodes))
	}
}

func TestKeeperSourceWalkRedeclaresASourceLostAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, staleProcess := range []bool{false, true} {
		t.Run(fmt.Sprintf("stale process declaration %t", staleProcess), func(t *testing.T) {
			t.Parallel()
			dsn, dsnFile := testdb.DSNFile(t, "legion_keeper_source_restart")
			row := keeperOrderRow{lines: 2, starts: 1, sources: true}
			r := newKeeperOrderRig(t, row, dsn, dsnFile, 0)
			s := row.begin(r)
			take := func(name string) string {
				t.Helper()
				steps := r.steps(&s)
				at := slices.IndexFunc(steps, func(step keeperOrderStep) bool { return step.name == name })
				if at < 0 {
					t.Fatalf("the source walk does not offer %q", name)
				}
				next, fault := r.after(s, steps[at])
				s = next
				return fault
			}
			for _, name := range []string{"the plugin declares the next source before its words", "the next generation starts on a new volume"} {
				if fault := take(name); fault != "" {
					t.Fatalf("%s: %s", name, fault)
				}
			}
			if strings.Contains(s.files[3].content, `"source-2"`) {
				t.Fatal("the fixture retained the unsaved source declaration on the new volume")
			}
			if staleProcess {
				s.declared = 2
			}
			canWrite := slices.ContainsFunc(r.steps(&s), func(step keeperOrderStep) bool { return step.name == "Claude Code writes line 2" })
			if canWrite != staleProcess {
				t.Fatalf("writing words without their source in the restored list is offered %t, want %t", canWrite, staleProcess)
			}
			if !staleProcess {
				if fault := take("the plugin declares the next source before its words"); fault != "" {
					t.Fatal(fault)
				}
			}
			if fault := take("Claude Code writes line 2"); fault != "" {
				t.Fatal(fault)
			}
			fault := take("a whole source-list save commits but its answer is lost")
			if staleProcess {
				const want = "a saved whole source list omits a session whose words the saved transcript holds"
				if fault != want {
					t.Fatalf("the stale-process negative control found %q, want %q", fault, want)
				}
				return
			}
			if fault != "" {
				t.Fatal(fault)
			}
			if fault := take("the periodic save runs"); fault != "" {
				t.Fatal(fault)
			}
			if !strings.Contains(s.saved[0].content, `"source":"source-2"`) || !strings.Contains(s.saved[3].content, `"source-2"`) {
				t.Fatalf("the redeclared source did not cover its saved words: transcript %q, sources %q", s.saved[0].content, s.saved[3].content)
			}
		})
	}
}

func TestKeeperSourceWalkKeepsARestoredDeclarationAcrossASameVolumeStart(t *testing.T) {
	t.Parallel()
	dsn, dsnFile := testdb.DSNFile(t, "legion_keeper_source_same_volume")
	row := keeperOrderRow{lines: 2, starts: 1, sources: true}
	r := newKeeperOrderRig(t, row, dsn, dsnFile, 0)
	s := row.begin(r)
	for _, name := range []string{
		"the plugin declares the next source before its words",
		"the generation is killed, and the next one starts on the same volume",
		"Claude Code writes line 2",
		"the periodic save runs",
	} {
		steps := r.steps(&s)
		at := slices.IndexFunc(steps, func(step keeperOrderStep) bool { return step.name == name })
		if at < 0 {
			t.Fatalf("the source walk does not offer %q after retaining a declaration", name)
		}
		next, fault := r.after(s, steps[at])
		if fault != "" {
			t.Fatalf("%s: %s", name, fault)
		}
		s = next
	}
	if !strings.Contains(s.saved[0].content, `"source":"source-2"`) || !strings.Contains(s.saved[3].content, `"source-2"`) {
		t.Fatalf("the restored declaration did not cover the next words: transcript %q, sources %q", s.saved[0].content, s.saved[3].content)
	}
}
