import { describe, expect, test } from "bun:test";
import {
  encodeRoleCatchupAnswer,
  encodeRoleClaimAnswer,
  encodeRoleEndAnswer,
  encodeRoleLeaseRead,
} from "@legion/contracts/envoy-native";
import { type Bench, MINUTE, OTHER_SESSION, REVIEWER, SESSION } from "../../test/native/role-bench";
import {
  epochOf,
  free,
  held,
  idle,
  newBench,
  runTo,
  takeOver,
  waits,
} from "../../test/native/role-cases";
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
const lapsedLeaseOf = (session: string, process: string, epoch: bigint) =>
  encodeRoleLeaseRead({
    result: "lease",
    holder: { ...holderIs(process), session, holder_state: "unresponsive" },
    holder_epoch: epoch,
  });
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

describe("a role that the host wants, and no claim brings it", () => {
  const isClaim = (text: string) => text.startsWith("claim");
  async function standsStillAfter(bench: Bench, seconds: number) {
    await bench.run(seconds - 1);
    expect(bench.hears()).toEqual([]);
    await bench.run(2);
    expect(bench.hears()).toEqual(["reviewer silent"]);
    await bench.run(3 * MINUTE);
    expect(bench.hears()).toEqual([]);
  }
  async function pendingWithAnotherProcess() {
    const bench = await idle();
    bench.service.give("reviewer", SESSION, "process-0");
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer pending"]);
    return bench;
  }

  for (const isLetGo of [true, false]) {
    test(`K10, sixth run: no claim has an answer, and the host hears that the role stands still two minutes after ${isLetGo ? "it has let the role go and asked for it again" : "its word"}`, async () => {
      const bench = await idle();
      bench.service.isSilentTo = isClaim;
      bench.program.mail.want(REVIEWER);
      if (isLetGo) {
        await bench.run(78);
        void bench.program.mail.release(REVIEWER, "release");
        bench.program.mail.want(REVIEWER);
      }
      await standsStillAfter(bench, 2 * MINUTE);
    });
  }

  test("K10, seventh run: each look names another process of this session, no claim after the first has an answer, and the host hears that the role stands still two minutes after the first of those claims", async () => {
    const bench = await pendingWithAnotherProcess();
    bench.service.isSilentTo = isClaim;
    while (bench.asked("claim").length < 2) await bench.run(0.1);
    await standsStillAfter(bench, 2 * MINUTE);
  });

  for (const isEarly of [false, true]) {
    test(`K10, eighth run: a look names another process of this session for the last time, each claim ${isEarly ? "since the first" : "after that"} is answered unavailable, and the host hears that the role stands still two minutes after that look`, async () => {
      const bench = await pendingWithAnotherProcess();
      const raw = encodeRoleClaimAnswer({ result: "unavailable", retry_after_ms: 10_000 });
      if (isEarly) answersWith(bench, { claim: () => raw });
      while (bench.asked("read").length === 0) await bench.run(0.1);
      answersWith(bench, { claim: () => raw });
      bench.service.isSilentTo = (text) => text.startsWith("read");
      await standsStillAfter(bench, 2 * MINUTE);
    });
  }
});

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
    expect(bench.hears()).toEqual(["reviewer silent"]);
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

const inTurn = (...answers: readonly (() => string)[]) => {
  let nth = 0;
  return () => answers[nth++ % answers.length]?.() ?? NO_LEASE;
};

async function askEachSecond(bench: Bench, seconds: number): Promise<void> {
  for (let nth = 0; nth < seconds; nth += 1) {
    void bench.program.mail.holder(REVIEWER);
    await bench.run(1);
  }
}

describe("each look shows the epoch that this session has just won as released", () => {
  for (const every of [1, 13, 30, 65]) {
    test(`rule 10: a look every ${every} seconds counts for the pauses, and none in the middle of a pause ends it`, async () => {
      const bench = newBench();
      bench.random = 0.999;
      let epoch = 100n;
      answersWith(bench, {
        claim: () => {
          epoch += 1n;
          return heldAs(epoch);
        },
        read: () => lease(undefined, epoch),
        catchup: () =>
          encodeRoleCatchupAnswer({
            result: "page",
            next: 0n,
            more: false,
            gap_at: null,
            copies: [],
          }),
      });
      bench.start();
      await bench.run(1);
      while (bench.now < 10 * MINUTE) {
        void bench.program.mail.holder(REVIEWER);
        await bench.run(every);
      }
      const afterAQuietMinute = every > 60 ? [60] : [];
      const pauses = [...afterAQuietMinute, 5, 10, 20, 40];
      const between = waits(bench.askedAt("claim")).slice(1);
      expect(between.length).toBeGreaterThan(6);
      between.forEach((wait, index) => {
        const pause = pauses[index] ?? 60;
        expect(wait).toBeGreaterThanOrEqual(pause);
        expect(wait).toBeLessThanOrEqual(pause * 1.25 + every + 0.1);
      });
      expect(bench.hears()).toEqual(["reviewer held"]);
    });
  }
});

describe("claims whose looks change from second to second", () => {
  test("rule 10: the looks name nobody and another session that has lapsed in turn, and each claim is refused in its own name", async () => {
    const bench = newBench();
    answersWith(bench, {
      claim: () => refusedFor("process-1"),
      read: inTurn(
        () => lease(undefined, 100n),
        () => lapsedLeaseOf(OTHER_SESSION, "process-9", 1n)
      ),
      catchup: () => encodeRoleCatchupAnswer({ result: "claim_again" }),
      release: () => DONE,
    });
    bench.start();
    await askEachSecond(bench, 5 * 60);
    const between = waits(bench.askedAt("claim"));
    const least = [0, 0, 5, 10, 20, 40, 60];
    expect(between.length).toBeGreaterThan(least.length);
    between.forEach((wait, index) => {
      expect(wait).toBeGreaterThanOrEqual(least[index] ?? 60);
    });
  });

  test("rule 10: a claim without an answer goes at most twice a minute in the end, though each look that names this session asks for a release", async () => {
    const bench = newBench();
    answersWith(bench, { claim: () => refusedFor("process-0") });
    bench.start();
    await bench.run(2);
    expect(bench.hears()).toEqual(["reviewer pending"]);
    answersWith(bench, {
      read: inTurn(
        () => lease(undefined, 100n),
        () => lease("process-1", 100n)
      ),
      release: () => DONE,
    });
    bench.service.isSilentTo = (text) => text.startsWith("claim");
    bench.forgetAsked();
    await askEachSecond(bench, 10 * 60);
    const between = waits(bench.askedAt("claim"));
    expect(bench.asked("release").length).toBeGreaterThan(10);
    const later = between.slice(8);
    expect(later.length).toBeGreaterThan(4);
    const pairs = later.slice(1).map((wait, index) => wait + (later[index] ?? 0));
    for (const pair of pairs) expect(pair).toBeGreaterThanOrEqual(60);
  });

  test("rule 10: the look for a claim by force confirms the hold after a held with an older epoch, and the soft claim after it counts", async () => {
    const bench = await held();
    const epoch = epochOf(bench);
    answersWith(bench, {
      claim: () => heldAs(1n),
      read: inTurn(
        () => lease(undefined, 1n),
        () => lease("process-1", epoch)
      ),
      release: () => encodeRoleEndAnswer({ result: "superseded" }),
    });
    bench.program.mail.take(REVIEWER);
    await bench.run(MINUTE);
    expect(bench.asked("claim").slice(0, 2)).toEqual([
      "claim reviewer hard seen 1",
      "claim reviewer soft",
    ]);
    expect(waits(bench.askedAt("claim"))).toEqual(about([0, 5, 10, 20]));
  });

  test("rule 10: a superseded leaves the pause as it is that a refusal in its own name has begun", async () => {
    const bench = await held();
    answersWith(bench, {
      claim: () => refusedFor("process-1"),
      catchup: () => SUPERSEDED,
      read: () => NO_LEASE,
    });
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    bench.service.store("m1");
    await bench.run(MINUTE);
    expect(waits(bench.askedAt("claim"))).toEqual(about([0, 5, 10, 20]));
  });

  test("rule 10: a loss that is told while the wish is open leaves the pause as it is", async () => {
    const bench = await held();
    answersWith(bench, { claim: () => refusedFor("process-1") });
    bench.program.mail.want(REVIEWER);
    await bench.run(20);
    bench.forgetAsked();
    takeOver(bench);
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([`reviewer lost to ${OTHER_SESSION}`]);
    expect(bench.askedAt("claim")[0]).toBeCloseTo(37, 0);
  });

  test("rule 10: every other late held changes nothing, and the tries after it still belong to the claim that counts", async () => {
    const bench = newBench();
    let epoch = 100n;
    let nth = 0;
    let isOut = false;
    const answeredAt: number[] = [];
    answersWith(bench, {
      read: () => lease(undefined, epoch),
      catchup: () => SUPERSEDED,
      release: () => DONE,
    });
    bench.service.isSilentTo = (text) => {
      if (!text.startsWith("claim")) return false;
      if (isOut) return true;
      isOut = true;
      nth += 1;
      const isOld = nth % 2 === 0;
      if (!isOld) epoch += 1n;
      const raw = heldAs(isOld ? 1n : epoch);
      bench.service.plan("claim", { answer: { raw, lateBy: 61_000 } });
      bench.clock.setTimer(61_000, () => {
        isOut = false;
        if (isOld) answeredAt.push(bench.now);
      });
      return false;
    };
    bench.start();
    await askEachSecond(bench, 20 * MINUTE);
    const claims = bench.askedAt("claim");
    const pauses = answeredAt.map((from) => (claims.find((at) => at > from) ?? Infinity) - from);
    const least = [0, 5, 10, 20, 40];
    expect(pauses.length).toBeGreaterThan(least.length);
    pauses.forEach((pause, index) => {
      expect(pause).toBeGreaterThanOrEqual(least[index] ?? 60);
    });
  });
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
