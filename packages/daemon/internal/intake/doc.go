// Package intake turns durable Envoy notifications and Go API observations into one transactional
// fact path.
//
// # Durable consumers
//
// The daemon of project P reads the notification stream, ENVOY_NOTIFICATIONS, through the durable
// consumers of its table (natsgrant.DaemonConsumers): legion-go-<P>-dispatch, legion-go-<P>-project,
// legion-go-<P>-github, legion-go-<P>-wake, legion-go-<P>-private-dispatch,
// legion-go-<P>-private-project and legion-go-<P>-private-wake, each on one filter, and reads each
// Dispatch consumer's filter through a short-lived probe, legion-go-<P>-dispatch-probe,
// legion-go-<P>-project-probe, legion-go-<P>-private-dispatch-probe and
// legion-go-<P>-private-project-probe (probes). How those names reach the server is legion.yaml's
// `consumer_names` (config.Config.ConsumerNames, ConsumerSpec.Names):
//
// The daemon's rows in intake_consumers are its project's family, daemon/<P>
// (consumernames.DaemonFamily): its sentinel is the row envoy.sentinel/daemon/<P> and each record
// the row daemon/<P>/<logical>. Several projects' daemons share one database, and each reads only
// its own family's rows, so one project's cutover leaves another's daemon as it was.
//
//   - `fixed`, the default: the table's names are the consumers' own names, and each probe's name
//     is its own, opened on the fixed names (fixedNaming.open, readConsumer, openConsumer,
//     createConsumer) on the daemon's own connection. The daemon reads its family's cutover marker
//     at its boot and again after every reconnect of its NATS connection
//     (fixedNaming.rereadMarker, fixedNaming.watch), and stops once the marker reads `done`: a
//     converted store must not run the fixed names.
//   - `fresh`: the table's names are logical names. Each creation of a durable is a physical name
//     of its own, <logical>~<id>, never made twice, carrying the metadata envoy.logical=<logical>,
//     and the logical name's record (pgstore.Store) selects the one the daemon reads
//     (durable_names.go). Every consumer call is refused until the operator's convert has marked
//     the family's sentinel `done` and recorded the stream's identity in it. Every call on a
//     physical name goes on a NATS connection of its own, named <logical>/<id>
//     (natsgrant.DaemonGenerationConnection), which the auth service may grant that one consumer;
//     each probe's create is a name of its own too, <probe>~<id>, sent on a connection of its
//     own, <probe>/<id>, closed once the create is answered; each <id> is a fresh suffix
//     (consumernames.FreshName). Each such connection's name ends in the daemon's build token,
//     ` legion@<commit>`, when its build has one, as its own connection's name does
//     (natsauth.ConnectionName), and the auth service reads the name before that token. A daemon
//     NATS connection keeps no reconnect buffer (natsauth.Connect), so nothing sent while it is
//     cut is sent after the reconnect. The daemon reads nothing of the stream for these names and
//     deletes none of its own consumers: the one delete its NATS grant holds is of each earlier
//     release's durable (natsgrant.DaemonEarlierConsumers), so a name it retires is the
//     operator's `envoy-infra consumer-names cleanup` to delete.
//
// Any other value of `consumer_names` refuses the daemon's start, naming it. The daemon logs its mode
// first at its boot, before any NATS connect (package daemon's consumerNamesLine).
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
// reader's), create, missing_current, recover, update, connect, info or last_floor. At the boot
// every step of a public consumer but last_floor stops the boot; the same line from a private
// consumer's open (openPrivate, which Run tries again), a lag read, a position read or the failure
// sweep does not stop the daemon.
package intake
