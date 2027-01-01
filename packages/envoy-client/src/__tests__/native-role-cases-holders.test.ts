import { describe, expect, test } from "bun:test";
import { encodeRoleClaimAnswer, encodeRoleLeaseRead } from "@legion/contracts/envoy-native";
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

const HALF_AN_HOUR = 30 * MINUTE;
const LOST = "reviewer lost to ";
const LOST_TO_B = `${LOST}${OTHER_SESSION}`;
const HELD = "reviewer held";
const PENDING = "reviewer pending";
const NAMELESS = '{"protocol":1,"result":"refused","reason":"held_by_other"}';
const SUPERSEDED = '{"protocol":1,"result":"superseded"}';
const told = (seconds: number) => ({
  answer: { raw: `{"protocol":1,"result":"unavailable","retry_after_ms":${seconds * 1_000}}` },
});
const ownRefusal = encodeRoleClaimAnswer({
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
const SOFT = "claim reviewer soft";
const forced = (epoch: bigint) => `claim reviewer hard seen ${epoch}`;
const holdOf = (bench: Bench) => bench.service.role("reviewer").hold;
const about = (seconds: readonly number[]) => seconds.map((wait) => expect.closeTo(wait, 0));
const ofRole = (heard: readonly string[]) => heard.filter((word) => word.startsWith("reviewer"));
const losses = (heard: readonly string[]) => heard.filter((word) => word.startsWith(LOST));

async function idle(): Promise<Bench> {
  const bench = newBench();
  bench.start({ roles: [] });
  await bench.run(1);
  return bench.forgetAsked();
}

describe("a look that names this session", () => {
  test("K14, 4: it confirms the hold that the host has claimed again, and the claim without an answer does not go again", async () => {
    const bench = await held();
    bench.service.plan("claim", ...Array(2).fill({ answer: "lost" }));
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    void bench.program.mail.holder(REVIEWER);
    await bench.run(6);
    const claims = bench.asked("claim");
    takeOver(bench);
    await bench.run(5 * MINUTE);
    expect(bench.asked("claim")).toEqual(claims);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    expect(holdOf(bench)?.session).toBe(OTHER_SESSION);
  });

  test("K22, 8: it shows the lease as handed back, and the claim that waits goes on", async () => {
    const bench = await held();
    void bench.program.mail.release(REVIEWER, "hand_back");
    await bench.run(1);
    bench.service.plan("claim", told(HALF_AN_HOUR));
    bench.program.mail.want(REVIEWER);
    await runTo(bench, 29 * MINUTE);
    expect(bench.asked("claim")).toEqual([SOFT]);
    expect(bench.hears()).not.toContain(HELD);
    await runTo(bench, 32 * MINUTE);
    expect(bench.asked("claim")).toEqual([SOFT, SOFT]);
    expect(bench.hears()).toContain(HELD);
  });

  for (const byForce of [false, true]) {
    test(`K5, 8: a try of its release has no answer yet, and the look ends no wish${byForce ? " by force" : ""}`, async () => {
      const bench = await held();
      const epoch = epochOf(bench);
      bench.service.plan(
        "release",
        { request: { lateBy: 8_000 }, answer: "lost" },
        told(HALF_AN_HOUR)
      );
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(6);
      if (byForce) bench.program.mail.take(REVIEWER, epoch);
      else bench.program.mail.want(REVIEWER);
      void bench.program.mail.holder(REVIEWER);
      await bench.run(MINUTE);
      expect(bench.hears()).not.toContain(HELD);
      await bench.run(34 * MINUTE);
      expect(holdOf(bench)?.session).toBe(SESSION);
      expect(epochOf(bench)).toBeGreaterThan(epoch);
      expect(bench.hears().at(-1)).not.toStartWith(LOST);
    });
  }
});

describe("a claim that the service has told to wait half an hour", () => {
  test("rule 11: the looks go on after the 12 minutes, and the host hears who took the role in the twentieth", async () => {
    const bench = newBench();
    bench.service.plan("claim", told(HALF_AN_HOUR));
    bench.start();
    await runTo(bench, 20 * MINUTE);
    expect(bench.askedAt("read")).toHaveLength(13);
    bench.hears();
    bench.service.give("reviewer", OTHER_SESSION);
    await runTo(bench, 20 * MINUTE + 95);
    expect(bench.hears()).toContain(LOST_TO_B);
    await runTo(bench, 40 * MINUTE);
    expect(bench.asked("claim")).toEqual([SOFT]);
  });

  for (const [who, comes] of [
    ["has gone by then", (bench: Bench) => bench.service.goesAway(OTHER_SESSION)],
    ["has handed the role back", (bench: Bench) => bench.service.handBack("reviewer")],
  ] as const) {
    test(`K22, 6: a look names a session that ${who}, and the claim wins after its wait`, async () => {
      const bench = newBench();
      bench.service.plan("claim", told(HALF_AN_HOUR));
      bench.start();
      await bench.run(1);
      bench.service.give("reviewer", OTHER_SESSION);
      comes(bench);
      await runTo(bench, 29 * MINUTE);
      expect(losses(bench.hears())).toEqual([]);
      expect(bench.asked("claim")).toEqual([SOFT]);
      await runTo(bench, 31 * MINUTE);
      expect(bench.asked("claim")).toEqual([SOFT, SOFT]);
      expect(bench.hears()).toContain(HELD);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }

  test("K22, 6: at a /clear a look names the program's last session, and the claim wins after its wait", async () => {
    const bench = newBench();
    bench.service.give("reviewer", FOURTH_SESSION, "process-1");
    bench.service.plan("claim", told(HALF_AN_HOUR));
    bench.start({ previous: FOURTH_SESSION });
    await runTo(bench, 29 * MINUTE);
    expect(losses(bench.hears())).toEqual([]);
    await runTo(bench, 31 * MINUTE);
    expect(bench.asked("claim")).toEqual(Array(2).fill(`${SOFT} after ${FOURTH_SESSION}`));
    expect(bench.hears()).toContain(HELD);
  });

  test("K22, 6: a look names a live session, the host hears of it at once, and no claim goes after the wait", async () => {
    const bench = newBench();
    bench.service.plan("claim", told(HALF_AN_HOUR));
    bench.start();
    await bench.run(1);
    bench.service.give("reviewer", OTHER_SESSION);
    await runTo(bench, 91);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    await runTo(bench, 35 * MINUTE);
    expect(bench.asked("claim")).toEqual([SOFT]);
    expect(bench.hears()).toEqual([]);
  });

  for (const takes of [7, 8])
    test(`rule 15: a look is answered after ${takes} seconds and names the session before, and the host has the role that a later claim has won`, async () => {
      const bench = newBench();
      bench.service.give("reviewer", OTHER_SESSION);
      bench.service.plan("claim", ...Array<ReturnType<typeof told>>(9).fill(told(1)));
      bench.service.plan("read", { request: "lost" }, { answer: { lateBy: takes * 1_000 } });
      bench.start();
      await bench.run(1);
      void bench.program.mail.holder(REVIEWER);
      while (bench.asked("read").length < 2) await bench.run(0.05);
      free(bench);
      const before = bench.asked("claim").length;
      while (bench.asked("claim").length === before) await bench.run(0.05);
      bench.service.give("reviewer", SESSION, "process-1");
      await bench.run(2 * MINUTE);
      expect(bench.hears()).toEqual([HELD]);
      expect(bench.asked("release")).toEqual([]);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });

  for (const [what, arrivesAfter, asksAt] of [
    ["after the claim was told to wait", 0, 1],
    ["five seconds after a claim that has no answer yet", 5_500, 5.2],
  ] as const)
    test(`rule 15: a look goes out ${what}, names a live session, and the host hears of it at once`, async () => {
      const bench = newBench();
      bench.service.give("reviewer", OTHER_SESSION);
      bench.random = 0.999;
      bench.service.plan("claim", { request: { lateBy: arrivesAfter }, ...told(HALF_AN_HOUR) });
      bench.service.plan("read", { answer: { lateBy: 700 } });
      bench.start();
      await runTo(bench, asksAt);
      void bench.program.mail.holder(REVIEWER);
      await bench.run(2);
      expect(bench.hears()).toEqual([LOST_TO_B]);
      expect(bench.asked("claim", "read")).toEqual([SOFT, "read reviewer"]);
    });

  test("rule 15: a slow look that went out just after a claim names the session before, and the host has the role that this claim wins", async () => {
    const bench = await held();
    const epoch = epochOf(bench);
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan(
      "claim",
      { request: { lateBy: 5_500 }, ...told(HALF_AN_HOUR) },
      { request: { lateBy: 2_000 }, answer: "lost" }
    );
    bench.service.plan("read", { answer: { lateBy: 4_600 } });
    bench.program.mail.want(REVIEWER);
    await bench.run(5.7);
    expect(bench.asked("claim")).toEqual([SOFT, SOFT]);
    bench.program.mail.push("reviewer", epoch);
    await bench.run(0.5);
    expect(bench.asked("read")).toEqual(["read reviewer"]);
    free(bench);
    await bench.run(90);
    expect(bench.asked("release")).toEqual([]);
    expect(holdOf(bench)?.session).toBe(SESSION);
    expect(bench.hears()).toEqual([LOST_TO_B, HELD]);
  });

  test("K22, 6: a look names another process of this session, and the claim goes on after its wait", async () => {
    const bench = newBench();
    bench.service.plan("claim", told(HALF_AN_HOUR));
    bench.start();
    await bench.run(1);
    bench.service.give("reviewer", SESSION, "process-0");
    await runTo(bench, 91);
    expect(bench.hears()).toEqual([PENDING]);
    bench.service.goesAway(SESSION, "process-0");
    await runTo(bench, 31 * MINUTE);
    expect(bench.asked("claim")).toEqual([SOFT, SOFT]);
    expect(bench.hears().at(-1)).toBe(HELD);
  });

  test("K22, 6: by force with the epoch that still stands, or with nobody left, it goes after its wait and wins", async () => {
    for (const isLetGo of [false, true]) {
      const bench = await idle();
      const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
      bench.service.plan("claim", told(HALF_AN_HOUR));
      bench.program.mail.take(REVIEWER, epoch);
      await runTo(bench, 2 * MINUTE);
      if (isLetGo) {
        bench.service.give("reviewer", THIRD_SESSION);
        free(bench);
      }
      await runTo(bench, 29 * MINUTE);
      expect(losses(bench.hears())).toEqual([]);
      await runTo(bench, 31 * MINUTE);
      expect(bench.asked("claim").slice(0, 2)).toEqual([forced(epoch), forced(epoch)]);
      expect(bench.hears()).toContain(HELD);
    }
  });

  test("K22, 6: by force with the epoch that the look names, the host hears of no loss while the claim waits", async () => {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    const { epoch } = bench.service.give("reviewer", THIRD_SESSION);
    bench.forgetAsked().service.plan("claim", told(HALF_AN_HOUR));
    bench.program.mail.take(REVIEWER, epoch);
    await runTo(bench, 29 * MINUTE);
    expect(losses(bench.hears())).toEqual([]);
    await runTo(bench, 32 * MINUTE);
    expect(bench.asked("claim").slice(0, 2)).toEqual([forced(epoch), forced(epoch)]);
    expect(bench.hears()).toContain(HELD);
  });

  test("K22, 6: by force with the epoch that the look names, after the old hold is lost to B, the host hears no second name while the claim waits", async () => {
    const bench = await held();
    const seen = bench.service.role("reviewer").epoch + 2n;
    bench.forgetAsked().hears();
    bench.service.plan("claim", told(HALF_AN_HOUR));
    bench.program.mail.take(REVIEWER, seen);
    await bench.run(2);
    takeOver(bench);
    await bench.run(3 * MINUTE);
    expect(losses(bench.hears())).toEqual([LOST_TO_B]);
    expect(bench.service.give("reviewer", THIRD_SESSION).epoch).toBe(seen);
    await bench.run(25 * MINUTE);
    expect(losses(bench.hears())).toEqual([]);
    await bench.run(5 * MINUTE);
    expect(bench.asked("claim").slice(0, 2)).toEqual([forced(seen), forced(seen)]);
    expect(bench.hears()).toContain(HELD);
  });

  test("K4, 7: by force with an epoch, a look names a holder with a higher one, the host hears of it, and no claim goes", async () => {
    for (const session of [THIRD_SESSION, OTHER_SESSION]) {
      const bench = await idle();
      const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
      bench.service.plan("claim", told(HALF_AN_HOUR));
      bench.program.mail.take(REVIEWER, epoch);
      await runTo(bench, 2);
      const later = bench.service.give("reviewer", session);
      await runTo(bench, 92);
      expect(bench.hears()).toEqual([`${LOST}${session}`]);
      await runTo(bench, 35 * MINUTE);
      expect(bench.asked("claim")).toEqual([forced(epoch)]);
      expect(holdOf(bench)).toBe(later);
    }
  });

  for (const [who, comes] of [
    ["has gone", (bench: Bench) => bench.service.goesAway(OTHER_SESSION)],
    ["has handed the role back", (bench: Bench) => bench.service.handBack("reviewer")],
  ] as const) {
    test(`K4, 4: by force without an epoch, a look names a session that ${who}, and a soft claim wins after the wait`, async () => {
      const bench = await idle();
      bench.service.plan("claim", told(HALF_AN_HOUR));
      bench.program.mail.take(REVIEWER);
      await runTo(bench, 5);
      bench.service.give("reviewer", OTHER_SESSION);
      comes(bench);
      await runTo(bench, 29 * MINUTE);
      expect(losses(bench.hears())).toEqual([]);
      await runTo(bench, 31 * MINUTE);
      expect(bench.asked("claim")).toEqual(["claim reviewer hard", SOFT]);
      expect(bench.hears()).toContain(HELD);
    });
  }

  test("K22, 7: the rights change, another session takes the role, and the host hears of it by the next look", async () => {
    const bench = await held();
    bench.service.plan("claim", told(HALF_AN_HOUR));
    bench.program.signInAgain(rightsTo("ACME", "OTHER"));
    await bench.run(1);
    bench.service.give("reviewer", OTHER_SESSION);
    await bench.run(91);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    await bench.run(35 * MINUTE);
    expect(bench.asked("claim")).toEqual([SOFT]);
  });

  test("K20, 7: the library's own claim after a not_allowed waits, and the host hears of the holder by the next look", async () => {
    const bench = newBench();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.start();
    await bench.run(1);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    bench.program.signInAgain(rightsTo("OTHER"));
    await bench.run(1);
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
    bench.forgetAsked().service.plan("claim", told(HALF_AN_HOUR));
    bench.program.signInAgain(rightsTo("ACME"));
    await bench.run(92);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    await bench.run(35 * MINUTE);
    expect(bench.asked("claim")).toEqual([SOFT]);
  });

  test("K22, 10: a look names a session that has gone since it took the role, and the host hears of its loss and then of its hold", async () => {
    const bench = await held();
    bench.service.plan("claim", told(HALF_AN_HOUR));
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.goesAway(OTHER_SESSION);
    await bench.run(91);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    await bench.run(30 * MINUTE);
    expect(bench.asked("claim")).toEqual([SOFT, SOFT]);
    expect(bench.hears()).toContain(HELD);
  });
});

describe("a claim of this process that is younger than 5 seconds and has no answer", () => {
  const LATE = { request: { lateBy: 3_000 } };
  const FORCED = "claim reviewer hard";
  const LOOK = "read reviewer";
  const want = ({ program }: Bench) => program.mail.want(REVIEWER);

  async function comesBack(bench: Bench): Promise<void> {
    bench.program.break();
    await bench.run(0.1);
    bench.program.comeBack();
    await bench.run(0.2);
  }

  async function wantedOverABreak(next: ReturnType<typeof told> | object, words = 1) {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", LATE, next);
    for (let word = 0; word < words; word += 1) {
      want(bench);
      await bench.run(0.4);
    }
    await comesBack(bench);
    return bench;
  }

  async function takenOverABreak() {
    const bench = await idle();
    bench.service.plan("claim", LATE);
    bench.program.mail.take(REVIEWER);
    await bench.run(0.4);
    expect(bench.asked("claim", "read")).toEqual([LOOK, FORCED]);
    bench.service.give("reviewer", OTHER_SESSION);
    await comesBack(bench);
    return bench;
  }

  async function forcedOverABreak() {
    const bench = await idle();
    const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", LATE, told(120));
    bench.program.mail.take(REVIEWER, epoch);
    await bench.run(0.4);
    bench.service.give("reviewer", OTHER_SESSION);
    await comesBack(bench);
    expect(new Set(bench.asked("claim"))).toEqual(new Set([forced(epoch)]));
    return lookedAt(bench);
  }

  async function lookedAt(bench: Bench): Promise<Bench> {
    void bench.program.mail.holder(REVIEWER);
    await bench.run(0.1);
    return bench;
  }

  const courses = [
    [
      4,
      "from the connection before, and a look names B",
      async () => lookedAt(await wantedOverABreak(told(120))),
      [SOFT, SOFT, LOOK],
    ],
    [
      4,
      "from the host's word before, and a look names B",
      async () => lookedAt(await wantedOverABreak(told(120), 2)),
      [SOFT, SOFT, LOOK],
    ],
    [
      4,
      "from the rights before, and a look names B",
      async () => {
        const bench = await idle();
        bench.service.give("reviewer", OTHER_SESSION);
        bench.service.plan("claim", LATE, told(120));
        want(bench);
        await bench.run(0.4);
        bench.program.signInAgain(rightsTo("ACME", "OPS"));
        await bench.run(0.3);
        return lookedAt(bench);
      },
      [SOFT, SOFT, LOOK],
    ],
    [
      5,
      "from the connection before, and the next claim is refused in B's name",
      () => wantedOverABreak({}),
      [SOFT, SOFT],
    ],
    [
      5,
      "from the connection before, and the next claim is refused without a name",
      () => wantedOverABreak({ answer: { raw: NAMELESS } }),
      [SOFT, SOFT],
    ],
    [4, "by force without an epoch, and a look names B", takenOverABreak, [LOOK, FORCED, LOOK]],
    [
      4,
      "by force with an epoch, and a look names B with a higher one",
      forcedOverABreak,
      undefined,
    ],
  ] as const;

  for (const [run, what, course, asked] of courses) {
    test(`K23, ${run}: it is ${what}, B lets go, and the host has the role that this claim wins`, async () => {
      const bench = await course();
      const before = bench.asked("claim", "read");
      if (asked !== undefined) expect(before).toEqual([...asked]);
      free(bench);
      await bench.run(6);
      expect(bench.hears()).toEqual([HELD]);
      expect(bench.asked("claim", "read")[before.length]).toBe(LOOK);
      expect(bench.asked("release")).toEqual([]);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }

  for (const [, what, course, asked] of courses.filter(([, , , asked]) => asked?.[0] === SOFT)) {
    test(`rule 2: it is ${what}, B keeps the role, and one look after the 5 seconds tells the host`, async () => {
      const bench = await course();
      await bench.run(3.8);
      expect(bench.hears()).toEqual([]);
      await bench.run(1.5);
      expect(bench.hears()).toEqual([LOST_TO_B]);
      await bench.run(MINUTE);
      expect(bench.asked("claim", "read")).toEqual([...(asked ?? []), LOOK]);
      expect(bench.hears()).toEqual([]);
    });
  }

  async function lostToBAndWanted(first: object, next: object) {
    const bench = await held();
    const before = holdOf(bench);
    takeOver(bench);
    await bench.run(1);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    bench.service.give("reviewer", THIRD_SESSION);
    bench.forgetAsked().service.plan("claim", first, next);
    want(bench);
    await bench.run(0.4);
    await comesBack(bench);
    expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT]);
    return { bench, before };
  }

  for (const isFreed of [true, false]) {
    test(`rule 2: the host knows the role as lost to B, the next claim is refused in C's name, and ${isFreed ? "the host has the role that this claim wins" : "one look after the 5 seconds tells the host"}`, async () => {
      const { bench } = await lostToBAndWanted(LATE, {});
      if (isFreed) free(bench);
      await bench.run(3.8);
      expect(bench.hears()).toEqual([]);
      await bench.run(1.5);
      expect(bench.hears()).toEqual([isFreed ? HELD : `${LOST}${THIRD_SESSION}`]);
      expect(bench.asked("claim", "read").slice(0, 3)).toEqual([SOFT, SOFT, LOOK]);
    });
  }

  test("rule 2: the host knows the role as lost to B, C is known by then, and the host hears of neither with its next word", async () => {
    const { bench } = await lostToBAndWanted(LATE, {});
    bench.service.plan("read", { answer: { lateBy: 1_000 } });
    bench.program.mail.take(REVIEWER);
    await bench.run(0.5);
    expect(bench.hears()).toEqual([]);
    free(bench);
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  for (const isNamed of [true, false]) {
    test(`rule 2: the next claim is refused ${isNamed ? "in C's name" : "without a name"}, the look after the 5 seconds names an epoch of this process that is over, and the host has the role in the end`, async () => {
      const { bench, before } = await lostToBAndWanted(
        { request: "lost" },
        isNamed ? {} : { answer: { raw: NAMELESS } }
      );
      if (before === undefined) throw new Error("the first claim won no hold");
      bench.service.role("reviewer").restore(before);
      await bench.run(MINUTE);
      expect(bench.asked("release")).toEqual([`release reviewer release ${before.epoch}`]);
      expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT, LOOK, SOFT]);
      expect(bench.hears()).toEqual([HELD]);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }

  async function lostToBWithinTheWish() {
    const bench = await held();
    const before = holdOf(bench);
    bench.service.plan("claim", { request: "lost" }, told(120));
    want(bench);
    await bench.run(0.4);
    await comesBack(bench);
    bench.service.give("reviewer", OTHER_SESSION);
    await lookedAt(bench);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    bench.service.give("reviewer", THIRD_SESSION);
    await lookedAt(bench);
    expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT, LOOK, LOOK]);
    return { bench, before };
  }

  test("rule 2: the host has lost its old hold to B since it asked again, a look names C, and the host hears of C after the 5 seconds", async () => {
    const { bench } = await lostToBWithinTheWish();
    await bench.run(3.5);
    expect(bench.hears()).toEqual([]);
    await bench.run(1.5);
    expect(bench.hears()).toEqual([`${LOST}${THIRD_SESSION}`]);
    expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT, LOOK, LOOK, LOOK]);
  });

  test("rule 2: the host has lost its old hold to B since it asked again, the look after the 5 seconds names an epoch of this process that is over, and the host hears nothing of C", async () => {
    const { bench, before } = await lostToBWithinTheWish();
    if (before === undefined) throw new Error("the first claim won no hold");
    bench.service.role("reviewer").restore(before);
    await bench.run(3 * MINUTE);
    expect(bench.asked("release")).toEqual([`release reviewer release ${before.epoch}`]);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("section 2: a claim from before the host's last word is refused in B's name, B lets go, and the host hears of its hold alone", async () => {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan(
      "claim",
      { request: "lost" },
      { answer: { lateBy: 500 } },
      { answer: "lost" }
    );
    want(bench);
    await bench.run(0.4);
    await comesBack(bench);
    want(bench);
    await bench.run(1);
    expect(bench.hears()).toEqual([]);
    free(bench);
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  for (const isForced of [false, true]) {
    test(`K23, 12: ${isForced ? "by force" : "softly"}, the connection breaks at once, the next claim is refused in B's name, and the host hears of B with the look 5 seconds after the silent claim`, async () => {
      const bench = await idle();
      const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
      bench.service.plan("claim", { request: "lost" });
      if (isForced) bench.program.mail.take(REVIEWER, epoch - 1n);
      else want(bench);
      await bench.run(0.1);
      const [silentAt = 0] = bench.askedAt("claim");
      await comesBack(bench);
      expect(bench.asked("claim")).toHaveLength(2);
      while (bench.now < silentAt + 5) {
        expect(bench.hears()).toEqual([]);
        await bench.run(0.1);
      }
      await bench.run(0.2);
      expect(bench.hears()).toEqual([LOST_TO_B]);
      await bench.run(10 * MINUTE);
      expect(bench.asked("claim")).toHaveLength(2);
    });
  }

  for (const isQuick of [false, true]) {
    test(`K23, 7: each claim is told to wait a second, and ${isQuick ? "the looks are answered at once: the host hears of B, and no claim goes any more" : "one look from before the last forty names B a minute late: the wish stays open"}`, async () => {
      const bench = await idle();
      bench.service.give("reviewer", OTHER_SESSION);
      bench.service.plan("claim", ...Array(150).fill(told(1)));
      const { isSilentTo } = bench.service;
      if (!isQuick) bench.service.plan("read", { answer: { lateBy: MINUTE * 1_000 } });
      want(bench);
      await bench.run(0.5);
      void bench.program.mail.holder(REVIEWER);
      if (!isQuick) {
        while (bench.asked("read").length === 0) await bench.run(0.05);
        const [askedAt = 0] = bench.askedAt("read");
        bench.service.isSilentTo = (text) => text.startsWith("read");
        await runTo(bench, askedAt + 59.9);
        expect(bench.asked("claim").length).toBeGreaterThan(40);
        await bench.run(1);
        expect(losses(bench.hears())).toEqual([]);
        bench.service.isSilentTo = isSilentTo;
        free(bench);
        await bench.run(4 * MINUTE);
        expect(losses(bench.hears())).toEqual([]);
        expect(holdOf(bench)?.session).toBe(SESSION);
        return;
      }
      await bench.run(3 * MINUTE);
      expect(bench.hears()).toEqual([LOST_TO_B]);
      const { length } = bench.asked("claim");
      await bench.run(10 * MINUTE);
      expect(bench.asked("claim")).toHaveLength(length);
    });
  }

  test("K23, 7: each claim is told to wait a second, and the look that names B is answered 23 seconds late, just before its repeat: the wish stays open", async () => {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", ...Array(150).fill(told(1)));
    const lost = { request: "lost" } as const;
    bench.service.plan("read", lost, lost, lost, { answer: { lateBy: 23_000 } });
    want(bench);
    await bench.run(0.5);
    void bench.program.mail.holder(REVIEWER);
    while (bench.asked("read").length < 4) await bench.run(0.05);
    const before = bench.asked("claim").length;
    await bench.run(22.9);
    expect(bench.asked("claim").length - before).toBeGreaterThan(15);
    await bench.run(0.3);
    expect(bench.asked("read")).toHaveLength(4);
    expect(losses(bench.hears())).toEqual([]);
  });

  test("K23, 6: its repeat 5 seconds later is refused in B's name, and the host hears it at once", async () => {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", { request: "lost" });
    want(bench);
    while (bench.asked("claim").length < 2) await bench.run(0.05);
    await bench.run(0.05);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT]);
  });

  test("rule 2: it is from the connection before, the next claim is not allowed, and the host hears it at once", async () => {
    const bench = await wantedOverABreak({
      answer: { raw: '{"protocol":1,"result":"refused","reason":"not_allowed"}' },
    });
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
  });
});

describe("a word from before the host's wish", () => {
  test("K13, 21: a slow look names B, who has let the role go, while the claim by force waits, and the host holds the role in the end", async () => {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("read", { answer: { lateBy: 9_000 } });
    void bench.program.mail.holder(REVIEWER);
    await bench.run(1);
    bench.service.loseLeases();
    bench.service.plan("claim", told(30));
    bench.program.mail.take(REVIEWER);
    await bench.run(5 * MINUTE);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("K23, 1: a claim from before the host's last word is refused in B's name with handed_back, an older look names B, and the wish stays open", async () => {
    const bench = await idle();
    bench.random = 0.99;
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", { request: "lost" }, { answer: { lateBy: 700 } }, told(1));
    bench.service.plan("read", { answer: { lateBy: 5_050 } });
    bench.program.mail.want(REVIEWER);
    await bench.run(0.2);
    void bench.program.mail.holder(REVIEWER);
    while (bench.asked("read").length === 0) await bench.run(0.05);
    bench.service.handBack("reviewer");
    while (bench.asked("claim").length < 2) await bench.run(0.05);
    bench.program.mail.want(REVIEWER);
    await bench.run(6);
    expect(losses(bench.hears())).toEqual([]);
    free(bench);
    await bench.run(6 * MINUTE);
    expect(bench.hears().at(-1)).toBe(HELD);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("K13, 22: the refusal of an older claim ends no wish by force, and the host holds the role in the end", async () => {
    const bench = newBench();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", { answer: { lateBy: 3_000 } });
    bench.start();
    await bench.run(1);
    free(bench);
    bench.service.plan("read", { answer: { lateBy: 4_000 } });
    bench.program.mail.take(REVIEWER);
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });
});

describe("answers that contradict each other after a role's lease has gone back", () => {
  const LOST_TO_C = `${LOST}${THIRD_SESSION}`;
  const live = (session: string) => ({
    session,
    client_instance_id: "other",
    holder_state: "live" as const,
    last_seen: null,
    handed_back: false,
  });

  for (const [who, word] of [
    ["B", undefined],
    ["C", LOST_TO_C],
    ["nobody", undefined],
  ] as const) {
    test(`K23, 13: a look says nobody, the claim is refused in C's name, a look names B and an older one says nobody, and what the next look says counts: ${who}`, async () => {
      const bench = await idle();
      const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
      const says = (session?: string) => ({
        raw: encodeRoleLeaseRead({
          result: "lease",
          holder: session === undefined ? null : live(session),
          holder_epoch: epoch,
        }),
      });
      bench.service.plan(
        "read",
        { answer: says() },
        { answer: { ...says(), lateBy: 7_000 } },
        { answer: says(OTHER_SESSION) }
      );
      const raw = encodeRoleClaimAnswer({
        result: "refused",
        reason: "held_by_other",
        holder: live(THIRD_SESSION),
      });
      bench.service.plan("claim", { answer: { raw } });
      const since = bench.now;
      void bench.program.mail.holder(REVIEWER);
      await bench.run(0.2);
      bench.program.mail.want(REVIEWER);
      await runTo(bench, since + 5.2);
      void bench.program.mail.holder(REVIEWER);
      await runTo(bench, since + 13);
      expect(bench.asked("read")).toHaveLength(3);
      expect(bench.hears()).toEqual([LOST_TO_C, LOST_TO_B]);
      if (who === "C") {
        const role = bench.service.role("reviewer");
        role.hold = { ...bench.service.give("reviewer", THIRD_SESSION), epoch };
        role.epoch = epoch;
      }
      if (who === "nobody") free(bench);
      void bench.program.mail.holder(REVIEWER);
      await bench.run(1);
      expect(bench.hears()).toEqual(word === undefined ? [] : [word]);
      bench.program.mail.want(REVIEWER);
      await bench.run(1);
      const end = { B: LOST_TO_B, C: LOST_TO_C, nobody: HELD }[who];
      expect(bench.hears()).toEqual([end]);
    });
  }
});

describe("claims that are refused in one way for ten minutes", () => {
  const refusals = [
    ["a live B", OTHER_SESSION, "live", false, LOST_TO_B],
    ["a B that has gone", OTHER_SESSION, "gone", false, LOST_TO_B],
    ["a live B that has handed the role back", OTHER_SESSION, "live", true, PENDING],
    ["another process of this session", SESSION, "live", false, PENDING],
  ] as const;

  for (const [who, session, state, isHandedBack, word] of refusals) {
    for (const isForced of [false, true]) {
      for (const inTurn of [false, true]) {
        test(`K23, 11: ${isForced ? "by force" : "softly"}, in the name of ${who}${inTurn ? ", each second one has no answer" : ""}, and the host hears a word soon and few claims go`, async () => {
          const bench = await idle();
          const isOurs = session === SESSION;
          const id = isOurs ? "process-0" : "other";
          const { epoch } = bench.service.give("reviewer", session, id);
          if (isHandedBack) bench.service.handBack("reviewer");
          const refusal = {
            answer: {
              raw: encodeRoleClaimAnswer({
                result: "refused",
                reason: "held_by_other",
                holder: {
                  session,
                  client_instance_id: id,
                  holder_state: state,
                  last_seen: null,
                  handed_back: isHandedBack,
                },
              }),
            },
          };
          const lost = { answer: "lost" } as const;
          bench.service.plan(
            "claim",
            ...Array(100)
              .fill([refusal, inTurn ? lost : refusal])
              .flat()
          );
          if (isForced) bench.program.mail.take(REVIEWER, epoch);
          else bench.program.mail.want(REVIEWER);
          await bench.run(8);
          expect(bench.hears()[0]).toStartWith(word);
          await bench.run(10 * MINUTE);
          expect(bench.asked("claim").length).toBeLessThanOrEqual(40);
        });
      }
    }
  }
});

describe("rights that come back after a not_allowed", () => {
  test("K20, 6: the release is answered superseded, the look after it is slow, and a soft claim goes five seconds after it at the latest", async () => {
    const bench = await held();
    bench.service.plan("release", { answer: { raw: SUPERSEDED } });
    bench.service.plan("read", ...Array(6).fill({ answer: { lateBy: 20_000 } }));
    bench.program.signInAgain(rightsTo("OTHER"));
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
    free(bench);
    bench.program.signInAgain(rightsTo("ACME"));
    const claims = bench.asked("claim").length;
    while (bench.asked("claim").length === claims) await bench.run(0.05);
    expect(bench.now - Math.max(...bench.askedAt("read"))).toBeLessThanOrEqual(5.1);
    await bench.run(MINUTE);
    expect(bench.asked("claim").at(-1)).toBe(SOFT);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("A1: a look is answered not_allowed, and the release without an answer goes again until it has one", async () => {
    const bench = await held();
    const epoch = epochOf(bench);
    bench.service.plan("release", ...Array(3).fill({ request: "lost" }));
    bench.program.signInAgain(rightsTo("OTHER"));
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
    expect(bench.asked("read").length).toBeGreaterThan(0);
    expect(new Set(bench.asked("release"))).toEqual(new Set([`release reviewer release ${epoch}`]));
    expect(bench.asked("release")).toHaveLength(4);
    expect(holdOf(bench)).toBeUndefined();
  });

  for (const isAsked of [false, true]) {
    test(`A1: another session has the role by then, and the host hears of no hold${isAsked ? ", though it claims in that moment" : ""}`, async () => {
      const bench = await held();
      bench.service.plan("claim", { answer: { lateBy: 3_000 } });
      bench.program.signInAgain(rightsTo("OTHER"));
      await bench.run(1.15);
      expect(bench.hears()).toEqual(["reviewer not-allowed"]);
      bench.service.give("reviewer", OTHER_SESSION);
      bench.program.signInAgain(rightsTo("ACME"));
      await bench.run(0.005);
      if (isAsked) bench.program.mail.want(REVIEWER);
      await bench.run(MINUTE);
      expect(bench.hears()).toEqual([LOST_TO_B]);
    });
  }

  test("A1: a look under rights that do not reach the role names this session's own lease, and the host hears of no hold", async () => {
    const bench = await held();
    bench.service.plan("read", ...Array(3).fill({ answer: "lost" }));
    void bench.program.mail.holder(REVIEWER);
    bench.program.signInAgain(rightsTo("OTHER"));
    await bench.run(0.1);
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
    bench.program.signInAgain(rightsTo("ACME"));
    await bench.run(0.005);
    bench.program.signInAgain(rightsTo("OTHER"));
    await bench.run(MINUTE);
    expect(bench.hears()).not.toContain(HELD);
    expect(holdOf(bench)).toBeUndefined();
  });

  test("A1: an older look has named another process of this session, and the host hears pending with the claim's answer", async () => {
    const bench = await held();
    bench.program.signInAgain(rightsTo("OTHER"));
    await bench.run(1);
    bench.service.give("reviewer", SESSION, "process-0");
    await runTo(bench, 91);
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
    bench.service.plan("claim", { answer: { lateBy: 2_000 } });
    bench.program.signInAgain(rightsTo("ACME"));
    await bench.run(1.9);
    expect(bench.hears()).toEqual([]);
    await bench.run(1);
    expect(bench.hears()).toEqual([PENDING]);
  });

  for (const isFree of [true, false]) {
    test(`K20, ${isFree ? "8" : "9"}: the slow answer to the library's own claim ${isFree ? "names an epoch that is over" : "is a refusal"}, a look has said nobody, and one more claim goes`, async () => {
      const bench = await held();
      bench.program.signInAgain(rightsTo("OTHER"));
      await bench.run(1);
      expect(bench.hears()).toEqual(["reviewer not-allowed"]);
      if (!isFree) bench.service.give("reviewer", OTHER_SESSION);
      bench.service.plan("claim", { answer: { lateBy: 8_000 } }, { answer: "lost" });
      bench.program.signInAgain(rightsTo("ACME"));
      await bench.run(1);
      if (isFree) bench.service.give("reviewer", OTHER_SESSION);
      free(bench);
      void bench.program.mail.holder(REVIEWER);
      await bench.run(MINUTE);
      expect(bench.hears()).toEqual([HELD]);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }
});

describe("another session that had the role for a moment", () => {
  for (const byForce of [false, true]) {
    const mode = byForce ? "by force" : "softly";
    test(`K21, 9: the host claims ${mode}, a look says nobody, and the host hears of no loss`, async () => {
      const bench = await held();
      const epoch = epochOf(bench);
      bench.service.plan("read", { request: { lateBy: 1_000 } });
      bench.service.plan("claim", { request: { lateBy: 3_000 } });
      void bench.program.mail.holder(REVIEWER);
      if (byForce) bench.program.mail.take(REVIEWER, epoch);
      else bench.program.mail.want(REVIEWER);
      bench.service.give("reviewer", OTHER_SESSION);
      free(bench);
      await bench.run(MINUTE);
      expect(losses(bench.hears())).toEqual([]);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }

  for (const isToldBefore of [true, false]) {
    test(`K21, 9: the claim is told to wait ${isToldBefore ? "before" : "after"} that look, and the host hears of the loss by the next one`, async () => {
      const bench = await held();
      bench.service.give("reviewer", OTHER_SESSION);
      free(bench);
      bench.service.plan("claim", told(HALF_AN_HOUR));
      if (!isToldBefore) void bench.program.mail.holder(REVIEWER);
      bench.program.mail.want(REVIEWER);
      await bench.run(1);
      if (isToldBefore) void bench.program.mail.holder(REVIEWER);
      await runTo(bench, 182);
      expect(losses(bench.hears())).toEqual([`${LOST}nobody known`]);
      await bench.run(31 * MINUTE);
      expect(bench.hears()).toContain(HELD);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }
});

describe("a role that the host has let go while its release waits half an hour", () => {
  for (const isSeen of [true, false]) {
    for (const isReceipt of [false, true]) {
      test(`K5, 6: an older epoch comes back ${isSeen ? "before" : "after"} the last look, and a ${isReceipt ? "receipt" : "release"} is answered superseded`, async () => {
        const bench = newBench();
        bench.host = () => "open";
        const before = bench.service.give("reviewer", SESSION, "process-1");
        free(bench);
        bench.start();
        await bench.run(1);
        bench.service.store("m1");
        await bench.run(1);
        expect(bench.hears()).toEqual([HELD, "m1"]);
        if (!isReceipt) bench.answer("m1", "handled");
        await bench.run(1);
        bench.service.plan("release", told(HALF_AN_HOUR));
        void bench.program.mail.release(REVIEWER, "release");
        await bench.run(15);
        if (!isSeen) await bench.run(14 * MINUTE);
        bench.service.role("reviewer").restore(before);
        await bench.run(5 * MINUTE);
        if (isReceipt) bench.answer("m1", "handled");
        await bench.run(HALF_AN_HOUR + 10 * MINUTE);
        expect(holdOf(bench)).toBeUndefined();
        expect(bench.asked("release").at(-1)).toBe(`release reviewer release ${before.epoch}`);
      });
    }
  }

  test("K5, 7: its first try is lost, the host claims again, and the mail is read once it hears held", async () => {
    const bench = await held();
    bench.service.plan("release", { request: "lost" }, told(HALF_AN_HOUR));
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(8);
    bench.service.store("m1");
    bench.program.mail.want(REVIEWER);
    await bench.run(20 * MINUTE);
    expect(bench.hears()).not.toContain(HELD);
    await bench.run(15 * MINUTE);
    const heard = bench.hears();
    expect(heard).toContain(HELD);
    expect(heard.some((word) => word.startsWith("m1"))).toBe(true);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("K22, 11: a hand-back has no answer, a page is answered superseded, and the look goes at once beside it", async () => {
    const bench = await held();
    bench.service.plan("release", { answer: "lost" });
    bench.program.mail.push("reviewer", epochOf(bench));
    void bench.program.mail.release(REVIEWER, "hand_back");
    bench.service.give("reviewer", OTHER_SESSION);
    await bench.run(1);
    expect(bench.asked("release", "read")).toEqual([
      "release reviewer hand_back 1800000000000001",
      "read reviewer",
    ]);
  });
});

describe("a claim that is answered in this session's own name", () => {
  test("K10, 3: the host hears once that the role stands still, and once that it moves", async () => {
    for (const isWanted of [true, false]) {
      const bench = await held();
      bench.service.loseLeases();
      bench.service.instead = (verb) => (verb === "claim" ? ownRefusal : undefined);
      if (isWanted) bench.program.mail.want(REVIEWER);
      await runTo(bench, 14 * MINUTE);
      expect(bench.hears()).toEqual(["reviewer silent"]);
      expect(bench.logged.filter((line) => /^(warn|error)/.test(line))).toHaveLength(1);
      bench.service.instead = undefined;
      await bench.run(2 * MINUTE);
      expect(bench.hears().filter((word) => word === "reviewer answers")).toHaveLength(1);
      expect(holdOf(bench)?.session).toBe(SESSION);
    }
  });
});

describe("answers that cross", () => {
  for (const wasHeld of [false, true]) {
    test(`K13, 20: a look names C, the claim is then refused for another process of this session, and the role is pending${wasHeld ? " after the loss" : ""}`, async () => {
      const bench = wasHeld ? await held() : await idle();
      await runTo(bench, 84);
      bench.service.plan("claim", { request: "lost" }, { request: { lateBy: 7_000 } });
      bench.program.mail.want(REVIEWER);
      await runTo(bench, 89.5);
      bench.service.give("reviewer", THIRD_SESSION);
      await runTo(bench, 95);
      bench.service.give("reviewer", SESSION, "process-0");
      await runTo(bench, 97);
      const lost = wasHeld ? [`${LOST}${THIRD_SESSION}`] : [];
      expect(bench.hears()).toEqual([...lost, PENDING]);
      bench.service.goesAway(SESSION, "process-0");
      await bench.run(2 * MINUTE);
      expect(bench.hears()).toEqual([HELD]);
    });
  }

  const overtaken = async (comes: (bench: Bench) => void) => {
    const bench = await idle();
    await runTo(bench, 84);
    bench.service.plan("claim", { answer: { lateBy: 12_000 } }, { request: "lost" });
    bench.program.mail.want(REVIEWER);
    await runTo(bench, 86);
    bench.service.give("reviewer", THIRD_SESSION);
    comes(bench);
    await runTo(bench, 95);
    expect(bench.hears()).toEqual([]);
    expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT, "read reviewer"]);
    await runTo(bench, 102);
    return bench;
  };

  test("K13, 23: the host's claim has won late, another session has handed the role back by then, and one soft claim goes", async () => {
    const bench = await overtaken((bench) => bench.service.handBack("reviewer"));
    expect(bench.hears()).toEqual([`${PENDING} with ${THIRD_SESSION}`]);
    await bench.run(6 * MINUTE);
    expect(bench.hears()).toEqual([HELD]);
  });

  test("K13, 23: the session that has taken the role has gone, and the soft claim wins at once", async () => {
    const bench = await overtaken((bench) => bench.service.goesAway(THIRD_SESSION));
    expect(bench.hears()).toEqual([HELD]);
    expect(bench.asked("claim")).toHaveLength(3);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  for (const [run, by, older] of [
    [1, "a live session that has handed the role back", "that session"],
    [2, "a live session that has handed the role back", "another session"],
    [3, "another process of this session", "another session"],
  ] as const) {
    for (const isAskedAgain of [false, true]) {
      test(`K23, ${run}: a refusal in the name of ${by} keeps the wish open, and an older look at ${older} ends it no more${isAskedAgain ? ", also with a second claim before its answer" : ""}`, async () => {
        const isHandedBack = by !== "another process of this session";
        const isSame = older === "that session";
        const bench = await idle();
        bench.random = 0.99;
        bench.service.plan("claim", { request: "lost" });
        bench.program.mail.want(REVIEWER);
        await bench.run(0.2);
        bench.service.give("reviewer", isSame ? THIRD_SESSION : OTHER_SESSION);
        bench.service.plan("read", { answer: { lateBy: 5_050 } });
        void bench.program.mail.holder(REVIEWER);
        await bench.run(5);
        expect(bench.asked("read")).toHaveLength(1);
        if (!isSame) free(bench);
        if (isHandedBack) {
          if (!isSame) bench.service.give("reviewer", THIRD_SESSION);
          bench.service.handBack("reviewer");
          expect(bench.service.isLive(THIRD_SESSION, "other")).toBe(true);
        } else bench.service.give("reviewer", SESSION, "process-0");
        await bench.run(4.85);
        const pending = isHandedBack ? `${PENDING} with ${THIRD_SESSION}` : PENDING;
        expect(bench.hears()).toEqual([pending]);
        if (isAskedAgain) {
          bench.service.plan("claim", told(1));
          bench.program.mail.want(REVIEWER);
        }
        const isAnswered = bench.asked("read").length;
        await bench.run(0.1);
        expect([isAnswered, bench.asked("read").length]).toEqual([1, 1]);
        expect(losses(bench.hears())).toEqual([]);
        free(bench);
        await bench.run(6 * MINUTE);
        expect(bench.hears().at(-1)).toBe(HELD);
        expect(holdOf(bench)).toMatchObject({ session: SESSION, process: "process-1" });
      });
    }
  }

  test("K13, 24: the hold ends with claim_again, the first try is refused without a name, the second wins, and the host hears nothing", async () => {
    const bench = await heldWithOpen("m1");
    const epoch = epochOf(bench);
    bench.service.loseLeases();
    bench.service.plan(
      "claim",
      { request: { lateBy: 6_000 }, answer: { raw: NAMELESS } },
      { request: { lateBy: 2_000 } }
    );
    bench.answer("m1", "handled");
    await bench.run(MINUTE);
    expect(bench.asked("claim")).toEqual([SOFT, SOFT]);
    expect(epochOf(bench)).toBeGreaterThan(epoch);
    expect(bench.hears()).toEqual([]);
  });
});

describe("a claim by force with an epoch that is over", () => {
  test("K22, 9: it is refused for a session that has gone since, and one soft claim wins in its place", async () => {
    const bench = await idle();
    const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
    bench.service.give("reviewer", THIRD_SESSION);
    bench.service.goesAway(THIRD_SESSION);
    bench.program.mail.take(REVIEWER, epoch);
    await bench.run(5);
    expect(bench.asked("claim")).toEqual([forced(epoch), SOFT]);
    expect(bench.hears()).toEqual([HELD]);
  });

  test("K22, 9: it is refused without a name, and one soft claim goes in its place", async () => {
    const bench = await idle();
    const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
    free(bench);
    bench.service.plan("claim", { answer: { raw: NAMELESS } });
    bench.program.mail.take(REVIEWER, epoch);
    await bench.run(5);
    expect(bench.asked("claim")).toEqual([forced(epoch), SOFT]);
    expect(bench.hears()).toEqual([HELD]);
  });

  test("K22, 9: it is refused in the name of this session and process, and one soft claim goes in its place", async () => {
    const bench = await idle();
    const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
    free(bench);
    bench.service.plan("claim", { answer: { raw: ownRefusal } });
    bench.program.mail.take(REVIEWER, epoch);
    await bench.run(5);
    expect(bench.asked("claim")).toEqual([forced(epoch), SOFT]);
    expect(bench.hears()).toEqual([HELD]);
  });

  test("K22, 9: every claim is refused in that name, and the soft one that goes in its place counts for the pauses", async () => {
    const bench = await idle();
    const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
    bench.service.instead = (verb) => (verb === "claim" ? ownRefusal : undefined);
    bench.program.mail.take(REVIEWER, epoch);
    await bench.run(40);
    expect(bench.asked("claim")).toEqual([forced(epoch), ...Array(4).fill(SOFT)]);
    expect(waits(bench.askedAt("claim"))).toEqual(about([0, 5, 10, 20]));
  });

  test("K22, 9: it is refused for a live session, and the wish is over", async () => {
    const bench = await idle();
    const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
    bench.service.give("reviewer", THIRD_SESSION);
    bench.program.mail.take(REVIEWER, epoch);
    await bench.run(5 * MINUTE);
    expect(bench.asked("claim")).toEqual([forced(epoch)]);
    expect(bench.hears()).toEqual([`${LOST}${THIRD_SESSION}`]);
  });

  test("K22, 9: it is refused for another process of this session, and the claims go on softly", async () => {
    const bench = await idle();
    const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
    bench.service.give("reviewer", SESSION, "process-0");
    bench.program.mail.take(REVIEWER, epoch);
    await bench.run(20);
    expect(bench.asked("claim").slice(0, 2)).toEqual([forced(epoch), SOFT]);
    expect(bench.hears()).toEqual([PENDING]);
  });
});

describe("a role that another session has handed back", () => {
  test("K2, 5: the role is pending with that session, and the first claim after five minutes wins", async () => {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.handBack("reviewer");
    await bench.run(MINUTE);
    bench.program.mail.want(REVIEWER);
    await bench.run(30);
    expect(bench.hears()).toEqual([`${PENDING} with ${OTHER_SESSION}`]);
    expect(waits(bench.askedAt("claim")).slice(0, 2)).toEqual(about([5, 10]));
    await bench.run(5 * MINUTE);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  for (const isTaken of [false, true]) {
    test(`K2, 5: it does so while a look is on its way, and the claim's refusal comes after that look${isTaken ? ", when it has the role again" : ""}`, async () => {
      const bench = await idle();
      bench.service.give("reviewer", OTHER_SESSION);
      bench.service.plan("read", { answer: { lateBy: 5_500 } });
      bench.service.plan("claim", { answer: { lateBy: 1_000 } });
      void bench.program.mail.holder(REVIEWER);
      await bench.run(1);
      bench.service.handBack("reviewer");
      bench.program.mail.want(REVIEWER);
      while (bench.asked("claim").length === 0) await bench.run(0.01);
      if (isTaken) bench.service.give("reviewer", OTHER_SESSION);
      await bench.run(2);
      expect(bench.hears()).toEqual([isTaken ? LOST_TO_B : `${PENDING} with ${OTHER_SESSION}`]);
      await bench.run(6 * MINUTE);
      expect(bench.hears()).toEqual(isTaken ? [] : [HELD]);
      expect(holdOf(bench)?.session).toBe(isTaken ? OTHER_SESSION : SESSION);
    });
  }

  test("K2, 5: it does so after a look that the claim's refusal comes after, and its epoch was known", async () => {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    void bench.program.mail.holder(REVIEWER);
    await bench.run(1);
    bench.service.plan("claim", { request: { lateBy: 7_000 } }, { request: { lateBy: 7_000 } });
    bench.program.mail.want(REVIEWER);
    await bench.run(6);
    void bench.program.mail.holder(REVIEWER);
    await bench.run(5);
    expect(bench.asked("read")).toHaveLength(2);
    bench.service.handBack("reviewer");
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([`${PENDING} with ${OTHER_SESSION}`]);
    await bench.run(6 * MINUTE);
    expect(bench.hears()).toEqual([HELD]);
  });

  test("K2, 5: the role was pending with another process of this session until that session took it, and the claims go on (K23, 10)", async () => {
    const bench = await idle();
    bench.service.give("reviewer", SESSION, "earlier");
    bench.program.mail.want(REVIEWER);
    await bench.run(2);
    expect(bench.hears()).toEqual([PENDING]);
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.handBack("reviewer");
    await bench.run(10);
    expect(bench.hears()).toEqual([`${PENDING} with ${OTHER_SESSION}`]);
    await bench.run(6 * MINUTE);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("K2, 5: a late held of an older claim comes before the refusal of the newer one, and the wish stays open", async () => {
    const bench = await idle();
    bench.service.plan("claim", { answer: { lateBy: 7_000 } }, { answer: { lateBy: 3_000 } });
    bench.service.plan(
      "catchup",
      ...Array.from({ length: 4 }, () => ({ answer: "lost" }) as const)
    );
    bench.program.mail.want(REVIEWER);
    await bench.run(0.5);
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.handBack("reviewer");
    bench.program.mail.want(REVIEWER);
    await bench.run(9);
    expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT, SOFT]);
    expect(bench.hears()).toEqual([HELD, LOST_TO_B, `${PENDING} with ${OTHER_SESSION}`]);
    await bench.run(6 * MINUTE);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("K2, 5: that session claims the role again, and the host hears lost", async () => {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.handBack("reviewer");
    bench.program.mail.want(REVIEWER);
    await bench.run(2 * MINUTE);
    bench.service.give("reviewer", OTHER_SESSION);
    await bench.run(3 * MINUTE);
    expect(bench.hears()).toEqual([`${PENDING} with ${OTHER_SESSION}`, LOST_TO_B]);
    const claims = bench.asked("claim").length;
    await bench.run(10 * MINUTE);
    expect(bench.asked("claim")).toHaveLength(claims);
  });

  test("K2, 5: the host held the role until that session took it, and hears lost with it first", async () => {
    const bench = await held();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.handBack("reviewer");
    bench.program.mail.want(REVIEWER);
    await bench.run(10);
    expect(bench.hears()).toEqual([LOST_TO_B, `${PENDING} with ${OTHER_SESSION}`]);
    await bench.run(6 * MINUTE);
    expect(bench.hears()).toEqual([HELD]);
  });

  test("K2, 5: the host lets the role go inside that lost, and hears of no pending role after it", async () => {
    const bench = await held();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.handBack("reviewer");
    bench.whenTold = (word) => {
      if (word === LOST_TO_B) void bench.program.mail.release(REVIEWER, "release");
    };
    bench.program.mail.want(REVIEWER);
    await bench.run(10 * MINUTE);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    expect(holdOf(bench)?.session).toBe(OTHER_SESSION);
  });

  test("K2, 5: it is the program's last session, and the host asks again and names it", async () => {
    const bench = newBench();
    bench.service.give("reviewer", FOURTH_SESSION, "process-0");
    bench.service.handBack("reviewer");
    bench.start({ previous: FOURTH_SESSION });
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([`${PENDING} with ${FOURTH_SESSION}`]);
    expect(new Set(bench.asked("claim"))).toEqual(new Set([`${SOFT} after ${FOURTH_SESSION}`]));
  });

  test("K2, 5: a refusal without a name, or for a session that does not answer, ends the wish", async () => {
    const unresponsive = encodeRoleClaimAnswer({
      result: "refused",
      reason: "held_by_other",
      holder: {
        session: OTHER_SESSION,
        client_instance_id: "other",
        holder_state: "unresponsive",
        last_seen: null,
        handed_back: false,
      },
    });
    for (const [raw, holder] of [
      [NAMELESS, "nobody known"],
      [unresponsive, OTHER_SESSION],
    ] as const) {
      const bench = await idle();
      bench.service.plan("claim", { answer: { raw } });
      bench.program.mail.want(REVIEWER);
      await bench.run(5 * MINUTE);
      expect(bench.asked("claim")).toEqual([SOFT]);
      expect(bench.hears()).toEqual([`${LOST}${holder}`]);
    }
  });
});

describe("a role that has stood still", () => {
  test("A2, 3: its claim waits half an hour, the host hears lost, and nothing more once the wait is over", async () => {
    const bench = newBench();
    bench.service.plan("claim", told(HALF_AN_HOUR));
    bench.start();
    await runTo(bench, 5 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer silent"]);
    bench.service.give("reviewer", OTHER_SESSION);
    await bench.run(95);
    expect(bench.hears()).toEqual([LOST_TO_B, "reviewer answers"]);
    await bench.run(40 * MINUTE);
    expect(bench.hears()).toEqual([]);
    expect(bench.logged.map((line) => line.split(":")[0])).toEqual(["warn", "info"]);
  });

  test("A2, 3: no look has an answer, the host hears lost without a name, and nothing more once a look has one", async () => {
    const bench = await held();
    bench.service.isSilentTo = (text) => text.startsWith("read");
    void bench.program.mail.holder(REVIEWER);
    await bench.run(3 * MINUTE);
    expect(ofRole(bench.hears())).toEqual(["reviewer silent"]);
    takeOver(bench);
    await bench.run(6);
    expect(bench.hears()).toEqual([`${LOST}nobody known`, "reviewer answers"]);
    bench.service.isSilentTo = () => false;
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([]);
  });

  test("A2, 3: its claim waits half an hour, and the host hears that the role is not allowed", async () => {
    const bench = newBench();
    bench.service.plan("claim", told(HALF_AN_HOUR));
    bench.start();
    await runTo(bench, 5 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer silent"]);
    bench.program.signInAgain(rightsTo("OTHER"));
    await bench.run(95);
    expect(bench.hears()).toEqual(["reviewer not-allowed", "reviewer answers"]);
    await bench.run(40 * MINUTE);
    expect(bench.hears()).toEqual([]);
  });

  test("A2, 3: the host lets it go and hears at once that it moves, and the release that waits is a standing still of its own", async () => {
    const bench = await held();
    bench.program.break();
    await bench.run(3 * MINUTE);
    expect(ofRole(bench.hears())).toEqual(["reviewer silent"]);
    bench.service.plan("release", told(20 * MINUTE));
    void bench.program.mail.release(REVIEWER, "release");
    expect(bench.hears()).toEqual(["reviewer answers"]);
    bench.program.comeBack();
    await bench.run(25 * MINUTE);
    expect(ofRole(bench.hears())).toEqual(["reviewer silent", "reviewer answers"]);
    expect(holdOf(bench)).toBeUndefined();
  });

  for (const [after, heard] of [
    [90, []],
    [180, ["reviewer silent", "reviewer answers"]],
  ] as const) {
    test(`P5: the host lets it go after ${after} seconds, wants it again, and the two minutes begin anew`, async () => {
      const bench = await held();
      bench.program.break();
      await bench.run(after);
      void bench.program.mail.release(REVIEWER, "release");
      bench.program.mail.want(REVIEWER);
      expect(ofRole(bench.hears()).filter((word) => word !== HELD)).toEqual([...heard]);
      await bench.run(119);
      expect(ofRole(bench.hears())).toEqual([]);
      await bench.run(2);
      expect(ofRole(bench.hears())).toEqual(["reviewer silent"]);
    });
  }
});
