import { describe, expect, test } from "bun:test";
import {
  encodeRoleCatchupAnswer,
  encodeRoleClaimAnswer,
  encodeRoleEndAnswer,
  encodeRoleLeaseRead,
} from "@legion/contracts/envoy-native";
import { type Bench, MINUTE, REVIEWER, SESSION } from "../../test/native/role-bench";
import { epochOf, free, held, newBench, runTo, waits } from "../../test/native/role-cases";
import type { Verb } from "../../test/native/role-service";

const NO_LEASE = encodeRoleLeaseRead({ result: "no_lease" });
const DONE = encodeRoleEndAnswer({ result: "done" });
const SUPERSEDED = encodeRoleCatchupAnswer({ result: "superseded" });
const PAUSES = [5, 10, 20, 40, 60, 60, 60];
const about = (seconds: readonly number[]) => seconds.map((at) => expect.closeTo(at, 0));

const holderIs = (process: string) =>
  ({
    session: SESSION,
    client_instance_id: process,
    holder_state: "live",
    last_seen: null,
    handed_back: false,
  }) as const;
const lease = (process: string | undefined, epoch: bigint) =>
  encodeRoleLeaseRead({
    result: "lease",
    holder: process === undefined ? null : holderIs(process),
    holder_epoch: epoch,
  });
const heldAs = (epoch: bigint) => encodeRoleClaimAnswer({ result: "held", holder_epoch: epoch });
const refusedFor = (process: string) =>
  encodeRoleClaimAnswer({
    result: "refused",
    reason: "held_by_other",
    holder: holderIs(process),
  });

function answersWith(bench: Bench, answers: Partial<Record<Verb, () => string>>): void {
  bench.service.instead = (verb) => answers[verb]?.();
}

describe("the pauses of claims that follow each other", () => {
  test("K10, 4: each claim is answered held for an epoch that is over, after 61 seconds in which its repeats have no answer", async () => {
    const bench = await held();
    const old = heldAs(epochOf(bench));
    bench.service.loseLeases();
    const firstTries: number[] = [];
    let isOut = false;
    bench.service.isSilentTo = (text) => {
      if (!text.startsWith("claim")) return false;
      if (isOut) return true;
      isOut = true;
      firstTries.push(bench.now);
      bench.service.plan("claim", { answer: { raw: old, lateBy: 61_000 } });
      bench.clock.setTimer(61_000, () => {
        isOut = false;
      });
      return false;
    };
    answersWith(bench, { read: () => NO_LEASE, release: () => DONE });
    await runTo(bench, 14 * MINUTE);
    expect(waits(firstTries).map((wait) => wait - 61)).toEqual(about(PAUSES));
    expect(bench.hears()).toEqual([]);
  });

  for (const [what, process] of [
    ["this process", "process-1"],
    ["nobody", undefined],
  ] as const) {
    test(`K10, 5: each look names ${what} with the epoch from before the loss, and the host asks each second`, async () => {
      const bench = await held();
      const old = epochOf(bench);
      let epoch = old + 1n;
      answersWith(bench, {
        read: () => lease(process, old),
        claim: () => {
          epoch += 1n;
          return heldAs(epoch);
        },
        catchup: () =>
          encodeRoleCatchupAnswer({
            result: "page",
            next: 0n,
            more: false,
            gap_at: null,
            copies: [],
          }),
      });
      bench.program.loseConnection();
      await bench.run(1);
      bench.forgetAsked();
      const from = bench.now;
      while (bench.now < from + 10 * MINUTE) {
        void bench.program.mail.holder(REVIEWER);
        await bench.run(1);
      }
      const fromTheNextLook = PAUSES.map((wait) => wait + 1);
      expect(waits(bench.askedAt("claim")).slice(0, 7)).toEqual(about(fromTheNextLook));
      expect(bench.asked("claim").length).toBeLessThanOrEqual(13);
      expect(bench.hears()).toEqual([]);
    });
  }

  for (const [which, isOlder] of [
    ["a lower epoch", true],
    ["a higher epoch", false],
  ] as const) {
    test(`K2, 3: each claim is held, the mail is superseded, and the look names the process before with ${which}`, async () => {
      const bench = newBench();
      let epoch = 100n;
      answersWith(bench, {
        claim: () => {
          epoch += 2n;
          return heldAs(epoch);
        },
        catchup: () => SUPERSEDED,
        read: () => lease("process-0", isOlder ? 1n : epoch + 1n),
      });
      bench.start();
      await bench.run(10 * MINUTE);
      expect(waits(bench.askedAt("claim")).slice(0, 7)).toEqual(about(PAUSES));
      expect(bench.asked("claim").length).toBeLessThanOrEqual(13);
    });
  }

  for (const random of [0, 0.999]) {
    for (const isCrossing of [false, true]) {
      test(`K2, 4: each look says nobody ${isCrossing ? "after the next claim went out" : "between the claims"}, each claim is refused in the name of the process before, and the longest pauses are ${random === 0 ? "exact" : "a quarter longer"}`, async () => {
        const bench = newBench();
        bench.random = random;
        const refusal = refusedFor("process-0");
        const nobody = lease(undefined, 1n);
        answersWith(bench, { claim: () => refusal, read: () => lease("process-0", 1n) });
        bench.start();
        void bench.program.mail.holder(REVIEWER);
        await bench.run(1);
        const late = <T>(fault: T) => Array.from({ length: 400 }, () => fault);
        if (isCrossing) {
          bench.service.plan("read", ...late({ answer: { raw: nobody, lateBy: 5_500 } }));
          bench.service.plan("claim", ...late({ answer: { raw: refusal, lateBy: 1_000 } }));
        } else {
          answersWith(bench, { claim: () => refusal, read: () => nobody });
        }
        const from = bench.now;
        while (bench.now < from + 20 * MINUTE) {
          void bench.program.mail.holder(REVIEWER);
          await bench.run(1);
        }
        const between = waits(bench.askedAt("claim"));
        const least = [5, 10, 20, 40, 60];
        between.forEach((wait, index) => {
          expect(wait).toBeGreaterThanOrEqual(least[index] ?? 60);
        });
        expect(bench.asked("claim").length).toBeGreaterThan(12);
        expect(bench.hears()).toEqual(["reviewer pending"]);
      });
    }
  }
});

describe("a look after a superseded names this session with an older epoch", () => {
  for (const [what, request] of [
    ["has no answer at first", { request: "lost" }],
    [
      "is told to wait 20 seconds",
      { answer: { raw: '{"protocol":1,"result":"unavailable","retry_after_ms":20000}' } },
    ],
  ] as const) {
    test(`K3, 3: its release ${what}, the host hears of no loss, and the claim goes after it`, async () => {
      const bench = newBench();
      const before = bench.service.give("reviewer", SESSION, "process-1");
      free(bench);
      bench.start();
      await bench.run(2);
      expect(bench.hears()).toEqual(["reviewer held"]);
      expect(epochOf(bench)).toBeGreaterThan(before.epoch);
      bench.service.role("reviewer").restore(before);
      bench.service.plan("release", request);
      bench.forgetAsked();
      bench.service.store("m1", { push: false });
      bench.program.mail.push("reviewer", bench.service.role("reviewer").epoch);
      await bench.run(MINUTE);
      const release = `release reviewer release ${before.epoch}`;
      expect(bench.asked("claim", "read", "release")).toEqual([
        "read reviewer",
        release,
        release,
        "claim reviewer soft",
      ]);
      expect(bench.hears()).toEqual(["m1, maybe again"]);
      expect(bench.service.role("reviewer").hold?.session).toBe(SESSION);
    });
  }
});
