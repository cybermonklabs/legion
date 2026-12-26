import {
  type CatchupDeadLetterRecord,
  type CatchupPredecessorProgress,
  deadLetterSubject,
  decodeCatchup,
  decodeEnvoyNativePosition,
  ENVOY_POSITIONS_BUCKET,
  type EnvoyNativePosition,
  envoyNativePositionKey,
  predecessorProgressKeySubject,
} from "@legion/contracts/envoy-native";
import { jetstreamManager } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import type { NatsConnection } from "@nats-io/nats-core";
import { kvStream, type NativeSessionUser, NOTIFICATIONS_STREAM, readStream } from "./cluster";

/**
 * What the rows on the catch-up service read of the records it writes: each dead letter the
 * service stored on its context's dead-letter subject of ENVOY_NOTIFICATIONS, with the time the
 * stream stored it, the position record the context held at that time, and the progress the
 * service keeps of a predecessor's mail. The three servers of the cluster run on one host and
 * stamp each stored message from its clock, so the times of two streams order their writes.
 */

/** A stored message's time, nanoseconds since the Unix epoch, from the RFC 3339 timestamp the
 *  server gives it. */
function storedNanos(timestamp: string): bigint {
  const match = /^(.*T\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})$/.exec(timestamp);
  if (match === null) throw new Error(`a stored message's timestamp ${timestamp}`);
  const [, seconds, fraction = "", zone] = match;
  return BigInt(Date.parse(`${seconds}${zone}`)) * 1_000_000n + BigInt(fraction.padEnd(9, "0"));
}

/** A dead letter the service stored, and where and when ENVOY_NOTIFICATIONS stored it. */
export interface StoredDeadLetter {
  readonly recordSeq: number;
  readonly storedAt: bigint;
  readonly record: CatchupDeadLetterRecord;
}

/** The dead letters ENVOY_NOTIFICATIONS holds for `user`'s context, in stored order, each read
 *  from the stream's leader. */
export async function deadLettersOf(
  harness: NatsConnection,
  user: NativeSessionUser
): Promise<StoredDeadLetter[]> {
  const jsm = await jetstreamManager(harness, { checkAPI: false });
  const items = await readStream(
    jsm,
    NOTIFICATIONS_STREAM,
    deadLetterSubject(user.sid, user.ctx),
    1
  );
  return items.map((item) => ({
    recordSeq: item.seq,
    storedAt: storedNanos(item.timestamp),
    record: decodeCatchup("CatchupDeadLetterRecord", item.data),
  }));
}

/** A write of a position, and the time the bucket stored it. */
export interface TimedWrite {
  readonly position: EnvoyNativePosition;
  readonly storedAt: bigint;
}

/** The writes of `user`'s position a watch of its key reads from the call on, each with the time
 *  the bucket stored it; `stop` ends the watch. */
export interface TimedPositionWatch {
  readonly writes: readonly TimedWrite[];
  /** The position the key held when `storedAt` came, of the writes read so far: the last one the
   *  bucket stored before it. */
  at(storedAt: bigint): EnvoyNativePosition | undefined;
  stop(): void;
}

/** Watches `user`'s position key, as `watchPosition` does, and reads each write's stored time
 *  from the bucket's stream as it comes, while the bucket still keeps that revision. */
export async function watchPositionTimes(
  harness: NatsConnection,
  user: NativeSessionUser
): Promise<TimedPositionWatch> {
  const jsm = await jetstreamManager(harness, { checkAPI: false });
  const kv = await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET);
  const watch = await kv.watch({ key: envoyNativePositionKey(user.sid, user.ctx) });
  const writes: TimedWrite[] = [];
  let failure: unknown;
  void (async () => {
    for await (const entry of watch) {
      if (entry.operation !== "PUT") continue;
      const stored = await jsm.streams.getMessage(kvStream(ENVOY_POSITIONS_BUCKET), {
        seq: entry.revision,
      });
      if (stored === null) throw new Error(`the position write at ${entry.revision} is gone`);
      writes.push({
        position: decodeEnvoyNativePosition(entry.string()),
        storedAt: storedNanos(stored.timestamp),
      });
    }
  })().catch((error: unknown) => {
    failure = error;
  });
  return {
    writes,
    at: (storedAt) => {
      if (failure !== undefined) throw failure;
      return writes.filter((write) => write.storedAt < storedAt).at(-1)?.position;
    },
    stop: () => watch.stop(),
  };
}

/** The progress the service keeps of `predecessor`'s mail for `user`'s context, read at the
 *  leader of the position bucket's stream; undefined while it keeps none. */
export async function predecessorProgressOf(
  harness: NatsConnection,
  user: NativeSessionUser,
  predecessor: string
): Promise<
  { readonly revision: number; readonly progress: CatchupPredecessorProgress } | undefined
> {
  const jsm = await jetstreamManager(harness, { checkAPI: false });
  const stored = await jsm.streams
    .getMessage(kvStream(ENVOY_POSITIONS_BUCKET), {
      last_by_subj: predecessorProgressKeySubject(user.sid, user.ctx, predecessor),
    })
    .catch(() => null);
  if (stored === null || stored.header?.get("KV-Operation")) return undefined;
  return {
    revision: stored.seq,
    progress: decodeCatchup("CatchupPredecessorProgress", stored.data),
  };
}
