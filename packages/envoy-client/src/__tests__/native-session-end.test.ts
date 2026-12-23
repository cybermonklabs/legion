import { afterEach, describe, expect, test } from "bun:test";
import {
  decodeCatchup,
  sessionReplyPrefix,
  sessionServiceSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { connect as natsConnect } from "@nats-io/transport-node";
import { type CatchupStandIn, catchupStandIn, changeOf } from "../../test/native/catchup-stand-in";
import {
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { REGISTRATION_STREAM } from "../../test/native/frame-builders";
import { type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import { clusterHooks, START_MS, startSession, TOKEN } from "../../test/native/session-harness";
import { startStallProxy } from "../../test/stall-proxy";
import { CatchupClient } from "../native/catchup-client";
import { nativePeriods } from "../native/clock";
import { cryptoRandomBytes } from "../native/ids";
import { ContextInbox } from "../native/inbox";
import type { NativeSession } from "../native/session";
import { endNativeSession } from "../native/session-end";

// The end of a native session on the three-server cluster with the catch-up stand-in: one
// operation retires every context of a session at once, reports each answer with its send and
// answer time on the injected clock, the retried ones included, and then closes each context's
// connection; a suspension retires nothing; and once the end has begun, no tail answer or
// reconnect registers a context again. Every period is on a clock the row drives. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-session-end.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-end-host");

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

/** What a row reads of one context's connection: what the library published on it, what came on
 *  its context inbox, and the connection itself. */
interface Traced {
  readonly published: string[];
  readonly inbound: string[];
  connection(): NatsConnection;
}

/** A `connect` that records the subject of each publish the library makes on the connection and
 *  the text of each message its context inbox takes, after the library has taken it. */
function traced(user: NativeSessionUser): {
  readonly trace: Traced;
  readonly connect: (options: ConnectionOptions) => Promise<NatsConnection>;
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
      const connection = await natsConnect(options);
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

/** `value`, which the row needs: the row fails, naming `what`, where it is missing. */
function present<T>(value: T | undefined, what: string): T {
  if (value === undefined) throw new Error(`${what} is missing`);
  return value;
}

describe.skipIf(!nativeClusterEnabled)("the end of a native session", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [...ALL, ...RETRIED, ...FAILED, ...SUSPENDED, ...QUIET, ...RUNNING, ...REFUSED].map(
      (context) => context.user
    ),
  });
  const sessions: NativeSession[] = [];
  const inboxes: ContextInbox[] = [];
  let catchup: CatchupStandIn;

  const open = clusterHooks(cluster, {
    async ready(store) {
      catchup = await catchupStandIn({ connection: await store("catchup") });
    },
    async close() {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
      await catchup?.close().catch(() => {});
    },
  });

  afterEach(async () => {
    for (const inbox of inboxes.splice(0)) inbox.close();
    // A close waits for an end under way, and an end for its answers: a row that failed with an
    // answer held would otherwise hold its teardown until R.
    catchup.release();
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

  /** Starts every context of `contexts` on `clock`, each traced and with a host of its own, and
   *  waits until each has registered and its first read was answered. */
  async function begin(
    contexts: readonly SessionContext[],
    clock: DrivenClock,
    servers: (index: number) => readonly string[] | undefined = () => undefined
  ): Promise<{
    readonly sessions: NativeSession[];
    readonly traces: Traced[];
    readonly hosts: HostStandIn[];
  }> {
    const started: NativeSession[] = [];
    const traces: Traced[] = [];
    const hosts: HostStandIn[] = [];
    for (const [index, { token, user }] of contexts.entries()) {
      const { trace, connect } = traced(user);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const chosen = servers(index);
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
      started.push(session);
      traces.push(trace);
      hosts.push(host);
    }
    for (const { user } of contexts) {
      await until("the context's first read", () => catchup.requestsOf("catchup", user).length > 0);
    }
    return { sessions: started, traces, hosts };
  }

  /** The non-empty list of `contexts`, the end operation's argument. */
  function every(contexts: readonly NativeSession[]): [NativeSession, ...NativeSession[]] {
    const [first, ...rest] = contexts;
    if (first === undefined) throw new Error("no context to end");
    return [first, ...rest];
  }

  /** A catch-up client of `user`'s own, on a connection beside the library's. */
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

  test("ending a session of three contexts sends the three retirements before any answer comes, reports each answer with its send and answer time, and then closes each connection", async () => {
    const clock = drivenClock(START_MS);
    const { sessions: contexts, traces } = await begin(ALL, clock);
    catchup.hold("retire", 3);
    const ending = endNativeSession(every(contexts));
    await until("the three retirements", () =>
      ALL.every(({ user }) => catchup.requestsOf("retire", user).length === 1)
    );
    for (const trace of traces) expect(trace.connection().isClosed()).toBe(false);
    clock.advance(500);
    expect(catchup.release("retire")).toBe(3);
    const report = await settled("the end", ending);
    expect<unknown>(report).toEqual({
      session: "sess-end-all",
      contexts: ALL.map(({ user }) => ({
        context: user.ctx,
        attempts: [
          {
            type: "answer",
            requestId: catchup.requestsOf("retire", user)[0]?.request?.request_id,
            sentAt: START_MS,
            answeredAt: START_MS + 500,
            // The commit answer of the retirement's own change, naming the registration in force.
            reply: {
              result: expect.objectContaining({
                change: changeOf(catchup.requestsOf("retire", user)[0]),
                registration_seq: catchup.registered(user.sid, user.ctx)[0]?.commit
                  .registration_seq,
                registration_stream: REGISTRATION_STREAM,
              }),
            },
          },
        ],
        retired: true,
      })),
    });
    for (const trace of traces) expect(trace.connection().isClosed()).toBe(true);
    for (const context of contexts) {
      expect(await settled("the context's end", context.ended)).toEqual({ reason: "ended" });
    }
  });

  test("ending a session while catch-up answers one retirement unavailable and the retry success reports the unavailable answer and the retry's success, the same request under the same change id sent again after the answer's interval", async () => {
    const clock = drivenClock(START_MS);
    const { sessions: contexts } = await begin(RETRIED, clock);
    catchup.refuse("retire", { refused: "unavailable", retry_after_ms: 1_000 });
    const ending = endNativeSession(every(contexts));
    await until("both retirements", () =>
      RETRIED.every(({ user }) => catchup.requestsOf("retire", user).length === 1)
    );
    await until("the wait before the retry", () =>
      clock.pending().some((timer) => timer.ms === 1_000)
    );
    clock.advance(1_000);
    const report = await settled("the end", ending);
    const retried = report.contexts.find((context) => context.attempts.length === 2);
    const once = report.contexts.find((context) => context.attempts.length === 1);
    const requestId = retried?.attempts[0]?.requestId;
    expect<unknown>(retried).toEqual({
      context: expect.any(String),
      attempts: [
        {
          type: "answer",
          requestId,
          sentAt: START_MS,
          answeredAt: START_MS,
          reply: {
            refusal: { change: expect.any(String), refused: "unavailable", retry_after_ms: 1_000 },
          },
        },
        {
          type: "answer",
          requestId,
          sentAt: START_MS + 1_000,
          answeredAt: START_MS + 1_000,
          reply: { result: expect.objectContaining({ change: expect.any(String) }) },
        },
      ],
      retired: true,
    });
    expect(once).toMatchObject({ retired: true, attempts: [{ type: "answer", sentAt: START_MS }] });
    const user = present(
      RETRIED.find((context) => context.user.ctx === retried?.context)?.user,
      "the retried context"
    );
    const sent = catchup.requestsOf("retire", user);
    expect(sent.map((record) => record.request?.request_id)).toEqual([requestId, requestId]);
    // One retirement, one change: its retry keeps the change id, which the answer names, and the
    // other context's retirement is a change of its own.
    const change = changeOf(sent[0]);
    expect(change).toMatch(/^[0-9a-f]{32}$/);
    expect(sent.map(changeOf)).toEqual([change, change]);
    expect(retried?.attempts[0]).toMatchObject({ reply: { refusal: { change } } });
    expect(retried?.attempts[1]).toMatchObject({ reply: { result: { change } } });
    const other = present(
      RETRIED.find((context) => context.user.ctx === once?.context)?.user,
      "the context retired at once"
    );
    expect(changeOf(catchup.requestsOf("retire", other)[0])).not.toBe(change);
  });

  test("ending a session while one retirement fails with a Services error answer reports the failure, and the failed context still answers its tail check as registered", async () => {
    const clock = drivenClock(START_MS);
    const { sessions: contexts } = await begin(FAILED, clock);
    catchup.refuse("retire", { serviceError: "bad_request" });
    const report = await settled("the end", endNativeSession(every(contexts)));
    const failed = report.contexts.find((context) => !context.retired);
    const retired = report.contexts.find((context) => context.retired);
    expect(failed).toEqual({
      context: expect.any(String),
      attempts: [
        {
          type: "answer",
          requestId: expect.stringMatching(/^[0-9a-f]{32}$/),
          sentAt: START_MS,
          answeredAt: START_MS,
          reply: { serviceError: "bad_request" },
        },
      ],
      retired: false,
    });
    const userOf = (context: string | undefined) =>
      present(FAILED.find(({ user }) => user.ctx === context)?.user, `context ${context}`);
    const tail = async (user: NativeSessionUser) => {
      const client = await clientOf(user);
      return settled("a tail check", client.send("tail", client.newRequestId(), {}));
    };
    expect(await tail(userOf(failed?.context))).toMatchObject({
      type: "answer",
      value: { result: expect.objectContaining({ tail_seq: expect.any(Number) }) },
    });
    expect(await tail(userOf(retired?.context))).toMatchObject({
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
    const client = await clientOf(user);
    expect(
      await settled("a tail check", client.send("tail", client.newRequestId(), {}))
    ).toMatchObject({
      type: "answer",
      value: { result: expect.objectContaining({ tail_seq: expect.any(Number) }) },
    });
    expect(catchup.requestsOf("retire", user)).toEqual([]);
  });

  test("ending a session while one retirement's answer is held and another has completed, with a retired and an unknown tail answer and a reconnect's recovery still pending, sends no registration during or after the end, and then closes the connections", async () => {
    const clock = drivenClock(START_MS);
    const [server0, server1] = cluster.urls;
    // The first context's connection goes through a proxy to server 0, whose close makes nats.js
    // reconnect to server 1.
    const proxy = await startStallProxy(present(server0, "server 0").replace(/^nats:\/\//, ""));
    const second1 = present(server1, "server 1");
    const { sessions: contexts, traces } = await begin(QUIET, clock, (index) =>
      index === 0 ? [proxy.url, second1] : undefined
    );
    const first = present(QUIET[0], "the first context");
    const second = present(QUIET[1], "the second context");
    const firstTrace = present(traces[0], "the first context's trace");
    const secondTrace = present(traces[1], "the second context's trace");
    catchup.tailState(first.user.sid, first.user.ctx, { state: "retired", retirementSeq: 7 });
    catchup.tailState(second.user.sid, second.user.ctx, { state: "unknown" });
    catchup.hold("tail", 3);
    const tails = (user: NativeSessionUser) => catchup.requestsOf("tail", user).length;
    const firstTails = tails(first.user);
    const secondTails = tails(second.user);
    clock.advance(periods.heartbeatMs);
    await until(
      "the heartbeat's tail checks",
      () => tails(first.user) === firstTails + 1 && tails(second.user) === secondTails + 1
    );
    // The reconnect's recovery asks a new tail answer, which the stand-in holds too.
    await proxy.close();
    await until("the reconnect's tail check", () => tails(first.user) === firstTails + 2);

    catchup.hold("retire");
    const publishedBefore = [firstTrace.published.length, secondTrace.published.length];
    const registeredBefore = QUIET.map(({ user }) => catchup.requestsOf("register", user).length);
    const ending = endNativeSession(every(contexts));
    await until("both retirements", () =>
      QUIET.every(({ user }) => catchup.requestsOf("retire", user).length === 1)
    );
    const firstAnswers = firstTrace.inbound.filter(isTailAnswer).length;
    const secondAnswers = secondTrace.inbound.filter(isTailAnswer).length;
    expect(catchup.release("tail")).toBe(3);
    // The server drops an answer to a request of a connection that has closed since, so the first
    // context's inbox takes at least its reconnect's answer, `retired`; the second takes its
    // heartbeat's, `unknown`.
    await until(
      "the held tail answers taken by the contexts' inboxes",
      () =>
        firstTrace.inbound.filter(isTailAnswer).length > firstAnswers &&
        secondTrace.inbound.filter(isTailAnswer).length > secondAnswers
    );
    for (const trace of traces) expect(trace.connection().isClosed()).toBe(false);
    expect(catchup.release("retire")).toBe(1);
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
      expect(catchup.requestsOf("register", user)).toHaveLength(registeredBefore[index] ?? 0);
    }
  });

  test("a running session given the same retired and unknown tail answers registers each context again", async () => {
    const clock = drivenClock(START_MS);
    await begin(RUNNING, clock);
    const registeredBefore = RUNNING.map(({ user }) => catchup.requestsOf("register", user).length);
    const first = present(RUNNING[0], "the first context");
    const second = present(RUNNING[1], "the second context");
    catchup.tailState(first.user.sid, first.user.ctx, { state: "retired", retirementSeq: 7 });
    catchup.tailState(second.user.sid, second.user.ctx, { state: "unknown" });
    clock.advance(periods.heartbeatMs);
    for (const [index, { user }] of RUNNING.entries()) {
      await until(
        "the context registered again",
        () => catchup.requestsOf("register", user).length === (registeredBefore[index] ?? 0) + 1
      );
    }
  });

  test("ending a session whose one retirement catch-up refuses retired with no position and another's refused unknown registers neither again, reports no gap, writes nothing more for either, and leaves each head as catch-up holds it", async () => {
    const clock = drivenClock(START_MS);
    const { sessions: contexts, traces, hosts } = await begin(REFUSED, clock);
    const first = present(REFUSED[0], "the first context");
    const second = present(REFUSED[1], "the second context");
    catchup.tailState(first.user.sid, first.user.ctx, { state: "retired", retirementSeq: 7 });
    catchup.refuseRetirement(first.user.sid, first.user.ctx, "retired");
    catchup.tailState(second.user.sid, second.user.ctx, { state: "unknown" });
    const publishedBefore = traces.map((trace) => trace.published.length);
    const registeredBefore = REFUSED.map(({ user }) => catchup.requestsOf("register", user).length);
    const report = await settled("the end", endNativeSession(every(contexts)));
    expect(report.contexts.map((context) => context.attempts.at(-1))).toMatchObject([
      { reply: { refusal: { refused: "retired", retry_after_ms: 0 } } },
      { reply: { refusal: { refused: "unknown", retry_after_ms: 0 } } },
    ]);
    for (const [index, { user }] of REFUSED.entries()) {
      const trace = present(traces[index], "a context's trace");
      // The retirement alone: no tail check, no registration and no position write.
      expect(trace.published.slice(publishedBefore[index])).toEqual([
        sessionServiceSubject("retire", user.sid, user.ctx),
      ]);
      expect(catchup.requestsOf("register", user)).toHaveLength(registeredBefore[index] ?? 0);
      expect(present(hosts[index], "a context's host").reports()).toEqual([]);
    }
    const tail = async (user: NativeSessionUser) => {
      const client = await clientOf(user);
      return settled("a tail check", client.send("tail", client.newRequestId(), {}));
    };
    expect(await tail(first.user)).toMatchObject({
      type: "answer",
      value: { challenge: { challenge: { reason: "retired", retirement: { seq: 7 } } } },
    });
    expect(await tail(second.user)).toMatchObject({
      type: "answer",
      value: { challenge: { challenge: { reason: "unknown" } } },
    });
  });
});
