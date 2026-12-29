//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"
)

// openRows starts new rows of every process in a directory of their own, and gives each session its rights
// where it has none.
func (r *fullRun) openRows(name string) {
	r.t.Helper()
	r.rowsDir = filepath.Join(r.artifacts, "rows", strings.ReplaceAll(name, " ", "-"))
	if err := os.MkdirAll(r.rowsDir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	rows := newFullRows(r.rowsDir, "driver")
	if before := r.table.Swap(rows); before != nil {
		before.close()
	} else {
		r.t.Cleanup(func() { r.table.Load().close() })
	}
	if r.rights == nil {
		r.rights = make([]int, r.c.sessions())
	}
}

func (r *fullRun) currentRows() *fullRows { return r.table.Load() }

// recipient names session with the rights that it has now, which change for one copy in a thousand.
func (r *fullRun) recipient(session int) string {
	if rand.IntN(1000) == 0 {
		r.rights[session]++
	}
	name := r.c.name(session)
	return name + "." + fullRights(name, r.rights[session])
}

// publish stores a message for recipients in the log, and tries again under the same id until the store
// answers.
func (r *fullRun) publish(kind string, due time.Time, recipients []int) (message uint64) {
	msg := natsgo.NewMsg(fmt.Sprintf("%s%d", fullLogPrefix, rand.IntN(1000)))
	msg.Header.Set(natsgo.MsgIdHdr, nuid.Next())
	msg.Data = plainLetters[:r.c.MessageBytes]
	if len(recipients) != 0 {
		names := make([]string, len(recipients))
		r.whoMu.Lock()
		for i, session := range recipients {
			names[i] = r.recipient(session)
		}
		r.whoMu.Unlock()
		msg.Header.Set(fullToHeader, strings.Join(names, ","))
	}
	return r.write(kind, due, msg, len(recipients))
}

func (r *fullRun) write(kind string, due time.Time, msg *natsgo.Msg, recipients int) (sequence uint64) {
	var answered time.Time
	id := msg.Header.Get(natsgo.MsgIdHdr)
	if id != "" {
		r.outstanding.begin(id)
		defer r.outstanding.end(id)
	}
	sent, tries := time.Now(), 0
	for answered.IsZero() && r.ctx.Err() == nil && time.Since(sent) < 5*time.Minute {
		tries++
		n := rand.IntN(len(r.conns))
		for range r.conns {
			if r.conns[n].IsConnected() {
				break
			}
			n = (n + 1) % len(r.conns)
		}
		wait, cancel := context.WithTimeout(r.ctx, 5*time.Second)
		// The answer of a server that has gone never comes.
		gone := context.AfterFunc(r.links[n].get(), cancel)
		ack, err := r.streams[n].PublishMsg(wait, msg)
		gone()
		cancel()
		if err == nil {
			answered, sequence = time.Now(), ack.Sequence
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.currentRows().row("publishes", kind, due, sent, answered, sequence, recipients, tries)
	return sequence
}

// fullLink ends its context each time that a connection breaks.
type fullLink struct {
	mu   sync.Mutex
	ctx  context.Context
	stop context.CancelFunc
}

func (l *fullLink) get() context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ctx
}

func (l *fullLink) set(ctx context.Context) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stop != nil {
		l.stop()
	}
	l.ctx, l.stop = context.WithCancel(ctx)
}

func (r *fullRun) watchLinks() {
	for _, conn := range r.conns {
		link := &fullLink{}
		link.set(r.ctx)
		conn.SetDisconnectErrHandler(func(*natsgo.Conn, error) { link.set(r.ctx) })
		r.links = append(r.links, link)
	}
}

// offered stores messages messages a second, which bring copies copies a second to the sessions that the
// recipients name, and State key-value writes beside them, until the time is over or ctx ends. It answers
// once every write has its answer.
func (r *fullRun) offered(ctx context.Context, phase string, duration time.Duration, copies, messages float64) (from, until time.Time) {
	r.setPhase(phase)
	r.event("%s: %g copies, %g messages and %g key-value writes a second for %s", phase, copies, messages, r.c.State, duration)
	from = time.Now()
	until = from.Add(duration)
	var offers, answers sync.WaitGroup
	offers.Go(func() {
		copyDue := from
		next := func() { copyDue = copyDue.Add(time.Duration(rand.ExpFloat64() / copies * float64(time.Second))) }
		next()
		poisson(ctx, from, until, messages, func(due time.Time) {
			var recipients []int
			r.whoMu.Lock()
			for ; !copyDue.After(due); next() {
				session := r.who.next()
				taken := false
				for _, other := range recipients {
					taken = taken || other == session
				}
				if taken {
					r.held = append(r.held, session)
					continue
				}
				recipients = append(recipients, session)
			}
			// A message names a session once, so the second copy waits for the next message.
			if len(recipients) == 0 && len(r.held) != 0 {
				recipients, r.held = r.held[:1:1], r.held[1:]
			}
			r.whoMu.Unlock()
			answers.Go(func() { r.publish("message", due, recipients) })
		})
	})
	offers.Go(func() {
		poisson(ctx, from, until, r.c.State, func(due time.Time) {
			msg := natsgo.NewMsg(fmt.Sprintf("$KV.plain_state.k%d", rand.IntN(21_700)))
			msg.Data = plainLetters[:plainStateBytes]
			answers.Go(func() {
				r.states.wait(r.c.StateEvery)
				r.write("state", due, msg, 0)
			})
		})
	})
	offers.Wait()
	until = time.Now()
	answers.Wait()
	return from, until
}

// environment is what each process of the run has to know.
func (r *fullRun) environment(fault string) []string {
	mail, err := r.info(plainMail)
	if err != nil {
		r.t.Fatal(err)
	}
	return []string{
		"PLAIN_URLS=" + r.cluster.urls(), "FULL_CONFIG=" + r.c.encode(), "FULL_LOG=" + r.logID, "FULL_MAILBOX=" + fullIdentity(mail.Created),
		"FULL_ROWS=" + r.rowsDir, "FULL_FAULT=" + fault, "GOMAXPROCS=4",
	}
}

func (r *fullRun) startWriters(fault string) {
	r.t.Helper()
	for range 2 {
		r.started++
		name := fmt.Sprintf("writer%02d", r.started)
		writer := startPlainProcess(r.t, name, "TestFullWriterProcess", r.artifacts, append(r.environment(fault), "FULL_WRITER="+name, "GOMAXPROCS="+strconv.Itoa(r.c.WriterProcs))...)
		r.missingMu.Lock()
		r.writers = append(r.writers, writer)
		r.missingMu.Unlock()
	}
	owner := r.owner()
	r.event("%s owns the slices, and another writer waits", owner.name)
}

func (r *fullRun) stopWriters() {
	r.t.Helper()
	for _, writer := range r.writers {
		writer.stop(r.t)
	}
	r.writers = nil
}

func (r *fullRun) tell(writer *plainProcess, order fullOrder) (said fullStanding, err error) {
	reply, err := r.conns[2].Request(fullControl+writer.name, encodePlain(order), 2*time.Second)
	if err != nil {
		return said, err
	}
	if err := json.Unmarshal(reply.Data, &said); err != nil {
		return said, err
	}
	if said.Error != "" {
		return said, fmt.Errorf("%s: %s", writer.name, said.Error)
	}
	return said, nil
}

// owner is the writer that says that it owns the slices, once there is one.
func (r *fullRun) owner(but ...*plainProcess) *plainProcess {
	r.t.Helper()
	for deadline := time.Now().Add(2*time.Minute + 5*r.c.Lease); ; time.Sleep(50 * time.Millisecond) {
		for _, writer := range r.writers {
			if len(but) != 0 && writer == but[0] {
				continue
			}
			if said, err := r.tell(writer, fullOrder{Do: "say"}); err == nil && said.Owner {
				return writer
			}
		}
		if time.Now().After(deadline) {
			r.t.Fatal("no writer owns the slices")
		}
	}
}

// catchWriter has the catcher of stops see a write of the writer that waits as well as those of the driver.
func (r *fullRun) catchWriter() {
	if *plainCatchStops == 0 {
		return
	}
	go func() {
		waits := false
		for r.ctx.Err() == nil {
			time.Sleep(100 * time.Millisecond)
			r.missingMu.Lock()
			writers := slices.Clone(r.writers)
			r.missingMu.Unlock()
			longest := time.Duration(0)
			for _, writer := range writers {
				if !standing(writer) {
					said, _ := r.tell(writer, fullOrder{Do: "say"})
					longest = max(longest, said.Waits)
				}
			}
			now := longest >= *plainCatchStops
			switch {
			case now && !waits:
				r.outstanding.begin("the writer")
				r.event("a write of the writer has waited %s", longest.Round(time.Millisecond))
			case !now && waits:
				r.outstanding.end("the writer")
			}
			waits = now
		}
	}()
}

// written waits until the owner has stored a copy for every recipient in the log, and their numbers.
func (r *fullRun) written(within time.Duration) bool {
	r.t.Helper()
	info, err := r.info(plainMessages)
	for deadline := time.Now().Add(within); ; time.Sleep(100 * time.Millisecond) {
		if err != nil {
			info, err = r.info(plainMessages)
		}
		var said fullStanding
		if err == nil {
			for _, writer := range r.writers {
				if answer, err := r.tell(writer, fullOrder{Do: "say"}); err == nil && answer.Owner {
					said = answer
				}
			}
			if said.Owner && said.Behind == 0 && said.Read >= info.State.LastSeq && said.Marked >= info.State.LastSeq {
				return true
			}
		}
		if time.Now().After(deadline) {
			r.event("the writer is not through after %s: %+v, and the log ends at %+v, %v", within, said, info, err)
			return false
		}
	}
}

// standing says whether the machine has stopped the process, or the process itself has.
func standing(p *plainProcess) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", p.pid()))
	if err != nil {
		return false
	}
	_, after, _ := strings.Cut(string(stat), ") ")
	return strings.HasPrefix(after, "T") || strings.HasPrefix(after, "t")
}

func (r *fullRun) waitStanding(p *plainProcess, within time.Duration) bool {
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if standing(p) {
			return true
		}
	}
	return false
}

func (r *fullRun) wake(p *plainProcess) { p.signal(r.t, syscall.SIGCONT) }

// judgeNumbers compares the numbers that fan-out keeps for each session with its newest copies in the mailbox, once the
// writer is through. A row that was made anew has fewer of them.
func (r *fullRun) judgeNumbers(question, label string) {
	r.t.Helper()
	ledger, err := r.readLedger(r.lead)
	if err != nil {
		r.t.Fatal(err)
	}
	wrong, listed, seen := 0, 0, 0
	if err := r.eachLast(fullFanout, false, func(msg jetstream.Msg, _ uint64) error {
		name, ok := strings.CutPrefix(msg.Subject(), "fan.s.")
		if !ok {
			return nil
		}
		session, err := r.c.index(name)
		if err != nil {
			return err
		}
		var row fullRow
		if err := json.Unmarshal(msg.Data(), &row); err != nil {
			return err
		}
		kept, got := row.fullNumber, ledger.got[session]
		for i, number := range row.names() {
			if at := len(got) - 1 - i; at >= 0 && got[at].number != number {
				if listed++; listed <= 10 {
					r.event("%s: the row of %s names copy %d, and it has copy %d there", label, name, number, got[at].number)
				}
				break
			}
		}
		want := fullNumber{Number: r.newest[session], Log: r.logID, Message: r.newest[session]}
		if len(got) != 0 {
			want = fullNumber{got[len(got)-1].number, got[len(got)-1].log, got[len(got)-1].message}
		}
		seen++
		if kept != want {
			if wrong++; wrong <= 10 {
				r.event("%s: the number of %s is %+v, and its newest copy is %+v", label, name, kept, want)
			}
		}
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
	r.atMost(question, fmt.Sprintf("%s: of %d sessions those whose number is not that of their newest copy", label, seen), float64(wrong+r.c.sessions()-seen), 0, "sessions")
	r.atMost(question, label+": sessions whose row names another number than that of their copy", float64(listed), 0, "sessions")
}
