// Package envoybus provides Envoy's public bus operations: the document rooms below (Rooms), the
// writer of the private-projects bucket (PrivateProjects), and the reader of the expiry notices of
// roles' kept lanes (KeptExpiries).
//
// KeptExpiries reads the notices a listener stores when a copy on a role's kept lane ends with no
// session taking it, one at a time from a stream sequence its caller keeps. Each KeptExpiryEvent
// carries the notice's whole stored message id as DeliveryID, which the reader neither parses nor
// replaces; a notice stored under no id has an empty one. Data is the notice's body as stored, so
// the dedupe key and the copy's sequence it names keep their meaning. The reader's connection is
// its own, and it reads the stream without owning it.
//
// Rooms seals every message under the caller's keys. The first key seals, and
// any key can open, so callers can rotate keys without stopping room traffic.
// Dispatch's room keys come from HKDF over DISPATCH_SIGNING_KEY, as its
// refresh-token key does (internal/dispatch/store/peoplestore/refresh_token_seal.go).
//
// A delivery that does not open, is more than 60 seconds off the receiver's
// clock, or does not match the subscription's pattern or request's reply
// subject is counted in Unverified. It never reaches the queue, a callback
// or the drop function, and it does not signal Lost. Only requests accept the
// server's exact unsealed no-responders frame.
//
// Within the 60-second window, a user that added the room subjects to the
// notification stream can replay a captured sealed message on its original
// subject.
//
// A request gets ErrNoResponders only if no subscription matches its subject.
// A member subscribed to dispatch.rooms.<document>.* prevents that answer on
// dispatch.rooms.<document>.<kind>. To probe an owner, use a kind that only the
// owner subscribes to, by its exact name.
//
// A connection receives its own publishes on matching subscriptions. Messages
// from one publisher reach a subscription in send order; publishes from
// different connections have no such order.
//
// A request whose connection reconnects in place can receive replies sent
// after reconnecting. A request whose connection is replaced, or closed while
// Rooms runs, ends with ErrLostWithConnection as the close is reported, before
// its deadline. Neither outage yields ErrNoResponders. A query
// dropped by the responder's receive channel also gets no refusal reply;
// callers must treat the request's deadline as the refusal in that case.
//
// Once Rooms.Close begins, Publish, Request, Subscribe and Reply return
// ErrClosed. An in-flight request also ends with ErrClosed.
//
// A subscription's final drop-count read during Close is the cutoff. Messages
// still held or received after that read are discarded without being counted.
// A connection event can also lose messages that no count includes. Lost
// signals after each event the subscription lived through, and a subscription
// made after an event takes no signal for it; one signal covers possible
// losses before it, and can arrive even if nothing was lost.
//
// A subscription's drop function must return at once. It runs on the goroutine
// that forwards messages from the receive channel to the handler queue.
package envoybus
