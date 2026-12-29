//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// TestFullLower has the store refuse a writer's copy, naming another number than the writer's own 50 as the session's
// last. What the writer then does hangs on what lies under its own number, and not on the word of the store.
func TestFullLower(t *testing.T) {
	const own, session = 50, 3
	c := fullConfigOf(0.004, 1, 1)
	c.Again = 100 * time.Millisecond
	// The stranger comes from a later message than the owed one, so a writer that takes it for its own never stores the copy.
	ours, stranger := [2]int{session, 7}, [2]int{session + 1, 12}
	for _, row := range []struct {
		name string
		// named is what each refusal names, one after another. Behind the last one the store takes the copy.
		named []uint64
		// first and last are the ends of the mailbox, which gets a copy more with each look when it grows.
		first, last uint64
		grows       bool
		// holds is the session and the message under the writer's own number, or nothing, and instead what stands there for
		// the first misplaced reads.
		holds, instead [2]int
		misplaced      int
		// strangers is how many reads of a higher number that the store named give a copy of another session.
		strangers int
		// fresh has the session own no copy yet.
		fresh bool
		// deaf has the leader answer no search by the name.
		deaf bool
		// ends has the term end with the second try, or with the third read of the own copy.
		ends bool
		// conditions is the number that each try had as its condition, and before the one that the copy names.
		conditions []uint64
		before     uint64
		findings   []string
		alerts     int
	}{
		{name: "the copy is there", named: []uint64{20, 20}, first: 1, last: 90, holds: ours,
			conditions: []uint64{own, own, own}, before: own, findings: []string{fullLag}},
		{name: "nothing stands there until another server leads", named: []uint64{20}, first: 1, last: 90, holds: ours, misplaced: fullAsks + 1,
			conditions: []uint64{own, own}, before: own, findings: []string{fullShifted}, alerts: 2},
		{name: "a copy of another session stands there until another server leads", named: []uint64{20}, first: 1, last: 90, holds: ours, instead: [2]int{session + 1, 7}, misplaced: 2,
			conditions: []uint64{own, own}, before: own, findings: []string{fullShifted}, alerts: 1},
		{name: "a copy of another message stands there until another server leads", named: []uint64{20}, first: 1, last: 90, holds: ours, instead: [2]int{session, 8}, misplaced: 2,
			conditions: []uint64{own, own}, before: own, findings: []string{fullShifted}, alerts: 1},
		{name: "a copy of another message stands there", named: []uint64{20}, first: 1, last: 90, holds: [2]int{session, 8}, ends: true,
			conditions: []uint64{own}, before: own, findings: []string{fullShifted}, alerts: 1},
		{name: "the mailbox begins behind the copy", named: []uint64{0}, first: 60, last: 90,
			conditions: []uint64{own, 0}, before: own, findings: []string{fullEnded}},
		{name: "the mailbox begins behind both copies", named: []uint64{20}, first: 60, last: 90,
			conditions: []uint64{own, 0}, before: own, findings: []string{fullEnded}},
		{name: "the mailbox begins behind both copies, and the store names the older one still", named: []uint64{20, 20, 20}, first: 60, last: 90,
			conditions: []uint64{own, 0, 0, 0}, before: own, findings: []string{fullSearchWrong}, alerts: 1},
		{name: "the leader has not come so far", named: []uint64{20}, first: 1, last: 20, grows: true, holds: ours,
			conditions: []uint64{own, own}, before: own, findings: []string{fullLag}},
		{name: "another writer was there meanwhile", named: []uint64{20, 70}, first: 1, last: 90, holds: ours,
			conditions: []uint64{own, own, 70}, before: 70, findings: []string{fullLag}},
		{name: "another writer was there, and a copy of another session stands there until another server leads", named: []uint64{70, 70}, first: 1, last: 90, holds: ours, strangers: 2,
			conditions: []uint64{own, own, 70}, before: 70, alerts: 1},
		{name: "the store named a number at which a copy of another session stands for good", named: []uint64{70}, first: 1, last: 90, holds: ours, strangers: 1000,
			conditions: []uint64{own, own}, before: own, alerts: 1},
		{name: "the same for a session without a copy", named: []uint64{70}, first: 1, last: 90, strangers: 1000, fresh: true,
			conditions: []uint64{0, 0}, alerts: 1},
		{name: "the term ends before the store has it again", named: []uint64{20, 20}, first: 1, last: 90, holds: ours, ends: true,
			conditions: []uint64{own, own}, before: own, findings: []string{fullLag}},
		{name: "five times in a row", named: []uint64{20, 20, 20, 20, 20}, first: 1, last: 90, holds: ours,
			conditions: []uint64{own, own, own, own, own, own}, before: own, findings: []string{fullSearchWrong}, alerts: 1},
		{name: "three times, but not in a row", named: []uint64{20, own, 20, 20}, first: 1, last: 90, holds: ours,
			conditions: []uint64{own, own, own, own, own}, before: own, findings: []string{fullLag}},
		{name: "three times in a row, and the leader answers no search", named: []uint64{20, 20, 20}, first: 1, last: 90, holds: ours, deaf: true,
			conditions: []uint64{own, own, own, own}, before: own, findings: []string{fullSearchWrong}, alerts: 1},
		{name: "another writer was there after a wrong search", named: []uint64{20, 20, 20, 70}, first: 1, last: 90, holds: ours,
			conditions: []uint64{own, own, own, own, 70}, before: 70, findings: []string{fullSearchWrong}, alerts: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			nc := fullRulesConn(t, fullRulesServer(t, false))
			dir := t.TempDir()
			w := fullRulesWriter(t, c, nc, dir, "writer01")
			ctx, stop := context.WithTimeout(t.Context(), 40*time.Second)
			defer stop()

			var mu sync.Mutex
			var conditions []uint64
			var before string
			last, reads, higher := row.last, 0, 0
			answer := func(msg *natsgo.Msg, value any) { _ = msg.Respond(encodePlain(value)) }
			must(nc.Subscribe(fullMailPrefix+">", func(msg *natsgo.Msg) {
				mu.Lock()
				defer mu.Unlock()
				before = msg.Header.Get(fullBeforeHeader)
				conditions = append(conditions, must(strconv.ParseUint(msg.Header.Get(natsgo.ExpectedLastSubjSeqHdr), 10, 64)))
				if row.ends && len(conditions) == 2 {
					stop()
				}
				if len(conditions) > len(row.named) {
					answer(msg, map[string]any{"seq": 91})
					return
				}
				answer(msg, map[string]any{"error": plainAPIError{400, fullWrongLast, fmt.Sprintf("wrong last sequence: %d", row.named[len(conditions)-1])}})
			}))
			fails := map[string]any{"error": plainAPIError{500, 10008, "no search"}}
			must(nc.Subscribe("$JS.API.STREAM.INFO."+plainMail, func(msg *natsgo.Msg) {
				mu.Lock()
				defer mu.Unlock()
				if row.deaf {
					answer(msg, fails)
					return
				}
				if row.grows {
					last += 10
				}
				answer(msg, map[string]any{"cluster": map[string]any{"leader": "n1"}, "state": map[string]any{
					"first_seq": row.first, "last_seq": last, "subjects": map[string]int{"one right": 1, "another": 1}}})
			}))
			must(nc.Subscribe("$JS.API.STREAM.MSG.GET."+plainMail, func(msg *natsgo.Msg) {
				var asked struct {
					Seq  uint64 `json:"seq"`
					Last string `json:"last_by_subj"`
					Next string `json:"next_by_subj"`
				}
				must(0, json.Unmarshal(msg.Data, &asked))
				mu.Lock()
				defer mu.Unlock()
				holds := row.holds
				switch {
				case row.deaf && asked.Last+asked.Next != "":
					answer(msg, fails)
					return
				case asked.Next != "":
					holds = [2]int{}
				case asked.Last != "":
					asked.Seq, holds = 20, [2]int{session, 4}
				case asked.Seq == 0:
					answer(msg, map[string]any{"error": plainAPIError{400, 10003, "bad request"}})
					return
				case asked.Seq != own:
					holds = [2]int{session, 9}
					higher++
					if higher <= row.strangers {
						holds = stranger
					}
				default:
					reads++
					if reads <= row.misplaced {
						holds = row.instead
					}
					if row.ends && reads == 3 {
						stop()
					}
				}
				if holds == [2]int{} || asked.Seq > last {
					answer(msg, map[string]any{"error": plainAPIError{404, 10037, "no message found"}})
					return
				}
				header := fmt.Sprintf("NATS/1.0\r\n%s: %s\r\n%s: 20\r\n\r\n", fullFromHeader, fullFrom("log", uint64(holds[1])), fullBeforeHeader)
				answer(msg, map[string]any{"message": map[string]any{"subject": fullSubject(c.name(holds[0]), "rights"), "seq": asked.Seq, "hdrs": []byte(header), "time": time.Now()}})
			}))
			must(0, nc.Flush())

			term := &fullTerm{w: w, ctx: ctx, stop: stop}
			target := &fullTarget{index: session, name: c.name(session), newest: fullNumber{own, "log", 7}}
			if row.fresh {
				target.newest = fullNumber{}
			}
			stored, _, ok := term.store(target, fullOwed{message: 10, stored: time.Now(), read: time.Now(), rights: "rights"}, target.newest)
			term.work.Wait()
			w.rows.flush()

			mu.Lock()
			defer mu.Unlock()
			if want := (fullNumber{91, "log", 10}); !slices.Equal(conditions, row.conditions) || ok == row.ends || ok && stored != want {
				t.Errorf("it stored %+v, %t, on the conditions %v, want %v", stored, ok, conditions, row.conditions)
			}
			if before != strconv.FormatUint(row.before, 10) {
				t.Errorf("the copy names %s as the one before it, want %d", before, row.before)
			}
			var found, want []string
			must(0, fullEachRow(dir, "lower", func(_ string, cells fullCells) {
				found = append(found, fmt.Sprintf("%s %d %t", cells.text("finding"), cells.number("number"), !cells.time("ended").IsZero()))
			}))
			for _, finding := range row.findings {
				want = append(want, fmt.Sprintf("%s %d %t", finding, own, !row.ends && finding != fullSearchWrong && finding != fullShifted))
			}
			if !slices.Equal(found, want) {
				t.Errorf("the rows say %q, want %q", found, want)
			}
			alerts := 0
			must(0, fullEachRow(dir, "alerts", func(string, fullCells) { alerts++ }))
			if alerts != row.alerts {
				t.Errorf("%d alerts, want %d", alerts, row.alerts)
			}
			var said []string
			must(0, fullEachRow(dir, "searched", func(_ string, cells fullCells) {
				if cells.text("how") == "leader" {
					said = append(said, cells.text("finding")+", "+cells.text("question")+": "+cells.text("answer"))
				}
			}))
			want = nil
			says := func(asked string, number uint64, stands [2]int) {
				byNumber := "none"
				if stands != [2]int{} {
					byNumber = fullSays(number, c.name(stands[0]), fullFrom("log", uint64(stands[1])))
				}
				want = append(want, asked+", "+fullCountByName+": 2", asked+", "+fullLastByName+": "+fullSays(20, c.name(session), "log/4"),
					asked+", "+fullNextByName+": none", asked+", "+fullByNumber+": "+byNumber)
			}
			searched := map[string][]string{fullLag: {fullLag}, fullSearchWrong: {fullLag, fullSearchWrong}, fullShifted: {fullShifted}}
			if row.first > own {
				searched[fullSearchWrong] = []string{fullSearchWrong}
			}
			for _, finding := range row.findings {
				stands := row.holds
				if row.misplaced != 0 {
					stands = row.instead
				}
				for _, asked := range searched[finding] {
					says(asked, own, stands)
				}
			}
			if row.strangers != 0 {
				says(fullShifted, 70, stranger)
			}
			slices.Sort(said)
			slices.Sort(want)
			if row.deaf {
				if len(said) != len(want) || slices.Equal(said, want) {
					t.Errorf("the leader answers no search, and the rows say %q", said)
				}
			} else if !row.ends && !slices.Equal(said, want) {
				t.Errorf("the leader's searches say %q, want %q", said, want)
			}
		})
	}
}

// TestFullShifted has a session find a copy of another one under its own number. No session may get a copy from then on.
func TestFullShifted(t *testing.T) {
	c := fullRulesConfig()
	nc := fullRulesConn(t, fullRulesServer(t, true))
	fullRulesStreams(t, nc, c)
	w := fullRulesWriter(t, c, nc, t.TempDir(), "writer01")
	ctx, stop := context.WithTimeout(t.Context(), 40*time.Second)
	defer stop()
	term := &fullTerm{w: w, ctx: ctx, stop: stop}
	fullEndsWith(t, term)
	owed := func(message uint64) fullOwed {
		return fullOwed{message: message, stored: time.Now(), read: time.Now(), rights: "rights"}
	}
	one, another := &fullTarget{index: 3, name: c.name(3)}, &fullTarget{index: 4, name: c.name(4)}
	if _, _, ok := term.store(one, owed(10), fullNumber{}); !ok {
		t.Fatal("the first copy is not stored")
	}
	newest, _, ok := term.store(another, owed(10), fullNumber{})
	if !ok {
		t.Fatal("the second copy is not stored")
	}
	term.work.Go(func() { term.store(one, owed(11), fullNumber{newest.Number, "log", 10}) })
	for term.shifts.Load() == 0 {
		if ctx.Err() != nil {
			t.Fatal("nobody finds that the numbers have shifted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	term.work.Go(func() { term.store(another, owed(11), newest) })
	time.Sleep(time.Second)
	if _, last, err := fullFirst(ctx, nc); err != nil || last != newest.Number {
		t.Errorf("the mailbox ends with copy %d, %v, want %d", last, err, newest.Number)
	}
}

// TestFullOrder looks at the writes of an owner in the order in which they reach a slow store: each copy on the number of
// the one before it, which the store has confirmed, each row on its own last revision, and the slice's place on the
// owner's, once every message up to it has its rows. Another write under way on the owner's key ends no term. A higher
// number there does, and a lower one stops the slice alone.
func TestFullOrder(t *testing.T) {
	for _, named := range []uint64{99, 76} {
		for _, grouped := range []bool{false, true} {
			t.Run(fmt.Sprintf("the owner's key has %d, in groups %t", named, grouped), func(t *testing.T) {
				t.Parallel()
				c := fullRulesConfig()
				if grouped {
					c.GateLeast, c.GateMost = 10*time.Millisecond, 50*time.Millisecond
				}
				fullOrderEnds(t, c, 77, named)
			})
		}
	}
}

// fullOrderEnds runs an owner whose key has the number revision until the store names another one.
func fullOrderEnds(t *testing.T, c fullConfig, revision, named uint64) {
	nc := fullRulesConn(t, fullRulesServer(t, false))
	dir := t.TempDir()
	w := fullRulesWriter(t, c, nc, dir, "writer01")
	ctx, stop := context.WithTimeout(t.Context(), 40*time.Second)
	defer stop()
	slice := &fullSlice{revision: revision, floors: map[*fullTarget]uint64{}, marked: fullMark{Mailbox: "mailbox", Log: "log", Message: 9}}
	term := &fullTerm{w: w, ctx: ctx, stop: stop, targets: make([]*fullTarget, c.sessions()), read: 9}
	fullEndsWith(t, term)
	names := map[string]int{}
	for _, session := range []int{3, 4} {
		term.targets[session] = &fullTarget{index: session, name: c.name(session), slice: slice}
		slice.members = append(slice.members, term.targets[session])
		names[c.name(session)] = session
	}
	messages := map[int][]uint64{3: {10, 11, 12, 14}, 4: {10, 13}}

	var mu sync.Mutex
	lastOf, open := map[string]uint64{}, map[string]bool{}
	copied, rows := map[int][]uint64{}, map[int]uint64{}
	number, busy, lost := uint64(100), 2, false
	placed := make(chan uint64, 100)
	take := func(msg *natsgo.Msg) {
		mu.Lock()
		defer mu.Unlock()
		on, key := msg.Header.Get(jetstream.ExpectedLastSubjSeqSubjHeader), msg.Subject
		refuse := func(code int, words string) {
			_ = msg.Respond(encodePlain(map[string]any{"error": plainAPIError{400, code, words}}))
		}
		condition, stored := msg.Header.Get(natsgo.ExpectedLastSubjSeqHdr), func() {}
		kind, name, _ := strings.Cut(strings.TrimPrefix(msg.Subject, "fan."), ".")
		switch kind {
		case "mail":
			name, _, _ = strings.Cut(name, ".")
			key = fullMailPrefix + name + ".*"
			_, message, err := fullParseFrom(msg.Header.Get(fullFromHeader))
			if err != nil || on != key || msg.Header.Get(fullBeforeHeader) != condition {
				t.Errorf("the copy from message %d stands on %s of %q and names %s, %v", message, condition, on, msg.Header.Get(fullBeforeHeader), err)
			}
			stored = func() { copied[names[name]] = append(copied[names[name]], message) }
		case "s":
			var row fullNumber
			must(0, json.Unmarshal(msg.Data, &row))
			if on != "" {
				t.Errorf("the row of %s stands on %q", name, on)
			}
			stored = func() { rows[names[name]] = row.Message }
		case "m":
			var place fullMark
			must(0, json.Unmarshal(msg.Data, &place))
			for session, all := range messages {
				for _, message := range all {
					if message <= place.Message && rows[session] < message {
						t.Errorf("the place is at message %d, and %s has a row from message %d alone", place.Message, c.name(session), rows[session])
					}
				}
			}
			if key = on; on != fullOwnerSubject(0) || condition != strconv.FormatUint(revision, 10) {
				t.Errorf("the place stands on %s of %q", condition, on)
			}
			switch {
			case busy != 0:
				busy--
				refuse(fullUnderWay, "wrong last sequence")
				return
			case lost:
				placed <- 0
				refuse(fullWrongLast, fmt.Sprintf("wrong last sequence: %d", named))
				return
			}
			stored = func() { placed <- place.Message }
		}
		if open[key] {
			t.Errorf("a write on %s comes while another one has no answer", key)
			refuse(fullUnderWay, "wrong last sequence")
			return
		}
		if kind != "m" && condition != strconv.FormatUint(lastOf[key], 10) {
			t.Errorf("a write on %s has the condition %q, and the last one is %d", key, condition, lastOf[key])
			refuse(fullWrongLast, fmt.Sprintf("wrong last sequence: %d", lastOf[key]))
			return
		}
		open[key] = true
		number++
		mine := number
		// Three copies of a session take longer than the first second, so that a pass over the slice finds one under way,
		// and a row takes longer than a copy, so that the next copy of its session is stored meanwhile.
		time.AfterFunc(map[bool]time.Duration{false: 400 * time.Millisecond, true: 600 * time.Millisecond}[kind == "s"], func() {
			mu.Lock()
			defer mu.Unlock()
			open[key], lastOf[key] = false, mine
			stored()
			_ = msg.Respond(encodePlain(map[string]any{"seq": mine}))
		})
	}
	must(nc.Subscribe(fullMailPrefix+">", take))
	must(nc.Subscribe("fan.>", take))
	must(0, nc.Flush())

	owe := func(message uint64, sessions ...int) {
		var recipients []fullRecipient
		for _, session := range sessions {
			recipients = append(recipients, fullRecipient{session: session, rights: "rights"})
		}
		term.owe(message, time.Now(), time.Now(), recipients)
	}
	await := func(message uint64) {
		t.Helper()
		for {
			select {
			case at := <-placed:
				if at == message {
					return
				}
			case <-ctx.Done():
				t.Fatalf("the place does not come to message %d", message)
			}
		}
	}
	owe(10, 3, 4)
	owe(11, 3)
	owe(12, 3)
	owe(13, 4)
	term.work.Go(func() { term.keepNumbers(slice) })
	await(13)
	mu.Lock()
	lost = true
	mu.Unlock()
	owe(14, 3)
	await(0)
	owe(15, 4)
	select {
	case <-term.ctx.Done():
		if named < revision {
			t.Error("a lower number on the owner's key ends the term")
		}
	case <-placed:
		t.Error("the slice goes on")
	case <-time.After(3 * time.Second):
		if named > revision {
			t.Error("another owns the slice, and the term goes on")
		}
	}
	stop()
	term.work.Wait()
	w.rows.flush()
	alerts := 0
	must(0, fullEachRow(dir, "alerts", func(_ string, cells fullCells) {
		if strings.Contains(cells.text("what"), "slice 0") {
			alerts++
		}
	}))
	if want := map[bool]int{true: 1}[named < revision]; alerts != want {
		t.Errorf("%d alerts about the slice, want %d", alerts, want)
	}
	mu.Lock()
	defer mu.Unlock()
	for session, want := range messages {
		if got := copied[session]; len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
			t.Errorf("%s has copies from the messages %v, want %v", c.name(session), copied[session], want)
		}
	}
}

// TestFullStops has an owner die at each point between two of its writes, the first and a later time that it comes there.
// The next owner then has to find what is missing: each message has one copy for each of its sessions, and each row is
// that of the session's newest copy.
func TestFullStops(t *testing.T) {
	for _, point := range fullPoints {
		for _, form := range []struct {
			nth  int
			most time.Duration
		}{{1, 0}, {4, 0}, {4, 50 * time.Millisecond}} {
			nth := form.nth
			t.Run(fmt.Sprintf("%s %d, a gate of %s", point, nth, form.most), func(t *testing.T) {
				t.Parallel()
				c := fullRulesConfig()
				c.GateLeast, c.GateMost, c.KeysTogether = form.most/5, form.most, form.most != 0
				server := fullRulesServer(t, true)
				nc := fullRulesConn(t, server)
				js := fullRulesStreams(t, nc, c)
				ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
				defer stop()
				own := func(name string, term uint64) (*fullWriter, *fullTerm) {
					w := fullRulesWriter(t, c, fullRulesConn(t, server), t.TempDir(), name)
					var alive fullOwner
					revision, err := fullRecordOf(ctx, nc, fullFanout, fullAlive, &alive)
					if err != nil {
						t.Fatal(err)
					}
					owner, err := w.takeOver(ctx, revision, term)
					if err != nil {
						t.Fatal(err)
					}
					fullEndsWith(t, owner)
					return w, owner
				}
				w, first := own("writer01", 1)
				died := make(chan struct{})
				w.halt = func() {
					first.stop()
					w.nc.Close()
					close(died)
				}
				w.order(encodePlain(fullOrder{Do: "hold", For: time.Second}))
				w.order(encodePlain(fullOrder{Do: "pause", Point: point, Nth: nth}))
				ledger := newFullLedger(c, "log", make([]uint64, c.sessions()))
				last := uint64(0)
				publish := func(sessions ...int) {
					var to []string
					for _, session := range sessions {
						to = append(to, c.name(session)+".rights")
					}
					msg := natsgo.NewMsg(fullLogPrefix + "1")
					msg.Header.Set(fullToHeader, strings.Join(to, ","))
					ack, err := js.PublishMsg(ctx, msg)
					if err != nil {
						t.Fatal(err)
					}
					last = ack.Sequence
					if err := ledger.message(last, msg.Header.Get(fullToHeader)); err != nil {
						t.Fatal(err)
					}
				}
				for alive := true; alive; {
					publish(3, 4)
					publish(3)
					select {
					case <-died:
						alive = false
					case <-ctx.Done():
						t.Fatal("the writer does not come to the point")
					case <-time.After(200 * time.Millisecond):
					}
				}
				first.work.Wait()
				_, second := own("writer02", 2)
				for said := second.standing(); said.Behind != 0 || said.Marked < last; said = second.standing() {
					if ctx.Err() != nil {
						t.Fatalf("the next owner stands at %+v, and the last message is %d", said, last)
					}
					time.Sleep(50 * time.Millisecond)
				}
				second.stop()
				second.work.Wait()

				newest := map[string]fullNumber{}
				must(0, fullEachLast(ctx, js, fullFanout, []string{"fan.s.>"}, false, func(msg jetstream.Msg, _ uint64) error {
					var row fullNumber
					err := json.Unmarshal(msg.Data(), &row)
					newest[strings.TrimPrefix(msg.Subject(), "fan.s.")] = row
					return err
				}))
				_, end, err := fullFirst(ctx, nc)
				if err != nil {
					t.Fatal(err)
				}
				for number := uint64(1); number <= end; number++ {
					copied, err := fullGetAt(ctx, nc, c, number)
					if err != nil {
						t.Fatal(err)
					}
					ledger.copied(copied.fullStored)
				}
				if faults := ledger.faults(); faults.any() != 0 {
					t.Errorf("behind the next owner the ledger finds %+v", faults)
				}
				for _, session := range []int{3, 4} {
					got := ledger.got[session]
					if len(got) == 0 {
						t.Fatalf("%s has no copy", c.name(session))
					}
					if want := (fullNumber{got[len(got)-1].number, "log", got[len(got)-1].message}); newest[c.name(session)] != want {
						t.Errorf("the row of %s is %+v, want %+v", c.name(session), newest[c.name(session)], want)
					}
				}
			})
		}
	}
}

// TestFullRow has two owners write a session's row, each with the revision that it read. Of two rows that are both true
// the later copy's stays, whoever comes last. A copy that comes while the row of an older one is written leaves the row due.
func TestFullRow(t *testing.T) {
	c := fullRulesConfig()
	nc := fullRulesConn(t, fullRulesServer(t, true))
	fullRulesStreams(t, nc, c)
	ctx, stop := context.WithTimeout(t.Context(), 40*time.Second)
	defer stop()
	w := fullRulesWriter(t, c, nc, t.TempDir(), "writer01")
	term := &fullTerm{w: w, ctx: ctx, stop: stop}
	owner := must(w.keep(ctx, fullOwnerSubject(0), 0, fullOwner{"writer02", 2}, 0))
	later := &fullTarget{index: 2, name: c.name(2), slice: &fullSlice{revision: owner}, newest: fullNumber{20, "log", 20}, dirty: true}
	term.keepRow(later, fullNumber{10, "log", 10})
	if !later.dirty {
		t.Error("copy 20 came while the row of copy 10 was written, and no row is due")
	}
	for session, row := range []struct {
		name                string
		before, after, want uint64
	}{
		{"the former owner's late row is the newer one", 12, 11, 12},
		{"the former owner's late row is the older one", 11, 12, 12},
	} {
		subject := fullNumberSubject(c.name(session))
		read := must(w.keep(ctx, subject, c.slice(session), fullNumber{10, "log", 10}, 0))
		for _, number := range []uint64{row.before, row.after} {
			newest := fullNumber{number, "log", number}
			target := &fullTarget{index: session, name: c.name(session), slice: &fullSlice{revision: owner}, revision: read, newest: newest, dirty: true}
			term.keepRow(target, newest)
			if target.dirty {
				t.Errorf("%s: the row of copy %d is stored and still due", row.name, number)
			}
		}
		var kept fullNumber
		if _, err := fullRecordOf(ctx, nc, fullFanout, subject, &kept); err != nil || kept.Number != row.want {
			t.Errorf("%s: the row says %+v, %v, want copy %d", row.name, kept, err, row.want)
		}
	}
}

// TestFullRound has a slice with one session that is owed nothing and one that the row describes. The place may pass
// neither a copy that can still come without a row nor a message that is still owed, and it never goes back.
func TestFullRound(t *testing.T) {
	const acked, read = 100, 1000
	w := &fullWriter{logID: "log", mailID: "mailbox"}
	for _, row := range []struct {
		name string
		// floor is the number above which a copy under way will lie, owed the message of one that waits, and followed the
		// number up to which the mailbox is read while the term follows it.
		floor, owed, followed uint64
		marked                [2]uint64
		dirty                 bool
		want                  [2]uint64
	}{
		{name: "nothing is under way", want: [2]uint64{acked, read}},
		{name: "a row is due", dirty: true, want: [2]uint64{acked, read}},
		{name: "a copy is under way", floor: 80, owed: 900, want: [2]uint64{80, 899}},
		{name: "a copy waits", owed: 900, want: [2]uint64{acked, 899}},
		{name: "the end of the mailbox is not read yet", followed: 70, want: [2]uint64{70, read}},
		{name: "the place is further already", floor: 80, owed: 900, followed: 70, marked: [2]uint64{90, 950}, want: [2]uint64{90, 950}},
	} {
		slice := &fullSlice{floors: map[*fullTarget]uint64{}, marked: fullMark{Mailbox: "mailbox", Number: row.marked[0], Log: "log", Message: row.marked[1]}}
		target := &fullTarget{slice: slice, newest: fullNumber{60, "log", 600}, dirty: row.dirty}
		slice.members = []*fullTarget{{slice: slice}, target}
		if row.floor != 0 {
			slice.floors[target] = row.floor
		}
		if row.owed != 0 {
			target.owed = []fullOwed{{message: row.owed}, {message: row.owed + 50}}
		}
		term := &fullTerm{w: w, acked: acked, read: read, follows: row.followed != 0, followed: row.followed}
		changed, place := term.round(slice)
		if want := (fullMark{Mailbox: "mailbox", Number: row.want[0], Log: "log", Message: row.want[1]}); place != want {
			t.Errorf("%s: the place is %+v, want %+v", row.name, place, want)
		}
		if newest, ok := changed[target]; ok != row.dirty || ok && newest != target.newest || len(changed) > 1 {
			t.Errorf("%s: the rows due are %v", row.name, changed)
		}
	}
}

// TestFullNoBatch has each store of fan-out refuse a batch.
func TestFullNoBatch(t *testing.T) {
	r := fullRulesRun(t)
	nc := fullRulesConn(t, fullRulesServer(t, true))
	fullRulesStreams(t, nc, r.c)
	r.ctx, r.conns = t.Context(), []*natsgo.Conn{nc}
	r.refuseBatches()
}

// TestFullWaiting gives the judge of a takeover sessions that waited for a copy. The first one of each has a limit, and
// the last one of many has none.
func TestFullWaiting(t *testing.T) {
	stood := time.Unix(1_000_000, 0)
	at := func(seconds float64) time.Time { return stood.Add(time.Duration(seconds * float64(time.Second))) }
	for _, row := range []struct {
		name string
		// first is when each of two sessions got its first copy, and last when the busy one had all.
		first  [2]float64
		last   float64
		many   int
		missed int
	}{
		{"all wait for less than the limit", [2]float64{9, 14}, 20, fullBacklog, 0},
		{"the last of many comes late", [2]float64{9, 14}, 90, fullBacklog, 0},
		{"one session waits for too long", [2]float64{9, 16}, 20, fullBacklog, 1},
		{"the busy one waits for too long", [2]float64{17, 9}, 20, fullBacklog, 1},
		{"one of the many is missing", [2]float64{9, 14}, 20, fullBacklog - 1, 1},
		{"nobody waited", [2]float64{0, 0}, 0, 0, 2},
	} {
		r := fullRulesRun(t)
		seen, ledger, waiting := &fullSeen{}, newFullLedger(r.c, "log", r.newest), fullBurst{}
		stored := func(session int, message uint64, came, at time.Time) {
			seen.publishes = append(seen.publishes, fullPublished{message: message, answered: came})
			ledger.got[session] = append(ledger.got[session], fullStored{message: message, session: int32(session), at: at.UnixNano()})
		}
		stored(2, 1, at(-3), at(-2))
		for i := range row.many {
			message := uint64(100 + i)
			waiting[message] = true
			stored(fullBusySession, message, at(1), at(row.first[0]+(row.last-row.first[0])*float64(i)/float64(fullBacklog-1)))
		}
		if row.many != 0 {
			stored(1, 50, at(-1), at(row.first[1]))
			stored(2, 51, at(30), at(60))
		}
		if r.judgeWaiting("rules", seen, ledger, stood, waiting); len(r.failed("5")) != row.missed {
			t.Errorf("%s: %d misses, want %d: %+v", row.name, len(r.failed("5")), row.missed, r.failed("5"))
		}
	}
}

func fullRulesConfig() fullConfig {
	c := fullConfigOf(0.004, 1, 1)
	c.Slices, c.Again, c.Bytes = 2, 100*time.Millisecond, 64<<20
	return c
}

func fullRulesWriter(t *testing.T, c fullConfig, nc *natsgo.Conn, dir, name string) *fullWriter {
	w := &fullWriter{c: c, name: name, logID: "log", mailID: "mailbox", nc: nc, js: must(jetstream.New(nc)), rows: newFullRows(dir, name)}
	t.Cleanup(w.rows.close)
	w.openGates()
	w.connected()
	return w
}

// fullRulesStreams makes the streams of a run on the one server of nc, with a place for each slice at the start of both.
// fullEndsWith ends term before the test, also where the test gives up. A writer that goes on would crash every test of the
// program: it writes its next row into a directory that went with its test.
func fullEndsWith(t *testing.T, term *fullTerm) {
	t.Cleanup(func() {
		term.stop()
		term.work.Wait()
	})
}

func fullRulesStreams(t *testing.T, nc *natsgo.Conn, c fullConfig) jetstream.JetStream {
	t.Helper()
	js := must(jetstream.New(nc))
	for _, config := range c.streams() {
		config.Replicas = 1
		if _, err := js.CreateStream(t.Context(), config); err != nil {
			t.Fatal(err)
		}
	}
	for slice := range c.Slices {
		if _, err := js.Publish(t.Context(), fullSliceSubject(slice), encodePlain(fullMark{Mailbox: "mailbox", Log: "log", Message: fullLogFirst - 1})); err != nil {
			t.Fatal(err)
		}
	}
	return js
}

// TestFullSearched asks three real servers for the middle one of a session's three copies, so that each question has an
// answer of its own, and each server has to give all of them. While the leader stands still, the two others have to.
func TestFullSearched(t *testing.T) {
	c := fullConfigOf(0.004, 1, 1)
	r := startFullRun(t, c, t.TempDir())
	r.openRows("searched")
	const session = 3
	info, err := r.info(plainMail)
	if err != nil {
		t.Fatal(err)
	}
	members := []string{plainMember(0), plainMember(1), plainMember(2)}
	lead := slices.Index(members, info.Cluster.Leader)
	conn := (lead + 1) % len(members)
	w := &fullWriter{c: c, name: "writer01", logID: r.logID, nc: r.conns[conn], js: r.streams[conn], rows: r.currentRows()}
	w.connected()
	ctx, stop := context.WithTimeout(r.ctx, time.Minute)
	defer stop()
	term := &fullTerm{w: w, ctx: ctx, stop: stop}
	target := &fullTarget{index: session, name: c.name(session)}
	var copies []fullNumber
	for i := range 3 {
		stored, _, ok := term.store(target, fullOwed{message: uint64(10 + i), stored: time.Now(), read: time.Now(), rights: fmt.Sprintf("right%d", i%2)}, target.newest)
		if !ok {
			t.Fatal("a copy is not stored")
		}
		target.newest = stored
		copies = append(copies, stored)
	}
	for server := range members {
		if !r.comesTo(ctx, server, copies[2].Number) {
			t.Fatalf("%s does not come to copy %d", plainMember(server), copies[2].Number)
		}
	}
	// A follower takes up direct gets on a clock of its own, which can be seconds after it holds the copies.
	for answering := 0; answering != len(members); {
		answering = 0
		fullDirectFromEach(ctx, w.nc, fullQuestion{fullByNumber, map[string]any{"seq": copies[0].Number}}, func(server, _, _, answer string, _ time.Time) {
			switch {
			case slices.Contains(members, server):
				answering++
			case ctx.Err() != nil:
				t.Fatalf("no direct get is answered by %s: %s", server, answer)
			}
		})
	}
	said := func(copied fullNumber) string {
		return fullSays(copied.Number, target.name, fullFrom(copied.Log, copied.Message))
	}
	look := func(finding string, answering ...string) {
		term.searched(target, finding, copies[1].Number, copies[0].Number)
		w.rows.flush()
		got, want := map[string]string{}, map[string]string{}
		must(0, fullEachRow(r.rowsDir, "searched", func(_ string, cells fullCells) {
			how := cells.text("how")
			if how == "direct" {
				how = cells.text("server")
			}
			if cells.text("finding") == finding && slices.Contains(answering, how) {
				got[how+", "+cells.text("question")] = cells.text("answer")
			}
		}))
		for _, how := range answering {
			want[how+", "+fullLastByName], want[how+", "+fullNextByName] = said(copies[2]), said(copies[1])
			want[how+", "+fullByNumber] = said(copies[1])
		}
		if slices.Contains(answering, "leader") {
			want["leader, "+fullCountByName] = "3"
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: the servers say %q, want %q", finding, got, want)
		}
	}
	look("all run", append([]string{"leader"}, members...)...)

	halted := r.cluster.members[lead]
	must(0, halted.send(syscall.SIGSTOP))
	defer func() { _ = halted.send(syscall.SIGCONT) }()
	short, stopShort := context.WithTimeout(ctx, 8*time.Second)
	defer stopShort()
	term.ctx = short
	look("the leader stands still", slices.Delete(slices.Clone(members), lead, lead+1)...)
}

// TestFullJudgeLower gives each finding of a writer to the judge: a lag is told with its time, and a wrong search and
// shifted numbers are a miss each.
func TestFullJudgeLower(t *testing.T) {
	r := fullRulesRun(t)
	r.openRows("always")
	from := time.Now()
	add := func(at, ended time.Duration, finding string) {
		until := time.Time{}
		if ended != 0 {
			until = from.Add(ended)
		}
		r.currentRows().row("lower", from.Add(at), until, "present000001", 50, 20, 1, finding)
		r.currentRows().flush()
	}
	type counts struct{ lags, longest, wrong, shifted float64 }
	judge := func(want counts, missed int) {
		t.Helper()
		r.checks = nil
		r.judgeLower("7", "rules", from)
		var got counts
		for _, check := range r.checks {
			for words, count := range map[string]*float64{
				"read by the number found": &got.lags, "longest": &got.longest, "search is wrong": &got.wrong, "have shifted": &got.shifted,
			} {
				if strings.Contains(check.What, words) {
					*count = check.Got
				}
			}
		}
		if failed := r.failed("7"); got != want || len(failed) != missed {
			t.Errorf("the judge says %+v, want %+v, with %d misses, want %d: %+v", got, want, len(failed), missed, failed)
		}
	}
	add(-time.Second, time.Millisecond, fullShifted)
	add(-time.Second, time.Millisecond, fullSearchWrong)
	add(time.Second, 3*time.Second, fullLag)
	add(time.Second, 2*time.Second, fullLag)
	add(time.Second, 9*time.Second, fullEnded)
	judge(counts{lags: 2, longest: 2}, 0)
	add(time.Second, 0, fullLag)
	add(time.Second, 0, fullShifted)
	judge(counts{lags: 3, longest: 1e9, shifted: 1}, 1)
	add(time.Second, 0, fullSearchWrong)
	add(time.Second, 0, fullSearchWrong)
	judge(counts{lags: 3, longest: 1e9, shifted: 1, wrong: 2}, 2)
}

// TestFullRowNames has a row name what fan-out has listed, down to the number that the oldest copy names before it.
func TestFullRowNames(t *testing.T) {
	long := []uint64{0}
	for number := uint64(3); len(long) < fullRowNames+50; number += 1000 {
		long = append(long, number)
	}
	last := long[len(long)-1]
	newest := slices.Clone(long[50:])
	slices.Reverse(newest)
	for _, row := range []struct {
		name string
		// copies are the numbers that come, each with the one that it names.
		copies [][2]uint64
		want   []uint64
	}{
		{"no copy", nil, nil},
		{"the first copy", [][2]uint64{{0, 5}}, []uint64{5, 0}},
		{"a row made anew", [][2]uint64{{4, 9}}, []uint64{9, 4}},
		{"a copy that names the last one", [][2]uint64{{0, 5}, {5, 9}}, []uint64{9, 5, 0}},
		{"a copy that names another one", [][2]uint64{{0, 5}, {7, 9}, {9, 12}}, []uint64{12, 9, 7}},
		{"a copy that comes again", [][2]uint64{{0, 5}, {5, 9}, {0, 5}}, []uint64{9, 5, 0}},
	} {
		target := &fullTarget{}
		for _, copied := range row.copies {
			target.lists(copied[0], copied[1])
		}
		if got := fullRowOf(fullNumber{Number: target.last()}, target.listed).names(); !slices.Equal(got, row.want) {
			t.Errorf("%s: the row names %v, want %v", row.name, got, row.want)
		}
	}
	target := &fullTarget{}
	for i, number := range long[1:] {
		target.lists(long[i], number)
	}
	if got := fullRowOf(fullNumber{Number: last}, target.listed).names(); !slices.Equal(got, newest) {
		t.Errorf("a long list is named as %d numbers from %d to %d, want %d from %d to %d", len(got), got[0], got[len(got)-1], len(newest), newest[0], newest[len(newest)-1])
	}
	if got := fullRowOf(fullNumber{Number: 9}, []uint64{0, 5, 9, 12}).names(); !slices.Equal(got, []uint64{9, 5, 0}) {
		t.Errorf("a row for copy 9 of a list that goes on behind it names %v", got)
	}
	if size := len(encodePlain(fullRowOf(fullNumber{Number: last}, target.listed))); size > 2048 {
		t.Errorf("a long row has %d bytes", size)
	}
	filled := fullNamesOf([]int32{-1, 0, 1, 0}, 3)
	if want := [][]uint64{{0, 1, 3}, {0, 2}, nil}; !slices.EqualFunc(filled, want, slices.Equal[[]uint64]) {
		t.Errorf("the filled mailbox is listed as %v, want %v", filled, want)
	}
}
