import { agentSubject } from "@legion/contracts";
import { CATCHUP_RECOVERY_METADATA_PREFIX, encodeCatchup } from "@legion/contracts/envoy-native";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { randomId128 } from "../../src/native/ids";
import { type NativeSessionUser, NOTIFICATIONS_STREAM } from "./cluster";
import { headRecords } from "./context-heads";
import { PROJECT } from "./session-harness";

/**
 * Restores of ENVOY_NOTIFICATIONS and ENVOY_MAILBOXES that a row on the catch-up service
 * (`catchup-service.ts`) makes through a store-account connection, as the service's own live
 * tests make them (catchuptest's `Writer.RestoreNotifications`): the pairs a registration
 * resolves to, and a mailbox restore's `restored_through`, come to the service only from those
 * streams.
 */

/** The metadata key a stream of the rig names its identity under. */
const STREAM_ID_METADATA_KEY = "envoy_stream_id";

/** The subject a filler notification goes on, which no session follows. */
const FILLER_SUBJECT = agentSubject(PROJECT, "sess-notification-filler");

/** A stream's identity and its last sequence, read at its leader. */
export async function streamState(
  connection: NatsConnection,
  stream: string
): Promise<{ readonly identity: string; readonly last: number }> {
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  const { config, state } = await jsm.streams.info(stream);
  const identity = config.metadata?.[STREAM_ID_METADATA_KEY];
  if (identity === undefined) throw new Error(`${stream} carries no ${STREAM_ID_METADATA_KEY}`);
  return { identity, last: state.last_seq };
}

/**
 * Writes a restore's recovery record into `stream`'s metadata, as a restore of it does: identity
 * `identity` (a new one unless given) restored from `previous` (the identity it has now unless
 * given) through `restoredThrough`, and gives the stream that identity, keeping every message it
 * holds. It returns the identity.
 */
export async function restoreStream(
  connection: NatsConnection,
  stream: string,
  restore: {
    readonly restoredThrough: number;
    readonly previous?: string;
    readonly identity?: string;
  }
): Promise<string> {
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  const { config } = await jsm.streams.info(stream);
  const identity = restore.identity ?? randomId128();
  const record = encodeCatchup("CatchupRecoveryRecord", {
    recovery_id: randomId128(),
    previous_stream_id: restore.previous ?? config.metadata?.[STREAM_ID_METADATA_KEY] ?? "",
    stream_id: identity,
    restored_through: restore.restoredThrough,
  });
  await jsm.streams.update(stream, {
    ...config,
    metadata: {
      ...config.metadata,
      [`${CATCHUP_RECOVERY_METADATA_PREFIX}${identity}`]: record,
      [STREAM_ID_METADATA_KEY]: identity,
    },
  });
  return identity;
}

/** Deletes each record of `user`'s head subject above `through` from ENVOY_NOTIFICATIONS: a
 *  restore that kept the stream through `through` holds none of them. */
export async function dropHeadRecordsAbove(
  connection: NatsConnection,
  user: NativeSessionUser,
  through: number
): Promise<void> {
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  for (const { seq } of await headRecords(connection, user, through + 1)) {
    await jsm.streams.deleteMessage(NOTIFICATIONS_STREAM, seq, false);
  }
}

/**
 * Purges ENVOY_NOTIFICATIONS of every message below `seq`, as retention removes the oldest
 * records, so the stream's first sequence is `seq` or above (the service's live test "first
 * sequence above B + 1").
 */
export async function purgeNotificationsBelow(
  connection: NatsConnection,
  seq: number
): Promise<void> {
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  await jsm.streams.purge(NOTIFICATIONS_STREAM, { seq });
}

/** Stores filler notifications until ENVOY_NOTIFICATIONS' last sequence is at least `seq`. */
export async function fillNotificationsThrough(
  connection: NatsConnection,
  seq: number
): Promise<void> {
  const js = jetstream(connection);
  for (let { last } = await streamState(connection, NOTIFICATIONS_STREAM); last < seq; ) {
    last = (await js.publish(FILLER_SUBJECT, "filler")).seq;
  }
}
