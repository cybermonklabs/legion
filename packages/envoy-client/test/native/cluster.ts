import {
  accessSync,
  constants,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import {
  AGENT_TOPIC_PREFIX,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  ROLE_TOPIC_PREFIX,
} from "@legion/contracts";
import {
  buildFanoutMarkerHeader,
  CATCHUP_RESPONSE_THRESHOLD_DEFAULT_MS,
  CATCHUP_SESSION_EXPORTS,
  ENVOY_CATCHUP_PREFIX,
  ENVOY_MAILBOX_FENCE_PREFIX,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITIONS_BUCKET,
  ENVOY_PRESENCE_BUCKET,
  ENVOY_ROLE_MAILBOX_PREFIX,
  ENVOY_ROLE_SERVICE_PREFIX,
  ENVOY_SESSION_LIVE_PREFIX,
  ENVOY_SESSION_MAILBOX_PREFIX,
  envoyLegacyPositionKey,
  type FanoutMarkerInput,
  isLegacySessionId,
  type NativeHeaders,
  nativePositionDirectGetSubject,
  nativePositionKeySubject,
  sessionLiveSubject,
  sessionReplyPrefix,
} from "@legion/contracts/envoy-native";
import { holdRefusedPort, type RefusedPort } from "@legion/test-fixtures/refused-port";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { timeLeft, until } from "@legion/test-fixtures/wait";
import {
  JetStreamApiCodes,
  JetStreamApiError,
  type JetStreamManager,
  type JetStreamPublishOptions,
  jetstream,
  jetstreamManager,
  type MsgRequest,
  type PubAck,
  PubHeaders,
  type StoredMsg,
} from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import {
  type ConnectionOptions,
  headers,
  type MsgHdrs,
  type NatsConnection,
  type Payload,
  RequestError,
} from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import type { Subprocess } from "bun";
import { randomId128 } from "../../src/native/ids";
import { connectedClients, docker, NATS_AUTH_TIMEOUT_SECONDS, reason } from "../nats-server";
import type { CatchupLayout, CatchupPlan, CatchupService, PlannedStream } from "./catchup-service";
import { REGISTRATION_STREAM_ID } from "./frame-builders";

/**
 * The real NATS cluster the native library's tests run on: three nats-server 2.15 servers in
 * one cluster, in the two-account layout of Envoy's native delivery (the parent design's "Accounts
 * and what a client accepts"). The store account has JetStream and holds ENVOY_MAILBOXES,
 * ENVOY_NOTIFICATIONS and the position and presence buckets, and the users of the stand-ins and
 * the test harness. The session account has JetStream disabled and holds one user for each
 * session context a test file declares, whose grant keeps it on its own subjects. Every request,
 * send and KV put of a session, and the direct get of a position key its grant names, crosses
 * into the store account through a same-name wildcard service import, and its live frames
 * through the stream import of `envoy.live.session.>`.
 *
 * Given the catch-up service (`NativeClusterOptions.catchup`, `catchup-service.ts`), the
 * store account also holds the service's two users, and its stores are the ones the service's
 * program plans (`catchuprig -plan`), made in the plan's order: the stand-ins' layout differs from
 * the service's, which reads each of its stores at its start. A file whose rows run on the
 * stand-ins gives no service and keeps that layout.
 *
 * A test file makes one cluster, at the scope that uses it, starts it in a `beforeAll` and stops
 * it in an `afterAll`, and closes every connection it opened before the stop: `clusterHooks` in
 * session-harness.ts registers both hooks and bounds each.
 *
 * Two ways to run it:
 * - Under Docker (a requires-docker Bazel target, which sets LEGION_E2E=1 and loads the image): one
 *   container whose shell starts the three servers on fixed ports inside it, each client and
 *   monitor port published on 127.0.0.1 on a port Docker takes from the kernel. The configuration
 *   goes in with `docker cp`, since the daemon resolves a bind mount's source on its own host, where
 *   a sandboxed test's TMPDIR is not.
 * - Natively, when LEGION_NATS_SERVER_BIN names a nats-server executable (an issue pod has one and
 *   no Docker): three processes under the test's temporary directory, each on ports it takes from
 *   the kernel and reports in its ports file, each ended by its own pid.
 */

const { LEGION_E2E, LEGION_NATS_SERVER_BIN } = process.env;

/** The nats-server the cluster runs natively, when the environment names one. */
const SERVER_BIN =
  LEGION_NATS_SERVER_BIN === undefined || LEGION_NATS_SERVER_BIN === ""
    ? undefined
    : LEGION_NATS_SERVER_BIN;

/**
 * Whether the native cluster's tests run: LEGION_E2E=1, as the package's other NATS rows are
 * gated, which runs the cluster under Docker, or LEGION_NATS_SERVER_BIN alone, which runs it from
 * that binary. A test file hands it to its `describe.skipIf`.
 */
export const nativeClusterEnabled = LEGION_E2E === "1" || SERVER_BIN !== undefined;

/** The part of a stop's deadline its removal keeps (the servers' ends, or the container's
 *  `docker rm`): the reads of the servers' clients end before it. */
const REMOVAL_MS = 15_000;

/**
 * The image the cluster runs under Docker: ghcr.io/cybermonklabs/legion/ci's copy of
 * nats:2.15.4-alpine (.github/ci-images.yaml, //bazel/images:ci_nats_2_15_4_alpine). The nats:2.10
 * copy `test/nats-server.ts` runs predates a per-message `Nats-TTL`, which every session copy
 * carries.
 */
const NATIVE_CLUSTER_IMAGE_DIGEST =
  "ghcr.io/cybermonklabs/legion/ci@sha256:fa092d225d8f01cf6a2e8dd0cb51f2dc9457a4cabc47996c18eb1c0bd79aa523";

/** The tag a requires-docker Bazel target's Docker holds the image under: a loaded tarball records
 *  no registry digest, so the digest would make that Docker pull, which it cannot. */
const NATIVE_CLUSTER_IMAGE_ENV = "LEGION_TEST_NATIVE_NATS_IMAGE";

/** The loaded tag, which must end in the first eight hex of the digest (bazel/images/tags.bzl),
 *  or the digest where nothing loaded the image. */
function nativeClusterImage(): string {
  const loaded = process.env[NATIVE_CLUSTER_IMAGE_ENV];
  if (!loaded) return NATIVE_CLUSTER_IMAGE_DIGEST;
  const digest = NATIVE_CLUSTER_IMAGE_DIGEST.slice(
    NATIVE_CLUSTER_IMAGE_DIGEST.lastIndexOf(":") + 1
  );
  const want = `-${digest.slice(0, 8)}`;
  if (!loaded.endsWith(want)) {
    throw new Error(
      `${NATIVE_CLUSTER_IMAGE_ENV} is ${loaded}, which does not end in ${want}: the target loads another image than ${NATIVE_CLUSTER_IMAGE_DIGEST}`
    );
  }
  return loaded;
}

/** The cluster's servers. */
const CLUSTER_SERVERS = 3;
const SERVER_INDEXES = [0, 1, 2] as const;

/**
 * The revisions the position bucket keeps of a key: a row's watch (`watchPosition`) is a consumer
 * of the bucket's stream, and with one revision a write that the next write replaces before the
 * consumer delivers it is gone from the stream, so the row never sees it. The library reads only a
 * key's latest revision and writes on the key's last sequence, so the history changes nothing it
 * does, and neither does it change what the catch-up service reads.
 */
const POSITION_HISTORY = 64;

/** The configuration the rig creates a bucket with. */
function bucketConfig(bucket: string): { replicas: number; history?: number } {
  return bucket === ENVOY_POSITIONS_BUCKET
    ? { replicas: CLUSTER_SERVERS, history: POSITION_HISTORY }
    : { replicas: CLUSTER_SERVERS };
}

/** Server `index`'s `server_name`, by which its routes and its connections name it. */
function serverName(index: number): string {
  return `n${index}`;
}

/** The cluster's name, which every server's cluster block names. */
const CLUSTER_NAME = "envoy-native";

/** The store account: JetStream, every stream and bucket, and the trusted services. */
const STORE_ACCOUNT = "STORE";
/** The session account: JetStream disabled, one user for each declared session context. */
const SESSION_ACCOUNT = "SESSION";

/**
 * The store account's users: the test harness, which stores copies and reads streams, and one for
 * each stand-in. Each may publish and subscribe anything in the store account; the boundary these
 * tests prove is the session account's.
 */
const STORE_USERS = ["harness", "catchup", "roles"] as const;
export type StoreUser = (typeof STORE_USERS)[number];

/** Envoy's notification stream (`bus.Stream`, packages/envoy/internal/bus/stream.go), which here
 *  captures the send subjects of the cluster's sessions alone. */
export const NOTIFICATIONS_STREAM = "ENVOY_NOTIFICATIONS";

/** The metadata key a stream's identity is kept under (`consumernames.StreamIdentityMetadataKey`,
 *  which `bus.StreamIDMetadataKey` names); the contracts declare none. */
export const STREAM_ID_METADATA_KEY = "envoy_stream_id";

/** The send subjects every session user may publish, each a service export of the store account
 *  and a subject ENVOY_NOTIFICATIONS captures: direct mail to an agent and mail to a role. */
const SENDS = [`${AGENT_TOPIC_PREFIX}>`, `${ROLE_TOPIC_PREFIX}>`] as const;

/** The CPU and memory of the container that runs the three servers: each holds a few small
 *  streams. */
const CONTAINER_CPUS = "1.5";
const CONTAINER_MEMORY = "768m";

/** The ports each server listens on inside the container, server `i` at the base plus `i`. */
const CONTAINER_CLIENT_PORT = 4222;
const CONTAINER_CLUSTER_PORT = 6222;
const CONTAINER_MONITOR_PORT = 8222;

/** A create's refusal that a cluster which has just elected its meta leader can still give, and
 *  that a later create does not: "no suitable peers for placement" while a peer the leader has
 *  not heard from yet counts as offline. */
const STARTING_REFUSAL =
  /temporarily unavailable|insufficient resources|no suitable peers|no responders|timeout/i;

/** nats-server's refusal of a write whose `Nats-Expected-Stream` names another stream
 *  (JSStreamNotMatchErr): the leader answers it before it stores anything. */
const STREAM_NOT_MATCH = 10060;

/** The part of a JetStream answer that names its refusal. */
interface JetStreamRefusal {
  readonly error?: { readonly err_code: number };
}

/** The part of a monitor's `/routez?subs=detail` answer that names the interest each route
 *  brought its server. */
interface Routez {
  readonly routes: readonly {
    readonly remote_name: string;
    readonly subscriptions_list_detail?: readonly { readonly sid: string }[];
  }[];
}

/** One session context the cluster has a user for. */
export interface NativeSessionUser {
  readonly sid: string;
  readonly ctx: string;
}

export interface NativeClusterOptions {
  /** The session contexts that get a user: the configuration is written once, at the start. */
  readonly sessions: readonly NativeSessionUser[];
  /** ENVOY_NOTIFICATIONS' `max_msg_size`, the source admission limit, in bytes: none unless
   *  given. */
  readonly notificationsMaxMsgSize?: number;
  /** The catch-up service, whose layout the cluster takes: none unless given. */
  readonly catchup?: CatchupService;
}

/**
 * A NATS cluster, not started. Each docker call and each wait of `start`, `restart` and `stop` is
 * bounded by the deadline its hook hands it (`natsHookDeadline`, a `performance.now()` reading).
 */
export interface NativeCluster {
  /** `docker` under Docker, `native` from LEGION_NATS_SERVER_BIN. */
  readonly mode: "docker" | "native";
  /** The container's name, which is also the name of the cluster's directory and every error's. */
  readonly name: string;
  /**
   * The three servers' client URLs, `nats://127.0.0.1:<port>`, server 0 first. They throw until
   * `start` has read them. A native `restart` gives its server a new port, so read them again
   * after one; under Docker they stay.
   */
  readonly urls: readonly string[];
  /** The session contexts the cluster has a user for. */
  readonly sessions: readonly NativeSessionUser[];
  /** The catch-up service the cluster was made with, which `clusterHooks` starts and stops. */
  readonly catchup: CatchupService | undefined;
  /**
   * Writes each server's configuration, starts the three servers, waits until each answers its
   * monitor's /healthz, and creates ENVOY_MAILBOXES (R3, a new identity), ENVOY_NOTIFICATIONS
   * and the position and presence buckets in the store account, or with a catch-up service the
   * stores of its plan and the presence bucket. It returns once each of them serves: a leader
   * elected, every replica current, writes routed from every server to the four the rig writes,
   * and the position bucket answering a direct get through the session account's import on every
   * server. A start that fails leaves what it got to for `stop`.
   */
  start(deadline: number): Promise<void>;
  /**
   * Closes the cluster's own connection, reads each server's clients (its monitor's /connz) until
   * none is left, then removes the container or ends each server by its pid, and removes the
   * cluster's files. It throws after that cleanup when a server still had a client: every client a
   * test opens is closed before the stop, as `test/nats-server.ts`'s stop requires.
   */
  stop(deadline: number): Promise<void>;
  /** The options of a store-account connection as `user`: every server, the user's password. */
  storeOptions(user: StoreUser): ConnectionOptions;
  /** A connection as `user` in the store account, with `options` laid over storeOptions. */
  connectStore(user: StoreUser, options?: ConnectionOptions): Promise<NatsConnection>;
  /**
   * The options of a session-account connection for a declared session context: every server,
   * its user's password and `inboxPrefix` set to `sessionReplyPrefix(sid, ctx)`, the context
   * inbox its grant names. It throws for a context the cluster was not made with.
   */
  sessionOptions(sid: string, ctx: string): ConnectionOptions;
  /** A connection as the session context's user, with `options` laid over sessionOptions. */
  connectSession(sid: string, ctx: string, options?: ConnectionOptions): Promise<NatsConnection>;
  /**
   * Stops server `index` (SIGTERM, then waits for it to end), starts it again on its own
   * JetStream store and waits until it answers /healthz. A client connected to it moves to
   * another server in its server list meanwhile.
   */
  restart(index: number, deadline: number): Promise<void>;
  /**
   * Deletes ENVOY_MAILBOXES and creates it again, as a restore that the stream's writers did not
   * see does: every copy is gone and the stream has a new identity, which it returns once the new
   * stream serves.
   */
  replaceMailboxes(): Promise<string>;
  /**
   * Deletes ENVOY_NOTIFICATIONS and creates it again under a new identity, as a restore does: every
   * registration record is gone. With a catch-up service, the stream's durable is made again and
   * the next epoch's head source attached, from the context records' first sequence, as a restore
   * attaches it (`catchuptest.AttachHeadSource`). It returns the new identity once the new stream
   * serves.
   */
  replaceNotifications(): Promise<string>;
  /**
   * Waits until every server but the one `connection` is on holds, on a route from that server,
   * the store account's interest in `subject`, which a subscription of `connection` to its live
   * subject makes through the session account's import of the live stream. A flush confirms a
   * subscription on its own server alone, and a server sends a message over a route only for
   * interest that route has brought it: until then, a message published on another server (a
   * copy ENVOY_MAILBOXES' leader republishes, a stand-in's frame) never reaches `connection`.
   */
  storeInterestRouted(connection: NatsConnection, subject: string): Promise<void>;
  /** Deletes the position bucket, as a store whose bucket no server serves yet, and returns once
   *  no server answers a position read: every position read and write then gets no responder. */
  removePositions(): Promise<void>;
  /** Creates the position bucket again and returns once it serves, as `start` does. */
  createPositions(): Promise<void>;
  /** ENVOY_MAILBOXES' identity as the catch-up service reads it, from the stream's metadata. */
  mailboxStreamId(): Promise<string>;
}

/**
 * Reserves the directory one test file's clusters keep their files in and returns its path: call
 * it once at the file's module scope, for the reason `useNatsServerDirectory` in
 * `test/nats-server.ts` gives (the `afterAll` that removes it then runs after the `describe`'s
 * stop, and a container mounts the configuration until then).
 */
export function useNativeClusterDirectory(): string {
  return temporaryDirectory("nats-native-cluster");
}

/** The milliseconds left before `deadline`, at least 1, for a call that takes a timeout. */
export function remaining(deadline: number): number {
  return Math.max(1, Math.ceil(deadline - performance.now()));
}

/**
 * The longest one attempt of a poll waits for its answer. A request can get no answer at all, not
 * even a no-responders status (a direct get sent right after its stream's delete was answered got
 * none for 43 s), so an attempt that waited until the poll's deadline would end the poll on one
 * lost request.
 */
const ATTEMPT_MS = 5_000;

/** The timeout of one attempt of a poll that ends at `deadline`. */
function attempt(deadline: number): number {
  return Math.min(remaining(deadline), ATTEMPT_MS);
}

/** A probe's failure that ends the poll at once rather than at its deadline. */
export class Abandoned extends Error {}

/**
 * The first value `probe` gives that is not undefined, asked every 100 ms until `deadline` (a
 * `performance.now()` reading). A probe that throws is asked again, and its error is the reason a
 * poll that runs out names; one that throws {@link Abandoned} ends the poll with that error.
 */
export async function poll<T>(
  what: string,
  deadline: number,
  probe: () => Promise<T | undefined> | T | undefined
): Promise<T> {
  let last = "";
  for (;;) {
    try {
      const value = await probe();
      if (value !== undefined) return value;
    } catch (error) {
      if (error instanceof Abandoned) throw error;
      last = reason(error);
    }
    if (performance.now() >= deadline) {
      throw new Error(`${what} had not happened when the time ran out${last ? `: ${last}` : ""}`);
    }
    await Bun.sleep(100);
  }
}

/** A KV put's subject: NATS's `$KV.<bucket>.<key>`. */
function kvSubject(bucket: string, key: string): string {
  return `$KV.${bucket}.${key}`;
}

/** The stream that holds KV bucket `bucket`: NATS's `KV_<bucket>`. */
export function kvStream(bucket: string): string {
  return `KV_${bucket}`;
}

/** A subject that `stream`, one the cluster creates, captures, for a write its readiness sends. */
function capturedSubject(stream: string): string {
  if (stream === ENVOY_MAILBOXES_STREAM) return `${ENVOY_MAILBOX_FENCE_PREFIX}readiness`;
  if (stream === NOTIFICATIONS_STREAM) return `${AGENT_TOPIC_PREFIX}readiness`;
  if (stream.startsWith("KV_")) return kvSubject(stream.slice("KV_".length), "readiness");
  throw new Error(`no readiness subject of stream ${stream}`);
}

/**
 * The direct get of one KV key's last entry: `$JS.API.DIRECT.GET.KV_<bucket>.$KV.<bucket>.<key>`,
 * the key in the subject, so a grant can name the keys it reads one by one.
 */
export function kvDirectGetSubject(bucket: string, key: string): string {
  return `$JS.API.DIRECT.GET.${kvStream(bucket)}.${kvSubject(bucket, key)}`;
}

/** Every direct get of the position bucket: the store account's export and the session
 *  account's same-name import. */
const POSITION_READS = kvDirectGetSubject(ENVOY_POSITIONS_BUCKET, ">");

/**
 * The position reads a session context's grant names: its own context's key and, for a session id
 * of the legacy length (`isLegacySessionId`), its session's legacy key, and no other key of the
 * bucket. A session id longer than the legacy bound has no legacy key. A follower may answer a
 * direct get, and a follower is never ahead of the stream's leader: an older position only hands
 * the host copies its durable record answers `already-applied`, and a write that rests on it is
 * refused at the leader.
 */
function positionReads(user: NativeSessionUser): string[] {
  return [
    nativePositionDirectGetSubject(user.sid, user.ctx),
    ...(isLegacySessionId(user.sid)
      ? [kvDirectGetSubject(ENVOY_POSITIONS_BUCKET, envoyLegacyPositionKey(user.sid))]
      : []),
  ];
}

/** ENVOY_MAILBOXES as a reader sees it at one read: its identity, from the stream's metadata, and
 *  its last sequence, read together from the stream's leader. */
export interface MailboxesState {
  readonly identity: string;
  readonly tail: number;
}

/** ENVOY_MAILBOXES' identity and tail through `jsm`; it throws for a stream with no identity. */
export async function mailboxesState(jsm: JetStreamManager): Promise<MailboxesState> {
  const { config, state } = await jsm.streams.info(ENVOY_MAILBOXES_STREAM);
  const identity = config.metadata?.[STREAM_ID_METADATA_KEY];
  if (identity === undefined) {
    throw new Error(`${ENVOY_MAILBOXES_STREAM} carries no ${STREAM_ID_METADATA_KEY}`);
  }
  return { identity, tail: state.last_seq };
}

/**
 * The messages `stream` holds on the subjects `filter` matches (wildcards allowed), in stream
 * order from sequence `from` through `through`, each read from the stream's leader: its message
 * get takes `next_by_subj` from a sequence, which nats.js's MsgRequest type leaves out, where a
 * direct get could be answered by a replica behind the leader.
 */
export async function readStream(
  jsm: JetStreamManager,
  stream: string,
  filter: string,
  from: number,
  through = Number.POSITIVE_INFINITY
): Promise<StoredMsg[]> {
  const items: StoredMsg[] = [];
  for (let seq = from; seq <= through; ) {
    const query = { seq, next_by_subj: filter } as unknown as MsgRequest;
    const item = await jsm.streams.getMessage(stream, query);
    if (item === null || item.seq > through) break;
    items.push(item);
    seq = item.seq + 1;
  }
  return items;
}

/** A header block for nats.js to send, from the contracts' entries. */
export function msgHeaders(entries: NativeHeaders): MsgHdrs {
  const block = headers();
  for (const [name, value] of entries) block.append(name, value);
  return block;
}

/** A fan-out marker for one mailbox: what `buildFanoutMarkerHeader` reads, less the mailbox
 *  stream's identity, read at the store, and the mailbox fence, which no test's writer holds. */
export type MarkerToStore = Omit<
  FanoutMarkerInput,
  "mailboxStreamId" | "fencePartition" | "fenceSeq"
>;

/**
 * Stores `marker` on its mailbox through `connection`, a store-account connection, as fan-out
 * writes one under ENVOY_MAILBOXES' identity now, and returns its sequence. The mailbox fence's
 * subject holds nothing, so the marker expects its last sequence 0, as the test copies do.
 */
export async function storeFanoutMarker(
  connection: NatsConnection,
  marker: MarkerToStore
): Promise<number> {
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  const { identity } = await mailboxesState(jsm);
  const header = buildFanoutMarkerHeader({
    ...marker,
    mailboxStreamId: identity,
    fencePartition: 0n,
    fenceSeq: 0n,
  });
  const ack = await publishFanout(connection, marker.mailboxSubject, new Uint8Array(), header);
  if (ack.duplicate) throw new Error(`the ${marker.kind} marker was answered as a duplicate`);
  return ack.seq;
}

/** The rig's fence writes in the order they were asked for: each starts once the one before it
 *  is acknowledged or refused. */
let fenceWrites: Promise<unknown> = Promise.resolve();

/**
 * Publishes a fan-out write, a copy or a marker whose `headers` make it conditional on the
 * mailbox fence's last sequence, through `connection`, a store-account connection, once every
 * fence write the process asked for before it is acknowledged or refused. Fan-out is one writer
 * per partition, and so is the rig: a test's copies and the catch-up stand-in's markers all go
 * through here, stored in the order they were asked for, and a write that meets the one before it
 * still being applied goes again (`publishExpecting`).
 */
export function publishFanout(
  connection: NatsConnection,
  subject: string,
  payload: Uint8Array,
  headers: NativeHeaders
): Promise<PubAck> {
  const write = fenceWrites.then(() =>
    publishExpecting(connection, subject, payload, { headers: msgHeaders(headers) })
  );
  fenceWrites = write.catch(() => undefined);
  return write;
}

/**
 * Publishes `payload` on `subject` through `connection` with `options`, which make the write
 * conditional on a subject's last sequence. A replicated stream's leader refuses such a write with
 * error 10164 while another write that names the same subject, as its own or in its expectation,
 * is proposed and not yet applied (nats-server v2.15.4 server/jetstream_batching.go 821-833), and
 * it acknowledges a write before it clears the write from those (server/stream.go 7619, then
 * server/jetstream_cluster.go 6288-6336): a write sent on another's acknowledgement, or beside
 * another writer's, can meet that refusal. The refused write stored nothing, so it goes again
 * until the leader answers otherwise, by the row's deadline (`until`); a refusal that names the
 * subject's last sequence (10071) throws, as every other refusal does.
 */
export async function publishExpecting(
  connection: NatsConnection,
  subject: string,
  payload: Payload,
  options: Partial<JetStreamPublishOptions>
): Promise<PubAck> {
  return until(`a write on ${subject} past every write of its subject being applied`, async () => {
    try {
      return await jetstream(connection).publish(subject, payload, options);
    } catch (error) {
      if (
        error instanceof JetStreamApiError &&
        error.code === JetStreamApiCodes.StreamWrongLastSequenceUnknown
      ) {
        return undefined;
      }
      throw error;
    }
  });
}

/** A copy of the plan's stream `name`. */
function plannedStream(plan: CatchupPlan, name: string): PlannedStream {
  const planned = plan.stores.find((entry) => entry.stream.name === name);
  if (planned === undefined) throw new Error(`the catch-up service's plan holds no stream ${name}`);
  return structuredClone(planned.stream);
}

/** ENVOY_MAILBOXES under `identity`: R3, every mailbox family, `Nats-TTL` allowed and no age
 *  limit, or the plan's stream where a plan is given; and the session mailboxes republished to
 *  their live subjects, the rig's live path, which the plan's stream leaves to fan-out. */
function mailboxesConfig(identity: string, plan: CatchupPlan | undefined): PlannedStream {
  return {
    ...(plan === undefined
      ? {
          name: ENVOY_MAILBOXES_STREAM,
          subjects: [
            `${ENVOY_SESSION_MAILBOX_PREFIX}>`,
            `${ENVOY_ROLE_MAILBOX_PREFIX}>`,
            `${ENVOY_MAILBOX_FENCE_PREFIX}>`,
          ],
          num_replicas: CLUSTER_SERVERS,
          allow_msg_ttl: true,
          max_age: 0,
        }
      : plannedStream(plan, ENVOY_MAILBOXES_STREAM)),
    republish: { src: `${ENVOY_SESSION_MAILBOX_PREFIX}>`, dest: `${ENVOY_SESSION_LIVE_PREFIX}>` },
    metadata: { [STREAM_ID_METADATA_KEY]: identity },
  };
}

/** ENVOY_NOTIFICATIONS under `identity`: R3 and the send subjects, or the plan's stream where a
 *  plan is given, with the send subjects it does not carry (role mail); and the source admission
 *  limit `maxMsgSize` when one is given. The catch-up stand-in's registrations name the first
 *  identity, REGISTRATION_STREAM_ID. */
function notificationsConfig(
  identity: string,
  maxMsgSize: number | undefined,
  plan: CatchupPlan | undefined
): PlannedStream {
  const base =
    plan === undefined
      ? { name: NOTIFICATIONS_STREAM, subjects: [...SENDS], num_replicas: CLUSTER_SERVERS }
      : plannedStream(plan, NOTIFICATIONS_STREAM);
  return {
    ...base,
    subjects: [...new Set([...base.subjects, ...SENDS])],
    ...(maxMsgSize === undefined ? {} : { max_msg_size: maxMsgSize }),
    metadata: { [STREAM_ID_METADATA_KEY]: identity },
  };
}

/** The plan's position bucket, keeping POSITION_HISTORY revisions of a key. */
function positionsConfig(plan: CatchupPlan): PlannedStream {
  return {
    ...plannedStream(plan, kvStream(ENVOY_POSITIONS_BUCKET)),
    max_msgs_per_subject: POSITION_HISTORY,
  };
}

/** The grant of a session context's user: its own catch-up and role requests, its own KV keys
 *  (its position's put, its position reads, its presence's puts) and the sends; its own live
 *  subject, its session's agent-stream control subject and its context inbox; and the answers to
 *  the requests it receives (the agent stream's controls). */
function sessionPermissions(user: NativeSessionUser) {
  const { sid, ctx } = user;
  return {
    publish: {
      allow: [
        `${ENVOY_CATCHUP_PREFIX}*.session.${sid}.${ctx}`,
        `${ENVOY_ROLE_SERVICE_PREFIX}*.session.${sid}.${ctx}`,
        nativePositionKeySubject(sid, ctx),
        ...positionReads(user),
        kvSubject(ENVOY_PRESENCE_BUCKET, `${sid}.*`),
        ...SENDS,
      ],
    },
    subscribe: {
      allow: [
        sessionLiveSubject(sid, ctx),
        agentStreamControlSubject(sid),
        `${sessionReplyPrefix(sid, ctx)}.>`,
      ],
    },
    allow_responses: true,
  };
}

interface Credentials {
  readonly user: string;
  readonly pass: string;
}

/** The accounts and authorization blocks every server of the cluster carries. The catch-up
 *  export's response threshold is the program's setting R at its default. A catch-up service's
 *  two users connect as natscred's CONNECT user of their kind with the token as the password, and
 *  the program's own auth callout admits each with the grant and the expiry the service's own
 *  cluster's callout gives it: the service takes a sending connection only from a user that
 *  expires, which no static user does. Every static user, the callout's service user among them,
 *  is in the callout's auth_users, so no server asks the callout about one. */
function accountsBlock(
  store: ReadonlyMap<StoreUser, Credentials>,
  sessions: ReadonlyMap<string, Credentials & NativeSessionUser>,
  catchup: CatchupLayout | undefined
): string {
  const calloutUsers = catchup === undefined ? [] : [{ nkey: catchup.plan.callout.service }];
  const catchupExports = CATCHUP_SESSION_EXPORTS.map((entry) => entry.subject);
  const otherServices = [
    `${ENVOY_ROLE_SERVICE_PREFIX}>`,
    kvSubject(ENVOY_POSITIONS_BUCKET, ">"),
    kvSubject(ENVOY_PRESENCE_BUCKET, ">"),
    POSITION_READS,
    ...SENDS,
  ];
  const liveStream = `${ENVOY_SESSION_LIVE_PREFIX}>`;
  const control = agentStreamControlSubject("*");
  const frames = agentStreamFramesSubject("*");
  // Every service import is a same-name wildcard import, `to` equal to the subject, never a
  // literal or a mapped one: a response aimed at a subject under a literal import is forwarded
  // into the exporting account as a request.
  const serviceImport = (account: string, subject: string) => ({
    service: { account, subject },
    to: subject,
  });
  const accounts = {
    [STORE_ACCOUNT]: {
      jetstream: "enabled",
      users: [
        ...[...store.values()].map(({ user, pass }) => ({ user, password: pass })),
        ...calloutUsers,
      ],
      exports: [
        ...catchupExports.map((subject) => ({
          service: subject,
          response_threshold: `${CATCHUP_RESPONSE_THRESHOLD_DEFAULT_MS}ms`,
        })),
        ...otherServices.map((subject) => ({ service: subject })),
        { stream: liveStream },
      ],
      // The agent stream crosses the other way: Dispatch, in the store account, asks a session's
      // control subject and reads its frames.
      imports: [
        serviceImport(SESSION_ACCOUNT, control),
        { stream: { account: SESSION_ACCOUNT, subject: frames } },
      ],
    },
    [SESSION_ACCOUNT]: {
      jetstream: "disabled",
      users: [...sessions.values()].map((session) => ({
        user: session.user,
        password: session.pass,
        permissions: sessionPermissions(session),
      })),
      exports: [{ service: control }, { stream: frames }],
      imports: [
        ...[...catchupExports, ...otherServices].map((subject) =>
          serviceImport(STORE_ACCOUNT, subject)
        ),
        { stream: { account: STORE_ACCOUNT, subject: liveStream } },
      ],
    },
  };
  const authorization =
    catchup === undefined
      ? { timeout: NATS_AUTH_TIMEOUT_SECONDS }
      : {
          timeout: NATS_AUTH_TIMEOUT_SECONDS,
          auth_callout: {
            issuer: catchup.plan.callout.issuer,
            account: STORE_ACCOUNT,
            auth_users: [
              ...[...store.values()].map(({ user }) => user),
              ...[...sessions.values()].map(({ user }) => user),
              catchup.plan.callout.service,
            ],
          },
        };
  return [
    `accounts: ${JSON.stringify(accounts, null, 2)}`,
    `authorization: ${JSON.stringify(authorization, null, 2)}`,
    "",
  ].join("\n");
}

/** Where one server listens and keeps its files, and the routes it dials. */
interface ServerLayout {
  readonly name: string;
  readonly listen: string;
  readonly http: string;
  readonly clusterListen: string;
  readonly routes: readonly string[];
  readonly storeDir: string;
  readonly logFile: string;
  readonly pidFile?: string;
  readonly portsDir?: string;
}

/** One server's configuration file: its own listeners and files, then the cluster's accounts and
 *  authorization (`accountsBlock`). */
function serverConfig(layout: ServerLayout, accounts: string): string {
  const q = JSON.stringify;
  return [
    `server_name: ${q(layout.name)}`,
    `listen: ${q(layout.listen)}`,
    `http: ${q(layout.http)}`,
    `log_file: ${q(layout.logFile)}`,
    ...(layout.pidFile === undefined ? [] : [`pid_file: ${q(layout.pidFile)}`]),
    ...(layout.portsDir === undefined ? [] : [`ports_file_dir: ${q(layout.portsDir)}`]),
    `jetstream { store_dir: ${q(layout.storeDir)}, max_memory_store: 64MB, max_file_store: 512MB }`,
    // no_advertise: a client dials the URLs the cluster gives it and learns no others, since a
    // server inside the container would advertise a port of the container's own.
    `cluster { name: ${q(CLUSTER_NAME)}, listen: ${q(layout.clusterListen)}, no_advertise: true, routes: ${q(layout.routes)} }`,
    accounts,
  ].join("\n");
}

/** `host:port` of a URL a ports file names (`nats://127.0.0.1:4222`, `http://127.0.0.1:8222`). */
function hostPort(url: string | undefined, what: string): string {
  const match = url === undefined ? null : /^[a-z-]+:\/\/([^/]+)/.exec(url);
  if (match?.[1] === undefined) throw new Error(`the ports file names no ${what}: ${url}`);
  return match[1];
}

/** One server's state: its addresses once read, and its process when it runs natively. */
interface Server {
  url?: string;
  monitor?: string;
  route?: string;
  child?: Subprocess;
  starts: number;
}

/**
 * A cluster of three servers, not started, with a user for each of `options.sessions`.
 * `directory` is the one the caller reserved with {@link useNativeClusterDirectory}; the cluster
 * keeps its files in a directory of its own there, which `stop` removes.
 */
export function nativeCluster(directory: string, options: NativeClusterOptions): NativeCluster {
  const mode = SERVER_BIN === undefined ? "docker" : "native";
  const name = `legion-nats-native-${crypto.randomUUID()}`;
  const root = join(directory, name);
  const store = new Map<StoreUser, Credentials>(
    STORE_USERS.map((user) => [user, { user, pass: randomId128() }])
  );
  const sessions = new Map<string, Credentials & NativeSessionUser>();
  for (const [index, session] of options.sessions.entries()) {
    // sessionLiveSubject refuses an id that is no session id or context id of the native path.
    const key = sessionLiveSubject(session.sid, session.ctx);
    if (sessions.has(key)) throw new Error(`session context ${key} is declared twice`);
    sessions.set(key, { ...session, user: `session-${index}`, pass: randomId128() });
  }
  // The service's layout is read at the start: Bun runs a describe body for a file it skips too,
  // and that body starts no program.
  let layout: CatchupLayout | undefined;
  let accounts = accountsBlock(store, sessions, undefined);
  const servers: Server[] = SERVER_INDEXES.map(() => ({ starts: 0 }));
  // The port the first native server's one route names, held bound and never listening (start).
  let seedRoute: RefusedPort | undefined;
  let containerRun = false;
  let admin: NatsConnection | undefined;
  /** The epoch of the head source ENVOY_NOTIFICATIONS has now: the plan's first at the start, and
   *  the next at each restore. */
  let headEpoch = 1;
  let started = false;
  let stopped = false;

  const label = (index: number) => `server ${index} of NATS cluster ${name}`;

  function checkIndex(index: number): void {
    if (!SERVER_INDEXES.includes(index as 0 | 1 | 2)) {
      throw new RangeError(`NATS cluster ${name} has no server ${index}`);
    }
  }

  function urls(): string[] {
    return servers.map((server, index) => {
      if (!started || server.url === undefined) throw new Error(`${label(index)} has not started`);
      return server.url;
    });
  }

  function storeOptions(user: StoreUser): ConnectionOptions {
    const credentials = store.get(user);
    if (credentials === undefined) throw new Error(`no store user ${user}`);
    return { servers: urls(), user, pass: credentials.pass, name: `native-${user}` };
  }

  function sessionOptions(sid: string, ctx: string): ConnectionOptions {
    const session = sessions.get(sessionLiveSubject(sid, ctx));
    if (session === undefined) {
      throw new Error(`NATS cluster ${name} has no user for session ${sid} context ${ctx}`);
    }
    return {
      servers: urls(),
      user: session.user,
      pass: session.pass,
      name: `native-session-${sid}`,
      inboxPrefix: sessionReplyPrefix(sid, ctx),
    };
  }

  /** The JetStream manager of the cluster's own connection, its calls bounded by `timeout`. */
  async function manager(timeout: number): Promise<JetStreamManager> {
    if (admin === undefined) throw new Error(`NATS cluster ${name} has not started`);
    return jetstreamManager(admin, { timeout: Math.max(1, Math.floor(timeout)), checkAPI: false });
  }

  /** The last lines of native server `index`'s log and of its stderr, for an error. */
  function tail(index: number): string {
    const dir = join(root, `n${index}`);
    const read = (file: string) => {
      try {
        return readFileSync(join(dir, file), "utf-8").trim().split("\n").slice(-5).join("\n");
      } catch {
        return "";
      }
    };
    const starts = servers[index]?.starts ?? 0;
    return [read("server.log"), read(`stderr-${starts}.log`)].filter((text) => text).join("\n");
  }

  /** Throws {@link Abandoned} once native server `index` has exited, which ends a wait on it. */
  function checkRunning(index: number): void {
    const child = servers[index]?.child;
    if (child !== undefined && child.exitCode !== null) {
      throw new Abandoned(`${label(index)} exited ${child.exitCode}: ${tail(index)}`);
    }
  }

  /** Waits until server `index` answers its monitor's /healthz, which needs a meta leader and
   *  every stream it holds current. A server that exited, or a container that stopped, ends the
   *  wait at once. */
  async function healthy(index: number, deadline: number): Promise<void> {
    const monitor = servers[index]?.monitor;
    if (monitor === undefined) throw new Error(`${label(index)} has no monitor address`);
    let polls = 0;
    await poll(`${label(index)} answering /healthz`, deadline, async () => {
      polls += 1;
      try {
        const response = await fetch(`http://${monitor}/healthz`, {
          signal: AbortSignal.timeout(remaining(deadline)),
        });
        if (response.ok) return true;
        throw new Error(`/healthz answered ${response.status}: ${await response.text()}`);
      } catch (error) {
        checkRunning(index);
        // A container's state is asked once a second, not at every poll.
        if (mode === "docker" && polls % 10 === 0) {
          const running = await docker(
            deadline,
            "the wait's",
            "inspect",
            "--format",
            "{{.State.Running}}",
            name
          ).catch((inspect: unknown) => ({ stdout: reason(inspect) }));
          if (running.stdout !== "true") {
            throw new Abandoned(`the container is not running (${running.stdout})`);
          }
        }
        throw error;
      }
    });
  }

  /** Waits until server `index` holds, on a route from server `from`, the store account's
   *  interest in `subject`. */
  async function holdsRoutedInterest(
    index: number,
    from: string,
    subject: string,
    deadline: number
  ): Promise<void> {
    const monitor = servers[index]?.monitor;
    if (monitor === undefined) throw new Error(`${label(index)} has no monitor address`);
    // A route's subscription names its account only in its sid, the arguments of the RS+ that
    // brought it: `R <account> <subject>`. The monitor's /subsz lists no route's subscription.
    const sid = ` ${STORE_ACCOUNT} ${subject}`;
    await poll(`${label(index)} learning ${from}'s interest in ${subject}`, deadline, async () => {
      const response = await fetch(`http://${monitor}/routez?subs=detail`, {
        signal: AbortSignal.timeout(remaining(deadline)),
      });
      if (!response.ok) {
        throw new Error(`/routez answered ${response.status}: ${await response.text()}`);
      }
      const { routes } = (await response.json()) as Routez;
      const held = routes.some(
        (route) =>
          route.remote_name === from &&
          route.subscriptions_list_detail?.some((sub) => sub.sid.endsWith(sid))
      );
      if (held) return true;
      throw new Error(`its routes from ${from} hold no ${STORE_ACCOUNT} interest in it`);
    });
  }

  /**
   * Starts native server `index` dialing `routes`, on ports it takes from the kernel, and reads
   * them from its ports file. Its store, log and ports file live under the cluster's directory.
   */
  async function startNative(index: number, routes: readonly string[], deadline: number) {
    const server = servers[index] as Server;
    const dir = join(root, `n${index}`);
    const portsDir = join(dir, "ports");
    mkdirSync(portsDir, { recursive: true });
    const config = join(dir, "server.conf");
    writeFileSync(
      config,
      serverConfig(
        {
          name: serverName(index),
          listen: "127.0.0.1:-1",
          http: "127.0.0.1:-1",
          clusterListen: "127.0.0.1:-1",
          routes,
          storeDir: join(dir, "jetstream"),
          logFile: join(dir, "server.log"),
          portsDir,
        },
        accounts
      ),
      { mode: 0o600 }
    );
    server.starts += 1;
    const child = Bun.spawn([SERVER_BIN as string, "-c", config], {
      stdin: "ignore",
      stdout: "ignore",
      // A configuration nats-server refuses is named here, before it opens its log file.
      stderr: Bun.file(join(dir, `stderr-${server.starts}.log`)),
    });
    server.child = child;
    const ports = await poll(`${label(index)} writing its ports file`, deadline, () => {
      checkRunning(index);
      const file = readdirSync(portsDir).find((entry) => entry.endsWith(`_${child.pid}.ports`));
      if (file === undefined) return undefined;
      // A ports file read while it is written does not parse yet: the poll reads it again.
      return JSON.parse(readFileSync(join(portsDir, file), "utf-8")) as {
        nats?: string[];
        monitoring?: string[];
        cluster?: string[];
      };
    });
    server.url = `nats://${hostPort(ports.nats?.[0], "client port")}`;
    server.monitor = hostPort(ports.monitoring?.[0], "monitor port");
    server.route = `nats-route://${hostPort(ports.cluster?.[0], "cluster port")}`;
  }

  /** Native server `index`'s end: SIGTERM to its pid, then SIGKILL once `deadline` passes. */
  async function endProcess(index: number, deadline: number): Promise<void> {
    const child = servers[index]?.child;
    if (child === undefined) return;
    if (child.exitCode === null && child.signalCode === null) child.kill("SIGTERM");
    const ended = await Promise.race([
      child.exited.then(() => true),
      Bun.sleep(remaining(deadline)).then(() => false),
    ]);
    if (!ended) {
      child.kill("SIGKILL");
      await child.exited;
    }
  }

  async function startDocker(deadline: number): Promise<void> {
    mkdirSync(root, { recursive: true });
    for (const index of SERVER_INDEXES) {
      writeFileSync(
        join(root, `n${index}.conf`),
        serverConfig(
          {
            name: serverName(index),
            listen: `0.0.0.0:${CONTAINER_CLIENT_PORT + index}`,
            http: `0.0.0.0:${CONTAINER_MONITOR_PORT + index}`,
            clusterListen: `127.0.0.1:${CONTAINER_CLUSTER_PORT + index}`,
            // Each names all three; a server drops the route to itself.
            routes: SERVER_INDEXES.map(
              (other) => `nats-route://127.0.0.1:${CONTAINER_CLUSTER_PORT + other}`
            ),
            storeDir: `/data/n${index}`,
            logFile: `/data/n${index}.log`,
            pidFile: `/data/n${index}.pid`,
          },
          accounts
        ),
        { mode: 0o644 }
      );
    }
    const publishPorts = SERVER_INDEXES.flatMap((index) => [
      "-p",
      `127.0.0.1::${CONTAINER_CLIENT_PORT + index}`,
      "-p",
      `127.0.0.1::${CONTAINER_MONITOR_PORT + index}`,
    ]);
    containerRun = true;
    await docker(
      deadline,
      "the start's",
      "create",
      // A container that dies on its own is gone with it, so the readiness wait ends at once.
      "--rm",
      "--name",
      name,
      "--cpus",
      CONTAINER_CPUS,
      "--memory",
      CONTAINER_MEMORY,
      ...publishPorts,
      "--entrypoint",
      "/bin/sh",
      nativeClusterImage(),
      "-c",
      // /data holds each server's store, log and pid file, and the image has no such directory: a
      // server whose log file cannot open exits at once. The shell waits on the three servers, so
      // the container lives while any of them does.
      "mkdir -p /data && for i in 0 1 2; do nats-server -c /etc/nats/n$i.conf & done; wait"
    ).catch((error: unknown) => {
      throw new Error(`NATS cluster ${name}: its docker create failed: ${reason(error)}`);
    });
    await docker(deadline, "the start's", "cp", `${root}/.`, `${name}:/etc/nats`).catch(
      (error: unknown) => {
        throw new Error(
          `NATS cluster ${name}: its docker cp of the configuration failed: ${reason(error)}`
        );
      }
    );
    await docker(deadline, "the start's", "start", name).catch((error: unknown) => {
      throw new Error(`NATS cluster ${name}: its docker start failed: ${reason(error)}`);
    });
    const published = async (index: number, inside: number) => {
      const { stdout } = await docker(deadline, "the start's", "port", name, `${inside}/tcp`).catch(
        (error: unknown) => {
          throw new Error(`${label(index)}: its docker port failed: ${reason(error)}`);
        }
      );
      return stdout.split("\n")[0] ?? "";
    };
    await Promise.all(
      SERVER_INDEXES.map(async (index) => {
        const server = servers[index] as Server;
        const [client, monitor] = await Promise.all([
          published(index, CONTAINER_CLIENT_PORT + index),
          published(index, CONTAINER_MONITOR_PORT + index),
        ]);
        server.url = `nats://${client}`;
        server.monitor = monitor;
      })
    );
  }

  /** A meta leader can temporarily lack placement peers during startup or stream replacement;
   *  permanent create refusals must still fail immediately. */
  function created<T>(what: string, deadline: number, create: () => Promise<T>): Promise<T> {
    return poll(`NATS cluster ${name} creating ${what}`, deadline, () =>
      create().catch((error: unknown) => {
        if (STARTING_REFUSAL.test(reason(error))) throw error;
        throw new Abandoned(`NATS cluster ${name} could not create ${what}: ${reason(error)}`);
      })
    );
  }

  async function createStreams(deadline: number): Promise<void> {
    const connection = await connect({
      ...storeOptions("harness"),
      name: "native-cluster",
      timeout: remaining(deadline),
    });
    admin = connection;
    const jsm = await manager(attempt(deadline));
    const kvm = new Kvm(jetstream(connection, { timeout: attempt(deadline) }));
    if (layout === undefined) {
      // The four creates are independent, and so are the four waits until each serves.
      await Promise.all([
        created(ENVOY_MAILBOXES_STREAM, deadline, () =>
          jsm.streams.add(mailboxesConfig(randomId128(), undefined))
        ),
        created(NOTIFICATIONS_STREAM, deadline, () =>
          jsm.streams.add(
            notificationsConfig(REGISTRATION_STREAM_ID, options.notificationsMaxMsgSize, undefined)
          )
        ),
        ...[ENVOY_POSITIONS_BUCKET, ENVOY_PRESENCE_BUCKET].map((bucket) =>
          created(bucket, deadline, () => kvm.create(bucket, bucketConfig(bucket)))
        ),
      ]);
    } else {
      await createPlanned(connection, layout.plan, deadline);
      await created(ENVOY_PRESENCE_BUCKET, deadline, () =>
        kvm.create(ENVOY_PRESENCE_BUCKET, bucketConfig(ENVOY_PRESENCE_BUCKET))
      );
    }
    await Promise.all(
      [
        ENVOY_MAILBOXES_STREAM,
        NOTIFICATIONS_STREAM,
        kvStream(ENVOY_POSITIONS_BUCKET),
        kvStream(ENVOY_PRESENCE_BUCKET),
      ].map((stream) => serving(stream, deadline))
    );
    await positionReads("served", deadline);
  }

  /**
   * Makes the plan's stores through `connection` as `catchuptest.CreateStores` makes them on the
   * service's own cluster: each stream in the plan's order, led before its consumers are made;
   * then atomic batches on the atomic stream; then the head source; then fan-out's readiness
   * entry, which the service's start check reads. The streams the rig writes take its overlays.
   */
  async function createPlanned(connection: NatsConnection, plan: CatchupPlan, deadline: number) {
    const jsm = await manager(remaining(deadline));
    const attempts = await manager(attempt(deadline));
    for (const { stream, consumers } of plan.stores) {
      const config =
        stream.name === ENVOY_MAILBOXES_STREAM
          ? mailboxesConfig(randomId128(), plan)
          : stream.name === NOTIFICATIONS_STREAM
            ? notificationsConfig(randomId128(), options.notificationsMaxMsgSize, plan)
            : stream.name === kvStream(ENVOY_POSITIONS_BUCKET)
              ? positionsConfig(plan)
              : stream;
      await created(config.name, deadline, () => attempts.streams.add(config));
      await led(config.name, deadline);
      for (const consumer of consumers) {
        await created(`${config.name}'s consumer ${consumer.durable_name}`, deadline, () =>
          attempts.consumers.add(config.name, consumer)
        );
      }
    }
    const atomic = await jsm.streams.info(plan.atomic_stream);
    await jsm.streams.update(plan.atomic_stream, { ...atomic.config, allow_atomic: true });
    await led(plan.atomic_stream, deadline);
    await attachHeadSource(plan, deadline);
    await jetstream(connection).publish(plan.fanout_key, JSON.stringify(plan.fanout));
  }

  /**
   * Makes epoch `epoch`'s head source consumer, from sequence `start` where given, unless it is
   * made already, and gives the target stream its source in place of any it had, as
   * `catchuptest.AttachHeadSource` does. The plan names its first epoch's consumer and deliver
   * subject; another epoch's take its number in their place (`catchuptest.HeadSourceConsumer`,
   * `HeadSourceDeliver`). An epoch's consumer has delivered every head before it, so a restored
   * stream bound to it again would get them back only once nats-server retries that source.
   */
  async function attachHeadSource(
    plan: CatchupPlan,
    deadline: number,
    epoch = 1,
    start?: number
  ): Promise<void> {
    const jsm = await manager(remaining(deadline));
    const attempts = await manager(attempt(deadline));
    const { stream, consumer, target, source } = plan.head_source;
    const ofEpoch = (planned: string | undefined) => (planned ?? "").replace(/\d+$/, String(epoch));
    const durable = ofEpoch(consumer.durable_name);
    const deliver = ofEpoch(consumer.deliver_subject);
    await created(`${stream}'s head source consumer ${durable}`, deadline, () =>
      attempts.consumers.add(stream, {
        ...consumer,
        durable_name: durable,
        deliver_subject: deliver,
        ...(start === undefined ? {} : { opt_start_seq: start }),
      })
    );
    const info = await jsm.streams.info(target);
    await jsm.streams.update(target, {
      ...info.config,
      sources: [{ ...source, consumer: { name: durable, deliver_subject: deliver } }],
    });
  }

  /** Waits until `stream`'s info names a leader and each of its other replicas current. */
  async function led(stream: string, deadline: number): Promise<void> {
    const jsm = await manager(attempt(deadline));
    await poll(`stream ${stream} of NATS cluster ${name} led`, deadline, async () => {
      const { cluster } = await jsm.streams.info(stream);
      const replicas = cluster?.replicas ?? [];
      if (cluster?.leader === undefined || cluster.leader === "") {
        throw new Error("it has elected no leader");
      }
      if (replicas.length !== CLUSTER_SERVERS - 1 || replicas.some((peer) => !peer.current)) {
        throw new Error(`its replicas are ${JSON.stringify(replicas)}`);
      }
      return true;
    });
  }

  /**
   * Waits until `stream` serves: it is led, and a write sent on each server reaches the leader.
   * Only a clustered stream's leader subscribes to its subjects, and a server learns that interest
   * over its route to the leader's server, so a leader the info names can still leave a writer on
   * another server with no responder for a while after a start, a create or a change of leader. A
   * stream a create has just made, or made again, answers a publish or a read with no responder
   * until then, which a slow host's cluster shows for a while (a CPU-capped container).
   */
  async function serving(stream: string, deadline: number): Promise<void> {
    await led(stream, deadline);
    for (const index of SERVER_INDEXES) await writesReachLeader(stream, index, deadline);
  }

  /**
   * Waits until a write on a subject `stream` captures, sent on server `index`, reaches the
   * stream's leader. The write expects a stream of another name, which the leader refuses before
   * it stores anything, so no stream a row reads gains an item.
   */
  async function writesReachLeader(stream: string, index: number, deadline: number) {
    const connection = await connect({
      ...storeOptions("harness"),
      servers: [urls()[index] as string],
      noRandomize: true,
      timeout: remaining(deadline),
      name: "native-write-readiness",
    });
    try {
      const block = headers();
      block.set(PubHeaders.ExpectedStreamHdr, `${stream}-readiness`);
      const subject = capturedSubject(stream);
      await poll(`${label(index)} reaching stream ${stream}'s leader`, deadline, async () => {
        const answer = await connection.request(subject, "", {
          headers: block,
          timeout: attempt(deadline),
        });
        if (answer.json<JetStreamRefusal>().error?.err_code === STREAM_NOT_MATCH) return true;
        throw new Abandoned(`the write to ${subject} was answered ${answer.string()}`);
      });
    } finally {
      await connection.close();
    }
  }

  /** Waits until a position read through the admin connection, and through the first session's
   *  import on each server, is answered as `state` names: `served`, a 404 for a key the bucket does
   *  not hold, or `gone`, no responders. A STORE read alone does not confirm that a session on
   *  another server can read through its import; its first unavailable answer would park a session
   *  whose injected clock is held. A stream delete is answered once the stream's leader removed its
   *  copy, and each other server answers reads from its own copy until it applies the removal. */
  async function positionReads(state: "served" | "gone", deadline: number): Promise<void> {
    const connection = admin;
    if (connection === undefined) throw new Error(`NATS cluster ${name} has not started`);
    const answering = state === "served" ? "answering" : "no longer answering";
    async function answersRead(connection: NatsConnection, subject: string, what: string) {
      await poll(what, deadline, async () => {
        let code: string;
        try {
          const answer = await connection.request(subject, "", { timeout: attempt(deadline) });
          if (state === "served" && answer.headers?.code === 404) return true;
          code = `${answer.headers?.code ?? "a value"}`;
        } catch (error) {
          if (state === "gone" && error instanceof RequestError && error.isNoResponders()) {
            return true;
          }
          throw error;
        }
        throw new Error(`a read of a key it does not hold answered ${code}`);
      });
    }
    await answersRead(
      connection,
      kvDirectGetSubject(ENVOY_POSITIONS_BUCKET, "readiness"),
      `the position bucket of NATS cluster ${name} ${answering} a read`
    );
    const user = options.sessions[0];
    if (user === undefined) return;
    for (const index of SERVER_INDEXES) {
      const session = await connect({
        ...sessionOptions(user.sid, user.ctx),
        servers: [urls()[index] as string],
        noRandomize: true,
        name: "native-position-readiness",
        timeout: remaining(deadline),
      });
      try {
        await answersRead(
          session,
          nativePositionDirectGetSubject(user.sid, user.ctx),
          `${label(index)} ${answering} an imported SESSION position read`
        );
      } finally {
        await session.close();
      }
    }
  }

  /** Creates the position bucket and waits until it serves. */
  async function createPositions(deadline: number): Promise<void> {
    const connection = admin;
    if (connection === undefined) throw new Error(`NATS cluster ${name} has not started`);
    const plan = layout?.plan;
    if (plan === undefined) {
      const kvm = new Kvm(jetstream(connection, { timeout: attempt(deadline) }));
      await created(ENVOY_POSITIONS_BUCKET, deadline, () =>
        kvm.create(ENVOY_POSITIONS_BUCKET, bucketConfig(ENVOY_POSITIONS_BUCKET))
      );
    } else {
      const jsm = await manager(attempt(deadline));
      await created(ENVOY_POSITIONS_BUCKET, deadline, () => jsm.streams.add(positionsConfig(plan)));
    }
    await serving(kvStream(ENVOY_POSITIONS_BUCKET), deadline);
    await positionReads("served", deadline);
  }

  return {
    mode,
    name,
    sessions: options.sessions,
    catchup: options.catchup,
    get urls() {
      return urls();
    },
    async start(deadline) {
      if (options.catchup !== undefined) {
        layout = await options.catchup.layout();
        accounts = accountsBlock(store, sessions, layout);
      }
      if (mode === "native") {
        const bin = SERVER_BIN as string;
        try {
          accessSync(bin, constants.X_OK);
        } catch (error) {
          throw new Error(
            `LEGION_NATS_SERVER_BIN names ${bin}, which is no executable: ${reason(error)}`
          );
        }
        // nats-server refuses to start a JetStream cluster member that names no route, and the
        // first server cannot name the others' ports before they take them from the kernel. So
        // it names a port held bound and never listening, whose dial is refused for the
        // cluster's life, and the mesh forms from the routes the later servers dial.
        seedRoute = holdRefusedPort();
        for (const index of SERVER_INDEXES) {
          const routes =
            index === 0
              ? [`nats-route://127.0.0.1:${seedRoute.port}`]
              : servers.slice(0, index).map((server) => server.route as string);
          await startNative(index, routes, deadline).catch((error: unknown) => {
            throw new Error(`${label(index)} did not start: ${reason(error)}`);
          });
        }
      } else {
        await startDocker(deadline);
      }
      started = true;
      await Promise.all(SERVER_INDEXES.map((index) => healthy(index, deadline)));
      await createStreams(deadline);
    },
    async stop(deadline) {
      if (stopped) return;
      stopped = true;
      await admin?.close().catch(() => {});
      admin = undefined;
      // The reads end before the removal's own bound, and the removal runs whatever they gave.
      const window = AbortSignal.timeout(
        Math.max(1, Math.ceil(deadline - REMOVAL_MS - performance.now()))
      );
      const reads = await Promise.all(
        servers.map((server, index) =>
          server.monitor === undefined
            ? Promise.resolve<string[] | Error>([])
            : connectedClients(server.monitor, window).catch(
                (error: unknown) =>
                  new Error(`${label(index)}: its clients could not be read: ${reason(error)}`)
              )
        )
      );
      for (const server of servers) server.monitor = undefined;
      try {
        if (mode === "native") {
          await Promise.all(SERVER_INDEXES.map((index) => endProcess(index, deadline)));
        } else if (containerRun) {
          // With -v, the container's anonymous volumes go too; with -f, a container `--rm`
          // already removed is no error.
          await docker(deadline, "the removal's", "rm", "-f", "-v", name).catch(
            (error: unknown) => {
              throw new Error(`NATS cluster ${name}: its docker rm failed: ${reason(error)}`);
            }
          );
        }
      } finally {
        seedRoute?.release();
        rmSync(root, { recursive: true, force: true });
      }
      const errors = reads.filter((read): read is Error => read instanceof Error);
      if (errors.length > 0) throw new Error(errors.map((error) => error.message).join("; "));
      const clients = reads.flatMap((read, index) =>
        Array.isArray(read) ? read.map((client) => `${client} on server ${index}`) : []
      );
      if (clients.length > 0) {
        throw new Error(
          `NATS cluster ${name} still had ${clients.length} client(s) connected when its test stopped it (${clients.join(", ")}): ` +
            "a client left open keeps dialing its servers' addresses after they are gone, where another test's server can listen; " +
            "close every client before stopping its cluster"
        );
      }
    },
    storeOptions,
    connectStore: (user, extra = {}) => connect({ ...storeOptions(user), ...extra }),
    sessionOptions,
    connectSession: (sid, ctx, extra = {}) => connect({ ...sessionOptions(sid, ctx), ...extra }),
    async restart(index, deadline) {
      checkIndex(index);
      if (mode === "native") {
        await endProcess(index, deadline);
        const others = servers.flatMap((server, other) =>
          other !== index && server.route !== undefined ? [server.route] : []
        );
        await startNative(index, others, deadline);
      } else {
        const exec = (...args: string[]) =>
          docker(deadline, "the restart's", "exec", ...args).catch((error: unknown) => {
            throw new Error(`${label(index)} did not restart: ${reason(error)}`);
          });
        const pid = (await exec(name, "cat", `/data/n${index}.pid`)).stdout;
        if (!/^[1-9][0-9]*$/.test(pid)) throw new Error(`${label(index)}'s pid file holds ${pid}`);
        await exec(name, "kill", pid);
        await exec(name, "sh", "-c", `while kill -0 ${pid} 2>/dev/null; do sleep 0.1; done`);
        await exec("-d", name, "nats-server", "-c", `/etc/nats/n${index}.conf`);
      }
      await healthy(index, deadline);
    },
    async replaceMailboxes() {
      const deadline = performance.now() + timeLeft();
      const jsm = await manager(remaining(deadline));
      await jsm.streams.delete(ENVOY_MAILBOXES_STREAM);
      const identity = randomId128();
      await created(ENVOY_MAILBOXES_STREAM, deadline, () =>
        jsm.streams.add(mailboxesConfig(identity, layout?.plan))
      );
      await serving(ENVOY_MAILBOXES_STREAM, deadline);
      return identity;
    },
    async replaceNotifications() {
      const deadline = performance.now() + timeLeft();
      const jsm = await manager(remaining(deadline));
      await jsm.streams.delete(NOTIFICATIONS_STREAM);
      const identity = randomId128();
      const plan = layout?.plan;
      await created(NOTIFICATIONS_STREAM, deadline, () =>
        jsm.streams.add(notificationsConfig(identity, options.notificationsMaxMsgSize, plan))
      );
      await serving(NOTIFICATIONS_STREAM, deadline);
      if (plan !== undefined) {
        // The service reads its durable of the stream, and the context heads the source brings.
        const planned = plan.stores.find((entry) => entry.stream.name === NOTIFICATIONS_STREAM);
        for (const consumer of planned?.consumers ?? []) {
          await created(
            `${NOTIFICATIONS_STREAM}'s consumer ${consumer.durable_name}`,
            deadline,
            () => jsm.consumers.add(NOTIFICATIONS_STREAM, consumer)
          );
        }
        headEpoch += 1;
        await attachHeadSource(plan, deadline, headEpoch, 1);
      }
      return identity;
    },
    async storeInterestRouted(connection, subject) {
      const from = connection.info?.server_name;
      if (from === undefined) {
        throw new Error(`a connection to NATS cluster ${name} names no server`);
      }
      const deadline = performance.now() + timeLeft();
      await Promise.all(
        SERVER_INDEXES.filter((index) => serverName(index) !== from).map((index) =>
          holdsRoutedInterest(index, from, subject, deadline)
        )
      );
    },
    async removePositions() {
      const jsm = await manager(timeLeft());
      await jsm.streams.delete(kvStream(ENVOY_POSITIONS_BUCKET));
      await positionReads("gone", performance.now() + timeLeft());
    },
    async createPositions() {
      await createPositions(performance.now() + timeLeft());
    },
    async mailboxStreamId() {
      return (await mailboxesState(await manager(timeLeft()))).identity;
    },
  };
}
