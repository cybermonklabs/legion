import { mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  type CatchupRegisterResult,
  decodeCatchup,
  ENVOY_CATCHUP_PREFIX,
  NATS_MSG_ID_HEADER,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import {
  type ConsumerConfig,
  jetstreamManager,
  type StreamConfig,
  type StreamSource,
} from "@nats-io/jetstream";
import type { Msg, NatsConnection } from "@nats-io/nats-core";
import type { BunFile, Server, Subprocess } from "bun";
import { randomId128 } from "../../src/native/ids";
import { reason } from "../nats-server";
import {
  Abandoned,
  type NativeCluster,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  poll,
  remaining,
  storeFanoutMarker,
} from "./cluster";
import { registrationMarkerSource } from "./frame-builders";

/**
 * The catch-up service (packages/envoy/internal/catchup) on the native cluster, for the rows the stand-in
 * (`catchup-stand-in.ts`) does not count for: the service's own code, started by the test-only
 * program `catchuprig` (packages/envoy/internal/catchup/catchuptest/cmd/catchuprig) through
 * `catchup.New` and `Start`, with catchuptest's two data readers, which a row fills through the
 * program's control routes (`histories`, `chains`).
 *
 * The program renders the plan the cluster is laid out by (`catchuprig -plan`): the keys of the auth
 * callout through which the program admits the service's two store-account users, with the grants
 * and expiries the service's own live tests' callout gives them, its stores, the head source and
 * fan-out's readiness entry, each as those tests make them, so `nativeCluster` given the service
 * (`NativeClusterOptions.catchup`) makes the same. `clusterHooks` starts the service once the
 * cluster serves and stops it before the cluster stops, whose stop refuses the service's
 * connections as clients left open.
 *
 * No fan-out runs on the cluster, so the rig stores each committed registration's marker in its
 * context's mailbox as fan-out does (`CatchupServiceOptions.markRegistrations`, on unless turned
 * off), and its observer records each session request with the service's answer and each store on
 * the work queue.
 *
 * Under Bazel the program is the runfile `LEGION_TEST_CATCHUP_RIG` names; elsewhere
 * `LEGION_CATCHUP_RIG_BIN` names it, built in a tree that holds the service with
 * `go build -tags natslive -o <path> ./internal/catchup/catchuptest/cmd/catchuprig` in
 * packages/envoy.
 */

/** The program's drain limit: the least the service takes beside its default request_time of 40 s,
 *  request_time + 5 s. The stop waits it and STOP_MARGIN_MS for the program's exit. */
const DRAIN_LIMIT_MS = 45_000;
const STOP_MARGIN_MS = 5_000;

/** How long the token lives: natscred plans its renewal from the token's `exp`, and a day outlasts
 *  any file's run. */
const TOKEN_LIFE_SECONDS = 24 * 60 * 60;

/** Every session request that crosses the session account's import, as the store account sees
 *  it. */
const SESSION_REQUESTS = `${ENVOY_CATCHUP_PREFIX}*.session.*.*`;

/** Every answer to a request that crossed an import, in the exporting account
 *  (`catchupImportReplies` in packages/envoy/internal/testnats). */
const IMPORT_REPLIES = "_R_.>";

/** A stream of the plan, in the form JetStream's API takes it. */
export type PlannedStream = Partial<StreamConfig> & { name: string; subjects: string[] };

/** What `catchuprig -plan` prints (its `plan` in plan.go). */
export interface CatchupPlan {
  /** The auth callout's keys (`calloutKeys` in plan.go): the cluster holds `service` as a static
   *  user and names `issuer` in its auth_callout, and the program takes both seeds. */
  readonly callout: {
    readonly service: string;
    readonly issuer: string;
    readonly service_seed: string;
    readonly issuer_seed: string;
  };
  readonly stores: readonly {
    readonly stream: PlannedStream;
    readonly consumers: readonly Partial<ConsumerConfig>[];
  }[];
  readonly atomic_stream: string;
  readonly head_source: {
    readonly stream: string;
    readonly consumer: Partial<ConsumerConfig>;
    readonly target: string;
    readonly source: StreamSource;
  };
  readonly fanout_key: string;
  readonly fanout: unknown;
  readonly dispatch_healthz: unknown;
  readonly queue_subjects: string;
  readonly identity: string;
  readonly context_cap: number;
  readonly settings: {
    readonly urls: string;
    readonly identity: string;
    readonly token_file: string;
    readonly context_cap: string;
    readonly dispatch_health_url: string;
    readonly drain_limit: string;
    readonly callout_service_seed: string;
    readonly callout_issuer_seed: string;
  };
  readonly endpoints: readonly string[];
  readonly stored_reads: readonly string[];
}

/** The plan, and the token the service's two users present as their password. */
export interface CatchupLayout {
  readonly plan: CatchupPlan;
  readonly token: string;
}

/** An admission profile, in the control routes' form: Go's field names, since `catchup.Profile`
 *  carries no JSON tags; so do the types below. */
export interface ControlProfile {
  readonly Name: string;
  readonly Version: string;
}

export interface ControlTransition {
  readonly Target: ControlProfile;
  readonly Reason: string;
  readonly Place: number;
  readonly Digest: string;
  readonly CommittedAt: string;
}

/** `catchup.ProfileReading`: what the history answers a session's read with. */
export interface ProfileReading {
  readonly Head: string;
  readonly Newest?: ControlTransition;
  readonly Baseline: ControlProfile;
  readonly NewestMove?: ControlTransition;
}

/** `catchup.ChainRow`: one predecessor of a session's chain. */
export interface ChainRow {
  readonly Successor: string;
  readonly Predecessor: string;
  readonly EffectiveEnd: string;
  readonly State: "live" | "unresponsive" | "gone";
}

/** A session request the store account saw cross the import, and the service's answer to it. */
export interface ServedRequest {
  readonly verb: string;
  readonly sid: string;
  readonly ctx: string;
  /** The request's body read as JSON, undefined where it is none. */
  readonly body: unknown;
  /** The request id its body names, where it names one. */
  readonly requestId: string | undefined;
  /** The answer's body, once the service sent it. */
  readonly answer: string | undefined;
}

/** A request as the observer keeps it: with the reply subject its answer comes on. */
interface ObservedRequest extends ServedRequest {
  readonly reply: string | undefined;
  answer: string | undefined;
}

/** A queued request the service stored on the work queue, once for each Nats-Msg-Id: the
 *  service sends a store again under the same id when its acknowledgement did not come. */
export interface QueuedStore {
  readonly subject: string;
  readonly msgId: string | undefined;
  readonly sid: string;
  readonly ctx: string;
  readonly requestId: string | undefined;
}

/** How the rig runs the service and plays fan-out's part. */
export interface CatchupServiceOptions {
  /**
   * Whether the rig stores the marker of each registration the service commits in the context's
   * mailbox, as fan-out stores one once it applies the registration (`storeRegistrationMarker`),
   * once per registration: a retry's answer and an equal registration's name the registration in
   * force and store none. No fan-out runs on the cluster, and a context takes no live copy before
   * its registration's marker. Yes unless given; `leaveUnmarked` turns it off for one context.
   */
  readonly markRegistrations?: boolean;
  /**
   * The sender rate the service's charges count by, in its own settings
   * (ENVOY_SENDER_MESSAGES_PER_MINUTE, and ENVOY_SENDER_MESSAGE_BURST, which is the rate unless
   * given): none unless given, and with none the service answers every charge uncounted.
   */
  readonly senderRate?: { readonly perMinute: number; readonly burst?: number };
  /**
   * The service's landing_wait (ENVOY_CATCHUP_LANDING_WAIT), in milliseconds: the service's own
   * default unless given. A context change runs within a fixed 10 s beside two landing waits.
   */
  readonly landingWaitMs?: number;
  /**
   * The service's request_time (ENVOY_CATCHUP_REQUEST_TIME), in milliseconds: the service's own
   * default unless given, and at least the stored read's 30 s wait bound beside landing_wait. A
   * head write the full bucket refuses is tried again until request_time has passed, so a change
   * answered unavailable that way answers only then.
   */
  readonly requestTimeMs?: number;
}

export interface CatchupService {
  /** The layout, made at the first call: the program prints the plan, and the token is drawn. */
  layout(): Promise<CatchupLayout>;
  /**
   * Starts the program on `cluster`, whose stores the plan's layout made, and returns once it is
   * ready (`/readyz`), every member routes each of its endpoints and its stored reads, and every
   * member routes the observer's interest in the session requests, their answers and the work
   * queue.
   */
  start(cluster: NativeCluster, deadline: number): Promise<void>;
  /** Waits for the markers the rig is storing, closes the observer, sends the program SIGTERM and
   *  waits for its exit, then ends the fake Dispatch. It throws for a program that ended otherwise
   *  than with exit 0, and for a registration whose marker the rig could not store. */
  stop(deadline: number): Promise<void>;
  control(route: string, body: unknown): Promise<void>;
  /** The value of the unlabelled counter `name` in the program's `/metrics` now: 0 for one that has
   *  counted nothing, which it leaves out. */
  count(name: string): Promise<number>;
  /** Histories' methods: the reading or the error each read of session `sid` gets from now on. */
  readonly histories: {
    set(sid: string, reading: ProfileReading): Promise<void>;
    fail(sid: string, error: string): Promise<void>;
  };
  /** Chains' methods: the rows of session `sid`'s chain, or the error of the page at `offset`. */
  readonly chains: {
    set(sid: string, rows: readonly ChainRow[]): Promise<void>;
    failPage(sid: string, offset: number, error: string): Promise<void>;
  };
  /** The requests of `verb` from `user`'s context, in the order the observer saw them. */
  requestsOf(verb: string, user: NativeSessionUser): readonly ServedRequest[];
  /** Every queued request the service stored, in the order the observer saw them. */
  readonly queued: readonly QueuedStore[];
  /** The sequences of the registration markers the rig stored in `user`'s mailbox, in order. */
  markersOf(user: NativeSessionUser): readonly number[];
  /** Stores no marker for any later registration of `user`'s context: a row that sets the
   *  marker's place stores it itself (`storeRegistrationMarker`). */
  leaveUnmarked(user: NativeSessionUser): void;
}

/** The program: under Bazel its runfile, which LEGION_TEST_CATCHUP_RIG names as an rlocationpath,
 *  else the path LEGION_CATCHUP_RIG_BIN names. */
function rigBinary(): string | undefined {
  const { TEST_SRCDIR, LEGION_TEST_CATCHUP_RIG, LEGION_CATCHUP_RIG_BIN } = process.env;
  if (TEST_SRCDIR && LEGION_TEST_CATCHUP_RIG) return join(TEST_SRCDIR, LEGION_TEST_CATCHUP_RIG);
  return LEGION_CATCHUP_RIG_BIN || undefined;
}

/** Why the service cannot run on this host, for a file's `hostGate`; empty where it can. */
export function catchupRigMissing(): string {
  return rigBinary() === undefined
    ? "No catch-up rig is named: LEGION_CATCHUP_RIG_BIN names none, and no Bazel runfile is set."
    : "";
}

/** A token in a projected ServiceAccount token's form, whose payload natscred reads for its
 *  `exp`. */
function catchupToken(): string {
  const encoded = (value: unknown) => Buffer.from(JSON.stringify(value)).toString("base64url");
  const now = Math.floor(Date.now() / 1000);
  return [
    encoded({ alg: "RS256", typ: "JWT" }),
    encoded({
      sub: "system:serviceaccount:envoy:catchup",
      iat: now,
      exp: now + TOKEN_LIFE_SECONDS,
    }),
    randomId128(),
  ].join(".");
}

/** A request's body read as JSON, undefined where it is none, and the request id it names. */
function requestBody(message: Msg): Pick<ServedRequest, "body" | "requestId"> {
  let body: unknown;
  try {
    body = message.json();
  } catch {
    return { body: undefined, requestId: undefined };
  }
  const requestId =
    typeof body === "object" &&
    body !== null &&
    "request_id" in body &&
    typeof body.request_id === "string"
      ? body.request_id
      : undefined;
  return { body, requestId };
}

/** The program's settings of `rate`: none for no rate. The plan names no sender-rate setting, so
 *  these are the names `bus.ParseSenderLimit` reads (packages/envoy/internal/bus/settings.go). */
function senderRateSettings(rate: CatchupServiceOptions["senderRate"]): Record<string, string> {
  if (rate === undefined) return {};
  return {
    ENVOY_SENDER_MESSAGES_PER_MINUTE: String(rate.perMinute),
    ...(rate.burst === undefined ? {} : { ENVOY_SENDER_MESSAGE_BURST: String(rate.burst) }),
  };
}

/**
 * The service of one cluster, not started. `directory` is the one the file reserved with
 * `useNativeClusterDirectory`; the service keeps its token and its log in a directory of its own
 * there, which `stop` removes.
 */
export function catchupService(
  directory: string,
  options: CatchupServiceOptions = {}
): CatchupService {
  const root = join(directory, `catchup-${crypto.randomUUID()}`);
  const log = join(root, "catchuprig.log");
  let layout: CatchupLayout | undefined;
  let dispatch: Server<undefined> | undefined;
  let child: Subprocess<"ignore", "pipe", BunFile> | undefined;
  let address: string | undefined;
  let observer: NatsConnection | undefined;
  const requests: ObservedRequest[] = [];
  const answers = new Map<string, string>();
  const queued: QueuedStore[] = [];
  const markRegistrations = options.markRegistrations ?? true;
  /** Each registration whose marker the rig stored, by context and pair. */
  const marked = new Set<string>();
  /** The contexts whose registrations the rig leaves unmarked. */
  const unmarked = new Set<string>();
  /** Each context's marker sequences, in the order the rig stored them. */
  const markers = new Map<string, number[]>();
  const marking: Promise<void>[] = [];
  const markerFailures: string[] = [];

  /** Stores, through `connection`, the marker of the registration `request`'s answer commits,
   *  unless the rig stored that registration's marker already or leaves its context unmarked. */
  function markRegistration(connection: NatsConnection, request: ObservedRequest): void {
    const context = `${request.sid}.${request.ctx}`;
    if (!markRegistrations || request.verb !== "register" || unmarked.has(context)) return;
    if (request.answer === undefined) return;
    let result: CatchupRegisterResult;
    try {
      result = decodeCatchup("CatchupRegisterResult", request.answer);
    } catch {
      // A challenge or a refusal commits no registration.
      return;
    }
    const { registration_seq, registration_stream } = result.commit;
    const registration = `${context}.${registration_stream}.${registration_seq}`;
    if (marked.has(registration)) return;
    marked.add(registration);
    marking.push(
      storeRegistrationMarker(connection, request, registration_seq).then(
        (seq) => {
          markers.set(context, [...(markers.get(context) ?? []), seq]);
        },
        (error: unknown) => {
          markerFailures.push(reason(error));
        }
      )
    );
  }

  /** The last lines of the program's log, for an error. */
  function tail(): string {
    try {
      return readFileSync(log, "utf-8").trim().split("\n").slice(-10).join("\n");
    } catch {
      return "";
    }
  }

  /** Throws {@link Abandoned} once the program has exited, which ends a wait on it. */
  function checkRunning(): void {
    if (child !== undefined && child.exitCode !== null) {
      throw new Abandoned(`catchuprig exited ${child.exitCode}: ${tail()}`);
    }
  }

  async function control(route: string, body: unknown): Promise<void> {
    if (address === undefined) throw new Error("the catch-up service has not started");
    const response = await fetch(`http://${address}${route}`, {
      method: "POST",
      body: JSON.stringify(body),
    });
    if (response.status !== 204) {
      throw new Error(
        `catchuprig's ${route} answered ${response.status}: ${await response.text()}`
      );
    }
  }

  /** The address the program writes as its first line once it listens. */
  async function listening(program: Subprocess<"ignore", "pipe", BunFile>, deadline: number) {
    const reader = program.stdout.getReader();
    let text = "";
    try {
      while (!text.includes("\n")) {
        const read = await Promise.race([
          reader.read(),
          Bun.sleep(remaining(deadline)).then(() => undefined),
        ]);
        if (read === undefined) throw new Error("catchuprig wrote no address in time");
        if (read.done) throw new Error(`catchuprig wrote no address before it exited: ${tail()}`);
        text += new TextDecoder().decode(read.value);
      }
    } finally {
      reader.releaseLock();
    }
    return text.slice(0, text.indexOf("\n"));
  }

  /**
   * Waits until every member of `cluster` routes the store account's interest in each session
   * subject of `patterns`, the plan's endpoints or its stored reads, as `catchuptest.StartService`
   * waits for each endpoint's interest on every member and `catchuptest.Cover` for each stored
   * read's: a request of the cluster's first session context, with a body no endpoint reads, sent
   * through each member, is answered. The service drops a request whose reply is outside its
   * caller's family, so only a session's own request, whose reply crossed the import, gets an
   * answer; and the daemon's, the operator's and Dispatch's endpoints answer callers no rig has.
   */
  async function sessionSubjectsRouted(
    cluster: NativeCluster,
    patterns: readonly string[],
    deadline: number
  ) {
    const [user] = cluster.sessions;
    if (user === undefined) throw new Error("a cluster that runs catch-up declares no session");
    const endpoints = patterns.filter((endpoint) => endpoint.endsWith(".session.*.*"));
    for (const url of cluster.urls) {
      const connection = await cluster.connectSession(user.sid, user.ctx, {
        servers: [url],
        noRandomize: true,
        name: "native-catchup-readiness",
        timeout: remaining(deadline),
      });
      try {
        for (const endpoint of endpoints) {
          const subject = endpoint.replace(/\*\.\*$/, `${user.sid}.${user.ctx}`);
          await poll(`${url} routing catch-up's ${endpoint}`, deadline, async () => {
            checkRunning();
            await connection.request(subject, "{", { timeout: remaining(deadline) });
            return true;
          });
        }
      } finally {
        await connection.close();
      }
    }
  }

  /** Opens the observer: a store-account connection that records each session request, each
   *  answer to one and each store on the work queue, and waits until every member routes its
   *  interest in them. */
  async function observe(cluster: NativeCluster, plan: CatchupPlan, deadline: number) {
    const connection = await cluster.connectStore("harness", {
      name: "native-catchup-observer",
      timeout: remaining(deadline),
    });
    observer = connection;
    connection.subscribe(SESSION_REQUESTS, {
      callback: (error, message) => {
        if (error !== null) return;
        const [verb, , sid, ctx] = message.subject.slice(ENVOY_CATCHUP_PREFIX.length).split(".");
        if (verb === undefined || sid === undefined || ctx === undefined) return;
        const { reply } = message;
        const answer = reply === undefined ? undefined : answers.get(reply);
        if (reply !== undefined) answers.delete(reply);
        const record = { verb, sid, ctx, ...requestBody(message), answer, reply };
        requests.push(record);
        markRegistration(connection, record);
      },
    });
    connection.subscribe(IMPORT_REPLIES, {
      callback: (error, message) => {
        if (error !== null) return;
        // The two copies can come through different members, so an answer can come first.
        const asked = requests.find((request) => request.reply === message.subject);
        if (asked === undefined) {
          answers.set(message.subject, message.string());
          return;
        }
        asked.answer = message.string();
        markRegistration(connection, asked);
      },
    });
    connection.subscribe(plan.queue_subjects, {
      callback: (error, message) => {
        if (error !== null) return;
        const msgId = message.headers?.get(NATS_MSG_ID_HEADER) || undefined;
        if (queued.some((store) => store.subject === message.subject && store.msgId === msgId)) {
          return;
        }
        const body = decodeCatchup("CatchupQueuedRequest", message.data);
        queued.push({
          subject: message.subject,
          msgId,
          sid: body.session_id,
          ctx: body.context_id,
          requestId: body.request?.request_id ?? body.inherited?.request,
        });
      },
    });
    await connection.flush();
    for (const subject of [SESSION_REQUESTS, IMPORT_REPLIES, plan.queue_subjects]) {
      await cluster.storeInterestRouted(connection, subject);
    }
  }

  async function laidOut(): Promise<CatchupLayout> {
    if (layout !== undefined) return layout;
    const binary = rigBinary();
    if (binary === undefined) throw new Error(catchupRigMissing());
    const printed = Bun.spawnSync([binary, "-plan"], { env: {}, stdin: "ignore" });
    if (printed.exitCode !== 0) {
      throw new Error(`${binary} -plan exited ${printed.exitCode}: ${printed.stderr.toString()}`);
    }
    // catchuprig's plan.go writes this shape, and its Go test holds it to what catchuptest makes.
    const plan = JSON.parse(printed.stdout.toString()) as CatchupPlan;
    layout = { plan, token: catchupToken() };
    return layout;
  }

  return {
    layout: laidOut,

    async start(cluster, deadline) {
      const { plan, token } = await laidOut();
      const binary = rigBinary();
      if (binary === undefined) throw new Error(catchupRigMissing());
      mkdirSync(root, { recursive: true });
      const tokenFile = join(root, "token");
      writeFileSync(tokenFile, token, { mode: 0o600 });
      const body = JSON.stringify(plan.dispatch_healthz);
      dispatch = Bun.serve({
        hostname: loopbackHost(),
        port: 0,
        fetch: () => new Response(body, { headers: { "content-type": "application/json" } }),
      });
      const { settings } = plan;
      const program = Bun.spawn([binary, "-listen", `${loopbackHost()}:0`], {
        env: {
          [settings.urls]: cluster.urls.join(","),
          [settings.identity]: plan.identity,
          [settings.token_file]: tokenFile,
          [settings.context_cap]: String(plan.context_cap),
          [settings.dispatch_health_url]: new URL("/healthz", dispatch.url).href,
          [settings.drain_limit]: `${DRAIN_LIMIT_MS}ms`,
          [settings.callout_service_seed]: plan.callout.service_seed,
          [settings.callout_issuer_seed]: plan.callout.issuer_seed,
          ...senderRateSettings(options.senderRate),
          // The plan names no landing_wait or request_time setting, so these are
          // catchup.LandingWaitSetting's and catchup.RequestTimeSetting's names.
          ...(options.landingWaitMs === undefined
            ? {}
            : { ENVOY_CATCHUP_LANDING_WAIT: `${options.landingWaitMs}ms` }),
          ...(options.requestTimeMs === undefined
            ? {}
            : { ENVOY_CATCHUP_REQUEST_TIME: `${options.requestTimeMs}ms` }),
        },
        stdin: "ignore",
        stdout: "pipe",
        stderr: Bun.file(log),
      });
      child = program;
      address = await listening(program, deadline);
      await poll("catchuprig ready", deadline, async () => {
        checkRunning();
        const response = await fetch(`http://${address}/readyz`, {
          signal: AbortSignal.timeout(remaining(deadline)),
        });
        if (response.ok) return true;
        throw new Error(`/readyz answered ${response.status}: ${await response.text()}`);
      });
      await sessionSubjectsRouted(cluster, plan.endpoints, deadline);
      // The observer's subscription takes a stored read sent before the service subscribes the
      // stored reads, once the program has stepped it to a covered rate slot, so the server answers
      // it no no-responders and it is never answered: they are waited for before it opens.
      await sessionSubjectsRouted(cluster, plan.stored_reads, deadline);
      await observe(cluster, plan, deadline);
    },

    async stop(deadline) {
      // A marker the observer is storing goes through its connection.
      await Promise.all(marking.splice(0));
      await observer?.close().catch(() => {});
      observer = undefined;
      const program = child;
      child = undefined;
      try {
        if (program !== undefined) {
          if (program.exitCode === null && program.signalCode === null) program.kill("SIGTERM");
          const within = Math.min(remaining(deadline), DRAIN_LIMIT_MS + STOP_MARGIN_MS);
          const ended = await Promise.race([
            program.exited.then(() => true),
            Bun.sleep(within).then(() => false),
          ]);
          if (!ended) {
            program.kill("SIGKILL");
            await program.exited;
            throw new Error(
              `catchuprig did not exit within ${within} ms of its SIGTERM: ${tail()}`
            );
          }
          if (program.exitCode !== 0) {
            throw new Error(`catchuprig exited ${program.exitCode} at its stop: ${tail()}`);
          }
        }
        if (markerFailures.length > 0) {
          throw new Error(
            `the rig stored no marker of a registration: ${markerFailures.join("; ")}`
          );
        }
      } finally {
        await dispatch?.stop(true);
        dispatch = undefined;
        rmSync(root, { recursive: true, force: true });
      }
    },

    control,
    async count(name) {
      const response = await fetch(`http://${address}/metrics`);
      const line = (await response.text()).split("\n").find((each) => each.startsWith(`${name} `));
      return line === undefined ? 0 : Number(line.slice(name.length + 1));
    },
    histories: {
      set: (sid, reading) => control("/histories/set", { sid, reading }),
      fail: (sid, error) => control("/histories/fail", { sid, error }),
    },
    chains: {
      set: (sid, rows) => control("/chains/set", { sid, rows }),
      failPage: (sid, offset, error) => control("/chains/failpage", { sid, offset, error }),
    },
    requestsOf: (verb, user) =>
      requests.filter(
        (request) => request.verb === verb && request.sid === user.sid && request.ctx === user.ctx
      ),
    queued,
    markersOf: (user) => markers.get(`${user.sid}.${user.ctx}`) ?? [],
    leaveUnmarked: (user) => {
      unmarked.add(`${user.sid}.${user.ctx}`);
    },
  };
}

/**
 * Stores, through `connection`, a store-account connection, the marker of `user`'s registration
 * at `registrationSeq` of ENVOY_NOTIFICATIONS in `user`'s mailbox, as fan-out stores one once it
 * applies the registration: no fan-out runs on the cluster, and the context takes no live copy
 * before its registration's marker. Its source is ENVOY_NOTIFICATIONS' identity now; its
 * registration identity is the stand-in's (`registrationMarkerSource`), which neither the library
 * nor the service reads.
 */
export async function storeRegistrationMarker(
  connection: NatsConnection,
  user: NativeSessionUser,
  registrationSeq: number
): Promise<number> {
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  const { config } = await jsm.streams.info(NOTIFICATIONS_STREAM);
  const identity = config.metadata?.envoy_stream_id;
  if (identity === undefined) throw new Error(`${NOTIFICATIONS_STREAM} carries no identity`);
  return storeFanoutMarker(connection, {
    kind: "registration",
    mailboxSubject: sessionMailboxSubject(user.sid, user.ctx),
    ...registrationMarkerSource(identity, BigInt(registrationSeq)),
  }).catch((error: unknown) => {
    throw new Error(`the registration marker of ${user.sid}.${user.ctx}: ${reason(error)}`);
  });
}
