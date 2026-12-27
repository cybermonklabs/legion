import { afterEach, describe, expect, test } from "bun:test";
import { decodeCatchup, type EnvoyNativePosition } from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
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
  fence,
  observe,
  observedEach,
  positionWhen,
  requestsAnswered,
  serverOf,
  sessionUser,
  START_MS,
  startSession,
  storeCopy,
  type StoredCopy,
  watchPosition,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import type { AgentStreamControl, NativeSession } from "../native/session";

// The order of a native context's handle calls on the three-server cluster, with the catch-up
// service (test/native/catchup-service.ts) and a host whose durable record is a file and which
// holds the calls a row names open until the row answers them: the cases of the handle-order
// check. Up to 16 calls of the context's own copies are out at once, started in stored order,
// their receipts are written in stored order, a refused copy's dead letter is durable before the
// position passes it, and after a wait to one copy no later copy starts until the retry period,
// when the calls go again from that copy. The service answers a dead letter once it is durable, so
// a row that keeps one out holds its request on the session's connection (`connectionGate`). Run
// it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 src/__tests__/native-handler-order.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-handler-order-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const REFUSED = sessionUser("sess-order-refused");
const LIMIT = sessionUser("sess-order-limit");
const WAIT = sessionUser("sess-order-wait");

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
      sessions: [REFUSED, LIMIT, WAIT],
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
     *  session was sent before, through `gate` where one is given. */
    async function begin(
      user: NativeSessionUser,
      hold: boolean | readonly string[],
      gate?: ConnectionGate
    ) {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      host.holdCalls(hold);
      const controls: AgentStreamControl[] = [];
      const session = await startSession({
        cluster,
        user,
        clock,
        host,
        periods,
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
        const { host } = await begin(REFUSED, false, gate);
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
  }
);
