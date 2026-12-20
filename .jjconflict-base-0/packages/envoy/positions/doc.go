// Package positions holds the writes of a session's positions in the envoy_session_positions
// bucket: the legacy path's under <sid>.legacy and each native context's under n.<pkey>, the
// digest of its session and context (native.NativePositionKey), each key's subject built and each
// value encoded by listenerwire/native, so the writers and every reader share one codec.
//
// Each write takes a NATS connection and publishes to its key's subject alone,
// $KV.envoy_session_positions.<key>, as a request (internal/kvpublish): it opens no bucket handle
// and sends no $JS.API subject, so a native session's account, which has no JetStream and imports
// the bucket's key subjects as a service, writes its own positions. A write carries no
// Nats-Msg-Id: a key-value write takes no publication id, so writing a value the key held before
// is stored again rather than answered as a duplicate. A write takes the position
// record alone: no parameter takes a role receipt or a client's resume hint, neither of which
// moves a session's position. Every write and delete compares and sets on the revision the caller
// read, 0 for a key whose subject holds nothing, so a first write is one at revision 0, and a key
// that moved since answers a *Refused for which errors.Is(err, jetstream.ErrKeyRevisionMismatch)
// holds, never an *Outage. Every other failure is an *Outage, which asking again can clear, or a
// *Refused, which asking again cannot. The package creates no bucket: the provisioning table owns
// the bucket and its settings.
package positions
