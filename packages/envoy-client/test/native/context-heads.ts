import {
  type CatchupContextHead,
  type CatchupContextLossMark,
  contextHeadKeySubject,
  contextSubject,
  decodeCatchup,
  ENVOY_CONTEXT_RECORDS_BUCKET,
  encodeCatchup,
  NATS_TTL_HEADER,
} from "@legion/contracts/envoy-native";
import { until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import { headers, type NatsConnection } from "@nats-io/nats-core";
import { randomId128 } from "../../src/native/ids";
import type { CatchupPlan } from "./catchup-service";
import {
  kvStream,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  publishExpecting,
  readStream,
} from "./cluster";
import { recordsGeneration } from "./generation-key";

/**
 * A context's head as a row on the catch-up service (`catchup-service.ts`) reads and changes it
 * through a store-account connection, as the service's own live tests do (packages/envoy/internal/
 * catchup and its catchuptest's `Writer`): its key of envoy_context_records, and the records the
 * bucket's source of the heads stores on the context's head subject of ENVOY_NOTIFICATIONS, where
 * the service proves a head landed. The state such a row needs is one the service reaches only
 * through its stores, or one its collection pass makes no sooner than an hour after the service
 * starts. Each head write is conditional on the revision read, and returns once its record landed.
 */

/** The bucket's stream, which holds each key as a message on `$KV.<bucket>.<key>`. */
const RECORDS_STREAM = kvStream(ENVOY_CONTEXT_RECORDS_BUCKET);

/** The header a KV write names its operation in, and the one a source names its origin in. */
const KV_OPERATION_HEADER = "KV-Operation";
const STREAM_SOURCE_HEADER = "Nats-Stream-Source";

/** What `user`'s head key holds, read at the leader: its revision (0 for no message), its bytes
 *  (empty for none and for a delete marker), and the head they hold, undefined for a creation
 *  record and for no bytes. */
export interface StoredHead {
  readonly revision: number;
  readonly bytes: Uint8Array;
  readonly head: CatchupContextHead | undefined;
}

/** The head `bytes` hold, undefined for a creation record and for no bytes. */
function headOf(bytes: Uint8Array): CatchupContextHead | undefined {
  try {
    return decodeCatchup("CatchupContextHead", bytes);
  } catch {
    return undefined;
  }
}

export async function readHead(
  connection: NatsConnection,
  user: NativeSessionUser
): Promise<StoredHead> {
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  const stored = await jsm.streams
    .getMessage(RECORDS_STREAM, { last_by_subj: contextHeadKeySubject(user.sid, user.ctx) })
    .catch(() => null);
  if (stored === null) return { revision: 0, bytes: new Uint8Array(), head: undefined };
  return { revision: stored.seq, bytes: stored.data, head: headOf(stored.data) };
}

/** The head `user`'s key holds and its revision; it throws for a key that holds no head. */
async function headInForce(
  connection: NatsConnection,
  user: NativeSessionUser
): Promise<{ readonly revision: number; readonly head: CatchupContextHead }> {
  const { revision, head } = await readHead(connection, user);
  if (head === undefined) throw new Error(`${user.sid}.${user.ctx} holds no head`);
  return { revision, head };
}

/** A record of a context's head subject in ENVOY_NOTIFICATIONS: its sequence there, the revision
 *  of the head key the bucket's source stored it from, and the head it holds, undefined for a
 *  creation record. */
export interface HeadRecord {
  readonly seq: number;
  readonly revision: number | undefined;
  readonly head: CatchupContextHead | undefined;
}

/** The records of `user`'s head subject that ENVOY_NOTIFICATIONS holds from sequence `from` on, in
 *  stream order, each read from the stream's leader. */
export async function headRecords(
  connection: NatsConnection,
  user: NativeSessionUser,
  from = 1
): Promise<HeadRecord[]> {
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  const records = await readStream(
    jsm,
    NOTIFICATIONS_STREAM,
    contextSubject(user.sid, user.ctx),
    from
  );
  return records.map((record) => {
    const source = record.header?.get(STREAM_SOURCE_HEADER) ?? "";
    return {
      seq: record.seq,
      revision: source.startsWith(RECORDS_STREAM) ? Number(source.split(" ")[1]) : undefined,
      head: headOf(record.data),
    };
  });
}

/** Waits until the bucket's source stored revision `revision` of `user`'s head key on the
 *  context's head subject above sequence `above`, and returns the sequence of that record. */
async function landed(
  connection: NatsConnection,
  user: NativeSessionUser,
  revision: number,
  above = 0
): Promise<number> {
  const record = await until(`revision ${revision} of ${user.ctx}'s head landed`, async () =>
    (await headRecords(connection, user, above + 1)).find((each) => each.revision === revision)
  );
  return record.seq;
}

/**
 * Writes `value` in `user`'s head key conditional on `revision`, as the service and the
 * partition owners write a head, and returns the revision it stored once it landed.
 */
export async function writeHead(
  connection: NatsConnection,
  user: NativeSessionUser,
  value: string | Uint8Array,
  revision: number
): Promise<number> {
  const ack = await publishExpecting(connection, contextHeadKeySubject(user.sid, user.ctx), value, {
    expect: { lastSubjectSequence: revision },
  });
  await landed(connection, user, ack.seq);
  return ack.seq;
}

/**
 * Writes a restore's loss mark `mark` into `user`'s head in force, as a restore of the bucket
 * marks a head it does not prove unchanged (`lost`) and the service's own live tests write one
 * (`markedLost`): like every rewrite of a head it names each null revision as the revision it
 * read, so it keeps each identity and is no change's own record, and names that revision as its
 * `expected_revision`, as every head writer does (catchuptest's `Writer.WriteHead`), or the
 * service's read of the head subject finds the record following none. It returns what the key
 * holds then: a challenge over it binds that revision and the SHA-256 of those bytes.
 */
export async function loseHead(
  connection: NatsConnection,
  user: NativeSessionUser,
  mark: CatchupContextLossMark
): Promise<StoredHead> {
  const { revision, head } = await headInForce(connection, user);
  const named = <T extends { readonly revision: number | null }>(identity: T): T => ({
    ...identity,
    revision: identity.revision ?? revision,
  });
  const { registration, change } = head;
  const marked: CatchupContextHead = {
    ...head,
    registration: {
      ...registration,
      identity: named(registration.identity),
      witness:
        registration.witness === null
          ? null
          : { ...registration.witness, identity: named(registration.witness.identity) },
    },
    change: { ...change, identity: named(change.identity) },
    lost: mark,
    expected_revision: revision,
  };
  const bytes = new TextEncoder().encode(encodeCatchup("CatchupContextHead", marked));
  return { revision: await writeHead(connection, user, bytes, revision), bytes, head: marked };
}

/**
 * Writes a partition owner's retirement of `user`'s context into its registered head, as an
 * owner retires a context whose session is absent: the head retired, its newest change a
 * retirement of the bucket's generation, the retirement member naming the revision it retires,
 * and that revision its `expected_revision`. It returns the revision it stored.
 */
export async function retireHead(
  connection: NatsConnection,
  user: NativeSessionUser
): Promise<number> {
  const { revision, head } = await headInForce(connection, user);
  const retired: CatchupContextHead = {
    ...head,
    status: "retired",
    status_before: head.status,
    change: {
      id: randomId128(),
      identity: { origin: await recordsGeneration(connection), revision: null },
      kind: "retirement",
      topics: [],
    },
    retirement: { term: 1, revision },
    expected_revision: revision,
  };
  return writeHead(connection, user, encodeCatchup("CatchupContextHead", retired), revision);
}

/**
 * Deletes `user`'s head key as a collection pass deletes a collected head, conditional on its
 * revision: a delete marker that the stream drops once `ttl` has passed, after which the key holds
 * no message, revision 0, as a context never registered. It resolves once it has.
 */
export async function collectHead(
  connection: NatsConnection,
  user: NativeSessionUser,
  ttl: string
): Promise<void> {
  const { revision } = await readHead(connection, user);
  const marker = headers();
  marker.set(KV_OPERATION_HEADER, "DEL");
  marker.set(NATS_TTL_HEADER, ttl);
  await publishExpecting(connection, contextHeadKeySubject(user.sid, user.ctx), new Uint8Array(), {
    headers: marker,
    expect: { lastSubjectSequence: revision },
  });
  for (let tries = 0; (await readHead(connection, user)).revision !== 0; tries += 1) {
    if (tries === 400) throw new Error(`${user.sid}.${user.ctx}'s delete marker never expired`);
    await Bun.sleep(25);
  }
}

/**
 * Gives ENVOY_NOTIFICATIONS the source of the heads of epoch `epoch` from revision `revision` of
 * the bucket, in place of the one it has, as a restore attaches the next epoch's
 * (catchuptest's `AttachHeadSource`): the plan's consumer under that epoch's name and deliver
 * subject. The epoch stores `user`'s head again at a new sequence, which it returns once that
 * record of revision `revision` has landed.
 */
export async function relandHead(
  connection: NatsConnection,
  plan: CatchupPlan,
  epoch: number,
  user: NativeSessionUser,
  revision: number
): Promise<number> {
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  const { stream, consumer, target, source } = plan.head_source;
  const name = `envoy_context_heads_${epoch}`;
  const deliver = `envoy.context.heads.${epoch}`;
  const { config, state } = await jsm.streams.info(target);
  await jsm.consumers.add(stream, {
    ...consumer,
    durable_name: name,
    deliver_subject: deliver,
    opt_start_seq: revision,
  });
  await jsm.streams.update(target, {
    ...config,
    sources: [{ ...source, consumer: { name, deliver_subject: deliver } }],
  });
  return landed(connection, user, revision, state.last_seq);
}
