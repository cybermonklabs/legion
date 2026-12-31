import { describe, expect, test } from "bun:test";
import { encodeRoleClaimAnswer, encodeRoleLeaseRead } from "@legion/contracts/envoy-native";
import { type Bench, MINUTE, OTHER_SESSION, REVIEWER, SESSION } from "../../test/native/role-bench";
import {
  epochOf,
  FOURTH_SESSION,
  free,
  held,
  heldWithOpen,
  newBench,
  runTo,
  THIRD_SESSION,
  takeOver,
  waits,
} from "../../test/native/role-cases";

const LOST = "reviewer lost to ";
const lease = (session: string, process: string, epoch: bigint) =>
  encodeRoleLeaseRead({
    result: "lease",
    holder: {
      session,
      client_instance_id: process,
      holder_state: "live",
      last_seen: null,
      handed_back: false,
    },
    holder_epoch: epoch,
  });
const OWN_REFUSAL = encodeRoleClaimAnswer({
  result: "refused",
  reason: "held_by_other",
  holder: {
    session: SESSION,
    client_instance_id: "process-1",
    holder_state: "live",
    last_seen: null,
    handed_back: false,
  },
});
const told = (seconds: number) => ({
  answer: { raw: `{"protocol":1,"result":"unavailable","retry_after_ms":${seconds * 1_000}}` },
});
const holdOf = (bench: Bench) => bench.service.role("reviewer").hold;
const about = (seconds: readonly number[]) => seconds.map((at) => expect.closeTo(at, 0));

async function heldAfter(session: string, process = "other") {
  const bench = newBench();
  const before = bench.service.give("reviewer", session, process);
  free(bench);
  bench.start();
  await bench.run(2);
  expect(bench.hears()).toEqual(["reviewer held"]);
  expect(epochOf(bench)).toBeGreaterThan(before.epoch);
  bench.forgetAsked();
  return { bench, before };
}

describe("a look that names an older lease while this session holds the role", () => {
  test("K3: it names another session, one soft claim goes, and its refusal ends the hold", async () => {
    const { bench, before } = await heldAfter(OTHER_SESSION);
    bench.service.role("reviewer").restore(before);
    await runTo(bench, 5 * MINUTE);
    expect(bench.asked("claim", "read").slice(0, 2)).toEqual([
      "read reviewer",
      "claim reviewer soft",
    ]);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    expect(holdOf(bench)).toBe(before);
  });

  test("K3: it names nobody, and the soft claim takes the role anew", async () => {
    const { bench, before } = await heldAfter(OTHER_SESSION);
    const { epoch } = bench.service.role("reviewer");
    bench.service.role("reviewer").restore(before);
    free(bench);
    await runTo(bench, 2 * MINUTE);
    expect(bench.asked("claim", "read")).toEqual(["read reviewer", "claim reviewer soft"]);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(epochOf(bench)).toBeGreaterThan(epoch);
    expect(bench.hears()).toEqual([]);
  });

  test("K3: it names another process of this session, and the role is pending after the claim", async () => {
    const { bench, before } = await heldAfter(SESSION, "process-0");
    bench.service.role("reviewer").restore(before);
    await runTo(bench, 91);
    expect(bench.asked("claim", "read")).toEqual(["read reviewer", "claim reviewer soft"]);
    expect(bench.hears()).toEqual(["reviewer pending"]);
  });

  for (const [who, session, process] of [
    ["another session", OTHER_SESSION, "other"],
    ["this session itself", SESSION, "process-1"],
  ] as const) {
    test(`K3: each look names ${who}, the hold stands, and one soft claim goes for each look`, async () => {
      const { bench, before } = await heldAfter(OTHER_SESSION);
      const old = lease(session, process, before.epoch);
      bench.service.instead = (verb) => (verb === "read" ? old : undefined);
      await runTo(bench, 5 * MINUTE);
      expect(bench.asked("claim", "read", "release")).toEqual(
        Array(3).fill(["read reviewer", "claim reviewer soft"]).flat()
      );
      expect(bench.hears()).toEqual([]);
    });
  }

  test("rule 2: a look from before the hold was known names an older lease, and no claim goes for it", async () => {
    const bench = newBench();
    bench.random = 0.99;
    const before = bench.service.give("reviewer", OTHER_SESSION);
    free(bench);
    bench.start({ roles: [] });
    await bench.run(1);
    bench.service.plan("claim", { answer: { lateBy: 5_500 } });
    bench.service.plan("read", {
      answer: { raw: lease(OTHER_SESSION, "other", before.epoch) },
      request: { lateBy: 1_000 },
    });
    bench.program.mail.want(REVIEWER);
    void bench.program.mail.holder(REVIEWER);
    await runTo(bench, MINUTE);
    expect(bench.asked("claim", "read")).toEqual(["claim reviewer soft", "read reviewer"]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("K3: the host claims by force with an epoch, and no soft claim goes beside that claim", async () => {
    const { bench, before } = await heldAfter(OTHER_SESSION);
    bench.service.role("reviewer").restore(before);
    bench.service.plan("claim", told(60));
    bench.program.mail.take(REVIEWER, before.epoch);
    await bench.run(1);
    void bench.program.mail.holder(REVIEWER);
    await runTo(bench, 50);
    const claim = `claim reviewer hard seen ${before.epoch}`;
    expect(bench.asked("claim", "read")).toEqual([claim, "read reviewer"]);
    await runTo(bench, 80);
    expect(bench.asked("claim")).toEqual([claim, claim]);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("K3: the claim by force is answered after such a look, and no soft claim follows it", async () => {
    const { bench, before } = await heldAfter(OTHER_SESSION);
    bench.random = 0.99;
    bench.service.plan("claim", { answer: { lateBy: 5_500 } });
    bench.service.plan("read", { answer: { raw: lease(OTHER_SESSION, "other", before.epoch) } });
    bench.program.mail.take(REVIEWER, before.epoch);
    void bench.program.mail.holder(REVIEWER);
    await bench.run(80);
    expect(bench.asked("claim", "read")).toEqual([
      `claim reviewer hard seen ${before.epoch}`,
      "read reviewer",
    ]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("K3: the host claims by force without an epoch, the look names nobody, and the claim names the older epoch", async () => {
    const { bench, before } = await heldAfter(OTHER_SESSION);
    bench.service.role("reviewer").restore(before);
    free(bench);
    bench.program.mail.take(REVIEWER);
    await bench.run(MINUTE);
    expect(bench.asked("claim", "read")).toEqual([
      "read reviewer",
      `claim reviewer hard seen ${before.epoch}`,
    ]);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  for (const isHeld of [true, false]) {
    test(`K3: the host claims by force without an epoch, the look names another session, and the soft claim is ${isHeld ? "held" : "refused"}`, async () => {
      const { bench, before } = await heldAfter(OTHER_SESSION);
      const old = lease(OTHER_SESSION, "other", before.epoch);
      if (isHeld) bench.service.instead = (verb) => (verb === "read" ? old : undefined);
      else bench.service.role("reviewer").restore(before);
      bench.program.mail.take(REVIEWER);
      await bench.run(MINUTE);
      expect(bench.asked("claim", "read")).toEqual(["read reviewer", "claim reviewer soft"]);
      expect(bench.hears()).toEqual([isHeld ? "reviewer held" : `${LOST}${OTHER_SESSION}`]);
    });
  }
});

describe("a look that names an older lease while this session does not hold the role", () => {
  test("rule 2: the host claims by force without an epoch, and hears of the session that the look names", async () => {
    const { bench, before } = await heldAfter(THIRD_SESSION);
    takeOver(bench);
    await bench.run(1);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    bench.service.role("reviewer").restore(before);
    bench.forgetAsked();
    bench.program.mail.take(REVIEWER);
    await bench.run(MINUTE);
    expect(bench.asked("claim", "read")).toEqual(["read reviewer"]);
    expect(bench.hears()).toEqual([`${LOST}${THIRD_SESSION}`]);
    expect(holdOf(bench)).toBe(before);
  });

  const refusedByThird = async (lookIsLateBy?: number) => {
    const bench = newBench();
    bench.random = 0.99;
    const before = bench.service.give("reviewer", FOURTH_SESSION);
    bench.service.give("reviewer", OTHER_SESSION);
    bench.start({ roles: [] });
    await bench.run(1);
    void bench.program.mail.holder(REVIEWER);
    await runTo(bench, 2);
    bench.service.plan("claim", { request: { lateBy: 5_500 } });
    if (lookIsLateBy !== undefined) {
      const raw = lease(FOURTH_SESSION, "other", before.epoch);
      bench.service.plan("read", { request: { lateBy: lookIsLateBy }, answer: { raw } });
    }
    bench.program.mail.want(REVIEWER);
    if (lookIsLateBy !== undefined) void bench.program.mail.holder(REVIEWER);
    await runTo(bench, 7.4);
    return { bench, before };
  };

  test("rule 2: a refusal has named one session, and a look that goes out after it names another", async () => {
    const { bench, before } = await refusedByThird();
    bench.service.give("reviewer", THIRD_SESSION);
    await runTo(bench, 10);
    expect(bench.hears()).toEqual([`${LOST}${THIRD_SESSION}`]);
    bench.service.role("reviewer").restore(before);
    await runTo(bench, 2 * MINUTE);
    expect(bench.hears()).toEqual([`${LOST}${FOURTH_SESSION}`]);
  });

  for (const [when, lateBy] of [
    ["before", 100],
    ["after", 1_000],
  ] as const) {
    for (const [who, session] of [
      ["a new holder", THIRD_SESSION],
      ["the holder known by then", OTHER_SESSION],
    ] as const) {
      test(`rule 2: a claim is refused in the name of ${who}, and a look from before the refusal is answered ${when} it`, async () => {
        const { bench } = await refusedByThird(lateBy);
        if (session !== OTHER_SESSION) bench.service.give("reviewer", session);
        await runTo(bench, MINUTE);
        expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
        expect(bench.hears()).toEqual([`${LOST}${session}`]);
      });
    }
  }

  test("K3: a claim that goes out after a higher epoch is known is answered held with a lower one", async () => {
    const bench = await held();
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    takeOver(bench);
    await bench.run(1);
    bench.hears();
    bench.service.role("reviewer").restore(before);
    bench.forgetAsked();
    bench.program.mail.want(REVIEWER);
    await bench.run(MINUTE);
    expect(bench.asked("claim", "release")).toEqual([
      "claim reviewer soft",
      `release reviewer release ${before.epoch}`,
      "claim reviewer soft",
    ]);
    expect(bench.hears()).toEqual(["reviewer held"]);
    expect(epochOf(bench)).toBeGreaterThan(before.epoch);
  });
});

describe("a claim by force for which the host names no epoch", () => {
  for (const mode of ["hand_back", "release"] as const) {
    test(`K7: after ${mode} it names the epoch of its look, and another session that takes the role meanwhile keeps it`, async () => {
      const bench = await held();
      const epoch = epochOf(bench);
      void bench.program.mail.release(REVIEWER, mode);
      await bench.run(1);
      bench.service.plan("claim", { request: { lateBy: 3_000 } });
      bench.forgetAsked();
      bench.program.mail.take(REVIEWER);
      await bench.run(1);
      const other = bench.service.give("reviewer", OTHER_SESSION);
      await bench.run(MINUTE);
      expect(bench.asked("claim", "read")).toEqual([
        "read reviewer",
        `claim reviewer hard seen ${epoch}`,
      ]);
      expect(holdOf(bench)).toBe(other);
      expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    });
  }

  test("K4: after no_lease it names none", async () => {
    const bench = newBench();
    bench.start({ roles: [] });
    await bench.run(1);
    bench.program.mail.take(REVIEWER);
    await bench.run(1);
    expect(bench.asked("claim", "read")).toEqual(["read reviewer", "claim reviewer hard"]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });
});

describe("a refusal in the name of this session and process beside a hold", () => {
  test("K10: no wish waits, and no claim follows", async () => {
    const bench = await held();
    bench.service.instead = (verb) => (verb === "claim" ? OWN_REFUSAL : undefined);
    bench.program.loseConnection();
    await bench.run(3 * MINUTE);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(bench.hears()).toEqual([]);
  });

  test("K10: it answers the claim after a look that named an older lease, and the next claim goes with the next such look", async () => {
    const { bench, before } = await heldAfter(OTHER_SESSION);
    const old = lease(OTHER_SESSION, "other", before.epoch);
    bench.service.instead = (verb) =>
      verb === "read" ? old : verb === "claim" ? OWN_REFUSAL : undefined;
    await runTo(bench, 5 * MINUTE);
    expect(bench.asked("claim", "read")).toEqual(
      Array(3).fill(["read reviewer", "claim reviewer soft"]).flat()
    );
    expect(bench.hears()).toEqual([]);
  });

  test("K10: a wish waits, and its claim goes again with growing pauses", async () => {
    const bench = await held();
    bench.service.instead = (verb) => (verb === "claim" ? OWN_REFUSAL : undefined);
    bench.program.mail.want(REVIEWER);
    await bench.run(80);
    expect(waits(bench.askedAt("claim"))).toEqual(about([0, 5, 10, 20, 40]));
  });
});

test("K15: the host asks again within the 5 seconds after a superseded, hears lost without a name, and then of the session that its claim is refused for", async () => {
  const bench = await heldWithOpen("m1");
  bench.service.give("reviewer", OTHER_SESSION);
  bench.service.plan("read", ...Array(8).fill({ answer: "lost" }));
  bench.service.plan("claim", { request: { lateBy: 1_000 } });
  bench.answer("m1", "handled");
  await bench.run(1);
  bench.program.mail.want(REVIEWER);
  await bench.run(5);
  expect(bench.hears()).toEqual([`${LOST}nobody known`]);
  await bench.run(2);
  expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
  await bench.run(10 * MINUTE);
  expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
  expect(bench.hears().filter((word) => word.startsWith(LOST))).toEqual([]);
});

for (const isRefused of [true, false]) {
  test(`K14: a look names the holder after a lost without a name, and the host hears of it ${isRefused ? "while its new claim waits" : "never where no wish is open"}`, async () => {
    const bench = await heldWithOpen("m1");
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("read", ...Array(2).fill({ answer: "lost" }));
    bench.service.plan("claim", told(60));
    bench.answer("m1", "handled");
    await bench.run(1);
    if (isRefused) bench.program.mail.want(REVIEWER);
    await bench.run(50);
    expect(bench.asked("read").length).toBeGreaterThan(2);
    const named = isRefused ? [`${LOST}${OTHER_SESSION}`] : [];
    expect(bench.hears()).toEqual([`${LOST}nobody known`, ...named]);
    await bench.run(2 * MINUTE);
    expect(bench.asked("claim")).toHaveLength(isRefused ? 1 : 0);
    expect(bench.hears()).toEqual([]);
  });
}

describe("the pause after an answer that says nothing new", () => {
  test("rule 10: the epoch ends while the look is out, and the next look goes at once", async () => {
    const bench = await heldWithOpen("m1");
    bench.service.plan("read", { answer: { lateBy: 2_000 } });
    bench.forgetAsked();
    bench.program.mail.take(REVIEWER);
    await bench.run(1);
    bench.service.loseLeases();
    bench.answer("m1", "handled");
    await bench.run(2);
    expect(bench.asked("claim", "read")).toEqual([
      "read reviewer",
      "read reviewer",
      "claim reviewer hard",
    ]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("rule 10: an older claim names a higher epoch during the pause, and the next look goes at once", async () => {
    const bench = await held();
    const epoch = epochOf(bench);
    bench.random = 0.99;
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.service.plan("claim", { answer: { lateBy: 8_000 } });
    bench.service.plan("read", { answer: { raw: lease(SESSION, "process-1", epoch) } });
    bench.forgetAsked();
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    bench.program.mail.take(REVIEWER);
    await bench.run(10);
    expect(bench.asked("claim", "read", "release")).toEqual([
      "claim reviewer soft",
      "read reviewer",
      `release reviewer release ${epoch}`,
      "read reviewer",
      "claim reviewer soft",
    ]);
    expect(waits([3, ...bench.askedAt("read")])).toEqual(about([5, 3]));
    expect(bench.hears()).toEqual(["reviewer held"]);
  });
});
