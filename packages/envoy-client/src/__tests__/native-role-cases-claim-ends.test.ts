import { describe, expect, test } from "bun:test";
import { encodeRoleClaimAnswer, encodeRoleLeaseRead } from "@legion/contracts/envoy-native";
import { type Bench, MINUTE, OTHER_SESSION, REVIEWER, SESSION } from "../../test/native/role-bench";
import {
  again,
  epochOf,
  free,
  held,
  heldWithOpen,
  hiddenHolder,
  holdOf,
  idle,
  isFree,
  LOST,
  NAMELESS,
  newBench,
  OWN_REFUSAL,
  runTo,
  THIRD_SESSION,
  takeOver,
  told,
  waits,
} from "../../test/native/role-cases";

const NO_LEASE = encodeRoleLeaseRead({ result: "no_lease" });
const ME = {
  session: SESSION,
  client_instance_id: "process-1",
  holder_state: "live",
  last_seen: null,
  handed_back: false,
} as const;
const lossesIn = (bench: Bench) => bench.hears().filter((word) => word.startsWith(LOST));
const about = (seconds: readonly number[]) => seconds.map((wait) => expect.closeTo(wait, 0));
const lostReads = (bench: Bench) =>
  bench.service.plan("read", ...Array(8).fill({ answer: "lost" }));

describe("a claim by force without an epoch", () => {
  const behindAHiddenHolder = async () => {
    const bench = await idle();
    hiddenHolder(bench);
    return bench;
  };
  const isByForce = (text: string) => text.startsWith("claim reviewer hard");
  const ROUND = ["read reviewer", "claim reviewer soft", "claim reviewer hard"];

  test("K4, eleventh run: a soft claim that is refused without a name brings one by force, at once, and that one wins", async () => {
    const bench = await behindAHiddenHolder();
    bench.program.mail.take(REVIEWER);
    await bench.run(1);
    expect(bench.asked("read", "claim")).toEqual(ROUND);
    await bench.run(5 * MINUTE);
    expect(bench.asked("claim").filter(isByForce)).toHaveLength(1);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("K4: the role was pending before the host claims it by force, and the claim by force still goes at once", async () => {
    const bench = await idle();
    bench.service.give("reviewer", SESSION, "process-0");
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer pending"]);
    hiddenHolder(bench);
    bench.program.mail.take(REVIEWER);
    await bench.run(1);
    expect(bench.asked("read", "claim")).toEqual(["claim reviewer soft", ...ROUND]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("K4: a refusal of the claim by force in this session's own name leaves the wish as it is, and the next round wins", async () => {
    const bench = await behindAHiddenHolder();
    bench.service.plan("claim", {}, { answer: { raw: OWN_REFUSAL } });
    bench.program.mail.take(REVIEWER);
    await bench.run(MINUTE);
    expect(bench.asked("read", "claim").filter(isByForce)).toHaveLength(2);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  for (const [what, fault] of [
    ["whose answer is lost", { request: "lost" }],
    ["that is told to wait", told(10)],
  ] as const) {
    test(`K4, eleventh run: a claim by force without an epoch ${what} goes again only behind a read and a soft claim`, async () => {
      const bench = await behindAHiddenHolder();
      bench.service.plan("claim", {}, fault);
      bench.program.mail.take(REVIEWER);
      await bench.run(MINUTE);
      expect(bench.asked("read", "claim").slice(0, 6)).toEqual([...ROUND, ...ROUND]);
      expect(holdOf(bench)?.session).toBe(SESSION);
      expect(bench.hears()).toEqual(["reviewer held"]);
    });
  }

  test("K4, eleventh run: while every answer to a claim by force is lost, its rounds wait for the growing pauses", async () => {
    const bench = await behindAHiddenHolder();
    bench.service.isSilentTo = isByForce;
    bench.program.mail.take(REVIEWER);
    await bench.run(10 * MINUTE);
    const calls = bench.asked("read", "claim").filter((text) => text !== "read reviewer");
    const rounds = calls.filter(isByForce).length;
    expect(calls).toEqual(Array(rounds).fill(ROUND.slice(1)).flat());
    const at = bench.askedAt("claim").filter((_, index) => index % 2 === 1);
    const pauses = at.slice(1).map((time, index) => time - (at[index] ?? 0));
    for (const [index, least] of [5, 10, 15, 25, 45].entries()) {
      expect(pauses[index]).toBeGreaterThanOrEqual(least);
    }
    expect(Math.min(...pauses.slice(5))).toBeGreaterThanOrEqual(60);
    expect(Math.max(...pauses)).toBeLessThanOrEqual(90);
    expect(bench.hears().filter((word) => word.includes("lost"))).toEqual([]);
  });

  test("K4: while every claim by force is refused in this session's own name, its rounds wait for the growing pauses", async () => {
    const bench = await behindAHiddenHolder();
    bench.service.instead = (verb) =>
      verb === "claim" && isByForce(bench.asked("claim").at(-1) ?? "") ? OWN_REFUSAL : undefined;
    bench.program.mail.take(REVIEWER);
    await bench.run(10 * MINUTE);
    const claims = bench.asked("claim");
    expect(claims).toEqual(
      Array(claims.length / 2)
        .fill(ROUND.slice(1))
        .flat()
    );
    const rounds = bench.askedAt("claim").filter((_, index) => index % 2 === 0);
    expect(waits(rounds)).toEqual(about([0, 5, 10, 20, 40, ...Array(8).fill(60)]));
    expect(bench.hears()).toEqual(["reviewer silent"]);
  });

  test("K4: a soft claim that is refused in B's name ends the wish, and the next one by force names B's epoch", async () => {
    const bench = await idle();
    bench.service.plan("read", { answer: { raw: NO_LEASE } });
    const other = bench.service.give("reviewer", OTHER_SESSION);
    bench.program.mail.take(REVIEWER);
    await bench.run(5 * MINUTE);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(holdOf(bench)).toBe(other);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    bench.program.mail.take(REVIEWER, other.epoch);
    await bench.run(1);
    expect(bench.asked("claim").at(-1)).toBe(`claim reviewer hard seen ${other.epoch}`);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("K4: a refusal in the name of B, who has handed the role back, makes the wish a soft one, and a hidden holder after B keeps the role", async () => {
    const bench = await idle();
    bench.service.plan("read", { answer: { raw: NO_LEASE } });
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.handBack("reviewer");
    bench.program.mail.take(REVIEWER);
    await bench.run(1);
    expect(bench.hears()).toEqual([`reviewer pending with ${OTHER_SESSION}`]);
    hiddenHolder(bench);
    await bench.run(5 * MINUTE);
    expect(new Set(bench.asked("claim"))).toEqual(new Set(["claim reviewer soft"]));
    expect(holdOf(bench)?.session).toBe(THIRD_SESSION);
    expect(bench.hears()).toEqual([`${LOST}nobody known`]);
  });

  test("K4: a read gives an epoch while the soft claim after no_lease waits, and a hidden holder after that read keeps the role", async () => {
    const bench = await idle();
    bench.service.plan("read", { answer: { raw: NO_LEASE } });
    bench.service.plan("claim", told(7));
    bench.program.mail.take(REVIEWER);
    await bench.run(1);
    bench.service.give("reviewer", OTHER_SESSION);
    free(bench);
    void bench.program.mail.holder(REVIEWER);
    await bench.run(1);
    hiddenHolder(bench);
    await bench.run(5 * MINUTE);
    expect(new Set(bench.asked("claim"))).toEqual(new Set(["claim reviewer soft"]));
    expect(holdOf(bench)?.session).toBe(THIRD_SESSION);
    expect(bench.hears()).toEqual([`${LOST}nobody known`]);
  });

  for (const seconds of [3, 8, 20]) {
    test(`K4, tenth run: after no_lease the claim is ${seconds} seconds on its way, B takes the role meanwhile and keeps it, and the host gets it by force once it names B's epoch`, async () => {
      const bench = await idle();
      bench.service.plan("claim", { request: { lateBy: seconds * 1_000 } });
      bench.program.mail.take(REVIEWER);
      await bench.run(0.5);
      const other = bench.service.give("reviewer", OTHER_SESSION);
      await bench.run(5 * MINUTE);
      expect(holdOf(bench)).toBe(other);
      expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
      expect(new Set(bench.asked("claim"))).toEqual(new Set(["claim reviewer soft"]));
      bench.forgetAsked().program.mail.take(REVIEWER);
      await bench.run(1);
      expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
      bench.program.mail.take(REVIEWER, other.epoch);
      await bench.run(1);
      expect(bench.asked("claim")).toEqual([`claim reviewer hard seen ${other.epoch}`]);
      expect(bench.hears()).toEqual(["reviewer held"]);
    });
  }

  test("K4, 4: it is told to wait, and a heartbeat's look names the session that took the role meanwhile", async () => {
    const bench = newBench();
    bench.start({ roles: [] });
    await bench.run(1);
    bench.service.plan("claim", told(120));
    bench.program.mail.take(REVIEWER);
    await runTo(bench, 5);
    const other = bench.service.give("reviewer", OTHER_SESSION);
    await runTo(bench, 91);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    await runTo(bench, 5 * MINUTE);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(holdOf(bench)).toBe(other);
    expect(bench.hears()).toEqual([]);
  });

  test("K4, 5: it waits behind a soft claim that was told to wait, and does not go once a look names another session", async () => {
    const bench = newBench();
    bench.service.plan("claim", told(120));
    bench.start();
    await bench.run(1);
    bench.program.mail.take(REVIEWER);
    await runTo(bench, 5);
    const other = bench.service.give("reviewer", OTHER_SESSION);
    await runTo(bench, 5 * MINUTE);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(holdOf(bench)).toBe(other);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
  });

  test("K4, 6: a look from before the host's word names it and ends nothing, and the next look does", async () => {
    const bench = newBench();
    bench.service.plan("claim", told(120));
    bench.start();
    await runTo(bench, 89.5);
    const other = bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("read", { answer: { lateBy: 2_000 } }, { answer: "lost" });
    await runTo(bench, 91);
    bench.program.mail.take(REVIEWER);
    await runTo(bench, 93);
    expect(bench.hears()).toEqual([]);
    await runTo(bench, 5 * MINUTE);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(holdOf(bench)).toBe(other);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
  });

  test("K4: a look from before the host's word that names the holder known by then does not end the wish", async () => {
    const bench = newBench();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.start();
    await runTo(bench, 89.5);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    bench.service.plan("read", { answer: { lateBy: 2_000 } });
    await runTo(bench, 90.5);
    free(bench);
    bench.program.mail.take(REVIEWER);
    await runTo(bench, 5 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer held"]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("rule 13: it is told to wait for ten minutes, and the host hears that the role stands still", async () => {
    const bench = newBench();
    bench.service.plan("claim", told(600));
    bench.start();
    await bench.run(1);
    bench.program.mail.take(REVIEWER);
    await runTo(bench, 5 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer silent"]);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
  });

  test("rule 13: the library's own claim is told to wait for ten minutes before the host's word, and the host hears of it", async () => {
    const bench = await held();
    bench.service.plan("claim", told(600));
    bench.program.break();
    bench.program.comeBack();
    await bench.run(1);
    takeOver(bench);
    await bench.run(1);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    free(bench);
    bench.program.mail.take(REVIEWER);
    await runTo(bench, 5 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer silent"]);
  });

  test("K4, 8: after its wait a look goes first, and finds the session that took the role since the last one", async () => {
    const bench = newBench();
    bench.service.plan("claim", told(120));
    bench.start();
    await bench.run(1);
    bench.program.mail.take(REVIEWER);
    await runTo(bench, 100);
    const other = bench.service.give("reviewer", OTHER_SESSION);
    bench.forgetAsked();
    await runTo(bench, 130);
    expect(bench.asked("claim", "read")).toEqual(["read reviewer"]);
    await runTo(bench, 5 * MINUTE);
    expect(bench.asked("claim")).toEqual([]);
    expect(holdOf(bench)).toBe(other);
    expect(lossesIn(bench)).toEqual([`${LOST}${OTHER_SESSION}`]);
  });

  test("K14, 5: the look before it names this session, and the library's own soft claim does not go again after lost", async () => {
    const bench = newBench();
    bench.start({ roles: [] });
    await bench.run(1);
    bench.service.plan("claim", { answer: "lost" }, { request: "lost" });
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    bench.forgetAsked();
    bench.program.mail.take(REVIEWER);
    await bench.run(5);
    expect(bench.asked("claim", "read")).toEqual(["read reviewer", "claim reviewer soft"]);
    expect(bench.hears()).toEqual(["reviewer held"]);
    takeOver(bench);
    await bench.run(1);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    bench.forgetAsked();
    await bench.run(5 * MINUTE);
    expect(bench.asked("claim")).toEqual([]);
    expect(holdOf(bench)?.session).toBe(OTHER_SESSION);
  });

  test("K15: the look before it confirms the hold, and the library claims softly", async () => {
    const bench = await held();
    bench.forgetAsked();
    bench.program.mail.take(REVIEWER);
    await bench.run(MINUTE);
    expect(bench.asked("claim", "read", "release")).toEqual([
      "read reviewer",
      "claim reviewer soft",
    ]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("rule 10: it has no answer, and each look after it names an epoch of this session that is over", async () => {
    const bench = await held();
    const epoch = epochOf(bench);
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.service.plan("claim", { request: "lost" });
    bench.program.mail.take(REVIEWER);
    await bench.run(1);
    const old = encodeRoleLeaseRead({ result: "lease", holder: ME, holder_epoch: epoch });
    bench.service.instead = (verb) => (verb === "read" ? old : undefined);
    bench.forgetAsked();
    await bench.run(MINUTE);
    expect(waits(bench.askedAt("read"))).toEqual(about([5, 10, 20]));
    expect(bench.asked("release")).toEqual(Array(4).fill(`release reviewer release ${epoch}`));
    expect(bench.asked("claim")).toEqual([]);
  });
});

test("K4, 7: a claim by force that names B's epoch names it again after its wait, though a look has named C", async () => {
  const bench = newBench();
  const first = bench.service.give("reviewer", OTHER_SESSION);
  bench.start({ roles: [] });
  await bench.run(1);
  bench.service.plan("claim", told(120));
  bench.program.mail.take(REVIEWER, first.epoch);
  await runTo(bench, 5);
  const third = bench.service.give("reviewer", THIRD_SESSION);
  await runTo(bench, 5 * MINUTE);
  const claims = bench.asked("claim");
  expect(new Set(claims)).toEqual(new Set([`claim reviewer hard seen ${first.epoch}`]));
  expect(claims.length).toBeLessThan(3);
  expect(holdOf(bench)).toBe(third);
  expect(lossesIn(bench)).toEqual([`${LOST}${THIRD_SESSION}`]);
});

test("K4, 7: the claim has no answer when a look names C, and its repeat still names B's epoch", async () => {
  const bench = newBench();
  bench.random = 0.99;
  const first = bench.service.give("reviewer", OTHER_SESSION);
  bench.start({ roles: [] });
  await bench.run(1);
  bench.service.plan("claim", { request: "lost" });
  bench.program.mail.take(REVIEWER, first.epoch);
  void bench.program.mail.holder(REVIEWER);
  const third = bench.service.give("reviewer", THIRD_SESSION);
  await bench.run(MINUTE);
  const claims = bench.asked("claim");
  expect(claims).toEqual(Array(2).fill(`claim reviewer hard seen ${first.epoch}`));
  expect(holdOf(bench)).toBe(third);
  expect(lossesIn(bench)).toEqual([`${LOST}${THIRD_SESSION}`]);
});

describe("leases that a restore brings back", () => {
  test("K3, 5: a claim after no_lease is answered held with the epoch that is over", async () => {
    const bench = await held();
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    bench.service.loseLeases();
    bench.service.plan("claim", { request: { lateBy: 1_000 } });
    bench.forgetAsked();
    await runTo(bench, 90.5);
    bench.service.role("reviewer").restore(before);
    bench.service.store("m1");
    await runTo(bench, 2 * MINUTE);
    expect(bench.asked("claim", "release")).toEqual([
      "claim reviewer soft",
      `release reviewer release ${before.epoch}`,
      "claim reviewer soft",
    ]);
    expect(epochOf(bench)).toBeGreaterThan(before.epoch);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(bench.hears()).toEqual(again(["m1"]));
  });

  test("rule 10: the host's claim goes at once, though the library's own is answered with such an epoch after the word", async () => {
    const bench = await held();
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    bench.service.loseLeases();
    bench.service.plan("claim", { request: { lateBy: 1_000 } });
    await runTo(bench, 90.5);
    bench.service.role("reviewer").restore(before);
    bench.program.mail.want(REVIEWER);
    bench.forgetAsked();
    await runTo(bench, 93);
    expect(bench.asked("claim", "release")).toEqual([
      `release reviewer release ${before.epoch}`,
      "claim reviewer soft",
    ]);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(epochOf(bench)).toBeGreaterThan(before.epoch);
  });

  test("rule 8: the release of such an epoch is told to wait, and no claim goes before it", async () => {
    const bench = await held();
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    bench.service.loseLeases();
    bench.service.plan("claim", { request: { lateBy: 1_000 } });
    bench.service.plan("release", told(60));
    bench.forgetAsked();
    await runTo(bench, 90.5);
    bench.service.role("reviewer").restore(before);
    await runTo(bench, 140);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    await runTo(bench, 3 * MINUTE);
    expect(bench.asked("claim", "release").slice(-2)).toEqual([
      `release reviewer release ${before.epoch}`,
      "claim reviewer soft",
    ]);
    expect(epochOf(bench)).toBeGreaterThan(before.epoch);
  });

  const lostAndRestored = async () => {
    const bench = await held();
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    takeOver(bench);
    await bench.run(1);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    bench.service.role("reviewer").restore(before);
    bench.forgetAsked();
    return { bench, epoch: before.epoch };
  };

  test("K3, 6: only a look names this session with the epoch that is over, after the host has heard lost", async () => {
    const { bench, epoch } = await lostAndRestored();
    await runTo(bench, 95);
    expect(bench.asked("claim", "release")).toEqual([`release reviewer release ${epoch}`]);
    expect(isFree(bench)).toBe(true);
    expect(bench.hears()).toEqual([]);
    bench.start({ session: OTHER_SESSION, process: "other" });
    await bench.run(1);
    expect(holdOf(bench)?.session).toBe(OTHER_SESSION);
  });

  test("K3, 6: a release that the host asks for then ends only after that epoch is released", async () => {
    const { bench } = await lostAndRestored();
    bench.service.plan("release", { request: { lateBy: 3_000 } });
    await runTo(bench, 91);
    const ends: string[] = [];
    void bench.program.mail.release(REVIEWER, "release").then((end) => ends.push(end));
    await bench.run(1);
    expect(ends).toEqual([]);
    expect(isFree(bench)).toBe(false);
    await bench.run(5);
    expect(ends).toEqual(["taken"]);
    expect(isFree(bench)).toBe(true);
  });

  test("K3, 7: the host then claims by force, and holds the role after that epoch is released", async () => {
    const { bench, epoch } = await lostAndRestored();
    bench.program.mail.take(REVIEWER);
    await bench.run(MINUTE);
    expect(bench.asked("claim", "read", "release")).toEqual([
      "read reviewer",
      `release reviewer release ${epoch}`,
      "read reviewer",
      `claim reviewer hard seen ${epoch}`,
    ]);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("rule 8: a look from before a claim is answered after that claim has named an epoch that is over", async () => {
    const bench = await held();
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    takeOver(bench);
    await runTo(bench, 89.5);
    bench.service.plan("read", { answer: { lateBy: 7_000 } });
    bench.service.plan("release", { request: { lateBy: 8_000 } }, { request: "lost" });
    await runTo(bench, 91);
    bench.program.mail.want(REVIEWER);
    bench.service.role("reviewer").restore(before);
    bench.forgetAsked();
    await runTo(bench, 102);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(new Set(bench.asked("release"))).toEqual(
      new Set([`release reviewer release ${before.epoch}`])
    );
    await runTo(bench, 3 * MINUTE);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(epochOf(bench)).toBeGreaterThan(before.epoch);
  });

  test("rule 8: a slow look names an epoch that is over when a newer one is held already, and nothing is released", async () => {
    const bench = await held();
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    bench.service.loseLeases();
    bench.service.plan("claim", told(94));
    await runTo(bench, 91);
    bench.service.role("reviewer").restore(before);
    bench.service.plan("read", { answer: { lateBy: 7_000 } });
    bench.forgetAsked();
    await runTo(bench, 181);
    bench.service.loseLeases();
    await runTo(bench, 4 * MINUTE);
    expect(bench.asked("claim", "read", "release")).toEqual([
      "read reviewer",
      "claim reviewer soft",
    ]);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(epochOf(bench)).toBeGreaterThan(before.epoch);
  });

  test("K4: the answer to that release is lost, each look names nobody with a lower epoch than the one known, and the claim names that epoch", async () => {
    const { bench, epoch } = await lostAndRestored();
    bench.service.plan("release", { answer: "lost" });
    bench.program.mail.take(REVIEWER);
    await bench.run(MINUTE);
    expect(bench.asked("claim")).toEqual([`claim reviewer hard seen ${epoch}`]);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("K10, 2: each look names the old epoch of this session, and each one brings one release", async () => {
    const bench = await held();
    const epoch = epochOf(bench);
    takeOver(bench);
    await bench.run(1);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    const old = encodeRoleLeaseRead({ result: "lease", holder: ME, holder_epoch: epoch });
    bench.service.instead = (verb) => (verb === "read" ? old : undefined);
    bench.forgetAsked();
    await runTo(bench, 5 * MINUTE);
    const release = `release reviewer release ${epoch}`;
    expect(bench.asked("claim", "read", "release")).toEqual(
      Array(3).fill(["read reviewer", release]).flat()
    );
    expect(bench.askedAt("read")).toEqual(about([90, 180, 270]));
    bench.forgetAsked();
    bench.program.mail.take(REVIEWER);
    await bench.run(40);
    expect(waits(bench.askedAt("read"))).toEqual(about([5, 10, 20]));
    expect(bench.asked("release")).toEqual(Array(4).fill(release));
    expect(bench.asked("claim")).toEqual([]);
    expect(bench.hears()).toEqual([]);
  });
});

describe("a claim that is refused", () => {
  test("K2, 2: the repeat of a pending role's claim is refused after a look named the earlier process, which then lets go", async () => {
    const bench = newBench();
    bench.service.give("reviewer", SESSION, "process-0");
    bench.start({ roles: [] });
    await runTo(bench, 79.5);
    bench.program.mail.want(REVIEWER);
    await runTo(bench, 81);
    expect(bench.hears()).toEqual(["reviewer pending"]);
    bench.service.plan("claim", { request: "lost" }, { request: { lateBy: 7_000 } });
    await runTo(bench, 97);
    expect(bench.asked("claim", "read")).toEqual([
      "claim reviewer soft",
      "claim reviewer soft",
      "claim reviewer soft",
      "read reviewer",
    ]);
    free(bench);
    await runTo(bench, 5 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer held"]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("K2: a look names another process of this session while the host's claim waits, and the host hears of no loss", async () => {
    const bench = await held();
    takeOver(bench);
    await bench.run(1);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    bench.service.plan("claim", told(100));
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    bench.service.give("reviewer", SESSION, "process-0");
    bench.service.beat(SESSION, "process-0");
    await runTo(bench, 95);
    expect(bench.hears()).toEqual(["reviewer pending"]);
    expect(bench.asked("claim")).toHaveLength(1);
    await runTo(bench, 110);
    expect(bench.asked("claim").length).toBeGreaterThan(1);
    expect(bench.hears()).toEqual([]);
  });

  test("K3, 4: the library's own claim after claim_again is refused after a look found nobody, and the host hears of the loss at once", async () => {
    const bench = await heldWithOpen("m1");
    bench.random = 0.99;
    bench.service.loseLeases();
    bench.service.plan("claim", { request: { lateBy: 5_800 } });
    bench.forgetAsked();
    bench.answer("m1", "handled");
    await runTo(bench, 3);
    void bench.program.mail.holder(REVIEWER);
    await runTo(bench, 7.5);
    expect(bench.asked("claim", "read")).toEqual(["claim reviewer soft", "read reviewer"]);
    bench.service.give("reviewer", OTHER_SESSION);
    await runTo(bench, 7.9);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    await runTo(bench, 3 * MINUTE);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(bench.hears()).toEqual([]);
  });

  const slowHeld = async (takes: (bench: Bench) => void) => {
    const bench = newBench();
    bench.random = 0.99;
    bench.start({ roles: [] });
    await bench.run(1);
    bench.service.plan("claim", { answer: { lateBy: 5_500 } });
    bench.program.mail.want(REVIEWER);
    await runTo(bench, 2);
    takes(bench);
    void bench.program.mail.holder(REVIEWER);
    await runTo(bench, 6.4);
    expect(bench.asked("claim", "read")).toEqual(["claim reviewer soft", "read reviewer"]);
    return bench;
  };

  test("K13, 9: a slow held names an epoch that a look has passed, and another session has the role", async () => {
    const bench = await slowHeld((bench) => bench.service.give("reviewer", OTHER_SESSION));
    await runTo(bench, 3 * MINUTE);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    expect(bench.asked("claim", "release")).toEqual(["claim reviewer soft"]);
  });

  test("rule 2: such a slow held has answered the wish, and a later claim that still waits does not hold it open", async () => {
    const bench = newBench();
    bench.start({ roles: [] });
    await bench.run(1);
    bench.forgetAsked().service.plan("claim", { answer: { lateBy: 5_500 } }, { answer: "lost" });
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    bench.service.give("reviewer", OTHER_SESSION);
    void bench.program.mail.holder(REVIEWER);
    await bench.run(4.3);
    expect(bench.asked("claim", "read")).toEqual([
      "claim reviewer soft",
      "read reviewer",
      "claim reviewer soft",
    ]);
    expect(bench.hears()).toEqual([]);
    await bench.run(0.3);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
  });

  test("K23, 9: such a slow held has answered the wish, B lets go after the lost, a second try of the claim wins late, and the role is given back", async () => {
    const bench = newBench();
    bench.start({ roles: [] });
    await bench.run(1);
    bench
      .forgetAsked()
      .service.plan("claim", { answer: { lateBy: 5_500 } }, { request: { lateBy: 3_000 } });
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    bench.service.give("reviewer", OTHER_SESSION);
    void bench.program.mail.holder(REVIEWER);
    await bench.run(4.6);
    expect(bench.asked("claim")).toHaveLength(2);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    free(bench);
    await bench.run(3);
    const epoch = epochOf(bench);
    await bench.run(10 * MINUTE);
    expect(bench.asked("release")).toEqual([`release reviewer release ${epoch}`]);
    expect(bench.asked("claim")).toHaveLength(2);
    expect(bench.hears()).toEqual([]);
    expect(isFree(bench)).toBe(true);
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("K13, 10: the other session has let the role go before that look, and one soft claim goes", async () => {
    const bench = await slowHeld((bench) => {
      bench.service.give("reviewer", OTHER_SESSION);
      free(bench);
    });
    await runTo(bench, 3 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer held"]);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft", "claim reviewer soft"]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("K13, 12: another process of this session has the role by then, and the role is pending", async () => {
    const bench = await slowHeld((bench) => bench.service.give("reviewer", SESSION, "process-0"));
    await runTo(bench, 7);
    expect(bench.hears()).toEqual(["reviewer pending"]);
    await runTo(bench, MINUTE);
    expect(waits(bench.askedAt("claim"))).toEqual(about([11.75, 12.5, 25]));
    free(bench);
    await runTo(bench, 3 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  for (const look of ["before", "after"] as const) {
    test(`K13, 11: a claim is refused in C's name, and a later look that still named B is answered ${look} it`, async () => {
      const bench = newBench();
      bench.random = 0.99;
      bench.service.give("reviewer", OTHER_SESSION);
      bench.start({ roles: [] });
      await bench.run(1);
      void bench.program.mail.holder(REVIEWER);
      await runTo(bench, 2);
      bench.service.plan("claim", { request: { lateBy: 5_500 } });
      if (look === "after") bench.service.plan("read", { answer: { lateBy: 1_000 } });
      bench.forgetAsked();
      bench.program.mail.want(REVIEWER);
      void bench.program.mail.holder(REVIEWER);
      await runTo(bench, 7.3);
      bench.service.give("reviewer", THIRD_SESSION);
      await runTo(bench, 7.7);
      expect(bench.asked("claim", "read")).toEqual(["claim reviewer soft", "read reviewer"]);
      expect(bench.hears()).toEqual([`${LOST}${THIRD_SESSION}`]);
      await runTo(bench, MINUTE);
      expect(bench.hears()).toEqual([]);
      expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    });
  }

  test("K13, 13: the epoch of a slow held has ended by a superseded, and the look after that has no answer", async () => {
    const bench = await heldWithOpen("m1");
    bench.random = 0.99;
    bench.service.plan("claim", { answer: { lateBy: 5_500 } });
    bench.forgetAsked();
    bench.program.mail.want(REVIEWER);
    await runTo(bench, 3);
    bench.service.give("reviewer", OTHER_SESSION);
    lostReads(bench);
    bench.answer("m1", "handled");
    await runTo(bench, 3 * MINUTE);
    expect(lossesIn(bench)).toEqual([`${LOST}nobody known`]);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
  });

  test("K13, 14: a slow refusal names B, who has let the role go, as a later look has said", async () => {
    const bench = newBench();
    bench.random = 0.99;
    bench.service.give("reviewer", OTHER_SESSION);
    bench.start({ roles: [] });
    await bench.run(1);
    void bench.program.mail.holder(REVIEWER);
    await runTo(bench, 2);
    bench.service.plan("claim", { answer: { lateBy: 5_500 } });
    bench.forgetAsked();
    bench.program.mail.want(REVIEWER);
    void bench.program.mail.holder(REVIEWER);
    await runTo(bench, 3);
    free(bench);
    await runTo(bench, MINUTE);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft", "claim reviewer soft"]);
    expect(bench.hears()).toEqual(["reviewer held"]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  for (const claims of ["before", "after"] as const) {
    for (const isNamed of [true, false]) {
      test(`K13, 19: the holder ${isNamed ? "" : "without a name "}lets go, the claim that goes ${claims} the look is refused for that holder after the look said nobody, and one soft claim goes`, async () => {
        const bench = newBench();
        bench.random = 0.99;
        bench.service.give("reviewer", OTHER_SESSION);
        const holder = { ...ME, session: OTHER_SESSION, client_instance_id: "other" };
        const refusal = isNamed
          ? encodeRoleClaimAnswer({ result: "refused", reason: "held_by_other", holder })
          : NAMELESS;
        if (!isNamed) free(bench);
        bench.start({ roles: [] });
        await bench.run(1);
        void bench.program.mail.holder(REVIEWER);
        await bench.run(1);
        bench.service.plan("claim", { answer: { raw: refusal } });
        bench.program.mail.want(REVIEWER);
        await bench.run(1);
        expect(bench.hears()).toEqual([`${LOST}${isNamed ? OTHER_SESSION : "nobody known"}`]);
        free(bench);
        bench.service.plan("claim", { answer: { raw: refusal, lateBy: 5_800 } });
        bench.service.plan("read", { answer: { lateBy: claims === "before" ? 0 : 5_500 } });
        bench.forgetAsked();
        if (claims === "before") bench.program.mail.want(REVIEWER);
        void bench.program.mail.holder(REVIEWER);
        await bench.run(0.1);
        if (claims === "after") bench.program.mail.want(REVIEWER);
        await bench.run(MINUTE);
        expect(bench.asked("claim", "read")).toEqual(
          claims === "before"
            ? ["claim reviewer soft", "read reviewer", "claim reviewer soft"]
            : ["read reviewer", "claim reviewer soft", "claim reviewer soft"]
        );
        expect(bench.hears()).toEqual(["reviewer held"]);
        expect(holdOf(bench)?.session).toBe(SESSION);
      });
    }
  }

  for (const looks of [2, 3]) {
    test(`K13, 19: the oldest of ${looks} looks names the holder after the newest said nobody, and one soft claim goes`, async () => {
      const bench = newBench();
      bench.service.give("reviewer", OTHER_SESSION);
      bench.start();
      await bench.run(1);
      expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
      const lost = Array.from({ length: looks - 2 }, () => ({ answer: "lost" }) as const);
      const isLate = 5_000 * 2 ** (looks - 1) + 1_000;
      bench.service.plan("read", { answer: { lateBy: isLate } }, ...lost);
      void bench.program.mail.holder(REVIEWER);
      await bench.run(1);
      free(bench);
      bench.forgetAsked();
      await bench.run(isLate / 1_000);
      expect(bench.asked("read")).toEqual(Array(looks - 1).fill("read reviewer"));
      bench.program.mail.want(REVIEWER);
      await bench.run(MINUTE / 2);
      expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
      expect(bench.hears()).toEqual(["reviewer held"]);
    });
  }

  for (const [when, lateBy] of [
    ["before", 5_000],
    ["after", 100],
  ] as const) {
    test(`K13, 15: the first try of a claim for a held role is refused without a name ${when} the repeat's held`, async () => {
      const bench = await held();
      await runTo(bench, 10);
      bench.service.plan(
        "claim",
        { request: { lateBy: 8_000 }, answer: { raw: NAMELESS } },
        { answer: { lateBy } }
      );
      bench.forgetAsked();
      bench.program.mail.want(REVIEWER);
      await runTo(bench, 16);
      const other = bench.service.give("reviewer", OTHER_SESSION);
      bench.service.instead = (verb) =>
        verb === "read" ? NO_LEASE : verb === "claim" ? NAMELESS : undefined;
      await runTo(bench, 18.1);
      expect(bench.asked("read")).toEqual(["read reviewer"]);
      await runTo(bench, 23.1);
      expect(bench.hears()).toEqual([`${LOST}nobody known`]);
      await runTo(bench, 95);
      expect(bench.hears()).toEqual([]);
      expect(bench.asked("release")).toEqual([]);
      expect(holdOf(bench)).toBe(other);
    });
  }

  test("K14, 4: the repeat of a claim for a held role is refused in another session's name, after a look has confirmed the hold", async () => {
    const bench = await held();
    await runTo(bench, 84);
    bench.service.plan("claim", { request: "lost" }, { request: { lateBy: 7_000 } });
    bench.forgetAsked();
    bench.program.mail.want(REVIEWER);
    await runTo(bench, 95);
    expect(bench.asked("claim", "read")).toEqual([
      "claim reviewer soft",
      "claim reviewer soft",
      "read reviewer",
    ]);
    bench.service.give("reviewer", OTHER_SESSION);
    lostReads(bench);
    bench.hears();
    await runTo(bench, 96.1);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    await runTo(bench, 5 * MINUTE);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft", "claim reviewer soft"]);
    expect(lossesIn(bench)).toEqual([]);
  });

  test("K10, 3: each claim after lost leases is refused in the name of this session and process", async () => {
    const own = encodeRoleClaimAnswer({ result: "refused", reason: "held_by_other", holder: ME });
    for (const asksAgain of [false, true]) {
      const bench = await held();
      bench.service.loseLeases();
      bench.service.instead = (verb) => (verb === "claim" ? own : undefined);
      bench.forgetAsked();
      await runTo(bench, 90.5);
      if (asksAgain) bench.program.mail.want(REVIEWER);
      await runTo(bench, 6 * MINUTE);
      const pauses = waits(bench.askedAt("claim"));
      expect(pauses.slice(0, asksAgain ? 6 : 5)).toEqual(
        about([...(asksAgain ? [0.48] : []), 5, 10, 20, 40, 60])
      );
      expect(bench.hears()).toEqual(["reviewer silent"]);
    }
  });
});
