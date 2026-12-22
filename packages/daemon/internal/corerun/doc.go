// Package corerun is the runner of the pure cores (R8 point 5): the one place outside the steps that
// applies each accepted event once, commits the next state and the effects in one transaction,
// carries the effects out and delivers obligation points. It calls the composed step only: the
// workflow core's step composed with the obligation table (internal/core/daemon), through its
// adapter (package workflowcore).
//
// # Events
//
// To the runner an event is a core (Core.Name), a subject (the key of the state the event applies
// to: an issue for the workflow core), an idempotency key, a time and a payload, the core's own
// event. A key is unique within its core and subject, and Apply refuses an empty one. The time is
// the runner's monotone time (core.Time): the later of the subject's last applied time and the
// clock, in Unix milliseconds, so it never goes back across a restart or a step of the clock.
// Core.At writes it into the payload, and Core.Carry is handed it; nothing inside the step reads a
// clock.
//
// # The step
//
// Core.ComposedStep is the composed step. Its pure part (internal/core/daemon's StepWorkflow) has no
// clock, database, network, random source or goroutine; the adapter reads and writes the composed
// state the step shares beyond its subject (the workflow core's obligation table of the issue, and
// its project's outage row) around it in the apply's transaction, under the lock
// Core.LockComposition takes. Every effect carries an id (core.EffectID) the step minted from its
// state. The runner reads the rest of an effect through Core.Effect: whether it is carried in the
// apply's transaction, whether it is kept until an event naming its id is applied, and the kept
// effect it settles, if any.
//
// # What it stores
//
// The state is the core's own tables, which the core's adapter loads for an event's subject and to
// which it writes the difference to the next state. Beside them the runner keeps three tables
// (store migration 20261217084903_core_runner):
//
//   - core_subjects: per subject, the runner time of its last apply and the last effect id its state
//     minted. Its row is the lock every apply of the subject takes.
//   - core_events: per spent key, the runner time it applied at, the source time its event carried
//     (Core.At) and the effects it emitted.
//   - core_effects: per kept effect, its id, kind and the effect itself.
//
// # Guarantees
//
//  1. One apply per stored event. Under the subject's lock, an event whose key core_events holds
//     applies nothing and answers the stored result: Result.Repeat with the first apply's time and
//     effects. An event the core leaves unspent (Core.Spent: a refusal whose cause can clear) stores
//     no key, so the same event is applied again.
//  2. Effect identity across a restart. The step mints each id from its state, one above the last it
//     minted, which core_subjects keeps; an apply whose effects do not take ids above the stored one,
//     in order, up to the next state's, is refused. A kept effect is stored with its id in the commit,
//     and its result comes back as an event naming that id (Core.Names), whose apply deletes the kept
//     row; so does the apply of an effect that settles it (Effect.Ends), such as the close of a wait
//     the kept effect opened.
//  3. Obligation points delivered after downtime. The core has each point of an obligation it opens
//     queued, in the apply that asks it, as an outbox row due at the point's runner time
//     (record.CorePoint, which its adapter writes). The outbox's core-point lane hands the row to
//     DeliverPoint at that time, which applies the point's event (Core.PointEvent) under the key
//     point:<project>:<kind>:<episode>:<point>:<subject>, naming the point's obligation and which
//     of its points it is (an effect id names no point, since a core may mint the same id in two
//     subjects' tables): the row's lease keeps two daemons from running it at once, and the key
//     keeps a second run, after a lease that lapsed mid-apply, from applying it twice. The outbox's
//     first sweep after a boot runs every row that came due while the daemon was down, so such a
//     point is delivered once, at that run's runner time, carrying the time it was due.
//  4. One transaction. Apply locks the composition and the subject, then reads the key, loads the state,
//     runs the step, writes the next state and the subject's time and last minted id, deletes each
//     kept effect the event names or an effect settles and keeps each kept one, then carries each
//     carried effect into its durable queue, stores the spent key, and commits. Every kept effect is
//     stored before the first carrier runs, so an apply of the same subject a carrier makes in the
//     transaction loads the kept effects of the whole step beside the state it wrote. The Core opens
//     its fact before the load (Core.OpenFact) and settles it after the last carrier
//     (Core.SettleFact), in the same transaction. Apply and DeliverPoint start with the subject's
//     tree scope (store.TransactScoped); in a caller's transaction the held scope must cover the
//     subject before the runner locks either row. The outer transaction runner retries scope
//     refusals under the exclusive barrier. An error rolls back everything of the apply.
//  5. The composed step only. A Runner holds the one Core whose composed step it calls.
package corerun
