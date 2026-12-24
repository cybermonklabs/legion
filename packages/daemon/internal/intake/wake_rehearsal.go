package intake

import (
	"context"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
)

// A project consumer handles one message at a time. Its rehearsal owns its acknowledgement clock.
type wakeRehearsal struct {
	file      string
	now       func() time.Time
	sleep     func(context.Context, time.Duration) error
	stop      func() error
	lastAck   time.Time
	stopped   bool
	heartbeat time.Duration
}

func newWakeRehearsal(spec ConsumerSpec) *wakeRehearsal {
	if spec.OwnerFaultsFile == "" {
		return nil
	}
	return &wakeRehearsal{
		file: spec.OwnerFaultsFile, now: spec.Clock.Now, heartbeat: min(10*time.Second, spec.AckWait/3),
		sleep: func(ctx context.Context, duration time.Duration) error {
			wait, cancel := spec.Clock.WithTimeout(ctx, duration)
			defer cancel()
			<-wait.Done()
			return ctx.Err()
		},
		stop: func() error { return syscall.Kill(os.Getpid(), syscall.SIGSTOP) },
	}
}

func (run consumerRun) ackWakeRehearsal(ctx context.Context, ack, inProgress func() error) error {
	if run.projectWake == nil || run.projectWake.rehearsal == nil {
		return ack()
	}
	return run.projectWake.rehearsal.ack(ctx, ack, inProgress)
}

func (r *wakeRehearsal) ack(ctx context.Context, ack, inProgress func() error) error {
	for {
		data, err := os.ReadFile(r.file)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("read project wake rehearsal faults: %w", err)
		}
		pace, stop := false, false
		for line := range strings.Lines(string(data)) {
			switch strings.TrimSpace(line) {
			case "ack-pace":
				pace = true
			case "stop-self":
				stop = true
			}
		}
		if stop && !r.stopped {
			r.stopped = true
			if err := r.stop(); err != nil {
				return fmt.Errorf("stop the rehearsal daemon: %w", err)
			}
			continue // Read the fault file again after the operator resumes the process.
		}
		if !stop {
			r.stopped = false
		}
		delay := r.lastAck.Add(time.Minute).Sub(r.now())
		if !pace || r.lastAck.IsZero() || delay <= 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := ack(); err != nil {
				return err
			}
			r.lastAck = r.now()
			return nil
		}
		if err := inProgress(); err != nil {
			return fmt.Errorf("extend the project wake acknowledgement window: %w", err)
		}
		if r.heartbeat > 0 {
			delay = min(delay, r.heartbeat)
		}
		if err := r.sleep(ctx, delay); err != nil {
			return err
		}
	}
}
