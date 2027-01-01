import { describe, expect, test } from "bun:test";
import {
  type Bench,
  MINUTE,
  OTHER_SESSION,
  REVIEWER,
  rightsTo,
  SESSION,
} from "../../test/native/role-bench";
import {
  epochOf,
  free,
  held,
  holdOf,
  newBench,
  runTo,
  THIRD_SESSION,
  takeOver,
  told,
} from "../../test/native/role-cases";
import type { Fault } from "../../test/native/role-service";

const LOST = "reviewer lost to ";
const LONG = told(30 * MINUTE);
const SILENT: Fault = { answer: "lost" };
const SLOW: Fault = { answer: { lateBy: 5_500 } };
const lostFor = (tries: number): readonly Fault[] =>
  Array.from({ length: tries }, () => ({ request: "lost" }));
const about = (seconds: readonly number[]) => seconds.map((at) => expect.closeTo(at, 0));
const beats = (from: number, to: number) =>
  Array.from({ length: to - from + 1 }, (_, i) => 90 * (from + i));

async function restored() {
  const bench = await held();
  const before = holdOf(bench);
  if (before === undefined) throw new Error("the role is not held");
  takeOver(bench);
  await bench.run(1);
  expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
  bench.service.role("reviewer").restore(before);
  bench.forgetAsked();
  const { epoch } = before;
  return { bench, before, epoch, release: `release reviewer release ${epoch}` };
}

async function wantedAndWaiting() {
  const old = await restored();
  old.bench.service.plan("release", LONG);
  old.bench.program.mail.want(REVIEWER);
  await old.bench.run(10);
  expect(old.bench.asked("claim", "read", "release")).toEqual(["claim reviewer soft", old.release]);
  old.bench.forgetAsked();
  return old;
}

describe("the release of an epoch that is over is told to wait", () => {
  test("rule 10: a look names another session, and the claim of the open wish is refused in its name", async () => {
    const { bench } = await wantedAndWaiting();
    bench.service.give("reviewer", THIRD_SESSION);
    await runTo(bench, 95);
    expect(bench.asked("claim", "read", "release")).toEqual([
      "read reviewer",
      "claim reviewer soft",
    ]);
    expect(bench.hears()).toEqual([`${LOST}${THIRD_SESSION}`]);
    free(bench);
    await runTo(bench, 5 * MINUTE);
    expect(bench.asked("claim", "release")).toEqual(["claim reviewer soft"]);
  });

  test("rule 10: a look names another session and ends a claim by force, and no claim goes", async () => {
    const { bench, release } = await restored();
    bench.service.plan("release", LONG);
    bench.program.mail.take(REVIEWER);
    await bench.run(10);
    bench.service.give("reviewer", THIRD_SESSION);
    await runTo(bench, 5 * MINUTE);
    expect(bench.asked("claim", "release")).toEqual([release]);
    expect(bench.hears()).toEqual([`${LOST}${THIRD_SESSION}`]);
  });

  for (const [what, goes] of [
    ["nobody with that epoch", free],
    ["no_lease", (bench: Bench) => bench.service.loseLeases()],
  ] as const) {
    test(`rule 10: it is carried out all the same, a look says ${what}, and the claim goes`, async () => {
      const { bench, epoch } = await wantedAndWaiting();
      goes(bench);
      await runTo(bench, 95);
      expect(bench.asked("claim", "read", "release")).toEqual([
        "read reviewer",
        "claim reviewer soft",
      ]);
      expect(holdOf(bench)?.session).toBe(SESSION);
      expect(epochOf(bench)).toBeGreaterThan(epoch);
      expect(bench.hears()).toEqual(["reviewer held"]);
    });
  }

  test("rule 10: it is carried out all the same, and the claim by force names the epoch of the look", async () => {
    const { bench, epoch, release } = await restored();
    bench.service.plan("release", LONG);
    bench.program.mail.take(REVIEWER);
    await bench.run(10);
    free(bench);
    await runTo(bench, 95);
    expect(bench.asked("claim", "read", "release")).toEqual([
      "read reviewer",
      release,
      "read reviewer",
      `claim reviewer hard seen ${epoch}`,
    ]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("rule 10: its first try has no answer and its repeat is told to wait, and a look ends both", async () => {
    const { bench, release } = await restored();
    bench.service.plan("release", { answer: "lost" }, LONG);
    bench.program.mail.want(REVIEWER);
    await runTo(bench, 95);
    expect(bench.asked("claim", "read", "release")).toEqual([
      "claim reviewer soft",
      release,
      release,
      "read reviewer",
      "claim reviewer soft",
    ]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("rule 10: both its tries have no answer, a look that comes late says nobody, and the claim goes at once", async () => {
    const { bench, release } = await restored();
    bench.random = 0.999;
    bench.service.plan("release", SILENT, SILENT);
    bench.service.plan("read", SLOW);
    bench.program.mail.want(REVIEWER);
    await bench.run(0.5);
    void bench.program.mail.holder(REVIEWER);
    await bench.run(10.5);
    expect(bench.asked("claim", "read", "release")).toEqual([
      "claim reviewer soft",
      release,
      "read reviewer",
      release,
      "claim reviewer soft",
    ]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("rule 10: each look still names this session with that epoch, and no claim goes", async () => {
    const { bench } = await wantedAndWaiting();
    await runTo(bench, 4 * MINUTE);
    expect(bench.asked("claim", "release")).toEqual([]);
    expect(bench.askedAt("read")).toEqual(about(beats(1, 2)));
    expect(bench.hears()).toEqual(["reviewer silent"]);
  });

  test("rule 11: the looks go on after the 12 minutes, and find that another session has come and gone", async () => {
    const { bench } = await wantedAndWaiting();
    await runTo(bench, 14 * MINUTE);
    bench.service.give("reviewer", THIRD_SESSION);
    await bench.run(MINUTE / 2);
    free(bench);
    await runTo(bench, 16 * MINUTE);
    expect(bench.askedAt("read")).toEqual(about(beats(1, 10)));
    expect(bench.askedAt("claim")).toEqual(about([900]));
    expect(bench.hears()).toEqual(["reviewer silent", "reviewer held", "reviewer answers"]);
  });

  for (const [tries, ...releases] of [
    ["", LONG],
    [", and its first try has no answer", { request: "lost" }, LONG],
  ] as const) {
    test(`rule 12: beside a hold after new rights a look goes at each heartbeat in place of the claim${tries}`, async () => {
      const bench = newBench();
      const before = bench.service.give("reviewer", SESSION, "process-1");
      free(bench);
      bench.start();
      await bench.run(2);
      expect(bench.hears()).toEqual(["reviewer held"]);
      expect(epochOf(bench)).toBeGreaterThan(before.epoch);
      bench.program.signInAgain(rightsTo("ACME", "OTHER"));
      await runTo(bench, MINUTE);
      bench.service.role("reviewer").restore(before);
      bench.service.plan("release", ...releases);
      bench.forgetAsked();
      await runTo(bench, 5 * MINUTE);
      const release = `release reviewer release ${before.epoch}`;
      expect(bench.asked("claim", "read", "release")).toEqual([
        "claim reviewer soft",
        ...releases.map(() => release),
        "read reviewer",
        "read reviewer",
      ]);
      free(bench);
      await runTo(bench, 365);
      expect(bench.askedAt("claim")).toEqual(about([90, 360]));
      expect(holdOf(bench)?.session).toBe(SESSION);
      expect(epochOf(bench)).toBeGreaterThan(before.epoch);
    });
  }
});

describe("a restore brings back an epoch of this session under a newer one", () => {
  for (const [what, fault] of [
    ["is lost", { request: "lost" }],
    ["has no answer", { answer: "lost" }],
  ] as const satisfies readonly (readonly [string, Fault])[]) {
    test(`rule 8: the release of the newer epoch ${what}, that of the older one is done, and the next wish has the role`, async () => {
      const { bench, epoch } = await restored();
      const before = holdOf(bench);
      if (before === undefined) throw new Error("the older epoch is not back");
      free(bench);
      bench.program.mail.want(REVIEWER);
      await bench.run(1);
      expect(bench.hears()).toEqual(["reviewer held"]);
      const newer = epochOf(bench);
      expect(newer).toBeGreaterThan(epoch);
      bench.service.role("reviewer").restore(before);
      bench.service.plan("claim", { answer: { lateBy: 5_500 } });
      bench.service.plan("release", fault);
      bench.program.mail.want(REVIEWER);
      await bench.run(0.5);
      bench.forgetAsked();
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(14);
      expect(new Set(bench.asked("release"))).toEqual(
        new Set([`release reviewer release ${newer}`, `release reviewer release ${epoch}`])
      );
      expect(holdOf(bench)).toBeUndefined();
      bench.program.mail.want(REVIEWER);
      await bench.run(10);
      expect(holdOf(bench)?.session).toBe(SESSION);
      expect(bench.hears()).toEqual(["reviewer held"]);
    });
  }

  test("rule 8: a late done for the first release does not count for the epoch that the last look has found again", async () => {
    const bench = await held();
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    bench.random = 0.999;
    void bench.program.mail.release(REVIEWER, "release");
    await runTo(bench, 12 * MINUTE - 5);
    expect(holdOf(bench)).toBeUndefined();
    bench.service.role("reviewer").restore(before);
    bench.service.plan("release", { answer: { lateBy: 5_700 } });
    void bench.program.mail.holder(REVIEWER);
    await bench.run(1);
    expect(holdOf(bench)).toBeUndefined();
    bench.service.role("reviewer").restore(before);
    bench.forgetAsked();
    await bench.run(4.6);
    expect(bench.asked("read", "release")).toEqual(["read reviewer"]);
    await bench.run(MINUTE);
    expect(new Set(bench.asked("release"))).toEqual(
      new Set([`release reviewer release ${before.epoch}`])
    );
    expect(holdOf(bench)).toBeUndefined();
  });

  test("rule 8: a late done for a release that a look has crossed is not the last word, and the lease that came back between them is released too", async () => {
    const bench = await held();
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    bench.random = 0.999;
    await runTo(bench, 12 * MINUTE - 4.5);
    bench.service.plan("release", { answer: { lateBy: 5_300 } });
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(0.5);
    expect(holdOf(bench)).toBeUndefined();
    bench.service.role("reviewer").restore(before);
    await runTo(bench, 18 * MINUTE + 1);
    expect(holdOf(bench)).toBeUndefined();
    expect(bench.hears()).toEqual([]);
  });

  test("rule 8: a heartbeat comes between a late done and the answer of the look that crossed it, and the lease that came back is released too", async () => {
    const bench = newBench();
    bench.start({ roles: [] });
    await bench.run(88.5);
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    bench.random = 0.999;
    await runTo(bench, 804);
    bench.service.plan("release", { answer: { lateBy: 5_300 } });
    bench.service.plan("read", { answer: { lateBy: 1_500 } });
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(0.5);
    expect(holdOf(bench)).toBeUndefined();
    bench.service.role("reviewer").restore(before);
    await bench.run(0.5);
    void bench.program.mail.holder(REVIEWER);
    await bench.run(6.5 * MINUTE);
    expect(holdOf(bench)).toBeUndefined();
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("rule 8: a late claim_again for a release that a look has crossed is not the last word, and the older lease that came back between them is released within seven minutes", async () => {
    const bench = newBench();
    bench.start({ roles: [] });
    await bench.run(88.5);
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    bench.random = 0.999;
    await runTo(bench, 807);
    bench.service.loseLeases();
    bench.service.plan("release", { answer: { lateBy: 5_300 } });
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(0.5);
    bench.service.role("reviewer").restore(before);
    await bench.run(7 * MINUTE);
    expect(holdOf(bench)).toBeUndefined();
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("rule 8: a late claim_again answers a receipt from before the release, a look has crossed it, and the older lease that came back between them is released within seven minutes", async () => {
    const bench = await held();
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    bench.random = 0;
    await runTo(bench, 715);
    bench.service.plan("receipt", { answer: "lost" }, { answer: { lateBy: 5_500 } });
    bench.service.store("m1");
    await runTo(bench, 718.8);
    bench.service.loseLeases();
    await runTo(bench, 719.7);
    void bench.program.mail.release(REVIEWER, "release");
    await runTo(bench, 720.6);
    bench.service.role("reviewer").restore(before);
    void bench.program.mail.holder(REVIEWER);
    await bench.run(7 * MINUTE);
    expect(holdOf(bench)).toBeUndefined();
    expect(bench.hears()).toEqual(["m1"]);
  });

  test("rule 8: a look from before the release arrives only once the release is done and the older lease has come back, and that one is released within seven minutes", async () => {
    const bench = await held();
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    bench.random = 0.999;
    await runTo(bench, 719.6);
    bench.service.plan("receipt", { answer: "lost" });
    bench.service.plan("read", { request: { lateBy: 5_900 } });
    bench.service.store("m1");
    await bench.run(0.1);
    void bench.program.mail.release(REVIEWER, "release");
    await runTo(bench, 720.6);
    void bench.program.mail.holder(REVIEWER);
    await runTo(bench, 726.4);
    expect(holdOf(bench)).toBeUndefined();
    bench.service.role("reviewer").restore(before);
    await bench.run(7 * MINUTE);
    expect(holdOf(bench)).toBeUndefined();
    expect(bench.hears()).toEqual(["m1"]);
  });

  test("rule 2: a late superseded for the release of an old epoch ends only that try, and the lease that a look has named again since is released", async () => {
    const { bench, before } = await restored();
    const role = bench.service.role("reviewer");
    role.hold = undefined;
    bench.random = 0.999;
    await runTo(bench, 12 * MINUTE - 6);
    role.restore(before);
    bench.service.plan("release", { request: { lateBy: 100 }, answer: { lateBy: 5_900 } });
    void bench.program.mail.holder(REVIEWER);
    await bench.run(0.05);
    expect(bench.asked("release")).toEqual([`release reviewer release ${before.epoch}`]);
    bench.service.give("reviewer", THIRD_SESSION);
    role.hold = undefined;
    await bench.run(0.5);
    role.restore(before);
    void bench.program.mail.holder(REVIEWER);
    await bench.run(5 * MINUTE);
    expect(holdOf(bench)).toBeUndefined();
  });

  for (const [what, ...faults] of [
    ["is answered superseded", { request: "lost" }, { answer: "lost" }],
    ["has no answer either", { request: "lost" }, { answer: "lost" }, ...lostFor(9)],
    [
      "is lost, and a look names nobody",
      { request: "lost" },
      { request: "lost" },
      { answer: "lost" },
      ...lostFor(9),
    ],
  ] as const satisfies readonly (readonly [string, ...Fault[]])[]) {
    test(`rule 2: two epochs come back one after the other, the release of the newer one is lost, the repeat of the older one's ${what}, and the open wish has the role`, async () => {
      const bench = await held();
      const older = holdOf(bench);
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(0.5);
      bench.program.mail.want(REVIEWER);
      await bench.run(0.5);
      const newer = holdOf(bench);
      if (older === undefined || newer === undefined) throw new Error("the role is not held");
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(0.5);
      bench.hears();
      bench.service.role("reviewer").restore(newer);
      bench.service.plan("claim", SLOW, SLOW);
      bench.service.plan("release", ...faults);
      bench.program.mail.want(REVIEWER);
      await bench.run(3);
      bench.service.role("reviewer").restore(older);
      await bench.run(5 * MINUTE);
      expect(epochOf(bench)).toBeGreaterThan(newer.epoch);
      expect(holdOf(bench)?.session).toBe(SESSION);
      expect(bench.hears()).toContain("reviewer held");
    });
  }
});

describe("the leases were lost and come back, and the release of the old epoch is told to wait 30 minutes", () => {
  async function lostAndBack() {
    const bench = await held();
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    bench.service.loseLeases();
    bench.service.plan("claim", { request: { lateBy: 1_000 } });
    bench.service.plan("release", LONG);
    bench.forgetAsked();
    await runTo(bench, 90.5);
    bench.service.role("reviewer").restore(before);
    await runTo(bench, 95);
    const release = `release reviewer release ${before.epoch}`;
    expect(bench.asked("claim", "release")).toEqual(["claim reviewer soft", release]);
    bench.forgetAsked();
    return { bench, epoch: before.epoch };
  }

  test("K3, 12: it is carried out all the same, and the host holds the role after the next look", async () => {
    const { bench, epoch } = await lostAndBack();
    free(bench);
    await runTo(bench, 4 * MINUTE);
    expect(bench.asked("claim", "release")).toEqual(["claim reviewer soft"]);
    expect(epochOf(bench)).toBeGreaterThan(epoch);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(bench.hears()).toEqual([]);
  });

  test("K3, 12: another session takes the role after that, and the host hears of it", async () => {
    const { bench } = await lostAndBack();
    bench.service.give("reviewer", OTHER_SESSION);
    await runTo(bench, 40 * MINUTE);
    expect(bench.asked("claim", "release")).toEqual([]);
    expect(holdOf(bench)?.session).toBe(OTHER_SESSION);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
  });

  test("K3, 12: it is carried out only after 14 minutes, and the host claims by force then", async () => {
    const { bench, epoch } = await lostAndBack();
    await runTo(bench, 14 * MINUTE);
    expect(bench.asked("claim", "release")).toEqual([]);
    free(bench);
    bench.program.mail.take(REVIEWER);
    await runTo(bench, 15 * MINUTE + 5);
    expect(bench.asked("claim", "release")).toEqual([`claim reviewer hard seen ${epoch}`]);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(bench.hears()).toEqual(["reviewer silent", "reviewer answers", "reviewer held"]);
  });
});

describe("the tries of a release have no answer for a minute, and a look names another session", () => {
  for (const [what, isHeldOld] of [
    ["is held anew", false],
    ["is answered held with the old epoch first", true],
  ] as const) {
    test(`K5, 5: that session lets go before the host's claim can go out, and the claim ${what}`, async () => {
      const bench = await held();
      const before = holdOf(bench);
      if (before === undefined) throw new Error("the role is not held");
      bench.service.isSilentTo = (text) => text.startsWith("release");
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(10);
      bench.service.give("reviewer", OTHER_SESSION);
      void bench.program.mail.holder(REVIEWER);
      await bench.run(1);
      free(bench);
      if (isHeldOld) bench.service.role("reviewer").restore(before);
      bench.forgetAsked();
      bench.program.mail.want(REVIEWER);
      await bench.run(1);
      bench.service.isSilentTo = () => false;
      await bench.run(2 * MINUTE);
      expect(bench.asked("claim")).toHaveLength(isHeldOld ? 2 : 1);
      expect(epochOf(bench)).toBeGreaterThan(before.epoch);
      expect(holdOf(bench)?.session).toBe(SESSION);
      expect(bench.hears()).toEqual(["reviewer held"]);
    });
  }

  test("K5, 5: that session keeps the role, the claim is refused, and the host hears of it", async () => {
    const bench = await held();
    bench.service.isSilentTo = (text) => text.startsWith("release");
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(10);
    bench.service.give("reviewer", OTHER_SESSION);
    void bench.program.mail.holder(REVIEWER);
    await bench.run(1);
    bench.forgetAsked();
    bench.program.mail.want(REVIEWER);
    await bench.run(50);
    bench.service.isSilentTo = () => false;
    await bench.run(2 * MINUTE);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(holdOf(bench)?.session).toBe(OTHER_SESSION);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
  });
});

describe("a late held names an epoch that is over beside a newer hold", () => {
  const lateHeld = async (carriesOut: (bench: Bench) => void, ...releases: readonly Fault[]) => {
    const { bench, before, release } = await restored();
    await runTo(bench, 80);
    bench.service.plan("claim", { answer: { lateBy: 15_000 } });
    bench.service.plan("release", ...releases);
    bench.program.mail.want(REVIEWER);
    await runTo(bench, 88);
    carriesOut(bench);
    await runTo(bench, 94);
    expect(bench.hears()).toEqual(["reviewer held"]);
    bench.forgetAsked();
    return { bench, before, release };
  };

  test("rule 12: its release has to wait, and the claims after new rights go on", async () => {
    const { bench } = await lateHeld(free, LONG);
    await runTo(bench, 98);
    bench.program.signInAgain(rightsTo("ACME", "OTHER"));
    await runTo(bench, 5 * MINUTE);
    expect(bench.askedAt("claim")).toEqual(about([98, 180, 270]));
    expect(bench.asked("read", "release")).toEqual([]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("rule 8: its release goes and has no answer, and the mail and the claims of the hold go on", async () => {
    const { bench, release } = await lateHeld(
      () => {},
      {},
      { request: "lost" },
      { request: "lost" }
    );
    await runTo(bench, 96);
    expect(bench.asked("claim", "read", "release")).toEqual([release]);
    bench.service.store("m1");
    await runTo(bench, 97);
    expect(bench.hears()).toEqual(["m1"]);
    await runTo(bench, 3 * MINUTE);
    expect(bench.asked("release")).toEqual([release, release, release]);
    expect(bench.asked("claim")).toEqual([]);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(bench.hears()).toEqual([]);
  });

  test("rule 2: its release is done while the hold's has no answer, and the next claim waits until that one is 5 seconds old", async () => {
    const { bench, before } = await lateHeld(() => {}, {}, SLOW, SILENT);
    bench.service.role("reviewer").restore(before);
    await runTo(bench, 96);
    void bench.program.mail.release(REVIEWER, "release");
    await runTo(bench, 100.7);
    expect(bench.askedAt("release")).toEqual(about([95, 100]));
    expect(holdOf(bench)).toBeUndefined();
    bench.program.mail.want(REVIEWER);
    await runTo(bench, 106);
    expect(bench.askedAt("claim")).toEqual(about([105]));
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("rule 8: the host lets the role go, and the hold is released before that epoch", async () => {
    const { bench, release } = await lateHeld(() => {}, {}, { request: "lost" });
    await runTo(bench, 96);
    const epoch = epochOf(bench);
    const ends: string[] = [];
    void bench.program.mail.release(REVIEWER, "release").then((end) => ends.push(end));
    await runTo(bench, 102);
    expect(bench.asked("release")).toEqual([release, `release reviewer release ${epoch}`]);
    expect(holdOf(bench)).toBeUndefined();
    expect(ends).toEqual(["taken"]);
  });

  test("rule 8: the rights to the role end, and the hold is released before that epoch", async () => {
    const { bench, release } = await lateHeld(
      () => {},
      {},
      { request: "lost" },
      { request: "lost" }
    );
    await runTo(bench, 96);
    const epoch = epochOf(bench);
    bench.program.signInAgain(rightsTo("OTHER"));
    await runTo(bench, 104);
    expect(bench.asked("release")).toEqual([release, release, `release reviewer release ${epoch}`]);
    expect(holdOf(bench)).toBeUndefined();
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
  });
});
