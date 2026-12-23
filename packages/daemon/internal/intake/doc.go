// Package intake turns durable Envoy notifications and Go API observations into one transactional
// fact path.
//
// # Durable consumers
//
// The daemon of project P reads ENVOY_NOTIFICATIONS through legion-go-<P>-dispatch,
// legion-go-<P>-github, legion-go-<P>-wake (including listener readiness), and the hand-off
// consumer legion-go-<T>-answers, where T is the project token. A committed activation
// record enables the separate legion-go-<P>-wake-project consumer. OpenConsumers and
// OpenHandoffs read legion.yaml's `consumer_names` to name their consumers:
//
//   - `fixed`, the default: these are the physical names. The daemon reads its family's cutover
//     marker at its boot and again after every reconnect of its NATS connection
//     (fixedNaming.rereadMarker, fixedNaming.watch), and stops once the marker reads `done`: a
//     converted store must not run the fixed names.
//   - `fresh`: these are logical names. Each creation of a durable has a physical name of
//     its own, <logical>~<nuid>, never made twice, carrying the metadata envoy.logical=<logical>,
//     and the logical name's record (pgstore.Store) selects the one the daemon reads
//     (durable_names.go). Every consumer call is refused until the operator's convert has marked
//     the family's sentinel `done` and recorded the stream's identity in it. Every call on a
//     physical name goes on a NATS connection of its own, named <logical>/<nuid>
//     (GenerationConnection), which the daemon's NATS grant admits as it admits the daemon's own
//     connection (natsgrant.Daemon reaches every consumer of the stream); a daemon NATS
//     connection keeps no reconnect buffer (natsauth.Connect), so nothing sent while it is cut is
//     sent after reconnect. Naming reads the stream identity from the sentinel. The daemon
//     deletes none of these consumers: the operator deletes a retired name with
//     `envoy-infra consumer-names cleanup`. The start deletes only an earlier release's
//     obsolete consumer (deletePreviousConsumers).
//
// Any other value of `consumer_names` refuses the daemon's start, naming it. The daemon logs its mode
// first at its boot, before any NATS connect (package daemon's consumerNamesLine).
//
// The daemon's rows in intake_consumers are its project's family, daemon/<P>
// (consumernames.DaemonFamily): its sentinel is the row envoy.sentinel/daemon/<P> and each record
// the row daemon/<P>/<logical>. Several projects' daemons share one database, and each reads only
// its own family's rows, so one project's cutover leaves another's daemon as it was.
//
// # Checkpoints
//
// The position the daemon applied through is kept per durable in consumer_positions, keyed by the
// logical name (withStreamPosition, consumernames.LogicalOf): a fixed name is its own logical name,
// and on fresh names the checkpoint is the durable's, whichever creation applied the message.
//
// # The ERROR line
//
// A name step that fails on fresh names writes one ERROR line and no metric:
//
//	{"msg":"intake: a durable consumer's physical name could not be settled","consumer":<logical>,"physical":<name>,"op":<op>,"error":<error>}
//
// physical is "" when no name was read. op is select (a refusal before anything was made, and a
// reader's), create, missing_current, recover, update, connect, info or last_floor. At the boot every
// step but last_floor stops the boot; the same line from a later repositories change, lag read or
// held-release poll does not stop the daemon.
//
// # Hand-offs
//
// The Envoy listener hands the Legion daemon every message for one of its agents that is
// not running, in place of refusing or dropping it: a direct send to the agent's session, a publish
// to its role, and a bus message on its agent topic that no listener delivers. It publishes each
// one, wrapped as a Handoff, to the retained subject notifications.legion.<P>.agents.<session>
// (listenerwire.LegionHandoffSubject), P the Legion project token role tokens carry
// (claim.ProjectToken, not the Dispatch project key) and session the agent session the message is
// for, with a JetStream message id derived from the envelope's dedupe key, so the copies two
// listeners publish for one bus message collapse. The notification stream retains
// notifications.legion.> (packages/envoy/internal/bus/stream.go), and the daemon reads every
// hand-off of its project through one durable consumer on notifications.legion.<P>.agents.>
// (OpenHandoffs), which hands each to the answer loop and acknowledges it only once the loop has
// recorded it; one the loop keeps failing on is delivered again, given up and kept as an intake
// message is (consumeHandoff). The same shape is the TypeScript contract's LegionAgentHandoffSchema
// (packages/contracts/src/legion-handoff.ts).
package intake
