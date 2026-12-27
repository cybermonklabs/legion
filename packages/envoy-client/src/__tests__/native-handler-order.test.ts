import { afterEach, describe, expect, test } from "bun:test";
import {
  decodeCatchup,
  type EnvoyNativePosition,
  parseNatsTimeStamp,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { deadLettersOf, watchPositionTimes } from "../../test/native/catchup-records";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import {
  type NativeSessionUser,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { drivenClock } from "../../test/native/driven-clock";
import { writeGenerationKey } from "../../test/native/generation-key";
import {
  answered,
  called,
  type HostStandIn,
  hostStandIn,
  shown,
} from "../../test/native/host-stand-in";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  copyStoredAt,
  fence,
  observe,
  observedEach,
  positionWhen,
  readPosition,
  requestsAnswered,
  START_MS,
  type StoredCopy,
  serverOf,
  sessionUser,
  startSession,
  storeCopy,
  watchPosition,
} from "../../test/native/session-harness";
import { type NativePeriods, nativePeriods } from "../native/clock";
import type { HandleOutcome, NativeHost } from "../native/host";
import type { AgentStreamControl, NativeSession } from "../native/session";

// The order of a native context's handle calls on the three-server cluster, with the catch-up
// service (test/native/catchup-service.ts) and a host whose durable record is a file and which
// holds the calls a row names open until the row answers them: the cases of the handle-order
// check. Up to 16 calls of the context's own copies are out at once, started in stored order,
// their receipts are written in stored order, a refused copy's dead letter is durable before the
// position passes it, and after a wait to one copy no later copy starts until the retry period,
// when the calls go again from that copy. The rows (after a crash) are cases 1 and 3 of the
// after-crash check, whose role case is in native-roles-retention.test.ts, and whose gap report is
// in native-gap-markers.test.ts. The service answers a dead letter once it is durable, so
// a row that keeps one out holds its request on the session's connection (`connectionGate`). Run
// it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 src/__tests__/native-handler-order.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-handler-order-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const REFUSED = sessionUser("sess-order-refused");
const LIMIT = sessionUser("sess-order-limit");
const WAIT = sessionUser("sess-order-wait");
const PATIENT = sessionUser("sess-order-patient");
const MISANSWERED = sessionUser("sess-order-misanswered");
const CRASHED = sessionUser("sess-order-crashed");

const HOUR_MS = 60 * 60 * 1000;

/** The body of a copy that holds no envelope, which the library dead-letters. */
const NOT_AN_ENVELOPE = new TextEncoder().encode("no envelope");

/** Checks every case's rule on `writes`: mailbox_seq never decreases. */
function expectNonDecreasing(writes: readonly EnvoyNativePosition[]): void {
  const seqs = writes.map((write) => write.mailbox_seq);
  expect(seqs).toEqual([...seqs].sort((a, b) => a - b));
}

/** Where in `host`'s events copy `key` of `sid` first took `step`, or -1. */
function stepAt(host: HostStandIn, sid: string, key: string, step: "called" | "answered"): number {
  return host
    .events()
    .findIndex((event) => event.session === sid && event.key === key && event.step === step);
}

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the order of a native context's handle calls",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [REFUSED, LIMIT, WAIT, PATIENT, MISANSWERED, CRASHED],
      catchup: service,
    });
    const periods = nativePeriods();
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;

    const open = clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        await writeGenerationKey(harness);
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
      },
    });

    afterEach(async () => {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    /** A session of `user` on a driven clock and a host of its own that holds the calls `hold`
     *  names, dialing the harness's server alone so a fence through it follows every frame the
     *  session was sent before, through `gate` where one is given. The host's record is in
     *  `directory`, one of its own unless given, and `handle` takes the place of its handling. */
    async function begin(
      user: NativeSessionUser,
      hold: boolean | readonly string[],
      options: {
        readonly gate?: ConnectionGate;
        readonly directory?: string;
        /** Where the driven clock starts: START_MS unless given. */
        readonly start?: number;
        readonly periods?: NativePeriods;
        readonly handle?: (host: HostStandIn) => NativeHost["handle"];
      } = {}
    ) {
      const { gate } = options;
      const clock = drivenClock(options.start ?? START_MS);
      const host = hostStandIn({
        directory: options.directory ?? hostDirectory(),
        now: () => clock.now(),
      });
      host.holdCalls(hold);
      const controls: AgentStreamControl[] = [];
      const session = await startSession({
        cluster,
        user,
        clock,
        host: options.handle === undefined ? host : { ...host, handle: options.handle(host) },
        minter: host,
        periods: options.periods ?? periods,
        controls,
        servers: [serverOf(harness)],
        ...(gate === undefined ? {} : { connect: gate.connect }),
      });
      sessions.push(session);
      return { clock, host, controls, session };
    }

    /** Stores `count` copies on `user`'s mailbox, in order. */
    async function storeCopies(user: NativeSessionUser, count: number): Promise<StoredCopy[]> {
      const copies: StoredCopy[] = [];
      for (let index = 1; index <= count; index += 1) {
        copies.push(await storeCopy(cluster, harness, user, { label: `copy ${index}` }));
      }
      return copies;
    }

    test("(a) copies 1, 2 and 3, copy 2 one the library refuses: the host gets the calls of 1 and 3 in order and none of 2, copy 3's call goes on while copy 2's dead letter is out, the dead letter is durable before mailbox_seq reaches 2, and mailbox_seq reaches 3", async () => {
      const one = await storeCopy(cluster, harness, REFUSED, { label: "copy 1" });
      const two = await storeCopy(cluster, harness, REFUSED, {
        label: "copy 2",
        envelope: NOT_AN_ENVELOPE,
      });
      const three = await storeCopy(cluster, harness, REFUSED, { label: "copy 3" });
      const gate = connectionGate();
      gate.hold("deadletter");
      const watch = await watchPositionTimes(harness, REFUSED);
      try {
        const { host } = await begin(REFUSED, false, { gate });
        const held = await until("copy 2's dead letter sent", () => gate.held("deadletter").at(0));
        expect(decodeCatchup("CatchupDeadLetterRequest", held.data)).toMatchObject({
          mailbox_seq: two.seq,
        });
        // Copy 3 is handled while the dead letter is out: its call went on beside the dead letter,
        // and its receipt waits behind copy 2's.
        await until("copy 3 answered", () =>
          answered(host, REFUSED.sid, three.digest).includes("applied")
        );
        expect(watch.writes.filter((write) => write.position.mailbox_seq >= two.seq)).toEqual([]);
        expect(gate.release("deadletter")).toBe(1);
        // The registration's marker, stored after copy 3, activates the context and moves
        // mailbox_seq past it.
        await positionWhen(harness, REFUSED, "mailbox_seq past copy 3", (position) => {
          return position.mailbox_seq >= three.seq;
        });
        const [letter, ...more] = await deadLettersOf(harness, REFUSED);
        expect(more).toEqual([]);
        expect(letter?.record.mailbox_seq).toBe(two.seq);
        expect(watch.at(letter?.storedAt ?? 0n)?.mailbox_seq ?? 0).toBeLessThan(two.seq);
        expect(called(host, REFUSED.sid)).toEqual([one.digest, three.digest]);
        expect(shown(host, REFUSED.sid)).toEqual([one.digest, three.digest]);
        const copyWrites = watch.writes
          .filter((write) => ["handled", "repeat", "refused"].includes(write.position.outcome))
          .map((write) => [write.position.outcome, write.position.mailbox_seq]);
        expect(copyWrites).toEqual([
          ["handled", one.seq],
          ["refused", two.seq],
          ["handled", three.seq],
        ]);
        expectNonDecreasing(watch.writes.map((write) => write.position));
      } finally {
        gate.release("deadletter");
        watch.stop();
      }
    });

    test("(b) 17 copies stored at once, copy 1's answer held: calls 1 to 16 start in stored order with no wait for an earlier answer, call 17 starts only once copy 1 is answered, no position reaches copy 1 before that, and mailbox_seq reaches 17", async () => {
      const copies = await storeCopies(LIMIT, 17);
      const first = copies[0] as StoredCopy;
      const seventeenth = copies[16] as StoredCopy;
      const watch = await watchPosition(harness, LIMIT);
      try {
        const seen = await observe(cluster, open, LIMIT);
        const { clock, host, controls } = await begin(LIMIT, [first.digest]);
        await until("sixteen calls started", () => called(host, LIMIT.sid).length >= 16);
        expect(called(host, LIMIT.sid)).toEqual(copies.slice(0, 16).map((copy) => copy.digest));
        expect(host.heldCalls()).toEqual([first.digest]);
        await until("calls 2 to 16 answered", () =>
          copies.slice(1, 16).every((copy) => answered(host, LIMIT.sid, copy.digest).length === 1)
        );
        // The copies, stored before the session started, reach it in its read's catch-up frames.
        await until("the read's frames on the live subject", () =>
          observedEach(
            seen,
            copies.map((copy) => copy.seq),
            "catchup"
          )
        );
        // A heartbeat's answer has the session look for a call to start, now that 15 are answered.
        await requestsAnswered(clock, periods);
        clock.advance(periods.heartbeatMs);
        await requestsAnswered(clock, periods);
        await fence(harness, LIMIT.sid, controls);
        expect(called(host, LIMIT.sid)).not.toContain(seventeenth.digest);
        expect(watch.writes.filter((write) => write.mailbox_seq >= first.seq)).toEqual([]);
        host.answerHeld(first.digest);
        // The registration's marker, stored after copy 17, activates the context and moves
        // mailbox_seq past it.
        await positionWhen(harness, LIMIT, "mailbox_seq past copy 17", (position) => {
          return position.mailbox_seq >= seventeenth.seq;
        });
        expect(called(host, LIMIT.sid)).toEqual(copies.map((copy) => copy.digest));
        expect(stepAt(host, LIMIT.sid, first.digest, "answered")).toBeLessThan(
          stepAt(host, LIMIT.sid, seventeenth.digest, "called")
        );
        expectNonDecreasing(watch.writes);
      } finally {
        watch.stop();
      }
    });

    test("(c) a wait to copy k while k+1 and k+2 are open: the host answers those wait too, copy k+3, stored before the retry period ends, does not start, nothing is called again before that period, and after it k to k+3 are called in order and mailbox_seq reaches k+3", async () => {
      const [k, next, last] = (await storeCopies(WAIT, 3)) as [StoredCopy, StoredCopy, StoredCopy];
      const watch = await watchPosition(harness, WAIT);
      try {
        const { clock, host, controls } = await begin(WAIT, true);
        await until("three calls held open", () => host.heldCalls().length === 3);
        expect(host.heldCalls()).toEqual([k.digest, next.digest, last.digest]);
        host.answerHeld(k.digest, "wait");
        for (const copy of [k, next, last]) {
          await until("the copy answered wait", () =>
            answered(host, WAIT.sid, copy.digest).includes("wait")
          );
        }
        const seen = await observe(cluster, open, WAIT);
        const later = await storeCopy(cluster, harness, WAIT, { label: "copy k+3" });
        await until("copy k+3 on the live subject", () => observedEach(seen, [later.seq]));
        await fence(harness, WAIT.sid, controls);
        await until("the host retry armed", () =>
          clock.pending().some((timer) => timer.ms === periods.hostRetryMs)
        );
        expect(called(host, WAIT.sid)).not.toContain(later.digest);
        const mark = host.events().length;
        clock.advance(periods.hostRetryMs - 1);
        expect(called(host, WAIT.sid, mark)).toEqual([]);
        clock.advance(1);
        await until("the four calls held open", () => host.heldCalls().length === 4);
        expect(called(host, WAIT.sid, mark)).toEqual([
          k.digest,
          next.digest,
          last.digest,
          later.digest,
        ]);
        host.holdCalls(false);
        for (const key of host.heldCalls()) host.answerHeld(key);
        await positionWhen(harness, WAIT, "mailbox_seq at copy k+3", (position) => {
          return position.mailbox_seq === later.seq;
        });
        expect(shown(host, WAIT.sid)).toEqual([k.digest, next.digest, last.digest, later.digest]);
        expectNonDecreasing(watch.writes);
      } finally {
        watch.stop();
      }
    });

    test("(after a crash 1) the host answers wait until 73 hours after the copy's stored time: the library asks again each time with that stored time, sends no dead letter and moves no position, and the copy passes once the host applies it", async () => {
      const hourly = nativePeriods({
        heartbeatMs: 240 * HOUR_MS,
        presenceMs: 240 * HOUR_MS,
        hostRetryMs: HOUR_MS,
      });
      const storedTimes: bigint[] = [];
      const { clock, host } = await begin(PATIENT, false, {
        start: Date.now(),
        periods: hourly,
        handle: (stand) => (copy) => {
          storedTimes.push(copy.storedAtNs);
          return stand.handle(copy);
        },
      });
      await positionWhen(harness, PATIENT, "the context activated", (p) => p.activated === true);
      await requestsAnswered(clock, hourly);
      host.authorityUnavailable(true);
      const copy = await storeCopy(cluster, harness, PATIENT, { label: "waits" });
      const storedAt = parseNatsTimeStamp(await copyStoredAt(harness, copy.seq)) as bigint;
      const waits = () => answered(host, PATIENT.sid, copy.digest).length;
      const askAgain = async () => {
        const retry = await until("the host's retry armed", () =>
          clock.pending().find((timer) => timer.ms === HOUR_MS)
        );
        clock.advance(retry.dueAt - clock.now());
      };
      await until("the first wait", () => waits() === 1);
      for (let asked = 2; clock.now() < Number(storedAt / 1_000_000n) + 73 * HOUR_MS; asked += 1) {
        await askAgain();
        await until(`wait ${asked}`, () => waits() === asked);
      }
      expect(waits()).toBeGreaterThan(73);
      expect(new Set(answered(host, PATIENT.sid, copy.digest))).toEqual(new Set(["wait"]));
      expect(new Set(storedTimes)).toEqual(new Set([storedAt]));
      expect(service.requestsOf("deadletter", PATIENT)).toEqual([]);
      const position = await readPosition(harness, PATIENT);
      expect(position?.position.mailbox_seq).toBeLessThan(copy.seq);
      host.authorityUnavailable(false);
      await askAgain();
      await positionWhen(harness, PATIENT, "the copy passed", (p) => p.mailbox_seq === copy.seq);
      expect(shown(host, PATIENT.sid)).toEqual([copy.digest]);
    });

    test("(after a crash 1, another answer) an answer that handle does not have is an error: the session ends, no dead letter goes out, no position passes the copy, and it comes again at the next start", async () => {
      const directory = hostDirectory();
      const { session } = await begin(MISANSWERED, false, {
        directory,
        handle: () => () => Promise.resolve("expired" as unknown as HandleOutcome),
      });
      const copy = await storeCopy(cluster, harness, MISANSWERED, { label: "misanswered" });
      const end = await settled("the session's end", session.ended);
      expect(end.reason).toBe("failed");
      expect(service.requestsOf("deadletter", MISANSWERED)).toEqual([]);
      const position = await readPosition(harness, MISANSWERED);
      expect(position?.position.mailbox_seq).toBeLessThan(copy.seq);
      const { host } = await begin(MISANSWERED, false, { directory });
      await until("the copy again", () => shown(host, MISANSWERED.sid).includes(copy.digest));
    });

    test("(after a crash 3) a session killed while its host has three messages and has answered none: after the start all three come again in stored order, each call starting without an answer to the one before, and the position passes each only once every earlier one is answered", async () => {
      const copies = await storeCopies(CRASHED, 3);
      const digests = copies.map((copy) => copy.digest);
      const [first, second, third] = copies as [StoredCopy, StoredCopy, StoredCopy];
      const directory = hostDirectory();
      const killed = await begin(CRASHED, true, { directory });
      await until("the three calls out", () => killed.host.heldCalls().length === 3);
      await killed.session.close();
      expect((await readPosition(harness, CRASHED))?.position.mailbox_seq ?? 0).toBeLessThan(
        first.seq
      );

      const watch = await watchPosition(harness, CRASHED);
      try {
        const mark = killed.host.events().length;
        const { clock, host, controls } = await begin(CRASHED, true, { directory });
        await until("the three calls again", () => host.heldCalls().length === 3);
        expect(called(host, CRASHED.sid, mark)).toEqual(digests);
        host.answerHeld(third.digest);
        host.answerHeld(second.digest);
        await until(
          "the later two answered",
          () =>
            answered(host, CRASHED.sid, second.digest).length === 1 &&
            answered(host, CRASHED.sid, third.digest).length === 1
        );
        await fence(harness, CRASHED.sid, controls);
        await requestsAnswered(clock, periods);
        expect((await readPosition(harness, CRASHED))?.position.mailbox_seq).toBeLessThan(
          first.seq
        );
        host.answerHeld(first.digest);
        await positionWhen(harness, CRASHED, "all three passed", (p) => p.mailbox_seq >= third.seq);
        expect(digests.flatMap((digest) => answered(host, CRASHED.sid, digest))).toEqual([
          "applied",
          "applied",
          "applied",
        ]);
        expect([...shown(host, CRASHED.sid)].sort()).toEqual([...digests].sort());
        expectNonDecreasing(watch.writes);
      } finally {
        watch.stop();
      }
    });
  }
);
