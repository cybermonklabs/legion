package intake

import (
	"context"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// durableKind tells the project's three durable consumers apart.
type durableKind int

const (
	dispatchDurable durableKind = iota
	githubDurable
	wakeDurable
)

// durable is one of the project's three durable consumers and what intake keeps for it: the
// handle Run consumes (consumer), what JetStream does not keep of it (progress), and the gate its
// repair holds its fetch at (gate). consumer and gate change under the Consumers' mu.
type durable struct {
	kind     durableKind
	name     string
	consumer jetstream.Consumer
	progress *consumerProgress
	gate     repairGate
}

// repairGate is a durable's hold on its fetch while a coverage gap is repaired: wait is closed when
// the fetch may run again (nil while it may), stop ends the running fetch, signal wakes the
// repairer, and generation counts the closes, so a fetch started before one knows it ended.
type repairGate struct {
	wait       chan struct{}
	signal     chan struct{}
	stop       func()
	generation uint64
}

func newDurables(spec ConsumerSpec) [3]*durable {
	var durables [3]*durable
	for kind, name := range [3]string{dispatchConsumerName(spec.Project), githubConsumerName(spec.Project), WakeConsumerName(spec.Project)} {
		durables[kind] = &durable{kind: durableKind(kind), name: name, gate: repairGate{signal: make(chan struct{}, 1)}}
	}
	return durables
}

// configFor is the configuration kind's durable takes now. The caller holds mu.
func (c *Consumers) configFor(kind durableKind) jetstream.ConsumerConfig {
	switch kind {
	case dispatchDurable:
		return dispatchConsumerConfig(c.spec, c.rankProjects)
	case githubDurable:
		return githubConsumerConfig(c.spec, c.repos)
	default:
		return wakeConsumerConfig(c.spec)
	}
}

func wakeConsumerConfig(spec ConsumerSpec) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:       WakeConsumerName(spec.Project),
		FilterSubject: legionWakeSubject,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       spec.AckWait,
	}
}

// closeForGap holds Dispatch and GitHub fetches until their coverage repair commits. A Dispatch
// event must not apply before the lost events, and GitHub delivery must not make the backlog look
// complete while coverage is unresolved. The listener-wake fetch can continue: its lost reports
// cannot be read again. The caller holds mu, or is the only goroutine that knows the Consumers.
func (c *Consumers) closeForGap(d *durable) {
	if d.kind == dispatchDurable || d.kind == githubDurable {
		d.gate.generation++
		if d.gate.wait == nil {
			d.gate.wait = make(chan struct{})
		}
		if d.gate.stop != nil {
			d.gate.stop()
			d.gate.stop = nil
		}
	}
	select {
	case d.gate.signal <- struct{}{}:
	default:
	}
}

func (c *Consumers) latestEpoch(ctx context.Context, name string) (epoch record.IntakeEpoch, found bool, err error) {
	err = readTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		epoch, found, err = record.LatestIntakeEpoch(ctx, tx, name)
		return err
	})
	return
}

func (c *Consumers) unresolvedGaps(ctx context.Context, name string) (gaps []record.IntakeEpoch, err error) {
	err = readTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		gaps, err = record.UnresolvedIntakeGaps(ctx, tx, []string{name})
		return err
	})
	return
}

// shownGaps reads what Lag shows of name's coverage: its oldest unresolved gap, and its gap that
// closed as given up at since or later (ConsumerLag.GivenUpGap), each nil for none.
func (c *Consumers) shownGaps(ctx context.Context, name string, since time.Time) (open, givenUp *record.IntakeGap, err error) {
	err = readTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		gaps, err := record.UnresolvedIntakeGaps(ctx, tx, []string{name})
		if err != nil {
			return err
		}
		if len(gaps) != 0 {
			open = gaps[0].Gap
		}
		epoch, found, err := record.LatestGivenUpIntakeGap(ctx, tx, name, since)
		if found {
			givenUp = epoch.Gap
		}
		return err
	})
	return
}
