import { afterAll, beforeAll } from "bun:test";
import {
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  agentSubject,
  type Envelope,
} from "@legion/contracts";
import {
  buildFanoutCopyHeader,
  decodeEnvoyNativePosition,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITIONS_BUCKET,
  type EnvoyNativePosition,
  envoyNativePositionKey,
  FRAME_HEADER,
  formatMailboxPredecessor,
  formatNatsTimeStamp,
  MAILBOX_PREDECESSOR_HEADER,
  type MailboxPredecessor,
  msgIdPublicationId,
  NATS_MSG_ID_HEADER,
  NATS_SEQUENCE_HEADER,
  type NativeHeaders,
  publicationDigest,
  sessionLiveSubject,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { type NativePeriods, nativePeriods } from "../../src/native/clock";
import type { RolePageBound } from "../../src/native/frame-acceptance";
import type { NativeHost } from "../../src/native/host";
import { cryptoRandomBytes, type RandomBytes, randomId128 } from "../../src/native/ids";
import type { PositionEvent } from "../../src/native/positions";
import type { NativePresenceMetadata } from "../../src/native/presence";
import type { ClaimedRole } from "../../src/native/roles";
import {
  type AgentStreamControl,
  type NativeSession,
  type NativeSessionOptions,
  startNativeSession,
} from "../../src/native/session";
import type { NatsDialPlan } from "../../src/nats-connection";
import { natsHookDeadline } from "../nats-server";
import {
  type NativeCluster,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  publishFanout,
  readStream,
  type StoreUser,
} from "./cluster";
import type { DrivenClock } from "./driven-clock";
import { REGISTRATION_STREAM } from "./frame-builders";
import { serveRetries } from "./unavailable-retries";

/** The bound of each hook `clusterHooks` registers: the native commands' Bun `--timeout`
 *  (package.json's test:native, BUILD.bazel's native parts), which bounds a hook that names none. */
const CLUSTER_HOOK_MS = 45_000;

/** Where each row's driven clock starts, milliseconds since the Unix epoch. */
export const START_MS = 1_800_000_000_000;

/** Where the catch-up stand-in's own clock stands in a file that reads the times it returns: far
 *  from START_MS, so no time a session or its host reads passes for one the service returned. */
export const CATCHUP_START_MS = 1_700_000_000_000;

/** What a cluster file opens once its cluster serves, and ends before its connections close. */
export interface ClusterHooks {
  /** Opens what the file holds for its whole run, through `store`: a store-account connection as
   *  `user`, made within the start hook's bound and closed by the teardown. */
  ready(store: (user: StoreUser) => Promise<NatsConnection>): Promise<void>;
  /** Ends what the file holds before its connections close: its sessions and its stand-ins. */
  close(): Promise<void>;
}

/**
 * Registers the cluster's start and stop in the `describe` that calls it, each hook bounded by
 * CLUSTER_HOOK_MS: a `beforeAll` that starts `cluster`, then its catch-up service where it has one
 * (`catchup-service.ts`), and runs `hooks.ready`; and an `afterAll` that runs `hooks.close`, stops
 * the catch-up service, closes every connection of the list it returns and stops the cluster,
 * whose stop fails while a client is still connected, the service's own among them. Each store
 * connection `ready` opens is in that list, and a row adds each connection of its own.
 */
export function clusterHooks(cluster: NativeCluster, hooks: ClusterHooks): NatsConnection[] {
  const open: NatsConnection[] = [];
  beforeAll(async () => {
    const deadline = natsHookDeadline(CLUSTER_HOOK_MS);
    await cluster.start(deadline);
    await cluster.catchup?.start(cluster, deadline);
    await hooks.ready(async (user) => {
      const connection = await cluster.connectStore(user, {
        timeout: Math.max(1, deadline - performance.now()),
      });
      open.push(connection);
      return connection;
    });
  });
  afterAll(async () => {
    const deadline = natsHookDeadline(CLUSTER_HOOK_MS);
    await hooks.close();
    try {
      await cluster.catchup?.stop(deadline);
    } finally {
      await Promise.all(open.map((connection) => connection.close().catch(() => {})));
      await cluster.stop(deadline);
    }
  });
  return open;
}

/** How many requests of the sessions on `clock` wait for their answers. */
export function requestsWaiting(clock: DrivenClock, periods: NativePeriods): number {
  const waits = new Set([periods.requestTimeoutMs, periods.catchupAnswerWaitMs]);
  return clock.pending().filter((timer) => waits.has(timer.ms)).length;
}

/**
 * Waits until no request of the sessions on `clock` waits for its answer, or no more than the
 * `owed` a row keeps unanswered: every catch-up request, position and presence write and position
 * read is answered, so a move of `clock` fires no request's wait and no late answer is counted as
 * one to no pending request. A row moves a session's clock by a period of its own (a heartbeat, an
 * hour) only after this, unless it means a request's wait to fire.
 */
export async function requestsAnswered(
  clock: DrivenClock,
  periods: NativePeriods,
  owed = 0
): Promise<void> {
  await until("every request on the clock answered", () => requestsWaiting(clock, periods) <= owed);
}

/**
 * Replaces `cluster`'s ENVOY_MAILBOXES once `requestsAnswered`, and returns the new identity. The
 * catch-up service holds a read whose stream goes away until its own request_time has passed, 40 s
 * of real time, and answers the context's later reads `unavailable` meanwhile.
 */
export async function replaceMailboxesSettled(
  cluster: NativeCluster,
  clock: DrivenClock,
  periods: NativePeriods,
  owed = 0
): Promise<string> {
  await requestsAnswered(clock, periods, owed);
  return cluster.replaceMailboxes();
}

/**
 * What the native session's tests share: the token answer every session of a file presents, the
 * context each session id gets from it, copies stored as fan-out stores them, the position record
 * read back from the store account, and a session started on the cluster with a driven clock.
 */

/** The project every copy and token names. */
export const PROJECT = "INFRA";

/** The token answer of every test session: a writable token of the named scope over one project
 *  that may do more than approve, so the scope predicate (`scopePermits`), which the catch-up
 *  service applies to each copy it reads from a context's own mailbox, permits that project's
 *  copies and direct mail. */
export const TOKEN: TokenAnswer = {
  admission_profile: "native",
  admission_profile_version: "1",
  scope: "named",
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

/** The ordered role read's page and reserve of every test session, which its live buffer, 64
 *  frames and 1 MiB, holds together. */
export const ROLE_PAGE: RolePageBound = {
  frames: 48,
  bytes: 3 << 18,
  reserve: { frames: 16, bytes: 1 << 18 },
};

/** A source stream identity every stored copy names unless a case gives another. */
export const SOURCE_STREAM = "s".repeat(32);

export interface StoredCopy {
  readonly seq: number;
  /** The mailbox's sequence before it: its `Nats-Last-Sequence` on the republish. */
  readonly previous: number;
  readonly digest: string;
  readonly envelope: Uint8Array;
  /** The headers it was stored with, from which a service builds its frames. */
  readonly headers: NativeHeaders;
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
  /** The copy's source stream identity: SOURCE_STREAM unless given, as a restored source stream
   *  gives another. */
  readonly sourceStreamId?: string;
  readonly sourceSeq?: bigint;
  /** The copy's body: `copyEnvelope` of its origin subject and label unless given. */
  readonly envelope?: Uint8Array;
  /** The record its `Envoy-Mailbox-Predecessor` names, as fan-out writes it on a copy after a
   *  marker of the mailbox; none unless given. */
  readonly predecessor?: MailboxPredecessor;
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
    sourceStreamId: options.sourceStreamId ?? SOURCE_STREAM,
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
  return {
    headers:
      options.predecessor === undefined
        ? headers
        : [...headers, [MAILBOX_PREDECESSOR_HEADER, formatMailboxPredecessor(options.predecessor)]],
    digest: publicationDigest("sender-session", publicationId, originSubject),
  };
}

/**
 * The body of a copy the rig stores: a one-line message on `topic` (neither `payload` nor
 * `payload_ref`) whose summary is `label`, an envelope `EnvelopeSchema` takes, so a session hands
 * the copy to its host. The same topic and label give the same bytes.
 */
export function copyEnvelope(topic: string, label: string): Uint8Array {
  const envelope: Envelope = {
    event_id: `evt-${label}`,
    source: "agent",
    source_event_id: `src-${label}`,
    topic,
    dedupe_key: `rig.${label}`,
    issued_at: START_MS,
    payload_summary: label,
    trace_id: `trace-${label}`,
  };
  return new TextEncoder().encode(JSON.stringify(envelope));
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
    options.envelope ??
    copyEnvelope(options.originSubject ?? agentSubject(PROJECT, user.sid), options.label);
  const { headers, digest } = await copyHeaders(cluster, user, options);
  const ack = await publishFanout(harness, mailbox, envelope, headers);
  if (ack.duplicate) throw new Error(`copy ${options.label} was answered as a duplicate`);
  return { seq: ack.seq, previous: last?.seq ?? 0, digest, envelope, headers };
}

/** A copy stored at a time whose every fractional digit counts (`storeCopyToTheNanosecond`), the
 *  options it was stored with, and that time as the stream's leader holds it. */
export interface NanosecondCopy {
  readonly copy: StoredCopy;
  readonly options: CopyOptions;
  readonly storedAt: string;
}

/**
 * Stores `options`' copy on `user`'s mailbox as `storeCopy` does, at a stored time whose ninth
 * fractional digit is not zero, so that no value rounded short of a nanosecond names it: a copy
 * stored at another time is deleted and stored again, the same publication under a new retry
 * nonce. ENVOY_MAILBOXES republishes nothing meanwhile, so no reader sees a copy deleted after;
 * a running session reads the copy only through catch-up, as after a lost republish.
 */
export async function storeCopyToTheNanosecond(
  cluster: NativeCluster,
  harness: NatsConnection,
  user: NativeSessionUser,
  options: CopyOptions
): Promise<NanosecondCopy> {
  const jsm = await jetstreamManager(harness, { checkAPI: false });
  const { republish } = (await jsm.streams.info(ENVOY_MAILBOXES_STREAM)).config;
  await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish: undefined });
  try {
    const publicationId = options.publicationId ?? randomId128();
    for (let attempt = 0; attempt < 40; attempt += 1) {
      // A clock that steps by 10 ns keeps one ninth digit for a few hundred milliseconds.
      if (attempt > 0) await Bun.sleep(50);
      const stored = { ...options, publicationId, nonce: randomId128() };
      const copy = await storeCopy(cluster, harness, user, stored);
      const storedAt = await copyStoredAt(harness, copy.seq);
      if (/\.\d{8}[1-9]Z$/.test(storedAt)) return { copy, options: stored, storedAt };
      await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, copy.seq);
    }
  } finally {
    await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish });
  }
  throw new Error(`copy ${options.label} found no stored time with a ninth fractional digit`);
}

/** The time ENVOY_MAILBOXES stored its message at `seq`, as the server writes it in the frame's
 *  Nats-Time-Stamp: RFC 3339 to the nanosecond, with no trailing zero. */
export async function copyStoredAt(harness: NatsConnection, seq: number): Promise<string> {
  const jsm = await jetstreamManager(harness, { checkAPI: false });
  const stored = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { seq });
  if (stored === null) throw new Error(`ENVOY_MAILBOXES holds no message at ${seq}`);
  return stored.timestamp;
}

/** The `Envoy-Mailbox-Predecessor` fan-out writes for the message at `seq` of ENVOY_MAILBOXES:
 *  its sequence and the time it was stored. */
export async function storedPredecessor(
  harness: NatsConnection,
  seq: number
): Promise<MailboxPredecessor> {
  const jsm = await jetstreamManager(harness, { checkAPI: false });
  const stored = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { seq });
  if (stored === null) throw new Error(`ENVOY_MAILBOXES holds no message at ${seq}`);
  return { seq: BigInt(seq), unixMs: BigInt(stored.time.getTime()) };
}

/** The position record of `user`'s context as the store account reads it now, and its
 *  revision. */
export async function readPosition(
  harness: NatsConnection,
  user: NativeSessionUser
): Promise<{ readonly position: EnvoyNativePosition; readonly revision: number } | undefined> {
  const kv = await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET);
  const entry = await kv.get(envoyNativePositionKey(user.sid, user.ctx));
  if (entry === null || entry.operation !== "PUT") return undefined;
  return { position: decodeEnvoyNativePosition(entry.string()), revision: entry.revision };
}

/** The position record the store account holds for `user`, once `ready` holds of it. */
export function positionWhen(
  harness: NatsConnection,
  user: NativeSessionUser,
  what: string,
  ready: (position: EnvoyNativePosition) => boolean
): Promise<EnvoyNativePosition> {
  return until(what, async () => {
    const read = await readPosition(harness, user);
    return read !== undefined && ready(read.position) ? read.position : undefined;
  });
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
  const kv = await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET);
  const watch = await kv.watch({ key: envoyNativePositionKey(user.sid, user.ctx) });
  const writes: EnvoyNativePosition[] = [];
  void (async () => {
    for await (const entry of watch) {
      if (entry.operation === "PUT") writes.push(decodeEnvoyNativePosition(entry.string()));
    }
  })();
  return { writes, stop: () => watch.stop() };
}

/**
 * The registration event a keeper takes from a register answer of the registration record at
 * `registrationSeq`, under mailbox identity `mailboxStreamId` and the rig's identity of
 * ENVOY_NOTIFICATIONS (`REGISTRATION_STREAM`), with first watermark `accounted_seq` 0 and no time
 * unless `accounted` gives one, for a row that drives a keeper itself.
 */
export function registrationEvent(
  mailboxStreamId: string,
  registrationSeq: number,
  accounted: { readonly accounted_seq: number; readonly accounted_at?: string } = {
    accounted_seq: 0,
  }
): Extract<PositionEvent, { readonly type: "registration" }> {
  return {
    type: "registration",
    answer: {
      commit: {
        change: randomId128(),
        seq: registrationSeq,
        registration_seq: registrationSeq,
        registration_stream: REGISTRATION_STREAM,
        watermark: { seq: 0, at: formatNatsTimeStamp(BigInt(START_MS) * 1_000_000n) },
      },
      mailbox_stream_id: mailboxStreamId,
      ...accounted,
    },
  };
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
  const items = await readStream(jsm, NOTIFICATIONS_STREAM, subject, 1);
  return items.map((item) => ({
    seq: item.seq,
    msgId: item.header?.get(NATS_MSG_ID_HEADER) || undefined,
    data: item.data,
  }));
}

export interface SessionStart {
  readonly cluster: NativeCluster;
  readonly user: NativeSessionUser;
  readonly clock: DrivenClock;
  readonly host: NativeHost;
  /** The host whose records hold the session id's minting, which the start makes where they hold
   *  none, as the host that started the session did: `host` itself where it mints, unless given;
   *  none for `false`, a session whose minting no host holds. */
  readonly minter?: Minter | false;
  readonly periods?: NativePeriods;
  /** Each agent-stream control the session accepts. */
  readonly controls?: AgentStreamControl[];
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
  readonly roles?: readonly ClaimedRole[];
  /** The session's random source: the platform's cryptographic one unless given. */
  readonly random?: RandomBytes;
}

/** A host that records the session ids it minted (`HostStandIn`). */
export interface Minter {
  mint(session: string): void;
}

/** Whether `host` records the session ids it minted. */
function isMinter(host: NativeHost): host is NativeHost & Minter {
  return typeof (host as Partial<Minter>).mint === "function";
}

/** The options `startSession` starts `user`'s session with: the cluster, the driven clock and
 *  `start.token`, TOKEN unless given. The connection options are the ones a host gives: the
 *  servers and the context's credentials, with no inbox prefix, which the library sets itself. */
export function sessionOptions(start: SessionStart): NativeSessionOptions {
  const { cluster, user } = start;
  const token = start.token ?? TOKEN;
  if (tokenAnswerContextId(token, user.sid) !== user.ctx) {
    throw new Error(`session ${user.sid} is declared with a context its token does not give it`);
  }
  const minter = start.minter ?? (isMinter(start.host) ? start.host : false);
  if (minter !== false) minter.mint(user.sid);
  if (cluster.catchup !== undefined) serveRetries(cluster.catchup, user, start.clock);
  const { inboxPrefix: _inboxPrefix, ...connection } = cluster.sessionOptions(user.sid, user.ctx);
  return {
    session: user.sid,
    tokenAnswer: token,
    connection: {
      ...connection,
      ...(start.servers === undefined ? {} : { servers: [...start.servers], noRandomize: true }),
    },
    host: start.host,
    ...(start.connect === undefined ? {} : { connect: start.connect }),
    ...(start.dialPlan === undefined ? {} : { dialPlan: start.dialPlan }),
    clock: start.clock,
    periods: start.periods ?? nativePeriods(),
    random: start.random ?? cryptoRandomBytes,
    liveBuffer: { frames: 64, bytes: 1 << 20 },
    rolePage: ROLE_PAGE,
    presence: start.presence ?? PRESENCE,
    onAgentStreamControl: (control) => {
      start.controls?.push(control);
    },
    ...(start.roles === undefined ? {} : { roles: start.roles }),
  };
}

/** Starts `user`'s session on the cluster with the driven clock and `start.token`, TOKEN unless
 *  given. */
export function startSession(start: SessionStart): Promise<NativeSession> {
  return startNativeSession(sessionOptions(start));
}

/**
 * Waits until session `sid` has taken every message sent to it before a `watch` that `harness`
 * sends now: the control subject's message comes after them on the session's one connection, and
 * `controls` holds each control the session took.
 */
export async function fence(
  harness: NatsConnection,
  sid: string,
  controls: readonly AgentStreamControl[]
): Promise<void> {
  const before = controls.length;
  harness.publish(
    agentStreamControlSubject(sid),
    JSON.stringify({ v: AGENT_STREAM_PROTOCOL, type: "watch" })
  );
  await until("the fence's watch", () => controls.length > before);
}

/**
 * The URL of the server `connection` is on. A session that dials it alone confirms its
 * subscriptions there before its start resolves, so a control `connection` publishes from then on
 * reaches it. Through another server it can be lost: core NATS drops a message that server has no
 * interest for yet, and the session's interest reaches it later. Envoy's relay sends its watch again
 * at every re-arm, which repairs that loss outside a test.
 */
export function serverOf(connection: NatsConnection): string {
  return `nats://${connection.getServer()}`;
}

/** A message an observer's live subject received: the stream sequence it names
 *  (`Nats-Sequence`, which a republish and a service frame both carry) and a service frame's kind
 *  (`Envoy-Frame`), which a republish has none of. */
export interface ObservedMessage {
  readonly seq: number | undefined;
  readonly frame: string | undefined;
}

/** A connection of `user`'s session account user, added to `open` for the teardown, that holds
 *  each message its live subject receives from the return on, whichever server the message is
 *  published on: ENVOY_MAILBOXES' leader republishes a copy, and a stand-in sends a frame, from a
 *  server of its own (`NativeCluster.storeInterestRouted`). A frame of a read the session asked
 *  before the call can still come after it, so a row waits for the messages it means by their
 *  sequences (`observedEach`), never for a count. */
export async function observe(
  cluster: NativeCluster,
  open: NatsConnection[],
  user: NativeSessionUser
): Promise<ObservedMessage[]> {
  const connection = await cluster.connectSession(user.sid, user.ctx);
  open.push(connection);
  const seen: ObservedMessage[] = [];
  const live = sessionLiveSubject(user.sid, user.ctx);
  connection.subscribe(live, {
    callback: (error, message) => {
      if (error !== null) return;
      const seq = message.headers?.get(NATS_SEQUENCE_HEADER);
      seen.push({
        seq: seq ? Number(seq) : undefined,
        frame: message.headers?.get(FRAME_HEADER) || undefined,
      });
    },
  });
  await settled("the observer's subscription", connection.flush());
  await cluster.storeInterestRouted(connection, live);
  return seen;
}

/** Whether `seen` holds, for each of `seqs`, a message naming it: its republish, or with `frame` a
 *  service frame of that kind (`catchup`, `role`). */
export function observedEach(
  seen: readonly ObservedMessage[],
  seqs: readonly number[],
  frame?: string
): boolean {
  return seqs.every((seq) =>
    seen.some((message) => message.seq === seq && message.frame === frame)
  );
}
