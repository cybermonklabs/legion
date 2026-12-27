import { afterEach, describe, expect, test } from "bun:test";
import { SUBJECT_MAX_BYTES } from "@legion/contracts";
import {
  CATCHUP_LIMITS,
  CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
  decodeCatchup,
  decodeCatchupTopicText,
  decodeEnvoyContextCommitAnswer,
  decodeEnvoyContextRefusal,
  envoyContextStagedKey,
  envoyContextTopicKey,
  envoyTopicDigest,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import {
  type CatchupRequestRecord,
  type CatchupStandIn,
  catchupStandIn,
  changeOf,
  type ServedVerb,
} from "../../test/native/catchup-stand-in";
import { failHistoryRead } from "../../test/native/catchup-states";
import {
  type NativeSessionUser,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { headRecords } from "../../test/native/context-heads";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { hostStandIn } from "../../test/native/host-stand-in";
import { takesServiceRows, takesStandInRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  PROJECT,
  positionWhen,
  requestsAnswered,
  START_MS,
  sessionUser,
  startSession,
} from "../../test/native/session-harness";
import { rowDrivesRetries } from "../../test/native/unavailable-retries";
import { nativePeriods } from "../native/clock";
import type { NativeSession } from "../native/session";

// The store's answers to a context's requests on the three-server cluster with the catch-up
// stand-in: a change, a part request and a tail check answered unavailable with the 10 s of a hold
// on the context; a registration's part request answered unavailable with the wait until the
// context's byte budget refills, after the stand-in stored its first items; a follow whose landing
// wait timed out, answered unavailable with its commit stored; and a follow in parts whose commit
// is refused text_missing. The library sends nothing again before an interval ends, then a change
// or a part request under the same change id, which takes effect once, and a tail check as a new
// attempt. On the catch-up service (test/native/catchup-service.ts), in a cluster of its own, a
// follow over a registration that resolves unavailable is answered unavailable with the service's
// own retry, and the library sends it again after that retry under the same change id. A
// registration refused text_missing or authority_missing is native-merged-view-changes.test.ts's.
// Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-store-answers.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-store-answers-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });
const onService = takesServiceRows ? catchupGate.describe : describe.skip;

const DAY_MS = 24 * 60 * 60 * 1000;
/** No heartbeat and no presence put falls inside a row's moves of the clock. */
const periods = nativePeriods({ heartbeatMs: DAY_MS, presenceMs: DAY_MS });

/** The interval a hold on a context refuses its change, part request or tail check with: the
 *  hold's renewal period. */
const HOLD_MS = 10_000;
/** The wait a byte budget spent partway names, until the context's balance is above 0 again. No
 *  period of the session is this long, so a wait of it on the clock is the retry's. */
const REFILL_MS = 6_700;
/** How many items of the registration's first part request the spent budget admits. */
const ADMITTED = 3;

/** The topic every row's host follows when its context first registers. */
const SEED = `notifications.issue.${PROJECT}.${PROJECT}-1`;
const TOPIC_A = `notifications.issue.${PROJECT}.${PROJECT}-2`;
/** 256 topics of SUBJECT_MAX_BYTES each: no one request of a change holds them, so a follow or a
 *  registration of them goes as part requests and its manifest. */
const TOPICS = Array.from({ length: CATCHUP_LIMITS.topics }, (_, i) => {
  const prefix = `notifications.${String(i).padStart(3, "0")}.`;
  return prefix + "x".repeat(SUBJECT_MAX_BYTES - prefix.length);
});

const HELD_CHANGE = sessionUser("sess-answers-held-change");
const HELD_PART = sessionUser("sess-answers-held-part");
const HELD_TAIL = sessionUser("sess-answers-held-tail");
const HEARTBEATS = sessionUser("sess-answers-heartbeats");
const TWO_REFUSED = sessionUser("sess-answers-two-refused");
const BUDGET = sessionUser("sess-answers-budget");
const LANDING = sessionUser("sess-answers-landing");
const TEXT = sessionUser("sess-answers-text-missing");
const UNRESOLVED = sessionUser("sess-answers-unresolved");

/** The keys the items of the part requests of `records` store, in order, as
 *  `envoy_context_records` names them. */
function keysOf(user: NativeSessionUser, records: readonly CatchupRequestRecord[]): string[] {
  return records.flatMap(({ part }) =>
    (part?.items ?? []).map((item) =>
      item.kind === "topic_text"
        ? envoyContextTopicKey(
            user.sid,
            user.ctx,
            envoyTopicDigest(decodeCatchupTopicText(item.bytes))
          )
        : envoyContextStagedKey(user.sid, user.ctx, part?.change ?? "", item.index)
    )
  );
}

/** The topic texts the part requests of `records` carry, in order. */
function textsOf(records: readonly CatchupRequestRecord[]): string[] {
  return records.flatMap(({ part }) =>
    (part?.items ?? [])
      .filter((item) => item.kind === "topic_text")
      .map((item) => decodeCatchupTopicText(item.bytes))
  );
}

/**
 * Holds that a context sent `sent` requests of a kind, which `count` counts now, the last refused
 * with a wait of `ms`, and sends none again before that wait ends: the wait is armed, and once the
 * clock stands 1 ms short of its end the wait is still armed and no request more was sent. Then
 * the clock moves the last 1 ms.
 */
async function nothingSentBefore(
  clock: DrivenClock,
  harness: NatsConnection,
  count: () => number,
  sent: number,
  ms: number
): Promise<void> {
  await requestsAnswered(clock, periods);
  expect(count()).toBe(sent);
  expect(clock.pending()).toContainEqual({ dueAt: clock.now() + ms, ms });
  clock.advance(ms - 1);
  // A request the move set off goes out in the turns before the round trip's answer.
  await settled("a round trip of the harness's connection", harness.flush());
  await requestsAnswered(clock, periods);
  expect(count()).toBe(sent);
  expect(clock.pending()).toContainEqual({ dueAt: clock.now() + 1, ms });
  clock.advance(1);
}

describe.skipIf(!takesStandInRows)("the store's unavailable and missing answers", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [HELD_CHANGE, HELD_PART, HELD_TAIL, HEARTBEATS, TWO_REFUSED, BUDGET, LANDING, TEXT],
  });
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;

  clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({ connection: await store("catchup") });
    },
    async close() {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
      await catchup?.close().catch(() => {});
    },
  });

  afterEach(async () => {
    catchup.release();
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

  /** `user`'s session on a driven clock, its host following `follows`, and a probe that throws
   *  once the session stopped, so a wait on it ends at once. */
  async function start(
    user: NativeSessionUser,
    follows: readonly string[],
    own: Parameters<typeof nativePeriods>[0] = {}
  ): Promise<{
    readonly clock: DrivenClock;
    readonly session: NativeSession;
    readonly running: () => void;
  }> {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now(), follows });
    const session = await startSession({
      cluster,
      user,
      clock,
      host,
      periods: { ...periods, ...own },
    });
    sessions.push(session);
    let stopped: string | undefined;
    void session.ended.then((end) => {
      stopped = end.reason === "failed" ? `failed: ${String(end.error)}` : end.reason;
    });
    return {
      clock,
      session,
      running: () => {
        if (stopped !== undefined) throw new Error(`the session stopped: ${stopped}`);
      },
    };
  }

  /** `user`'s session, its host following SEED, once its first read is answered and no request
   *  of it waits for an answer. */
  async function begin(user: NativeSessionUser) {
    const started = await start(user, [SEED]);
    await until("the context's first read", () => {
      started.running();
      return catchup.requestsOf("catchup", user).length > 0;
    });
    await requestsAnswered(started.clock, periods);
    return started;
  }

  /** `nothingSentBefore` of `user`'s requests of `verb`, as the stand-in counts them. */
  function sendsNothingBefore(
    clock: DrivenClock,
    user: NativeSessionUser,
    verb: ServedVerb,
    sent: number,
    ms: number
  ): Promise<void> {
    return nothingSentBefore(clock, harness, () => catchup.requestsOf(verb, user).length, sent, ms);
  }

  test("a follow answered unavailable with the 10 s of a hold on its context is sent again only once those 10 s have passed, under the same change id and a new request id, and takes effect once", async () => {
    const { sid, ctx } = HELD_CHANGE;
    const { clock, session } = await begin(HELD_CHANGE);
    catchup.refuse("follow", { refused: "unavailable", retry_after_ms: HOLD_MS });
    const following = session.follow([TOPIC_A]);
    await until("the follow refused", () => catchup.contextRefusals(sid, ctx).length === 1);
    await sendsNothingBefore(clock, HELD_CHANGE, "follow", 1, HOLD_MS);
    const commit = await settled("the follow", following);

    const sent = catchup.requestsOf("follow", HELD_CHANGE);
    expect(sent).toHaveLength(2);
    expect(sent.map(changeOf)).toEqual([commit.change, commit.change]);
    expect(sent[1]?.request?.request_id).not.toBe(sent[0]?.request?.request_id);
    expect(catchup.contextRefusals(sid, ctx)).toEqual([
      { change: commit.change, refused: "unavailable", retry_after_ms: HOLD_MS },
    ]);
    expect(catchup.applied(sid, ctx)).toEqual([
      { verb: "follow", topics: [TOPIC_A], answer: commit },
    ]);
    expect(catchup.follows(sid, ctx)).toEqual([SEED, TOPIC_A]);
  });

  test("a part request of a follow in parts answered unavailable with the 10 s of a hold stores nothing and is sent again only once those 10 s have passed, the same part under the same change id; the follow then stores each text once and takes effect once", async () => {
    const { sid, ctx } = HELD_PART;
    const { clock, session } = await begin(HELD_PART);
    catchup.refuse("follow", { refused: "unavailable", retry_after_ms: HOLD_MS });
    const following = session.follow(TOPICS);
    await until(
      "the first part request refused",
      () => catchup.contextRefusals(sid, ctx).length === 1
    );
    expect(catchup.keysStored(sid, ctx)).toEqual([]);
    await sendsNothingBefore(clock, HELD_PART, "follow", 1, HOLD_MS);
    const commit = await settled("the follow", following);

    const sent = catchup.requestsOf("follow", HELD_PART);
    expect(sent[0]?.part?.items.length).toBeGreaterThan(0);
    expect(sent[1]?.part).toEqual(sent[0]?.part);
    expect(new Set(sent.map(changeOf))).toEqual(new Set([commit.change]));
    expect(catchup.contextRefusals(sid, ctx)).toEqual([
      { change: commit.change, refused: "unavailable", retry_after_ms: HOLD_MS },
    ]);
    // After the refused part, one pass: each part once, its manifest last.
    const pass = sent.slice(1);
    expect(pass.filter((record) => record.manifest !== undefined)).toHaveLength(1);
    expect(pass.at(-1)?.manifest).toMatchObject({ change: commit.change, kind: "follow" });
    expect(textsOf(pass)).toEqual(TOPICS);
    expect(catchup.keysStored(sid, ctx)).toEqual(keysOf(HELD_PART, pass));
    expect(catchup.applied(sid, ctx)).toEqual([{ verb: "follow", topics: TOPICS, answer: commit }]);
  });

  test("a tail check answered unavailable with the 10 s of a hold is asked again only once those 10 s have passed, as a new attempt under a new request id, and the context is read once it is answered", async () => {
    catchup.refuse("tail", { code: "unavailable", retry_after_ms: HOLD_MS });
    const { clock, running } = await start(HELD_TAIL, [SEED]);
    await until("the first tail check", () => {
      running();
      return catchup.requestsOf("tail", HELD_TAIL).length > 0;
    });
    await sendsNothingBefore(clock, HELD_TAIL, "tail", 1, HOLD_MS);
    expect(catchup.requestsOf("catchup", HELD_TAIL)).toEqual([]);
    await until("the tail check asked again", () => {
      running();
      return catchup.requestsOf("tail", HELD_TAIL).length === 2;
    });
    await until("the context's first read", () => {
      running();
      return catchup.requestsOf("catchup", HELD_TAIL).length > 0;
    });

    const [first, again] = catchup.requestsOf("tail", HELD_TAIL);
    expect(first?.request?.request_id).toMatch(/^[0-9a-f]{32}$/);
    expect(again?.request?.request_id).toMatch(/^[0-9a-f]{32}$/);
    expect(again?.request?.request_id).not.toBe(first?.request?.request_id);
  });

  test("a heartbeat that falls due inside the interval of a tail check answered unavailable sends no tail check before the interval ends, and one goes once it has ended", async () => {
    const heartbeatMs = 4_000;
    const { clock, running } = await start(HEARTBEATS, [SEED], { heartbeatMs });
    await until("the context's first read", () => {
      running();
      return catchup.requestsOf("catchup", HEARTBEATS).length > 0;
    });
    await requestsAnswered(clock, periods);
    const sent = () => catchup.requestsOf("tail", HEARTBEATS).length;
    const before = sent();
    catchup.refuse("tail", { code: "unavailable", retry_after_ms: HOLD_MS });
    clock.advance(heartbeatMs);
    await until("the heartbeat's tail check", () => sent() === before + 1);
    await sendsNothingBefore(clock, HEARTBEATS, "tail", before + 1, HOLD_MS);
    await until("a tail check once the interval ended", () => sent() === before + 2);
    await requestsAnswered(clock, periods);
    expect(sent()).toBe(before + 2);
  });

  test("two tail checks out at once and refused with two intervals: no tail check goes before the later interval ends, and then one goes for both", async () => {
    const heartbeatMs = 1_700;
    const { clock, running } = await start(TWO_REFUSED, [SEED], { heartbeatMs });
    await until("the context's first read", () => {
      running();
      return catchup.requestsOf("catchup", TWO_REFUSED).length > 0;
    });
    await requestsAnswered(clock, periods);
    const sent = () => catchup.requestsOf("tail", TWO_REFUSED).length;
    const before = sent();
    catchup.refuse("tail", { code: "unavailable", retry_after_ms: 4_000 });
    catchup.refuse("tail", { code: "unavailable", retry_after_ms: HOLD_MS });
    catchup.hold("tail", 2);
    clock.advance(heartbeatMs);
    await until("the first heartbeat's tail check", () => sent() === before + 1);
    clock.advance(heartbeatMs);
    await until("the second heartbeat's tail check", () => sent() === before + 2);
    catchup.release("tail");
    await sendsNothingBefore(clock, TWO_REFUSED, "tail", before + 2, HOLD_MS);
    await until("a tail check once both intervals ended", () => sent() === before + 3);
    await requestsAnswered(clock, periods);
    expect(sent()).toBe(before + 3);
  });

  test("a part request of a registration in parts answered unavailable with the wait until its byte budget refills, after the stand-in stored its first items, is sent again only once that wait has passed, the same part under the same change id; its retry stores the remaining keys, no key is stored twice, and the registration lands once", async () => {
    const { sid, ctx } = BUDGET;
    catchup.refuse("register", {
      refused: "unavailable",
      retry_after_ms: REFILL_MS,
      admitted: ADMITTED,
    });
    const { clock, running } = await start(BUDGET, TOPICS);
    await until("the first part request refused", () => {
      running();
      return catchup.contextRefusals(sid, ctx).length === 1;
    });
    const refused = catchup.requestsOf("register", BUDGET);
    expect(refused[0]?.part?.items.length).toBeGreaterThan(ADMITTED);
    expect(catchup.keysStored(sid, ctx)).toEqual(keysOf(BUDGET, refused).slice(0, ADMITTED));
    await sendsNothingBefore(clock, BUDGET, "register", 1, REFILL_MS);
    const [registered] = await until("the registration answered", () => {
      running();
      const committed = catchup.registered(sid, ctx);
      return committed.length > 0 ? committed : undefined;
    });

    // The refused registration's manifest met the new context's challenge, and the one that
    // acknowledges it, a new change, landed.
    const all = catchup.requestsOf("register", BUDGET);
    const change = changeOf(all[0]) ?? "";
    expect(change).toMatch(/^[0-9a-f]{32}$/);
    const sent = all.filter((record) => changeOf(record) === change);
    const acknowledging = all.slice(sent.length);
    expect(new Set(acknowledging.map(changeOf)).size).toBe(1);
    expect(acknowledging.at(-1)?.manifest).toMatchObject({ acknowledges: { reason: "unknown" } });
    expect(sent[1]?.part).toEqual(sent[0]?.part);
    expect(catchup.contextRefusals(sid, ctx)).toEqual([
      { change, refused: "unavailable", retry_after_ms: REFILL_MS },
    ]);
    // After the refused part, one pass: each part once, its manifest last.
    const pass = sent.slice(1);
    expect(pass.filter((record) => record.manifest !== undefined)).toHaveLength(1);
    expect(pass.at(-1)?.manifest).toMatchObject({ change, kind: "registration" });
    const stored = catchup.keysStored(sid, ctx);
    expect(new Set(stored).size).toBe(stored.length);
    expect(stored.slice(0, keysOf(BUDGET, pass).length)).toEqual(keysOf(BUDGET, pass));
    expect(registered?.commit.change).toBe(changeOf(acknowledging[0]) ?? "");
    const position = await positionWhen(
      harness,
      BUDGET,
      "the context registered",
      (written) => written.registration_seq === registered?.commit.registration_seq
    );
    expect(position.registration_stream).toBe(registered?.commit.registration_stream as string);
    expect(catchup.registered(sid, ctx)).toHaveLength(1);
  });

  test("a follow whose landing wait timed out, answered unavailable with its commit stored, is sent again only once the interval has passed, under the same change id, and the retry finds that commit: the follow takes effect once", async () => {
    const { sid, ctx } = LANDING;
    const { clock, session } = await begin(LANDING);
    catchup.refuse("follow", {
      refused: "unavailable",
      retry_after_ms: CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
      committed: true,
    });
    const following = session.follow([TOPIC_A]);
    await until("the follow refused", () => catchup.contextRefusals(sid, ctx).length === 1);
    const [landed] = catchup.applied(sid, ctx);
    await sendsNothingBefore(clock, LANDING, "follow", 1, CATCHUP_UNAVAILABLE_RETRY_AFTER_MS);
    const commit = await settled("the follow", following);

    const sent = catchup.requestsOf("follow", LANDING);
    expect(sent).toHaveLength(2);
    expect(sent.map(changeOf)).toEqual([commit.change, commit.change]);
    expect(sent[1]?.request?.request_id).not.toBe(sent[0]?.request?.request_id);
    expect(commit).toEqual(landed?.answer as typeof commit);
    expect(catchup.applied(sid, ctx)).toEqual([
      { verb: "follow", topics: [TOPIC_A], answer: commit },
    ]);
    expect(catchup.follows(sid, ctx)).toEqual([SEED, TOPIC_A]);
  });

  test("a follow in parts whose commit is refused text_missing stores every text again and commits again under the same change id, which takes effect once", async () => {
    const { sid, ctx } = TEXT;
    const { session } = await begin(TEXT);
    const forgotten = TOPICS[0] as string;
    catchup.forgetBeforeManifest(sid, ctx, { topic: forgotten });
    const commit = await settled("the follow", session.follow(TOPICS));

    const sent = catchup.requestsOf("follow", TEXT);
    expect(new Set(sent.map(changeOf))).toEqual(new Set([commit.change]));
    expect(catchup.contextRefusals(sid, ctx)).toEqual([
      { change: commit.change, refused: "text_missing", retry_after_ms: 0 },
    ]);
    // Two passes, each every text and then the manifest: the second stored again the text the
    // first commit missed.
    const end = sent.findIndex((record) => record.manifest !== undefined);
    const passes = [sent.slice(0, end + 1), sent.slice(end + 1)];
    for (const pass of passes) {
      expect(pass.filter((record) => record.manifest !== undefined)).toHaveLength(1);
      expect(pass.at(-1)?.manifest).toMatchObject({ change: commit.change, kind: "follow" });
      expect(textsOf(pass)).toEqual(TOPICS);
    }
    const key = envoyContextTopicKey(sid, ctx, envoyTopicDigest(forgotten));
    expect(catchup.keysStored(sid, ctx).filter((stored) => stored === key)).toHaveLength(2);
    expect(catchup.applied(sid, ctx)).toEqual([{ verb: "follow", topics: TOPICS, answer: commit }]);
    expect(catchup.follows(sid, ctx)).toEqual([SEED, ...TOPICS]);
  });
});

onService("a follow over an unavailable registration, on the catch-up service", () => {
  const service = catchupService(clusterDirectory);
  const cluster = nativeCluster(clusterDirectory, { sessions: [UNRESOLVED], catchup: service });
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;

  clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
    },
    async close() {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    },
  });

  test("a follow over a registration that resolves unavailable is answered unavailable with the service's retry, sent again only once that retry has passed, under the same change id and a new request id, and takes effect once", async () => {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({
      directory: hostDirectory(),
      now: () => clock.now(),
      follows: [SEED],
    });
    const session = await startSession({ cluster, user: UNRESOLVED, clock, host, periods });
    sessions.push(session);
    // The row times the retry of the `unavailable` it makes the service answer.
    rowDrivesRetries(clock);
    await until("the context's first read", () => service.requestsOf("catchup", UNRESOLVED)[0]);
    await requestsAnswered(clock, periods);
    const restore = await failHistoryRead(harness);
    const following = session.follow([TOPIC_A]);
    const [refused] = await until("the follow answered", () => {
      const asked = service.requestsOf("follow", UNRESOLVED);
      return asked[0]?.answer === undefined ? undefined : asked;
    });
    await restore();
    await nothingSentBefore(
      clock,
      harness,
      () => service.requestsOf("follow", UNRESOLVED).length,
      1,
      CATCHUP_UNAVAILABLE_RETRY_AFTER_MS
    );
    const commit = await settled("the follow", following);

    const sent = service.requestsOf("follow", UNRESOLVED);
    expect(sent).toHaveLength(2);
    expect(
      sent.map(
        (request) => decodeCatchup("CatchupFollowRequest", JSON.stringify(request.body)).change
      )
    ).toEqual([commit.change, commit.change]);
    expect(sent[1]?.requestId).not.toBe(sent[0]?.requestId);
    expect(decodeEnvoyContextRefusal(refused?.answer ?? "")).toEqual({
      change: commit.change,
      refused: "unavailable",
      retry_after_ms: CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
    });
    const answer = await until("the retry's answer observed", () => sent[1]?.answer);
    expect(decodeEnvoyContextCommitAnswer(answer)).toEqual(commit);
    // A record that repeats the head in force names its change's revision; only the commit's own
    // record names none.
    const commits = (await headRecords(harness, UNRESOLVED))
      .flatMap(({ head }) => (head === undefined ? [] : [head]))
      .filter((head) => head.change.id === commit.change && head.change.identity.revision === null);
    expect(commits).toHaveLength(1);
    expect(new Set(commits[0]?.follows)).toEqual(new Set([SEED, TOPIC_A].map(envoyTopicDigest)));
  });
});
