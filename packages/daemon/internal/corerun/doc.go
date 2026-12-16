// Package corerun is the runner of the pure cores (R8 point 5): the one place outside the steps that
// applies each accepted event once, commits the next state and the effects in one transaction,
// carries the effects out and delivers deadline events. It calls the composed step only. Until
// internal/core/daemon exists, the composed step is the workflow core's (internal/core/workflow),
// reached through the same Step type and its adapter (package workflowcore).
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
// Step(State, Event) (State, []Effect) is the composed step: no clock, database, network, random
// source or goroutine. Every effect carries an id (core.EffectID) the step minted from its state.
// The runner reads the rest of an effect through Core.Effect: whether it is carried in the apply's
// transaction, whether it is kept until an event naming its id is applied, for a deadline the time
// it is due, and the kept effect it settles, if any.
//
// # What it stores
//
// The state is the core's own tables, which the core's adapter loads for an event's subject and to
// which it writes the difference to the next state. Beside them the runner keeps three tables
// (store migration 20261216082503_core_runner):
//
//   - core_subjects: per subject, the runner time of its last apply and the last effect id its state
//     minted. Its row is the lock every apply of the subject takes.
//   - core_events: per spent key, the runner time it applied at, the source time its event carried
//     (Core.At) and the effects it emitted.
//   - core_effects: per kept effect, its id, kind, due time (0 for none) and the effect itself.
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
//  3. Deadline events delivered after downtime. A deadline effect is kept with its due time. Sweep
//     delivers every kept deadline due at runner time, earliest first, as the event Core.Deliver
//     makes of it, carrying its due time, under the key deadline:<id>; that apply deletes the kept
//     row. A composed core that is a PointSource has its due obligation points
//     (core_obligation_points, which its adapter keeps) delivered after them, each under the key
//     point:<project>:<id>. A runner Owning a set of subjects sweeps only what is due of them, since
//     every project's daemon on a database shares these tables. The daemon's runner owns its own
//     project's issues, and the daemon sweeps it at boot, after the restart, and every minute after
//     (internal/daemon's
//     workflowRuntime.sweepCore). So a deadline that fell due while the daemon was down is
//     delivered once, at the boot's sweep, with the time it was due.
//  4. One transaction. Apply locks the subject, reads the key, loads the state, runs the step, writes
//     the next state, carries each carried effect into its durable queue, keeps each kept one, stores
//     the subject's time and last minted id and the spent key, and commits. A Core that is a Settler
//     opens its fact before the load and settles it after the last carrier, in the same
//     transaction. It joins a transaction already open on ctx (store.Transact). An error anywhere
//     rolls back everything of the apply.
//  5. The composed step only. A Runner holds one Step and the one Core that adapts it.
package corerun
