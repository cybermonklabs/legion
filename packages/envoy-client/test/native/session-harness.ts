import {
  agentSubject,
  buildFanoutCopyHeader,
  decodeEnvoyNativePosition,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITIONS_BUCKET,
  type Envelope,
  type EnvoyNativePosition,
  envoyNativePositionKey,
  formatNatsTimeStamp,
  formatSequence,
  msgIdPublicationId,
  NATS_LAST_SEQUENCE_HEADER,
  NATS_MSG_ID_HEADER,
  NATS_SEQUENCE_HEADER,
  NATS_STREAM_HEADER,
  NATS_SUBJECT_HEADER,
  NATS_TIME_STAMP_HEADER,
  type NativeHeaders,
  publicationDigest,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts";
import { until } from "@legion/test-fixtures/wait";
import { jetstream, jetstreamManager, type MsgRequest } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { type NativePeriods, nativePeriods } from "../../src/native/clock";
import type { NativeHost } from "../../src/native/host";
import { cryptoRandomBytes, type RandomBytes, randomId128 } from "../../src/native/ids";
import type { NativePresenceMetadata } from "../../src/native/presence";
import type { SenderBudget } from "../../src/native/publish";
import type { NativeRoleReads } from "../../src/native/roles";
import {
  type AgentStreamControl,
  type NativeSession,
  type NativeSessionOptions,
  startNativeSession,
} from "../../src/native/session";
import type { NatsDialPlan } from "../../src/nats-connection";
import {
  type NativeCluster,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  publishFanout,
} from "./cluster";
import type { DrivenClock } from "./driven-clock";

/**
 * Waits until no request of the sessions on `clock` waits for its answer: every catch-up request,
 * position and presence write and position read is answered, so a move of `clock` fires no
 * request's wait and no late answer is counted as one to no pending request. A row moves a
 * session's clock by a period of its own (a heartbeat, an hour) only after this, unless it means
 * a request's wait to fire.
 */
export async function requestsAnswered(clock: DrivenClock, periods: NativePeriods): Promise<void> {
  const waits = new Set([periods.requestTimeoutMs, periods.catchupAnswerWaitMs]);
  await until(
    "every request on the clock answered",
    () => !clock.pending().some((timer) => waits.has(timer.ms))
  );
}

/**
 * What the native session's tests share: the token answer every session of a file presents, the
 * context each session id gets from it, copies stored as fan-out stores them, the position record
 * read back from the store account, and a session started on the cluster with a driven clock.
 */

/** The project every copy and token names. */
export const PROJECT = "INFRA";

/** The token answer of every test session: a session-scoped, writable token of one project that
 *  may do more than approve. */
export const TOKEN: TokenAnswer = {
  admission_profile: "native",
  admission_profile_version: "1",
  scope: "session",
  read_only: false,
  approve_only: false,
  projects: [PROJECT],
};

/** Session `sid`'s context under TOKEN, as the cluster declares its user. */
export function sessionUser(sid: string): NativeSessionUser {
  return { sid, ctx: tokenAnswerContextId(TOKEN, sid) };
}

/** The presence every test session writes. */
export const PRESENCE: NativePresenceMetadata = {
  clientInstanceId: "instance-1",
  plugin: "@legion/pi-envoy",
  plugin_version: "1.0.0",
  machine_id: "machine-1",
  host: "host-1",
  dir: "/work",
  title: "a native session test",
  capabilities: [],
};

/** A source stream identity every stored copy names unless a case gives another. */
export const SOURCE_STREAM = "s".repeat(32);

export interface StoredCopy {
  readonly seq: number;
  /** The mailbox's sequence before it: its `Nats-Last-Sequence` on the republish. */
  readonly previous: number;
  readonly digest: string;
  readonly envelope: Uint8Array;
}

export interface CopyOptions {
  readonly label: string;
  /** The copy's `Envoy-Origin-Subject`: the session's direct mail subject unless given. */
  readonly originSubject?: string;
  readonly originProject?: string;
  /** The publication id, which with the sender and origin subject makes the digest: a new one
   *  unless given, so a retry passes the same one again. */
  readonly publicationId?: string;
  /** A retry's nonce, so the same publication is stored again under a new message id. */
  readonly nonce?: string;
  readonly sourceSeq?: bigint;
  readonly envelope?: Uint8Array;
}

/** The headers fan-out writes on a copy of `options` for `user`'s mailbox, and its digest. */
export async function copyHeaders(
  cluster: NativeCluster,
  user: NativeSessionUser,
  options: CopyOptions
): Promise<{ readonly headers: NativeHeaders; readonly digest: string }> {
  const originSubject = options.originSubject ?? agentSubject(PROJECT, user.sid);
  const publicationId = msgIdPublicationId(options.publicationId ?? randomId128());
  const headers = buildFanoutCopyHeader({
    sourceSubject: originSubject,
    sourceStreamId: SOURCE_STREAM,
    sourceSeq: options.sourceSeq ?? 1n,
    sessionContexts: [user.ctx],
    contextCap: 2,
    sender: "sender-session",
    publicationId,
    originProject: options.originProject ?? PROJECT,
    mailboxSubject: sessionMailboxSubject(user.sid, user.ctx),
    mailboxStreamId: await cluster.mailboxStreamId(),
    // The mailbox fence's subject holds nothing, so its last sequence is 0.
    fencePartition: 0n,
    fenceSeq: 0n,
    ...(options.nonce === undefined ? {} : { nonce: options.nonce }),
  });
  return { headers, digest: publicationDigest("sender-session", publicationId, originSubject) };
}

/** Stores a session copy on `user`'s mailbox as fan-out does. */
export async function storeCopy(
  cluster: NativeCluster,
  harness: NatsConnection,
  user: NativeSessionUser,
  options: CopyOptions
): Promise<StoredCopy> {
  const mailbox = sessionMailboxSubject(user.sid, user.ctx);
  const jsm = await jetstreamManager(harness, { checkAPI: false });
  const last = await jsm.streams
    .getMessage(ENVOY_MAILBOXES_STREAM, { last_by_subj: mailbox })
    .catch(() => null);
  const envelope =
    options.envelope ?? new TextEncoder().encode(JSON.stringify({ label: options.label }));
  const { headers, digest } = await copyHeaders(cluster, user, options);
  const ack = await publishFanout(harness, mailbox, envelope, headers);
  if (ack.duplicate) throw new Error(`copy ${options.label} was answered as a duplicate`);
  return { seq: ack.seq, previous: last?.seq ?? 0, digest, envelope };
}

/** The frame NATS would republish of a copy stored with `stored` at `seq` after `last` on
 *  `mailbox`, its `Nats-Stream` naming `stream`. */
export function republishedHeaders(
  stored: NativeHeaders,
  place: {
    readonly mailbox: string;
    readonly seq: bigint;
    readonly last: bigint;
    readonly stream?: string;
  }
): NativeHeaders {
  return [
    ...stored,
    [NATS_STREAM_HEADER, place.stream ?? ENVOY_MAILBOXES_STREAM],
    [NATS_SUBJECT_HEADER, place.mailbox],
    [NATS_SEQUENCE_HEADER, formatSequence(place.seq)],
    [NATS_TIME_STAMP_HEADER, formatNatsTimeStamp(1_800_000_000_000_000_000n + place.seq)],
    [NATS_LAST_SEQUENCE_HEADER, formatSequence(place.last)],
  ];
}

/** The position record of `user`'s context as the store account reads it now, and its
 *  revision. */
export async function readPosition(
  harness: NatsConnection,
  user: NativeSessionUser
): Promise<{ readonly position: EnvoyNativePosition; readonly revision: number } | undefined> {
  const kv = await new Kvm(jetstream(harness)).open(ENVOY_POSITIONS_BUCKET);
  const entry = await kv.get(envoyNativePositionKey(user.sid, user.ctx));
  if (entry === null || entry.operation !== "PUT") return undefined;
  return { position: decodeEnvoyNativePosition(entry.string()), revision: entry.revision };
}

/** The writes of `user`'s position a watch of its key reads from the call on, in order, the
 *  record the key holds at the call first; `stop` ends the watch. */
export interface PositionWatch {
  readonly writes: readonly EnvoyNativePosition[];
  stop(): void;
}

/** Watches `user`'s position key: a row reads each write a session made, which a read of the key
 *  misses once a later write replaced it. */
export async function watchPosition(
  harness: NatsConnection,
  user: NativeSessionUser
): Promise<PositionWatch> {
  const kv = await new Kvm(jetstream(harness)).open(ENVOY_POSITIONS_BUCKET);
  const watch = await kv.watch({ key: envoyNativePositionKey(user.sid, user.ctx) });
  const writes: EnvoyNativePosition[] = [];
  void (async () => {
    for await (const entry of watch) {
      if (entry.operation === "PUT") writes.push(decodeEnvoyNativePosition(entry.string()));
    }
  })();
  return { writes, stop: () => watch.stop() };
}

/** A send's body: the JSON of an envelope on `topic`, an agent's that names `sender` unless
 *  `fields` say otherwise (a field set to undefined is left out). */
export function envelopeBody(
  topic: string,
  sender: string,
  fields: Partial<Envelope> = {}
): Uint8Array {
  const envelope: Envelope = {
    event_id: randomId128(),
    source: "agent",
    source_event_id: randomId128(),
    source_session: sender,
    topic,
    dedupe_key: `agent.${sender}.${randomId128()}`,
    issued_at: 1_800_000_000_000,
    payload_summary: "a native send",
    trace_id: randomId128(),
    sender: { session_id: sender },
    ...fields,
  };
  return new TextEncoder().encode(JSON.stringify(envelope));
}

/** One message ENVOY_NOTIFICATIONS holds: its sequence, its `Nats-Msg-Id` and its body. */
export interface StoredNotification {
  readonly seq: number;
  readonly msgId: string | undefined;
  readonly data: Uint8Array;
}

/** The messages ENVOY_NOTIFICATIONS holds on `subject`, in stream order, each read from the
 *  stream's leader. */
export async function notificationsOn(
  harness: NatsConnection,
  subject: string
): Promise<StoredNotification[]> {
  const jsm = await jetstreamManager(harness, { checkAPI: false });
  const stored: StoredNotification[] = [];
  for (let seq = 1; ; ) {
    // The leader's message get takes `next_by_subj` from `seq`, which nats.js's MsgRequest type
    // leaves out (`catchup-stand-in.ts` reads ENVOY_MAILBOXES the same way).
    const query = { seq, next_by_subj: subject } as unknown as MsgRequest;
    const item = await jsm.streams.getMessage(NOTIFICATIONS_STREAM, query);
    if (item === null) return stored;
    stored.push({
      seq: item.seq,
      msgId: item.header?.get(NATS_MSG_ID_HEADER) || undefined,
      data: item.data,
    });
    seq = item.seq + 1;
  }
}

export interface SessionStart {
  readonly cluster: NativeCluster;
  readonly user: NativeSessionUser;
  readonly clock: DrivenClock;
  readonly host: NativeHost;
  readonly periods?: NativePeriods;
  readonly liveBuffer?: { readonly frames: number; readonly bytes: number };
  /** Each agent-stream control the session accepts. */
  readonly controls?: AgentStreamControl[];
  readonly onControl?: (control: AgentStreamControl) => void;
  /** The servers the session dials, in this order: every server of the cluster, in a random
   *  order, unless given. */
  readonly servers?: readonly string[];
  readonly presence?: NativePresenceMetadata;
  /** How the session opens its connection: nats.js's node transport unless given. */
  readonly connect?: (options: ConnectionOptions) => Promise<NatsConnection>;
  /** How a failed dial is dialed again: the package's NATS_DIAL_PLAN unless given. */
  readonly dialPlan?: NatsDialPlan;
  /** The token answer the session presents: TOKEN unless given. */
  readonly token?: TokenAnswer;
  /** The role reads the session calls for a role it holds: none answered unless given. */
  readonly roleReads?: NativeRoleReads;
  /** Whether the deployment sets a sender rate: `unrated` unless given. */
  readonly senderBudget?: SenderBudget;
  /** The session's random source: the platform's cryptographic one unless given. */
  readonly random?: RandomBytes;
}

/** Role reads that answer nothing, for a session that holds no role. */
export const UNANSWERED_ROLE_READS: NativeRoleReads = {
  catchup: async () => ({ type: "lost" }),
  committedPosition: async () => ({ type: "lost" }),
};

/** The options `startSession` starts `user`'s session with: the cluster, the driven clock and
 *  `start.token`, TOKEN unless given. */
export function sessionOptions(start: SessionStart): NativeSessionOptions {
  const { cluster, user } = start;
  const token = start.token ?? TOKEN;
  if (tokenAnswerContextId(token, user.sid) !== user.ctx) {
    throw new Error(`session ${user.sid} is declared with a context its token does not give it`);
  }
  return {
    session: user.sid,
    tokenAnswer: token,
    connection: {
      ...cluster.sessionOptions(user.sid, user.ctx),
      ...(start.servers === undefined ? {} : { servers: [...start.servers], noRandomize: true }),
    },
    host: start.host,
    ...(start.connect === undefined ? {} : { connect: start.connect }),
    ...(start.dialPlan === undefined ? {} : { dialPlan: start.dialPlan }),
    clock: start.clock,
    periods: start.periods ?? nativePeriods(),
    random: start.random ?? cryptoRandomBytes,
    liveBuffer: start.liveBuffer ?? { frames: 64, bytes: 1 << 20 },
    presence: start.presence ?? PRESENCE,
    onAgentStreamControl: (control) => {
      start.controls?.push(control);
      start.onControl?.(control);
    },
    roleReads: start.roleReads ?? UNANSWERED_ROLE_READS,
    senderBudget: start.senderBudget ?? "unrated",
  };
}

/** Starts `user`'s session on the cluster with the driven clock and `start.token`, TOKEN unless
 *  given. */
export function startSession(start: SessionStart): Promise<NativeSession> {
  return startNativeSession(sessionOptions(start));
}
