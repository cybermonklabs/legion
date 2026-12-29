//go:build catchupload

package loadrun

import (
	"context"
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
			state, err := r.serverState(ctx, fullLate, plainMail)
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
