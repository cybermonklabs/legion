//go:build catchupload

package loadrun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// fullTables is the columns of each table of rows. Every process of the run writes its own file of a table,
// <table>-<process>.tsv, while it runs, so that the rows of one that is killed stand but for its last
// second. Times are nanoseconds of the machine's one clock, and one that never came is empty.
var fullTables = map[string]string{
	// One row for each copy that a writer stored: when it had the message from the log, when it first sent
	// the copy and when the store confirmed it.
	"appends": "session\tmessage\tnumber\tbefore\tqueued\tsent\tanswered\ttries",
	// One row for each copy whose answer never came, and which the writer then found stored.
	"found":    "session\tmessage\tqueued\tfound",
	"refusals": "at\tsession\treason\tcondition\tnamed",
	// One row for each newest copy of a session for which the store named an older one: from the first such refusal
	// until the store took the next copy. A lag that is over by nothing has no end, and a fault of the server has none.
	"lower": "at\tended\tsession\tnumber\tnamed\ttimes\tfinding",
	// One row for each answer to a question for a copy that the leader's search has missed: from the leader, which is
	// asked as every program asks, and from each server by a direct get. These searches are not among those below.
	"searched": "at\tsession\tnumber\tfinding\tserver\thow\tquestion\tanswer\ttook_ns",
	// One row for each pass of the owner over a slice, from its first write to the slice's place, and one for each write
	// of such a pass: a session's row or the slice's place.
	"numbers": "slice\tsent\tanswered\trows\tmailbox_up_to\tlog_up_to",
	"kept":    "what\tkey\tsent\tanswered\ttries",
	// One row for each group of writes that the writer let go to a stream, and through which of its gates: how long its first
	// one had waited, and whether the longest time between two groups opened the gate while an answer was missing.
	"gates": "at\tstream\tgate\twrites\tshut_ns\tlatest",
	// One row for each server at each look at a stream's log: the leader's last entry, and how many entries the server
	// has not confirmed to it.
	"raft": "at\tstream\tserver\tentry\tbehind",
	// One row for each session's last copy at each look: the number that the leader names for the subject, and the highest
	// one in the files of each server.
	"names":     "at\tsubject\tplanted\tlook\tleader\tnamed\tn1\tn2\tn3\tfinding",
	"takeovers": "at\tstep\tseconds\tcopies\traised",
	"alerts":    "at\tsession\twhat",
	// One row for each request that has a server look for a subject in the mailbox.
	"searches": "at\tanswered\tsubject\twhy",
	// One row for each write of a place: when it was answered, and how long it took from its first try.
	"places": "session\tnumber\tanswered\ttook_ns\tbefore\tafter\trevision",
	// One row for each read of a session that found something or took long. page_reads is the copies that the replica read
	// for the page. old says that the page or the wait is the word of the reader of old copies, and waits_for what a
	// wait is for.
	"reads": "session\twhy\tasked\tanswered\tnewest\tplace\tcopies\told\tpage_reads\tquestion\twait_ms\twaits_for",
	// One row for each question of a session, but for the heartbeats that found nothing: when it was asked first and
	// answered at last, and how often it was sent for that.
	"questions": "session\tquestion\twhy\tasked\tanswered\ttries\tplace\tcopies\twait_ms\told",
	// One row for each question that the reader of old copies got, and why it said to wait.
	"old-answers": "session\tquestion\tasked\tanswered\tafter\tcopies\twait_ms\tsaid",
	// One row for each time that the reader of old copies asked the leader for a number that the way up did not bring, with
	// what it found, a fullOldFound.
	"old-gets": "session\tnumber\tasked\tanswered\tfound\terror",
	// One row for each copy that the server said it does not have although the mailbox did not begin behind
	// it, with how often it was asked and whether the copy came.
	"asked-again": "at\tended\tsession\tnumber\ttries\tcame",
	// Each time that the reader of old copies had its consumer read from another number on, and each time that it brought
	// nothing.
	"consumers":       "at\tfrom\tmade\tserver\tpending",
	"late-looks":      "at\tread\tserver_last\tmailbox_last",
	"late-deletions":  "at\tserver",
	"accepted-ends":   "at\tthrough\tuntil",
	"consumer-errors": "at\tfrom\terror",
	// One row for each stretch that the reader of old copies read, with how often its way up had begun.
	"stretches": "from\tuntil\tasked\tanswered\tcopies\tsessions_waiting\tcopies_held\tway",
	// One row for each write of the driver: the moment at which it was due, and when it was sent and
	// answered. What lies between the first two is the driver's own delay, and in no time that is judged.
	"publishes": "kind\tdue\tsent\tanswered\tmessage\trecipients\ttries",
	// One row for each message of the log alone, which goes once, with what the log said where it refused it.
	"sends": "due\tanswered\trefusal",
	// One row for each copy that a session got: when the log had stored its message and the mailbox the
	// copy, when the session had it, whether it came live or by a read, and when its receipt was answered.
	"received": "session\tnumber\tbefore\tmessage\tlogged\tstored\tgot\thow\tconfirmed",
	// What the ledger read from the files of the servers: one row for each copy in the mailbox, once from the server
	// that leads it, which is n1, or n2 after n1 did not come back in time; after a server stopped also from the
	// others that hold the mailbox. And one for each session that a message names. The newest copy and the place of
	// each session as the preparation left them are where both begin.
	"mailbox": "server\tnumber\tsession\tbefore\tmessage\tstored",
	"owed":    "session\tmessage",
	"begin":   "session\tnewest\tplace",
	// One row for each live text that the program lost on purpose.
	"lost": "session\tnumber\tmessage\tat",
	"gaps": "session\tat\tplace\tgone\tfirst",
	// One row for each copy beside its chain of which a session was told.
	"beside": "session\tat\tnumber",
	// One row for each live text whose number of the copy before it, by NATS, is not the one in the copy.
	"nats-last": "session\tnumber\tbefore\tnats_last\trights_changed",
	// One row for each session that came back: when it was let in, and when it had every copy and each receipt was
	// answered.
	"returns": "phase\tsession\tconnected\tcaught_up",
	// The same with the moment at which it had every copy, whether or not it had confirmed them.
	"complete": "phase\tsession\tconnected\thad_all",
	// One row for each sign that a server which part 7 stopped is back: when its process started, and when the sign
	// first showed. That is empty where it did not come while the program waited for it.
	"signs": "phase\tserver\tsign\tstarted\tat",
	// The moment at which a writer that was told to stand still did so, with how many copies stored whose
	// numbers were not, how many decided and not sent, and when it had sent its last mark as the owner.
	"stands":      "at\tstored\tdecided\tmarked",
	"memory":      "at\tphase\tshare",
	"driver-late": "at\tlate_ns",
	// One row a second for the disk under each server's store, and one for each write of 4 KiB that the
	// driver syncs there five times a second, which says what the disk itself was like.
	"disks": "at\tphase\tserver\twrites\tbytes\tflushes",
	// What each server itself has read from its disk and written to it since it began, and how often it had to
	// wait for a page: what comes out of the machine's memory is in neither. write_calls is its calls to write
	// anything, also to its connections, and no writes of the disk: those are in disks, for everybody.
	"disk-own":   "at\tphase\tserver\tread_bytes\twrite_bytes\tmajor_faults\twrite_calls",
	"disk-probe": "at\tserver\ttook_ns",
	// One row for the disk under each server's store: how long the writes of disk-probe took in the last minutes
	// before the load.
	"disk-before": "server\tpath\tdevice\tfrom\tuntil\twrites\tp99_ms\tlongest_ms",
	"processes":   "at\tphase\tprocess\tcpu_seconds\tresident_bytes",
	"stores":      "at\tphase\tstream\tserver\tblocks\tfile_bytes\tfirst\tlast\tmessages\tbytes",
	// One row for each time that a server read a block of its mailbox from its file, with the copy that a
	// writer was storing then behind one that lies in it, if any.
	"block-loads": "server\tblock\tfirst\topened\tclosed\tfor_an_append",
	// One row for each copy whose session's last one lay in a block that the leader had to read for it.
	"cold-appends": "session\tnumber\tbefore\tqueued\tsent\tanswered\tblock\tread_ns",
	"minutes":      "question\tphase\twhat\tminute\tfrom\tcount\tp99_seconds\tlongest_seconds\tlimit\theld",
	// One row a second for each process: how long its disk took for the rows of that second.
	"rows-written": "at\ttook_ns",
}

// fullRows keeps the rows of a process and puts them on disk once a second. A disk can stand still for half a second, and
// a writer whose rows waited for it would stand still as well, which no writer in production does.
type fullRows struct {
	dir, process string
	// writing is held for as long as the disk takes, and mu only to note a row.
	writing sync.Mutex
	mu      sync.Mutex
	files   map[string]*fullTable
	stop    chan struct{}
	stopped sync.WaitGroup
}

type fullTable struct {
	// file is made by the first write of the table, since a disk that stands still keeps a new file waiting too.
	file *os.File
	// noted are the rows since the last write, and going those that it wrote, whose memory the next ones take.
	noted, going []byte
}

func newFullRows(dir, process string) *fullRows {
	r := &fullRows{dir: dir, process: process, files: map[string]*fullTable{}, stop: make(chan struct{})}
	r.stopped.Go(func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.stop:
				return
			case <-ticker.C:
				began := time.Now()
				r.flush()
				r.row("rows-written", began, int(time.Since(began)))
			}
		}
	})
	return r
}

// flush returns once every row that was noted before the call is in its file, also where a write was under way.
func (r *fullRows) flush() {
	r.writing.Lock()
	defer r.writing.Unlock()
	r.mu.Lock()
	for _, table := range r.files {
		table.noted, table.going = table.going[:0], table.noted
	}
	files := maps.Clone(r.files)
	r.mu.Unlock()
	for name, table := range files {
		if table.file == nil {
			table.file = r.open(name)
		}
		if _, err := table.file.Write(table.going); err != nil {
			panic(fmt.Sprintf("write the rows of %s: %v", name, err))
		}
	}
}

func (r *fullRows) close() {
	close(r.stop)
	r.stopped.Wait()
	r.flush()
	for _, table := range r.files {
		_ = table.file.Close()
	}
}

func (r *fullRows) row(table string, values ...any) {
	line := make([]byte, 0, 128)
	for i, value := range values {
		if i != 0 {
			line = append(line, '\t')
		}
		switch value := value.(type) {
		case time.Time:
			if !value.IsZero() {
				line = strconv.AppendInt(line, value.UnixNano(), 10)
			}
		case string:
			line = append(line, value...)
		case uint64:
			line = strconv.AppendUint(line, value, 10)
		case int:
			line = strconv.AppendInt(line, int64(value), 10)
		default:
			line = fmt.Append(line, value)
		}
	}
	line = append(line, '\n')
	r.mu.Lock()
	defer r.mu.Unlock()
	open := r.files[table]
	if open == nil {
		if _, ok := fullTables[table]; !ok {
			panic("no table of rows is called " + table)
		}
		open = &fullTable{}
		r.files[table] = open
	}
	open.noted = append(open.noted, line...)
}

// open makes the file of the table called name, with its head where the file is new.
func (r *fullRows) open(name string) *os.File {
	file := must(os.OpenFile(filepath.Join(r.dir, name+"-"+r.process+".tsv"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644))
	if must(file.Stat()).Size() == 0 {
		must(file.WriteString(fullTables[name] + "\n"))
	}
	return file
}

// fullCells is one row as it is read back, by the names of its columns.
type fullCells struct {
	columns map[string]int
	values  []string
}

func (c fullCells) text(column string) string {
	at, ok := c.columns[column]
	if !ok {
		panic("the rows have no column " + column)
	}
	return c.values[at]
}

func (c fullCells) number(column string) uint64 {
	n, _ := strconv.ParseUint(c.text(column), 10, 64)
	return n
}

func (c fullCells) time(column string) time.Time {
	n, err := strconv.ParseInt(c.text(column), 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// fullEachRow goes through the rows of every process's file of table.
func fullEachRow(dir, table string, visit func(process string, row fullCells)) error {
	names, err := filepath.Glob(filepath.Join(dir, table+"-*.tsv"))
	if err != nil {
		return err
	}
	for _, name := range names {
		process := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(name), table+"-"), ".tsv")
		if err := fullEachRowOf(name, func(row fullCells) { visit(process, row) }); err != nil {
			return err
		}
	}
	return nil
}

func fullEachRowOf(name string, visit func(row fullCells)) error {
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 1<<16), 1<<20)
	row := fullCells{}
	for lines.Scan() {
		values := strings.Split(lines.Text(), "\t")
		if row.columns == nil {
			row.columns = map[string]int{}
			for i, column := range values {
				row.columns[column] = i
			}
			continue
		}
		// The last line of a process that was killed can be cut.
		if len(values) != len(row.columns) {
			continue
		}
		row.values = values
		visit(row)
	}
	return lines.Err()
}

// fullCopy is a copy as a server gives it.
type fullCopy struct {
	fullStored
	Data []byte
}

// fullGetAt reads the copy with a number at the leader of the mailbox. With AnswerLate its answer comes as much
// later as it would from a slower server.
func fullGetAt(ctx context.Context, nc *natsgo.Conn, c fullConfig, number uint64) (fullCopy, error) {
	found, err := fullGet(ctx, nc, c, map[string]any{"seq": number})
	if c.AnswerLate != 0 {
		fullSleep(ctx, c.AnswerLate)
		if ctx.Err() != nil {
			return fullCopy{}, ctx.Err()
		}
	}
	return found, err
}

const (
	// fullAsks is how often a copy that has to be there is asked for before it counts as damaged.
	fullAsks = 20
	// fullAnswerWithin is how long one question to a server waits for its answer.
	fullAnswerWithin = 2 * time.Second
)

// fullAnswered asks again where no answer came within fullAnswerWithin, until the time of ctx is over: a server that
// goes away never sends the answers that it still owes.
func fullAnswered[T any](ctx context.Context, ask func(ctx context.Context) (T, error)) (answer T, err error) {
	for {
		one, stop := context.WithTimeout(ctx, fullAnswerWithin)
		answer, err = ask(one)
		stop()
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return answer, err
		}
	}
}

// fullKept answers the copy with number, and errPlainNoCopy where the session has lost it. That the leader
// has no such message is no loss alone: a number can come from a server that is ahead of a leader which stood
// still, and the server gives the same answer for a copy that it cannot load at the moment. The copy is gone
// where the mailbox begins behind it, and damaged where it does not come while it lies between the first and
// the last one. Where the time is over and the mailbox last ended before number, the error is errFullBeyond too.
func fullKept(ctx context.Context, number uint64, wait time.Duration, get func(ctx context.Context) (fullCopy, error), bounds func(ctx context.Context) (first, last uint64, err error)) (found fullCopy, damaged bool, err error) {
	beyond := false
	defer func() {
		if beyond && errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("%w: %w", errFullBeyond, err)
		}
	}()
	for inside := 0; ; {
		found, err = fullAnswered(ctx, get)
		if !errors.Is(err, errPlainNoCopy) {
			return found, false, err
		}
		edges, boundsErr := fullAnswered(ctx, func(ctx context.Context) (edges fullEdges, err error) {
			edges.first, edges.last, err = bounds(ctx)
			return edges, err
		})
		if boundsErr != nil {
			return fullCopy{}, false, boundsErr
		}
		if number < edges.first {
			return fullCopy{}, false, err
		}
		if beyond = number > edges.last; !beyond {
			if inside++; inside == fullAsks {
				return fullCopy{}, true, err
			}
		}
		fullSleep(ctx, wait)
		if ctx.Err() != nil {
			return fullCopy{}, false, ctx.Err()
		}
	}
}

// errFullAbsent says that the leader has nothing under a number although it lies inside the mailbox. The real
// service asks the other servers then, and after them the paced reader by number. This program has neither.
var errFullAbsent = errors.New("a hole inside the mailbox")

// errFullUnread says that a copy stands under a number which cannot be read as one of ours.
var errFullUnread = errors.New("no copy of ours")

// errFullBeyond says that the leader did not come to a number in all the time that there was: it lags, or the
// mailbox was restored to a state from before that number.
var errFullBeyond = errors.New("the mailbox ends before this number")

// fullCopyAt is fullKept at the leader of the mailbox. It notes each copy that had to be asked for again.
func fullCopyAt(ctx context.Context, nc *natsgo.Conn, c fullConfig, rows *fullRows, sid string, number uint64) (fullCopy, error) {
	began, asked := time.Now(), 0
	found, damaged, err := fullKept(ctx, number, 50*time.Millisecond, func(ctx context.Context) (fullCopy, error) {
		asked++
		return fullGetAt(ctx, nc, c, number)
	}, func(ctx context.Context) (uint64, uint64, error) { return fullFirst(ctx, nc) })
	if asked > 1 {
		rows.row("asked-again", began, time.Now(), sid, number, asked, err == nil)
	}
	if damaged {
		rows.row("alerts", time.Now(), sid, fmt.Sprintf("copy %d is not there, and the mailbox does not begin behind it", number))
		err = fmt.Errorf("%w: %w", errFullAbsent, err)
	}
	return found, err
}

func fullGet(ctx context.Context, nc *natsgo.Conn, c fullConfig, request map[string]any) (fullCopy, error) {
	var answer struct {
		Message struct {
			Subject string    `json:"subject"`
			Number  uint64    `json:"seq"`
			Header  []byte    `json:"hdrs"`
			Data    []byte    `json:"data"`
			Time    time.Time `json:"time"`
		} `json:"message"`
	}
	err := plainAPI(ctx, nc, "STREAM.MSG.GET."+plainMail, request, &answer)
	var refused *plainAPIError
	if errors.As(err, &refused) && refused.ErrCode == 10037 {
		return fullCopy{}, errPlainNoCopy
	}
	if err != nil {
		return fullCopy{}, err
	}
	stored, err := c.stored(fullRecord{number: answer.Message.Number, at: answer.Message.Time.UnixNano(), subject: []byte(answer.Message.Subject), header: answer.Message.Header})
	if err != nil {
		err = fmt.Errorf("%w: %w", errFullUnread, err)
	}
	return fullCopy{stored, answer.Message.Data}, err
}

// fullSearch has the leader of the mailbox look for a copy by its subject, and notes that it did. The form
// has no such request; a control and the part in which the mailbox stands still do.
func fullSearch(ctx context.Context, nc *natsgo.Conn, c fullConfig, rows *fullRows, why string, request map[string]any) (fullCopy, error) {
	asked := time.Now()
	found, err := fullGet(ctx, nc, c, request)
	subject := request["last_by_subj"]
	if subject == nil {
		subject = request["next_by_subj"]
	}
	rows.row("searches", asked, time.Now(), subject, why)
	return found, err
}

// fullRecordOf reads the record on subject of stream at its leader, with its revision, which is 0 where it
// has none. It is for the stores of one record for each subject alone, never for the mailbox.
func fullRecordOf(ctx context.Context, nc *natsgo.Conn, stream, subject string, into any) (revision uint64, err error) {
	revision, _, err = fullRecordAt(ctx, nc, stream, subject, into)
	return revision, err
}

// fullRecordAt is fullRecordOf, and answers when the record was stored too.
func fullRecordAt(ctx context.Context, nc *natsgo.Conn, stream, subject string, into any) (revision uint64, at time.Time, err error) {
	if stream == plainMail {
		return 0, at, errors.New("the mailbox is not searched by subject")
	}
	var answer struct {
		Message struct {
			Seq  uint64    `json:"seq"`
			Data []byte    `json:"data"`
			Time time.Time `json:"time"`
		} `json:"message"`
	}
	err = plainAPI(ctx, nc, "STREAM.MSG.GET."+stream, map[string]any{"last_by_subj": subject}, &answer)
	var refused *plainAPIError
	if errors.As(err, &refused) && refused.ErrCode == 10037 {
		return 0, at, nil
	}
	if err != nil {
		return 0, at, err
	}
	return answer.Message.Seq, answer.Message.Time, json.Unmarshal(answer.Message.Data, into)
}

// fullFirst is the number of the first copy that the mailbox still holds.
func fullFirst(ctx context.Context, nc *natsgo.Conn) (first, last uint64, err error) {
	var answer struct {
		State struct {
			First uint64 `json:"first_seq"`
			Last  uint64 `json:"last_seq"`
		} `json:"state"`
	}
	err = plainAPI(ctx, nc, "STREAM.INFO."+plainMail, map[string]any{}, &answer)
	return answer.State.First, answer.State.Last, err
}
