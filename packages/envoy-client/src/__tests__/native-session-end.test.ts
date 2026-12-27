import { afterEach, describe, expect, test } from "bun:test";
import {
  decodeCatchup,
  sessionReplyPrefix,
  sessionServiceSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import { type ConnectionOptions, type NatsConnection, nanos } from "@nats-io/nats-core";
import { connect as natsConnect } from "@nats-io/transport-node";
import {
  type CatchupServiceOptions,
  catchupRigMissing,
  catchupService,
} from "../../test/native/catchup-service";
import { fillRecords } from "../../test/native/catchup-states";
import {
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { collectHead, readHead } from "../../test/native/context-heads";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  requestsAnswered,
  START_MS,
  startSession,
  TOKEN,
} from "../../test/native/session-harness";
import { type StallProxy, startStallProxy } from "../../test/stall-proxy";
import { CatchupClient } from "../native/catchup-client";
import { nativePeriods } from "../native/clock";
import { cryptoRandomBytes } from "../native/ids";
import { ContextInbox } from "../native/inbox";
import type { NativeSession } from "../native/session";
import { endNativeSession, type NativeSessionEndReport } from "../native/session-end";

// Full-store and expiry cases need separate clusters because their state affects every context.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-end-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

/** The project lists of a session's contexts: each a token of its own, so a context of its own. */
const PROJECT_LISTS = [["INFRA"], ["INFRA", "OPS"], ["OPS"]] as const;

/** One context of a session: the token that gives it and the cluster's user for it. */
interface SessionContext {
  readonly token: TokenAnswer;
  readonly user: NativeSessionUser;
}

/** Session `sid`'s first `count` contexts. */
function contextsOf(sid: string, count: number): SessionContext[] {
  return PROJECT_LISTS.slice(0, count).map((projects) => {
    const token: TokenAnswer = { ...TOKEN, projects: [...projects] };
    return { token, user: { sid, ctx: tokenAnswerContextId(token, sid) } };
  });
}

const ALL = contextsOf("sess-end-all", 3);
const RETRIED = contextsOf("sess-end-retried", 2);
const FAILED = contextsOf("sess-end-failed", 2);
const SUSPENDED = contextsOf("sess-end-suspended", 1);
const QUIET = contextsOf("sess-end-quiet", 2);
const RUNNING = contextsOf("sess-end-running", 2);
const REFUSED = contextsOf("sess-end-refused", 2);

/** A heartbeat the rows move the clock to; the presence falls far past every move. */
const periods = nativePeriods({ heartbeatMs: 60_000, presenceMs: 24 * 60 * 60 * 1000 });

/** How long a collected head's delete marker stays before the stream drops it. */
const COLLECTED_MARKER_TTL = "1s";

/** The landing_wait of the service whose store a row fills; each record of that cluster still
 *  lands well inside it. */
const FULL_STORE_LANDING_WAIT_MS = 2_000;

/** That service's request_time, the least catch-up takes beside FULL_STORE_LANDING_WAIT_MS (the
 *  stored read's 30 s wait bound and landing_wait): the retirement it cannot write is answered
 *  only once request_time has passed. */
const FULL_STORE_REQUEST_TIME_MS = 32_000;

/** How a session opens its connection. */
type Connect = (options: ConnectionOptions) => Promise<NatsConnection>;

/** What a row reads of one context's connection: what the library published on it, what came on
 *  its context inbox, and the connection itself. */
interface Traced {
  readonly published: string[];
  readonly inbound: string[];
  connection(): NatsConnection;
}

/** A `connect` through `dial` that records the subject of each publish the library makes on the
 *  connection and the text of each message its context inbox takes, after the library has taken
 *  it. */
function traced(
  user: NativeSessionUser,
  dial: Connect = natsConnect
): {
  readonly trace: Traced;
  readonly connect: Connect;
} {
  const published: string[] = [];
  const inbound: string[] = [];
  let opened: NatsConnection | undefined;
  const inbox = `${sessionReplyPrefix(user.sid, user.ctx)}.`;
  return {
    trace: {
      published,
      inbound,
      connection: () => {
        if (opened === undefined) throw new Error(`${user.ctx} has no connection`);
        return opened;
      },
    },
    connect: async (options) => {
      const connection = await dial(options);
      const publish = connection.publish.bind(connection);
      connection.publish = (subject, payload, publishOptions) => {
        published.push(subject);
        publish(subject, payload, publishOptions);
      };
      const subscribe = connection.subscribe.bind(connection);
      connection.subscribe = (subject, subscribeOptions) => {
        const callback = subscribeOptions?.callback;
        if (callback === undefined || !subject.startsWith(inbox)) {
          return subscribe(subject, subscribeOptions);
        }
        return subscribe(subject, {
          ...subscribeOptions,
          callback: (error, message) => {
            callback(error, message);
            if (error === null) inbound.push(message.string());
          },
        });
      };
      opened = connection;
      return connection;
    },
  };
}

/** Whether `text` is a tail check's answer. */
function isTailAnswer(text: string): boolean {
  try {
    decodeCatchup("CatchupTailAnswer", text);
    return true;
  } catch {
    return false;
  }
}

/** The registration `answer`, a register request's answer, commits: undefined for a challenge or
 *  a refusal. */
function committed(answer: string | undefined) {
  try {
    return decodeCatchup("CatchupRegisterResult", answer ?? "").commit;
  } catch {
    return undefined;
  }
}

/** `value`, which the row needs: the row fails, naming `what`, where it is missing. */
function present<T>(value: T | undefined, what: string): T {
  if (value === undefined) throw new Error(`${what} is missing`);
  return value;
}

/** The non-empty list of `contexts`, the end operation's argument. */
function every(contexts: readonly NativeSession[]): [NativeSession, ...NativeSession[]] {
  const [first, ...rest] = contexts;
  if (first === undefined) throw new Error("no context to end");
  return [first, ...rest];
}

/**
 * Waits as `until` does for `probe`, moving `clock` past each retry interval of one second that a
 * request waits out meanwhile: the service answers a registration or a retirement `unavailable`
 * while it cannot decide it yet, and the library sends it again after that interval of its own
 * clock, which only the row moves.
 */
function untilRetried<T>(what: string, clock: DrivenClock, probe: () => T) {
  return until(what, () => {
    const value = probe();
    if (!value && clock.pending().some((timer) => timer.ms === 1_000)) clock.advance(1_000);
    return value;
  });
}

/** The end's report once `ending` settles, moving `clock` past each retry interval meanwhile. */
async function endedOnRetries(
  ending: Promise<NativeSessionEndReport>,
  clock: DrivenClock
): Promise<NativeSessionEndReport> {
  let ended: { report: NativeSessionEndReport } | { error: unknown } | undefined;
  void ending.then(
    (report) => {
      ended = { report };
    },
    (error: unknown) => {
      ended = { error };
    }
  );
  const outcome = await untilRetried("the end", clock, () => ended);
  if ("error" in outcome) throw outcome.error;
  return outcome.report;
}

/**
 * The cluster of the `describe` that calls it, with the catch-up service on `serviceOptions` and a
 * user for each of `contexts`, its start and stop, and what its rows use of it.
 */
function endingRig(contexts: readonly SessionContext[], serviceOptions?: CatchupServiceOptions) {
  const service = catchupService(clusterDirectory, serviceOptions);
  const cluster = nativeCluster(clusterDirectory, {
    sessions: contexts.map((context) => context.user),
    catchup: service,
  });
  const sessions: NativeSession[] = [];
  const inboxes: ContextInbox[] = [];
  const gates: ConnectionGate[] = [];
  const routes: StallProxy[] = [];
  let harness: NatsConnection | undefined;

  const open = clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
    },
    async close() {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    },
  });

  afterEach(async () => {
    for (const inbox of inboxes.splice(0)) inbox.close();
    // A close waits for an end under way, and an end for its answers: a row that failed with an
    // answer or a request held would otherwise hold its teardown until R.
    for (const gate of gates.splice(0)) {
      gate.releaseAnswers();
      gate.release();
    }
    await Promise.all(sessions.splice(0).map((session) => session.close()));
    await Promise.all(routes.splice(0).map((route) => route.close()));
  });

  /** A catch-up client of `user`'s own, on a connection beside the library's: another instance
   *  of the session. */
  async function clientOf(user: NativeSessionUser): Promise<CatchupClient> {
    const connection = await cluster.connectSession(user.sid, user.ctx);
    open.push(connection);
    const inbox = new ContextInbox({
      connection,
      session: user.sid,
      context: user.ctx,
      clock: drivenClock(START_MS),
      random: cryptoRandomBytes,
    });
    inboxes.push(inbox);
    await connection.flush();
    return new CatchupClient({
      inbox,
      session: user.sid,
      context: user.ctx,
      periods,
      random: cryptoRandomBytes,
    });
  }

  return {
    service,
    /** The store-account connection of the harness, once the cluster serves. */
    harness(): NatsConnection {
      return present(harness, "the harness's connection");
    },

    /** A gate on a session's own connection, which holds its requests before they leave it and
     *  holds or loses what the service sends it; the teardown hands on what it still holds. */
    gated(): ConnectionGate {
      const gate = connectionGate();
      gates.push(gate);
      return gate;
    },

    /** A route to server `index` of the cluster whose close cuts every connection on it, as a
     *  lost route does; closed by the teardown. */
    async route(index: number): Promise<StallProxy> {
      const url = present(cluster.urls[index], `server ${index}`);
      const proxy = await startStallProxy(url.replace(/^nats:\/\//, ""));
      routes.push(proxy);
      return proxy;
    },

    /** The address of server `index` of the cluster. */
    server(index: number): string {
      return present(cluster.urls[index], `server ${index}`);
    },

    /** Starts every context of `started` on `clock`, each traced and with a host of its own, and
     *  waits until each has registered and its first read was answered. `servers` and `dial` give
     *  a context, by its index, the servers it dials and how. */
    async begin(
      started: readonly SessionContext[],
      clock: DrivenClock,
      options: {
        readonly servers?: (index: number) => readonly string[] | undefined;
        readonly dial?: (index: number) => Connect | undefined;
      } = {}
    ): Promise<{
      readonly sessions: NativeSession[];
      readonly traces: Traced[];
      readonly hosts: HostStandIn[];
    }> {
      const begun: NativeSession[] = [];
      const traces: Traced[] = [];
      const hosts: HostStandIn[] = [];
      for (const [index, { token, user }] of started.entries()) {
        const { trace, connect } = traced(user, options.dial?.(index));
        const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
        const chosen = options.servers?.(index);
        const session = await startSession({
          cluster,
          user,
          token,
          clock,
          host,
          periods,
          connect,
          ...(chosen === undefined ? {} : { servers: chosen }),
        });
        sessions.push(session);
        begun.push(session);
        traces.push(trace);
        hosts.push(host);
      }
      for (const { user } of started) {
        await untilRetried("the context's first read answered", clock, () =>
          service.requestsOf("catchup", user).some((read) => read.answer !== undefined)
        );
      }
      return { sessions: begun, traces, hosts };
    },

    /** A tail check of `user`'s context, sent by another instance of the session. */
    async tail(user: NativeSessionUser) {
      const client = await clientOf(user);
      return settled("a tail check", client.send("tail", client.newRequestId(), {}));
    },

    /** Retires `user`'s context through the service as another instance of the session does, and
     *  returns the retirement's commit answer. */
    async retiredElsewhere(user: NativeSessionUser) {
      const client = await clientOf(user);
      const outcome = await settled(
        "another instance's retirement",
        client.change(
          client.stageChange("retire", { change: client.newChangeId() }),
          client.newRequestId()
        )
      );
      if (outcome.type !== "answer" || !("result" in outcome.value)) {
        throw new Error(`another instance's retirement ended ${JSON.stringify(outcome)}`);
      }
      return outcome.value.result;
    },

    /** The change each retirement request of `user`'s names. */
    retirementChanges(user: NativeSessionUser): string[] {
      return service
        .requestsOf("retire", user)
        .map(
          (request) => decodeCatchup("CatchupRetireRequest", JSON.stringify(request.body)).change
        );
    },
  };
}

/**
 * Gives ENVOY_NOTIFICATIONS a maximum age of a moment, as the service's live tests expire the
 * records of a history (`expireRecords`), until the message at `seq` has left it; then its own
 * maximum age again, and one message stored after the expiry, as those tests store one.
 */
async function expireThrough(connection: NatsConnection, seq: number): Promise<void> {
  const jsm = await jetstreamManager(connection, { checkAPI: false });
  const { config } = await jsm.streams.info(NOTIFICATIONS_STREAM);
  await jsm.streams.update(NOTIFICATIONS_STREAM, {
    max_age: nanos(150),
    duplicate_window: nanos(100),
  });
  await until(
    "the record expired",
    async () => (await jsm.streams.getMessage(NOTIFICATIONS_STREAM, { seq })) === null
  );
  await jsm.streams.update(NOTIFICATIONS_STREAM, {
    max_age: config.max_age,
    duplicate_window: config.duplicate_window,
  });
  await jetstream(connection).publish(
    "notifications.github.acme.resolution.issue.1",
    "after expiry"
  );
}

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the end of a native session, on the catch-up service",
  () => {
    const {
      service,
      harness,
      gated,
      route,
      server,
      begin,
      tail,
      retiredElsewhere,
      retirementChanges,
    } = endingRig([...ALL, ...FAILED, ...SUSPENDED, ...QUIET, ...RUNNING]);

    test("ending a session of three contexts sends the three retirements before any answer comes, reports each answer with its send and answer time, and then closes each connection", async () => {
      const clock = drivenClock(START_MS);
      const gate = gated();
      const { sessions: contexts, traces } = await begin(ALL, clock, { dial: () => gate.connect });
      gate.holdAnswer("retire", { count: 3 });
      const endedAt = clock.now();
      const ending = endNativeSession(every(contexts));
      // The service has answered each retirement, and the gate holds each answer: every
      // retirement went out before any answer came.
      await until(
        "the three retirements answered and their answers held",
        () =>
          ALL.every(({ user }) => service.requestsOf("retire", user)[0]?.answer !== undefined) &&
          gate.heldAnswers("retire") === 3
      );
      for (const trace of traces) expect(trace.connection().isClosed()).toBe(false);
      clock.advance(500);
      expect(gate.releaseAnswers("retire")).toBe(3);
      const report = await settled("the end", ending);
      expect<unknown>(report).toEqual({
        session: "sess-end-all",
        contexts: ALL.map(({ user }) => {
          const registration = present(
            service
              .requestsOf("register", user)
              .map((request) => committed(request.answer))
              .filter((commit) => commit !== undefined)
              .at(-1),
            "the context's registration"
          );
          return {
            context: user.ctx,
            attempts: [
              {
                type: "answer",
                requestId: service.requestsOf("retire", user)[0]?.requestId,
                sentAt: endedAt,
                answeredAt: endedAt + 500,
                // The commit answer of the retirement's own change, naming the registration in
                // force.
                reply: {
                  result: expect.objectContaining({
                    change: retirementChanges(user)[0],
                    registration_seq: registration.registration_seq,
                    registration_stream: registration.registration_stream,
                  }),
                },
              },
            ],
            retired: true,
          };
        }),
      });
      for (const trace of traces) expect(trace.connection().isClosed()).toBe(true);
      for (const context of contexts) {
        expect(await settled("the context's end", context.ended)).toEqual({ reason: "ended" });
      }
    });

    // The first context's retirement waits on its connection, never reaching the service, until
    // its wait of R ends.
    test("ending a session while one retirement fails with no answer within R reports the failure, and the failed context still answers its tail check as registered", async () => {
      const clock = drivenClock(START_MS);
      const gate = gated();
      const { sessions: contexts } = await begin(FAILED, clock, {
        dial: (index) => (index === 0 ? gate.connect : undefined),
      });
      const first = present(FAILED[0], "the first context").user;
      const second = present(FAILED[1], "the second context").user;
      gate.hold("retire", { count: 1 });
      // Every request of the start is answered first, so the one answer wait left is the first
      // retirement's.
      await requestsAnswered(clock, periods);
      const answerWaits = () =>
        clock.pending().filter((timer) => timer.ms === periods.catchupAnswerWaitMs).length;
      const endedAt = clock.now();
      const ending = endNativeSession(every(contexts));
      // The service records its answer before the answer reaches the library, so the clock moves
      // only once the second context's wait of R is cleared.
      await until(
        "the second retirement's answer taken while the first waits",
        () =>
          gate.held("retire").length === 1 &&
          service.requestsOf("retire", second)[0]?.answer !== undefined &&
          answerWaits() === 1
      );
      clock.advance(periods.catchupAnswerWaitMs);
      const report = await settled("the end", ending);
      expect<unknown>(report.contexts).toEqual([
        {
          context: first.ctx,
          attempts: [
            {
              type: "lost",
              requestId: expect.stringMatching(/^[0-9a-f]{32}$/),
              sentAt: endedAt,
              endedAt: endedAt + periods.catchupAnswerWaitMs,
            },
          ],
          retired: false,
        },
        {
          context: second.ctx,
          attempts: [
            expect.objectContaining({ type: "answer", reply: { result: expect.anything() } }),
          ],
          retired: true,
        },
      ]);
      expect(service.requestsOf("retire", first)).toEqual([]);
      expect(await tail(first)).toMatchObject({
        type: "answer",
        value: { result: expect.objectContaining({ tail_seq: expect.any(Number) }) },
      });
      expect(await tail(second)).toMatchObject({
        type: "answer",
        value: { challenge: { challenge: { reason: "retired" } } },
      });
    });

    test("a suspension sends no retirement: the suspended context still answers its tail check as registered", async () => {
      const clock = drivenClock(START_MS);
      const { sessions: contexts, traces } = await begin(SUSPENDED, clock);
      const context = present(contexts[0], "the context");
      const trace = present(traces[0], "the context's trace");
      const { user } = present(SUSPENDED[0], "the suspended context");
      await context.close();
      expect(await settled("the suspension", context.ended)).toEqual({ reason: "closed" });
      expect(trace.published).not.toContain(sessionServiceSubject("retire", user.sid, user.ctx));
      expect(await tail(user)).toMatchObject({
        type: "answer",
        value: { result: expect.objectContaining({ tail_seq: expect.any(Number) }) },
      });
      expect(service.requestsOf("retire", user)).toEqual([]);
    });

    // The first context's head is retired by another instance and the second's is collected, so
    // the service answers their tail checks with a challenge, `retired` and `unknown`. The second's
    // gate holds its heartbeat's answer; the first's heartbeat answer is lost on the route it dials,
    // which then cuts, and its reconnect, to server 1, asks a new tail answer, which its gate holds.
    test("ending a session while one retirement's answer is held and another has completed, with a retired and an unknown tail answer and a reconnect's recovery still pending, sends no registration during or after the end, and then closes the connections", async () => {
      const clock = drivenClock(START_MS);
      const firstRoute = await route(0);
      const firstGate = gated();
      const secondGate = gated();
      const { sessions: contexts, traces } = await begin(QUIET, clock, {
        servers: (index) => (index === 0 ? [firstRoute.url, server(1)] : undefined),
        dial: (index) => (index === 0 ? firstGate : secondGate).connect,
      });
      const first = present(QUIET[0], "the first context");
      const second = present(QUIET[1], "the second context");
      const firstTrace = present(traces[0], "the first context's trace");
      const secondTrace = present(traces[1], "the second context's trace");
      await retiredElsewhere(first.user);
      await collectHead(harness(), second.user, COLLECTED_MARKER_TTL);
      firstGate.dropAnswer("tail");
      firstGate.holdAnswer("tail");
      secondGate.holdAnswer("tail");
      const tails = (user: NativeSessionUser) => service.requestsOf("tail", user).length;
      const firstTails = tails(first.user);
      const secondTails = tails(second.user);
      clock.advance(periods.heartbeatMs);
      await until(
        "the heartbeat's tail checks answered, the first's answer lost and the second's held",
        () =>
          tails(first.user) === firstTails + 1 &&
          tails(second.user) === secondTails + 1 &&
          firstGate.droppedAnswers("tail") === 1 &&
          secondGate.heldAnswers("tail") === 1
      );
      // The reconnect's recovery asks a new tail answer, which its gate holds.
      await firstRoute.close();
      await until(
        "the reconnect's tail check answered and its answer held",
        () => tails(first.user) === firstTails + 2 && firstGate.heldAnswers("tail") === 1
      );

      firstGate.holdAnswer("retire");
      secondGate.holdAnswer("retire");
      const publishedBefore = [firstTrace.published.length, secondTrace.published.length];
      const registeredBefore = QUIET.map(({ user }) => service.requestsOf("register", user).length);
      const ending = endNativeSession(every(contexts));
      await until(
        "both retirements answered and their answers held",
        () => firstGate.heldAnswers("retire") === 1 && secondGate.heldAnswers("retire") === 1
      );
      const firstAnswers = firstTrace.inbound.filter(isTailAnswer).length;
      const secondAnswers = secondTrace.inbound.filter(isTailAnswer).length;
      expect(firstGate.releaseAnswers("tail") + secondGate.releaseAnswers("tail")).toBe(2);
      // The heartbeat's answer to the first context was lost, so its inbox takes its reconnect's
      // answer, `retired`; the second takes its heartbeat's, `unknown`.
      await until(
        "the held tail answers taken by the contexts' inboxes",
        () =>
          firstTrace.inbound.filter(isTailAnswer).length > firstAnswers &&
          secondTrace.inbound.filter(isTailAnswer).length > secondAnswers
      );
      for (const trace of traces) expect(trace.connection().isClosed()).toBe(false);
      expect(firstGate.releaseAnswers("retire") + secondGate.releaseAnswers("retire")).toBe(2);
      const report = await settled("the end", ending);
      // The first context's head is a retirement, whose commit answer its retirement gets; the
      // second's head holds no registration, so its retirement is refused `unknown`, which the end
      // reports and acts on no further.
      expect(report.contexts.map((context) => context.retired)).toEqual([true, false]);
      expect(report.contexts[1]?.attempts.at(-1)).toMatchObject({
        reply: { refusal: { refused: "unknown", retry_after_ms: 0 } },
      });
      for (const trace of traces) expect(trace.connection().isClosed()).toBe(true);
      for (const [index, { user }] of QUIET.entries()) {
        const trace = present(traces[index], "a context's trace");
        expect(trace.published.slice(publishedBefore[index])).toEqual([
          sessionServiceSubject("retire", user.sid, user.ctx),
        ]);
        expect(service.requestsOf("register", user)).toHaveLength(registeredBefore[index] ?? 0);
      }
    });

    test("a running session given the same retired and unknown tail answers registers each context again", async () => {
      const clock = drivenClock(START_MS);
      const { hosts } = await begin(RUNNING, clock);
      await requestsAnswered(clock, periods);
      const reportsBefore = hosts.map((host) => host.reports().length);
      const recordedBefore = hosts.map((host) => host.record());
      const registeredBefore = RUNNING.map(
        ({ user }) => service.requestsOf("register", user).length
      );
      const first = present(RUNNING[0], "the first context");
      const second = present(RUNNING[1], "the second context");
      await retiredElsewhere(first.user);
      await collectHead(harness(), second.user, COLLECTED_MARKER_TTL);
      const heads = await Promise.all(RUNNING.map(({ user }) => readHead(harness(), user)));
      for (const host of hosts) host.authorityUnavailable(true);
      clock.advance(periods.heartbeatMs);
      for (const [index, { user }] of RUNNING.entries()) {
        const host = present(hosts[index], "the context's host");
        const registered = registeredBefore[index] ?? 0;
        try {
          await until(
            "the report's retry armed, or a registration sent before the report succeeded",
            () =>
              (host.reports().length > (reportsBefore[index] ?? 0) &&
                clock.pending().some((timer) => timer.ms === periods.hostRetryMs)) ||
              service.requestsOf("register", user).length > registered
          );
          await requestsAnswered(clock, periods);
          expect(service.requestsOf("register", user)).toHaveLength(registered);
          expect(await readHead(harness(), user)).toEqual(heads[index]);
          expect(host.record()).toEqual(recordedBefore[index]);
          expect(host.reports().slice(reportsBefore[index])).toEqual([
            expect.objectContaining({
              mailbox: "context",
              ctx: user.ctx,
              kind: index === 0 ? "context_retired" : "context_unknown",
            }),
          ]);
        } finally {
          host.authorityUnavailable(false);
        }
      }
      clock.advance(periods.hostRetryMs);
      for (const [index, { user }] of RUNNING.entries()) {
        await untilRetried("the context registered again", clock, () =>
          service
            .requestsOf("register", user)
            .slice(registeredBefore[index] ?? 0)
            .some((request) => committed(request.answer) !== undefined)
        );
        const host = present(hosts[index], "the context's host");
        const reports = host.reports().slice(reportsBefore[index]);
        expect(reports).toHaveLength(2);
        expect(reports[1]).toEqual(reports[0]);
        expect(
          host
            .events()
            .filter(
              (event) =>
                event.item === "gap" &&
                event.step === "recorded" &&
                !Object.hasOwn(recordedBefore[index]?.sessions[user.sid]?.gaps ?? {}, event.key)
            )
        ).toHaveLength(1);
      }
    });
  }
);

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the end of a native session while catch-up's context store is full",
  () => {
    const { service, harness, gated, begin, retirementChanges } = endingRig(RETRIED, {
      landingWaitMs: FULL_STORE_LANDING_WAIT_MS,
      requestTimeMs: FULL_STORE_REQUEST_TIME_MS,
    });

    // The first context's retirement waits on its connection until the second's is answered; the
    // service then finds its store full, as its full-bucket live tests fill it, reads the change
    // back until its bound has passed and answers the first unavailable, and the store has room
    // again before the retry.
    test("ending a session while catch-up answers one retirement unavailable and the retry success reports the unavailable answer and the retry's success, the same request under the same change id sent again after the answer's interval", async () => {
      const clock = drivenClock(START_MS);
      const gate = gated();
      const { sessions: contexts } = await begin(RETRIED, clock, {
        dial: (index) => (index === 0 ? gate.connect : undefined),
      });
      const first = present(RETRIED[0], "the first context").user;
      const second = present(RETRIED[1], "the second context").user;
      gate.hold("retire", { count: 1 });
      const endedAt = clock.now();
      const ending = endNativeSession(every(contexts));
      await until(
        "the second retirement answered while the first waits",
        () =>
          gate.held("retire").length === 1 &&
          service.requestsOf("retire", second)[0]?.answer !== undefined
      );
      const room = await fillRecords(harness());
      try {
        expect(gate.release("retire")).toBe(1);
        await until("the wait before the retry", () =>
          clock.pending().some((timer) => timer.ms === 1_000)
        );
      } finally {
        await room();
      }
      clock.advance(1_000);
      const report = await settled("the end", ending);
      const retried = report.contexts.find((context) => context.attempts.length === 2);
      const once = report.contexts.find((context) => context.attempts.length === 1);
      const requestId = retried?.attempts[0]?.requestId;
      expect<unknown>(retried).toEqual({
        context: first.ctx,
        attempts: [
          {
            type: "answer",
            requestId,
            sentAt: endedAt,
            answeredAt: endedAt,
            reply: {
              refusal: {
                change: expect.any(String),
                refused: "unavailable",
                retry_after_ms: 1_000,
              },
            },
          },
          {
            type: "answer",
            requestId,
            sentAt: endedAt + 1_000,
            answeredAt: endedAt + 1_000,
            reply: { result: expect.objectContaining({ change: expect.any(String) }) },
          },
        ],
        retired: true,
      });
      expect(once).toMatchObject({
        context: second.ctx,
        retired: true,
        attempts: [{ type: "answer", sentAt: endedAt }],
      });
      expect(service.requestsOf("retire", first).map((record) => record.requestId)).toEqual([
        requestId,
        requestId,
      ]);
      // One retirement, one change: its retry keeps the change id, which the answer names, and the
      // other context's retirement is a change of its own.
      const [change] = retirementChanges(first);
      expect(change).toMatch(/^[0-9a-f]{32}$/);
      expect(retirementChanges(first)).toEqual([change, change]);
      expect(retried?.attempts[0]).toMatchObject({ reply: { refusal: { change } } });
      expect(retried?.attempts[1]).toMatchObject({ reply: { result: { change } } });
      expect(retirementChanges(second)[0]).not.toBe(change);
    });
  }
);

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the end of a native session whose retirement record left ENVOY_NOTIFICATIONS",
  () => {
    const { service, harness, begin, retiredElsewhere, retirementChanges } = endingRig(REFUSED);

    // The first context's head is retired by another instance, and that retirement's record then
    // expires from ENVOY_NOTIFICATIONS, so the session's own retirement finds no record to answer
    // with; the second's head is collected. A retirement the service answers unavailable while it
    // proves the head landed again goes again after its interval.
    test("ending a session whose one retirement catch-up refuses retired with no position and another's refused unknown registers neither again, reports no gap and writes nothing more for either, and leaves each head as catch-up held it", async () => {
      const clock = drivenClock(START_MS);
      const { sessions: contexts, traces, hosts } = await begin(REFUSED, clock);
      const first = present(REFUSED[0], "the first context");
      const second = present(REFUSED[1], "the second context");
      const elsewhere = await retiredElsewhere(first.user);
      await collectHead(harness(), second.user, COLLECTED_MARKER_TTL);
      await expireThrough(harness(), elsewhere.seq);
      const heads = await Promise.all(REFUSED.map(({ user }) => readHead(harness(), user)));
      // A read that fails gives no head, which would match one that failed after the end.
      expect(heads.map(({ head }) => head?.status)).toEqual(["retired", undefined]);
      const publishedBefore = traces.map((trace) => trace.published.length);
      const registeredBefore = REFUSED.map(
        ({ user }) => service.requestsOf("register", user).length
      );
      const reportedBefore = hosts.map((host) => host.reports().length);
      const report = await endedOnRetries(endNativeSession(every(contexts)), clock);
      const refusals = ["retired", "unknown"] as const;
      for (const [index, { user }] of REFUSED.entries()) {
        const retirement = present(report.contexts[index], "a context's retirement");
        // The end's retirement, after the other instance's of the first context.
        const change = retirementChanges(user).at(-1);
        // The refusal alone, with no commit answer and so no position, after any retry.
        expect<unknown>(retirement.attempts.at(-1)).toMatchObject({
          type: "answer",
          reply: { refusal: { change, refused: refusals[index], retry_after_ms: 0 } },
        });
        expect(retirement.attempts.at(-1)).not.toHaveProperty("reply.result");
        for (const attempt of retirement.attempts.slice(0, -1)) {
          expect<unknown>(attempt).toMatchObject({
            reply: { refusal: { refused: "unavailable" } },
          });
        }
        expect(retirement.retired).toBe(index === 0);
        const trace = present(traces[index], "a context's trace");
        // The retirement alone: no tail check, no registration and no position write.
        expect(new Set(trace.published.slice(publishedBefore[index]))).toEqual(
          new Set([sessionServiceSubject("retire", user.sid, user.ctx)])
        );
        expect(service.requestsOf("register", user)).toHaveLength(registeredBefore[index] ?? 0);
        expect(present(hosts[index], "a context's host").reports()).toHaveLength(
          reportedBefore[index] ?? 0
        );
        expect(await readHead(harness(), user)).toEqual(present(heads[index], "a context's head"));
      }
    });
  }
);
