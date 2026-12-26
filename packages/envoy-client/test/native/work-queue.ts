import {
  type CatchupQueuedRequest,
  decodeCatchup,
  encodeCatchup,
  formatNatsTimeStamp,
} from "@legion/contracts/envoy-native";
import { until } from "@legion/test-fixtures/wait";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { randomId128 } from "../../src/native/ids";
import type { CatchupPlan } from "./catchup-service";
import type { NativeSessionUser } from "./cluster";

/**
 * The catch-up service's work queue (the plan's `queue_subjects`), as the rows on the service
 * reach it through NATS, each through a store-account connection: its durable, which every
 * replica pulls from, paused and resumed, and a context's subject of it held by a request no
 * replica takes, as the service's own live tests write queued requests into it. The service's
 * endpoint stores each catch-up read of a context, its own or an inherited one, on that context's
 * subject, which holds one request, and answers a read whose store the held subject refuses
 * `unavailable` with its one-second retry (`unavailable-retries.ts` moves a session's clock past
 * it).
 */

/** The queue's stream and its durable, from the plan. */
function queueOf(plan: CatchupPlan): { readonly stream: string; readonly durable: string } {
  const store = plan.stores.find((each) => each.stream.subjects.includes(plan.queue_subjects));
  const durable = store?.consumers[0]?.durable_name;
  if (store === undefined || durable === undefined) {
    throw new Error(`the plan holds no stream with a durable on ${plan.queue_subjects}`);
  }
  return { stream: store.stream.name, durable };
}

/** `user`'s context's subject of the queue. */
function queueSubject(plan: CatchupPlan, user: NativeSessionUser): string {
  return plan.queue_subjects.replace(/\*\.\*$/, `${user.sid}.${user.ctx}`);
}

/** A paused durable of the queue. */
export interface PausedQueue {
  /** Resumes the durable: the replicas take its requests again. */
  resume(): Promise<void>;
}

/** How long a pause lasts unless the row resumes it first: longer than any row. */
const PAUSE_MS = 60 * 60 * 1000;

/**
 * Pauses the queue's durable until `resume`, so no replica takes a request stored on it
 * meanwhile, and a request stored there stays its context's outstanding one. The pause and the
 * resume each return once the durable's own leader reports the change: the meta leader answers
 * either once it proposes it, before that leader applies it.
 */
export async function pauseQueue(
  connection: NatsConnection,
  plan: CatchupPlan
): Promise<PausedQueue> {
  const { stream, durable } = queueOf(plan);
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  await jsm.consumers.pause(stream, durable, new Date(Date.now() + PAUSE_MS));
  await until(
    `${stream}'s ${durable} paused`,
    async () => (await jsm.consumers.info(stream, durable)).paused === true
  );
  return {
    async resume() {
      await jsm.consumers.resume(stream, durable);
      await until(
        `${stream}'s ${durable} resumed`,
        async () => (await jsm.consumers.info(stream, durable)).paused !== true
      );
    },
  };
}

/** A context subject of the queue that a request no replica takes holds. */
export interface HeldQueueSubject {
  /** Deletes the request that holds the subject, then resumes the durable. */
  release(): Promise<void>;
}

/**
 * Holds `user`'s context's subject of the queue: pauses the durable and stores there a catch-up
 * read of the context's own, as the endpoint stores one, so the context has a read outstanding
 * that no replica runs.
 */
export async function holdQueueSubject(
  connection: NatsConnection,
  plan: CatchupPlan,
  user: NativeSessionUser
): Promise<HeldQueueSubject> {
  const paused = await pauseQueue(connection, plan);
  const { stream } = queueOf(plan);
  const ack = await jetstream(connection).publish(
    queueSubject(plan, user),
    encodeCatchup("CatchupQueuedRequest", {
      session_id: user.sid,
      context_id: user.ctx,
      request: { request_id: randomId128(), mailbox_seq: 0 },
      reply_subject: `_R_.${randomId128()}`,
      received_at: formatNatsTimeStamp(BigInt(Date.now()) * 1_000_000n),
    })
  );
  return {
    async release() {
      const jsm = await jetstreamManager(connection, { checkAPI: false });
      await jsm.streams.deleteMessage(stream, ack.seq);
      await paused.resume();
    },
  };
}

/** The request `user`'s context's subject of the queue holds now, undefined while it holds
 *  none. */
export async function queuedRequest(
  connection: NatsConnection,
  plan: CatchupPlan,
  user: NativeSessionUser
): Promise<CatchupQueuedRequest | undefined> {
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  const stored = await jsm.streams
    .getMessage(queueOf(plan).stream, { last_by_subj: queueSubject(plan, user) })
    .catch(() => null);
  return stored === null ? undefined : decodeCatchup("CatchupQueuedRequest", stored.data);
}
