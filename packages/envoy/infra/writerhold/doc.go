// Package writerhold is the NATS writer hold, `envoy-infra hold`: while a hold is set, no client
// but one operator process and the auth service is connected to any server of the clustered hub,
// no other client can connect, and every declared server has restarted since the hold began. So no
// work a client left inside a server can land after the hold's listings, and a held command
// (envoy-infra streams, envoy-infra buckets) changes the hub's streams with no other writer.
//
// Two words of `envoy-infra hold` run as its operator for the session consumers' selection bucket,
// KV_envoy_session_consumers: `hold selection-ttl-audit` reads every key's last message outside
// any hold, under the operator's released grant, and names each session's or listener durable's
// record that carries no Nats-TTL; `hold selection-ttl-rewrite`, given the passing final cutoff
// read, writes each such record again with the record TTL inside a selection-ttl hold.
//
// The census's readers and the daemon stores' stream-id writer are envoy-infra consumer-names',
// which this build does not carry: cmd/envoy-infra sets no Deps.Readers on the RealDeps it passes,
// so `streams census`, and a hub-restore abort with daemon stores to reconcile, end UNKNOWN until a
// build sets them.
//
// The hold row and its journal live in the secrets broker's Postgres, signed by the operator's key,
// and are read and written through internal/holdrecord alone; nothing the hold trusts is in NATS.
// The auth service reads the row at every decision and, while it holds held, refuses every client
// but the operator (natscallout's outsideTheHold). This package runs the hold's steps against the
// hub itself, each a reading of the hub's own state:
//
//  1. the preflight, under the prepare grant: the render the hub runs (its ConfigMap and
//     StatefulSet), each declared server's monitoring port (/varz, /routez, /leafz, /gatewayz),
//     each protected stream's info, and, for `hold set`, the digest the serving broker's pods run
//     (BrokerRoute.Read, which `hold broker-check` makes alone);
//  2. the row moved to held, then the probe's refusal and the writer census: no stream or consumer
//     inside the server that writes what the hold protects;
//  3. the restart of every declared server, one eviction at a time under the disruption budget;
//  4. the proof of each restart: a new server id, the pinned image and revision, the claim on its
//     recorded volume, the probe refused on that server;
//  5. the meta barrier, a stream created and listed through the meta leader;
//  6. the report: every connection of every server is the caller's own or the auth service's.
//
// A hub that lost its quorum, its store or its region runs none of steps 3 to 5, which need every
// server's /varz, a meta leader and led groups, and its servers that lost their stores wait at the
// start gate (the init container start-gate). Its hold is set by the recovery mode, `hold set
// --recovery <recovery id>`, the mode's one way in, in a store-recovery hold: it refuses a hub with
// a meta leader whose every protected stream exists and has a leader, which takes the steps above;
// it moves the row to held; it restarts each server whose nats-server answers /varz by a pod
// delete, never an eviction, and records each server its start gate holds as gated, proved by the
// gate's state, in place of steps 3 and 4; it skips the probe, the led groups, the census and the
// meta barrier; and only once every running server's connection list holds no connection but the
// auth service's does it release the gated servers with the recovery id. A server that neither
// runs nor is gated stops the mode UNKNOWN. Its Host must be a RecoveryHost (KubeHub is).
//
// The hold reaches the hub's servers through a Host (Hub.Host), which reads and acts and decides
// nothing: every decision above is this package's own. A real run's Host is KubeHub (RealDeps),
// which reaches each server's monitoring port and client port through the Kubernetes API server's
// port-forward (Forwarder), since the hub's NetworkPolicy admits no pod to them, restarts each by
// eviction, and reads each claim's disk through ComputeDisks. NewDeps and NewOperator compose the
// same commands over another Host, and writerhold/heldcmd routes the command words to them, for
// cmd/envoy-infra and any program that composes its own Deps.
package writerhold
