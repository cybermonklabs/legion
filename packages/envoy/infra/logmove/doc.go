// Package logmove moves Envoy's message log, and the stores beside it, from one set of NATS servers to
// another while programs write to them.
//
// Each store goes over as a mirror, which keeps each message under its own number. At the switch the old
// stores take nothing new (held), the mirrors catch up and become streams that are held too, the readers
// are set to their places, and the new stores open. Until the first of them opens, every way ends at the
// old stores again.
//
// Two programs do it, each with a login of its own. The command (Move) reads both sides and decides what comes
// next. Its login cannot change a store: it asks the service (Service) for each change by a request on the new
// servers. The service's login can change the stores, and reads no message. It does what it is asked for only where
// that loses nothing, as it sees the store on both sides right before. So neither a command that is wrong nor a hand
// with the command's token can lose a message, and nobody who reads the log can delete it.
//
// Neither keeps a state of its own. How far a move came stands in the stores' metadata, under
// topology.LogMoveMetadataKey: "mirror" in a mirror, and in a held store, as JSON, the limits that it had
// before and, from the promotion on, the last number that the mirror had then (took_over_at), which the old store
// keeps too. So a command or a service that died is started again, and every request can be sent twice.
//
// What holds between the two:
//
//   - The service sends each change once. Where no answer came, the change can still be carried out, so it leaves the
//     store alone for five seconds and looks again. So does one that has just started, for the changes of the one
//     before it. Meanwhile, and wherever waiting helps, it answers 503, and the command asks again. A refusal is 409.
//   - Each request names the time until which the command waits for its answer. The service looks at it again right
//     before a change, so a request that lay around changes nothing, and the command ends where the two clocks differ
//     by more than a second.
//   - The requests about one store are done one after another, since each store has one subscription.
//   - The time for which a store is held counts from when the service first saw it held, in its memory alone. So a
//     service that was started again waits once more.
//   - The service takes a store's settings from the other side, and only the kinds of settings that it knows. A store
//     that sends its messages on, or takes those of another, is refused, as is a reader that delivers to anything but
//     a listener's inbox.
//
// What nats-server does, and why the steps are as they are:
//
//   - The hold is a limit of one message and of one byte. The server keeps the messages that are there and
//     refuses each new one. The limit of one message alone lets an empty store take one. A store with one
//     copy takes a new value of a key all the same, and one that drops its oldest messages when it is full
//     would drop them, so neither can be held.
//   - The server asks for the limit before it gives a message to the other copies, and not when it stores it. So a
//     message that was on its way is stored after the hold. The longest such write in a trial with 40 GB took 2.8
//     seconds. A message that is stored after the last look is lost unless its sender sends it again, and it does so
//     only where it got no answer. So the switch waits for longer than any program waits for its answer: 10 seconds,
//     in internal/cipher/wake and internal/cistore. The webhook listener alone waits longer. It is told to stop by
//     then, and a pod of it that is still ending is refused like everybody. The switch looks once more at its end, and
//     names each message that only the old store has.
//   - While a store has no leader, any server with a copy answers for it, and its copy can lack the last message. So
//     an answer that names no leader does not count.
//   - A mirror starts with one copy. One that starts with three can stay behind for good, so it gets the others
//     once it holds messages. The mirror of a store whose messages live for less than 12 hours gets them only
//     at the switch, since its first message can be gone before the copies agree on it.
//   - The servers of a cluster take the window for message ids off every mirror, whatever its maker asks for, and a
//     store that was one reads the ids of its messages only when its server starts. So the new servers are restarted
//     after the switch. A server alone leaves the window on, so a trial on one server shows no repeated message.
//   - A mirror with a limit of its own on messages or bytes stores other messages under the numbers of those that
//     the limit refused, so it has neither until the switch. It keeps the store's limit on their age, so a message
//     ends on both sides.
//   - A mirror hears nothing of a last message that is gone, nor of a message that a program deletes by a
//     call. So a mirror is complete too where the old store has no message past its last number, and at the
//     switch the subjects that the old store has no message of any more are deleted from it. The old store's leader
//     is asked for each of them first, since a list of subjects by pages can miss one, and where there are more than a
//     thousand such messages the mirror is made anew. Each of these purges ends at the old store's last number, so one
//     that a server carries out late deletes nothing new.
//   - The switch waits for no reader, since the program of one can be stopped or can hold a message back for minutes.
//     Each goes on at the message after the last one below which it acknowledged everything. What it acknowledged
//     past a gap comes to it again.
//   - The server sets a reader to a number, except one that started at the newest message or at the last one of each
//     subject. So the new servers get such a reader as one that starts at number 1. One that starts at all messages
//     would not do: Dispatch takes such a reader, when it has been given nothing, for one that stands at the end.
//   - For a reader that acknowledges nothing, the server names the last message that it gave out. Its program may not
//     have taken that in. So in a store that keeps one value for each key, such a reader gets each value again.
//     Fan-out's readers of the log are of this kind too, and fan-out sets them to its own place itself.
//   - The server sets a reader that starts at a time to no number below the first message since then. The last
//     message that such a reader read can have left the store, and each one before the next. Then the number after it
//     is below, and the server refuses it. The reader stays where it was made then, which is that first message.
//   - A reader's server counts the messages still to read from its own copy of the store, which can be behind, and
//     then says that none are left. So the reader of the CI events has read everything only where it also stands at
//     the last message that the store itself has.
//   - A server that just died never answers, so the first try of a request waits for half a second alone.
//   - A reader just made is not known to the other servers yet, so a request to it that nobody takes is sent again.
//   - The server puts a reader with one copy where it likes, and rather not on a server that is behind. So compare
//     makes one again and again until each server has had one, and leaves it time between the tries.
//   - A request whose answer nobody waits for any more can still be carried out, for instance one to hold a store.
//     So the stores that were opened are watched for five seconds, and one that is held again is opened again. A
//     new store that opens only after the next command has looked counts as ready for the switch, and the way back
//     holds it again.
//   - Once a new store has taken a message, all of them were ready, so the way back ends the switch instead. Refusing
//     alone would leave stores that take nothing, and whatever runs the command would take its code for an end. Where an
//     old store is open already, the way back opens the others too, and keeps a new store whose messages only it has.
//     So the command never ends with code 1 while a store takes nothing.
//   - Whether a new store has taken a message shows at the number from its promotion alone. The old store's last
//     number moves on too, by one late write or once it is open again. And a new store can be held and have taken
//     one, where a way back held it and died. So the service asks a new store before it deletes it, and takes the
//     number along when it holds one. A write can reach a new store as late as an old one. So the old store opens
//     only once the new one has been held for as long, and the way back names a message that a new one took. It
//     deletes no store: the next copy does, and refuses one that took a message.
//   - A panic in a library's goroutine and a fatal error of Go end the program with code 2, and nothing here can
//     change that. So no end that the command chooses has that code, and whatever runs it can start it again then.
//   - ClickHouse reads the stream of CI events from the new servers once the log's name has turned, and that stream
//     does not go over. So the switch waits until its reader has nothing to read and nothing to acknowledge and
//     stands at the stream's last number. It asks for the state of both alone: the login may not read the messages.
//     The webhook listener is the only writer, so the wait comes after its stop and before the hold. It comes again
//     at the last look, for a write that was on its way. A pod of the listener that is still ending can write even
//     later. So the switch looks a last time at its end, and says what ClickHouse does not get.
//   - For some minutes after the mirrors have got all their copies, the new servers call themselves ill.
//   - A program that connects again can be given the old address by a name server that keeps an answer for 30
//     seconds, so the connections to the old servers are ended again and again for a minute. An agent's own
//     connection is left alone: agents leave the old servers before the log moves.
//   - The server refuses a mirror that takes batches, and refuses each purge of a store whose messages cannot be
//     purged, a term that it never turns off again. So no mirror has these terms, also where the old store has them,
//     and a store gets them once its mirror becomes the store, after the last purge. The message log gets all of them,
//     and every other store those that the old one has: the server refuses the lock against purges on a store
//     that takes roll-ups.
//   - A server gives a request no answer where the login has no right to it. It says so on the connection alone, so a
//     request without an answer looks there first, and the command ends with what the server said.
//   - A server closes a connection to which it owes more than 64 MB. So each reader of the comparison asks for 2 MB at
//     a time: 27 of them, three for each of nine stores, stay under that on one connection.
//   - A server passes over a request to end a connection that names no reply, so each one waits for its answer.
//   - A Pulumi provider takes over each field that a manager whose name begins with "kubectl" wrote, and turns
//     it back, so the command writes to Kubernetes under a name of its own.
package logmove
