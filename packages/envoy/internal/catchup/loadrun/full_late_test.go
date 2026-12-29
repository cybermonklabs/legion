//go:build catchupload

package loadrun

import (
	"context"
	"fmt"
	"sync"
	"time"
)

const (
	// n1 leads the mailbox and n3 fan-out's rows; their timings judge each return.
	fullLate = 1

	fullLateAgain = 400 * time.Millisecond
)

type fullLateLook struct {
	at, read        time.Time
	server, mailbox uint64
}

type fullLateConsumer struct {
	at, made time.Time
	from     uint64
}

func fullLanded(looks []fullLateLook, made []fullLateConsumer) (on []fullLateLook) {
	for _, consumer := range made {
		var found fullLateLook
		for _, look := range looks {
			if !look.read.After(consumer.made) {
				found.mailbox = look.mailbox
			}
			if !look.at.Before(consumer.at) {
				found.server = look.server
				break
			}
		}
		if found.server == 0 || found.mailbox == 0 {
			found = fullLateLook{}
		}
		on = append(on, found)
	}
	return on
}

func (r *fullRun) goesAway(phase string) {
	r.t.Helper()
	r.cluster.running()[fullLate].stop(r.t)
	r.event("%s: %s is away", phase, plainMember(fullLate))
	for began := time.Now(); ; fullSleep(r.ctx, time.Second) {
		info, err := r.info(plainMessages)
		if err == nil && info.Cluster != nil && info.Cluster.Leader != "" && info.Cluster.Leader != plainMember(fullLate) {
			return
		}
		if time.Since(began) > time.Minute {
			r.t.Fatalf("%s: nobody leads the log of messages without %s: %v", phase, plainMember(fullLate), err)
		}
	}
}

// NATS chooses a consumer's server at creation; a small return makes too few consumers to ensure one lands here.
func (r *fullRun) comesLate(phase string) (end func()) {
	r.t.Helper()
	member, _ := launchPlainProcess(r.t, plainMember(fullLate), "TestPlainServerProcess", r.cluster.logs, r.cluster.environment(fullLate)...)
	r.cluster.takeIn(fullLate, member)
	r.event("%s: %s starts again", phase, plainMember(fullLate))
	ctx, stop := context.WithCancel(r.ctx)
	var looking sync.WaitGroup
	looking.Go(func() {
		var deleted time.Time
		for ctx.Err() == nil {
			fullSleep(ctx, 50*time.Millisecond)
			at := time.Now()
			_, last, err := r.bounds()
			if err != nil {
				continue
			}
			state, err := r.serverState(fullLate, plainMail)
			if err != nil {
				continue
			}
			r.currentRows().row("late-looks", at, time.Now(), state.LastSeq, last)
			if state.LastSeq >= last {
				r.event("%s: %s has the whole mailbox again", phase, plainMember(fullLate))
				return
			}
			if time.Since(deleted) < fullLateAgain {
				continue
			}
			on, err := r.streams[0].Consumer(ctx, plainMail, fullOldConsumer)
			if err != nil || on.CachedInfo().Cluster == nil {
				continue
			}
			server := on.CachedInfo().Cluster.Leader
			if server != plainMember(fullLate) && r.streams[0].DeleteConsumer(ctx, plainMail, fullOldConsumer) == nil {
				deleted = time.Now()
				r.currentRows().row("late-deletions", deleted, server)
			}
		}
	})
	return func() {
		stop()
		looking.Wait()
	}
}

// This pass writes a mailbox without holes, so every number counted as read must have brought a copy.
func (r *fullRun) judgeLateServer(question, phase string, from time.Time) {
	r.t.Helper()
	r.currentRows().flush()
	each := func(table, at string, visit func(row fullCells)) {
		if err := fullEachRow(r.rowsDir, table, func(_ string, row fullCells) {
			if !row.time(at).Before(from) {
				visit(row)
			}
		}); err != nil {
			r.t.Fatal(err)
		}
	}
	var looks []fullLateLook
	each("late-looks", "at", func(row fullCells) {
		looks = append(looks, fullLateLook{row.time("at"), row.time("read"), row.number("server_last"), row.number("mailbox_last")})
	})
	var made []fullLateConsumer
	each("consumers", "at", func(row fullCells) {
		if row.text("server") == plainMember(fullLate) {
			made = append(made, fullLateConsumer{row.time("at"), row.time("made"), row.number("from")})
		}
	})
	behind := 0
	for i, on := range fullLanded(looks, made) {
		if on.server < on.mailbox {
			behind++
		}
		r.event("%s: a consumer from copy %d on was made on %s at %s: this had the mailbox up to %d at most, and the mailbox ended with %d at least", phase, made[i].from, plainMember(fullLate), made[i].made.UTC().Format(time.StampMilli), on.server, on.mailbox)
	}
	var deletions []time.Time
	each("late-deletions", "at", func(row fullCells) { deletions = append(deletions, row.time("at")) })
	r.report(question, fmt.Sprintf("%s: times that the program deleted the reader's consumer to have it made on %s", phase, plainMember(fullLate)), float64(len(deletions)), "times")
	if len(deletions) != 0 {
		r.event("%s: the first of these deletions was at %s, the last one at %s", phase, deletions[0].UTC().Format(time.StampMilli), deletions[len(deletions)-1].UTC().Format(time.StampMilli))
	}
	r.report(question, fmt.Sprintf("%s: consumers of the reader that were made on %s before it had what the mailbox had. Here a consumer has one copy and is made anew, and in the product it has three and moves", phase, plainMember(fullLate)), float64(behind), "consumers")
	if behind == 0 {
		r.lacks(false, "%s: no consumer was made on %s before it had the mail, so nothing is known of a reader whose server is behind", phase, plainMember(fullLate))
		return
	}
	passed, gets := uint64(0), 0
	each("stretches", "asked", func(row fullCells) {
		if without := row.number("until") + 1 - row.number("from") - row.number("copies"); without != 0 {
			passed += without
			r.event("%s: the reader took %d to %d for read with %d copies", phase, row.number("from"), row.number("until"), row.number("copies"))
		}
	})
	each("old-gets", "asked", func(row fullCells) {
		if gets++; gets <= 10 {
			r.event("%s: the reader asked the leader for copy %d of %s", phase, row.number("number"), row.text("session"))
		}
	})
	r.atMost(question, phase+": numbers that the reader took for read without a copy, while a server was behind", float64(passed), 0, "numbers")
	r.atMost(question, phase+": copies that the reader asked the leader for one by one, while a server was behind", float64(gets), 0, "copies")
}
