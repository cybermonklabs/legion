//go:build catchupload

package loadrun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"appends": "session\tmessage\tnumber\tbefore\tqueued\tsent\tanswered\tcopies_in_batch\ttries",
	// One row for each copy whose answer never came, and which the writer then found stored.
	"found":     "session\tmessage\tqueued\tfound",
	"refusals":  "at\tsession\treason\tcondition\tnamed\tcopies",
	"numbers":   "slice\tsent\tanswered\tkeys\tmailbox_up_to\tlog_up_to\ttries",
	"takeovers": "at\tstep\tseconds\tcopies\traised",
	"alerts":    "at\tsession\twhat",
	// One row for each request that has a server look for a subject in the mailbox.
	"searches": "at\tanswered\tsubject\twhy",
	// One row for each write of a place: when it was answered, and how long it took from its first try.
	"places": "session\tnumber\tanswered\ttook_ns\tbefore\tafter\trevision",
	"reads":  "session\twhy\tasked\tanswered\tnewest\tplace\tcopies\tsteps\told",
	// One row for each copy that the server said it does not have although the mailbox did not begin behind
	// it, with how often it was asked and whether the copy came.
	"asked-again": "at\tended\tsession\tnumber\ttries\tcame",
	// One row for each stretch that the reader of old copies went through.
	"stretches": "from\tuntil\tasked\tanswered\tcopies\tsessions_waiting\tcopies_held",
	// One row for each write of the driver: the moment at which it was due, and when it was sent and
	// answered. What lies between the first two is the driver's own delay, and in no time that is judged.
	"publishes": "kind\tdue\tsent\tanswered\tmessage\trecipients\ttries",
	// One row for each copy that a session got: when the log had stored its message and the mailbox the
	// copy, when the session had it, whether it came live or by a read, and when its receipt was answered.
	"received": "session\tnumber\tbefore\tmessage\tlogged\tstored\tgot\thow\tconfirmed",
	// What the ledger read from the files of the servers: one row for each copy in the mailbox, once from n1
	// and after a server stopped also from the others, and one for each session that a message names. The
	// newest copy and the place of each session as the preparation left them are where both begin.
	"mailbox": "server\tnumber\tsession\tbefore\tmessage\tstored",
	"owed":    "session\tmessage",
	"begin":   "session\tnewest\tplace",
	// One row for each live text that the program lost on purpose.
	"lost": "session\tnumber\tmessage\tat",
	"gaps": "session\tat\tplace\tgone",
	// One row for each live text whose number of the copy before it, by NATS, is not the one in the copy.
	"nats-last": "session\tnumber\tbefore\tnats_last\trights_changed",
	// One row for each session that came back: when it was let in and when it had all.
	"returns": "phase\tsession\tconnected\tcaught_up",
	// The moment at which a writer that was told to stand still did so, with how many copies stored whose
	// numbers were not, and how many decided and not sent.
	"stands":      "at\tstored\tdecided",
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
}

type fullRows struct {
	dir, process string
	mu           sync.Mutex
	files        map[string]*fullTable
	stop         chan struct{}
	stopped      sync.WaitGroup
}

type fullTable struct {
	file *os.File
	out  *bufio.Writer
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
				r.flush()
			}
		}
	})
	return r
}

func (r *fullRows) flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, table := range r.files {
		if err := table.out.Flush(); err != nil {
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
		header, ok := fullTables[table]
		if !ok {
			panic("no table of rows is called " + table)
		}
		file, err := os.OpenFile(filepath.Join(r.dir, table+"-"+r.process+".tsv"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			panic(err)
		}
		open = &fullTable{file: file, out: bufio.NewWriterSize(file, 1<<18)}
		if stat, err := file.Stat(); err == nil && stat.Size() == 0 {
			_, _ = open.out.WriteString(header + "\n")
		}
		r.files[table] = open
	}
	_, _ = open.out.Write(line)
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

// fullGetAt reads the copy with a number at the leader of the mailbox.
func fullGetAt(ctx context.Context, nc *natsgo.Conn, c fullConfig, number uint64) (fullCopy, error) {
	return fullGet(ctx, nc, c, map[string]any{"seq": number})
}

// fullAsks is how often a copy that has to be there is asked for before it counts as damaged.
const fullAsks = 20

// fullKept answers the copy with number, and errPlainNoCopy where the session has lost it. That the leader
// has no such message is no loss alone: a number can come from a server that is ahead of a leader which stood
// still, and the server gives the same answer for a copy that it cannot load at the moment. The copy is gone
// where the mailbox begins behind it, and damaged where it does not come while it lies between the first and
// the last one.
func fullKept(ctx context.Context, number uint64, wait time.Duration, get func() (fullCopy, error), bounds func() (first, last uint64, err error)) (found fullCopy, damaged bool, err error) {
	for inside := 0; ; {
		found, err = get()
		if !errors.Is(err, errPlainNoCopy) {
			return found, false, err
		}
		first, last, boundsErr := bounds()
		if boundsErr != nil {
			return fullCopy{}, false, boundsErr
		}
		if number < first {
			return fullCopy{}, false, err
		}
		if number <= last {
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

// fullCopyAt is fullKept at the leader of the mailbox. It notes each copy that had to be asked for again.
func fullCopyAt(ctx context.Context, nc *natsgo.Conn, c fullConfig, rows *fullRows, sid string, number uint64) (fullCopy, error) {
	began, asked := time.Now(), 0
	found, damaged, err := fullKept(ctx, number, 50*time.Millisecond, func() (fullCopy, error) {
		asked++
		return fullGetAt(ctx, nc, c, number)
	}, func() (uint64, uint64, error) { return fullFirst(ctx, nc) })
	if asked > 1 {
		rows.row("asked-again", began, time.Now(), sid, number, asked, err == nil)
	}
	if damaged {
		rows.row("alerts", time.Now(), sid, fmt.Sprintf("copy %d is not there, and the mailbox does not begin behind it", number))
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
	if stream == plainMail {
		return 0, errors.New("the mailbox is not searched by subject")
	}
	var answer struct {
		Message struct {
			Seq  uint64 `json:"seq"`
			Data []byte `json:"data"`
		} `json:"message"`
	}
	err = plainAPI(ctx, nc, "STREAM.MSG.GET."+stream, map[string]any{"last_by_subj": subject}, &answer)
	var refused *plainAPIError
	if errors.As(err, &refused) && refused.ErrCode == 10037 {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return answer.Message.Seq, json.Unmarshal(answer.Message.Data, into)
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
